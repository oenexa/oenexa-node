//go:build !windows

package upgrade

import "syscall"

// reExec replaces the current process image with the new binary (POSIX exec).
func reExec(exePath string, args []string) error {
	// #nosec G204 -- exePath is the node's own executable path after checksum/signature verification and atomic install.
	return syscall.Exec(exePath, args, syscall.Environ())
}
