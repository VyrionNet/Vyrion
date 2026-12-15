//go:build !windows

package aiengine

import "os/exec"

func hideWindow(cmd *exec.Cmd) {}
