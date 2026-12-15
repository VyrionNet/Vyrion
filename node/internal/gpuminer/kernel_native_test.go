package gpuminer

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// TestKernelNative compiles scrypt.cl for the CPU with clang's OpenCL front end
// and checks its hashes and search results against the node's scrypt.
func TestKernelNative(t *testing.T) {
	clang, err := exec.LookPath("clang")
	if err != nil {
		t.Skip("clang not installed")
	}
	dir := t.TempDir()
	hdr := make([]byte, 80)
	for i := range hdr {
		hdr[i] = byte(i*7 + 3)
	}
	for _, gap := range []int{1, 2, 3, 4} {
		bin := filepath.Join(dir, fmt.Sprintf("k%d", gap))
		obj := bin + ".o"
		out, err := exec.Command(clang, "-x", "cl", "-cl-std=CL1.2", "-Xclang", "-finclude-default-header",
			"-target", "x86_64-unknown-linux-gnu", fmt.Sprintf("-DLOOKUP_GAP=%d", gap), "-O2", "-c", "-o", obj, "scrypt.cl").CombinedOutput()
		if err != nil {
			t.Fatalf("compile gap %d: %v\n%s", gap, err, out)
		}
		if out, err := exec.Command(clang, "-O2", "-o", bin, "testdata/native_harness.c", obj).CombinedOutput(); err != nil {
			t.Fatalf("link: %v\n%s", err, out)
		}
		var in bytes.Buffer
		for _, w := range headerWords(hdr) {
			fmt.Fprintf(&in, "%x ", w)
		}
		for _, w := range midstate(hdr) {
			fmt.Fprintf(&in, "%x ", w)
		}
		run := func(args ...string) string {
			c := exec.Command(bin, args...)
			c.Stdin = bytes.NewReader(in.Bytes())
			o, err := c.Output()
			if err != nil {
				t.Fatalf("harness: %v", err)
			}
			return string(o)
		}
		const base, n = 1000, 24
		lines := strings.Fields(run("h", fmt.Sprint(base), fmt.Sprint(n)))
		for i, l := range lines {
			h := append([]byte{}, hdr...)
			binary.LittleEndian.PutUint32(h[76:], uint32(base+i))
			want := blockchain.PoWHash(h)
			if l != hex.EncodeToString(want[:]) {
				t.Fatalf("gap %d nonce %d: kernel %s, node %x", gap, base+i, l, want)
			}
		}
		// Search with a target that roughly 1/4 of hashes meet.
		target := new(big.Int).Lsh(big.NewInt(1), 254)
		thi, tlo := splitTarget(target)
		res := strings.Fields(strings.Split(run("s", fmt.Sprint(base), fmt.Sprint(n), fmt.Sprint(thi), fmt.Sprint(tlo)), "\n")[0])
		want := 0
		for i := 0; i < n; i++ {
			h := append([]byte{}, hdr...)
			binary.LittleEndian.PutUint32(h[76:], uint32(base+i))
			if blockchain.HashToBig(blockchain.Hash(blockchain.PoWHash(h))).Cmp(target) <= 0 {
				want++
			}
		}
		if res[0] != fmt.Sprint(want) || want == 0 {
			t.Fatalf("gap %d: search found %s, expected %d", gap, res[0], want)
		}
	}
	_ = os.Remove
}
