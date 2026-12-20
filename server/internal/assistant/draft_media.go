package assistant

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// draftImageMaxBytes caps inline draft images at 10 MiB to match connector outbound limits.
	draftImageMaxBytes = 10 << 20
	draftImagesMost    = 5
	draftMediaMaxAge   = 30 * 24 * time.Hour
)

var errDraftImageInvalid = errors.New("invalid draft image")

// draftMediaDir returns the Hub-local directory where staged outgoing draft images are stored.
// It intentionally lives under the user's cache directory (never under ~/.persona, ~/.claude, etc.)
// so connectors like larkx_send — which reject paths containing .persona — can safely read staged images.
func (s *Service) draftMediaDir() (string, error) {
	base := strings.TrimSpace(s.draftMediaRoot)
	if base == "" {
		if cacheDir, err := os.UserCacheDir(); err == nil && strings.TrimSpace(cacheDir) != "" {
			base = filepath.Join(cacheDir, "persona-draft-media")
		} else {
			base = filepath.Join(os.TempDir(), "persona-draft-media")
		}
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", fmt.Errorf("create draft media dir: %w", err)
	}
	if real, err := filepath.EvalSymlinks(base); err == nil && real != "" {
		return real, nil
	}
	return filepath.Clean(base), nil
}

// sniffDraftImage validates magic bytes against the exact set of inline image formats accepted by larkx_send / lark_send
// (PNG, JPEG, GIF, WebP, BMP) and extracts pixel dimensions when available.
func sniffDraftImage(data []byte) (mimeType, ext string, width, height int, ok bool) {
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		mimeType, ext = "image/png", ".png"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		mimeType, ext = "image/jpeg", ".jpg"
	case len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))):
		mimeType, ext = "image/gif", ".gif"
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		mimeType, ext = "image/webp", ".webp"
	case len(data) >= 2 && data[0] == 'B' && data[1] == 'M':
		mimeType, ext = "image/bmp", ".bmp"
	default:
		return "", "", 0, 0, false
	}
	width, height = sniffDraftImageDims(mimeType, data)
	return mimeType, ext, width, height, true
}

func sniffDraftImageDims(mimeType string, data []byte) (int, int) {
	switch mimeType {
	case "image/png", "image/jpeg", "image/gif":
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
			return cfg.Width, cfg.Height
		}
	case "image/bmp":
		if len(data) >= 26 {
			w := int(int32(binary.LittleEndian.Uint32(data[18:22])))
			h := int(int32(binary.LittleEndian.Uint32(data[22:26])))
			if w < 0 {
				w = -w
			}
			if h < 0 {
				h = -h
			}
			return w, h
		}
	case "image/webp":
		if len(data) >= 30 {
			chunk := string(data[12:16])
			switch chunk {
			case "VP8X":
				w := (int(data[24]) | int(data[25])<<8 | int(data[26])<<16) + 1
				h := (int(data[27]) | int(data[28])<<8 | int(data[29])<<16) + 1
				return w, h
			case "VP8L":
				bits := binary.LittleEndian.Uint32(data[21:25])
				return int(bits&0x3fff) + 1, int((bits>>14)&0x3fff) + 1
			case "VP8 ":
				w := int(binary.LittleEndian.Uint16(data[26:28])) & 0x3fff
				h := int(binary.LittleEndian.Uint16(data[28:30])) & 0x3fff
				return w, h
			}
		}
	}
	return 0, 0
}

func validateImagePathSyntax(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", fmt.Errorf("%w: image path is empty", errDraftImageInvalid)
	}
	if len(p) > 4096 {
		return "", fmt.Errorf("%w: image path is too long", errDraftImageInvalid)
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%w: image path contains control characters", errDraftImageInvalid)
		}
	}
	if !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "~/") {
		return "", fmt.Errorf("%w: image %q must be an absolute path", errDraftImageInvalid, p)
	}
	return p, nil
}

func formatImageMB(size int64) string {
	return fmt.Sprintf("%.1f MB", float64(size)/(1024*1024))
}

// validateLocalDraftImage verifies that a Hub-local image path exists as a regular non-symlink file, is non-empty,
// does not exceed 10 MiB, and has valid PNG/JPEG/GIF/WebP/BMP magic bytes.
func validateLocalDraftImage(rawPath string) (mimeType, ext string, size int64, width, height int, err error) {
	p, err := validateImagePathSyntax(rawPath)
	if err != nil {
		return "", "", 0, 0, 0, err
	}
	if strings.HasPrefix(p, "~/") {
		home, herr := os.UserHomeDir()
		if herr != nil || home == "" {
			return "", "", 0, 0, 0, fmt.Errorf("%w: cannot expand home for %q", errDraftImageInvalid, p)
		}
		p = filepath.Join(home, p[2:])
	}
	p = filepath.Clean(p)
	info, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", 0, 0, 0, fmt.Errorf("%w: image file not found on hub: %s", errDraftImageInvalid, p)
		}
		return "", "", 0, 0, 0, fmt.Errorf("%w: cannot access image %s: %v", errDraftImageInvalid, p, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", "", 0, 0, 0, fmt.Errorf("%w: image %s is a symbolic link; use a regular file path", errDraftImageInvalid, p)
	}
	if info.IsDir() {
		return "", "", 0, 0, 0, fmt.Errorf("%w: image %s is a directory", errDraftImageInvalid, p)
	}
	if !info.Mode().IsRegular() {
		return "", "", 0, 0, 0, fmt.Errorf("%w: image %s is not a regular file", errDraftImageInvalid, p)
	}
	if info.Size() <= 0 {
		return "", "", 0, 0, 0, fmt.Errorf("%w: image %s is empty", errDraftImageInvalid, p)
	}
	if info.Size() > draftImageMaxBytes {
		return "", "", 0, 0, 0, fmt.Errorf("%w: image %s is %s, exceeding the 10 MB limit", errDraftImageInvalid, p, formatImageMB(info.Size()))
	}
	data, err := readBoundedFile(p, draftImageMaxBytes)
	if err != nil {
		return "", "", 0, 0, 0, err
	}
	mimeType, ext, width, height, ok := sniffDraftImage(data)
	if !ok {
		return "", "", 0, 0, 0, fmt.Errorf("%w: image %s must be PNG, JPEG, GIF, WebP, or BMP", errDraftImageInvalid, p)
	}
	return mimeType, ext, int64(len(data)), width, height, nil
}

func readBoundedFile(p string, limit int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: image file not found on hub: %s", errDraftImageInvalid, p)
		}
		return nil, fmt.Errorf("%w: cannot open image %s: %v", errDraftImageInvalid, p, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: cannot read image %s: %v", errDraftImageInvalid, p, err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%w: image %s is empty", errDraftImageInvalid, p)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: image %s exceeds the 10 MB limit", errDraftImageInvalid, p)
	}
	return data, nil
}

func (s *Service) readDraftImageFromNode(ctx context.Context, machine, p string) (name string, data []byte, err error) {
	cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var head proto.FileChunk
	if err := s.call(cctx, machine, "file.chunk", proto.FileChunkRequest{Path: p}, &head); err != nil {
		return "", nil, err
	}
	if head.Size <= 0 {
		return "", nil, fmt.Errorf("%w: image %s is empty", errDraftImageInvalid, p)
	}
	if head.Size > draftImageMaxBytes {
		return "", nil, fmt.Errorf("%w: image %s is %s, exceeding the 10 MB limit", errDraftImageInvalid, p, formatImageMB(head.Size))
	}
	data = make([]byte, 0, head.Size)
	for int64(len(data)) < head.Size {
		var c proto.FileChunk
		req := proto.FileChunkRequest{Path: p, Offset: int64(len(data)), Length: proto.FileDownloadChunkBytes, Revision: head.Revision}
		if err := s.call(cctx, machine, "file.chunk", req, &c); err != nil {
			return "", nil, err
		}
		if len(c.Data) == 0 {
			return "", nil, fmt.Errorf("%w: image %s ended early while reading from %s", errDraftImageInvalid, p, machine)
		}
		if int64(len(data)+len(c.Data)) > draftImageMaxBytes {
			return "", nil, fmt.Errorf("%w: image %s exceeds the 10 MB limit", errDraftImageInvalid, p)
		}
		data = append(data, c.Data...)
	}
	name = strings.TrimSpace(head.Name)
	if name == "" {
		name = path.Base(p)
	}
	return name, data, nil
}

func sanitizeDraftImageName(name, fallbackExt string) string {
	name = strings.TrimSpace(filepath.Base(strings.ReplaceAll(name, "\\", "/")))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '"' || r == '/' || r == '\\' {
			return -1
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." {
		return "image" + fallbackExt
	}
	if len(name) > 120 {
		ext := filepath.Ext(name)
		stem := strings.TrimSuffix(name, ext)
		if len(stem) > 100 {
			stem = stem[:100]
		}
		name = stem + ext
	}
	return name
}

func isWithinDir(dir, target string) bool {
	rel, err := filepath.Rel(dir, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (s *Service) sweepOldDraftMedia(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-draftMediaMaxAge)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func (s *Service) stageDraftImageBytes(name string, data []byte, sourcePath string) (assistantwire.MessageImage, error) {
	if len(data) == 0 {
		return assistantwire.MessageImage{}, fmt.Errorf("%w: image is empty", errDraftImageInvalid)
	}
	if len(data) > draftImageMaxBytes {
		return assistantwire.MessageImage{}, fmt.Errorf("%w: image is %s, exceeding the 10 MB limit", errDraftImageInvalid, formatImageMB(int64(len(data))))
	}
	mimeType, ext, w, h, ok := sniffDraftImage(data)
	if !ok {
		return assistantwire.MessageImage{}, fmt.Errorf("%w: image %q must be PNG, JPEG, GIF, WebP, or BMP", errDraftImageInvalid, name)
	}
	dir, err := s.draftMediaDir()
	if err != nil {
		return assistantwire.MessageImage{}, err
	}
	s.sweepOldDraftMedia(dir)
	id := "img_" + randomHex(12)
	dst := filepath.Join(dir, id+ext)
	tmp, err := os.CreateTemp(dir, ".stage-*")
	if err != nil {
		return assistantwire.MessageImage{}, fmt.Errorf("stage draft image: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return assistantwire.MessageImage{}, fmt.Errorf("write draft image: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return assistantwire.MessageImage{}, fmt.Errorf("chmod draft image: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return assistantwire.MessageImage{}, fmt.Errorf("close draft image: %w", err)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return assistantwire.MessageImage{}, fmt.Errorf("commit draft image: %w", err)
	}
	cleanup = false
	displayName := sanitizeDraftImageName(name, ext)
	if filepath.Ext(displayName) == "" {
		displayName += ext
	}
	return assistantwire.MessageImage{
		ID:         id,
		Path:       dst,
		SourcePath: sourcePath,
		Name:       displayName,
		Mime:       mimeType,
		Size:       int64(len(data)),
		Width:      w,
		Height:     h,
	}, nil
}

func (s *Service) readLocalDraftImageBytes(rawPath string) (string, []byte, error) {
	p, err := validateImagePathSyntax(rawPath)
	if err != nil {
		return "", nil, err
	}
	if strings.HasPrefix(p, "~/") {
		home, herr := os.UserHomeDir()
		if herr != nil || home == "" {
			return "", nil, fmt.Errorf("%w: cannot expand home for %q", errDraftImageInvalid, p)
		}
		p = filepath.Join(home, p[2:])
	}
	p = filepath.Clean(p)
	info, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil, fmt.Errorf("%w: image file not found: %s", errDraftImageInvalid, p)
		}
		return "", nil, fmt.Errorf("%w: cannot access image %s: %v", errDraftImageInvalid, p, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", nil, fmt.Errorf("%w: image %s is a symbolic link; pass the target file path", errDraftImageInvalid, p)
	}
	if info.IsDir() {
		return "", nil, fmt.Errorf("%w: image %s is a directory", errDraftImageInvalid, p)
	}
	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("%w: image %s is not a regular file", errDraftImageInvalid, p)
	}
	if info.Size() <= 0 {
		return "", nil, fmt.Errorf("%w: image %s is empty", errDraftImageInvalid, p)
	}
	if info.Size() > draftImageMaxBytes {
		return "", nil, fmt.Errorf("%w: image %s is %s, exceeding the 10 MB limit", errDraftImageInvalid, p, formatImageMB(info.Size()))
	}
	data, err := readBoundedFile(p, draftImageMaxBytes)
	if err != nil {
		return "", nil, err
	}
	return filepath.Base(p), data, nil
}

// stageDraftImage fetches one image path (from the calling machine via file.chunk when available, falling back to
// Hub-local disk), validates its format (PNG/JPEG/GIF/WebP/BMP) and size (<= 10 MiB), and writes an immutable copy
// into Hub's draftMediaDir so both the Web preview endpoint and connectors like larkx_send / lark_send can read it reliably.
func (s *Service) stageDraftImage(ctx context.Context, machine, rawPath string) (assistantwire.MessageImage, error) {
	p, err := validateImagePathSyntax(rawPath)
	if err != nil {
		return assistantwire.MessageImage{}, err
	}
	// Fast path: if the caller already uploaded via POST /api/v1/assistant/draft-media and passed back the staged path.
	if dir, derr := s.draftMediaDir(); derr == nil && strings.HasPrefix(p, "/") {
		cleaned := filepath.Clean(p)
		if isWithinDir(dir, cleaned) {
			if mimeType, ext, size, w, h, verr := validateLocalDraftImage(cleaned); verr == nil {
				base := filepath.Base(cleaned)
				id := strings.TrimSuffix(base, filepath.Ext(base))
				return assistantwire.MessageImage{
					ID:         id,
					Path:       cleaned,
					SourcePath: rawPath,
					Name:       sanitizeDraftImageName(base, ext),
					Mime:       mimeType,
					Size:       size,
					Width:      w,
					Height:     h,
				}, nil
			}
		}
	}

	var nodeErr error
	if machine != "" {
		nodePath := p
		if m, ok := s.fleetMachine(machine); ok && m.Home != "" {
			nodePath = proto.ExpandHome(p, m.Home)
		}
		name, data, rerr := s.readDraftImageFromNode(ctx, machine, nodePath)
		if rerr == nil {
			return s.stageDraftImageBytes(name, data, p)
		}
		// Never swallow validation failures (oversized / empty / invalid format) from the node.
		if errors.Is(rerr, errDraftImageInvalid) {
			return assistantwire.MessageImage{}, rerr
		}
		nodeErr = rerr
	}

	name, data, lerr := s.readLocalDraftImageBytes(p)
	if lerr == nil {
		return s.stageDraftImageBytes(name, data, p)
	}
	if nodeErr != nil {
		return assistantwire.MessageImage{}, fmt.Errorf("%w: could not read %q from machine %s (%v) or hub (%v)", errDraftImageInvalid, p, machine, nodeErr, lerr)
	}
	return assistantwire.MessageImage{}, lerr
}

func (s *Service) stageDraftImages(ctx context.Context, machine string, rawPaths []string) ([]assistantwire.MessageImage, error) {
	var unique []string
	seen := map[string]bool{}
	for _, p := range rawPaths {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		unique = append(unique, p)
	}
	if len(unique) == 0 {
		return nil, nil
	}
	if len(unique) > draftImagesMost {
		return nil, fmt.Errorf("%w: at most %d images per outgoing draft", errDraftImageInvalid, draftImagesMost)
	}
	out := make([]assistantwire.MessageImage, 0, len(unique))
	for _, p := range unique {
		img, err := s.stageDraftImage(ctx, machine, p)
		if err != nil {
			return nil, err
		}
		out = append(out, img)
	}
	return out, nil
}

func (s *Service) draftMediaRoutes() {
	s.handle("GET /api/v1/assistant/feed/{id}/media/{index}", func(w http.ResponseWriter, r *http.Request) {
		idx, err := strconv.Atoi(r.PathValue("index"))
		if err != nil || idx < 0 {
			apierr.Write(w, http.StatusBadRequest, errors.New("invalid media index"))
			return
		}
		card, err := s.feedItem(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if card == nil || card.Kind != feedMessage {
			apierr.Write(w, http.StatusNotFound, errDraftNotFound)
			return
		}
		var b MessageCard
		if err := jsonUnmarshalStrictCard(card.Body, &b); err != nil {
			apierr.Write(w, http.StatusNotFound, errDraftNotFound)
			return
		}
		imgs := cardMediaImages(b)
		if idx >= len(imgs) {
			apierr.Write(w, http.StatusNotFound, errors.New("draft image not found"))
			return
		}
		img := imgs[idx]
		dir, err := s.draftMediaDir()
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		cleaned := filepath.Clean(img.Path)
		if !strings.HasPrefix(cleaned, "/") || !isWithinDir(dir, cleaned) {
			apierr.Write(w, http.StatusNotFound, errors.New("draft image is not stored in hub draft media cache"))
			return
		}
		mimeType, ext, _, _, _, verr := validateLocalDraftImage(cleaned)
		if verr != nil {
			apierr.Write(w, http.StatusNotFound, verr)
			return
		}
		data, err := readBoundedFile(cleaned, draftImageMaxBytes)
		if err != nil {
			apierr.Write(w, http.StatusNotFound, err)
			return
		}
		filename := sanitizeDraftImageName(img.Name, ext)
		w.Header().Set("Content-Type", mimeType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, filename))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	})

	s.handle("POST /api/v1/assistant/draft-media", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot upload draft media"))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, draftImageMaxBytes+(1<<20))
		var name string
		var data []byte
		ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
		if strings.HasPrefix(ct, "multipart/form-data") {
			if err := r.ParseMultipartForm(draftImageMaxBytes); err != nil {
				apierr.Write(w, http.StatusBadRequest, fmt.Errorf("invalid multipart upload: %w", err))
				return
			}
			f, hdr, err := r.FormFile("file")
			if err != nil {
				apierr.Write(w, http.StatusBadRequest, errors.New("multipart field 'file' is required"))
				return
			}
			defer f.Close()
			name = hdr.Filename
			data, err = io.ReadAll(io.LimitReader(f, draftImageMaxBytes+1))
			if err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
		} else {
			name = strings.TrimSpace(r.URL.Query().Get("name"))
			var err error
			data, err = io.ReadAll(io.LimitReader(r.Body, draftImageMaxBytes+1))
			if err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
		}
		img, err := s.stageDraftImageBytes(name, data, "")
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"image": img})
	})
}

func cardMediaImages(b MessageCard) []assistantwire.MessageImage {
	if len(b.Images) > 0 {
		return b.Images
	}
	if p := strings.TrimSpace(b.Image); p != "" {
		return []assistantwire.MessageImage{{Path: p, Name: filepath.Base(p)}}
	}
	return nil
}

func jsonUnmarshalStrictCard(raw []byte, out *MessageCard) error {
	if len(raw) == 0 {
		return errors.New("empty card body")
	}
	return json.Unmarshal(raw, out)
}
