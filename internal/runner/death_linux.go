package runner

import (
	"os/exec"
	"syscall"
)

func parentDeath(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM} }
