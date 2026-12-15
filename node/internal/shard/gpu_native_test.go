package shard

import (
	"encoding/binary"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

// TestGPUKernelsNative compiles matvec.cl for the CPU with clang's OpenCL
// front end and checks every kernel against the Go implementation.
func TestGPUKernelsNative(t *testing.T) {
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang not installed")
	}
	dir := t.TempDir()
	obj := filepath.Join(dir, "mv.o")
	if out, err := exec.Command(clang, "-x", "cl", "-cl-std=CL1.2", "-Xclang", "-finclude-default-header", "-target", "x86_64-unknown-linux-gnu", "-O2", "-c", "-o", obj, "matvec.cl").CombinedOutput(); err != nil {
		t.Fatalf("compile: %v\n%s", err, out)
	}
	bin := filepath.Join(dir, "mv")
	if out, err := exec.Command(clang, "-O2", "-o", bin, "testdata/mv_harness.c", obj).CombinedOutput(); err != nil {
		t.Fatalf("link: %v\n%s", err, out)
	}
	for typ, kern := range gpuKernel {
		info := typeInfo[typ]
		rows, cols, T := 37, 512, 3
		data := make([]byte, rows*cols/info[0]*info[1])
		rand.Read(data)
		w, _ := newWeight(typ, rows, cols, data)
		// keep f16 scales in a sane range
		buf := make([]float32, cols)
		for r := 0; r < rows; r++ {
			for b := 0; b < cols/info[0]; b++ {
				o := r*w.rowBytes + b*info[1]
				switch typ {
				case TypeQ6_K:
					data[o+209] &= 0x3b
				case TypeQ4_K, TypeQ5_K:
					data[o+1] &= 0x3b
					data[o+3] &= 0x3b
				case TypeF16:
					for i := 1; i < info[1]; i += 2 {
						data[o+i] &= 0x3b
					}
				default:
					data[o+1] &= 0x3b
				}
			}
		}
		x := make([][]float32, T)
		xb := make([]byte, 0, T*cols*4)
		for i := range x {
			x[i] = make([]float32, cols)
			for c := range x[i] {
				x[i][c] = rand.Float32()*2 - 1
				xb = binary.LittleEndian.AppendUint32(xb, math.Float32bits(x[i][c]))
			}
		}
		wp, xp, yp := filepath.Join(dir, "w"), filepath.Join(dir, "x"), filepath.Join(dir, "y")
		os.WriteFile(wp, data, 0o600)
		os.WriteFile(xp, xb, 0o600)
		if out, err := exec.Command(bin, kern, wp, xp, yp, strconv.Itoa(cols), strconv.Itoa(w.rowBytes), strconv.Itoa(rows), strconv.Itoa(T)).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", kern, err, out)
		}
		yb, _ := os.ReadFile(yp)
		for r := 0; r < rows; r++ {
			w.Row(r, buf)
			for k := 0; k < T; k++ {
				want := dot(buf, x[k])
				got := math.Float32frombits(binary.LittleEndian.Uint32(yb[4*(k*rows+r):]))
				if d := float64(got - want); d*d > 1e-6*(1+float64(want*want)) {
					t.Fatalf("%s row %d t %d: got %g want %g", kern, r, k, got, want)
				}
			}
		}
	}
}
