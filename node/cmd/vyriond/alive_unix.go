//go:build !windows

package main

import (
	"errors"
	"os"
	"syscall"
)

// lockDataDir takes an exclusive flock on <datadir>/vyriond.lock for the life
// of the process; the kernel releases it if the process dies.
func lockDataDir(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errAlreadyRunning
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}
