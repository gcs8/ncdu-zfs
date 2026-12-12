package runner

import (
	"os/exec"
	"runtime"
	"syscall"
)

// Pdeathsig follows the creating thread, not the Go process. Keep that
// thread alive until Run has reaped ssh or find.
func runChild(cmd *exec.Cmd) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGTERM
	return cmd.Run()
}
