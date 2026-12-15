package shard

import (
	"container/heap"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Token types (llama.cpp's tokenizer.ggml.token_type values).
const (
	tokNormal      = 1
	tokUnknown     = 2
	tokControl     = 3
	tokUserDefined = 4
	tokUnused      = 5
	tokByte        = 6
)

// Tokenizer turns text into token ids and back, for the two tokenizer kinds the
// supported models use: SentencePiece (llama 2, mistral) and byte-level BPE
// (llama 3, qwen 2/3).
type Tokenizer struct {
	Kind         string // "spm" or "bpe"
	Pre          string // BPE pre-tokenizer ("llama-bpe", "qwen2", ...)
	tokens       []string
	scores       []float32
	types        []int32
	ids          map[string]int32
	ranks        map[[2]string]int
	userDef      []int32 // user-defined tokens, matched in text even without special parsing
	spacePre     bool
	digits       int // \p{N}{1,digits} in the pre-tokenizer
	ignoreMerges bool
	BOS, EOS     int32
	AddBOS       bool
	Template     string // chat template text (only used to pick the format)
	byteTok      [256]int32
	stops        map[int32]bool
}

var errNoTokenizer = errors.New("model has no supported tokenizer")

// NewTokenizer reads the tokenizer from a model file's header.
func NewTokenizer(f *File) (*Tokenizer, error) {
	model := f.Str("tokenizer.ggml.model")
	toks, _ := f.Meta["tokenizer.ggml.tokens"].([]string)
	if len(toks) == 0 {
		return nil, errNoTokenizer
	}
	t := &Tokenizer{tokens: toks, ids: make(map[string]int32, len(toks)), Pre: f.Str("tokenizer.ggml.pre"), Template: f.Str("tokenizer.chat_template")}
	if s, ok := f.Meta["tokenizer.ggml.scores"].([]float32); ok && len(s) == len(toks) {
		t.scores = s
	} else {
		t.scores = make([]float32, len(toks))
	}
	if ty, ok := f.Meta["tokenizer.ggml.token_type"].([]int32); ok && len(ty) == len(toks) {
		t.types = ty
	} else {
		t.types = make([]int32, len(toks))
		for i := range t.types {
			t.types[i] = tokNormal
		}
	}
	for i, s := range toks {
		if _, dup := t.ids[s]; !dup {
			t.ids[s] = int32(i)
		}
		if t.types[i] == tokUserDefined && s != "" {
			t.userDef = append(t.userDef, int32(i))
		}
	}
	for i := range t.byteTok {
		t.byteTok[i] = -1
	}
	t.BOS, t.EOS = -1, -1
	if v, ok := f.Meta["tokenizer.ggml.bos_token_id"]; ok {
		t.BOS = int32(toInt(v))
	}
	if v, ok := f.Meta["tokenizer.ggml.eos_token_id"]; ok {
		t.EOS = int32(toInt(v))
	}
	switch model {
	case "llama":
		t.Kind = "spm"
		t.spacePre = true
		if b, ok := f.Meta["tokenizer.ggml.add_space_prefix"].(bool); ok {
			t.spacePre = b
		}
		t.AddBOS = true
		for i := 0; i < 256; i++ {
			if id, ok := t.ids[fmt.Sprintf("<0x%02X>", i)]; ok {
				t.byteTok[i] = id
			}
		}
	case "gpt2":
		t.Kind = "bpe"
		merges, _ := f.Meta["tokenizer.ggml.merges"].([]string)
		if len(merges) == 0 {
			return nil, errors.New("BPE tokenizer without merges")
		}
		t.ranks = make(map[[2]string]int, len(merges))
		for i, m := range merges {
			a, b, ok := strings.Cut(m, " ")
			if !ok {
				continue
			}
			k := [2]string{a, b}
			if _, dup := t.ranks[k]; !dup {
				t.ranks[k] = i
			}
		}
		switch t.Pre {
		case "llama-bpe", "llama3", "llama-v3", "smaug-bpe", "dbrx", "falcon3", "pixtral", "":
			t.digits = 3
			t.ignoreMerges = t.Pre == "llama-bpe" || t.Pre == "llama3" || t.Pre == "llama-v3" || t.Pre == ""
		case "qwen2", "qwen35", "deepseek-r1-qwen", "megrez", "hunyuan":
			t.digits = 1
		default:
			return nil, fmt.Errorf("unsupported pre-tokenizer %q", t.Pre)
		}
		t.AddBOS = false
		if t.Pre != "qwen2" && t.Pre != "deepseek-r1-qwen" && t.BOS >= 0 {
			t.AddBOS = true // llama 3 starts with <|begin_of_text|>
		}
		for b := 0; b < 256; b++ {
			if id, ok := t.ids[string(byteRune[b])]; ok {
				t.byteTok[b] = id
			}
		}
	default:
		return nil, fmt.Errorf("unsupported tokenizer %q", model)
	}
	if b, ok := f.Meta["tokenizer.ggml.add_bos_token"].(bool); ok {
		t.AddBOS = b
	}
	t.stops = map[int32]bool{}
	if t.EOS >= 0 {
		t.stops[t.EOS] = true
	}
	for _, s := range []string{"<|eot_id|>", "<|eom_id|>", "<|im_end|>", "<|end_of_text|>", "<|endoftext|>", "</s>", "<|end|>"} {
		if id, ok := t.ids[s]; ok && t.types[id] != tokNormal {
			t.stops[id] = true
		}
	}
	return t, nil
}

func toInt(v any) int64 {
	switch x := v.(type) {
	case uint32:
		return int64(x)
	case int32:
		return int64(x)
	case uint64:
		return int64(x)
	case int64:
		return x
	case uint16:
		return int64(x)
	case uint8:
		return int64(x)
	}
	return -1
}

// Vocab is the vocabulary size.
func (t *Tokenizer) Vocab() int { return len(t.tokens) }

// IsStop reports whether a token ends generation.
func (t *Tokenizer) IsStop(id int32) bool { return t.stops[id] }

// Special returns the id of a special (control) token by its text.
func (t *Tokenizer) Special(s string) (int32, bool) {
	id, ok := t.ids[s]
	if !ok || t.types[id] == tokNormal {
		return 0, false
	}
	return id, true
}

// Encode tokenizes plain text. Control tokens written in the text are NOT
// recognized (so text from users or other agents cannot inject them); the
// vocabulary's user-defined tokens are, as llama.cpp does.
func (t *Tokenizer) Encode(text string, addBOS bool) []int32 {
	var out []int32
	if addBOS && t.BOS >= 0 {
		out = append(out, t.BOS)
	}
	prevSpecial := true
	for _, fr := range t.partition(text) {
		if fr.tok >= 0 {
			out = append(out, fr.tok)
			prevSpecial = true
			continue
		}
		if t.Kind == "spm" {
			s := fr.text
			if t.spacePre && prevSpecial {
				s = " " + s
			}
			out = t.spm(strings.ReplaceAll(s, " ", "▁"), out)
		} else {
			for _, w := range t.preSplit(fr.text) {
				out = t.bpe(w, out)
			}
		}
		prevSpecial = false
	}
	return out
}

type fragment struct {
	text string
	tok  int32
}

func (t *Tokenizer) partition(text string) []fragment {
	if text == "" {
		return nil
	}
	frs := []fragment{{text: text, tok: -1}}
	for _, id := range t.userDef {
		s := t.tokens[id]
		var next []fragment
		for _, fr := range frs {
			if fr.tok >= 0 || !strings.Contains(fr.text, s) {
				next = append(next, fr)
				continue
			}
			rest := fr.text
			for {
				i := strings.Index(rest, s)
				if i < 0 {
					break
				}
				if i > 0 {
					next = append(next, fragment{text: rest[:i], tok: -1})
				}
				next = append(next, fragment{tok: id})
				rest = rest[i+len(s):]
			}
			if rest != "" {
				next = append(next, fragment{text: rest, tok: -1})
			}
		}
		frs = next
	}
	return frs
}

// ---- SentencePiece (bigram merging by score) ----

type spmSym struct {
	prev, next int
	text       string
}

type bigram struct {
	left, right int
	score       float32
	rank        int
	size        int
}

type bigramQ []bigram

func (q bigramQ) Len() int { return len(q) }
func (q bigramQ) Less(i, j int) bool {
	if q[i].score != q[j].score {
		return q[i].score > q[j].score
	}
	return q[i].left < q[j].left
}
func (q bigramQ) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *bigramQ) Push(x any)   { *q = append(*q, x.(bigram)) }
func (q *bigramQ) Pop() any {
	o := *q
	x := o[len(o)-1]
	*q = o[:len(o)-1]
	return x
}

func (t *Tokenizer) spm(text string, out []int32) []int32 {
	var syms []spmSym
	for i := 0; i < len(text); {
		_, n := utf8.DecodeRuneInString(text[i:])
		syms = append(syms, spmSym{prev: len(syms) - 1, next: len(syms) + 1, text: text[i : i+n]})
		i += n
	}
	if len(syms) == 0 {
		return out
	}
	syms[len(syms)-1].next = -1
	q := &bigramQ{}
	try := func(l, r int) {
		if l < 0 || r < 0 {
			return
		}
		s := syms[l].text + syms[r].text
		id, ok := t.ids[s]
		if !ok {
			return
		}
		heap.Push(q, bigram{left: l, right: r, score: t.scores[id], size: len(s)})
	}
	for i := 1; i < len(syms); i++ {
		try(i-1, i)
	}
	for q.Len() > 0 {
		b := heap.Pop(q).(bigram)
		l, r := &syms[b.left], &syms[b.right]
		if l.text == "" || r.text == "" || len(l.text)+len(r.text) != b.size {
			continue // outdated
		}
		l.text += r.text
		r.text = ""
		l.next = r.next
		if r.next >= 0 {
			syms[r.next].prev = b.left
		}
		try(l.prev, b.left)
		try(b.left, l.next)
	}
	for i := 0; i >= 0; i = syms[i].next {
		s := syms[i].text
		if id, ok := t.ids[s]; ok {
			out = append(out, id)
			continue
		}
		for j := 0; j < len(s); j++ {
			if id := t.byteTok[s[j]]; id >= 0 {
				out = append(out, id)
			} else if t.ids["<unk>"] > 0 {
				out = append(out, t.ids["<unk>"])
			}
		}
	}
	return out
}

// ---- byte-level BPE ----

var byteRune [256]rune
var runeByte = map[rune]byte{}

func init() {
	n := 0
	for b := 0; b < 256; b++ {
		if (b >= 33 && b <= 126) || (b >= 161 && b <= 172) || (b >= 174 && b <= 255) {
			byteRune[b] = rune(b)
		} else {
			byteRune[b] = rune(256 + n)
			n++
		}
		runeByte[byteRune[b]] = byte(b)
	}
}

func isL(r rune) bool  { return unicode.IsLetter(r) }
func isN(r rune) bool  { return unicode.IsNumber(r) }
func isS(r rune) bool  { return unicode.IsSpace(r) }
func isNL(r rune) bool { return r == '\r' || r == '\n' }

// preSplit implements the llama 3 / qwen 2 pre-tokenizer regex:
//
//	(?i:'s|'t|'re|'ve|'m|'ll|'d)|[^\r\n\p{L}\p{N}]?\p{L}+|\p{N}{1,k}| ?[^\s\p{L}\p{N}]+[\r\n]*|\s*[\r\n]+|\s+(?!\S)|\s+
func (t *Tokenizer) preSplit(text string) []string {
	rs := []rune(text)
	n := len(rs)
	var out []string
	at := func(i int) rune {
		if i < n {
			return rs[i]
		}
		return -1
	}
	for i := 0; i < n; {
		c := rs[i]
		end := -1
		// contractions
		if c == '\'' && i+1 < n {
			c1 := unicode.ToLower(rs[i+1])
			if c1 == 's' || c1 == 't' || c1 == 'm' || c1 == 'd' {
				end = i + 2
			} else if i+2 < n {
				c2 := unicode.ToLower(rs[i+2])
				if (c1 == 'r' && c2 == 'e') || (c1 == 'v' && c2 == 'e') || (c1 == 'l' && c2 == 'l') {
					end = i + 3
				}
			}
		}
		// [^\r\n\p{L}\p{N}]?\p{L}+
		if end < 0 {
			j := i
			if !isNL(c) && !isL(c) && !isN(c) && isL(at(i+1)) {
				j++
			}
			if isL(at(j)) {
				for j < n && isL(rs[j]) {
					j++
				}
				end = j
			}
		}
		// \p{N}{1,k}
		if end < 0 && isN(c) {
			j := i
			for j < n && isN(rs[j]) && j-i < t.digits {
				j++
			}
			end = j
		}
		// ' ?[^\s\p{L}\p{N}]+[\r\n]*'
		if end < 0 {
			j := i
			if c == ' ' {
				j++
			}
			k := j
			for k < n && !isS(rs[k]) && !isL(rs[k]) && !isN(rs[k]) {
				k++
			}
			if k > j {
				for k < n && isNL(rs[k]) {
					k++
				}
				end = k
			}
		}
		if end < 0 && isS(c) {
			j := i
			for j < n && isS(rs[j]) {
				j++
			}
			// \s*[\r\n]+
			last := -1
			for k := j - 1; k >= i; k-- {
				if isNL(rs[k]) {
					last = k
					break
				}
			}
			switch {
			case last >= 0:
				end = last + 1
			case j == n: // \s+(?!\S) at the end
				end = j
			case j-1 > i: // \s+(?!\S): leave one space for the next word
				end = j - 1
			default:
				end = j
			}
		}
		if end <= i {
			end = i + 1
		}
		out = append(out, string(rs[i:end]))
		i = end
	}
	return out
}

func (t *Tokenizer) bpe(word string, out []int32) []int32 {
	var sb strings.Builder
	for i := 0; i < len(word); i++ {
		sb.WriteRune(byteRune[word[i]])
	}
	w := sb.String()
	if t.ignoreMerges {
		if id, ok := t.ids[w]; ok {
			return append(out, id)
		}
	}
	var syms []string
	for _, r := range w {
		syms = append(syms, string(r))
	}
	// Simple O(n^2) merge loop; words are short (pre-split).
	for len(syms) > 1 {
		best, bi := -1, -1
		for i := 0; i+1 < len(syms); i++ {
			if r, ok := t.ranks[[2]string{syms[i], syms[i+1]}]; ok && (best < 0 || r < best) {
				best, bi = r, i
			}
		}
		if bi < 0 {
			break
		}
		syms[bi] += syms[bi+1]
		syms = append(syms[:bi+1], syms[bi+2:]...)
	}
	for _, s := range syms {
		if id, ok := t.ids[s]; ok {
			out = append(out, id)
			continue
		}
		for _, r := range s {
			if b, ok := runeByte[r]; ok && t.byteTok[b] >= 0 {
				out = append(out, t.byteTok[b])
			}
		}
	}
	return out
}

// ---- decoding ----

// Piece returns the bytes a token stands for (control tokens give nothing).
func (t *Tokenizer) Piece(id int32) []byte {
	if id < 0 || int(id) >= len(t.tokens) {
		return nil
	}
	s := t.tokens[id]
	switch t.types[id] {
	case tokControl, tokUnknown, tokUnused:
		return nil
	case tokByte:
		if len(s) == 6 && strings.HasPrefix(s, "<0x") {
			if v, err := strconv.ParseUint(s[3:5], 16, 8); err == nil {
				return []byte{byte(v)}
			}
		}
	case tokUserDefined:
		return []byte(s)
	}
	if t.Kind == "spm" {
		return []byte(strings.ReplaceAll(s, "▁", " "))
	}
	b := make([]byte, 0, len(s))
	for _, r := range s {
		if x, ok := runeByte[r]; ok {
			b = append(b, x)
		} else {
			b = utf8.AppendRune(b, r)
		}
	}
	return b
}

// Decode joins the pieces of a token sequence.
func (t *Tokenizer) Decode(ids []int32) string {
	var b []byte
	for _, id := range ids {
		b = append(b, t.Piece(id)...)
	}
	return strings.ToValidUTF8(string(b), "�")
}

// ---- chat formats ----

// ChatMsg is one message of a conversation.
type ChatMsg struct {
	Role    string // system, user, assistant
	Content string
}

// ChatFormat names the prompt format the model was trained with.
func (t *Tokenizer) ChatFormat() string {
	_, im := t.Special("<|im_start|>")
	_, hdr := t.Special("<|start_header_id|>")
	switch {
	case strings.Contains(t.Template, "<|start_header_id|>") || (hdr && !strings.Contains(t.Template, "<|im_start|>")):
		return "llama3"
	case strings.Contains(t.Template, "<|im_start|>") || im:
		return "chatml"
	case strings.Contains(t.Template, "[INST]"):
		return "mistral"
	}
	return "plain"
}

// Chat builds the token sequence of a conversation, ending where the
// assistant's reply begins. Message text is encoded as plain text, so special
// tokens typed in a message are not special.
func (t *Tokenizer) Chat(msgs []ChatMsg) []int32 {
	var out []int32
	sp := func(s string) {
		if id, ok := t.Special(s); ok {
			out = append(out, id)
		} else {
			out = append(out, t.Encode(s, false)...)
		}
	}
	txt := func(s string) { out = append(out, t.Encode(s, false)...) }
	switch t.ChatFormat() {
	case "llama3":
		if t.BOS >= 0 {
			out = append(out, t.BOS)
		}
		for _, m := range msgs {
			sp("<|start_header_id|>")
			txt(m.Role)
			sp("<|end_header_id|>")
			txt("\n\n" + strings.TrimSpace(m.Content))
			sp("<|eot_id|>")
		}
		sp("<|start_header_id|>")
		txt("assistant")
		sp("<|end_header_id|>")
		txt("\n\n")
	case "chatml":
		for _, m := range msgs {
			sp("<|im_start|>")
			txt(m.Role + "\n" + m.Content)
			sp("<|im_end|>")
			txt("\n")
		}
		sp("<|im_start|>")
		txt("assistant\n")
	case "mistral":
		sys := ""
		first := true
		for _, m := range msgs {
			switch m.Role {
			case "system":
				sys += m.Content + "\n\n"
			case "user":
				if first && t.BOS >= 0 {
					out = append(out, t.BOS)
				}
				first = false
				sp("[INST]")
				txt(" " + sys + m.Content + " ")
				sp("[/INST]")
				sys = ""
			case "assistant":
				txt(" " + m.Content)
				if t.EOS >= 0 {
					out = append(out, t.EOS)
				}
			}
		}
	default:
		if t.AddBOS && t.BOS >= 0 {
			out = append(out, t.BOS)
		}
		var b strings.Builder
		for _, m := range msgs {
			fmt.Fprintf(&b, "%s: %s\n", strings.ToUpper(m.Role[:1])+m.Role[1:], m.Content)
		}
		b.WriteString("Assistant:")
		txt(b.String())
	}
	return out
}
