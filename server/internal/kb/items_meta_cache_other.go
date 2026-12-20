//go:build !unix

package kb

import "os"

type metaStamp struct {
	size        int64
	modTimeNano int64
	dev         uint64
	ino         uint64
	hasID       bool
}

func fileMetaStamp(info os.FileInfo) metaStamp {
	return metaStamp{
		size:        info.Size(),
		modTimeNano: info.ModTime().UnixNano(),
	}
}
