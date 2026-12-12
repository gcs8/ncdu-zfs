package runner

import (
	"os/exec"
	"runtime"
	"syscall"
)

// Pdeathsig follows the creating thread, not the Go process. Keep that
// thread alive until Run has reaped ssh.
func runSSH(cmd *exec.Cmd) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	return cmd.Run()
}
