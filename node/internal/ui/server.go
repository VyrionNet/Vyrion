// Package ui serves the Vyrion Wallet web interface from the daemon, on the
// local RPC port only.
//
// Security model
//   - Login: `vyrion-cli openwallet` asks the daemon (over cookie-authenticated
//     RPC) for a one-time token valid 2 minutes; /ui/login exchanges it for an
//     HttpOnly, SameSite=Strict session cookie.
//   - Every API call needs that cookie AND the X-Vyrion header (which a
//     cross-site page cannot send without a CORS preflight we never allow).
//   - Host header must be localhost (blocks DNS-rebinding attacks).
package ui

import (
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/rpc"
)

//go:embed static
var static embed.FS

// StaticFS is the wallet UI's files (also served by the public explorer:
// app.css, world.js, explore.js, voice.js, logo.png).
func StaticFS() fs.FS {
	sub, _ := fs.Sub(static, "static")
	return sub
}

const (
	cookieName = "vyrion_session"
	tokenTTL   = 2 * time.Minute
	// A session lasts 30 days from the last use (it slides while the wallet is
	// used), so people do not have to run "vyrion-cli openwallet" again and
	// again. The page is only reachable from this computer, the cookie is
	// HttpOnly and SameSite=Strict, and spending still needs the wallet's
	// passphrase when the wallet is encrypted.
	sessionTTL = 30 * 24 * time.Hour
	// how often a used session's new expiry is sent to the browser and saved
	sessionRefresh = time.Hour
	// most sessions kept (one per "open wallet"); the oldest are dropped
	maxSessions = 32
)

type Server struct {
	Methods map[string]rpc.Method
	Backup  func() []byte // wallet file for the download button
	// Avatar returns an agent's picture (PNG); remote=false never contacts other nodes.
	Avatar func(id string, remote bool) []byte
	// Creation returns something an agent made (creator set: shared by another agent).
	Creation func(agent, creator, id string) (format string, body []byte, err error)
	// AgentFile returns a shareable or received file of an agent.
	AgentFile func(agent, id string) (name, kind, ext string, body []byte, err error)
	Now       func() time.Time

	// SessionFile, if set, keeps sessions across restarts (e.g. after an
	// update) so the open wallet keeps working. Only hashes are stored.
	SessionFile string

	mu       sync.Mutex
	tokens   map[string]time.Time
	sessions map[string]time.Time // sha256(session id) -> expiry
}

func sessionKey(id string) string { h := sha256.Sum256([]byte(id)); return hex.EncodeToString(h[:]) }

// LoadSessions restores sessions saved by a previous run.
func (s *Server) LoadSessions() {
	if s.SessionFile == "" {
		return
	}
	b, err := os.ReadFile(s.SessionFile)
	if err != nil {
		return
	}
	var m map[string]time.Time
	if json.Unmarshal(b, &m) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, exp := range m {
		if s.Now().Before(exp) {
			s.sessions[k] = exp
		}
	}
}

func (s *Server) saveLocked() {
	if s.SessionFile == "" {
		return
	}
	b, _ := json.Marshal(s.sessions)
	_ = os.WriteFile(s.SessionFile, b, 0o600)
}

// SaveSessions writes sessions now (call on shutdown).
func (s *Server) SaveSessions() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saveLocked()
}

func New(methods map[string]rpc.Method, backup func() []byte) *Server {
	return &Server{Methods: methods, Backup: backup, Now: time.Now,
		tokens: map[string]time.Time{}, sessions: map[string]time.Time{}}
}

func random() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// NewLoginToken returns a single-use token for /ui/login?token=...
func (s *Server) NewLoginToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := random()
	s.tokens[t] = s.Now().Add(tokenTTL)
	return t
}

func (s *Server) useToken(t string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.tokens[t]
	delete(s.tokens, t)
	return ok && s.Now().Before(exp)
}

func (s *Server) newSession() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, exp := range s.sessions { // drop expired
		if s.Now().After(exp) {
			delete(s.sessions, k)
		}
	}
	for len(s.sessions) >= maxSessions { // drop the least recently used
		oldK, oldE := "", time.Time{}
		for k, exp := range s.sessions {
			if oldK == "" || exp.Before(oldE) {
				oldK, oldE = k, exp
			}
		}
		delete(s.sessions, oldK)
	}
	id := random()
	s.sessions[sessionKey(id)] = s.Now().Add(sessionTTL)
	s.saveLocked()
	return id
}

func (s *Server) validSession(w http.ResponseWriter, r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := sessionKey(c.Value)
	exp, ok := s.sessions[k]
	now := s.Now()
	if !ok || now.After(exp) {
		return false
	}
	// sliding expiry: at most once an hour, extend it, tell the browser (its
	// cookie would otherwise run out at the time set when the wallet was
	// opened) and save it (so a crash or a closed window does not lose it)
	if exp.Sub(now) < sessionTTL-sessionRefresh {
		s.sessions[k] = now.Add(sessionTTL)
		s.saveLocked()
		if w != nil {
			http.SetCookie(w, s.cookie(c.Value))
		}
	}
	return true
}

func (s *Server) cookie(id string) *http.Cookie {
	return &http.Cookie{Name: cookieName, Value: id, Path: "/ui",
		HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: int(sessionTTL.Seconds())}
}

func localHost(h string) bool {
	host, _, err := net.SplitHostPort(h)
	if err != nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

const notSignedIn = `<!doctype html><html><head><meta charset="utf-8"><title>Vyrion Wallet</title>
<style>body{background:#08080F;color:#EEEDFB;font-family:system-ui,sans-serif;display:grid;place-items:center;height:100vh;margin:0}
div{max-width:440px;text-align:center;line-height:1.6}code{background:#1C1C2C;padding:2px 6px;border-radius:4px}</style></head>
<body><div><h2>Vyrion Wallet</h2><p>Open the wallet from the <b>Vyrion Wallet</b> shortcut, or run<br><code>vyrion-cli openwallet</code></p></div></body></html>`

func (s *Server) Handler() http.Handler {
	sub, _ := fs.Sub(static, "static")
	files := http.StripPrefix("/ui/", http.FileServer(http.FS(sub)))
	mux := http.NewServeMux()

	mux.HandleFunc("GET /ui/login", func(w http.ResponseWriter, r *http.Request) {
		if !s.useToken(r.URL.Query().Get("token")) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, notSignedIn)
			return
		}
		http.SetCookie(w, s.cookie(s.newSession()))
		http.Redirect(w, r, "/ui/", http.StatusSeeOther)
	})

	mux.HandleFunc("POST /ui/api", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vyrion") != "1" || !s.validSession(w, r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "help" { // as in vyrion-cli, for the Console page
			_ = json.NewEncoder(w).Encode(map[string]any{"result": rpc.Help(s.Methods, req.Params)})
			return
		}
		m, ok := s.Methods[req.Method]
		if !ok {
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "unknown method " + req.Method})
			return
		}
		res, err := m.Fn(req.Params)
		if err != nil {
			_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": rpc.Normalize(res)})
	})

	mux.HandleFunc("GET /ui/agent-avatar", func(w http.ResponseWriter, r *http.Request) {
		if !s.validSession(w, r) || s.Avatar == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		img := s.Avatar(r.URL.Query().Get("id"), r.URL.Query().Get("remote") != "0")
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, max-age=300")
		_, _ = w.Write(img)
	})
	mux.HandleFunc("GET /ui/creation", func(w http.ResponseWriter, r *http.Request) {
		if !s.validSession(w, r) || s.Creation == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		q := r.URL.Query()
		format, body, err := s.Creation(q.Get("agent"), q.Get("creator"), q.Get("id"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		ct := map[string]string{"svg": "image/svg+xml", "png": "image/png", "abc": "text/plain; charset=utf-8", "csv": "text/csv; charset=utf-8",
			"md": "text/plain; charset=utf-8", "html": "text/html; charset=utf-8"}[format]
		if ct == "" {
			http.Error(w, "unknown format", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Whatever an agent made runs in a sandbox: its own opaque origin, no
		// network, no access to the wallet, its cookies or its pages.
		w.Header().Set("Content-Security-Policy", "sandbox allow-scripts allow-forms allow-modals; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; "+
			"img-src data: blob:; media-src data: blob:; font-src data:; form-action 'none'; base-uri 'none'; frame-ancestors 'self'")
		if format == "html" && q.Get("download") == "" {
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		}
		if q.Get("download") != "" {
			name := strings.Map(func(r rune) rune {
				if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
					return r
				}
				return '-'
			}, q.Get("name"))
			if name == "" {
				name = "creation"
			}
			w.Header().Set("Content-Disposition", `attachment; filename="`+name+"."+format+`"`)
		}
		_, _ = w.Write(body)
	})
	mux.HandleFunc("GET /ui/agentfile", func(w http.ResponseWriter, r *http.Request) {
		if !s.validSession(w, r) || s.AgentFile == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		q := r.URL.Query()
		name, _, ext, body, err := s.AgentFile(q.Get("agent"), q.Get("id"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		ct := map[string]string{"png": "image/png", "jpg": "image/jpeg", "svg": "image/svg+xml", "wav": "audio/wav", "mp3": "audio/mpeg", "ogg": "audio/ogg",
			"pdf": "application/pdf", "html": "text/html; charset=utf-8", "csv": "text/csv; charset=utf-8", "json": "application/json"}[ext]
		if ct == "" {
			ct = "text/plain; charset=utf-8"
		}
		download := q.Get("download") != "" || ext == "pdf" // PDFs open in the owner's own reader, never in the wallet
		w.Header().Set("Content-Type", ct)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "sandbox allow-scripts allow-forms allow-modals; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; "+
			"img-src data: blob:; media-src 'self' data: blob:; font-src data:; form-action 'none'; base-uri 'none'; frame-ancestors 'self'")
		if ext == "html" && !download {
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		}
		if download {
			if ext == "html" { // a web page saved to disk would run outside the sandbox: keep it as text
				name += ".txt"
			}
			w.Header().Set("Content-Disposition", `attachment; filename="`+strings.Map(func(r rune) rune {
				if r < 0x20 || r == '"' || r == '\\' || r > 0x7e {
					return '_'
				}
				return r
			}, name)+`"`)
		}
		_, _ = w.Write(body)
	})
	mux.HandleFunc("GET /ui/backup", func(w http.ResponseWriter, r *http.Request) {
		// only from the wallet's own page (browsers say where a request comes from)
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if !s.validSession(w, r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="vyrion-wallet-backup-`+s.Now().UTC().Format("20060102-150405")+`.dat"`)
		_, _ = w.Write(s.Backup())
	})

	mux.HandleFunc("GET /ui/", func(w http.ResponseWriter, r *http.Request) {
		if !s.validSession(w, r) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, notSignedIn)
			return
		}
		files.ServeHTTP(w, r)
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !localHost(r.Host) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}
