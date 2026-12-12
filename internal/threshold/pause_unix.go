//go:build unix

package threshold

import "syscall"

// pauseProcess sends SIGTSTP, which stops the agent until resumed.
func pauseProcess(pid int) error {
	return syscall.Kill(pid, syscall.SIGTSTP)
}

// resumeProcess sends SIGCONT, which resumes a stopped agent.
func resumeProcess(pid int) error {
	return syscall.Kill(pid, syscall.SIGCONT)
}
