//go:build windows

package update

import (
	"os/exec"
	"syscall"
)

// hideWindow keeps a helper process from flashing a console window.
func hideWindow(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}
