package gpuminer

// Minimal OpenCL 1.2 binding, loaded at run time (no cgo, no OpenCL SDK).
// All pointers handed to OpenCL point into Go heap memory and are passed
// directly in the ccall argument list (go:uintptrescapes keeps them alive).

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"unsafe"
)

const (
	clSuccess        = 0
	clDeviceNotFound = -1

	clPlatformVersion = 0x0901
	clPlatformName    = 0x0902
	clPlatformVendor  = 0x0903

	clDeviceType            = 0x1000
	clDeviceMaxComputeUnits = 0x1002
	clDeviceMaxWorkGroup    = 0x1004
	clDeviceMaxClock        = 0x100C
	clDeviceMaxAlloc        = 0x1010
	clDeviceGlobalMem       = 0x101F
	clDeviceName            = 0x102B
	clDeviceVendor          = 0x102C
	clDriverVersion         = 0x102D
	clDeviceVersion         = 0x102F

	clDeviceTypeCPU         = 1 << 1
	clDeviceTypeGPU         = 1 << 2
	clDeviceTypeAccelerator = 1 << 3
	clDeviceTypeAll         = 0xFFFFFFFF

	clMemReadWrite = 1 << 0
	clMemReadOnly  = 1 << 2

	clProgramBuildLog       = 0x1183
	clKernelWorkGroupSize   = 0x11B0
	clKernelPreferredWGSize = 0x11B3
)

var clErrNames = map[int32]string{
	-1: "device not found", -2: "device not available", -3: "compiler not available",
	-4: "out of GPU memory (allocation failed)", -5: "out of resources", -6: "out of host memory",
	-11: "kernel build failed", -30: "invalid value", -33: "invalid device", -34: "invalid context",
	-36: "invalid command queue", -38: "invalid memory object", -45: "invalid program executable",
	-46: "invalid kernel name", -48: "invalid kernel", -51: "invalid argument size", -52: "invalid kernel arguments",
	-54: "invalid work-group size", -55: "invalid work-item size", -61: "invalid buffer size",
	-63: "invalid global work size", -1001: "no OpenCL platforms (ICD) installed",
}

type clError struct {
	op   string
	code int32
}

func (e clError) Error() string {
	n := clErrNames[e.code]
	if n == "" {
		n = "error"
	}
	return fmt.Sprintf("OpenCL %s: %s (%d)", e.op, n, e.code)
}

// ok reports success; cl_int results live in the low 32 bits of the register.
func ok(r uintptr) bool { return int32(r) == clSuccess }

func check(op string, r uintptr) error {
	if c := int32(r); c != clSuccess {
		return clError{op, c}
	}
	return nil
}

type clAPI struct {
	GetPlatformIDs, GetPlatformInfo, GetDeviceIDs, GetDeviceInfo                 uintptr
	CreateContext, CreateCommandQueue, CreateProgramWithSource, BuildProgram     uintptr
	GetProgramBuildInfo, CreateKernel, GetKernelWorkGroupInfo, CreateBuffer      uintptr
	SetKernelArg, EnqueueWriteBuffer, EnqueueReadBuffer, EnqueueNDRangeKernel    uintptr
	Finish, ReleaseMemObject, ReleaseKernel, ReleaseProgram, ReleaseCommandQueue uintptr
	ReleaseContext                                                               uintptr
}

var (
	clOnce sync.Once
	cl     *clAPI
	clErr  error
)

// loadCL opens the OpenCL runtime once.
func loadCL() (*clAPI, error) {
	clOnce.Do(func() {
		h, err := dlopen()
		if err != nil {
			clErr = err
			return
		}
		a := &clAPI{}
		for _, f := range []struct {
			p    *uintptr
			name string
		}{
			{&a.GetPlatformIDs, "clGetPlatformIDs"}, {&a.GetPlatformInfo, "clGetPlatformInfo"},
			{&a.GetDeviceIDs, "clGetDeviceIDs"}, {&a.GetDeviceInfo, "clGetDeviceInfo"},
			{&a.CreateContext, "clCreateContext"}, {&a.CreateCommandQueue, "clCreateCommandQueue"},
			{&a.CreateProgramWithSource, "clCreateProgramWithSource"}, {&a.BuildProgram, "clBuildProgram"},
			{&a.GetProgramBuildInfo, "clGetProgramBuildInfo"}, {&a.CreateKernel, "clCreateKernel"},
			{&a.GetKernelWorkGroupInfo, "clGetKernelWorkGroupInfo"}, {&a.CreateBuffer, "clCreateBuffer"},
			{&a.SetKernelArg, "clSetKernelArg"}, {&a.EnqueueWriteBuffer, "clEnqueueWriteBuffer"},
			{&a.EnqueueReadBuffer, "clEnqueueReadBuffer"}, {&a.EnqueueNDRangeKernel, "clEnqueueNDRangeKernel"},
			{&a.Finish, "clFinish"}, {&a.ReleaseMemObject, "clReleaseMemObject"}, {&a.ReleaseKernel, "clReleaseKernel"},
			{&a.ReleaseProgram, "clReleaseProgram"}, {&a.ReleaseCommandQueue, "clReleaseCommandQueue"},
			{&a.ReleaseContext, "clReleaseContext"},
		} {
			p, err := dlsym(h, f.name)
			if err != nil || p == 0 {
				clErr = fmt.Errorf("OpenCL runtime is missing %s", f.name)
				return
			}
			*f.p = p
		}
		cl = a
	})
	return cl, clErr
}

func (a *clAPI) platforms() ([]uintptr, error) {
	n := new(uint32)
	if r := int32(ccall(a.GetPlatformIDs, 0, 0, uintptr(unsafe.Pointer(n)))); r != clSuccess || *n == 0 {
		if r == clSuccess || r == -1001 {
			return nil, errors.New("no OpenCL platforms installed (no GPU driver with OpenCL support found)")
		}
		return nil, clError{"clGetPlatformIDs", r}
	}
	ids := make([]uintptr, *n)
	if err := check("clGetPlatformIDs", ccall(a.GetPlatformIDs, uintptr(*n), uintptr(unsafe.Pointer(&ids[0])), 0)); err != nil {
		return nil, err
	}
	return ids, nil
}

func (a *clAPI) devices(platform uintptr, typ uint64) ([]uintptr, error) {
	n := new(uint32)
	r := int32(ccall(a.GetDeviceIDs, platform, uintptr(typ), 0, 0, uintptr(unsafe.Pointer(n))))
	if r == clDeviceNotFound || (r == clSuccess && *n == 0) {
		return nil, nil
	}
	if r != clSuccess {
		return nil, clError{"clGetDeviceIDs", r}
	}
	ids := make([]uintptr, *n)
	if err := check("clGetDeviceIDs", ccall(a.GetDeviceIDs, platform, uintptr(typ), uintptr(*n), uintptr(unsafe.Pointer(&ids[0])), 0)); err != nil {
		return nil, err
	}
	return ids, nil
}

func (a *clAPI) infoString(fn, obj uintptr, param uint32) string {
	sz := new(uintptr)
	if !ok(ccall(fn, obj, uintptr(param), 0, 0, uintptr(unsafe.Pointer(sz)))) || *sz == 0 {
		return ""
	}
	buf := make([]byte, *sz)
	if !ok(ccall(fn, obj, uintptr(param), *sz, uintptr(unsafe.Pointer(&buf[0])), 0)) {
		return ""
	}
	return strings.TrimSpace(strings.TrimRight(string(buf), "\x00"))
}

func (a *clAPI) infoU64(fn, obj uintptr, param uint32) uint64 {
	v := new(uint64)
	ccall(fn, obj, uintptr(param), 8, uintptr(unsafe.Pointer(v)), 0)
	return *v
}

func (a *clAPI) infoU32(fn, obj uintptr, param uint32) uint32 {
	v := new(uint32)
	ccall(fn, obj, uintptr(param), 4, uintptr(unsafe.Pointer(v)), 0)
	return *v
}

func (a *clAPI) infoSize(fn, obj uintptr, param uint32) uint64 {
	v := new(uintptr)
	ccall(fn, obj, uintptr(param), unsafe.Sizeof(uintptr(0)), uintptr(unsafe.Pointer(v)), 0)
	return uint64(*v)
}

// ---- per-device objects --------------------------------------------------------

type clDev struct {
	a       *clAPI
	device  uintptr
	ctx     uintptr
	queue   uintptr
	program uintptr
	kernels map[string]uintptr
	bufs    []uintptr
	names   []string // kernels to create after a build (nil: the miner's)
}

func (a *clAPI) open(device uintptr) (*clDev, error) {
	d := &clDev{a: a, device: device, kernels: map[string]uintptr{}}
	errc := new(int32)
	devs := []uintptr{device}
	d.ctx = ccall(a.CreateContext, 0, 1, uintptr(unsafe.Pointer(&devs[0])), 0, 0, uintptr(unsafe.Pointer(errc)))
	if *errc != clSuccess || d.ctx == 0 {
		return nil, clError{"clCreateContext", *errc}
	}
	d.queue = ccall(a.CreateCommandQueue, d.ctx, device, 0, uintptr(unsafe.Pointer(errc)))
	if *errc != clSuccess || d.queue == 0 {
		d.close()
		return nil, clError{"clCreateCommandQueue", *errc}
	}
	return d, nil
}

// build compiles the kernel source with options; returns the build log on failure.
func (d *clDev) build(src, opts string) error {
	d.releaseProgram()
	a := d.a
	errc := new(int32)
	s := append([]byte(src), 0)
	strs := []uintptr{uintptr(unsafe.Pointer(&s[0]))}
	d.program = ccall(a.CreateProgramWithSource, d.ctx, 1, uintptr(unsafe.Pointer(&strs[0])), 0, uintptr(unsafe.Pointer(errc)))
	if *errc != clSuccess || d.program == 0 {
		return clError{"clCreateProgramWithSource", *errc}
	}
	o := append([]byte(opts), 0)
	devs := []uintptr{d.device}
	if r := int32(ccall(a.BuildProgram, d.program, 1, uintptr(unsafe.Pointer(&devs[0])), uintptr(unsafe.Pointer(&o[0])), 0, 0)); r != clSuccess {
		log := ""
		sz := new(uintptr)
		if ok(ccall(a.GetProgramBuildInfo, d.program, d.device, clProgramBuildLog, 0, 0, uintptr(unsafe.Pointer(sz)))) && *sz > 1 {
			buf := make([]byte, *sz)
			ccall(a.GetProgramBuildInfo, d.program, d.device, clProgramBuildLog, *sz, uintptr(unsafe.Pointer(&buf[0])), 0)
			log = strings.TrimSpace(strings.TrimRight(string(buf), "\x00"))
		}
		if len(log) > 2000 {
			log = log[:2000] + "…"
		}
		return fmt.Errorf("%w: %s", clError{"clBuildProgram", r}, log)
	}
	names := d.names
	if names == nil {
		names = []string{"search", "hashes"}
	}
	for _, name := range names {
		n := append([]byte(name), 0)
		k := ccall(a.CreateKernel, d.program, uintptr(unsafe.Pointer(&n[0])), uintptr(unsafe.Pointer(errc)))
		if *errc != clSuccess || k == 0 {
			return clError{"clCreateKernel " + name, *errc}
		}
		d.kernels[name] = k
	}
	return nil
}

// workGroup returns the kernel's max work-group size and preferred multiple.
func (d *clDev) workGroup(kernel string) (max, multiple uint64) {
	k := d.kernels[kernel]
	max = d.a.kernelWG(k, d.device, clKernelWorkGroupSize)
	multiple = d.a.kernelWG(k, d.device, clKernelPreferredWGSize)
	return
}

func (a *clAPI) kernelWG(k, dev uintptr, param uint32) uint64 {
	v := new(uintptr)
	if !ok(ccall(a.GetKernelWorkGroupInfo, k, dev, uintptr(param), unsafe.Sizeof(uintptr(0)), uintptr(unsafe.Pointer(v)), 0)) {
		return 0
	}
	return uint64(*v)
}

func (d *clDev) buffer(flags uint64, size uint64) (uintptr, error) {
	errc := new(int32)
	b := ccall(d.a.CreateBuffer, d.ctx, uintptr(flags), uintptr(size), 0, uintptr(unsafe.Pointer(errc)))
	if *errc != clSuccess || b == 0 {
		return 0, clError{fmt.Sprintf("clCreateBuffer(%d MB)", size>>20), *errc}
	}
	d.bufs = append(d.bufs, b)
	return b, nil
}

func (d *clDev) freeBuffer(b uintptr) {
	for i, x := range d.bufs {
		if x == b {
			d.bufs = append(d.bufs[:i], d.bufs[i+1:]...)
			ccall(d.a.ReleaseMemObject, b)
			return
		}
	}
}

func (d *clDev) write(b uintptr, data []uint32) error {
	return check("clEnqueueWriteBuffer", ccall(d.a.EnqueueWriteBuffer, d.queue, b, 1, 0, uintptr(len(data)*4), uintptr(unsafe.Pointer(&data[0])), 0, 0, 0))
}

func (d *clDev) read(b uintptr, data []uint32) error {
	return check("clEnqueueReadBuffer", ccall(d.a.EnqueueReadBuffer, d.queue, b, 1, 0, uintptr(len(data)*4), uintptr(unsafe.Pointer(&data[0])), 0, 0, 0))
}

func (d *clDev) argMem(kernel string, i int, b uintptr) error {
	v := []uintptr{b}
	return check("clSetKernelArg", ccall(d.a.SetKernelArg, d.kernels[kernel], uintptr(i), unsafe.Sizeof(b), uintptr(unsafe.Pointer(&v[0]))))
}

func (d *clDev) argU32(kernel string, i int, x uint32) error {
	v := []uint32{x}
	return check("clSetKernelArg", ccall(d.a.SetKernelArg, d.kernels[kernel], uintptr(i), 4, uintptr(unsafe.Pointer(&v[0]))))
}

func (d *clDev) run(kernel string, global, local uint64) error {
	g := []uintptr{uintptr(global)}
	l := []uintptr{uintptr(local)}
	lp := uintptr(unsafe.Pointer(&l[0]))
	if local == 0 {
		lp = 0
	}
	if err := check("clEnqueueNDRangeKernel", ccall(d.a.EnqueueNDRangeKernel, d.queue, d.kernels[kernel], 1, 0, uintptr(unsafe.Pointer(&g[0])), lp, 0, 0, 0)); err != nil {
		return err
	}
	return check("clFinish", ccall(d.a.Finish, d.queue))
}

func (d *clDev) releaseProgram() {
	for n, k := range d.kernels {
		ccall(d.a.ReleaseKernel, k)
		delete(d.kernels, n)
	}
	if d.program != 0 {
		ccall(d.a.ReleaseProgram, d.program)
		d.program = 0
	}
}

func (d *clDev) close() {
	for _, b := range d.bufs {
		ccall(d.a.ReleaseMemObject, b)
	}
	d.bufs = nil
	d.releaseProgram()
	if d.queue != 0 {
		ccall(d.a.ReleaseCommandQueue, d.queue)
		d.queue = 0
	}
	if d.ctx != 0 {
		ccall(d.a.ReleaseContext, d.ctx)
		d.ctx = 0
	}
}
