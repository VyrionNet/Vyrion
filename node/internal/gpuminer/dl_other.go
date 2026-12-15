//go:build !windows && !((linux || darwin) && (amd64 || arm64))

package gpuminer

import "errors"

func dlopen() (uintptr, error)               { return 0, errors.New("GPU mining is not supported on this platform") }
func dlsym(uintptr, string) (uintptr, error) { return 0, errors.New("unsupported") }
func ccall(fn uintptr, a ...uintptr) uintptr { return 0 }
