package shard

import (
	"encoding/binary"
	"fmt"
	"math"
	"runtime"
	"sync"
)

func f16(h uint16) float32 {
	sign := uint32(h>>15) << 31
	exp := uint32(h>>10) & 0x1f
	man := uint32(h) & 0x3ff
	switch {
	case exp == 0:
		if man == 0 {
			return math.Float32frombits(sign)
		}
		for man&0x400 == 0 { // subnormal
			man <<= 1
			exp--
		}
		exp++
		man &= 0x3ff
	case exp == 31:
		return math.Float32frombits(sign | 0x7f800000 | man<<13)
	}
	return math.Float32frombits(sign | (exp+112)<<23 | man<<13)
}

var f16tab [65536]float32

func init() {
	for i := range f16tab {
		f16tab[i] = f16(uint16(i))
	}
}

func h(b []byte) float32 { return f16tab[binary.LittleEndian.Uint16(b)] }

// toF16 converts a float32 to half precision (round to nearest even).
func toF16(f float32) uint16 {
	b := math.Float32bits(f)
	sign := uint16(b>>16) & 0x8000
	exp := int((b>>23)&0xff) - 127 + 15
	man := b & 0x7fffff
	switch {
	case (b>>23)&0xff == 0xff:
		if man != 0 {
			return sign | 0x7e00
		}
		return sign | 0x7c00
	case exp >= 31:
		return sign | 0x7c00
	case exp <= 0:
		if exp < -10 {
			return sign
		}
		man |= 0x800000
		shift := uint(14 - exp)
		half := uint32(1) << (shift - 1)
		r := man >> shift
		if man&(half<<1-1) > half || (man&(half<<1-1) == half && r&1 == 1) {
			r++
		}
		return sign | uint16(r)
	}
	r := uint16(exp)<<10 | uint16(man>>13)
	rem := man & 0x1fff
	if rem > 0x1000 || (rem == 0x1000 && r&1 == 1) {
		r++
	}
	return sign | r
}

// dequantRow expands one row (n elements) of a weight of type t into out.
func dequantRow(t uint32, src []byte, out []float32) {
	n := len(out)
	switch t {
	case TypeF32:
		for i := 0; i < n; i++ {
			out[i] = math.Float32frombits(binary.LittleEndian.Uint32(src[4*i:]))
		}
	case TypeF16:
		for i := 0; i < n; i++ {
			out[i] = f16tab[binary.LittleEndian.Uint16(src[2*i:])]
		}
	case TypeBF16:
		for i := 0; i < n; i++ {
			out[i] = math.Float32frombits(uint32(binary.LittleEndian.Uint16(src[2*i:])) << 16)
		}
	case TypeQ8_0:
		for b := 0; b < n/32; b++ {
			blk := src[b*34:]
			d := h(blk)
			o := out[b*32 : b*32+32]
			for j := 0; j < 32; j++ {
				o[j] = d * float32(int8(blk[2+j]))
			}
		}
	case TypeQ4_0:
		for b := 0; b < n/32; b++ {
			blk := src[b*18:]
			d := h(blk)
			o := out[b*32 : b*32+32]
			for j := 0; j < 16; j++ {
				q := blk[2+j]
				o[j] = d * float32(int(q&0x0f)-8)
				o[j+16] = d * float32(int(q>>4)-8)
			}
		}
	case TypeQ4_1:
		for b := 0; b < n/32; b++ {
			blk := src[b*20:]
			d, m := h(blk), h(blk[2:])
			o := out[b*32 : b*32+32]
			for j := 0; j < 16; j++ {
				q := blk[4+j]
				o[j] = d*float32(q&0x0f) + m
				o[j+16] = d*float32(q>>4) + m
			}
		}
	case TypeQ5_0:
		for b := 0; b < n/32; b++ {
			blk := src[b*22:]
			d := h(blk)
			qh := binary.LittleEndian.Uint32(blk[2:])
			o := out[b*32 : b*32+32]
			for j := 0; j < 16; j++ {
				xh0 := byte(((qh >> uint(j)) << 4) & 0x10)
				xh1 := byte((qh >> uint(j+12)) & 0x10)
				q := blk[6+j]
				o[j] = d * float32(int((q&0x0f)|xh0)-16)
				o[j+16] = d * float32(int((q>>4)|xh1)-16)
			}
		}
	case TypeQ5_1:
		for b := 0; b < n/32; b++ {
			blk := src[b*24:]
			d, m := h(blk), h(blk[2:])
			qh := binary.LittleEndian.Uint32(blk[4:])
			o := out[b*32 : b*32+32]
			for j := 0; j < 16; j++ {
				xh0 := byte(((qh >> uint(j)) << 4) & 0x10)
				xh1 := byte((qh >> uint(j+12)) & 0x10)
				q := blk[8+j]
				o[j] = d*float32((q&0x0f)|xh0) + m
				o[j+16] = d*float32((q>>4)|xh1) + m
			}
		}
	case TypeQ4_K:
		for b := 0; b < n/256; b++ {
			blk := src[b*144:]
			d, dmin := h(blk), h(blk[2:])
			sc := blk[4:16]
			q := blk[16:144]
			o := out[b*256:]
			is := 0
			for j := 0; j < 256; j += 64 {
				s1, m1 := scaleMinK4(is, sc)
				s2, m2 := scaleMinK4(is+1, sc)
				d1, mm1 := d*float32(s1), dmin*float32(m1)
				d2, mm2 := d*float32(s2), dmin*float32(m2)
				for l := 0; l < 32; l++ {
					o[j+l] = d1*float32(q[l]&0x0f) - mm1
					o[j+32+l] = d2*float32(q[l]>>4) - mm2
				}
				q = q[32:]
				is += 2
			}
		}
	case TypeQ5_K:
		for b := 0; b < n/256; b++ {
			blk := src[b*176:]
			d, dmin := h(blk), h(blk[2:])
			sc := blk[4:16]
			qh := blk[16:48]
			ql := blk[48:176]
			o := out[b*256:]
			is := 0
			u1, u2 := byte(1), byte(2)
			for j := 0; j < 256; j += 64 {
				s1, m1 := scaleMinK4(is, sc)
				s2, m2 := scaleMinK4(is+1, sc)
				d1, mm1 := d*float32(s1), dmin*float32(m1)
				d2, mm2 := d*float32(s2), dmin*float32(m2)
				for l := 0; l < 32; l++ {
					v1 := float32(ql[l] & 0x0f)
					if qh[l]&u1 != 0 {
						v1 += 16
					}
					v2 := float32(ql[l] >> 4)
					if qh[l]&u2 != 0 {
						v2 += 16
					}
					o[j+l] = d1*v1 - mm1
					o[j+32+l] = d2*v2 - mm2
				}
				ql = ql[32:]
				is += 2
				u1 <<= 2
				u2 <<= 2
			}
		}
	case TypeQ6_K:
		for b := 0; b < n/256; b++ {
			blk := src[b*210:]
			ql := blk[0:128]
			qh := blk[128:192]
			sc := blk[192:208]
			d := h(blk[208:])
			o := out[b*256:]
			for half := 0; half < 2; half++ {
				l0, h0, s0 := ql[half*64:], qh[half*32:], sc[half*8:]
				oo := o[half*128:]
				for l := 0; l < 32; l++ {
					is := l / 16
					q1 := int((l0[l]&0x0f)|((h0[l]>>0)&3)<<4) - 32
					q2 := int((l0[l+32]&0x0f)|((h0[l]>>2)&3)<<4) - 32
					q3 := int((l0[l]>>4)|((h0[l]>>4)&3)<<4) - 32
					q4 := int((l0[l+32]>>4)|((h0[l]>>6)&3)<<4) - 32
					oo[l] = d * float32(int8(s0[is])) * float32(q1)
					oo[l+32] = d * float32(int8(s0[is+2])) * float32(q2)
					oo[l+64] = d * float32(int8(s0[is+4])) * float32(q3)
					oo[l+96] = d * float32(int8(s0[is+6])) * float32(q4)
				}
			}
		}
	default:
		panic(fmt.Sprintf("shard: unsupported tensor type %d", t))
	}
}

func scaleMinK4(j int, q []byte) (byte, byte) {
	if j < 4 {
		return q[j] & 63, q[j+4] & 63
	}
	return (q[j+4] & 0x0f) | ((q[j-4] >> 6) << 4), (q[j+4] >> 4) | ((q[j] >> 6) << 4)
}

// Weight is a 2-D weight matrix kept in its quantized form.
type Weight struct {
	Type       uint32
	Rows, Cols int
	Data       []byte
	rowBytes   int
	gpu        gpuWeight // set when the matrix lives on a graphics card
}

func newWeight(t uint32, rows, cols int, data []byte) (*Weight, error) {
	info, ok := typeInfo[t]
	if !ok {
		return nil, fmt.Errorf("unsupported tensor type %d", t)
	}
	if cols%info[0] != 0 {
		return nil, fmt.Errorf("bad row length %d for %s", cols, TypeName(t))
	}
	rb := cols / info[0] * info[1]
	if len(data) != rb*rows {
		return nil, fmt.Errorf("tensor data is %d bytes, want %d", len(data), rb*rows)
	}
	return &Weight{Type: t, Rows: rows, Cols: cols, Data: data, rowBytes: rb}, nil
}

// Row expands row r.
func (w *Weight) Row(r int, out []float32) {
	dequantRow(w.Type, w.Data[r*w.rowBytes:(r+1)*w.rowBytes], out)
}

// Vector returns a 1-D weight as float32.
func (w *Weight) Vector() []float32 {
	out := make([]float32, w.Rows*w.Cols)
	for r := 0; r < w.Rows; r++ {
		w.Row(r, out[r*w.Cols:(r+1)*w.Cols])
	}
	return out
}

func dot(a, b []float32) float32 {
	n := len(a)
	b = b[:n]
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+4 <= n; i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	for ; i < n; i++ {
		s0 += a[i] * b[i]
	}
	return s0 + s1 + s2 + s3
}

var workers = runtime.NumCPU()

// MatMul computes out[t][r] = sum_c W[r][c] * x[t][c] for T input vectors.
// Each row is expanded once and used for every input vector.
func (w *Weight) MatMul(x [][]float32, out [][]float32) {
	if w.gpu != nil {
		if w.gpu.matmul(w, x, out) == nil {
			return
		}
	}
	rows := w.Rows
	nw := workers
	if rows < 64 {
		nw = 1
	}
	chunk := (rows + nw - 1) / nw
	fused := hasFused(w.Type) && len(x) <= 4
	var xs [][]float32
	if fused {
		xs = xsums(x)
	}
	var wg sync.WaitGroup
	for g := 0; g < nw; g++ {
		lo, hi := g*chunk, min((g+1)*chunk, rows)
		if lo >= hi {
			break
		}
		wg.Add(1)
		go func(lo, hi int) {
			defer wg.Done()
			if fused {
				acc := make([]float32, len(x))
				for r := lo; r < hi; r++ {
					fusedRow(w.Type, w.Data[r*w.rowBytes:(r+1)*w.rowBytes], x, xs, acc)
					for t := range x {
						out[t][r] = acc[t]
					}
				}
				return
			}
			buf := make([]float32, w.Cols)
			for r := lo; r < hi; r++ {
				w.Row(r, buf)
				for t := range x {
					out[t][r] = dot(buf, x[t])
				}
			}
		}(lo, hi)
	}
	wg.Wait()
}
