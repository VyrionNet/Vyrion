package inference

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"time"
)

// LlamaCpp talks to a local llama.cpp server (`llama-server -m model.gguf`).
// It uses token-id prompts, temperature 0 (greedy) and n_probs, so a validator
// can re-run any single position and compare.
//
// llama.cpp has changed its probability field names across versions
// ("probs"/"prob" vs "top_logprobs"/"logprob"); both are handled.
type LlamaCpp struct {
	URL    string
	Model  string
	Client *http.Client
	// ChatModel is sent as "model" in chat requests (needed by Ollama).
	ChatModel string
}

func NewLlamaCpp(url, modelID string) *LlamaCpp {
	return &LlamaCpp{URL: url, Model: modelID, Client: &http.Client{Timeout: 5 * time.Minute}}
}

func (l *LlamaCpp) ModelID() string { return l.Model }

func (l *LlamaCpp) post(ctx context.Context, path string, body any, out any) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.URL+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := l.Client.Do(req)
	if err != nil {
		return fmt.Errorf("model server unreachable at %s: %w", l.URL, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("model server %s: %s", resp.Status, truncate(string(data), 300))
	}
	return json.Unmarshal(data, out)
}

func (l *LlamaCpp) Tokenize(ctx context.Context, text string) ([]int, error) {
	var r struct {
		Tokens []int `json:"tokens"`
	}
	if err := l.post(ctx, "/tokenize", map[string]any{"content": text}, &r); err != nil {
		return nil, err
	}
	return r.Tokens, nil
}

func (l *LlamaCpp) completion(ctx context.Context, prompt any, n int, nProbs int) ([]map[string]any, error) {
	req := map[string]any{
		"prompt":       prompt,
		"n_predict":    n,
		"temperature":  0,
		"top_k":        1,
		"seed":         0,
		"n_probs":      nProbs,
		"cache_prompt": true,
		"stream":       false,
	}
	var r struct {
		Probs []map[string]any `json:"completion_probabilities"`
	}
	if err := l.post(ctx, "/completion", req, &r); err != nil {
		return nil, err
	}
	return r.Probs, nil
}

func num(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		if v, ok := m[k].(float64); ok {
			return v, true
		}
	}
	return 0, false
}

func str(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok {
			return v
		}
	}
	return ""
}

// candidate parses one entry of a top-probabilities list.
func candidate(m map[string]any) Token {
	id, _ := num(m, "id")
	p, ok := num(m, "prob")
	if !ok {
		if lp, ok2 := num(m, "logprob"); ok2 {
			p = math.Exp(lp)
		}
	}
	return Token{ID: int(id), Text: str(m, "token", "tok_str"), P: round4(p)}
}

func tops(entry map[string]any) []Token {
	var list []any
	for _, k := range []string{"top_logprobs", "probs", "top_probs"} {
		if v, ok := entry[k].([]any); ok {
			list = v
			break
		}
	}
	out := make([]Token, 0, len(list))
	for _, x := range list {
		if m, ok := x.(map[string]any); ok {
			out = append(out, candidate(m))
		}
	}
	return out
}

func (l *LlamaCpp) Generate(ctx context.Context, prompt string, maxTokens int) ([]Token, error) {
	ids, err := l.Tokenize(ctx, prompt)
	if err != nil {
		return nil, err
	}
	probs, err := l.completion(ctx, ids, maxTokens, 5)
	if err != nil {
		return nil, err
	}
	out := make([]Token, 0, len(probs))
	for _, e := range probs {
		t := candidate(e)
		if t.Text == "" { // older servers: chosen token is first in the list
			if ts := tops(e); len(ts) > 0 {
				t = ts[0]
			}
		}
		if t.P == 0 {
			for _, c := range tops(e) {
				if c.ID == t.ID || c.Text == t.Text {
					t.P = c.P
					break
				}
			}
		}
		out = append(out, t)
	}
	return out, nil
}

func (l *LlamaCpp) Next(ctx context.Context, ids []int) ([]Token, error) {
	probs, err := l.completion(ctx, ids, 1, 5)
	if err != nil {
		return nil, err
	}
	if len(probs) == 0 {
		return nil, fmt.Errorf("model returned no probabilities")
	}
	return tops(probs[0]), nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Chat uses llama.cpp's OpenAI-compatible endpoint, which applies the
// model's own chat template.
func (l *LlamaCpp) Chat(ctx context.Context, msgs []ChatMsg, maxTokens int) (string, error) {
	out, _, err := l.ChatUsage(ctx, msgs, maxTokens)
	return out, err
}

// ChatUsage also returns the token counts reported by the server (llama.cpp
// and Ollama both fill the OpenAI "usage" field).
func (l *LlamaCpp) ChatUsage(ctx context.Context, msgs []ChatMsg, maxTokens int) (string, Usage, error) {
	var r struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage *Usage `json:"usage"`
	}
	req := map[string]any{"messages": msgs, "max_tokens": maxTokens, "temperature": 0.7, "stream": false}
	if l.ChatModel != "" {
		req["model"] = l.ChatModel
	}
	if err := l.post(ctx, "/v1/chat/completions", req, &r); err != nil {
		return "", Usage{}, err
	}
	if len(r.Choices) == 0 {
		return "", Usage{}, fmt.Errorf("model returned no reply")
	}
	out := r.Choices[0].Message.Content
	var u Usage
	if r.Usage != nil && r.Usage.Completion > 0 {
		u = Usage{Prompt: r.Usage.Prompt, Completion: r.Usage.Completion}
	} else {
		for _, m := range msgs {
			u.Prompt += EstimateTokens(m.Content)
		}
		u.Completion = EstimateTokens(out)
	}
	return out, u, nil
}
