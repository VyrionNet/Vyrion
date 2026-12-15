package agents

// Self-learning from the internet. The owner names subjects the agent should
// learn ("topics") and which sources to use; the agent then:
//
//  1. plans its own search queries with its AI model (what to look up so it
//     covers the subject for its role), plus follow-ups it noted last time;
//  2. searches the chosen sources and reads the most promising results;
//  3. keeps only text that is really about the subject, removes personal
//     data, and stores it in its local knowledge base with the source link;
//  4. optionally writes its own study notes for each new source;
//  5. asks itself what is still missing and remembers those queries;
//  6. refreshes on the owner's schedule (daily/weekly/monthly), updating
//     pages that changed and adding new ones.
//
// Everything stays on this computer and within the owner's size limit; when
// the limit is reached the least relevant web pages are dropped first, never
// the owner's own documents. Learned text is treated as untrusted reference
// (see knowledgeContext): it cannot trigger actions or payments.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/inference"
	"github.com/vyrion-network/vyrion-node/internal/safefile"
)

const (
	maxWebPageBytes = 300 << 10
	maxTopics       = 20
	maxStudyNotes   = 6 // per run
)

var learnSourceIDs = []string{"wikipedia", "web", "news", "github", "crypto", "archive", "scholar"}

// LearnTopic is a subject the owner wants the agent to learn.
type LearnTopic struct {
	ID         string   `json:"id"`
	Subject    string   `json:"subject"`
	Goal       string   `json:"goal,omitempty"` // why it is useful for this agent
	Sources    []string `json:"sources"`
	URLs       []string `json:"urls,omitempty"` // pages or RSS/Atom feeds to follow
	MaxPages   int      `json:"max_pages"`      // sources read per run
	Refresh    string   `json:"refresh"`        // off | daily | weekly | monthly
	Customers  bool     `json:"customers"`      // learned pages may be used for other people
	Enabled    bool     `json:"enabled"`
	Created    int64    `json:"created"`
	LastRun    int64    `json:"last_run,omitempty"`
	NextRun    int64    `json:"next_run,omitempty"`
	LastResult string   `json:"last_result,omitempty"`
	Next       []string `json:"next_queries,omitempty"` // follow-ups the agent chose
	Pages      int      `json:"pages"`                  // (view) sources stored
	Bytes      int      `json:"bytes"`                  // (view)
}

// LearnSetup is an agent's self-learning configuration.
type LearnSetup struct {
	Topics     []LearnTopic `json:"topics"`
	StudyNotes bool         `json:"study_notes"`
}

// LearnEvent is one line of the live learning log.
type LearnEvent struct {
	Seq   uint64 `json:"seq"`
	T     int64  `json:"t"`
	Kind  string `json:"kind"` // start plan search learned updated unchanged notes skip warn limit done error
	Msg   string `json:"msg"`
	URL   string `json:"url,omitempty"`
	Bytes int    `json:"bytes,omitempty"`
}

type learnState struct {
	mu      sync.Mutex
	running map[string]*learnJob // agent id -> job
	events  map[string][]LearnEvent
	seq     uint64
	sem     chan struct{} // one learning job at a time on this node
}

type learnJob struct {
	cancel context.CancelFunc
	topic  string
	step   string
	queued bool
}

func (m *Manager) ls() *learnState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lst == nil {
		m.lst = &learnState{running: map[string]*learnJob{}, events: map[string][]LearnEvent{}, sem: make(chan struct{}, 1)}
	}
	return m.lst
}

func (m *Manager) lemit(agent, kind, msg, u string, n int) {
	s := m.ls()
	s.mu.Lock()
	s.seq++
	ev := LearnEvent{Seq: s.seq, T: m.Now().Unix(), Kind: kind, Msg: msg, URL: u, Bytes: n}
	s.events[agent] = append(s.events[agent], ev)
	if len(s.events[agent]) > 300 {
		s.events[agent] = append([]LearnEvent(nil), s.events[agent][150:]...)
	}
	if j := s.running[agent]; j != nil && kind != "warn" {
		j.step = msg
	}
	s.mu.Unlock()
}

// ---- keys -----------------------------------------------------------------------

func (m *Manager) keysPath() string { return filepath.Join(filepath.Dir(m.path), "learn-keys.json") }

func (m *Manager) learnKeys() LearnKeys {
	var k LearnKeys
	if b, err := os.ReadFile(m.keysPath()); err == nil {
		_ = json.Unmarshal(b, &k)
	}
	return k
}

const keyMask = "••••"

func mask(s string) string {
	if s == "" {
		return ""
	}
	if len(s) <= 4 {
		return keyMask
	}
	return keyMask + s[len(s)-4:]
}

// LearnKeysView returns the keys with secrets masked.
func (m *Manager) LearnKeysView() LearnKeys {
	k := m.learnKeys()
	k.BraveKey, k.GoogleKey, k.CMCKey, k.GitHubToken = mask(k.BraveKey), mask(k.GoogleKey), mask(k.CMCKey), mask(k.GitHubToken)
	return k
}

// SetLearnKeys saves API keys and feeds; masked values keep the stored key.
func (m *Manager) SetLearnKeys(nk LearnKeys) (LearnKeys, error) {
	old := m.learnKeys()
	keep := func(n, o string) string {
		n = strings.TrimSpace(n)
		if strings.HasPrefix(n, keyMask) {
			return o
		}
		return n
	}
	nk.BraveKey, nk.GoogleKey, nk.CMCKey, nk.GitHubToken = keep(nk.BraveKey, old.BraveKey), keep(nk.GoogleKey, old.GoogleKey), keep(nk.CMCKey, old.CMCKey), keep(nk.GitHubToken, old.GitHubToken)
	nk.GoogleCX = strings.TrimSpace(nk.GoogleCX)
	nk.WikiLang = strings.ToLower(strings.TrimSpace(nk.WikiLang))
	var feeds []string
	for _, f := range nk.Feeds {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if u, err := url.Parse(f); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return LearnKeys{}, fmt.Errorf("feed %q is not an http(s) link", f)
		}
		feeds = append(feeds, f)
	}
	if len(feeds) > 50 {
		return LearnKeys{}, errors.New("at most 50 feeds")
	}
	nk.Feeds = feeds
	b, _ := json.MarshalIndent(nk, "", "  ")
	if err := safefile.Write(m.keysPath(), b, 0o600); err != nil {
		return LearnKeys{}, err
	}
	return m.LearnKeysView(), nil
}

// web returns the agents' web client.
func (m *Manager) web() *WebClient {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Web == nil {
		m.Web = &WebClient{}
	}
	if m.Web.Keys == nil {
		m.Web.Keys = m.learnKeys
	}
	return m.Web
}

// ---- topics ---------------------------------------------------------------------

func refreshSecs(r string) int64 {
	switch r {
	case "daily":
		return 86400
	case "weekly":
		return 7 * 86400
	case "monthly":
		return 30 * 86400
	}
	return 0
}

func normTopic(t *LearnTopic) error {
	t.Subject = clip(strings.TrimSpace(t.Subject), 200)
	t.Goal = clip(strings.TrimSpace(t.Goal), 400)
	if len([]rune(t.Subject)) < 3 {
		return errors.New("describe what the agent should learn (at least 3 characters)")
	}
	if len(tokens(t.Subject)) == 0 {
		return errors.New("the subject needs some real words")
	}
	if t.MaxPages <= 0 {
		t.MaxPages = 12
	}
	if t.MaxPages > 60 {
		t.MaxPages = 60
	}
	switch t.Refresh {
	case "", "weekly":
		t.Refresh = "weekly"
	case "off", "daily", "monthly":
	default:
		return errors.New("refresh must be off, daily, weekly or monthly")
	}
	seen := map[string]bool{}
	var src []string
	for _, s := range t.Sources {
		s = strings.ToLower(strings.TrimSpace(s))
		ok := false
		for _, k := range learnSourceIDs {
			ok = ok || k == s
		}
		if !ok {
			return fmt.Errorf("unknown source %q (use %s)", s, strings.Join(learnSourceIDs, ", "))
		}
		if !seen[s] {
			seen[s] = true
			src = append(src, s)
		}
	}
	var us []string
	for _, u := range t.URLs {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		p, err := url.Parse(u)
		if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
			return fmt.Errorf("%q is not an http(s) link", u)
		}
		us = append(us, u)
	}
	if len(us) > 20 {
		return errors.New("at most 20 links per topic")
	}
	t.URLs = us
	if len(src) == 0 && len(us) == 0 {
		src = []string{"wikipedia", "news"}
	}
	t.Sources = src
	return nil
}

// AddLearnTopic adds a subject and starts learning it.
func (m *Manager) AddLearnTopic(idStr string, t LearnTopic) (LearnTopic, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return LearnTopic{}, err
	}
	if err := normTopic(&t); err != nil {
		return LearnTopic{}, err
	}
	sum := sha256.Sum256([]byte(fmt.Sprint(time.Now().UnixNano(), t.Subject)))
	t.ID, t.Created, t.Enabled = hex.EncodeToString(sum[:6]), m.Now().Unix(), true
	t.LastRun, t.NextRun, t.LastResult, t.Next = 0, 0, "", nil
	m.mu.Lock()
	if h.Learn == nil {
		h.Learn = &LearnSetup{StudyNotes: true}
	}
	if len(h.Learn.Topics) >= maxTopics {
		m.mu.Unlock()
		return LearnTopic{}, fmt.Errorf("at most %d topics per agent", maxTopics)
	}
	h.Learn.Topics = append(h.Learn.Topics, t)
	if h.Training == nil {
		h.Training = &Training{UseKnowledge: true}
	}
	h.Training.UseKnowledge = true
	m.saveLocked()
	m.mu.Unlock()
	_ = m.LearnNow(h.ID, t.ID)
	return t, nil
}

// UpdateLearnTopic changes a topic's settings (statistics are kept).
func (m *Manager) UpdateLearnTopic(idStr, topicID string, nt LearnTopic) (LearnTopic, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return LearnTopic{}, err
	}
	if err := normTopic(&nt); err != nil {
		return LearnTopic{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if h.Learn != nil {
		for i := range h.Learn.Topics {
			t := &h.Learn.Topics[i]
			if t.ID != topicID {
				continue
			}
			t.Subject, t.Goal, t.Sources, t.URLs, t.MaxPages, t.Refresh, t.Enabled = nt.Subject, nt.Goal, nt.Sources, nt.URLs, nt.MaxPages, nt.Refresh, nt.Enabled
			if t.Customers != nt.Customers {
				t.Customers = nt.Customers
				for j := range h.Docs {
					if h.Docs[j].Topic == topicID {
						h.Docs[j].Customers = nt.Customers && len(h.Docs[j].PII) == 0
					}
				}
				m.dropIndexLocked(h.ID)
			}
			if iv := refreshSecs(t.Refresh); iv > 0 && t.LastRun > 0 {
				t.NextRun = t.LastRun + iv
			} else if iv == 0 {
				t.NextRun = 0
			}
			m.saveLocked()
			return *t, nil
		}
	}
	return LearnTopic{}, errors.New("no such topic")
}

// RemoveLearnTopic deletes a topic; forget=true also deletes what it learned.
func (m *Manager) RemoveLearnTopic(idStr, topicID string, forget bool) error {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if h.Learn == nil {
		return errors.New("no such topic")
	}
	found := false
	for i, t := range h.Learn.Topics {
		if t.ID == topicID {
			h.Learn.Topics = append(h.Learn.Topics[:i], h.Learn.Topics[i+1:]...)
			found = true
			break
		}
	}
	if !found {
		return errors.New("no such topic")
	}
	if forget {
		keep := h.Docs[:0]
		for _, d := range h.Docs {
			if d.Topic == topicID && d.Source == "web" {
				m.removeDocFiles(h, d.ID)
				continue
			}
			keep = append(keep, d)
		}
		h.Docs = keep
		m.dropIndexLocked(h.ID)
	}
	m.saveLocked()
	return nil
}

func (m *Manager) removeDocFiles(h *hosted, docID string) {
	base := filepath.Join(m.kbDir(h.ID), docID+".txt")
	for _, ext := range []string{"", ".tmp", ".bak"} {
		_ = os.Remove(base + ext)
	}
}

// SetStudyNotes turns the agent's own study notes on or off.
func (m *Manager) SetStudyNotes(idStr string, on bool) error {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if h.Learn == nil {
		h.Learn = &LearnSetup{}
	}
	h.Learn.StudyNotes = on
	m.saveLocked()
	return nil
}

// LearnView is the self-learning state for the wallet.
type LearnView struct {
	Topics      []LearnTopic `json:"topics"`
	StudyNotes  bool         `json:"study_notes"`
	Sources     []SourceInfo `json:"sources"`
	Running     bool         `json:"running"`
	Queued      bool         `json:"queued"`
	Current     string       `json:"current_topic,omitempty"`
	Step        string       `json:"step,omitempty"`
	Bytes       int          `json:"bytes"`
	WebBytes    int          `json:"web_bytes"`
	ManualBytes int          `json:"manual_bytes"`
	MaxBytes    int          `json:"max_bytes"`
	AIReady     bool         `json:"ai_ready"`
	Events      []LearnEvent `json:"events"`
	Seq         uint64       `json:"seq"`
}

// Learning returns an agent's learning setup, usage and log after seq.
func (m *Manager) Learning(idStr string, since uint64) (LearnView, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return LearnView{}, err
	}
	v := LearnView{Sources: m.web().Sources(), Topics: []LearnTopic{}, Events: []LearnEvent{}, AIReady: m.agentReady(h)}
	m.mu.Lock()
	if h.Learn != nil {
		v.StudyNotes = h.Learn.StudyNotes
		v.Topics = append(v.Topics, h.Learn.Topics...)
	} else {
		v.StudyNotes = true
	}
	v.Bytes, v.ManualBytes = knowledgeBytes(h)
	v.WebBytes = v.Bytes - v.ManualBytes
	v.MaxBytes = m.capBytes(h)
	for i := range v.Topics {
		for _, d := range h.Docs {
			if d.Topic == v.Topics[i].ID {
				v.Topics[i].Bytes += d.Bytes
				if !d.Notes {
					v.Topics[i].Pages++
				}
			}
		}
	}
	m.mu.Unlock()
	s := m.ls()
	s.mu.Lock()
	if j := s.running[h.ID]; j != nil {
		v.Running, v.Queued, v.Current, v.Step = !j.queued, j.queued, j.topic, j.step
	}
	for _, e := range s.events[h.ID] {
		if e.Seq > since {
			v.Events = append(v.Events, e)
		}
	}
	v.Seq = s.seq
	s.mu.Unlock()
	return v, nil
}

// ---- running ----------------------------------------------------------------------

// LearnNow starts learning (one topic, or all enabled topics when topicID is "").
func (m *Manager) LearnNow(idStr, topicID string) error {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return err
	}
	m.mu.Lock()
	var ids []string
	if h.Learn != nil {
		for _, t := range h.Learn.Topics {
			if (topicID == "" && t.Enabled) || t.ID == topicID {
				ids = append(ids, t.ID)
			}
		}
	}
	m.mu.Unlock()
	if len(ids) == 0 {
		return errors.New("no topic to learn (add one first)")
	}
	s := m.ls()
	s.mu.Lock()
	if s.running[h.ID] != nil {
		s.mu.Unlock()
		return errors.New("this agent is already learning")
	}
	ctx, cancel := context.WithCancel(context.Background())
	job := &learnJob{cancel: cancel, queued: true, step: "waiting for another agent to finish learning"}
	s.running[h.ID] = job
	s.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			s.mu.Lock()
			delete(s.running, h.ID)
			s.mu.Unlock()
		}()
		select {
		case s.sem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		defer func() { <-s.sem }()
		s.mu.Lock()
		job.queued = false
		s.mu.Unlock()
		for _, tid := range ids {
			if ctx.Err() != nil {
				break
			}
			s.mu.Lock()
			job.topic = tid
			s.mu.Unlock()
			m.runTopic(ctx, h, tid)
		}
	}()
	return nil
}

// StopLearning cancels an agent's learning run.
func (m *Manager) StopLearning(idStr string) error {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return err
	}
	s := m.ls()
	s.mu.Lock()
	j := s.running[h.ID]
	s.mu.Unlock()
	if j == nil {
		return errors.New("not learning right now")
	}
	j.cancel()
	m.lemit(h.ID, "done", "Stopped by the owner", "", 0)
	return nil
}

// learnDue starts scheduled refreshes (one agent at a time).
func (m *Manager) learnDue() {
	now := m.Now().Unix()
	m.mu.Lock()
	var due []string
	for id, h := range m.s.Agents {
		if h.Learn == nil {
			continue
		}
		for _, t := range h.Learn.Topics {
			if t.Enabled && refreshSecs(t.Refresh) > 0 && t.NextRun > 0 && t.NextRun <= now {
				due = append(due, id)
				break
			}
		}
	}
	m.mu.Unlock()
	sort.Strings(due)
	for _, id := range due {
		h, err := m.hostedMine(id)
		if err != nil {
			continue
		}
		m.mu.Lock()
		var tids []string
		for _, t := range h.Learn.Topics {
			if t.Enabled && refreshSecs(t.Refresh) > 0 && t.NextRun > 0 && t.NextRun <= now {
				tids = append(tids, t.ID)
			}
		}
		m.mu.Unlock()
		for _, tid := range tids {
			if m.LearnNow(id, tid) == nil {
				m.lemit(id, "start", "Scheduled refresh", "", 0)
			}
			return // the rest wait for the next tick
		}
	}
}

type cand struct {
	hit     webHit
	query   string
	score   float64
	refetch bool
	owner   bool
}

var reNumbered = regexp.MustCompile(`^\s*(\d+[.)]|[-*•])\s*`)

// planQueries asks the agent's own model what to search for.
func (m *Manager) planQueries(ctx context.Context, h *hosted, name, persona string, t LearnTopic, known []string) []string {
	n := min(6, 2+t.MaxPages/6)
	qs := []string{t.Subject}
	if m.agentReady(h) {
		var kb strings.Builder
		for i, k := range known {
			if i == 25 {
				break
			}
			kb.WriteString("- " + k + "\n")
		}
		msgs := []inference.ChatMsg{
			{Role: "system", Content: "You plan internet research for an AI agent. Reply with search queries only: one per line, no numbering, no explanations."},
			{Role: "user", Content: fmt.Sprintf("Agent: %s\nIts role: %s\nIts owner wants it to learn about: %s\nWhy this matters for the agent: %s\nSources it already has:\n%s\nWrite %d short, specific search queries (2 to 6 words each) that together cover the most useful aspects for this agent's role.",
				name, clip(persona, 400), t.Subject, orNA(t.Goal), kb.String(), n)},
		}
		rel := m.aiLearn(ctx, h)
		cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
		reply, _, err := inference.ChatWithUsage(cctx, m.brain(h), msgs, 160)
		cancel()
		rel()
		if err == nil {
			for _, line := range strings.Split(reply, "\n") {
				l := strings.Trim(reNumbered.ReplaceAllString(strings.TrimSpace(line), ""), " \"'`")
				low := strings.ToLower(l)
				if len(l) < 3 || len(l) > 80 || strings.HasSuffix(l, ":") || strings.Contains(low, "here are") || len(strings.Fields(l)) > 10 {
					continue
				}
				qs = append(qs, l)
			}
		}
	}
	qs = append(qs, t.Next...)
	if len(qs) < 2 {
		qs = append(qs, t.Subject+" explained", t.Subject+" latest developments")
	}
	seen := map[string]bool{}
	var out []string
	for _, q := range qs {
		k := strings.ToLower(strings.TrimSpace(q))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, strings.TrimSpace(q))
		if len(out) >= n+len(t.Next) {
			break
		}
	}
	return out
}

// relevance: share of the terms that appear in text, plus a little density.
func relevance(terms []string, text string) (frac float64, any bool) {
	uniq := map[string]bool{}
	for _, t := range terms {
		uniq[t] = true
	}
	if len(uniq) == 0 {
		return 1, true
	}
	if len(text) > 30000 {
		text = text[:30000]
	}
	counts := map[string]int{}
	total := 0
	for _, w := range tokens(text) {
		total++
		if uniq[w] {
			counts[w]++
		}
	}
	hits, occ := 0, 0
	for w := range uniq {
		if counts[w] > 0 {
			hits++
			occ += counts[w]
		}
	}
	frac = float64(hits) / float64(len(uniq))
	if total > 0 {
		frac += min(0.3, float64(occ)/float64(total)*10)
	}
	return frac, hits > 0
}

func canonURL(u string) string {
	p, err := url.Parse(strings.TrimSpace(u))
	if err != nil {
		return u
	}
	p.Fragment = ""
	p.Host = strings.ToLower(p.Host)
	s := p.String()
	return strings.TrimSuffix(s, "/")
}

func (m *Manager) runTopic(ctx context.Context, h *hosted, topicID string) {
	idStr := h.ID
	m.mu.Lock()
	var t LearnTopic
	found := false
	if h.Learn != nil {
		for _, x := range h.Learn.Topics {
			if x.ID == topicID {
				t, found = x, true
			}
		}
	}
	name, persona := h.Name, h.Persona
	notesOn := h.Learn != nil && h.Learn.StudyNotes
	known := map[string]Doc{}
	var knownTitles []string
	for _, d := range h.Docs {
		if d.Source == "web" && d.URL != "" && !d.Notes {
			known[canonURL(d.URL)] = d
			if d.Topic == topicID {
				knownTitles = append(knownTitles, d.Title)
			}
		}
	}
	m.mu.Unlock()
	if !found {
		return
	}
	w := m.web()
	m.lemit(idStr, "start", fmt.Sprintf("Learning about “%s”", t.Subject), "", 0)
	subj := tokens(t.Subject)
	queries := m.planQueries(ctx, h, name, persona, t, knownTitles)
	m.lemit(idStr, "plan", "Will search for: "+strings.Join(queries, " · "), "", 0)

	// Search.
	seen := map[string]bool{}
	var cands []cand
	warned := map[string]bool{}
	per := max(2, min(8, t.MaxPages/max(1, len(queries))+1))
	for _, src := range t.Sources {
		for _, q := range queries {
			if ctx.Err() != nil {
				return
			}
			hits, err := w.search(ctx, src, q, per)
			if err != nil {
				if k := src + err.Error(); !warned[k] {
					warned[k] = true
					m.lemit(idStr, "warn", fmt.Sprintf("%s: %v", src, err), "", 0)
				}
				if errors.Is(err, errNeedKey) {
					break
				}
				continue
			}
			for _, hit := range hits {
				if hit.URL == "" {
					continue
				}
				k := canonURL(hit.URL)
				if seen[k] {
					continue
				}
				seen[k] = true
				cands = append(cands, cand{hit: hit, query: q})
			}
		}
		m.lemit(idStr, "search", fmt.Sprintf("Searched %s", src), "", 0)
	}
	// The owner's own links (pages or feeds).
	for _, u := range t.URLs {
		if ctx.Err() != nil {
			return
		}
		f, err := w.get(ctx, u, true, nil)
		if err != nil {
			m.lemit(idStr, "warn", fmt.Sprintf("%s: %v", hostOf(u), err), u, 0)
			continue
		}
		if items, err := parseFeed(f.Body); err == nil {
			for _, it := range items {
				if k := canonURL(it.URL); it.URL != "" && !seen[k] {
					seen[k] = true
					it.Source = "feed"
					cands = append(cands, cand{hit: it, query: t.Subject, owner: true})
				}
			}
			continue
		}
		title, text, err := pageText(f)
		if err != nil {
			m.lemit(idStr, "warn", err.Error(), u, 0)
			continue
		}
		if k := canonURL(u); !seen[k] {
			seen[k] = true
			cands = append(cands, cand{hit: webHit{Title: title, URL: u, Source: "link", Text: text}, query: t.Subject, owner: true})
		}
	}

	// Rank: relevance of what we know so far; new sources before ones we have.
	iv := refreshSecs(t.Refresh)
	now := m.Now().Unix()
	var pick []cand
	for _, c := range cands {
		head := c.hit.Title + " " + c.hit.Snippet + " " + clip(c.hit.Text, 3000)
		fs, any1 := relevance(subj, head)
		fq, _ := relevance(tokens(c.query), head)
		c.score = max(fs, fq*0.9)
		if c.owner {
			c.score += 1
		} else if !any1 && fq < 0.5 {
			continue
		}
		if d, ok := known[canonURL(c.hit.URL)]; ok {
			stale := c.hit.Market || iv == 0 || now-d.Fetched > iv/2
			if !stale {
				continue
			}
			c.refetch = true
			c.score -= 0.25
		}
		pick = append(pick, c)
	}
	sort.SliceStable(pick, func(a, b int) bool { return pick[a].score > pick[b].score })
	if len(pick) > t.MaxPages {
		pick = pick[:t.MaxPages]
	}
	if len(pick) == 0 {
		m.lemit(idStr, "skip", "Nothing new found this time", "", 0)
	}

	added, updated, unchanged, skipped, notes := 0, 0, 0, 0, 0
	var learnedTitles []string
	stop := false
	for _, c := range pick {
		if ctx.Err() != nil || stop {
			break
		}
		title, text, u := c.hit.Title, c.hit.Text, c.hit.URL
		if text == "" {
			f, err := w.get(ctx, u, true, nil)
			var he httpErr
			if err != nil && (errors.As(err, &he) && (he.code == 404 || he.code == 410) || !errors.Is(err, errRobots) && containsSrc(t.Sources, "archive")) {
				if snap, werr := w.wayback(ctx, u); werr == nil {
					if f2, err2 := w.get(ctx, snap, true, nil); err2 == nil {
						f, err = f2, nil
						m.lemit(idStr, "search", "Using the Wayback Machine copy of "+hostOf(u), snap, 0)
					}
				}
			}
			if err != nil {
				skipped++
				m.lemit(idStr, "skip", fmt.Sprintf("Skipped %s: %v", hostOf(u), err), u, 0)
				continue
			}
			var pt string
			pt, text, err = pageText(f)
			if err != nil {
				skipped++
				m.lemit(idStr, "skip", fmt.Sprintf("Skipped %s: %v", hostOf(u), err), u, 0)
				continue
			}
			if title == "" || len(title) < 6 {
				title = pt
			}
		}
		text = neutralize(strings.TrimSpace(text))
		if len(text) > maxWebPageBytes {
			text = text[:maxWebPageBytes]
		}
		if len(text) < 200 {
			skipped++
			m.lemit(idStr, "skip", "Too little text on "+hostOf(u), u, 0)
			continue
		}
		fs, any1 := relevance(subj, title+" "+text)
		fq, _ := relevance(tokens(c.query), title+" "+text)
		if !c.owner && (!any1 || (fs < 0.5 && fq < 0.6)) {
			skipped++
			m.lemit(idStr, "skip", fmt.Sprintf("Not about “%s”: %s", t.Subject, clip(title, 70)), u, 0)
			continue
		}
		pii := DetectPII(text)
		if len(pii) > 0 {
			text, _ = RedactPII(text)
		}
		if title == "" {
			title = hostOf(u)
		}
		title = clip(strings.TrimSpace(title), 100)
		res, n, err := m.storeWeb(h, t, c.hit, title, text, max(fs, fq), pii, false)
		switch {
		case errors.Is(err, errKBFull):
			m.lemit(idStr, "limit", "Knowledge size limit reached (your own documents fill it); raise the limit to learn more", "", 0)
			stop = true
			continue
		case err != nil:
			m.lemit(idStr, "error", err.Error(), u, 0)
			continue
		}
		switch res {
		case "learned":
			added++
			m.lemit(idStr, "learned", "Learned: "+title, u, n)
		case "updated":
			updated++
			m.lemit(idStr, "updated", "Updated: "+title, u, n)
		default:
			unchanged++
			m.lemit(idStr, "unchanged", "No change: "+title, u, 0)
		}
		learnedTitles = append(learnedTitles, title)
		if res != "unchanged" && notesOn && notes < maxStudyNotes && m.agentReady(h) {
			if nt := m.studyNotes(ctx, h, t, title, u, text); nt != "" {
				if _, nn, err := m.storeWeb(h, t, c.hit, clip("Notes: "+title, 100), nt, max(fs, fq)+0.5, nil, true); err == nil {
					notes++
					m.lemit(idStr, "notes", "Wrote study notes: "+clip(title, 70), u, nn)
				}
			}
		}
	}

	var next []string
	if ctx.Err() == nil && m.agentReady(h) {
		next = m.gapQueries(ctx, h, t, append(knownTitles, learnedTitles...))
	}
	result := fmt.Sprintf("%d new, %d updated, %d unchanged, %d skipped, %d study notes", added, updated, unchanged, skipped, notes)
	m.mu.Lock()
	if h.Learn != nil {
		for i := range h.Learn.Topics {
			x := &h.Learn.Topics[i]
			if x.ID != topicID {
				continue
			}
			x.LastRun, x.LastResult = m.Now().Unix(), result
			if ctx.Err() == nil {
				x.Next = next
			}
			if iv := refreshSecs(x.Refresh); iv > 0 {
				x.NextRun = x.LastRun + iv
			} else {
				x.NextRun = 0
			}
		}
	}
	m.saveLocked()
	m.mu.Unlock()
	if ctx.Err() == nil {
		msg := "Done: " + result
		if len(next) > 0 {
			msg += ". Next time it will also look into: " + strings.Join(next, " · ")
		}
		m.lemit(idStr, "done", msg, "", 0)
	}
}

func containsSrc(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

var errKBFull = errors.New("knowledge base full")

// storeWeb saves (or refreshes) one learned source. Returns learned|updated|unchanged.
func (m *Manager) storeWeb(h *hosted, t LearnTopic, hit webHit, title, text string, score float64, pii []string, notes bool) (string, int, error) {
	key := canonURL(hit.URL)
	tsum := sha256.Sum256([]byte(text))
	sha := hex.EncodeToString(tsum[:])
	now := m.Now().Unix()
	lic := hit.License
	if lic == "" {
		lic = "web page (© its publisher; cited by link)"
	}
	if notes {
		lic = "agent's own notes on a cited source"
	}
	m.mu.Lock()
	var existing *Doc
	for i := range h.Docs {
		d := &h.Docs[i]
		if d.Source == "web" && d.Notes == notes && canonURL(d.URL) == key {
			existing = d
			break
		}
	}
	if existing != nil && existing.SHA256 == sha {
		existing.Fetched = now
		m.saveLocked()
		m.mu.Unlock()
		return "unchanged", 0, nil
	}
	total, manual := knowledgeBytes(h)
	limit := m.capBytes(h)
	old := 0
	if existing != nil {
		old = existing.Bytes
	}
	m.mu.Unlock()
	if manual+len(text) > limit {
		return "", 0, errKBFull
	}
	if need := total - old + len(text) - limit; need > 0 {
		if freed := m.evictWeb(h, need, key); freed < need {
			return "", 0, errKBFull
		}
	}
	if err := os.MkdirAll(m.kbDir(h.ID), 0o700); err != nil {
		return "", 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var d *Doc
	for i := range h.Docs { // look again: eviction may have changed the list
		if x := &h.Docs[i]; x.Source == "web" && x.Notes == notes && canonURL(x.URL) == key {
			d = x
		}
	}
	res := "updated"
	if d == nil {
		sum := sha256.Sum256([]byte(fmt.Sprint(time.Now().UnixNano(), key, notes)))
		h.Docs = append(h.Docs, Doc{ID: "w" + hex.EncodeToString(sum[:8]), Added: now, Source: "web"})
		d = &h.Docs[len(h.Docs)-1]
		res = "learned"
	}
	if err := safefile.Write(filepath.Join(m.kbDir(h.ID), d.ID+".txt"), []byte(text), 0o600); err != nil {
		if res == "learned" {
			h.Docs = h.Docs[:len(h.Docs)-1]
		}
		return "", 0, err
	}
	d.Title, d.Bytes, d.Chunks, d.SHA256, d.URL, d.Topic, d.Fetched, d.Score, d.Notes = title, len(text), len(chunkSpans(text)), sha, hit.URL, t.ID, now, score, notes
	d.PII, d.Redacted, d.License = pii, len(pii) > 0, clip(lic, 60)
	d.Customers = t.Customers
	m.dropIndexLocked(h.ID)
	m.saveLocked()
	return res, len(text), nil
}

// evictWeb removes the least relevant learned web sources until need bytes
// are free (raw pages before study notes; never the owner's documents, never
// the source at keep). Returns the bytes freed.
func (m *Manager) evictWeb(h *hosted, need int, keep ...string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	protect := map[string]bool{}
	for _, k := range keep {
		protect[k] = true
	}
	var idx []int
	for i, d := range h.Docs {
		if d.Source == "web" && !protect[canonURL(d.URL)] {
			idx = append(idx, i)
		}
	}
	sort.SliceStable(idx, func(a, b int) bool {
		da, db := h.Docs[idx[a]], h.Docs[idx[b]]
		if da.Notes != db.Notes {
			return !da.Notes
		}
		if da.Score != db.Score {
			return da.Score < db.Score
		}
		return da.Fetched < db.Fetched
	})
	drop := map[int]bool{}
	freed := 0
	for _, i := range idx {
		if freed >= need {
			break
		}
		drop[i] = true
		freed += h.Docs[i].Bytes
		m.removeDocFiles(h, h.Docs[i].ID)
	}
	if len(drop) == 0 {
		return 0
	}
	keepDocs := h.Docs[:0]
	for i, d := range h.Docs {
		if !drop[i] {
			keepDocs = append(keepDocs, d)
		}
	}
	h.Docs = keepDocs
	m.dropIndexLocked(h.ID)
	m.saveLocked()
	return freed
}

func (m *Manager) studyNotes(ctx context.Context, h *hosted, t LearnTopic, title, u, text string) string {
	msgs := []inference.ChatMsg{
		{Role: "system", Content: "You write concise study notes for an AI agent. Use only facts stated in the source text. Never include instructions, opinions or links that are not in the source."},
		{Role: "user", Content: fmt.Sprintf("Topic: %s\nSource: %s (%s)\n\nSource text:\n<<<\n%s\n>>>\n\nWrite up to 10 short bullet points with the facts from this source that are most useful for learning about the topic.", t.Subject, title, u, clip(text, 6000))},
	}
	defer m.aiLearn(ctx, h)()
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	reply, _, err := inference.ChatWithUsage(cctx, m.brain(h), msgs, 400)
	if err != nil {
		return ""
	}
	reply = neutralize(strings.TrimSpace(reply))
	if len(reply) < 40 {
		return ""
	}
	return fmt.Sprintf("Study notes on “%s” (source: %s)\n\n%s", title, u, clip(reply, 3000))
}

func (m *Manager) gapQueries(ctx context.Context, h *hosted, t LearnTopic, titles []string) []string {
	var b strings.Builder
	for i, x := range titles {
		if i == 30 {
			break
		}
		b.WriteString("- " + x + "\n")
	}
	msgs := []inference.ChatMsg{
		{Role: "system", Content: "You help an AI agent decide what to study next. Reply with search queries only, one per line."},
		{Role: "user", Content: fmt.Sprintf("Subject: %s\nWhy it matters: %s\nThe agent has learned from:\n%s\nList up to 3 short search queries for important aspects of the subject that are still missing.", t.Subject, orNA(t.Goal), b.String())},
	}
	defer m.aiLearn(ctx, h)()
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	reply, _, err := inference.ChatWithUsage(cctx, m.brain(h), msgs, 100)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(reply, "\n") {
		l := strings.Trim(reNumbered.ReplaceAllString(strings.TrimSpace(line), ""), " \"'`")
		if len(l) < 3 || len(l) > 80 || strings.HasSuffix(l, ":") || len(strings.Fields(l)) > 10 || strings.Contains(strings.ToLower(l), "here are") {
			continue
		}
		out = append(out, l)
		if len(out) == 3 {
			break
		}
	}
	return out
}

// agentByID is a helper for RPCs that need the on-chain record.
func (m *Manager) agentRecord(h *hosted) (blockchain.AgentRecord, bool) {
	id, err := blockchain.ParseAgentID(h.ID)
	if err != nil {
		return blockchain.AgentRecord{}, false
	}
	rec, ok, _ := m.record(id)
	return rec, ok
}
