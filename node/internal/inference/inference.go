// Package inference talks to the local model runner. Miners generate with
// greedy decoding; validators re-run single positions to spot-check them.
package inference

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Token is one generated token with the model's probability for it.
type Token struct {
	ID   int     `json:"id"`
	Text string  `json:"t"`
	P    float64 `json:"p"`
}

// Backend is a model runner. All methods must be deterministic for a given
// model (greedy decoding), which is what makes spot-checks possible.
type Backend interface {
	ModelID() string
	Tokenize(ctx context.Context, text string) ([]int, error)
	// Generate returns up to maxTokens greedily decoded tokens.
	Generate(ctx context.Context, prompt string, maxTokens int) ([]Token, error)
	// Next returns the top candidates (highest probability first) for the
	// token following the given token ids.
	Next(ctx context.Context, ids []int) ([]Token, error)
}

// ---------------------------------------------------------------------------
// Mock backend: a deterministic toy language model for tests and dry runs.
// ---------------------------------------------------------------------------

var mockVocab = strings.Fields(`the agent network learns trades signals research yields
risk data model mesh node token value market price signal trend alpha beta sees
finds asks answers pays sends builds thinks remembers grows connects verifies
and with for from into over under fast slow deep wide new strong safe open
a an of to in on is are was be will can`)

type Mock struct {
	Model string
	// Cheat makes Generate return plausible-looking but fake tokens, to test
	// that validators catch it.
	Cheat bool
}

func (m *Mock) ModelID() string { return m.Model }

func (m *Mock) Tokenize(_ context.Context, text string) ([]int, error) {
	var ids []int
	for _, w := range strings.Fields(strings.ToLower(text)) {
		id := -1
		for i, v := range mockVocab {
			if v == w {
				id = i
				break
			}
		}
		if id < 0 {
			h := sha256.Sum256([]byte(w))
			id = int(binary.BigEndian.Uint16(h[:2])) % len(mockVocab)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (m *Mock) scores(ids []int) []Token {
	buf := []byte(m.Model)
	for _, id := range ids {
		buf = binary.BigEndian.AppendUint32(buf, uint32(id))
	}
	h := sha256.Sum256(buf)
	cands := make([]Token, 0, 5)
	seen := map[int]bool{}
	for i := 0; len(cands) < 5 && i < 16; i++ {
		id := int(binary.BigEndian.Uint16(h[i*2:i*2+2])) % len(mockVocab)
		if seen[id] {
			continue
		}
		seen[id] = true
		p := float64(h[(i+7)%32]) / 255.0 / float64(len(cands)+1)
		if len(cands) == 0 {
			p = 0.4 + float64(h[31])/255.0*0.5
		}
		cands = append(cands, Token{ID: id, Text: mockVocab[id], P: round4(p)})
	}
	sort.SliceStable(cands, func(a, b int) bool { return cands[a].P > cands[b].P })
	return cands
}

func (m *Mock) Next(_ context.Context, ids []int) ([]Token, error) {
	return m.scores(ids), nil
}

func (m *Mock) Generate(ctx context.Context, prompt string, maxTokens int) ([]Token, error) {
	ids, _ := m.Tokenize(ctx, prompt)
	out := make([]Token, 0, maxTokens)
	for i := 0; i < maxTokens; i++ {
		var t Token
		if m.Cheat {
			// Skip the real computation; emit something cheap.
			id := (len(ids) * 7) % len(mockVocab)
			t = Token{ID: id, Text: mockVocab[id], P: 0.9}
		} else {
			t = m.scores(ids)[0]
		}
		out = append(out, t)
		ids = append(ids, t.ID)
	}
	return out, nil
}

func round4(f float64) float64 {
	return float64(int64(f*10000+0.5)) / 10000
}

// Text joins token texts for display.
func Text(tokens []Token) string {
	parts := make([]string, len(tokens))
	for i, t := range tokens {
		parts[i] = t.Text
	}
	return strings.Join(parts, " ")
}

// New builds the configured backend.
func New(kind, url, modelID string) (Backend, error) {
	switch kind {
	case "mock":
		return &Mock{Model: modelID}, nil
	case "mock-cheat": // test networks only: a miner that fakes its work
		return &Mock{Model: modelID, Cheat: true}, nil
	case "llamacpp":
		return NewLlamaCpp(url, modelID), nil
	default:
		return nil, fmt.Errorf("unknown model backend %q", kind)
	}
}

// ChatMsg is one message in a chat conversation.
type ChatMsg struct {
	Role    string `json:"role"` // system | user | assistant
	Content string `json:"content"`
}

// Chatter produces free-form chat replies (agent conversations). This is
// separate from Generate, which miners use for verifiable greedy decoding.
type Chatter interface {
	Chat(ctx context.Context, msgs []ChatMsg, maxTokens int) (string, error)
}

// Usage is what one chat reply consumed, as counted by the model server.
type Usage struct {
	Prompt     int  `json:"prompt_tokens"`
	Completion int  `json:"completion_tokens"`
	Auto       bool `json:"auto,omitempty"` // automatic notice, no model ran (never billed)
}

// UsageChatter reports token usage with each reply (agents bill per token).
type UsageChatter interface {
	ChatUsage(ctx context.Context, msgs []ChatMsg, maxTokens int) (string, Usage, error)
}

// EstimateTokens is a rough count (~4 characters per token) for backends
// that don't report usage.
func EstimateTokens(s string) int { return (len(s) + 3) / 4 }

// ChatWithUsage asks c and returns the reply with its token usage.
func ChatWithUsage(ctx context.Context, c Chatter, msgs []ChatMsg, maxTokens int) (string, Usage, error) {
	if u, ok := c.(UsageChatter); ok {
		return u.ChatUsage(ctx, msgs, maxTokens)
	}
	out, err := c.Chat(ctx, msgs, maxTokens)
	var in int
	for _, m := range msgs {
		in += EstimateTokens(m.Content)
	}
	return out, Usage{Prompt: in, Completion: EstimateTokens(out)}, err
}

// Chat for the mock model: a labelled, deterministic reply.
func (m *Mock) Chat(ctx context.Context, msgs []ChatMsg, maxTokens int) (string, error) {
	out, _, err := m.ChatUsage(ctx, msgs, maxTokens)
	return out, err
}

func (m *Mock) ChatUsage(ctx context.Context, msgs []ChatMsg, maxTokens int) (string, Usage, error) {
	last := ""
	var in int
	for _, x := range msgs {
		in += EstimateTokens(x.Content)
	}
	if len(msgs) > 0 {
		last = msgs[len(msgs)-1].Content
	}
	if maxTokens > 24 {
		maxTokens = 24
	}
	toks, _ := m.Generate(ctx, last, maxTokens)
	return "(test model — start llama.cpp for real answers) " + Text(toks), Usage{Prompt: in, Completion: len(toks)}, nil
}

// Fallback chats through Primary (e.g. llama.cpp) and, when the model server
// can't be reached, answers with a clearly labelled notice instead of failing,
// so the agents preview stays usable without a GPU.
type Fallback struct {
	Primary Chatter
}

func (f Fallback) Chat(ctx context.Context, msgs []ChatMsg, maxTokens int) (string, error) {
	out, _, err := f.ChatUsage(ctx, msgs, maxTokens)
	return out, err
}

// Tokenize forwards to the primary backend when it can count tokens.
func (f Fallback) Tokenize(ctx context.Context, text string) ([]int, error) {
	if t, ok := f.Primary.(interface {
		Tokenize(context.Context, string) ([]int, error)
	}); ok {
		return t.Tokenize(ctx, text)
	}
	return nil, errors.New("no tokenizer")
}

func (f Fallback) ChatUsage(ctx context.Context, msgs []ChatMsg, maxTokens int) (string, Usage, error) {
	out, u, err := ChatWithUsage(ctx, f.Primary, msgs, maxTokens)
	if err == nil || ctx.Err() != nil {
		return out, u, err
	}
	last := ""
	if len(msgs) > 0 {
		last = msgs[len(msgs)-1].Content
	}
	if len(last) > 120 {
		last = last[:120] + "..."
	}
	return "[No AI model is running on this node, so this is an automatic reply.] " +
		"To give me a real mind, install llama.cpp and run: llama-server -m <model>.gguf --port 8080 " +
		"(or set modelurl= in vyrion.conf to a model server). I received: \"" + last + "\"", Usage{Auto: true}, nil
}
