//go:build (linux || darwin) && (amd64 || arm64)

package gpuminer

import (
	"errors"
	"os"
	"runtime"

	"github.com/ebitengine/purego"
)

func openCLPaths() []string {
	var p []string
	if v := os.Getenv("VYRION_OPENCL"); v != "" { // e.g. a specific ICD loader or runtime
		p = append(p, v)
	}
	if runtime.GOOS == "darwin" {
		return append(p, "/System/Library/Frameworks/OpenCL.framework/OpenCL")
	}
	return append(p, "libOpenCL.so.1", "libOpenCL.so", "/usr/lib/x86_64-linux-gnu/libOpenCL.so.1", "/usr/lib/aarch64-linux-gnu/libOpenCL.so.1")
}

func dlopen() (uintptr, error) {
	var last error
	for _, p := range openCLPaths() {
		h, err := purego.Dlopen(p, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err == nil {
			return h, nil
		}
		last = err
	}
	return 0, errors.Join(errors.New("no OpenCL runtime found (install your GPU driver; on Linux also the ocl-icd-libopencl1 package)"), last)
}

func dlsym(h uintptr, name string) (uintptr, error) { return purego.Dlsym(h, name) }

//go:uintptrescapes
func ccall(fn uintptr, a ...uintptr) uintptr {
	r, _, _ := purego.SyscallN(fn, a...)
	return r
}
