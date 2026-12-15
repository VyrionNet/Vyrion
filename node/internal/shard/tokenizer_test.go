package shard

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestTokenizerVectors checks against llama.cpp's tokenizer test vectors.
// Set SHARD_VOCAB to llama.cpp's models directory.
func TestTokenizerVectors(t *testing.T) {
	dir := os.Getenv("SHARD_VOCAB")
	if dir == "" {
		t.Skip("SHARD_VOCAB not set")
	}
	for _, name := range []string{"llama-spm", "llama-bpe", "qwen2", "phi-3"} {
		t.Run(name, func(t *testing.T) {
			p := dir + "/ggml-vocab-" + name + ".gguf"
			fh, err := os.Open(p)
			if err != nil {
				t.Skip(err)
			}
			defer fh.Close()
			f, err := ReadHeader(fh)
			if err != nil {
				t.Fatal(err)
			}
			tk, err := NewTokenizer(f)
			if err != nil {
				t.Fatal(err)
			}
			inp, _ := os.ReadFile(p + ".inp")
			outp, _ := os.ReadFile(p + ".out")
			ins := strings.Split(string(inp), "\n__ggml_vocab_test__\n")
			outs := strings.Split(strings.TrimRight(string(outp), "\n"), "\n")
			if len(ins) != len(outs) {
				// last input ends with the separator
				ins = ins[:len(outs)]
			}
			bad := 0
			for i, in := range ins {
				var want []int32
				for _, f := range strings.Fields(outs[i]) {
					v, _ := strconv.Atoi(f)
					want = append(want, int32(v))
				}
				got := tk.Encode(in, false)
				if !eq(got, want) {
					bad++
					if bad < 6 {
						t.Errorf("%q:\n got %v\nwant %v", in, got, want)
					}
				}
				if dec := tk.Decode(got); tk.Kind == "bpe" && dec != in && strings.ToValidUTF8(in, "\uFFFD") == in {
					t.Errorf("decode %q -> %q", in, dec)
				}
			}
			t.Logf("%d/%d ok", len(ins)-bad, len(ins))
		})
	}
}

func eq(a, b []int32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
