//go:build !darwin

package node

// The quota reporter is installed on macOS.
func reporterLocked(string) bool { return false }
