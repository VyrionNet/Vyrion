package gpuminer

// A small general-purpose compute interface over the same OpenCL binding, used
// by SIA's pooled model to run matrix-vector products on a graphics card.

import (
	"errors"
	"sync"
	"unsafe"
)

// Compute is one OpenCL device opened for custom kernels. Methods are safe for
// concurrent use (calls are serialized).
type Compute struct {
	mu   sync.Mutex
	d    *clDev
	Info DeviceInfo
	used uint64
}

// Buffer is device memory.
type Buffer struct {
	h    uintptr
	size uint64
}

// OpenCompute opens the GPU with the given index (as listed by ListDevices,
// GPUs only) and builds the kernels in src.
func OpenCompute(index int, src string, kernels []string) (*Compute, error) {
	devs, err := ListDevices(false)
	if err != nil {
		return nil, err
	}
	if index < 0 || index >= len(devs) {
		return nil, errors.New("no such graphics card")
	}
	a, _ := loadCL()
	d, err := a.open(devs[index].id)
	if err != nil {
		return nil, err
	}
	d.names = kernels
	if err := d.build(src, "-cl-fast-relaxed-math"); err != nil {
		d.close()
		return nil, err
	}
	return &Compute{d: d, Info: devs[index]}, nil
}

// Upload copies data to new device memory.
func (c *Compute) Upload(data []byte) (*Buffer, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(data) == 0 {
		return nil, errors.New("empty buffer")
	}
	h, err := c.d.buffer(clMemReadOnly, uint64(len(data)))
	if err != nil {
		return nil, err
	}
	if err := check("clEnqueueWriteBuffer", ccall(c.d.a.EnqueueWriteBuffer, c.d.queue, h, 1, 0, uintptr(len(data)), uintptr(unsafe.Pointer(&data[0])), 0, 0, 0)); err != nil {
		c.d.freeBuffer(h)
		return nil, err
	}
	c.used += uint64(len(data))
	return &Buffer{h, uint64(len(data))}, nil
}

// Alloc makes a read-write buffer of n bytes.
func (c *Compute) Alloc(n uint64) (*Buffer, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	h, err := c.d.buffer(clMemReadWrite, n)
	if err != nil {
		return nil, err
	}
	c.used += n
	return &Buffer{h, n}, nil
}

// Used is the device memory this Compute allocated.
func (c *Compute) Used() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.used
}

// Arg is a kernel argument: a *Buffer or a uint32.
type Arg any

// RunF32 writes in to inBuf, runs kernel over global work items, and reads
// outBuf into out. All in one locked step.
func (c *Compute) RunF32(kernel string, global uint64, args []Arg, inBuf *Buffer, in []float32, outBuf *Buffer, out []float32) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if uint64(len(in))*4 > inBuf.size || uint64(len(out))*4 > outBuf.size {
		return errors.New("buffer too small")
	}
	if err := check("clEnqueueWriteBuffer", ccall(c.d.a.EnqueueWriteBuffer, c.d.queue, inBuf.h, 1, 0, uintptr(len(in)*4), uintptr(unsafe.Pointer(&in[0])), 0, 0, 0)); err != nil {
		return err
	}
	for i, a := range args {
		var err error
		switch v := a.(type) {
		case *Buffer:
			err = c.d.argMem(kernel, i, v.h)
		case uint32:
			err = c.d.argU32(kernel, i, v)
		default:
			err = errors.New("bad kernel argument")
		}
		if err != nil {
			return err
		}
	}
	if err := c.d.run(kernel, global, 0); err != nil {
		return err
	}
	return check("clEnqueueReadBuffer", ccall(c.d.a.EnqueueReadBuffer, c.d.queue, outBuf.h, 1, 0, uintptr(len(out)*4), uintptr(unsafe.Pointer(&out[0])), 0, 0, 0))
}

// Close frees the device.
func (c *Compute) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.d != nil {
		c.d.close()
		c.d = nil
	}
}
