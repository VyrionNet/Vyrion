// Package shard runs a slice of a large language model's layers, so that many
// nodes together can run one model too big for any of them (SIA's pooled
// model). It reads GGUF model files (the format llama.cpp uses), loads only
// the tensors of the layers a node serves, and computes those layers. Only the
// narrow, typed operations a transformer needs are ever performed: there is no
// way for a remote party to make a worker run anything else.
package shard

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
)

// GGML tensor types this package understands.
const (
	TypeF32  = 0
	TypeF16  = 1
	TypeQ4_0 = 2
	TypeQ4_1 = 3
	TypeQ5_0 = 6
	TypeQ5_1 = 7
	TypeQ8_0 = 8
	TypeQ4_K = 12
	TypeQ5_K = 13
	TypeQ6_K = 14
	TypeBF16 = 30
)

// typeInfo: elements per block and bytes per block.
var typeInfo = map[uint32][2]int{
	TypeF32: {1, 4}, TypeF16: {1, 2}, TypeBF16: {1, 2}, TypeQ4_0: {32, 18}, TypeQ4_1: {32, 20}, TypeQ5_0: {32, 22}, TypeQ5_1: {32, 24},
	TypeQ8_0: {32, 34}, TypeQ4_K: {256, 144}, TypeQ5_K: {256, 176}, TypeQ6_K: {256, 210},
}

// TypeName names a tensor type.
func TypeName(t uint32) string {
	return map[uint32]string{TypeF32: "F32", TypeF16: "F16", TypeBF16: "BF16", TypeQ4_0: "Q4_0", TypeQ4_1: "Q4_1", TypeQ5_0: "Q5_0", TypeQ5_1: "Q5_1",
		TypeQ8_0: "Q8_0", TypeQ4_K: "Q4_K", TypeQ5_K: "Q5_K", TypeQ6_K: "Q6_K"}[t]
}

// TensorInfo describes one tensor in a GGUF file.
type TensorInfo struct {
	Name   string
	Dims   []uint64 // ggml order: Dims[0] is the row length
	Type   uint32
	Offset uint64 // from the start of the data section
	Size   uint64 // bytes
}

// Rows and Cols of a 2-D weight (Cols = Dims[0]).
func (t *TensorInfo) Cols() int { return int(t.Dims[0]) }
func (t *TensorInfo) Rows() int {
	r := 1
	for _, d := range t.Dims[1:] {
		r *= int(d)
	}
	return r
}

// File is a parsed GGUF header: metadata and the tensor table.
type File struct {
	Version    uint32
	Meta       map[string]any
	Tensors    map[string]*TensorInfo
	DataOffset uint64 // where tensor data starts in the file
	HeaderSize uint64
}

const maxHeaderStrings = 1 << 22

type rd struct {
	r   io.Reader
	n   uint64
	err error
}

func (r *rd) read(b []byte) {
	if r.err != nil {
		return
	}
	k, err := io.ReadFull(r.r, b)
	r.n += uint64(k)
	r.err = err
}
func (r *rd) u8() uint8 { var b [1]byte; r.read(b[:]); return b[0] }
func (r *rd) u32() uint32 {
	var b [4]byte
	r.read(b[:])
	return binary.LittleEndian.Uint32(b[:])
}
func (r *rd) u64() uint64 {
	var b [8]byte
	r.read(b[:])
	return binary.LittleEndian.Uint64(b[:])
}
func (r *rd) str() string {
	n := r.u64()
	if r.err != nil {
		return ""
	}
	if n > 1<<24 {
		r.err = errors.New("gguf: string too long")
		return ""
	}
	b := make([]byte, n)
	r.read(b)
	return string(b)
}

func (r *rd) value(t uint32, depth int) any {
	switch t {
	case 0:
		return r.u8()
	case 1:
		return int8(r.u8())
	case 2:
		var b [2]byte
		r.read(b[:])
		return binary.LittleEndian.Uint16(b[:])
	case 3:
		var b [2]byte
		r.read(b[:])
		return int16(binary.LittleEndian.Uint16(b[:]))
	case 4:
		return r.u32()
	case 5:
		return int32(r.u32())
	case 6:
		return math.Float32frombits(r.u32())
	case 7:
		return r.u8() != 0
	case 8:
		return r.str()
	case 9:
		if depth > 2 {
			r.err = errors.New("gguf: nested arrays")
			return nil
		}
		et := r.u32()
		n := r.u64()
		if n > maxHeaderStrings {
			r.err = errors.New("gguf: array too long")
			return nil
		}
		switch et {
		case 8:
			out := make([]string, 0, n)
			for i := uint64(0); i < n && r.err == nil; i++ {
				out = append(out, r.str())
			}
			return out
		case 6:
			out := make([]float32, n)
			for i := range out {
				out[i] = math.Float32frombits(r.u32())
			}
			return out
		case 5, 4:
			out := make([]int32, n)
			for i := range out {
				out[i] = int32(r.u32())
			}
			return out
		default:
			out := make([]any, 0, n)
			for i := uint64(0); i < n && r.err == nil; i++ {
				out = append(out, r.value(et, depth+1))
			}
			return out
		}
	case 10:
		return r.u64()
	case 11:
		return int64(r.u64())
	case 12:
		return math.Float64frombits(r.u64())
	}
	r.err = fmt.Errorf("gguf: unknown value type %d", t)
	return nil
}

// ReadHeader parses a GGUF header from r (it reads only the header).
func ReadHeader(r io.Reader) (*File, error) {
	in := &rd{r: r}
	if in.u32() != 0x46554747 { // "GGUF"
		return nil, errors.New("not a GGUF file")
	}
	f := &File{Version: in.u32(), Meta: map[string]any{}, Tensors: map[string]*TensorInfo{}}
	if f.Version < 2 || f.Version > 3 {
		return nil, fmt.Errorf("unsupported GGUF version %d", f.Version)
	}
	nt, nkv := in.u64(), in.u64()
	if nt > 1<<20 || nkv > 1<<20 {
		return nil, errors.New("gguf: header too large")
	}
	for i := uint64(0); i < nkv && in.err == nil; i++ {
		k := in.str()
		f.Meta[k] = in.value(in.u32(), 0)
	}
	var list []*TensorInfo
	for i := uint64(0); i < nt && in.err == nil; i++ {
		t := &TensorInfo{Name: in.str()}
		nd := in.u32()
		if nd == 0 || nd > 4 {
			return nil, errors.New("gguf: bad tensor dims")
		}
		for j := uint32(0); j < nd; j++ {
			t.Dims = append(t.Dims, in.u64())
		}
		t.Type, t.Offset = in.u32(), in.u64()
		info, ok := typeInfo[t.Type]
		n := uint64(1)
		for _, d := range t.Dims {
			if d == 0 || d > 1<<31 {
				return nil, errors.New("gguf: bad tensor size")
			}
			n *= d
		}
		if ok {
			if t.Dims[0]%uint64(info[0]) != 0 {
				return nil, fmt.Errorf("gguf: %s: row length not a multiple of the block size", t.Name)
			}
			t.Size = n / uint64(info[0]) * uint64(info[1])
		}
		f.Tensors[t.Name] = t
		list = append(list, t)
	}
	if in.err != nil {
		return nil, fmt.Errorf("gguf: %v", in.err)
	}
	align := uint64(32)
	if a, ok := f.Meta["general.alignment"].(uint32); ok && a > 0 && a <= 1<<16 {
		align = uint64(a)
	}
	f.HeaderSize = in.n
	f.DataOffset = (in.n + align - 1) / align * align
	sort.Slice(list, func(a, b int) bool { return list[a].Offset < list[b].Offset })
	return f, nil
}

// Arch is the model architecture ("llama", "qwen2", ...).
func (f *File) Arch() string { s, _ := f.Meta["general.architecture"].(string); return s }

func (f *File) num(key string, def float64) float64 {
	switch v := f.Meta[key].(type) {
	case uint32:
		return float64(v)
	case int32:
		return float64(v)
	case uint64:
		return float64(v)
	case int64:
		return float64(v)
	case float32:
		return float64(v)
	case float64:
		return v
	case uint16:
		return float64(v)
	case uint8:
		return float64(v)
	}
	return def
}

// Str returns a string metadata value.
func (f *File) Str(key string) string { s, _ := f.Meta[key].(string); return s }

// LayerTensors lists the tensor names of layer i.
func (f *File) LayerTensors(i int) []string {
	p := fmt.Sprintf("blk.%d.", i)
	var out []string
	for n := range f.Tensors {
		if strings.HasPrefix(n, p) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}
