package node

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/local/fileinfo"
	"github.com/nwverse/persona/server/internal/node/workspace"
)

// The file page's Info sheet (#5827, docs/protocol/protocol.md "File details and links"): fs.stat with detail adds what
// Finder's Get Info shows. The platform stat/name/count core lives in machineops/local/fileinfo; this file keeps the
// Node path guard and the PathStat projection.

func (n *Node) statDetail(asked, cwd string) PathStat {
	if s, handled := n.statAgyProfileUserUpload(asked, cwd); handled {
		return s
	}
	s := PathStat{Path: asked, Kind: "missing"}
	p := n.resolvePath(asked, cwd)
	if p == "" {
		return s
	}
	p = absPath(p) // its own name spelled out too, not only its folder's (a Windows short name, #9891)
	// The link itself: its folder through the guard, its own name not followed.
	dir, err := n.realPath(filepath.Dir(p))
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			s.Kind = "denied"
		}
		return s
	}
	self := filepath.Join(dir, filepath.Base(p))
	if err := n.offLimitsResolved(self); err != nil {
		return s
	}
	lst, err := os.Lstat(self)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			s.Kind = "denied"
		}
		return s
	}
	info, at := lst, self
	if lst.Mode()&fs.ModeSymlink != 0 {
		s.Symlink = true
		if target, err := os.Readlink(self); err == nil {
			s.LinkTarget = target
		}
		real, st, err := n.statSafe(p)
		switch {
		case err == nil:
			s.LinkReal, info, at = real, st, real
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, errTooManyLinks):
			s.LinkBroken = true
		case errors.Is(err, fs.ErrPermission):
			s.Kind = "denied"
			return s
		default: // a link into a secret or iCloud Drive: what it says, nothing about what it leads to
			return s
		}
	}
	switch {
	case s.LinkBroken:
		s.Kind = "link"
	case info.IsDir():
		s.Kind = "dir"
		s.Items, s.ItemsMore = fileinfo.CountItems(at)
	default:
		// A device node, socket or pipe is "device"/"other", never a regular file card (#ux-review D8).
		s.Kind = workspace.PathKindOf(info.Mode(), false)
		if s.Kind == "file" {
			s.Size = info.Size()
			if info.Mode().IsRegular() {
				s.Mime = workspace.MimeAt(p, at)
			}
		}
	}
	mode := fileinfo.UnixMode(info.Mode())
	s.Mode = &mode
	mt := info.ModTime()
	s.ModTime = &mt
	if o := fileinfo.Sys(info, at); o.OK() {
		s.Owner, s.Group = fileinfo.UserName(o.UID()), fileinfo.GroupName(o.GID())
		if ctime := o.ChangeTime(); !ctime.IsZero() {
			s.ChangeTime = &ctime
		}
		if birth := o.Birth(); o.BirthKnown() && !birth.IsZero() {
			s.BirthTime = &birth
		}
	} else if birth := o.Birth(); o.BirthKnown() && !birth.IsZero() { // Windows: no owner here, a creation time
		s.BirthTime = &birth
	}
	return s
}

// fileChangeTime forwards to fileinfo.ChangeTime for root callers outside this slice.
func fileChangeTime(info os.FileInfo) time.Time { return fileinfo.ChangeTime(info) }
