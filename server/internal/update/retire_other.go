//go:build !windows

package update

import "os"

func MoveExecutable(from, to string) error { return os.Rename(from, to) }
