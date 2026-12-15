package shard

import (
	_ "embed"
	"errors"
	"fmt"
	"sync"

	"github.com/vyrion-network/vyrion-node/internal/gpuminer"
)

//go:embed matvec.cl
var matvecSrc string

const gpuMaxT = 8

var gpuKernel = map[uint32]string{
	TypeQ8_0: "mv_q8_0", TypeQ4_0: "mv_q4_0", TypeQ5_0: "mv_q5_0", TypeQ4_K: "mv_q4_k", TypeQ5_K: "mv_q5_k", TypeQ6_K: "mv_q6_k", TypeF16: "mv_f16",
}

type gpuWeight interface {
	matmul(w *Weight, x [][]float32, out [][]float32) error
}

// GPU runs weight matrices on a graphics card through OpenCL.
type GPU struct {
	c         *gpuminer.Compute
	mu        sync.Mutex
	in, out   *gpuminer.Buffer
	inN       int
	outN      int
	inF, outF []float32
	Name      string
	MemMB     uint64
	broken    bool
}

// OpenGPU opens graphics card index (as gpuminer.ListDevices lists GPUs).
func OpenGPU(index int) (*GPU, error) {
	var names []string
	for _, k := range gpuKernel {
		names = append(names, k)
	}
	c, err := gpuminer.OpenCompute(index, matvecSrc, names)
	if err != nil {
		return nil, err
	}
	return &GPU{c: c, Name: c.Info.Name, MemMB: c.Info.GlobalMemMB}, nil
}

// Close frees the card.
func (g *GPU) Close() { g.c.Close() }

// UsedMB is the card memory in use.
func (g *GPU) UsedMB() uint64 { return g.c.Used() >> 20 }

type gpuMat struct {
	g   *GPU
	buf *gpuminer.Buffer
	k   string
}

// Offload moves the model's big matrices to the card while they fit in
// budgetMB; matrices of other types (or that don't fit) stay on the CPU.
func (g *GPU) Offload(m *Model, budgetMB uint64) (int, error) {
	if err := g.ensure(max(m.Cfg.Embd, m.Cfg.FF, m.Cfg.Heads*m.Cfg.HeadDim), max(m.Cfg.FF, m.Cfg.Embd, m.Cfg.Heads*m.Cfg.HeadDim)); err != nil {
		return 0, err
	}
	n := 0
	for _, l := range m.layers {
		for _, w := range []*Weight{l.q, l.k, l.v, l.o, l.gate, l.up, l.down} {
			k, ok := gpuKernel[w.Type]
			if !ok || w.gpu != nil {
				continue
			}
			if (g.c.Used()+uint64(len(w.Data)))>>20 > budgetMB {
				return n, nil
			}
			b, err := g.c.Upload(w.Data)
			if err != nil {
				return n, nil // out of card memory: the rest stays on the CPU
			}
			w.gpu = &gpuMat{g: g, buf: b, k: k}
			n++
		}
	}
	return n, nil
}

func (g *GPU) ensure(maxIn, maxOut int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.in != nil && g.inN >= maxIn && g.outN >= maxOut {
		return nil
	}
	in, err := g.c.Alloc(uint64(maxIn * gpuMaxT * 4))
	if err != nil {
		return err
	}
	out, err := g.c.Alloc(uint64(maxOut * gpuMaxT * 4))
	if err != nil {
		return err
	}
	g.in, g.out, g.inN, g.outN = in, out, maxIn, maxOut
	g.inF, g.outF = make([]float32, maxIn*gpuMaxT), make([]float32, maxOut*gpuMaxT)
	return nil
}

var errGPU = errors.New("gpu unavailable")

func (gm *gpuMat) matmul(w *Weight, x [][]float32, out [][]float32) error {
	for len(x) > gpuMaxT { // long prompts: in batches
		if err := gm.matmul(w, x[:gpuMaxT], out[:gpuMaxT]); err != nil {
			return err
		}
		x, out = x[gpuMaxT:], out[gpuMaxT:]
	}
	g := gm.g
	g.mu.Lock()
	defer g.mu.Unlock()
	T := len(x)
	if g.broken || T > gpuMaxT || w.Cols > g.inN || w.Rows > g.outN {
		return errGPU
	}
	for t := range x {
		copy(g.inF[t*w.Cols:], x[t])
	}
	res := g.outF[:T*w.Rows]
	err := g.c.RunF32(gm.k, uint64(w.Rows), []gpuminer.Arg{gm.buf, g.in, g.out, uint32(w.Cols), uint32(w.rowBytes), uint32(w.Rows), uint32(T)},
		g.in, g.inF[:T*w.Cols], g.out, res)
	if err != nil {
		g.broken = true // fall back to the CPU from now on
		return fmt.Errorf("%w: %v", errGPU, err)
	}
	for t := range out {
		copy(out[t], res[t*w.Rows:(t+1)*w.Rows])
	}
	return nil
}
