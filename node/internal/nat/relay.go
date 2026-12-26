package nat

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ---- reachability check (any node) ------------------------------------------------

// ReachResult is what a peer saw when it dialled back.
type ReachResult struct {
	IP        string `json:"ip"`        // the address the peer saw us come from
	Reachable bool   `json:"reachable"` // it could open our P2P port
	Error     string `json:"error,omitempty"`
}

// Server provides /p2p/net/reach (dial-back check) and, on publicly
// reachable nodes, the relay endpoints.
type Server struct {
	Log   *slog.Logger
	Relay *Relay // nil = not a relay
	// Probe checks that a URL is a Vyrion node on our network (GET /p2p/chain/tip).
	Probe func(ctx context.Context, url string) bool
	// Learn, if set, is told about a caller that passed the dial-back check:
	// it is a reachable Vyrion node on our network at that URL (its own IP),
	// so it can be shared with other nodes as a peer.
	Learn func(url string)

	mu    sync.Mutex
	asked map[string]time.Time // dial-back rate limit per IP
}

func remoteIP(r *http.Request) string {
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return ip
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /p2p/net/reach", s.reach)
	if s.Relay != nil {
		s.Relay.routes(mux)
	} else {
		mux.HandleFunc("GET /p2p/relay/info", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, RelayInfo{})
		})
	}
	return mux
}

// reach dials back to the caller's own IP (never anywhere else) on the port it
// names, fetching only /p2p/chain/tip, at most once per 10 s per IP.
func (s *Server) reach(w http.ResponseWriter, r *http.Request) {
	ip := remoteIP(r)
	port, err := strconv.Atoi(r.URL.Query().Get("port"))
	if err != nil || port < 1024 || port > 65535 {
		writeJSON(w, 400, ReachResult{IP: ip, Error: "port must be 1024-65535"})
		return
	}
	s.mu.Lock()
	if s.asked == nil {
		s.asked = map[string]time.Time{}
	}
	if t, ok := s.asked[ip]; ok && time.Since(t) < 10*time.Second {
		s.mu.Unlock()
		writeJSON(w, 429, ReachResult{IP: ip, Error: "try again in a few seconds"})
		return
	}
	s.asked[ip] = time.Now()
	if len(s.asked) > 10_000 {
		for k, t := range s.asked {
			if time.Since(t) > time.Minute {
				delete(s.asked, k)
			}
		}
	}
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	u := "http://" + net.JoinHostPort(ip, strconv.Itoa(port))
	ok := s.Probe != nil && s.Probe(ctx, u)
	if ok && s.Learn != nil {
		s.Learn(u)
	}
	writeJSON(w, 200, ReachResult{IP: ip, Reachable: ok})
}

// CheckReach asks peer to dial back to our port.
func CheckReach(ctx context.Context, c *http.Client, peer string, port int) (ReachResult, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(peer, "/")+"/p2p/net/reach?port="+strconv.Itoa(port), nil)
	resp, err := c.Do(req)
	if err != nil {
		return ReachResult{}, err
	}
	defer resp.Body.Close()
	var out ReachResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out); err != nil {
		return out, err
	}
	if resp.StatusCode != 200 {
		return out, errors.New(out.Error)
	}
	return out, nil
}

// ---- relay server (public nodes) ---------------------------------------------------

// Paths a relay forwards to a node behind NAT: its agents, and transaction
// relay so callers can hand deposits straight to the host.
func relayAllowed(method, path string) bool {
	return strings.HasPrefix(path, "/p2p/agent/") || (method == "POST" && path == "/p2p/chain/tx")
}

const (
	maxRelayBody  = 64 << 10
	maxRelayReply = 1 << 20
	relayWait     = 270 * time.Second // agent replies can take minutes on CPU
	pollWait      = 25 * time.Second
	tunnelIdle    = 2 * time.Minute
)

// RelayedRequest is one request forwarded to a node through its tunnel.
type RelayedRequest struct {
	ID       string `json:"id"`
	Method   string `json:"method"`
	Path     string `json:"path"`
	Query    string `json:"query,omitempty"`
	Type     string `json:"content_type,omitempty"`
	Body     []byte `json:"body,omitempty"`
	ClientIP string `json:"client_ip"`
}

// RelayedReply is the node's answer.
type RelayedReply struct {
	ID     string `json:"id"`
	Status int    `json:"status"`
	Type   string `json:"content_type,omitempty"`
	Body   []byte `json:"body,omitempty"`
}

type tunnel struct {
	queue    chan *pendingReq
	inflight map[string]*pendingReq
	lastPoll time.Time
	ip       string // the address that registered it
}

type pendingReq struct {
	req  RelayedRequest
	done chan RelayedReply
}

// Relay forwards public requests to nodes behind NAT over their outbound
// long-poll connection. A tunnel's id is derived from a secret only its node
// knows, so its URL is stable across restarts and can't be hijacked.
type Relay struct {
	Max int // tunnels (default 64)
	Log *slog.Logger
	// Enabled reports whether to accept new tunnels (only nodes that are
	// themselves publicly reachable relay); nil = always.
	Enabled func() bool
	// HTTPS returns this relay's https base address ("" = none).
	HTTPS func() string

	mu      sync.Mutex
	tunnels map[string]*tunnel
	seq     atomic.Uint64
}

// RelayInfo is advertised at /p2p/relay/info.
type RelayInfo struct {
	Relay   bool   `json:"relay"`
	Tunnels int    `json:"tunnels"`
	Max     int    `json:"max"`
	HTTPS   string `json:"https,omitempty"` // this relay's https address (for calls from phones)
}

// TunnelID is the public id for a tunnel secret.
func TunnelID(secret string) string {
	h := sha256.Sum256([]byte("vyrion-relay-v1|" + secret))
	return hex.EncodeToString(h[:12])
}

func (rl *Relay) on() bool { return rl.Enabled == nil || rl.Enabled() }

func (rl *Relay) max() int {
	if rl.Max <= 0 {
		return 64
	}
	return rl.Max
}

func (rl *Relay) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /p2p/relay/info", func(w http.ResponseWriter, r *http.Request) {
		rl.mu.Lock()
		n := len(rl.tunnels)
		rl.mu.Unlock()
		ri := RelayInfo{Relay: rl.on(), Tunnels: n, Max: rl.max()}
		if rl.HTTPS != nil {
			ri.HTTPS = rl.HTTPS()
		}
		writeJSON(w, 200, ri)
	})
	mux.HandleFunc("POST /p2p/relay/poll", rl.poll)
	mux.HandleFunc("POST /p2p/relay/reply", rl.reply)
	mux.HandleFunc("/r/", rl.forward)
}

type pollReq struct {
	Secret string `json:"secret"`
	NoWait bool   `json:"nowait,omitempty"` // register and return at once
}

// tunnelsPerIP caps the tunnels one address can hold, so one client can't
// take every slot of the relay.
const tunnelsPerIP = 4

func (rl *Relay) tunnelFor(secret string, create bool, ip string) (*tunnel, string, error) {
	if len(secret) < 32 || len(secret) > 128 {
		return nil, "", errors.New("bad secret")
	}
	id := TunnelID(secret)
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.tunnels == nil {
		rl.tunnels = map[string]*tunnel{}
	}
	for k, t := range rl.tunnels { // drop tunnels whose node went away
		if time.Since(t.lastPoll) > tunnelIdle && len(t.inflight) == 0 {
			delete(rl.tunnels, k)
		}
	}
	t := rl.tunnels[id]
	if t == nil {
		if !create {
			return nil, id, errors.New("unknown tunnel")
		}
		if len(rl.tunnels) >= rl.max() {
			return nil, id, errors.New("relay full")
		}
		n := 0
		for _, o := range rl.tunnels {
			if o.ip == ip {
				n++
			}
		}
		if n >= tunnelsPerIP {
			return nil, id, errors.New("too many tunnels from your address")
		}
		t = &tunnel{queue: make(chan *pendingReq, 32), inflight: map[string]*pendingReq{}, ip: ip}
		rl.tunnels[id] = t
	}
	t.lastPoll = time.Now()
	return t, id, nil
}

// poll: the node behind NAT waits here for requests (long poll).
func (rl *Relay) poll(w http.ResponseWriter, r *http.Request) {
	var p pollReq
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&p) != nil {
		writeJSON(w, 400, map[string]string{"error": "bad request"})
		return
	}
	t, id, err := rl.tunnelFor(p.Secret, rl.on(), remoteIP(r))
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("X-Vyrion-Tunnel", id)
	var batch []RelayedRequest
	wait := pollWait
	if p.NoWait {
		wait = time.Millisecond
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case pr := <-t.queue:
		batch = append(batch, pr.req)
	drain:
		for len(batch) < 8 {
			select {
			case pr2 := <-t.queue:
				batch = append(batch, pr2.req)
			default:
				break drain
			}
		}
	case <-timer.C:
	case <-r.Context().Done():
		return
	}
	rl.mu.Lock()
	t.lastPoll = time.Now()
	rl.mu.Unlock()
	writeJSON(w, 200, map[string]any{"tunnel": id, "requests": batch})
}

type replyMsg struct {
	Secret  string         `json:"secret"`
	Replies []RelayedReply `json:"replies"`
}

func (rl *Relay) reply(w http.ResponseWriter, r *http.Request) {
	var m replyMsg
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRelayReply+(64<<10))).Decode(&m) != nil {
		writeJSON(w, 400, map[string]string{"error": "bad request"})
		return
	}
	t, _, err := rl.tunnelFor(m.Secret, false, remoteIP(r))
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": err.Error()})
		return
	}
	for _, rep := range m.Replies {
		rl.mu.Lock()
		pr := t.inflight[rep.ID]
		delete(t.inflight, rep.ID)
		rl.mu.Unlock()
		if pr != nil {
			pr.done <- rep
		}
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// forward: a caller reaches /r/<tunnel>/<path>; the request is queued for the
// node and the caller waits for its reply.
func (rl *Relay) forward(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/r/")
	id, path, ok := strings.Cut(rest, "/")
	path = "/" + path
	if !ok || !relayAllowed(r.Method, path) {
		writeJSON(w, 404, map[string]string{"error": "not relayed"})
		return
	}
	rl.mu.Lock()
	t := rl.tunnels[id]
	rl.mu.Unlock()
	if t == nil || time.Since(t.lastPoll) > tunnelIdle {
		writeJSON(w, 502, map[string]string{"error": "that node is not connected to this relay right now"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRelayBody))
	if err != nil {
		writeJSON(w, 413, map[string]string{"error": "request too large"})
		return
	}
	pr := &pendingReq{req: RelayedRequest{ID: strconv.FormatUint(rl.seq.Add(1), 36), Method: r.Method, Path: path,
		Query: r.URL.RawQuery, Type: r.Header.Get("Content-Type"), Body: body, ClientIP: remoteIP(r)}, done: make(chan RelayedReply, 1)}
	rl.mu.Lock()
	if len(t.inflight) >= 64 {
		rl.mu.Unlock()
		writeJSON(w, 503, map[string]string{"error": "node busy"})
		return
	}
	t.inflight[pr.req.ID] = pr
	rl.mu.Unlock()
	cleanup := func() {
		rl.mu.Lock()
		delete(t.inflight, pr.req.ID)
		rl.mu.Unlock()
	}
	select {
	case t.queue <- pr:
	default:
		cleanup()
		writeJSON(w, 503, map[string]string{"error": "node busy"})
		return
	}
	timer := time.NewTimer(relayWait)
	defer timer.Stop()
	select {
	case rep := <-pr.done:
		setRelayedHeaders(w.Header(), path, rep.Type)
		if rep.Status < 100 || rep.Status > 599 {
			rep.Status = 502
		}
		w.WriteHeader(rep.Status)
		_, _ = w.Write(rep.Body)
	case <-timer.C:
		cleanup()
		writeJSON(w, 504, map[string]string{"error": "the node did not answer in time"})
	case <-r.Context().Done():
		cleanup()
	}
}

// relayedTypes are the content types a relayed reply may carry; anything
// else is sent as a download. Pages (text/html) only for call pages.
var relayedTypes = map[string]bool{"application/json": true, "text/plain": true, "image/png": true, "image/jpeg": true,
	"image/webp": true, "image/gif": true, "audio/mpeg": true, "audio/wav": true, "audio/ogg": true, "audio/webm": true,
	"application/octet-stream": true}

// callPageCSP matches the policy a node sets on its own call pages.
const callPageCSP = "default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; media-src 'self'; frame-ancestors 'none'; base-uri 'none'"

// setRelayedHeaders sets the content type and security headers of a reply
// served on the relay's own origin for a node behind NAT. Whatever that node
// says, the relay decides what kind of content it serves.
func setRelayedHeaders(h http.Header, path, typ string) {
	mt, _, _ := mime.ParseMediaType(typ)
	switch {
	case mt == "text/html" && strings.HasPrefix(path, "/p2p/agent/call/"):
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", callPageCSP)
	case mt == "text/html":
		h.Set("Content-Type", "text/plain; charset=utf-8")
	case relayedTypes[mt]:
		h.Set("Content-Type", typ)
	case mt == "":
		h.Set("Content-Type", "application/octet-stream")
	default:
		h.Set("Content-Type", "application/octet-stream")
	}
	if h.Get("Content-Security-Policy") == "" {
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; sandbox")
	}
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
}

// ---- tunnel client (nodes behind NAT) -------------------------------------------------

// Tunnel keeps this node reachable through a relay: it long-polls the relay
// and serves each forwarded request with Handler, as if it arrived directly.
type Tunnel struct {
	Relay   string       // relay base URL, e.g. http://203.0.113.5:9737
	Secret  string       // persistent; decides the public URL
	Handler http.Handler // this node's P2P handler
	Client  *http.Client
	Log     *slog.Logger

	ok atomic.Int64 // unix time of the last successful poll
}

// NewSecret makes a tunnel secret.
func NewSecret() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// URL is this node's public address through the relay.
func (t *Tunnel) URL() string { return strings.TrimRight(t.Relay, "/") + "/r/" + TunnelID(t.Secret) }

// Healthy reports whether the relay answered within the last minute.
func (t *Tunnel) Healthy() bool { return time.Now().Unix()-t.ok.Load() < 60 }

// Run polls until ctx ends, backing off while the relay is unreachable.
func (t *Tunnel) Run(ctx context.Context) {
	client := t.Client
	if client == nil {
		client = &http.Client{Timeout: pollWait + 15*time.Second}
	}
	backoff := time.Second
	fresh := true
	for ctx.Err() == nil {
		reqs, err := t.poll(ctx, client, fresh)
		fresh = err != nil
		if err != nil {
			if t.Log != nil && backoff >= 8*time.Second {
				t.Log.Warn("relay unreachable", "relay", t.Relay, "err", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, time.Minute)
			continue
		}
		backoff = time.Second
		t.ok.Store(time.Now().Unix())
		for _, rq := range reqs {
			go t.serve(ctx, client, rq)
		}
	}
}

func (t *Tunnel) pollOnce(ctx context.Context, c *http.Client) ([]RelayedRequest, error) {
	return t.poll(ctx, c, true)
}

func (t *Tunnel) poll(ctx context.Context, c *http.Client, nowait bool) ([]RelayedRequest, error) {
	body, _ := json.Marshal(pollReq{Secret: t.Secret, NoWait: nowait})
	req, _ := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(t.Relay, "/")+"/p2p/relay/poll", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out struct {
		Tunnel   string           `json:"tunnel"`
		Requests []RelayedRequest `json:"requests"`
		Error    string           `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8*(maxRelayBody+4096))).Decode(&out); err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("relay: %s %s", resp.Status, out.Error)
	}
	if subtle.ConstantTimeCompare([]byte(out.Tunnel), []byte(TunnelID(t.Secret))) != 1 {
		return nil, errors.New("relay returned the wrong tunnel")
	}
	return out.Requests, nil
}

func (t *Tunnel) serve(ctx context.Context, c *http.Client, rq RelayedRequest) {
	defer func() { _ = recover() }() // a request from the relay must never take the node down
	rep := RelayedReply{ID: rq.ID, Status: 502}
	if relayAllowed(rq.Method, rq.Path) && strings.HasPrefix(rq.Path, "/") {
		target := rq.Path
		if rq.Query != "" {
			target += "?" + rq.Query
		}
		req, err := http.NewRequestWithContext(ctx, rq.Method, target, bytes.NewReader(rq.Body))
		if err != nil {
			rep.Body = []byte(`{"error":"bad relayed request"}`)
			t.reply(ctx, c, rep)
			return
		}
		req.RequestURI = target
		if rq.Type != "" {
			req.Header.Set("Content-Type", rq.Type)
		}
		if ip := net.ParseIP(rq.ClientIP); ip != nil {
			req.RemoteAddr = net.JoinHostPort(ip.String(), "0")
		}
		rec := httptest.NewRecorder()
		t.Handler.ServeHTTP(rec, req)
		b := rec.Body.Bytes()
		if len(b) > maxRelayReply {
			b, rec.Code = []byte(`{"error":"reply too large"}`), 502
		}
		rep = RelayedReply{ID: rq.ID, Status: rec.Code, Type: rec.Header().Get("Content-Type"), Body: b}
	}
	t.reply(ctx, c, rep)
}

func (t *Tunnel) reply(ctx context.Context, c *http.Client, rep RelayedReply) {
	body, _ := json.Marshal(replyMsg{Secret: t.Secret, Replies: []RelayedReply{rep}})
	req, _ := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(t.Relay, "/")+"/p2p/relay/reply", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if resp, err := c.Do(req); err == nil {
		resp.Body.Close()
	}
}
