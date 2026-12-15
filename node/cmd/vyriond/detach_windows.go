//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

// detach starts the restarted node without a console window, independent of us.
func detach(cmd *exec.Cmd) {
	const createNoWindow, detachedProcess, newGroup = 0x08000000, 0x00000008, 0x00000200
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow | detachedProcess | newGroup, HideWindow: true}
}
