//go:build !linux

package runner

import "os/exec"

func runChild(cmd *exec.Cmd) error { return cmd.Run() }
