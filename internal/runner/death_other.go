//go:build !linux

package runner

import "os/exec"

func runSSH(cmd *exec.Cmd) error { return cmd.Run() }
