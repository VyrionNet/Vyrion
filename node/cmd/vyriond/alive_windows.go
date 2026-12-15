//go:build windows

package main

import (
	"errors"
	"os"
	"syscall"
)

// lockDataDir holds an exclusive handle on <datadir>/vyriond.lock for the
// life of the process. Windows releases it automatically when the process
// exits or crashes, so a leftover file can never block the next start (unlike
// a PID file, whose number Windows soon gives to another program).
const errSharingViolation = syscall.Errno(32) // ERROR_SHARING_VIOLATION

func lockDataDir(path string) (func(), error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0 /* no sharing */, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		if errors.Is(err, errSharingViolation) || errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
			return nil, errAlreadyRunning
		}
		return nil, err
	}
	return func() { syscall.CloseHandle(h); _ = os.Remove(path) }, nil
}
