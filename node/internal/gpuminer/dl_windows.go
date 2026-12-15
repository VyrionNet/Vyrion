//go:build windows

package gpuminer

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func dlopen() (uintptr, error) {
	paths := []string{}
	if v := os.Getenv("VYRION_OPENCL"); v != "" {
		paths = append(paths, v)
	}
	if root := os.Getenv("SystemRoot"); root != "" {
		paths = append(paths, filepath.Join(root, "System32", "OpenCL.dll")) // installed by NVIDIA/AMD/Intel drivers
	}
	var last error
	for _, p := range paths {
		h, err := syscall.LoadLibrary(p)
		if err == nil {
			return uintptr(h), nil
		}
		last = err
	}
	return 0, errors.Join(errors.New("no OpenCL runtime found (install or update your NVIDIA/AMD/Intel graphics driver)"), last)
}

func dlsym(h uintptr, name string) (uintptr, error) {
	p, err := syscall.GetProcAddress(syscall.Handle(h), name)
	return p, err
}

//go:uintptrescapes
func ccall(fn uintptr, a ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(fn, a...)
	return r
}
