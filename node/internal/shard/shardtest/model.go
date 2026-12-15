// Package shardtest writes tiny random GGUF models for tests of SIA's
// pooled model (a llama-architecture network with a SentencePiece vocabulary).
package shardtest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"os"
	"sort"
)

// Shape of a test model.
type Shape struct {
	Layers, Embd, Heads, HeadsKV, FF int
	Seed                             int64
}

// Default is small but has enough layers to split across several nodes.
var Default = Shape{Layers: 8, Embd: 64, Heads: 4, HeadsKV: 2, FF: 128, Seed: 7}

type tensor struct {
	name string
	dims []uint64
	typ  uint32
	data []byte
}

// Write creates the model file.
func Write(path string, s Shape) error {
	rng := rand.New(rand.NewSource(s.Seed))
	toks, scores, types := vocab()
	V := len(toks)
	E, hd := s.Embd, s.Embd/s.Heads
	qd, kvd := s.Heads*hd, s.HeadsKV*hd
	var ts []tensor
	mat := func(name string, rows, cols int, scale float64) {
		v := make([]float32, rows*cols)
		for i := range v {
			v[i] = float32(rng.NormFloat64() * scale)
		}
		ts = append(ts, tensor{name, []uint64{uint64(cols), uint64(rows)}, 8, q8(v)})
	}
	vec := func(name string, n int, base, jitter float64) {
		b := make([]byte, 0, 4*n)
		for i := 0; i < n; i++ {
			b = binary.LittleEndian.AppendUint32(b, math.Float32bits(float32(base+rng.NormFloat64()*jitter)))
		}
		ts = append(ts, tensor{name, []uint64{uint64(n)}, 0, b})
	}
	mat("token_embd.weight", V, E, 1)
	for l := 0; l < s.Layers; l++ {
		p := fmt.Sprintf("blk.%d.", l)
		vec(p+"attn_norm.weight", E, 1, 0.1)
		mat(p+"attn_q.weight", qd, E, 0.3)
		mat(p+"attn_k.weight", kvd, E, 0.3)
		mat(p+"attn_v.weight", kvd, E, 0.3)
		mat(p+"attn_output.weight", E, qd, 0.15)
		vec(p+"ffn_norm.weight", E, 1, 0.1)
		mat(p+"ffn_gate.weight", s.FF, E, 0.3)
		mat(p+"ffn_up.weight", s.FF, E, 0.3)
		mat(p+"ffn_down.weight", E, s.FF, 0.15)
	}
	vec("output_norm.weight", E, 1, 0.1)
	mat("output.weight", V, E, 0.6)

	var b bytes.Buffer
	w := func(v any) { binary.Write(&b, binary.LittleEndian, v) }
	str := func(x string) { w(uint64(len(x))); b.WriteString(x) }
	type entry struct {
		k string
		f func()
	}
	var es []entry
	addU32 := func(k string, v uint32) { es = append(es, entry{k, func() { str(k); w(uint32(4)); w(v) }}) }
	addF32 := func(k string, v float32) { es = append(es, entry{k, func() { str(k); w(uint32(6)); w(v) }}) }
	addStr := func(k, v string) { es = append(es, entry{k, func() { str(k); w(uint32(8)); str(v) }}) }
	addBool := func(k string, v bool) {
		es = append(es, entry{k, func() {
			str(k)
			w(uint32(7))
			if v {
				w(uint8(1))
			} else {
				w(uint8(0))
			}
		}})
	}
	addStr("general.architecture", "llama")
	addStr("general.name", "vyrion-test")
	addU32("general.alignment", 32)
	addU32("llama.block_count", uint32(s.Layers))
	addU32("llama.embedding_length", uint32(E))
	addU32("llama.attention.head_count", uint32(s.Heads))
	addU32("llama.attention.head_count_kv", uint32(s.HeadsKV))
	addU32("llama.feed_forward_length", uint32(s.FF))
	addU32("llama.context_length", 4096)
	addU32("llama.rope.dimension_count", uint32(hd))
	addF32("llama.rope.freq_base", 10000)
	addF32("llama.attention.layer_norm_rms_epsilon", 1e-5)
	addStr("tokenizer.ggml.model", "llama")
	addU32("tokenizer.ggml.bos_token_id", 1)
	addU32("tokenizer.ggml.eos_token_id", 2)
	addU32("tokenizer.ggml.unknown_token_id", 0)
	addBool("tokenizer.ggml.add_bos_token", true)
	es = append(es, entry{"tokenizer.ggml.tokens", func() {
		str("tokenizer.ggml.tokens")
		w(uint32(9))
		w(uint32(8))
		w(uint64(len(toks)))
		for _, t := range toks {
			str(t)
		}
	}})
	es = append(es, entry{"tokenizer.ggml.scores", func() {
		str("tokenizer.ggml.scores")
		w(uint32(9))
		w(uint32(6))
		w(uint64(len(scores)))
		for _, x := range scores {
			w(x)
		}
	}})
	es = append(es, entry{"tokenizer.ggml.token_type", func() {
		str("tokenizer.ggml.token_type")
		w(uint32(9))
		w(uint32(5))
		w(uint64(len(types)))
		for _, x := range types {
			w(x)
		}
	}})
	w(uint32(0x46554747))
	w(uint32(3))
	w(uint64(len(ts)))
	w(uint64(len(es)))
	for _, e := range es {
		e.f()
	}
	off := uint64(0)
	for _, t := range ts {
		str(t.name)
		w(uint32(len(t.dims)))
		for _, d := range t.dims {
			w(d)
		}
		w(t.typ)
		w(off)
		off += uint64(len(t.data))
		off = (off + 31) / 32 * 32
	}
	for b.Len()%32 != 0 {
		b.WriteByte(0)
	}
	for _, t := range ts {
		b.Write(t.data)
		for b.Len()%32 != 0 {
			b.WriteByte(0)
		}
	}
	return os.WriteFile(path, b.Bytes(), 0o600)
}

func q8(v []float32) []byte {
	out := make([]byte, 0, len(v)/32*34)
	for i := 0; i < len(v); i += 32 {
		blk := v[i : i+32]
		var amax float32
		for _, f := range blk {
			amax = max(amax, float32(math.Abs(float64(f))))
		}
		d := amax / 127
		hd := f16(d)
		out = binary.LittleEndian.AppendUint16(out, hd)
		df := unf16(hd)
		for _, f := range blk {
			q := 0
			if df > 0 {
				q = int(math.Round(float64(f / df)))
			}
			out = append(out, byte(int8(max(-127, min(127, q)))))
		}
	}
	return out
}

func f16(f float32) uint16 {
	b := math.Float32bits(f)
	sign := uint16(b>>16) & 0x8000
	exp := int((b>>23)&0xff) - 127 + 15
	man := b & 0x7fffff
	if exp <= 0 {
		return sign
	}
	if exp >= 31 {
		return sign | 0x7c00
	}
	return sign | uint16(exp)<<10 | uint16(man>>13)
}

func unf16(h uint16) float32 {
	exp := uint32(h>>10) & 0x1f
	if exp == 0 {
		return 0
	}
	return math.Float32frombits(uint32(h&0x8000)<<16 | (exp+112)<<23 | uint32(h&0x3ff)<<13)
}

func vocab() ([]string, []float32, []int32) {
	toks := []string{"<unk>", "<s>", "</s>"}
	types := []int32{2, 3, 3}
	for i := 0; i < 256; i++ {
		toks = append(toks, fmt.Sprintf("<0x%02X>", i))
		types = append(types, 6)
	}
	words := []string{"the", "a", "is", "of", "and", "to", "in", "SIA", "pool", "node", "model", "answer", "question", "Vyrion", "chain", "block",
		"what", "how", "why", "yes", "no", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "forty", "42"}
	sort.Strings(words)
	for _, w := range words {
		toks = append(toks, "▁"+w)
		types = append(types, 1)
	}
	for c := 'a'; c <= 'z'; c++ {
		toks = append(toks, string(c), "▁"+string(c))
		types = append(types, 1, 1)
	}
	toks = append(toks, "▁", ".", ",", "?", "!", ":", "\n")
	types = append(types, 1, 1, 1, 1, 1, 1, 1)
	scores := make([]float32, len(toks))
	for i := range scores {
		scores[i] = -float32(i) / 10
		if types[i] == 1 && len([]rune(toks[i])) > 2 {
			scores[i] += 50 // prefer whole words
		}
	}
	return toks, scores, types
}
