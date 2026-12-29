package node

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/workspace"
)

// Managed Antigravity profiles keep their OAuth credentials in private HOMEs under ~/.persona/agy-profiles, so
// pathguard.go closes the whole folder from generic file reads and directory listings. User-uploaded chat media in
// ~/.persona/agy-profiles/<profile>/home/.gemini/<agy-dir>/brain/<uuid>/.user_uploaded/<file> is the single narrow
// exception needed for attachment verification (fs.stat detail) and cross-machine attachment hand-off (file.chunk).
// Every path component under the home directory is verified with Lstat (no symlinks anywhere), and files are opened
// with openNoBlock (O_NOFOLLOW) and checked to be non-secret regular files.

var errAgyUploadSymlink = errors.New("agy uploaded attachment contains a symlink")

func isAgyUploadUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func isAgyUploadDirName(s string) bool {
	switch strings.ToLower(s) {
	case "antigravity-cli", "antigravity-cli-remote", "antigravity", "antigravity-ide":
		return true
	}
	return false
}

func isBlockedAgyProfileUploadFile(name string) bool {
	lower := strings.ToLower(name)
	if lower == "" || lower == "." || lower == ".." {
		return true
	}
	if lower == ".env" || strings.HasPrefix(lower, ".env.") || strings.HasPrefix(lower, "antigravity-oauth-token") {
		return true
	}
	if identity.DataSecretName(lower) || keyNames[lower] {
		return true
	}
	switch lower {
	case "settings.json", "settings.local.json", "auth.json", ".credentials.json", "profiles.json", "installation_id",
		"authorized_keys", "known_hosts", ".netrc", ".git-credentials", ".npmrc", ".pypirc", ".pgpass":
		return true
	}
	return false
}

// parseAgyProfileUserUploadRel checks whether a home-relative slash path is a managed Antigravity profile's
// .user_uploaded file (isFile=true) or one of its three brain/conv/.user_uploaded ancestor directories (isFile=false).
func parseAgyProfileUserUploadRel(rel string) (parts []string, isFile bool, ok bool) {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") {
		return nil, false, false
	}
	rawParts := strings.Split(rel, "/")
	for _, seg := range rawParts {
		if seg == "" || seg == "." || seg == ".." {
			return nil, false, false
		}
	}
	// .persona / agy-profiles / <profile> / home / .gemini / <agy-dir> / brain [/ <uuid> [/ .user_uploaded [/ <file>]]]
	if len(rawParts) < 7 || len(rawParts) > 10 {
		return nil, false, false
	}
	if strings.ToLower(rawParts[0]) != ".persona" ||
		strings.ToLower(rawParts[1]) != agyProfileDir ||
		!validAgyProfileID(rawParts[2]) ||
		strings.ToLower(rawParts[3]) != "home" ||
		strings.ToLower(rawParts[4]) != ".gemini" ||
		!isAgyUploadDirName(rawParts[5]) ||
		strings.ToLower(rawParts[6]) != "brain" {
		return nil, false, false
	}
	if len(rawParts) == 7 {
		return rawParts, false, true
	}
	if !isAgyUploadUUID(rawParts[7]) {
		return nil, false, false
	}
	if len(rawParts) == 8 {
		return rawParts, false, true
	}
	if strings.ToLower(rawParts[8]) != ".user_uploaded" {
		return nil, false, false
	}
	if len(rawParts) == 9 {
		return rawParts, false, true
	}
	if isBlockedAgyProfileUploadFile(rawParts[9]) {
		return nil, false, false
	}
	return rawParts, true, true
}

func (n *Node) agyProfileUploadRel(asked, cwd string) (resolvedAsked string, parts []string, isFile bool, ok bool) {
	if n.home == "" {
		return "", nil, false, false
	}
	p := n.resolvePath(asked, cwd)
	if p == "" {
		return "", nil, false, false
	}
	abs := absPath(p)
	slashAbs := filepath.ToSlash(abs)
	homeClean := filepath.ToSlash(filepath.Clean(n.home))
	rel, matched := cutFoldPrefix(slashAbs, homeClean+"/")
	if !matched {
		if realHome, err := localpath.EvalPathLinks(filepath.Clean(n.home)); err == nil && realHome != "" {
			rel, matched = cutFoldPrefix(slashAbs, filepath.ToSlash(realHome)+"/")
		}
	}
	if !matched {
		return "", nil, false, false
	}
	parts, isFile, ok = parseAgyProfileUserUploadRel(rel)
	if !ok {
		return "", nil, false, false
	}
	return p, parts, isFile, true
}

func cutFoldPrefix(s, prefix string) (string, bool) {
	if len(s) < len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return "", false
	}
	return s[len(prefix):], true
}

func (n *Node) walkAgyProfileUploadNoFollow(parts []string) (finalPath string, info os.FileInfo, err error) {
	base := filepath.Clean(n.home)
	if realHome, rerr := localpath.EvalPathLinks(base); rerr == nil && realHome != "" {
		base = realHome
	}
	cur := base
	for i, seg := range parts {
		cur = filepath.Join(cur, seg)
		st, lerr := os.Lstat(cur)
		if lerr != nil {
			return "", nil, lerr
		}
		if st.Mode()&fs.ModeSymlink != 0 {
			return "", nil, errAgyUploadSymlink
		}
		if i < len(parts)-1 && !st.IsDir() {
			return "", nil, errOffLimits
		}
		info = st
	}
	return cur, info, nil
}

// statAgyProfileUserUpload answers fs.stat(detail=true) for managed Antigravity profile .user_uploaded paths and
// their three brain/<uuid>/.user_uploaded ancestor directories without following any symlinks or revealing link targets.
func (n *Node) statAgyProfileUserUpload(asked, cwd string) (PathStat, bool) {
	_, parts, isFile, ok := n.agyProfileUploadRel(asked, cwd)
	if !ok {
		return PathStat{}, false
	}
	s := PathStat{Path: asked, Kind: "missing"}
	_, st, err := n.walkAgyProfileUploadNoFollow(parts)
	if err != nil {
		switch {
		case errors.Is(err, errAgyUploadSymlink):
			s.Kind = "link"
			s.Symlink = true
		case errors.Is(err, fs.ErrPermission):
			s.Kind = "denied"
		case errors.Is(err, fs.ErrNotExist):
			s.MissingConfirmed = true
		}
		return s, true
	}
	if st.IsDir() {
		s.Kind = "dir"
		return s, true
	}
	if isFile && st.Mode().IsRegular() {
		s.Kind = "file"
		s.Size = st.Size()
		return s, true
	}
	s.Kind = workspace.PathKindOf(st.Mode(), false)
	return s, true
}

// openAgyProfileUserUpload opens a managed Antigravity profile's .user_uploaded regular file for file.chunk without
// following any symlink anywhere under the user's home directory.
func (n *Node) openAgyProfileUserUpload(asked, cwd string) (string, *os.File, os.FileInfo, error) {
	p, parts, isFile, ok := n.agyProfileUploadRel(asked, cwd)
	if !ok || !isFile {
		return "", nil, nil, errOffLimits
	}
	real, lst, err := n.walkAgyProfileUploadNoFollow(parts)
	if err != nil {
		if errors.Is(err, errAgyUploadSymlink) {
			return "", nil, nil, errOffLimits
		}
		return "", nil, nil, readMissing(explainDenied(p, n.home, err))
	}
	if !lst.Mode().IsRegular() {
		return "", nil, nil, fmt.Errorf("only regular files can be downloaded")
	}
	f, err := openNoBlock(real)
	if err != nil {
		return "", nil, nil, readMissing(explainDenied(p, n.home, err))
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return "", nil, nil, err
	}
	if !os.SameFile(lst, st) || !st.Mode().IsRegular() {
		f.Close()
		return "", nil, nil, errOffLimits
	}
	return p, f, st, nil
}
