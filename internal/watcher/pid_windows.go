//go:build windows

package watcher

import "os"

// pidAlive returns nil if the process is running. On Windows this opens a
// process handle, which fails when the PID does not exist.
func pidAlive(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Release()
}
