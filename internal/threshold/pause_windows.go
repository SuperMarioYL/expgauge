//go:build windows

package threshold

import "errors"

// pauseProcess reports that stopping another process is unavailable on
// Windows. Returning an error (instead of pretending success) keeps the
// recorded pause state honest.
func pauseProcess(pid int) error {
	return errors.New("pausing an agent is not supported on Windows")
}

// resumeProcess mirrors pauseProcess: a Windows run is never paused by
// expgauge, so there is nothing to resume.
func resumeProcess(pid int) error {
	return errors.New("resuming an agent is not supported on Windows")
}
