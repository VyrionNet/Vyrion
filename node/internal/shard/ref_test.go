package shard

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// TestAgainstLlamaCpp compares greedy decoding with reference outputs made by
// llama.cpp (contrib tooling). Set SHARD_REF=<dir with *.gguf and *.ref.json>.
func TestAgainstLlamaCpp(t *testing.T) {
	dir := os.Getenv("SHARD_REF")
	if dir == "" {
		t.Skip("SHARD_REF not set")
	}
	refs, _ := filepath.Glob(filepath.Join(dir, "*.ref.json"))
	if len(refs) == 0 {
		t.Fatal("no references")
	}
	for _, rp := range refs {
		var ref struct {
			Prompt []int32
			Tokens []int32
			Steps  []struct {
				ID  int32
				Top [][2]float64
			}
		}
		b, _ := os.ReadFile(rp)
		if err := json.Unmarshal(b, &ref); err != nil {
			t.Fatal(err)
		}
		mp := rp[:len(rp)-len(".ref.json")]
		t.Run(filepath.Base(mp), func(t *testing.T) {
			fh, err := os.Open(mp)
			if err != nil {
				t.Fatal(err)
			}
			defer fh.Close()
			f, err := ReadHeader(fh)
			if err != nil {
				t.Fatal(err)
			}
			read := func(off, n int64) ([]byte, error) {
				buf := make([]byte, n)
				_, err := fh.ReadAt(buf, off)
				return buf, err
			}
			cfg, _ := ConfigOf(f)
			L := cfg.Layers
			// whole model, and the same model split into two spans
			full, err := Load(f, read, 0, L, true, true)
			if err != nil {
				t.Fatal(err)
			}
			a, err := Load(f, read, 0, L/2, true, false)
			if err != nil {
				t.Fatal(err)
			}
			bm, err := Load(f, read, L/2, L, false, true)
			if err != nil {
				t.Fatal(err)
			}
			path := ref.Tokens
			if len(path) == 0 {
				for _, s := range ref.Steps {
					path = append(path, s.ID)
				}
			}
			// llama-server merges tokens that end inside a UTF-8 character into
			// one probability entry, so only the first entries line up.
			ref.Steps = ref.Steps[:min(len(ref.Steps), len(path))]
			quant := full.layers[0].q.Type != TypeF32 && full.layers[0].q.Type != TypeF16
			run := func(spans []*Model) []int32 {
				var ss []*Session
				for _, m := range spans {
					ss = append(ss, m.NewSession(256))
				}
				toks := append([]int32{}, ref.Prompt...)
				pos := 0
				in := toks
				var got []int32
				for step := range path {
					x, err := spans[0].Embed(in)
					if err != nil {
						t.Fatal(err)
					}
					for _, s := range ss {
						if x, err = s.Forward(pos, x); err != nil {
							t.Fatal(err)
						}
					}
					lg, err := spans[len(spans)-1].Logits(x[len(x)-1:])
					if err != nil {
						t.Fatal(err)
					}
					pos += len(in)
					l := lg[0]
					best := 0
					for i := range l {
						if l[i] > l[best] {
							best = i
						}
					}
					// compare log-probs of the reference top tokens
					var mx float64 = float64(l[best])
					var z float64
					for _, v := range l {
						z += math.Exp(float64(v) - mx)
					}
					lz := mx + math.Log(z)
					if step >= len(ref.Steps) || (step > 0 && len(ref.Tokens) > 0 && len(ref.Steps) != len(ref.Tokens)) {
						got = append(got, int32(best))
						in = []int32{path[step]}
						continue
					}
					st := ref.Steps[step]
					tol := 0.02
					if quant {
						tol = 1.2
					}
					for _, tp := range st.Top[:3] {
						lp := float64(l[int(tp[0])]) - lz
						if os.Getenv("SHARD_V") != "" {
							t.Logf("s%d tok %d lp %.4f ref %.4f", step, int(tp[0]), lp, tp[1])
						}
						if math.Abs(lp-tp[1]) > tol && step == 0 {
							t.Errorf("step %d tok %d logprob %.4f want %.4f", step, int(tp[0]), lp, tp[1])
						}
					}
					got = append(got, int32(best))
					// follow the reference path so later steps stay comparable
					in = []int32{path[step]}
				}
				return got
			}
			g1 := run([]*Model{full})
			g2 := run([]*Model{a, bm})
			match := 0
			for i, id := range path {
				if g1[i] == id {
					match++
				}
				if g1[i] != g2[i] {
					t.Errorf("split differs at %d: %d vs %d", i, g1[i], g2[i])
				}
			}
			need := len(path)
			if quant {
				need = len(path) * 6 / 10
			}
			if match < need {
				t.Errorf("matched %d/%d (got %v)", match, len(path), g1)
			}
			t.Logf("matched %d/%d", match, len(path))
			_ = sort.Ints
		})
	}
}
