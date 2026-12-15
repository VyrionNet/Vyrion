package gpuminer

import (
	"encoding/binary"
	"io"
	"log/slog"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// TestMineWithOpenCL runs the real miner on whatever OpenCL device is present
// (set VYRION_OPENCL to a runtime such as POCL to test on a CPU).
func TestMineWithOpenCL(t *testing.T) {
	useFakeCL(t)
	devs, err := ListDevices(true)
	if err != nil || len(devs) == 0 {
		t.Skipf("no OpenCL device: %v", err)
	}
	t.Logf("device: %+v", devs[0])
	target := new(big.Int).Lsh(big.NewInt(1), 249) // ~1 in 128 hashes
	var mu sync.Mutex
	var found []uint32
	hdr := make([]byte, 80)
	for i := range hdr {
		hdr[i] = byte(i * 3)
	}
	m := &Miner{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	m.Source = func(dev int, round uint32) (*Work, error) {
		h := append([]byte{}, hdr...)
		h[0] = byte(round)
		return &Work{Header: h, Target: target, Height: uint64(round), Stale: func() bool { return false },
			Submit: func(n uint32) (bool, error) {
				x := append([]byte{}, h...)
				binary.LittleEndian.PutUint32(x[76:], n)
				if blockchain.HashToBig(blockchain.Hash(blockchain.PoWHash(x))).Cmp(target) > 0 {
					t.Errorf("submitted nonce %d does not meet the target", n)
				}
				mu.Lock()
				found = append(found, n)
				mu.Unlock()
				return true, nil
			}}, nil
	}
	tune := filepath.Join(t.TempDir(), "gpu-tune.json")
	if err := m.Start(Config{Devices: []int{0}, Intensity: "low", AllowCPU: true, TuneFile: tune}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(found)
		mu.Unlock()
		if n >= 3 {
			break
		}
		if st := m.Status(); st.Devices[0].State == "error" {
			t.Fatalf("device error: %s", st.Devices[0].Detail)
		}
		time.Sleep(200 * time.Millisecond)
	}
	st := m.Status()
	m.Stop()
	d := st.Devices[0]
	t.Logf("state=%s gap=%d threads=%d local=%d rate=%.0f H/s batches=%d blocks=%d hw=%d best=%.3g",
		d.State, d.LookupGap, d.Threads, d.LocalSize, d.HashRate, d.Batches, d.Blocks, d.HWErrors, d.BestDiff)
	if len(found) < 3 || d.HWErrors != 0 {
		t.Fatalf("found %d blocks, %d hardware errors", len(found), d.HWErrors)
	}
	evs, _ := m.Events(0, 0)
	kinds := map[string]int{}
	for _, e := range evs {
		kinds[e.Kind]++
	}
	t.Logf("events: %v", kinds)
	for _, k := range []string{"start", "tune", "selftest", "work", "batch", "block"} {
		if kinds[k] == 0 {
			t.Errorf("no %q event", k)
		}
	}
	if loadTune(tune, tuneKey(devs[0], "low")) == nil {
		t.Error("tuning not saved")
	}
}

// useFakeCL points the miner at testdata/fakecl.c (built with clang) unless
// VYRION_OPENCL is set or VYRION_TEST_REAL_OPENCL=1 asks for the system runtime.
func useFakeCL(t *testing.T) {
	if os.Getenv("VYRION_OPENCL") != "" || os.Getenv("VYRION_TEST_REAL_OPENCL") == "1" {
		return
	}
	clang, err := exec.LookPath("clang")
	if err != nil {
		return
	}
	so := filepath.Join(t.TempDir(), "libfakecl.so")
	if out, err := exec.Command(clang, "-shared", "-fPIC", "-O2", "-o", so, "testdata/fakecl.c", "-ldl", "-lpthread").CombinedOutput(); err != nil {
		t.Logf("could not build the stand-in OpenCL runtime: %v\n%s", err, out)
		return
	}
	t.Setenv("FAKECL_CLANG", clang)
	os.Setenv("VYRION_OPENCL", so) // read once, when OpenCL is first loaded
}
