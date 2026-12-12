//go:build !linux

package runner

import "os/exec"

func parentDeath(*exec.Cmd) {}
