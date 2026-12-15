// Package work defines signed work receipts and their storage.
//
// For every inference job a miner keeps a transcript (prompt + tokens with
// probabilities) and publishes a signed receipt (hashes + token count).
// Validators fetch receipts, sample some, fetch those transcripts and re-run
// random positions on their own copy of the model (Proof of Inference).
package work

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/vyrion-network/vyrion-node/internal/identity"
	"github.com/vyrion-network/vyrion-node/internal/inference"
)

const ReceiptVersion = 1

// Receipt is what a miner signs for each job.
type Receipt struct {
	Version    int    `json:"v"`
	JobID      string `json:"job_id"`
	MinerID    string `json:"miner_id"`
	MinerPub   string `json:"miner_pub"`
	ModelID    string `json:"model_id"`
	Requester  string `json:"requester"`
	PromptHash string `json:"prompt_hash"`
	OutputHash string `json:"output_hash"`
	NumTokens  int    `json:"num_tokens"`
	Epoch      int64  `json:"epoch"`
	Unix       int64  `json:"unix"`
	Sig        string `json:"sig,omitempty"`
}

// Transcript is the full job record a validator needs to spot-check.
type Transcript struct {
	JobID  string            `json:"job_id"`
	Epoch  int64             `json:"epoch"`
	Prompt string            `json:"prompt"`
	Tokens []inference.Token `json:"tokens"`
}

func HashPrompt(p string) string {
	h := sha256.Sum256([]byte(p))
	return hex.EncodeToString(h[:])
}

// HashTokens commits to token ids and probabilities (4 decimals).
func HashTokens(ts []inference.Token) string {
	var b strings.Builder
	for _, t := range ts {
		b.WriteString(strconv.Itoa(t.ID))
		b.WriteByte(':')
		b.WriteString(strconv.FormatFloat(t.P, 'f', 4, 64))
		b.WriteByte(';')
	}
	h := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(h[:])
}

func (r Receipt) signingBytes() []byte {
	r.Sig = ""
	b, _ := json.Marshal(r)
	return b
}

func (r *Receipt) Sign(id *identity.Identity) {
	r.MinerID = id.ID
	r.MinerPub = id.PubHex()
	r.Sig = hex.EncodeToString(id.Sign(r.signingBytes()))
}

// Verify checks the signature and that MinerPub belongs to MinerID.
func (r Receipt) Verify() bool {
	sig, err := hex.DecodeString(r.Sig)
	if err != nil {
		return false
	}
	return identity.Verify(r.MinerID, r.MinerPub, r.signingBytes(), sig)
}

// Matches checks a transcript against its receipt.
func (r Receipt) Matches(t Transcript) error {
	if t.JobID != r.JobID {
		return fmt.Errorf("job id mismatch")
	}
	if HashPrompt(t.Prompt) != r.PromptHash {
		return fmt.Errorf("prompt hash mismatch")
	}
	if HashTokens(t.Tokens) != r.OutputHash {
		return fmt.Errorf("output hash mismatch")
	}
	if len(t.Tokens) != r.NumTokens {
		return fmt.Errorf("token count mismatch")
	}
	return nil
}

// Store keeps receipts and transcripts in memory and appends them to
// datadir/work/epoch-N.jsonl so a restart doesn't lose provable work.
type Store struct {
	mu          sync.RWMutex
	dir         string
	receipts    map[int64][]Receipt
	transcripts map[string]Transcript
	retain      int64
}

type record struct {
	Receipt    Receipt    `json:"receipt"`
	Transcript Transcript `json:"transcript"`
}

func NewStore(dataDir string, retainEpochs int64) (*Store, error) {
	s := &Store{
		receipts:    map[int64][]Receipt{},
		transcripts: map[string]Transcript{},
		retain:      retainEpochs,
	}
	if dataDir == "" {
		return s, nil
	}
	s.dir = filepath.Join(dataDir, "work")
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, err
	}
	files, _ := filepath.Glob(filepath.Join(s.dir, "epoch-*.jsonl"))
	for _, f := range files {
		if err := s.load(f); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *Store) load(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var rec record
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			continue // tolerate a torn last line after a crash
		}
		s.receipts[rec.Receipt.Epoch] = append(s.receipts[rec.Receipt.Epoch], rec.Receipt)
		s.transcripts[rec.Transcript.JobID] = rec.Transcript
	}
	return sc.Err()
}

func (s *Store) Add(r Receipt, t Transcript) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir != "" {
		f, err := os.OpenFile(filepath.Join(s.dir, fmt.Sprintf("epoch-%d.jsonl", r.Epoch)), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		b, _ := json.Marshal(record{Receipt: r, Transcript: t})
		_, err = f.Write(append(b, '\n'))
		f.Close()
		if err != nil {
			return err
		}
	}
	s.receipts[r.Epoch] = append(s.receipts[r.Epoch], r)
	s.transcripts[t.JobID] = t
	return nil
}

func (s *Store) Receipts(epoch int64) []Receipt {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]Receipt(nil), s.receipts[epoch]...)
}

func (s *Store) Transcript(jobID string) (Transcript, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t, ok := s.transcripts[jobID]
	return t, ok
}

// Epochs lists epochs with stored work, newest first.
func (s *Store) Epochs() []int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]int64, 0, len(s.receipts))
	for e := range s.receipts {
		out = append(out, e)
	}
	sort.Slice(out, func(a, b int) bool { return out[a] > out[b] })
	return out
}

// Prune drops epochs older than current-retain (validators are done with them).
func (s *Store) Prune(current int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for e, rs := range s.receipts {
		if e < current-s.retain {
			for _, r := range rs {
				delete(s.transcripts, r.JobID)
			}
			delete(s.receipts, e)
			if s.dir != "" {
				_ = os.Remove(filepath.Join(s.dir, fmt.Sprintf("epoch-%d.jsonl", e)))
			}
		}
	}
}
