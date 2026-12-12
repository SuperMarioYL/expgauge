//go:build unix

package watcher

import "syscall"

// pidAlive returns nil if the process is running.
func pidAlive(pid int) error {
	// Signal 0 checks existence without sending a real signal.
	return syscall.Kill(pid, syscall.Signal(0))
}
