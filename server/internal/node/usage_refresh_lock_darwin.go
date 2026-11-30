package node

import (
	"os"
	"syscall"
)

// Check the same BSD flock the reporter holds, including after a node restart.
func reporterLocked(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	return err == syscall.EWOULDBLOCK
}
