//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

// detach starts the restarted node in its own session so it survives us.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
