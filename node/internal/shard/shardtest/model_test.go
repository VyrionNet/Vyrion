package shardtest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vyrion-network/vyrion-node/internal/shard"
)

func TestWrite(t *testing.T) {
	p := filepath.Join(t.TempDir(), "m.gguf")
	if err := Write(p, Default); err != nil {
		t.Fatal(err)
	}
	fh, _ := os.Open(p)
	defer fh.Close()
	f, err := shard.ReadHeader(fh)
	if err != nil {
		t.Fatal(err)
	}
	tk, err := shard.NewTokenizer(f)
	if err != nil {
		t.Fatal(err)
	}
	ids := tk.Encode("what is the answer? forty two", true)
	if tk.Decode(ids) != " what is the answer? forty two" {
		t.Fatalf("%v %q", ids, tk.Decode(ids))
	}
	m, err := shard.Load(f, func(off, n int64) ([]byte, error) { b := make([]byte, n); _, err := fh.ReadAt(b, off); return b, err }, 0, Default.Layers, true, true)
	if err != nil {
		t.Fatal(err)
	}
	x, _ := m.Embed(ids)
	y, err := m.NewSession(64).Forward(0, x)
	if err != nil {
		t.Fatal(err)
	}
	lg, _ := m.Logits(y[len(y)-1:])
	top := shard.TopK(lg[0], 3)
	t.Logf("top %v", top)
	if top[0].Logit-top[1].Logit <= 0 {
		t.Fatal("flat")
	}
}
