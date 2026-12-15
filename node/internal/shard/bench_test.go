package shard

import (
	"math/rand"
	"testing"
)

func benchW(b *testing.B, typ uint32, rows, cols int) {
	info := typeInfo[typ]
	data := make([]byte, rows*cols/info[0]*info[1])
	rand.Read(data)
	// keep scales finite: zero the f16 scale bytes' exponent high bits is overkill; NaNs don't slow us
	w, err := newWeight(typ, rows, cols, data)
	if err != nil {
		b.Fatal(err)
	}
	x := [][]float32{make([]float32, cols)}
	out := [][]float32{make([]float32, rows)}
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w.MatMul(x, out)
	}
}

func BenchmarkQ4K(b *testing.B) { benchW(b, TypeQ4_K, 4096, 4096) }
func BenchmarkQ8(b *testing.B)  { benchW(b, TypeQ8_0, 4096, 4096) }
func BenchmarkQ6K(b *testing.B) { benchW(b, TypeQ6_K, 4096, 4096) }
func BenchmarkF16(b *testing.B) { benchW(b, TypeF16, 4096, 4096) }

func TestFusedMatchesExpanded(t *testing.T) {
	for _, typ := range []uint32{TypeQ4_K, TypeQ8_0, TypeQ6_K, TypeQ5_K, TypeQ4_0} {
		info := typeInfo[typ]
		rows, cols := 8, 512
		data := make([]byte, rows*cols/info[0]*info[1])
		rand.Read(data)
		// sane f16 scales: set every f16 scale to small values by masking exponent bits
		w, _ := newWeight(typ, rows, cols, data)
		bs := info[1]
		for r := 0; r < rows; r++ {
			for b := 0; b < cols/info[0]; b++ {
				o := r*w.rowBytes + b*bs
				switch typ {
				case TypeQ6_K:
					data[o+209] &= 0x3b
				case TypeQ4_K, TypeQ5_K:
					data[o+1] &= 0x3b
					data[o+3] &= 0x3b
				default:
					data[o+1] &= 0x3b
				}
			}
		}
		x := [][]float32{make([]float32, cols), make([]float32, cols)}
		for i := range x[0] {
			x[0][i] = rand.Float32() - 0.5
			x[1][i] = rand.Float32() - 0.5
		}
		acc := make([]float32, 2)
		buf := make([]float32, cols)
		xs := xsums(x)
		for r := 0; r < rows; r++ {
			fusedRow(typ, data[r*w.rowBytes:(r+1)*w.rowBytes], x, xs, acc)
			w.Row(r, buf)
			for k := range x {
				want := dot(buf, x[k])
				if d := acc[k] - want; d*d > 1e-6*(1+want*want) {
					t.Errorf("%s row %d: fused %g want %g", TypeName(typ), r, acc[k], want)
				}
			}
		}
	}
}
