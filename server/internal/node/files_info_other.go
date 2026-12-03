//go:build !darwin && !linux && !windows

package node

import (
	"os"
	"time"
)

// fileInfoSys: nothing beyond FileInfo on other systems.
func fileInfoSys(os.FileInfo, string) fileOwner { return fileOwner{} }

func fileChangeTime(os.FileInfo) time.Time { return time.Time{} }
