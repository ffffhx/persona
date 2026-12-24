package assistant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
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
	// draftFileMaxBytes caps staged draft files and videos at 30 MiB to match larkx_send's outbound limit.
	draftFileMaxBytes = 30 << 20
	draftFilesMost    = 5
)

var errDraftFileInvalid = errors.New("invalid draft file")

// sensitiveDraftDirSegments are directory segments that must never be staged into outgoing message drafts.
var sensitiveDraftDirSegments = map[string]bool{
	".ssh":      true,
	".aws":      true,
	".gnupg":    true,
	".gpg":      true,
	".docker":   true,
	".kube":     true,
	".persona":  true,
	".claude":   true,
	".codex":    true,
	".jarvis":   true,
	"keychains": true,
}

// sensitiveDraftExactFiles are filenames that must never be staged into outgoing message drafts.
var sensitiveDraftExactFiles = map[string]bool{
	".netrc":           true,
	".npmrc":           true,
	".pypirc":          true,
	".git-credentials": true,
	".claude.json":     true,
	"authorized_keys":  true,
	"known_hosts":      true,
	"hub.json":         true,
	"credentials.json": true,
	"auth.json":        true,
	"secrets.json":     true,
	"admin.cred":       true,
}

func isSensitiveDraftFilename(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	if sensitiveDraftExactFiles[n] {
		return true
	}
	switch {
	case n == ".env", strings.HasPrefix(n, ".env."), strings.HasSuffix(n, ".env"),
		strings.HasSuffix(n, ".pem"), strings.HasSuffix(n, ".key"),
		strings.HasSuffix(n, ".p12"), strings.HasSuffix(n, ".pfx"),
		strings.HasSuffix(n, ".crt"), strings.HasSuffix(n, ".cer"), strings.HasSuffix(n, ".der"),
		strings.HasSuffix(n, ".jks"), strings.HasSuffix(n, ".keystore"), strings.HasSuffix(n, ".kdbx"),
		strings.HasSuffix(n, ".cred"), strings.HasSuffix(n, ".creds"),
		strings.HasSuffix(n, ".keychain"), strings.HasSuffix(n, ".keychain-db"),
		strings.HasPrefix(n, "id_rsa"), strings.HasPrefix(n, "id_ed25519"),
		strings.HasPrefix(n, "id_ecdsa"), strings.HasPrefix(n, "id_dsa"):
		return true
	}
	return false
}

func isSensitiveDraftPath(rawPath string) (string, bool) {
	slash := filepath.ToSlash(strings.TrimSpace(rawPath))
	lower := strings.ToLower(slash)
	switch lower {
	case "/etc/passwd", "/etc/shadow", "/etc/master.passwd", "/etc/sudoers":
		return "system credential file", true
	}
	parts := strings.Split(slash, "/")
	for i, seg := range parts {
		l := strings.ToLower(seg)
		if sensitiveDraftDirSegments[l] {
			return fmt.Sprintf("sensitive directory %q", seg), true
		}
		if l == ".config" && i+1 < len(parts) {
			next := strings.ToLower(parts[i+1])
			if next == "gh" || next == "gcloud" || next == "persona" {
				return fmt.Sprintf("sensitive config directory %q", ".config/"+parts[i+1]), true
			}
		}
	}
	base := path.Base(slash)
	if isSensitiveDraftFilename(base) {
		return fmt.Sprintf("sensitive file %q", base), true
	}
	return "", false
}

func validateDraftPathSyntaxAndSafety(raw string, kindLabel string, sentinel error) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", fmt.Errorf("%w: %s path is empty", sentinel, kindLabel)
	}
	if len(p) > 4096 {
		return "", fmt.Errorf("%w: %s path is too long", sentinel, kindLabel)
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%w: %s path contains control characters", sentinel, kindLabel)
		}
	}
	if !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "~/") {
		return "", fmt.Errorf("%w: %s %q must be an absolute path", sentinel, kindLabel, p)
	}
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: %s path %q must not contain parent traversal segments", sentinel, kindLabel, p)
		}
	}
	if reason, bad := isSensitiveDraftPath(p); bad {
		return "", fmt.Errorf("%w: refusing %s path %q (%s)", sentinel, kindLabel, p, reason)
	}
	return p, nil
}

func resolveLocalDraftPath(rawPath, kindLabel string, sentinel error) (string, error) {
	p, err := validateDraftPathSyntaxAndSafety(rawPath, kindLabel, sentinel)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(p, "~/") {
		home, herr := os.UserHomeDir()
		if herr != nil || home == "" {
			return "", fmt.Errorf("%w: cannot expand home for %q", sentinel, p)
		}
		p = filepath.Join(home, p[2:])
	}
	p = filepath.Clean(p)
	if reason, bad := isSensitiveDraftPath(p); bad {
		return "", fmt.Errorf("%w: refusing %s path %q (%s)", sentinel, kindLabel, p, reason)
	}
	// Resolve the parent directory so a symlinked parent pointing into ~/.ssh or ~/.persona is rejected too.
	if realParent, perr := filepath.EvalSymlinks(filepath.Dir(p)); perr == nil && realParent != "" {
		resolved := filepath.Join(realParent, filepath.Base(p))
		if reason, bad := isSensitiveDraftPath(resolved); bad {
			return "", fmt.Errorf("%w: refusing %s path %q (%s)", sentinel, kindLabel, p, reason)
		}
	}
	return p, nil
}

func sanitizeDraftFileExt(name string) string {
	ext := strings.ToLower(strings.TrimSpace(filepath.Ext(name)))
	if len(ext) == 0 || len(ext) > 16 || !strings.HasPrefix(ext, ".") {
		return ""
	}
	for _, r := range ext[1:] {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			return ""
		}
	}
	return ext
}

func isISOBMFFHeader(head []byte) bool {
	return len(head) >= 12 && bytes.Equal(head[4:8], []byte("ftyp"))
}

func isWebMHeader(head []byte) bool {
	return len(head) >= 4 && head[0] == 0x1a && head[1] == 0x45 && head[2] == 0xdf && head[3] == 0xa3
}

func isActiveUnsafeMime(mimeType string) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.Split(mimeType, ";")[0]))
	switch ct {
	case "text/html", "application/xhtml+xml", "image/svg+xml", "text/javascript", "application/javascript":
		return true
	}
	return false
}

// classifyDraftFile determines whether a staged file should render as an inline video player ("video")
// or a downloadable file attachment chip ("file"), along with a safe Content-Type and sanitized extension.
func classifyDraftFile(name string, head []byte) (kind, mimeType, ext string) {
	ext = sanitizeDraftFileExt(name)
	switch ext {
	case ".mp4", ".m4v":
		return "video", "video/mp4", ext
	case ".webm":
		return "video", "video/webm", ext
	case ".mov":
		return "video", "video/quicktime", ext
	}
	if isWebMHeader(head) && ext == "" {
		return "video", "video/webm", ".webm"
	}
	if isISOBMFFHeader(head) && ext == "" {
		brand := string(head[8:12])
		if strings.HasPrefix(brand, "qt") {
			return "video", "video/quicktime", ".mov"
		}
		return "video", "video/mp4", ".mp4"
	}
	if ext != "" {
		mimeType = mime.TypeByExtension(ext)
	}
	if mimeType == "" && len(head) > 0 {
		mimeType = http.DetectContentType(head)
	}
	if idx := strings.IndexByte(mimeType, ';'); idx >= 0 {
		mimeType = strings.TrimSpace(mimeType[:idx])
	}
	if mimeType == "" || isActiveUnsafeMime(mimeType) {
		mimeType = "application/octet-stream"
	}
	return "file", mimeType, ext
}

func sanitizeDraftFileName(name, fallbackExt string) string {
	name = strings.TrimSpace(filepath.Base(strings.ReplaceAll(name, "\\", "/")))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '"' || r == '/' || r == '\\' {
			return -1
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." {
		if fallbackExt != "" {
			return "attachment" + fallbackExt
		}
		return "attachment"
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

func hashAndValidateLocalFile(p string, limit int64, kindLabel string, sentinel error) (size int64, digest string, head []byte, modTime time.Time, err error) {
	info, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, "", nil, time.Time{}, fmt.Errorf("%w: %s not found on hub: %s", sentinel, kindLabel, p)
		}
		return 0, "", nil, time.Time{}, fmt.Errorf("%w: cannot access %s %s: %v", sentinel, kindLabel, p, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return 0, "", nil, time.Time{}, fmt.Errorf("%w: %s %s is a symbolic link; use a regular file path", sentinel, kindLabel, p)
	}
	if info.IsDir() {
		return 0, "", nil, time.Time{}, fmt.Errorf("%w: %s %s is a directory", sentinel, kindLabel, p)
	}
	if !info.Mode().IsRegular() {
		return 0, "", nil, time.Time{}, fmt.Errorf("%w: %s %s is not a regular file", sentinel, kindLabel, p)
	}
	if info.Size() <= 0 {
		return 0, "", nil, time.Time{}, fmt.Errorf("%w: %s %s is empty", sentinel, kindLabel, p)
	}
	if info.Size() > limit {
		return 0, "", nil, time.Time{}, fmt.Errorf("%w: %s %s is %s, exceeding the %d MB limit", sentinel, kindLabel, p, formatImageMB(info.Size()), limit>>20)
	}
	f, err := os.Open(p)
	if err != nil {
		return 0, "", nil, time.Time{}, fmt.Errorf("%w: cannot open %s %s: %v", sentinel, kindLabel, p, err)
	}
	defer f.Close()
	h := sha256.New()
	headBuf := make([]byte, 0, 512)
	buf := make([]byte, 32*1024)
	var total int64
	for {
		n, rerr := f.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > limit {
				return 0, "", nil, time.Time{}, fmt.Errorf("%w: %s %s exceeds the %d MB limit", sentinel, kindLabel, p, limit>>20)
			}
			_, _ = h.Write(buf[:n])
			if len(headBuf) < 512 {
				need := min(512-len(headBuf), n)
				headBuf = append(headBuf, buf[:need]...)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return 0, "", nil, time.Time{}, fmt.Errorf("%w: cannot read %s %s: %v", sentinel, kindLabel, p, rerr)
		}
	}
	if total <= 0 {
		return 0, "", nil, time.Time{}, fmt.Errorf("%w: %s %s is empty", sentinel, kindLabel, p)
	}
	return total, hex.EncodeToString(h.Sum(nil)), headBuf, info.ModTime(), nil
}

// verifyLocalDraftFile validates an existing staged or local file before preview or connector upload,
// enforcing non-symlink regular file, size <= 30 MiB, non-sensitive path, and SHA-256 digest match when recorded.
func verifyLocalDraftFile(rawPath, expectedSHA256 string) (kind, mimeType, ext string, size int64, modTime time.Time, err error) {
	p, err := resolveLocalDraftPath(rawPath, "file", errDraftFileInvalid)
	if err != nil {
		return "", "", "", 0, time.Time{}, err
	}
	size, gotDigest, head, modTime, err := hashAndValidateLocalFile(p, draftFileMaxBytes, "file", errDraftFileInvalid)
	if err != nil {
		return "", "", "", 0, time.Time{}, err
	}
	if want := strings.ToLower(strings.TrimSpace(expectedSHA256)); want != "" && gotDigest != want {
		return "", "", "", 0, time.Time{}, fmt.Errorf("%w: file %s SHA-256 mismatch (content changed after staging)", errDraftFileInvalid, filepath.Base(p))
	}
	kind, mimeType, ext = classifyDraftFile(filepath.Base(p), head)
	return kind, mimeType, ext, size, modTime, nil
}

func (s *Service) stageDraftFileStream(name string, src io.Reader, sourcePath string) (assistantwire.MessageFile, error) {
	dir, err := s.draftMediaDir()
	if err != nil {
		return assistantwire.MessageFile{}, err
	}
	s.sweepOldDraftMedia(dir)
	tmp, err := os.CreateTemp(dir, ".stage-file-*")
	if err != nil {
		return assistantwire.MessageFile{}, fmt.Errorf("stage draft file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	h := sha256.New()
	headBuf := make([]byte, 0, 512)
	buf := make([]byte, 64*1024)
	var total int64
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			total += int64(n)
			if total > draftFileMaxBytes {
				_ = tmp.Close()
				return assistantwire.MessageFile{}, fmt.Errorf("%w: file %q exceeds the 30 MB limit", errDraftFileInvalid, name)
			}
			if _, werr := tmp.Write(buf[:n]); werr != nil {
				_ = tmp.Close()
				return assistantwire.MessageFile{}, fmt.Errorf("write draft file: %w", werr)
			}
			_, _ = h.Write(buf[:n])
			if len(headBuf) < 512 {
				need := min(512-len(headBuf), n)
				headBuf = append(headBuf, buf[:need]...)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = tmp.Close()
			return assistantwire.MessageFile{}, fmt.Errorf("%w: cannot read file %q: %v", errDraftFileInvalid, name, rerr)
		}
	}
	if total <= 0 {
		_ = tmp.Close()
		return assistantwire.MessageFile{}, fmt.Errorf("%w: file %q is empty", errDraftFileInvalid, name)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return assistantwire.MessageFile{}, fmt.Errorf("chmod draft file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return assistantwire.MessageFile{}, fmt.Errorf("close draft file: %w", err)
	}

	kind, mimeType, ext := classifyDraftFile(name, headBuf)
	id := "file_" + randomHex(12)
	dst := filepath.Join(dir, id+ext)
	if err := os.Rename(tmpName, dst); err != nil {
		return assistantwire.MessageFile{}, fmt.Errorf("commit draft file: %w", err)
	}
	cleanup = false
	displayName := sanitizeDraftFileName(name, ext)
	if filepath.Ext(displayName) == "" && ext != "" {
		displayName += ext
	}
	return assistantwire.MessageFile{
		ID:         assistantwire.DraftFileID(id),
		Path:       dst,
		SourcePath: sourcePath,
		Name:       displayName,
		Mime:       mimeType,
		Size:       total,
		SHA256:     hex.EncodeToString(h.Sum(nil)),
		Kind:       kind,
	}, nil
}

func (s *Service) stageDraftFileFromNode(ctx context.Context, machine, nodePath, sourcePath string) (assistantwire.MessageFile, error) {
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var head proto.FileChunk
	if err := s.call(cctx, machine, "file.chunk", proto.FileChunkRequest{Path: nodePath}, &head); err != nil {
		return assistantwire.MessageFile{}, err
	}
	if head.Size <= 0 {
		return assistantwire.MessageFile{}, fmt.Errorf("%w: file %s is empty", errDraftFileInvalid, sourcePath)
	}
	if head.Size > draftFileMaxBytes {
		return assistantwire.MessageFile{}, fmt.Errorf("%w: file %s is %s, exceeding the 30 MB limit", errDraftFileInvalid, sourcePath, formatImageMB(head.Size))
	}
	dir, err := s.draftMediaDir()
	if err != nil {
		return assistantwire.MessageFile{}, err
	}
	s.sweepOldDraftMedia(dir)
	tmp, err := os.CreateTemp(dir, ".stage-file-*")
	if err != nil {
		return assistantwire.MessageFile{}, fmt.Errorf("stage draft file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	h := sha256.New()
	headBuf := make([]byte, 0, 512)
	var offset int64
	for offset < head.Size {
		var c proto.FileChunk
		req := proto.FileChunkRequest{Path: nodePath, Offset: offset, Length: proto.FileDownloadChunkBytes, Revision: head.Revision}
		if err := s.call(cctx, machine, "file.chunk", req, &c); err != nil {
			_ = tmp.Close()
			return assistantwire.MessageFile{}, err
		}
		if len(c.Data) == 0 {
			_ = tmp.Close()
			return assistantwire.MessageFile{}, fmt.Errorf("%w: file %s ended early while reading from %s", errDraftFileInvalid, sourcePath, machine)
		}
		offset += int64(len(c.Data))
		if offset > draftFileMaxBytes {
			_ = tmp.Close()
			return assistantwire.MessageFile{}, fmt.Errorf("%w: file %s exceeds the 30 MB limit", errDraftFileInvalid, sourcePath)
		}
		if _, werr := tmp.Write(c.Data); werr != nil {
			_ = tmp.Close()
			return assistantwire.MessageFile{}, fmt.Errorf("write draft file: %w", werr)
		}
		_, _ = h.Write(c.Data)
		if len(headBuf) < 512 {
			need := min(512-len(headBuf), len(c.Data))
			headBuf = append(headBuf, c.Data[:need]...)
		}
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return assistantwire.MessageFile{}, fmt.Errorf("chmod draft file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return assistantwire.MessageFile{}, fmt.Errorf("close draft file: %w", err)
	}
	name := strings.TrimSpace(head.Name)
	if name == "" {
		name = path.Base(sourcePath)
	}
	kind, mimeType, ext := classifyDraftFile(name, headBuf)
	id := "file_" + randomHex(12)
	dst := filepath.Join(dir, id+ext)
	if err := os.Rename(tmpName, dst); err != nil {
		return assistantwire.MessageFile{}, fmt.Errorf("commit draft file: %w", err)
	}
	cleanup = false
	displayName := sanitizeDraftFileName(name, ext)
	if filepath.Ext(displayName) == "" && ext != "" {
		displayName += ext
	}
	return assistantwire.MessageFile{
		ID:         assistantwire.DraftFileID(id),
		Path:       dst,
		SourcePath: sourcePath,
		Name:       displayName,
		Mime:       mimeType,
		Size:       offset,
		SHA256:     hex.EncodeToString(h.Sum(nil)),
		Kind:       kind,
	}, nil
}

func (s *Service) stageLocalDraftFile(rawPath string) (assistantwire.MessageFile, error) {
	p, err := resolveLocalDraftPath(rawPath, "file", errDraftFileInvalid)
	if err != nil {
		return assistantwire.MessageFile{}, err
	}
	info, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return assistantwire.MessageFile{}, fmt.Errorf("%w: file not found: %s", errDraftFileInvalid, p)
		}
		return assistantwire.MessageFile{}, fmt.Errorf("%w: cannot access file %s: %v", errDraftFileInvalid, p, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return assistantwire.MessageFile{}, fmt.Errorf("%w: file %s is a symbolic link; pass the target regular file path", errDraftFileInvalid, p)
	}
	if info.IsDir() {
		return assistantwire.MessageFile{}, fmt.Errorf("%w: file %s is a directory", errDraftFileInvalid, p)
	}
	if !info.Mode().IsRegular() {
		return assistantwire.MessageFile{}, fmt.Errorf("%w: file %s is not a regular file", errDraftFileInvalid, p)
	}
	if info.Size() <= 0 {
		return assistantwire.MessageFile{}, fmt.Errorf("%w: file %s is empty", errDraftFileInvalid, p)
	}
	if info.Size() > draftFileMaxBytes {
		return assistantwire.MessageFile{}, fmt.Errorf("%w: file %s is %s, exceeding the 30 MB limit", errDraftFileInvalid, p, formatImageMB(info.Size()))
	}
	f, err := os.Open(p)
	if err != nil {
		return assistantwire.MessageFile{}, fmt.Errorf("%w: cannot open file %s: %v", errDraftFileInvalid, p, err)
	}
	defer f.Close()
	return s.stageDraftFileStream(filepath.Base(p), f, rawPath)
}

// stageDraftFile fetches one file/video path (from the calling machine via file.chunk when available, falling back to
// Hub-local disk), enforces strict path/symlink/size (<= 30 MiB) rules, records SHA-256, and writes an immutable copy
// into Hub's draftMediaDir so both the HTTP Range preview endpoint and connectors like larkx_send can read it reliably.
func (s *Service) stageDraftFile(ctx context.Context, machine, rawPath string) (assistantwire.MessageFile, error) {
	p, err := validateDraftPathSyntaxAndSafety(rawPath, "file", errDraftFileInvalid)
	if err != nil {
		return assistantwire.MessageFile{}, err
	}
	// Fast path: caller already uploaded into draftMediaDir and passed back the staged path.
	if dir, derr := s.draftMediaDir(); derr == nil && strings.HasPrefix(p, "/") {
		cleaned := filepath.Clean(p)
		if isWithinDir(dir, cleaned) {
			if size, digest, head, _, verr := hashAndValidateLocalFile(cleaned, draftFileMaxBytes, "file", errDraftFileInvalid); verr == nil {
				base := filepath.Base(cleaned)
				kind, mimeType, ext := classifyDraftFile(base, head)
				id := strings.TrimSuffix(base, filepath.Ext(base))
				return assistantwire.MessageFile{
					ID:         assistantwire.DraftFileID(id),
					Path:       cleaned,
					SourcePath: rawPath,
					Name:       sanitizeDraftFileName(base, ext),
					Mime:       mimeType,
					Size:       size,
					SHA256:     digest,
					Kind:       kind,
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
		if reason, bad := isSensitiveDraftPath(nodePath); bad {
			return assistantwire.MessageFile{}, fmt.Errorf("%w: refusing file path %q (%s)", errDraftFileInvalid, p, reason)
		}
		staged, rerr := s.stageDraftFileFromNode(ctx, machine, nodePath, p)
		if rerr == nil {
			return staged, nil
		}
		if errors.Is(rerr, errDraftFileInvalid) {
			return assistantwire.MessageFile{}, rerr
		}
		nodeErr = rerr
	}

	staged, lerr := s.stageLocalDraftFile(p)
	if lerr == nil {
		return staged, nil
	}
	if nodeErr != nil {
		return assistantwire.MessageFile{}, fmt.Errorf("%w: could not read %q from machine %s (%v) or hub (%v)", errDraftFileInvalid, p, machine, nodeErr, lerr)
	}
	return assistantwire.MessageFile{}, lerr
}

func (s *Service) stageDraftFiles(ctx context.Context, machine string, rawPaths []string) ([]assistantwire.MessageFile, error) {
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
	if len(unique) > draftFilesMost {
		return nil, fmt.Errorf("%w: at most %d files per outgoing draft", errDraftFileInvalid, draftFilesMost)
	}
	out := make([]assistantwire.MessageFile, 0, len(unique))
	for _, p := range unique {
		staged, err := s.stageDraftFile(ctx, machine, p)
		if err != nil {
			return nil, err
		}
		out = append(out, staged)
	}
	return out, nil
}

func cardMediaFiles(b MessageCard) []assistantwire.MessageFile {
	if len(b.Files) > 0 {
		return b.Files
	}
	if p := strings.TrimSpace(b.File); p != "" {
		kind, mimeType, _ := classifyDraftFile(filepath.Base(p), nil)
		return []assistantwire.MessageFile{{Path: p, Name: filepath.Base(p), Kind: kind, Mime: mimeType}}
	}
	return nil
}

func (s *Service) draftFileRoutes() {
	s.handle("GET /api/v1/assistant/feed/{id}/file/{index}", func(w http.ResponseWriter, r *http.Request) {
		idx, err := strconv.Atoi(r.PathValue("index"))
		if err != nil || idx < 0 {
			apierr.Write(w, http.StatusBadRequest, errors.New("invalid file index"))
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
		files := cardMediaFiles(b)
		if idx >= len(files) {
			apierr.Write(w, http.StatusNotFound, errors.New("draft file not found"))
			return
		}
		entry := files[idx]
		dir, err := s.draftMediaDir()
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		cleaned := filepath.Clean(entry.Path)
		if !strings.HasPrefix(cleaned, "/") || !isWithinDir(dir, cleaned) {
			apierr.Write(w, http.StatusNotFound, errors.New("draft file is not stored in hub draft media cache"))
			return
		}
		kind, mimeType, ext, _, modTime, verr := verifyLocalDraftFile(cleaned, entry.SHA256)
		if verr != nil {
			apierr.Write(w, http.StatusNotFound, verr)
			return
		}
		f, err := os.Open(cleaned)
		if err != nil {
			apierr.Write(w, http.StatusNotFound, err)
			return
		}
		defer f.Close()
		filename := sanitizeDraftFileName(entry.Name, ext)
		disposition := "attachment"
		if kind == "video" && r.URL.Query().Get("download") != "1" {
			disposition = "inline"
		}
		w.Header().Set("Content-Type", mimeType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`%s; filename="%s"`, disposition, filename))
		// http.ServeContent natively serves byte-range requests (206 Partial Content + Accept-Ranges: bytes)
		// so mobile and desktop <video> players can scrub staged recordings smoothly.
		http.ServeContent(w, r, filename, modTime, f)
	})
}
