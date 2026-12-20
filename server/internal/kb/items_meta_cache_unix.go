//go:build unix

package kb

import (
	"os"
	"syscall"
)

type metaStamp struct {
	size        int64
	modTimeNano int64
	dev         uint64
	ino         uint64
	hasID       bool
}

func fileMetaStamp(info os.FileInfo) metaStamp {
	st := metaStamp{
		size:        info.Size(),
		modTimeNano: info.ModTime().UnixNano(),
	}
	if raw, ok := info.Sys().(*syscall.Stat_t); ok && raw != nil {
		st.dev = uint64(raw.Dev)
		st.ino = uint64(raw.Ino)
		st.hasID = true
	}
	return st
}
