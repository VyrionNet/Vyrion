package agents

// Training an agent, on the owner's own computer:
//
//   - Knowledge base: the owner adds documents (pasted text or .txt/.md/.csv/
//     .json/.html files). They are stored only in this node's data folder,
//     split into passages and searched (BM25 ranking) on every question; the
//     best passages are given to the model as reference. Nothing is uploaded.
//   - Learning: optionally, the owner's own conversations and "teach" notes are
//     saved into the knowledge base, so the agent improves with use. Messages
//     from other people are never learned (they could poison it).
//   - Own model: an agent can think with any OpenAI-compatible model server the
//     owner runs (their own fine-tuned model in llama.cpp, Ollama, LM Studio...)
//     instead of the node's default AI engine.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/vyrion-network/vyrion-node/internal/inference"
	"github.com/vyrion-network/vyrion-node/internal/safefile"
)

const (
	maxDocBytes        = 4 << 20 // one document
	defaultKnowledgeMB = 100     // default cap on an agent's knowledge (owner can change it)
	maxKnowledgeMB     = 1024    // highest cap allowed (the search index needs ~0.7 MB of memory per MB)
	chunkChars         = 900
	topPassages        = 4
	maxContextChars    = 3600
	learnedDoc         = "learned"
)

// Training is an agent's local training setup.
type Training struct {
	UseKnowledge   bool   `json:"use_knowledge"`
	LearnFromChats bool   `json:"learn_from_chats"`
	ModelURL       string `json:"model_url,omitempty"`  // own OpenAI-compatible server
	ModelName      string `json:"model_name,omitempty"` // model name for that server (Ollama etc.)
	MaxMB          int    `json:"max_mb,omitempty"`     // cap on all knowledge (manual + learned); 0 = default
}

// capBytes is the agent's knowledge size limit.
func (m *Manager) capBytes(h *hosted) int {
	mb := defaultKnowledgeMB
	if h.Training != nil && h.Training.MaxMB > 0 {
		mb = min(h.Training.MaxMB, maxKnowledgeMB)
	}
	return mb << 20
}

// knowledgeBytes is the size of all of an agent's documents (call with m.mu held).
func knowledgeBytes(h *hosted) (total, manual int) {
	for _, d := range h.Docs {
		total += d.Bytes
		if d.Source != "web" {
			manual += d.Bytes
		}
	}
	return
}

// Doc is a knowledge-base document (its text lives in a file).
type Doc struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Bytes  int    `json:"bytes"`
	Chunks int    `json:"chunks"`
	Added  int64  `json:"added"`
	Source string `json:"source"` // paste | file | learned | teach
	// Customers: the document may be used when answering other people. Off
	// (the default) = private: used only when the owner chats with the agent.
	Customers bool     `json:"customers"`
	PII       []string `json:"pii,omitempty"`      // kinds of personal data found when it was added
	Redacted  bool     `json:"redacted,omitempty"` // personal data was replaced before storing
	License   string   `json:"license,omitempty"`  // owner's declaration (e.g. own work, CC-BY, licensed)
	SHA256    string   `json:"sha256,omitempty"`   // of the stored text (published in the data card)
	// Learned from the internet (Source "web"):
	URL     string  `json:"url,omitempty"`
	Topic   string  `json:"topic,omitempty"`   // learning topic id
	Fetched int64   `json:"fetched,omitempty"` // last downloaded
	Score   float64 `json:"score,omitempty"`   // relevance to the topic (eviction keeps the best)
	Notes   bool    `json:"notes,omitempty"`   // the agent's own study notes about a source
}

func (m *Manager) kbDir(agentID string) string {
	return filepath.Join(filepath.Dir(m.path), "agents", agentID, "knowledge")
}

var tagRe = regexp.MustCompile(`(?s)<script.*?</script>|<style.*?</style>|<[^>]+>`)

// cleanText makes uploaded content plain text (HTML stripped, control chars removed).
func cleanText(name, s string) string {
	low := strings.ToLower(name)
	if strings.HasSuffix(low, ".html") || strings.HasSuffix(low, ".htm") || strings.Contains(s[:min(len(s), 512)], "<html") {
		s = html.UnescapeString(tagRe.ReplaceAllString(s, " "))
	}
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			return r
		}
		return -1
	}, s)
	return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
}

// chunk splits text into passages of about chunkChars on paragraph/sentence boundaries.
func chunk(text string) []string {
	var out []string
	for _, sp := range chunkSpans(text) {
		out = append(out, strings.TrimSpace(text[sp[0]:sp[1]]))
	}
	return out
}

func tokens(s string) []string {
	f := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	out := f[:0]
	for _, w := range f {
		if len(w) > 1 && !stop[w] {
			out = append(out, stem(w))
		}
	}
	return out
}

// stem is a tiny English suffix stripper so "reports"/"report", "launches"/
// "launch", "priced"/"price" match.
func stem(w string) string {
	for _, suf := range []string{"ing", "ies", "es", "ed", "s"} {
		if len(w) > len(suf)+3 && strings.HasSuffix(w, suf) {
			if suf == "ies" {
				return w[:len(w)-3] + "y"
			}
			if suf == "s" && strings.HasSuffix(w, "ss") {
				return w
			}
			return w[:len(w)-len(suf)]
		}
	}
	return w
}

var stop = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields("the a an and or of to in on for is are was were be been it this that with as at by from what which who how when where why do does did can could would should will i you he she we they me my your our their its not no yes but if then so than about into over") {
		m[w] = true
	}
	return m
}()

func (m *Manager) hostedMine(idStr string) (*hosted, error) {
	id, err := m.Resolve(idStr)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	h := m.s.Agents[id.String()]
	m.mu.Unlock()
	if h == nil {
		return nil, errors.New("this agent is not hosted on this node")
	}
	return h, nil
}

// AddDoc adds a document to an agent's knowledge base.
// DocOptions say who a document is for and how to treat personal data.
type DocOptions struct {
	Customers bool   // may be used in answers to other people (default: private)
	Redact    bool   // replace personal data before storing
	License   string // owner's declaration: own work, CC-BY, licensed, public domain…
}

var errPIIForCustomers = errors.New("this document contains personal data; tick \"redact personal data\" or keep it private (only you)")

func (m *Manager) AddDoc(idStr, title, content, source string, opt DocOptions) (Doc, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return Doc{}, err
	}
	text := cleanText(title, content)
	if text == "" {
		return Doc{}, errors.New("the document is empty (supported: plain text, .txt, .md, .csv, .json, .html)")
	}
	if len(text) > maxDocBytes {
		return Doc{}, fmt.Errorf("document too large (max %d MB; split it)", maxDocBytes>>20)
	}
	title = clip(strings.TrimSpace(title), 80)
	if title == "" {
		title = clip(strings.SplitN(text, "\n", 2)[0], 60)
	}
	pii := DetectPII(text)
	redacted := false
	if len(pii) > 0 && opt.Redact {
		text, _ = RedactPII(text)
		redacted = true
	}
	if len(pii) > 0 && opt.Customers && !redacted {
		return Doc{}, fmt.Errorf("%w (found: %s)", errPIIForCustomers, strings.Join(pii, ", "))
	}
	m.mu.Lock()
	total, manual := knowledgeBytes(h)
	limit := m.capBytes(h)
	m.mu.Unlock()
	if manual+len(text) > limit {
		return Doc{}, fmt.Errorf("knowledge base full (%d MB limit for this agent; raise it in training settings or remove documents)", limit>>20)
	}
	if total+len(text) > limit { // make room by dropping the least relevant web pages (never your own documents)
		m.evictWeb(h, total+len(text)-limit)
	}
	sum := sha256.Sum256([]byte(fmt.Sprint(time.Now().UnixNano(), title)))
	tsum := sha256.Sum256([]byte(text))
	d := Doc{ID: hex.EncodeToString(sum[:8]), Title: title, Bytes: len(text), Chunks: len(chunk(text)), Added: m.Now().Unix(), Source: source,
		Customers: opt.Customers, PII: pii, Redacted: redacted, License: clip(opt.License, 60), SHA256: hex.EncodeToString(tsum[:])}
	if err := os.MkdirAll(m.kbDir(h.ID), 0o700); err != nil {
		return Doc{}, err
	}
	if err := safefile.Write(filepath.Join(m.kbDir(h.ID), d.ID+".txt"), []byte(text), 0o600); err != nil {
		return Doc{}, err
	}
	m.mu.Lock()
	h.Docs = append(h.Docs, d)
	if h.Training == nil {
		h.Training = &Training{UseKnowledge: true}
	}
	m.dropIndexLocked(h.ID)
	m.saveLocked()
	m.mu.Unlock()
	return d, nil
}

// RemoveDoc deletes a document.
func (m *Manager) RemoveDoc(idStr, docID string) error {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, d := range h.Docs {
		if d.ID == docID {
			h.Docs = append(h.Docs[:i], h.Docs[i+1:]...)
			_ = os.Remove(filepath.Join(m.kbDir(h.ID), d.ID+".txt"))
			for _, ext := range []string{".tmp", ".bak"} {
				_ = os.Remove(filepath.Join(m.kbDir(h.ID), d.ID+".txt"+ext))
			}
			m.dropIndexLocked(h.ID)
			m.saveLocked()
			return nil
		}
	}
	return errors.New("no such document")
}

// Teach adds a fact or Q&A from the owner to the agent's learned notes.
func (m *Manager) Teach(idStr, text string) error {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return err
	}
	return m.appendLearned(h, "Owner taught: "+clip(text, 4000))
}

// appendLearned adds to the "learned" document (created on first use).
func (m *Manager) appendLearned(h *hosted, entry string) error {
	dir := m.kbDir(h.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, learnedDoc+".txt")
	old, _ := os.ReadFile(path)
	if len(old)+len(entry) > maxDocBytes { // keep the newest
		old = old[len(old)/2:]
	}
	text := strings.TrimSpace(string(old)+"\n\n"+entry) + "\n"
	if err := safefile.Write(path, []byte(text), 0o600); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	found := false
	for i := range h.Docs {
		if h.Docs[i].ID == learnedDoc {
			h.Docs[i].Bytes, h.Docs[i].Chunks, found = len(text), len(chunk(text)), true
		}
	}
	if !found {
		h.Docs = append(h.Docs, Doc{ID: learnedDoc, Title: "Learned from my owner", Bytes: len(text), Chunks: len(chunk(text)), Added: m.Now().Unix(), Source: "learned"})
	}
	if h.Training == nil {
		h.Training = &Training{UseKnowledge: true}
	}
	m.dropIndexLocked(h.ID)
	m.saveLocked()
	return nil
}

// learn saves an owner conversation turn when learning is on.
func (m *Manager) learn(h *hosted, role, prompt, reply string) {
	m.mu.Lock()
	on := h.Training != nil && h.Training.LearnFromChats && role == "user"
	m.mu.Unlock()
	if on && len(prompt) > 8 {
		_ = m.appendLearned(h, fmt.Sprintf("Q: %s\nA: %s", clip(prompt, 1500), clip(reply, 2500)))
	}
}

// SetTraining changes an agent's training options.
func (m *Manager) SetTraining(idStr string, t Training) (Training, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return Training{}, err
	}
	t.ModelURL = strings.TrimRight(strings.TrimSpace(t.ModelURL), "/")
	t.ModelURL = strings.TrimSuffix(t.ModelURL, "/v1")
	if t.ModelURL != "" {
		u, err := url.Parse(t.ModelURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return Training{}, errors.New("model server must be an http(s) URL, e.g. http://127.0.0.1:11434 for Ollama")
		}
	}
	t.ModelName = clip(t.ModelName, 120)
	if t.MaxMB < 0 || t.MaxMB > maxKnowledgeMB {
		return Training{}, fmt.Errorf("knowledge size limit must be between 1 and %d MB", maxKnowledgeMB)
	}
	m.mu.Lock()
	if t.MaxMB == 0 && h.Training != nil {
		t.MaxMB = h.Training.MaxMB // keep the owner's limit when other options change
	}
	h.Training = &t
	m.dropIndexLocked(h.ID)
	m.saveLocked()
	m.mu.Unlock()
	return t, nil
}

// KnowledgeView is an agent's training state for the wallet.
type KnowledgeView struct {
	Training Training `json:"training"`
	Docs     []Doc    `json:"docs"`
	Bytes    int      `json:"bytes"`
	Passages int      `json:"passages"`
	MaxBytes int      `json:"max_bytes"`
}

func (m *Manager) Knowledge(idStr string) (KnowledgeView, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return KnowledgeView{}, err
	}
	m.mu.Lock()
	v := KnowledgeView{Docs: append([]Doc{}, h.Docs...), MaxBytes: m.capBytes(h)}
	if h.Training != nil {
		v.Training = *h.Training
	}
	m.mu.Unlock()
	for _, d := range v.Docs {
		v.Bytes += d.Bytes
		v.Passages += d.Chunks
	}
	return v, nil
}

// SearchKnowledge shows what the agent would look up for a question (testing).
func (m *Manager) SearchKnowledge(idStr, query string) ([]map[string]string, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return nil, err
	}
	out := []map[string]string{}
	for _, p := range m.lookup(h, query, true, topPassages) {
		r := map[string]string{"document": p.Title, "passage": p.Text}
		if p.URL != "" {
			r["url"] = p.URL
		}
		out = append(out, r)
	}
	return out, nil
}

// brain is the model an agent thinks with: its own server if set, else the node's.
func (m *Manager) brain(h *hosted) inference.Chatter {
	m.mu.Lock()
	t := h.Training
	m.mu.Unlock()
	if t != nil && t.ModelURL != "" {
		l := inference.NewLlamaCpp(t.ModelURL, "")
		l.ChatModel = t.ModelName
		return l
	}
	return m.AI
}

func (m *Manager) hasOwnModel(h *hosted) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return h.Training != nil && h.Training.ModelURL != ""
}

// SetDocAccess changes who a document is for. Making a document available to
// customers is refused while it still contains personal data (redact=true
// rewrites the stored copy with personal data replaced).
func (m *Manager) SetDocAccess(idStr, docID string, customers, redact bool, license string) (Doc, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return Doc{}, err
	}
	if docID == learnedDoc && customers {
		return Doc{}, errors.New("notes learned from your conversations always stay private")
	}
	path := filepath.Join(m.kbDir(h.ID), docID+".txt")
	b, err := os.ReadFile(path)
	if err != nil {
		return Doc{}, errors.New("no such document")
	}
	text := string(b)
	pii := DetectPII(text)
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range h.Docs {
		d := &h.Docs[i]
		if d.ID != docID {
			continue
		}
		if redact && len(pii) > 0 {
			text, _ = RedactPII(text)
			if err := safefile.Write(path, []byte(text), 0o600); err != nil {
				return Doc{}, err
			}
			sum := sha256.Sum256([]byte(text))
			d.Redacted, d.Bytes, d.Chunks, d.SHA256 = true, len(text), len(chunk(text)), hex.EncodeToString(sum[:])
			pii = DetectPII(text)
		}
		d.PII = pii
		if customers && len(pii) > 0 {
			return *d, fmt.Errorf("%w (found: %s)", errPIIForCustomers, strings.Join(pii, ", "))
		}
		d.Customers = customers
		if license != "" {
			d.License = clip(license, 60)
		}
		m.dropIndexLocked(h.ID)
		m.saveLocked()
		return *d, nil
	}
	return Doc{}, errors.New("no such document")
}

// ---- privacy settings ---------------------------------------------------------

// Privacy controls what an agent keeps about the people it talks to.
type Privacy struct {
	KeepVisitorChats bool `json:"keep_visitor_chats"` // remember conversations with others (so they can continue)
	VisitorDays      int  `json:"visitor_days"`       // delete them after this many days
	RedactReplies    bool `json:"redact_replies"`     // scrub personal data from replies to others
}

func defaultPrivacy() Privacy {
	return Privacy{KeepVisitorChats: true, VisitorDays: 30, RedactReplies: true}
}

func (m *Manager) privacy(h *hosted) Privacy {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h.Privacy == nil {
		return defaultPrivacy()
	}
	return *h.Privacy
}

func (m *Manager) keepVisitorChats(h *hosted) bool {
	return h.Privacy == nil || h.Privacy.KeepVisitorChats
}

// pruneLocked deletes conversations with others older than the retention period.
func (m *Manager) pruneLocked(h *hosted) {
	days := 30
	if h.Privacy != nil {
		days = h.Privacy.VisitorDays
	}
	if days <= 0 {
		days = 30
	}
	cut := m.Now().Unix() - int64(days)*86400
	out := h.Memory[:0]
	for _, x := range h.Memory {
		if x.Party != "" && x.Unix < cut {
			continue
		}
		out = append(out, x)
	}
	h.Memory = out
}

func (m *Manager) SetPrivacy(idStr string, p Privacy) (Privacy, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return Privacy{}, err
	}
	if p.VisitorDays < 1 || p.VisitorDays > 3650 {
		p.VisitorDays = 30
	}
	m.mu.Lock()
	h.Privacy = &p
	if !p.KeepVisitorChats { // stop keeping: delete what is kept now
		out := h.Memory[:0]
		for _, x := range h.Memory {
			if x.Party == "" {
				out = append(out, x)
			}
		}
		h.Memory = out
	}
	m.pruneLocked(h)
	m.saveLocked()
	m.mu.Unlock()
	return p, nil
}

// ForgetParty deletes everything an agent remembers about one person
// (owner-side: "delete this visitor's conversations").
func (m *Manager) ForgetParty(idStr, party string) (int, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return 0, err
	}
	if party == "" {
		return 0, errors.New("say whose conversations to delete")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := h.forget(party)
	m.saveLocked()
	return n, nil
}
