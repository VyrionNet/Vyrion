package shard

import (
	"errors"
	"fmt"
	"math"
	"sync"
)

// Config is the shape of a model.
type Config struct {
	Arch      string  `json:"arch"`
	Layers    int     `json:"layers"`
	Embd      int     `json:"embd"`
	Heads     int     `json:"heads"`
	HeadsKV   int     `json:"heads_kv"`
	HeadDim   int     `json:"head_dim"`
	FF        int     `json:"ff"`
	Vocab     int     `json:"vocab"`
	Ctx       int     `json:"ctx"`
	RopeBase  float64 `json:"rope_base"`
	RopeDims  int     `json:"rope_dims"`
	RopeNeoX  bool    `json:"rope_neox"`
	RopeScale float64 `json:"rope_scale"` // linear position scaling (1 = none)
	Eps       float64 `json:"eps"`
	QKNorm    bool    `json:"qk_norm"` // Qwen3-style per-head norms
}

var supportedArch = map[string]bool{"llama": true, "mistral": true, "qwen2": true, "qwen3": true}

// ConfigOf reads the model shape from a GGUF header.
func ConfigOf(f *File) (Config, error) {
	a := f.Arch()
	if !supportedArch[a] {
		return Config{}, fmt.Errorf("model architecture %q is not supported for pooling (llama, mistral, qwen2, qwen3 are)", a)
	}
	c := Config{Arch: a}
	c.Layers = int(f.num(a+".block_count", 0))
	c.Embd = int(f.num(a+".embedding_length", 0))
	c.Heads = int(f.num(a+".attention.head_count", 0))
	c.HeadsKV = int(f.num(a+".attention.head_count_kv", float64(c.Heads)))
	c.FF = int(f.num(a+".feed_forward_length", 0))
	c.Ctx = int(f.num(a+".context_length", 4096))
	c.RopeBase = f.num(a+".rope.freq_base", 10000)
	c.Eps = f.num(a+".attention.layer_norm_rms_epsilon", 1e-5)
	if c.Heads == 0 || c.Embd == 0 || c.Layers == 0 {
		return Config{}, errors.New("model header is incomplete")
	}
	c.HeadDim = int(f.num(a+".attention.key_length", float64(c.Embd/c.Heads)))
	c.RopeDims = int(f.num(a+".rope.dimension_count", float64(c.HeadDim)))
	c.RopeNeoX = a == "qwen2" || a == "qwen3"
	c.RopeScale = 1
	if f.Str(a+".rope.scaling.type") == "linear" {
		if s := f.num(a+".rope.scaling.factor", 1); s > 0 {
			c.RopeScale = s
		}
	}
	if t, ok := f.Tensors["token_embd.weight"]; ok {
		c.Vocab = t.Rows()
	}
	if _, ok := f.Tensors["blk.0.attn_q_norm.weight"]; ok {
		c.QKNorm = true
	}
	if c.HeadsKV == 0 || c.Heads%c.HeadsKV != 0 || c.RopeDims > c.HeadDim || c.RopeDims%2 != 0 {
		return Config{}, errors.New("unsupported attention layout")
	}
	return c, nil
}

type layer struct {
	attnNorm, ffnNorm []float32
	q, k, v, o        *Weight
	qb, kb, vb        []float32
	qNorm, kNorm      []float32
	gate, up, down    *Weight
}

// Model is the part of a model one node runs: layers [A, B), plus the
// embedding table (first part) and/or the output head (last part).
type Model struct {
	Cfg         Config
	A, B        int
	layers      []*layer
	embd        *Weight
	outNorm     []float32
	out         *Weight
	ropeFactors []float32
	Bytes       int64
}

// Reader fetches tensor data (offset from the start of the file).
type Reader func(off int64, n int64) ([]byte, error)

// NeededTensors lists what a part needs (for downloading only those bytes).
func NeededTensors(f *File, a, b int, embed, head bool) []*TensorInfo {
	var out []*TensorInfo
	add := func(n string) {
		if t, ok := f.Tensors[n]; ok {
			out = append(out, t)
		}
	}
	for i := a; i < b; i++ {
		for _, n := range f.LayerTensors(i) {
			add(n)
		}
	}
	add("rope_freqs.weight")
	if embed {
		add("token_embd.weight")
	}
	if head {
		add("output_norm.weight")
		if _, ok := f.Tensors["output.weight"]; ok {
			add("output.weight")
		} else {
			add("token_embd.weight") // tied embeddings
		}
	}
	return out
}

// Load reads the tensors of a part and prepares it.
func Load(f *File, read Reader, a, b int, embed, head bool) (*Model, error) {
	c, err := ConfigOf(f)
	if err != nil {
		return nil, err
	}
	if a < 0 || b > c.Layers || a >= b && !(embed || head) {
		return nil, errors.New("bad layer range")
	}
	m := &Model{Cfg: c, A: a, B: b}
	get := func(name string, need bool) (*Weight, error) {
		t, ok := f.Tensors[name]
		if !ok {
			if need {
				return nil, fmt.Errorf("model is missing %s", name)
			}
			return nil, nil
		}
		data, err := read(int64(f.DataOffset+t.Offset), int64(t.Size))
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", name, err)
		}
		m.Bytes += int64(len(data))
		return newWeight(t.Type, t.Rows(), t.Cols(), data)
	}
	vec := func(name string, need bool, n int) ([]float32, error) {
		w, err := get(name, need)
		if err != nil || w == nil {
			return nil, err
		}
		v := w.Vector()
		if n > 0 && len(v) != n {
			return nil, fmt.Errorf("%s has %d values, want %d", name, len(v), n)
		}
		return v, nil
	}
	if m.ropeFactors, err = vec("rope_freqs.weight", false, c.RopeDims/2); err != nil {
		return nil, err
	}
	qd, kvd := c.Heads*c.HeadDim, c.HeadsKV*c.HeadDim
	for i := a; i < b; i++ {
		p := fmt.Sprintf("blk.%d.", i)
		L := &layer{}
		steps := []struct {
			dst  **Weight
			name string
			r, c int
		}{{&L.q, "attn_q", qd, c.Embd}, {&L.k, "attn_k", kvd, c.Embd}, {&L.v, "attn_v", kvd, c.Embd}, {&L.o, "attn_output", c.Embd, qd},
			{&L.gate, "ffn_gate", c.FF, c.Embd}, {&L.up, "ffn_up", c.FF, c.Embd}, {&L.down, "ffn_down", c.Embd, c.FF}}
		for _, s := range steps {
			w, err := get(p+s.name+".weight", true)
			if err != nil {
				return nil, err
			}
			if w.Rows != s.r || w.Cols != s.c {
				return nil, fmt.Errorf("%s%s has shape %dx%d, want %dx%d", p, s.name, w.Rows, w.Cols, s.r, s.c)
			}
			*s.dst = w
		}
		if L.attnNorm, err = vec(p+"attn_norm.weight", true, c.Embd); err != nil {
			return nil, err
		}
		if L.ffnNorm, err = vec(p+"ffn_norm.weight", true, c.Embd); err != nil {
			return nil, err
		}
		if L.qb, err = vec(p+"attn_q.bias", false, qd); err != nil {
			return nil, err
		}
		if L.kb, err = vec(p+"attn_k.bias", false, kvd); err != nil {
			return nil, err
		}
		if L.vb, err = vec(p+"attn_v.bias", false, kvd); err != nil {
			return nil, err
		}
		if c.QKNorm {
			if L.qNorm, err = vec(p+"attn_q_norm.weight", true, c.HeadDim); err != nil {
				return nil, err
			}
			if L.kNorm, err = vec(p+"attn_k_norm.weight", true, c.HeadDim); err != nil {
				return nil, err
			}
		}
		m.layers = append(m.layers, L)
	}
	if embed {
		if m.embd, err = get("token_embd.weight", true); err != nil {
			return nil, err
		}
	}
	if head {
		if m.outNorm, err = vec("output_norm.weight", true, c.Embd); err != nil {
			return nil, err
		}
		if m.out, err = get("output.weight", false); err != nil {
			return nil, err
		}
		if m.out == nil {
			if m.embd != nil {
				m.out = m.embd
			} else if m.out, err = get("token_embd.weight", true); err != nil {
				return nil, err
			}
		}
	}
	return m, nil
}

// HasEmbed / HasHead say which ends of the model this part holds.
func (m *Model) HasEmbed() bool { return m.embd != nil }
func (m *Model) HasHead() bool  { return m.out != nil }

// Embed turns tokens into hidden vectors (first part only).
func (m *Model) Embed(tokens []int32) ([][]float32, error) {
	if m.embd == nil {
		return nil, errors.New("this part has no embedding table")
	}
	out := make([][]float32, len(tokens))
	for i, t := range tokens {
		if t < 0 || int(t) >= m.embd.Rows {
			return nil, fmt.Errorf("token %d out of range", t)
		}
		out[i] = make([]float32, m.Cfg.Embd)
		m.embd.Row(int(t), out[i])
	}
	return out, nil
}

// Logits turns hidden vectors into next-token scores (last part only).
func (m *Model) Logits(x [][]float32) ([][]float32, error) {
	if m.out == nil {
		return nil, errors.New("this part has no output head")
	}
	n := make([][]float32, len(x))
	for i := range x {
		n[i] = rmsNorm(x[i], m.outNorm, m.Cfg.Eps)
	}
	out := make([][]float32, len(x))
	for i := range out {
		out[i] = make([]float32, m.out.Rows)
	}
	m.out.MatMul(n, out)
	return out, nil
}

func rmsNorm(x, w []float32, eps float64) []float32 {
	var ss float64
	for _, v := range x {
		ss += float64(v) * float64(v)
	}
	s := float32(1 / math.Sqrt(ss/float64(len(x))+eps))
	out := make([]float32, len(x))
	for i, v := range x {
		out[i] = v * s * w[i]
	}
	return out
}

// Session holds one conversation's attention cache for this part.
type Session struct {
	m      *Model
	maxCtx int
	pos    int
	k, v   [][]float32 // per layer: maxCtx * kvDim
	mu     sync.Mutex
}

// CacheBytes is the memory a session of n positions needs.
func (m *Model) CacheBytes(n int) int64 {
	return int64(len(m.layers)) * int64(n) * int64(m.Cfg.HeadsKV*m.Cfg.HeadDim) * 2 * 4
}

// NewSession makes a session for up to maxCtx positions.
func (m *Model) NewSession(maxCtx int) *Session {
	s := &Session{m: m, maxCtx: maxCtx}
	s.k = make([][]float32, len(m.layers))
	s.v = make([][]float32, len(m.layers))
	return s
}

// grow makes room in the cache for n positions (it grows in steps, so short
// conversations use little memory).
func (s *Session) grow(n int) {
	kvd := s.m.Cfg.HeadsKV * s.m.Cfg.HeadDim
	if len(s.k) == 0 || len(s.k[0]) >= n*kvd {
		return
	}
	c := min((n+255)/256*256, s.maxCtx) * kvd
	for i := range s.k {
		k := make([]float32, c)
		copy(k, s.k[i])
		s.k[i] = k
		v := make([]float32, c)
		copy(v, s.v[i])
		s.v[i] = v
	}
}

// Bytes is the cache memory the session holds now.
func (s *Session) Bytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.k) == 0 {
		return 0
	}
	return int64(len(s.k)) * int64(len(s.k[0])) * 8
}

// Truncate forgets positions from pos on.
func (s *Session) Truncate(pos int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pos >= 0 && pos < s.pos {
		s.pos = pos
	}
}

// Pos is the number of positions processed.
func (s *Session) Pos() int { return s.pos }

func (m *Model) rope(x []float32, pos int, heads int) {
	c := m.Cfg
	p := float64(pos) / c.RopeScale
	half := c.RopeDims / 2
	for i := 0; i < half; i++ {
		theta := p * math.Pow(c.RopeBase, -2*float64(i)/float64(c.RopeDims))
		if m.ropeFactors != nil {
			theta /= float64(m.ropeFactors[i])
		}
		cos, sin := float32(math.Cos(theta)), float32(math.Sin(theta))
		for hd := 0; hd < heads; hd++ {
			base := hd * c.HeadDim
			var a, b int
			if c.RopeNeoX {
				a, b = base+i, base+i+half
			} else {
				a, b = base+2*i, base+2*i+1
			}
			x0, x1 := x[a], x[b]
			x[a] = x0*cos - x1*sin
			x[b] = x0*sin + x1*cos
		}
	}
}

// Forward runs this part's layers on hidden vectors for positions pos..pos+len(x)-1.
// pos may be lower than Pos() (positions after it are forgotten, e.g. after
// rejected draft tokens), never higher.
func (s *Session) Forward(pos int, x [][]float32) ([][]float32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, c := s.m, s.m.Cfg
	T := len(x)
	if T == 0 || pos < 0 || pos > s.pos || pos+T > s.maxCtx {
		return nil, fmt.Errorf("bad positions %d+%d (session at %d, max %d)", pos, T, s.pos, s.maxCtx)
	}
	for _, v := range x {
		if len(v) != c.Embd {
			return nil, errors.New("bad hidden size")
		}
		for _, f := range v {
			if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
				return nil, errors.New("bad hidden values")
			}
		}
	}
	s.grow(pos + T)
	qd, kvd := c.Heads*c.HeadDim, c.HeadsKV*c.HeadDim
	alloc := func(n int) [][]float32 {
		o := make([][]float32, T)
		for i := range o {
			o[i] = make([]float32, n)
		}
		return o
	}
	h := make([][]float32, T)
	q, k, v, att := alloc(qd), alloc(kvd), alloc(kvd), alloc(qd)
	o, g, u, d := alloc(c.Embd), alloc(c.FF), alloc(c.FF), alloc(c.Embd)
	cur := make([][]float32, T)
	for i := range x {
		cur[i] = append([]float32(nil), x[i]...)
	}
	scale := float32(1 / math.Sqrt(float64(c.HeadDim)))
	group := c.Heads / c.HeadsKV
	for li, L := range m.layers {
		for t := range cur {
			h[t] = rmsNorm(cur[t], L.attnNorm, c.Eps)
		}
		L.q.MatMul(h, q)
		L.k.MatMul(h, k)
		L.v.MatMul(h, v)
		for t := 0; t < T; t++ {
			addBias(q[t], L.qb)
			addBias(k[t], L.kb)
			addBias(v[t], L.vb)
			if c.QKNorm {
				for hd := 0; hd < c.Heads; hd++ {
					copy(q[t][hd*c.HeadDim:], rmsNorm(q[t][hd*c.HeadDim:(hd+1)*c.HeadDim], L.qNorm, c.Eps))
				}
				for hd := 0; hd < c.HeadsKV; hd++ {
					copy(k[t][hd*c.HeadDim:], rmsNorm(k[t][hd*c.HeadDim:(hd+1)*c.HeadDim], L.kNorm, c.Eps))
				}
			}
			m.rope(q[t], pos+t, c.Heads)
			m.rope(k[t], pos+t, c.HeadsKV)
			copy(s.k[li][(pos+t)*kvd:], k[t])
			copy(s.v[li][(pos+t)*kvd:], v[t])
		}
		var wg sync.WaitGroup
		for hd := 0; hd < c.Heads; hd++ {
			wg.Add(1)
			go func(hd int) {
				defer wg.Done()
				kh := hd / group
				scores := make([]float32, pos+T)
				for t := 0; t < T; t++ {
					qv := q[t][hd*c.HeadDim : (hd+1)*c.HeadDim]
					n := pos + t + 1
					mx := float32(math.Inf(-1))
					for j := 0; j < n; j++ {
						kv := s.k[li][j*kvd+kh*c.HeadDim : j*kvd+(kh+1)*c.HeadDim]
						scores[j] = dot(qv, kv) * scale
						if scores[j] > mx {
							mx = scores[j]
						}
					}
					var sum float32
					for j := 0; j < n; j++ {
						scores[j] = float32(math.Exp(float64(scores[j] - mx)))
						sum += scores[j]
					}
					out := att[t][hd*c.HeadDim : (hd+1)*c.HeadDim]
					for i := range out {
						out[i] = 0
					}
					for j := 0; j < n; j++ {
						p := scores[j] / sum
						vv := s.v[li][j*kvd+kh*c.HeadDim : j*kvd+(kh+1)*c.HeadDim]
						for i := range out {
							out[i] += p * vv[i]
						}
					}
				}
			}(hd)
		}
		wg.Wait()
		L.o.MatMul(att, o)
		for t := 0; t < T; t++ {
			for i := range cur[t] {
				cur[t][i] += o[t][i]
			}
			h[t] = rmsNorm(cur[t], L.ffnNorm, c.Eps)
		}
		L.gate.MatMul(h, g)
		L.up.MatMul(h, u)
		for t := 0; t < T; t++ {
			for i := range g[t] {
				a := g[t][i]
				g[t][i] = a / (1 + float32(math.Exp(float64(-a)))) * u[t][i]
			}
		}
		L.down.MatMul(g, d)
		for t := 0; t < T; t++ {
			for i := range cur[t] {
				cur[t][i] += d[t][i]
			}
		}
	}
	s.pos = pos + T
	return cur, nil
}

func addBias(x, b []float32) {
	for i := range b {
		x[i] += b[i]
	}
}

// Sub is a view of layers [a, b) of this part (absolute layer numbers),
// sharing its weights; embed/head keep the ends only when asked and held.
func (m *Model) Sub(a, b int, embed, head bool) (*Model, error) {
	if a < m.A || b > m.B || a > b || (a == b && !embed && !head) {
		return nil, fmt.Errorf("layers %d-%d are not all here (this node has %d-%d)", a, b, m.A, m.B)
	}
	if embed && (m.embd == nil || a != 0) || head && (m.out == nil || b != m.Cfg.Layers) {
		return nil, errors.New("this node does not hold that end of the model")
	}
	s := &Model{Cfg: m.Cfg, A: a, B: b, layers: m.layers[a-m.A : b-m.A], ropeFactors: m.ropeFactors}
	if embed {
		s.embd = m.embd
	}
	if head {
		s.out, s.outNorm = m.out, m.outNorm
	}
	return s, nil
}

// Layers is the number of layers in this part.
func (m *Model) Layers() int { return len(m.layers) }

// LayerBytes estimates the weight bytes of one layer from a header.
func LayerBytes(f *File, i int) int64 {
	var n int64
	for _, name := range f.LayerTensors(i) {
		n += int64(f.Tensors[name].Size)
	}
	return n
}

// EndBytes is the size of the embedding table and of the output head.
func EndBytes(f *File) (embed, head int64) {
	if t, ok := f.Tensors["token_embd.weight"]; ok {
		embed = int64(t.Size)
	}
	if t, ok := f.Tensors["output.weight"]; ok {
		head = int64(t.Size)
	} else {
		head = embed
	}
	if t, ok := f.Tensors["output_norm.weight"]; ok {
		head += int64(t.Size)
	}
	return
}
