package agents

// Inbound calls: anyone with a call link can talk to an agent from a phone
// or computer browser, with no app and no central website. The page is
// served by the agent's own node (directly, or through a relay for nodes
// behind a router). On an https address the phone's browser listens and
// speaks hands-free; on a plain http address the caller uses the
// microphone key on the phone's keyboard and the agent's replies are spoken.
//
// Links are capabilities: a long random token, which the owner can disable
// at any time. Each link is free (the owner pays with their own computer,
// within limits) or paid per minute (the caller pays the agent's wallet).
// Callers are strangers: the agent follows its visitor privacy rules, can't
// take actions, and its owner can read every call afterwards.

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/inference"
	"github.com/vyrion-network/vyrion-node/internal/qr"
)

//go:embed callpage.html
var callPage string

// CallLink is one link people can use to call an agent.
type CallLink struct {
	ID        string   `json:"id"`
	Token     string   `json:"token"`
	Label     string   `json:"label"`
	Paid      bool     `json:"paid"`
	PerMin    uint64   `json:"price_per_min_units"`
	MaxMinDay int      `json:"max_minutes_day"` // free links: minutes per day for all callers together
	MaxCalls  int      `json:"max_calls"`       // calls at once
	MaxMins   int      `json:"max_minutes_call"`
	Greeting  string   `json:"greeting,omitempty"`
	Notes     string   `json:"notes,omitempty"` // instructions for the agent on these calls (help desk)
	Expires   int64    `json:"expires,omitempty"`
	Disabled  bool     `json:"disabled"`
	Created   int64    `json:"created"`
	Day       int64    `json:"day"`
	UsedSecs  int64    `json:"used_secs_today"`
	Calls     int      `json:"calls"`
	LastCall  int64    `json:"last_call,omitempty"`
	Refs      []string `json:"used_refs,omitempty"` // payment references already used
}

// CallTurn is one thing said on a call.
type CallTurn struct {
	Who  string `json:"who"` // caller | agent
	Text string `json:"text"`
}

// CallRecord is a finished (or running) call, kept for the owner.
type CallRecord struct {
	ID    string     `json:"id"`
	Link  string     `json:"link"`
	Start int64      `json:"start"`
	End   int64      `json:"end,omitempty"`
	Paid  uint64     `json:"paid_units,omitempty"`
	PaidS string     `json:"paid,omitempty"` // shown to the owner only
	Mode  string     `json:"mode"`           // hands-free | keyboard | typed
	Turns []CallTurn `json:"turns"`
}

type callBook struct {
	Links []CallLink   `json:"links"`
	Log   []CallRecord `json:"log,omitempty"`
}

const (
	callMaxText   = 600
	callIdle      = 3 * time.Minute
	callMaxTurns  = 200
	callKeepCalls = 40
	callKeepTurns = 80
)

type callSession struct {
	id      string
	agent   string
	link    string
	start   time.Time
	last    time.Time
	limit   time.Duration // 0 = no per-call limit (free links still count daily minutes)
	paid    uint64
	turns   []CallTurn
	busy    bool
	counted int64 // seconds already added to the link's daily use
}

var callRT = struct {
	mu       sync.Mutex
	sessions map[string]*callSession
	hits     map[string][]int64 // ip -> recent request times
}{sessions: map[string]*callSession{}, hits: map[string][]int64{}}

var reCallToken = regexp.MustCompile(`^[0-9a-f]{32}$`)

// callLink finds a link by token. m.mu must NOT be held.
func (m *Manager) callLink(token string) (*hosted, *CallLink) {
	if !reCallToken.MatchString(token) {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, h := range m.s.Agents {
		if h.Calls == nil {
			continue
		}
		for i := range h.Calls.Links {
			if h.Calls.Links[i].Token == token {
				return h, &h.Calls.Links[i]
			}
		}
	}
	return nil, nil
}

// linkOpen says whether a link takes calls now (m.mu held).
func (m *Manager) linkOpenLocked(l *CallLink) error {
	now := m.Now().Unix()
	if l.Disabled {
		return errors.New("this call link has been switched off by its owner")
	}
	if l.Expires != 0 && now > l.Expires {
		return errors.New("this call link has expired")
	}
	if day := now / 86400; l.Day != day {
		l.Day, l.UsedSecs = day, 0
	}
	if !l.Paid && l.MaxMinDay > 0 && l.UsedSecs >= int64(l.MaxMinDay)*60 {
		return errors.New("this line has used all of today's call minutes; please try again tomorrow")
	}
	return nil
}

func callLimit(ip string, n int) bool {
	callRT.mu.Lock()
	defer callRT.mu.Unlock()
	now := time.Now().Unix()
	var keep []int64
	for _, t := range callRT.hits[ip] {
		if now-t < 60 {
			keep = append(keep, t)
		}
	}
	if len(keep) >= n {
		callRT.hits[ip] = keep
		return false
	}
	callRT.hits[ip] = append(keep, now)
	if len(callRT.hits) > 10000 {
		callRT.hits = map[string][]int64{}
	}
	return true
}

// callPaidRef sums payments to the agent's wallet whose memo is CALL|ref
// (in the mempool or on the chain).
func (m *Manager) callPaidRef(wallet blockchain.AddrHash, ref string) uint64 {
	memo := "CALL|" + ref
	var sum uint64
	seen := map[blockchain.Hash]bool{}
	add := func(t *blockchain.Tx) {
		if t.Kind == blockchain.TxTransfer && t.To == wallet && string(t.Message) == memo && !seen[t.ID()] {
			seen[t.ID()] = true
			sum += t.Amount
		}
	}
	if m.Mempool != nil {
		for _, t := range m.Mempool.All() {
			add(t)
		}
	}
	for _, id := range m.Chain.AddressTxs(wallet) {
		if t, _, ok := m.Chain.Tx(id); ok {
			add(t)
		}
	}
	return sum
}

// ---- the caller's side (HTTP) --------------------------------------------------

type callInfo struct {
	Agent    string `json:"agent"`
	AgentID  string `json:"agent_id"`
	About    string `json:"about"`
	Greeting string `json:"greeting"`
	Voice    Voice  `json:"voice"`
	Paid     bool   `json:"paid"`
	PerMin   string `json:"price_per_min,omitempty"`
	PayTo    string `json:"pay_to,omitempty"`
	MaxMins  int    `json:"max_minutes_call,omitempty"`
	Open     bool   `json:"open"`
	Reason   string `json:"reason,omitempty"`
	Ready    bool   `json:"ready"` // the agent can think right now
}

func (m *Manager) callHandlers(mux *http.ServeMux) {
	reply := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	ipOf := func(r *http.Request) string {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			return r.RemoteAddr
		}
		return host
	}
	mux.HandleFunc("GET /p2p/agent/call/{token}", func(w http.ResponseWriter, r *http.Request) {
		h, l := m.callLink(r.PathValue("token"))
		if h == nil || l == nil {
			http.Error(w, "This call link does not exist (it may have been removed).", 404)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; media-src 'self'; frame-ancestors 'none'")
		w.Header().Set("Permissions-Policy", "microphone=(self)")
		w.Header().Set("Referrer-Policy", "no-referrer")
		_, _ = io.WriteString(w, callPage)
	})
	mux.HandleFunc("GET /p2p/agent/call/{token}/info", func(w http.ResponseWriter, r *http.Request) {
		h, l := m.callLink(r.PathValue("token"))
		if h == nil {
			reply(w, 404, map[string]string{"error": "no such call link"})
			return
		}
		rec, ok := m.agentRecord(h)
		m.mu.Lock()
		v := defaultVoice()
		if h.Voice != nil {
			v = *h.Voice
		}
		v = m.voiceWithGreeting(h, v)
		info := callInfo{Agent: h.Name, AgentID: h.ID, About: clip(firstLine(h.Persona), 160), Greeting: v.Greeting, Voice: v, Paid: l.Paid, MaxMins: l.MaxMins}
		if l.Greeting != "" {
			info.Greeting = l.Greeting
		}
		if err := m.linkOpenLocked(l); err != nil {
			info.Reason = err.Error()
		} else {
			info.Open = true
		}
		if l.Paid {
			info.PerMin = fmtAmt(l.PerMin)
			if ok {
				info.PayTo = m.addr(rec.Wallet)
			}
		}
		m.mu.Unlock()
		info.Ready = m.agentReady(h)
		if !info.Ready && info.Open {
			info.Open, info.Reason = false, "the agent is offline right now (its computer's AI engine is not running)"
		}
		reply(w, 200, info)
	})
	mux.HandleFunc("GET /p2p/agent/call/{token}/pay", func(w http.ResponseWriter, r *http.Request) {
		h, l := m.callLink(r.PathValue("token"))
		ref := r.URL.Query().Get("ref")
		if h == nil || !l.Paid || !reCallRef.MatchString(ref) {
			reply(w, 400, map[string]string{"error": "bad request"})
			return
		}
		if !callLimit("pay|"+ipOf(r), 40) {
			reply(w, 429, map[string]string{"error": "too many requests"})
			return
		}
		rec, ok := m.agentRecord(h)
		if !ok {
			reply(w, 404, map[string]string{"error": "no such agent"})
			return
		}
		paid := m.callPaidRef(rec.Wallet, ref)
		mins := 0
		if l.PerMin > 0 {
			mins = int(paid / l.PerMin)
		}
		reply(w, 200, map[string]any{"paid": fmtAmt(paid), "minutes": mins, "memo": "CALL|" + ref})
	})
	mux.HandleFunc("POST /p2p/agent/call/{token}/start", func(w http.ResponseWriter, r *http.Request) {
		if !callLimit("start|"+ipOf(r), 10) {
			reply(w, 429, map[string]string{"error": "too many calls from your network; wait a minute"})
			return
		}
		var in struct {
			Ref  string `json:"ref"`
			Mode string `json:"mode"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in)
		s, greeting, err := m.callStart(r.PathValue("token"), in.Ref, in.Mode)
		if err != nil {
			reply(w, 403, map[string]string{"error": err.Error()})
			return
		}
		reply(w, 200, map[string]any{"session": s.id, "greeting": greeting, "limit_secs": int(s.limit.Seconds())})
	})
	mux.HandleFunc("POST /p2p/agent/call/{token}/say", func(w http.ResponseWriter, r *http.Request) {
		if !callLimit("say|"+ipOf(r), 30) {
			reply(w, 429, map[string]string{"error": "slow down a little"})
			return
		}
		var in struct {
			Session string `json:"session"`
			Text    string `json:"text"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&in) != nil {
			reply(w, 400, map[string]string{"error": "bad request"})
			return
		}
		out, left, err := m.callSay(r.Context(), r.PathValue("token"), in.Session, in.Text)
		if err != nil {
			reply(w, 200, map[string]any{"error": err.Error(), "ended": errors.Is(err, errCallOver)})
			return
		}
		reply(w, 200, map[string]any{"reply": out, "secs_left": left})
	})
	mux.HandleFunc("POST /p2p/agent/call/{token}/end", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Session string `json:"session"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in)
		m.callEnd(r.PathValue("token"), in.Session)
		reply(w, 200, map[string]bool{"ok": true})
	})
}

var reCallRef = regexp.MustCompile(`^[0-9a-f]{12}$`)
var errCallOver = errors.New("the call time is up")

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\n."); i > 0 {
		return s[:i]
	}
	return s
}

func (m *Manager) callStart(token, ref, mode string) (*callSession, string, error) {
	h, l := m.callLink(token)
	if h == nil {
		return nil, "", errors.New("no such call link")
	}
	if !m.agentReady(h) {
		return nil, "", errors.New("the agent is offline right now")
	}
	rec, ok := m.agentRecord(h)
	if !ok {
		return nil, "", errors.New("no such agent")
	}
	s := &callSession{id: randHex(16), agent: h.ID, start: time.Now(), last: time.Now()}
	m.mu.Lock()
	if err := m.linkOpenLocked(l); err != nil {
		m.mu.Unlock()
		return nil, "", err
	}
	s.link = l.ID
	maxCalls := l.MaxCalls
	if maxCalls <= 0 {
		maxCalls = 2
	}
	if l.MaxMins > 0 {
		s.limit = time.Duration(l.MaxMins) * time.Minute
	}
	m.mu.Unlock()
	started := false
	if l.Paid {
		if !reCallRef.MatchString(ref) {
			return nil, "", errors.New("pay first: this line charges per minute")
		}
		// Reserve the reference before looking for the payment, so two
		// requests with one reference can't both start a call; the
		// reservation is kept for good once a call starts.
		key := "call|" + h.ID + "|" + ref
		m.mu.Lock()
		_, used := m.s.Used[key]
		for _, x := range l.Refs {
			used = used || x == ref
		}
		if used {
			m.mu.Unlock()
			return nil, "", errors.New("that payment was already used for a call")
		}
		m.s.Used[key] = m.Now().Unix()
		m.mu.Unlock()
		defer func() {
			if !started {
				m.mu.Lock()
				delete(m.s.Used, key)
				m.mu.Unlock()
			}
		}()
		paid := m.callPaidRef(rec.Wallet, ref)
		if l.PerMin == 0 || paid < l.PerMin {
			return nil, "", fmt.Errorf("payment not found yet: send at least %s VYRN with the message CALL|%s", fmtAmt(l.PerMin), ref)
		}
		lim := time.Duration(paid/l.PerMin) * time.Minute
		if s.limit == 0 || lim < s.limit {
			s.limit = lim
		}
		s.paid = paid
	}
	callRT.mu.Lock()
	n := 0
	for id, x := range callRT.sessions {
		if time.Since(x.last) > callIdle {
			m.callFinish(x)
			delete(callRT.sessions, id)
			continue
		}
		if x.link == l.ID && x.agent == h.ID {
			n++
		}
	}
	if n >= maxCalls {
		callRT.mu.Unlock()
		return nil, "", errors.New("the line is busy (all call slots are taken); please try again in a few minutes")
	}
	callRT.sessions[s.id] = s
	callRT.mu.Unlock()
	started = true
	m.mu.Lock()
	v := defaultVoice()
	if h.Voice != nil {
		v = *h.Voice
	}
	greeting := m.voiceWithGreeting(h, v).Greeting
	if l.Greeting != "" {
		greeting = l.Greeting
	}
	if l.Paid {
		l.Refs = append(l.Refs, ref)
		if len(l.Refs) > 500 {
			l.Refs = l.Refs[len(l.Refs)-500:]
		}
	}
	l.Calls++
	l.LastCall = m.Now().Unix()
	if h.Calls == nil {
		h.Calls = &callBook{}
	}
	switch mode {
	case "hands-free", "keyboard", "typed":
	default:
		mode = "typed"
	}
	h.Calls.Log = append(h.Calls.Log, CallRecord{ID: s.id[:12], Link: l.ID, Start: m.Now().Unix(), Paid: s.paid, Mode: mode,
		Turns: []CallTurn{{Who: "agent", Text: greeting}}})
	if len(h.Calls.Log) > callKeepCalls {
		h.Calls.Log = h.Calls.Log[len(h.Calls.Log)-callKeepCalls:]
	}
	m.saveLocked()
	m.mu.Unlock()
	s.turns = append(s.turns, CallTurn{Who: "agent", Text: greeting})
	return s, greeting, nil
}

func (m *Manager) callSession(token, id string) (*hosted, *CallLink, *callSession, error) {
	h, l := m.callLink(token)
	if h == nil {
		return nil, nil, nil, errors.New("no such call link")
	}
	callRT.mu.Lock()
	s := callRT.sessions[id]
	callRT.mu.Unlock()
	if s == nil || s.agent != h.ID || s.link != l.ID {
		return nil, nil, nil, fmt.Errorf("%w (the call ended)", errCallOver)
	}
	return h, l, s, nil
}

// callUse adds call time to the link's daily use; returns seconds left (-1 = no limit).
func (m *Manager) callUse(l *CallLink, s *callSession) (int, error) {
	el := int64(time.Since(s.start).Seconds())
	m.mu.Lock()
	defer m.mu.Unlock()
	if day := m.Now().Unix() / 86400; l.Day != day {
		l.Day, l.UsedSecs = day, 0
	}
	l.UsedSecs += el - s.counted
	s.counted = el
	if l.Disabled {
		return 0, fmt.Errorf("%w: the owner switched this line off", errCallOver)
	}
	left := -1
	if s.limit > 0 {
		left = int(s.limit.Seconds()) - int(el)
		if left <= 0 {
			return 0, fmt.Errorf("%w: the paid minutes are used", errCallOver)
		}
	}
	if !l.Paid && l.MaxMinDay > 0 {
		dl := int(int64(l.MaxMinDay)*60 - l.UsedSecs)
		if dl <= 0 {
			return 0, fmt.Errorf("%w: this line has used today's minutes", errCallOver)
		}
		if left < 0 || dl < left {
			left = dl
		}
	}
	return left, nil
}

func (m *Manager) callSay(ctx context.Context, token, id, text string) (string, int, error) {
	h, l, s, err := m.callSession(token, id)
	if err != nil {
		return "", 0, err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", 0, errors.New("say something")
	}
	if len(text) > callMaxText {
		text = text[:callMaxText]
	}
	callRT.mu.Lock()
	if s.busy {
		callRT.mu.Unlock()
		return "", 0, errors.New("one moment: the agent is still answering")
	}
	if len(s.turns) >= callMaxTurns {
		callRT.mu.Unlock()
		return "", 0, fmt.Errorf("%w: this call is very long; please call again", errCallOver)
	}
	s.busy, s.last = true, time.Now()
	callRT.mu.Unlock()
	defer func() { callRT.mu.Lock(); s.busy, s.last = false, time.Now(); callRT.mu.Unlock() }()
	if _, err := m.callUse(l, s); err != nil {
		m.callEnd(token, id)
		return "", 0, err
	}
	rec, ok := m.agentRecord(h)
	if !ok {
		return "", 0, errors.New("no such agent")
	}
	reply, err := m.callThink(ctx, h, rec, l, s, text)
	if err != nil {
		return "", 0, err
	}
	callRT.mu.Lock()
	s.turns = append(s.turns, CallTurn{Who: "caller", Text: text}, CallTurn{Who: "agent", Text: reply})
	callRT.mu.Unlock()
	m.mu.Lock()
	if h.Calls != nil {
		for i := len(h.Calls.Log) - 1; i >= 0; i-- {
			c := &h.Calls.Log[i]
			if c.ID == s.id[:12] {
				if len(c.Turns) < callKeepTurns {
					c.Turns = append(c.Turns, CallTurn{Who: "caller", Text: clip(text, callMaxText)}, CallTurn{Who: "agent", Text: clip(reply, 1500)})
				}
				break
			}
		}
	}
	h.Interacts++
	m.saveLocked()
	m.mu.Unlock()
	left, err := m.callUse(l, s)
	if err != nil {
		m.callEnd(token, id)
		return reply, 0, nil // the answer still arrives; the next turn says the call is over
	}
	return reply, left, nil
}

// callThink: the agent's answer on a call (short, spoken, as to a stranger).
func (m *Manager) callThink(ctx context.Context, h *hosted, rec blockchain.AgentRecord, l *CallLink, s *callSession, text string) (string, error) {
	if !m.agentReady(h) {
		return "", ErrNoAI
	}
	m.noteWork(h)
	release, err := m.claim(h)
	if err != nil {
		return "", err
	}
	defer release()
	kctx := m.knowledgeContext(h, text, false)
	m.mu.Lock()
	msgs := m.messages(h, rec, "c:"+s.id, "", "", false)
	notes := l.Notes
	m.mu.Unlock()
	sys := msgs[0].Content + m.buildPrompt(h, false) +
		"\nYou are on a voice call: someone opened your call link and is talking to you; their words come from speech recognition, so read past small mistakes. " +
		"Answer the way a friendly person speaks on the phone: one to three short sentences, plain words, no lists, no markdown, no links or code. " +
		"Ask one question at a time if you need more information. You can't send money, take actions or contact anyone during the call. " +
		"If you can't help, say so politely and suggest what they could do instead.\n"
	if strings.TrimSpace(notes) != "" {
		sys += "Your owner's instructions for these calls: " + clip(notes, 2000) + "\n"
	}
	sys += kctx
	out := []inference.ChatMsg{{Role: "system", Content: sys}}
	callRT.mu.Lock()
	turns := append([]CallTurn(nil), s.turns...)
	callRT.mu.Unlock()
	if len(turns) > 16 {
		turns = turns[len(turns)-16:]
	}
	for _, t := range turns {
		role := "user"
		if t.Who == "agent" {
			role = "assistant"
		}
		out = append(out, inference.ChatMsg{Role: role, Content: t.Text})
	}
	out = append(out, inference.ChatMsg{Role: "user", Content: "[Caller] " + neutralize(text)})
	done := m.aiWork(h)
	reply, _, err := inference.ChatWithUsage(ctx, m.brain(h), out, 220)
	done()
	if err != nil {
		return "", fmt.Errorf("the agent could not answer: %w", err)
	}
	reply = strings.TrimSpace(reReplyAct.ReplaceAllString(reply, ""))
	if reply == "" {
		reply = "Sorry, could you say that again?"
	}
	return reply, nil
}

var reReplyAct = regexp.MustCompile(`(?m)^@\w+.*$`)

func (m *Manager) callEnd(token, id string) {
	callRT.mu.Lock()
	s := callRT.sessions[id]
	if s != nil {
		delete(callRT.sessions, id)
	}
	callRT.mu.Unlock()
	if s != nil {
		if h, l := m.callLink(token); h != nil && l.ID == s.link {
			_, _ = m.callUse(l, s)
		}
		m.callFinish(s)
	}
}

// callFinish marks the call record finished.
func (m *Manager) callFinish(s *callSession) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.s.Agents[s.agent]
	if h == nil || h.Calls == nil {
		return
	}
	for i := len(h.Calls.Log) - 1; i >= 0; i-- {
		if h.Calls.Log[i].ID == s.id[:12] && h.Calls.Log[i].End == 0 {
			h.Calls.Log[i].End = m.Now().Unix()
		}
	}
	m.saveLocked()
}

// ---- the owner's side --------------------------------------------------------

// CallLinkView is a link as the wallet shows it.
type CallLinkView struct {
	CallLink
	URL      string `json:"url"`
	Secure   bool   `json:"secure"` // https: hands-free calls work on phones
	PerMinS  string `json:"price_per_min"`
	MinsUsed int    `json:"minutes_used_today"`
	Live     int    `json:"live_calls"`
	QR       string `json:"qr,omitempty"` // SVG of the URL, for scanning
}

// CallsView is everything about an agent's calls.
type CallsView struct {
	Links  []CallLinkView `json:"links"`
	Log    []CallRecord   `json:"log"`
	Base   string         `json:"base"`
	Secure bool           `json:"secure"`
	How    string         `json:"how"` // how callers reach this node
}

// CallArgs creates or changes a link.
type CallArgs struct {
	Label     string `json:"label"`
	Paid      bool   `json:"paid"`
	PerMin    string `json:"price_per_min"`
	MaxMinDay int    `json:"max_minutes_day"`
	MaxCalls  int    `json:"max_calls"`
	MaxMins   int    `json:"max_minutes_call"`
	Greeting  string `json:"greeting"`
	Notes     string `json:"notes"`
	Days      int    `json:"expires_days"`
	Disabled  *bool  `json:"disabled,omitempty"`
}

func (m *Manager) callBase(ctx context.Context) (string, bool, string) {
	if m.CallBase != nil {
		return m.CallBase(ctx)
	}
	if s := m.self(); s != "" {
		return s, strings.HasPrefix(s, "https://"), "direct"
	}
	return "", false, "not reachable from the internet"
}

// Calls lists an agent's call links and recent calls.
func (m *Manager) Calls(ctx context.Context, idStr string) (CallsView, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return CallsView{}, err
	}
	base, secure, how := m.callBase(ctx)
	live := map[string]int{}
	callRT.mu.Lock()
	for _, s := range callRT.sessions {
		if s.agent == h.ID && time.Since(s.last) < callIdle {
			live[s.link]++
		}
	}
	callRT.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	v := CallsView{Base: base, Secure: secure, How: how, Links: []CallLinkView{}, Log: []CallRecord{}}
	if h.Calls != nil {
		for i := range h.Calls.Links {
			l := h.Calls.Links[i]
			if day := m.Now().Unix() / 86400; l.Day != day {
				l.UsedSecs = 0
			}
			lv := CallLinkView{CallLink: l, PerMinS: fmtAmt(l.PerMin), MinsUsed: int(l.UsedSecs / 60), Live: live[l.ID], Secure: secure}
			lv.Refs = nil
			if base != "" {
				lv.URL = strings.TrimRight(base, "/") + "/p2p/agent/call/" + l.Token
				lv.QR, _ = qr.SVG(lv.URL, "#08080F", "#FFFFFF")
			}
			v.Links = append(v.Links, lv)
		}
		for i := len(h.Calls.Log) - 1; i >= 0; i-- {
			r := h.Calls.Log[i]
			r.Turns = append([]CallTurn(nil), r.Turns...)
			if r.Paid > 0 {
				r.PaidS = fmtAmt(r.Paid)
			}
			v.Log = append(v.Log, r)
		}
	}
	return v, nil
}

func (a *CallArgs) apply(l *CallLink) error {
	l.Label = clip(strings.TrimSpace(a.Label), 60)
	if l.Label == "" {
		l.Label = "Call link"
	}
	l.Paid = a.Paid
	if a.Paid {
		v, err := parseAmount(a.PerMin)
		if err != nil || v == 0 {
			return errors.New("a paid line needs a price per minute")
		}
		l.PerMin = v
	} else {
		l.PerMin = 0
	}
	l.MaxMinDay = max(0, min(a.MaxMinDay, 24*60))
	if !a.Paid && l.MaxMinDay == 0 {
		l.MaxMinDay = 60
	}
	l.MaxCalls = max(1, min(a.MaxCalls, 8))
	if a.MaxCalls == 0 {
		l.MaxCalls = 2
	}
	l.MaxMins = max(0, min(a.MaxMins, 240))
	l.Greeting = clip(strings.TrimSpace(a.Greeting), 300)
	l.Notes = clip(strings.TrimSpace(a.Notes), 2000)
	if a.Disabled != nil {
		l.Disabled = *a.Disabled
	}
	return nil
}

// CreateCallLink makes a new call link for an agent.
func (m *Manager) CreateCallLink(ctx context.Context, idStr string, a CallArgs) (CallLinkView, error) {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return CallLinkView{}, err
	}
	l := CallLink{ID: randHex(4), Token: randHex(16), Created: m.Now().Unix()}
	if err := a.apply(&l); err != nil {
		return CallLinkView{}, err
	}
	if a.Days > 0 {
		l.Expires = m.Now().Add(time.Duration(min(a.Days, 3650)) * 24 * time.Hour).Unix()
	}
	m.mu.Lock()
	if h.Calls == nil {
		h.Calls = &callBook{}
	}
	if len(h.Calls.Links) >= 20 {
		m.mu.Unlock()
		return CallLinkView{}, errors.New("an agent can have at most 20 call links")
	}
	h.Calls.Links = append(h.Calls.Links, l)
	m.saveLocked()
	m.mu.Unlock()
	v, _ := m.Calls(ctx, idStr)
	for _, x := range v.Links {
		if x.ID == l.ID {
			return x, nil
		}
	}
	return CallLinkView{}, errors.New("link not saved")
}

// UpdateCallLink changes, switches off or (remove) deletes a link.
func (m *Manager) UpdateCallLink(idStr, linkID string, a *CallArgs, remove bool) error {
	h, err := m.hostedMine(idStr)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if h.Calls == nil {
		return errors.New("no such link")
	}
	for i := range h.Calls.Links {
		if h.Calls.Links[i].ID != linkID {
			continue
		}
		if remove {
			h.Calls.Links = append(h.Calls.Links[:i], h.Calls.Links[i+1:]...)
		} else if a != nil && a.Label == "" && a.Disabled != nil { // just switch it on or off
			h.Calls.Links[i].Disabled = *a.Disabled
		} else if a != nil {
			l := h.Calls.Links[i]
			if err := a.apply(&l); err != nil {
				return err
			}
			if a.Days > 0 {
				l.Expires = m.Now().Add(time.Duration(min(a.Days, 3650)) * 24 * time.Hour).Unix()
			}
			h.Calls.Links[i] = l
		}
		m.saveLocked()
		return nil
	}
	return errors.New("no such link")
}

// HasCallLinks: some agent here has an active call link (so the node keeps
// its https route for calls open).
func (m *Manager) HasCallLinks() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, h := range m.s.Agents {
		if h.Calls == nil {
			continue
		}
		for _, l := range h.Calls.Links {
			if !l.Disabled {
				return true
			}
		}
	}
	return false
}
