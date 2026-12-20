// Package explorer is Vyrion's public block explorer and REST API: a
// separate, read-only web server (config explorer=1) meant to sit behind a
// reverse proxy such as Caddy for https://vyrionnet.com.
//
// It can only use the read-only chain calls in AllowedMethods (the node
// passes nothing else), strips wallet details from what they return
// ("ismine", labels, address index, Stratum workers' IPs), and never touches
// the node's wallet, RPC password or UI sessions. Broadcasting a signed
// transaction is the only write, as on any public node.
package explorer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/board"
)

// AllowedMethods are the read-only node calls the explorer may make.
var AllowedMethods = []string{
	"getblockchaininfo", "getblockcount", "getbestblockhash", "getblockhash", "getblock", "getblockheader",
	"listblocks", "getdifficulty", "getnetworkhashps", "getmempoolinfo", "getrawmempool", "estimatesmartfee",
	"getrawtransaction", "decoderawtransaction", "getaddressinfo", "getaddresstxids", "getmininginfo",
	"getsupplyinfo", "validateaddress", "getlock", "getpoolinfo", "getpoolminer",
	// Vyrion World (public chain data and public agents' places)
	"getworld", "getworldblocks", "getworldplace", "getplacedesign", "agentvoice",
}

// Info is fixed network information shown by /api/v1/status.
type Info struct {
	Network      string `json:"network"`
	Version      string `json:"node_version"`
	ChainID      uint32 `json:"chain_id"`     // Tx.Chain: signed into every transaction (replay protection)
	AddrVersion  byte   `json:"addr_version"` // Base58Check version byte of addresses
	HybridHeight uint64 `json:"quantum_ready_height"`
	Stratum      string `json:"stratum,omitempty"` // public Stratum URL of this node
	P2P          string `json:"p2p,omitempty"`     // public peer URL of this node
}

// Server is the public explorer.
type Server struct {
	// Call runs one of AllowedMethods with JSON-encodable params.
	Call func(method string, params ...any) (any, error)
	// Broadcast relays a signed transaction (hex) and returns its txid.
	Broadcast func(hex string) (any, error)
	// Avatar is an agent's picture (PNG).
	Avatar func(ctx context.Context, id string) []byte
	// Assets are the wallet UI's files (world.js, explore.js, voice.js, app.css, logo.png).
	Assets fs.FS
	Info   Info
	Log    *slog.Logger
	// Board is the swap offer board (nil: none), with its /swap page.
	Board *board.Board
	// BaseAppID is the app id Base.dev gives the /swap page (its
	// base:app_id meta tag), if registered there.
	BaseAppID string

	once    sync.Once
	cache   *cache
	limit   *limiter // all requests
	heavy   *limiter // places and avatars (may ask other nodes), broadcasts
	started time.Time
}

func (s *Server) init() {
	s.once.Do(func() {
		s.cache = newCache(4096)
		s.limit = newLimiter(20, 60) // per IP: 20 requests/s, bursts of 60
		s.heavy = newLimiter(0.5, 6) // per IP: one every 2 s, bursts of 6
		s.started = time.Now()
		if s.Log == nil {
			s.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
		}
	})
}

// httpError carries a status code.
type httpError struct {
	code int
	msg  string
}

func (e httpError) Error() string { return e.msg }

func bad(msg string) error      { return httpError{http.StatusBadRequest, msg} }
func notFound(msg string) error { return httpError{http.StatusNotFound, msg} }

var (
	reHex64 = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	reAddr  = regexp.MustCompile(`^[1-9A-HJ-NP-Za-km-z]{25,40}$`)
	reID    = regexp.MustCompile(`^[0-9A-Za-z._-]{1,80}$`)
	reHexTx = regexp.MustCompile(`^[0-9a-fA-F]+$`)
)

// clientIP: the request's address, or the proxy's X-Forwarded-For entry when
// the request comes from this machine (Caddy appends the real client last).
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if c := strings.TrimSpace(parts[len(parts)-1]); net.ParseIP(c) != nil {
				return c
			}
		}
	}
	return host
}

// Handler serves the site at / and the API at /api/v1/.
func (s *Server) Handler() http.Handler {
	s.init()
	mux := http.NewServeMux()
	// ---- API
	get := func(pattern string, ttl time.Duration, heavy bool, fn func(r *http.Request) (any, error)) {
		mux.HandleFunc("GET "+pattern, s.api(ttl, heavy, fn))
	}
	get("/api/v1/status", 3*time.Second, false, s.status)
	get("/api/v1/chain", 3*time.Second, false, func(r *http.Request) (any, error) { return s.Call("getblockchaininfo") })
	get("/api/v1/blocks", 3*time.Second, false, func(r *http.Request) (any, error) {
		n := qint(r, "limit", 25, 1, 100)
		if v := r.URL.Query().Get("start"); v != "" {
			st, err := strconv.Atoi(v)
			if err != nil || st < 0 {
				return nil, bad("start must be a block height")
			}
			return s.Call("listblocks", n, st)
		}
		return s.Call("listblocks", n)
	})
	get("/api/v1/block/{id}", 3*time.Second, false, func(r *http.Request) (any, error) {
		id, err := blockID(r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		if r.URL.Query().Get("header") == "1" {
			if h, ok := id.(int); ok { // the node looks headers up by hash
				hash, err := s.Call("getblockhash", h)
				if err != nil {
					return nil, err
				}
				id = hash
			}
			return s.Call("getblockheader", id)
		}
		v := qint(r, "verbose", 1, 0, 2)
		b, err := s.Call("getblock", id, v)
		if err != nil {
			if h, ok := id.(string); ok { // a transaction id given as a block hash? say so
				if t := asMap(mustCall(s.Call("getrawtransaction", h, true))); t != nil && t["txid"] == h {
					return nil, notFound(fmt.Sprintf("%s is a transaction id, not a block hash: it is in block %v (hash %v). See /api/v1/tx/%s", h, t["blockheight"], t["blockhash"], h))
				}
			}
		}
		return b, err
	})
	get("/api/v1/blockhash/{height}", 3*time.Second, false, func(r *http.Request) (any, error) {
		h, err := strconv.Atoi(r.PathValue("height"))
		if err != nil || h < 0 {
			return nil, bad("height must be a whole number")
		}
		return s.Call("getblockhash", h)
	})
	get("/api/v1/tx/{txid}", 3*time.Second, false, func(r *http.Request) (any, error) {
		id := r.PathValue("txid")
		if !reHex64.MatchString(id) {
			return nil, bad("txid must be 64 hex characters")
		}
		return s.Call("getrawtransaction", strings.ToLower(id), true)
	})
	get("/api/v1/pool", 10*time.Second, false, func(r *http.Request) (any, error) {
		return s.Call("getpoolinfo")
	})
	get("/api/v1/pool/miner/{addr}", 10*time.Second, false, func(r *http.Request) (any, error) {
		a := r.PathValue("addr")
		if len(a) > 64 {
			return nil, bad("not an address")
		}
		return s.Call("getpoolminer", a)
	})
	get("/api/v1/lock/{id}", 3*time.Second, false, func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		if !reHex64.MatchString(id) {
			return nil, bad("lock id must be 64 hex characters (the txid that created the lock)")
		}
		return s.Call("getlock", strings.ToLower(id))
	})
	get("/api/v1/address/{addr}", 3*time.Second, false, func(r *http.Request) (any, error) {
		a, err := addr(r)
		if err != nil {
			return nil, err
		}
		v, err := s.Call("getaddressinfo", a)
		return scrubAddress(v), err
	})
	get("/api/v1/address/{addr}/txids", 3*time.Second, false, func(r *http.Request) (any, error) {
		a, err := addr(r)
		if err != nil {
			return nil, err
		}
		return s.Call("getaddresstxids", a, qint(r, "limit", 50, 1, 1000), qint(r, "skip", 0, 0, 1<<30))
	})
	get("/api/v1/address/{addr}/txs", 3*time.Second, false, func(r *http.Request) (any, error) {
		a, err := addr(r)
		if err != nil {
			return nil, err
		}
		ids, err := s.Call("getaddresstxids", a, qint(r, "limit", 25, 1, 100), qint(r, "skip", 0, 0, 1<<30))
		if err != nil {
			return nil, err
		}
		out := []any{}
		for _, x := range asList(ids) {
			id, _ := asMap(x)["txid"].(string)
			if t, err := s.Call("getrawtransaction", id, true); err == nil {
				out = append(out, t)
			}
		}
		return out, nil
	})
	get("/api/v1/validate/{addr}", 30*time.Second, false, func(r *http.Request) (any, error) {
		v, err := s.Call("validateaddress", r.PathValue("addr"))
		return scrubAddress(v), err
	})
	get("/api/v1/mempool", 3*time.Second, false, func(r *http.Request) (any, error) {
		info, err := s.Call("getmempoolinfo")
		if err != nil {
			return nil, err
		}
		ids, _ := s.Call("getrawmempool")
		l := asList(ids)
		if len(l) > 500 {
			l = l[:500]
		}
		return map[string]any{"info": info, "txids": l}, nil
	})
	get("/api/v1/fees", 5*time.Second, false, s.fees)
	get("/api/v1/mining", 5*time.Second, false, func(r *http.Request) (any, error) {
		v, err := s.Call("getmininginfo")
		return s.scrubMining(v), err
	})
	get("/api/v1/supply", 10*time.Second, false, func(r *http.Request) (any, error) { return s.Call("getsupplyinfo") })
	for _, k := range []string{"circulating", "total", "max"} {
		k := k
		mux.HandleFunc("GET /api/v1/supply/"+k, s.plainSupply(k))
	}
	get("/api/v1/search", 3*time.Second, false, s.search)
	// Vyrion World
	get("/api/v1/world", 10*time.Second, false, func(r *http.Request) (any, error) { return s.Call("getworld") })
	get("/api/v1/world/blocks", 30*time.Second, false, func(r *http.Request) (any, error) {
		return s.Call("getworldblocks", qint(r, "from", 0, 0, 1<<30), qint(r, "count", 5000, 1, 20000))
	})
	get("/api/v1/world/place/{id}", 60*time.Second, true, func(r *http.Request) (any, error) {
		id, err := pid(r)
		if err != nil {
			return nil, err
		}
		return s.Call("getworldplace", id) // the node limits the time it waits for the builder's node
	})
	get("/api/v1/world/place/{id}/design", 120*time.Second, true, func(r *http.Request) (any, error) {
		id, err := pid(r)
		if err != nil {
			return nil, err
		}
		v, err := s.Call("getplacedesign", id)
		if err != nil {
			return nil, err
		}
		m := asMap(v)
		if m == nil {
			return nil, errors.New("place design unavailable")
		}
		delete(m, "mine") // whether this node's wallet owns it: not for the public
		delete(m, "design_pending")
		return m, nil
	})
	get("/api/v1/agent/{id}/voice", 60*time.Second, false, func(r *http.Request) (any, error) {
		id, err := pid(r)
		if err != nil {
			return nil, err
		}
		return s.Call("agentvoice", id) // read-only with no options
	})
	avatar := s.avatar()
	mux.HandleFunc("GET /api/v1/agent/{id}/avatar.png", avatar)
	mux.HandleFunc("GET /ui/agent-avatar", avatar) // the path world.js and explore.js use
	// writes: broadcast a signed transaction; decode one
	mux.HandleFunc("POST /api/v1/tx", s.post(true, func(hex string) (any, error) {
		id, err := s.Broadcast(hex)
		if err != nil {
			return nil, err
		}
		return map[string]any{"txid": id}, nil
	}))
	mux.HandleFunc("POST /api/v1/tx/decode", s.post(false, func(hex string) (any, error) { return s.Call("decoderawtransaction", hex) }))
	if s.Board != nil {
		s.Board.Routes(mux, s.heavy.allow, clientIP)
	}
	mux.HandleFunc("OPTIONS /api/", func(w http.ResponseWriter, r *http.Request) {
		cors(w)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		cors(w)
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such API endpoint; see /#api"})
	})
	// ---- site
	mux.HandleFunc("GET /assets/{file}", s.asset)
	mux.HandleFunc("GET /{$}", s.page("index.html"))
	mux.HandleFunc("GET /site.js", s.page("site.js"))
	mux.HandleFunc("GET /site.css", s.page("site.css"))
	mux.HandleFunc("GET /site-end.js", s.page("site-end.js"))
	if s.Board != nil {
		mux.HandleFunc("GET /swap", s.page("swap.html"))
		mux.HandleFunc("GET /swap.js", s.page("swap.js"))
		mux.HandleFunc("GET /swap.css", s.page("swap.css"))
		mux.HandleFunc("GET /swap-manifest.json", s.page("swap-manifest.json"))
	}
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "User-agent: *\nAllow: /\nDisallow: /api/\n")
	})
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/assets/logo.png", http.StatusMovedPermanently)
	})
	return s.guard(mux)
}

// guard applies the per-IP limit and security headers to everything.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		if !s.limit.allow(clientIP(r)) {
			cors(w)
			h.Set("Retry-After", "2")
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many requests; slow down"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func cors(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Content-Type")
	h.Set("Access-Control-Max-Age", "86400")
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// status code for a node error message
func codeFor(err error) int {
	var he httpError
	if errors.As(err, &he) {
		return he.code
	}
	m := strings.ToLower(err.Error())
	switch {
	case strings.Contains(m, "not found"), strings.Contains(m, "unknown"), strings.Contains(m, "no such"), strings.Contains(m, "out of range"):
		return http.StatusNotFound
	case strings.Contains(m, "invalid"), strings.Contains(m, "bad "), strings.Contains(m, "must"), strings.Contains(m, "malformed"), strings.Contains(m, "wrong network"):
		return http.StatusBadRequest
	}
	return http.StatusBadRequest
}

// api wraps a JSON GET endpoint: CORS, optional heavy limit, short cache.
func (s *Server) api(ttl time.Duration, heavy bool, fn func(r *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cors(w)
		key := r.URL.Path + "?" + r.URL.RawQuery
		if b, ok := s.cache.get(key); ok {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", int(ttl.Seconds())))
			_, _ = w.Write(b)
			return
		}
		if heavy && !s.heavy.allow(clientIP(r)) {
			w.Header().Set("Retry-After", "5")
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many requests for places; try again in a few seconds"})
			return
		}
		v, err := fn(r)
		if err != nil {
			writeJSON(w, codeFor(err), map[string]string{"error": err.Error()})
			return
		}
		b, err := json.Marshal(v)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "encoding failed"})
			return
		}
		b = append(b, '\n')
		s.cache.put(key, b, ttl)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d", int(ttl.Seconds())))
		_, _ = w.Write(b)
	}
}

// post reads {"hex": "..."} (or the bare hex) and calls fn.
func (s *Server) post(broadcast bool, fn func(hex string) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cors(w)
		if broadcast && !s.heavy.allow(clientIP(r)) {
			w.Header().Set("Retry-After", "5")
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many transactions from this address; try again in a few seconds"})
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 128<<10))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "could not read the request"})
			return
		}
		hex := strings.TrimSpace(string(body))
		if strings.HasPrefix(hex, "{") {
			var req struct {
				Hex string `json:"hex"`
			}
			if json.Unmarshal(body, &req) != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": `send {"hex": "<signed transaction>"}`})
				return
			}
			hex = strings.TrimSpace(req.Hex)
		}
		if hex == "" || len(hex)%2 != 0 || !reHexTx.MatchString(hex) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the transaction must be hex"})
			return
		}
		v, err := fn(hex)
		if err != nil {
			writeJSON(w, codeFor(err), map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, v)
	}
}

func (s *Server) avatar() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if id == "" {
			id = r.URL.Query().Get("id")
		}
		if !reID.MatchString(id) || s.Avatar == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		key := "avatar:" + id
		b, ok := s.cache.get(key)
		if !ok {
			if !s.heavy.allow(clientIP(r)) {
				w.Header().Set("Retry-After", "5")
				http.Error(w, "too many requests", http.StatusTooManyRequests)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
			b = s.Avatar(ctx, id)
			cancel()
			if len(b) == 0 {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			s.cache.put(key, b, 10*time.Minute)
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=600")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = w.Write(b)
	}
}

func (s *Server) status(r *http.Request) (any, error) {
	bc, err := s.Call("getblockchaininfo")
	if err != nil {
		return nil, err
	}
	m := asMap(bc)
	mi := asMap(s.scrubMining(mustCall(s.Call("getmininginfo"))))
	mp := asMap(mustCall(s.Call("getmempoolinfo")))
	height, _ := num(m["blocks"])
	out := map[string]any{
		"info":                 s.Info,
		"height":               m["blocks"],
		"best_block_hash":      m["bestblockhash"],
		"time":                 m["time"],
		"difficulty":           m["difficulty"],
		"network_hashps":       mi["networkhashps"],
		"network_hashps_30min": mi["networkhashps_recent"],
		"target_spacing":       m["target_spacing"],
		"pow_algorithm":        m["pow_algorithm"],
		"supply":               m["supply"],
		"emission":             m["emission"],
		"mempool_size":         mp["size"],
		"syncing":              m["initialblockdownload"],
		"quantum_ready_active": s.Info.HybridHeight > 0 && uint64(height)+1 >= s.Info.HybridHeight,
		"quantum":              m["quantum"], // stage, dual-signature height, whether the switch is set
		"explorer_uptime_s":    int64(time.Since(s.started).Seconds()),
	}
	return out, nil
}

func (s *Server) fees(r *http.Request) (any, error) {
	v, err := s.Call("estimatesmartfee", 2)
	if err != nil {
		return nil, err
	}
	m := asMap(v)
	if m == nil {
		return v, nil
	}
	// a spend from a quantum-ready address carries 32 more bytes of key
	if per, ok := num(m["units_per_byte"]); ok {
		if tf, ok := m["transfer_fee"].(string); ok {
			if units, err := parseUnits(tf); err == nil {
				m["transfer_fee_quantum_ready"] = fmtUnits(units + uint64(per)*32)
				// signed with both keys (quantum stage 2): + SLH-DSA signature
				// (7,856 bytes) and a 2-byte length instead of 1
				m["transfer_fee_dual_signed"] = fmtUnits(units + uint64(per)*(32+7856+1))
			}
		}
	}
	return m, nil
}

func (s *Server) search(r *http.Request) (any, error) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	switch {
	case q == "":
		return nil, bad("give q: a block height, block hash, transaction id or address")
	case regexp.MustCompile(`^\d{1,12}$`).MatchString(q):
		h, _ := strconv.Atoi(q)
		if _, err := s.Call("getblockhash", h); err != nil {
			return nil, notFound("no block at that height yet")
		}
		return map[string]any{"type": "block", "id": q}, nil
	case reHex64.MatchString(q):
		q = strings.ToLower(q)
		if _, err := s.Call("getblockheader", q); err == nil {
			return map[string]any{"type": "block", "id": q}, nil
		}
		if _, err := s.Call("getrawtransaction", q, true); err == nil {
			return map[string]any{"type": "tx", "id": q}, nil
		}
		return nil, notFound("no block or transaction with that hash")
	}
	v, err := s.Call("validateaddress", q)
	if m := asMap(v); err == nil && m != nil && m["isvalid"] == true {
		return map[string]any{"type": "address", "id": m["address"]}, nil
	}
	return nil, notFound("not a block height, hash, transaction id or address on this network")
}

func (s *Server) plainSupply(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cors(w)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=60")
		if kind == "max" {
			_, _ = io.WriteString(w, "21000000\n")
			return
		}
		v, err := s.Call("getblockchaininfo")
		minted, _ := asMap(asMap(v)["supply"])["minted"].(string)
		if err != nil || minted == "" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, minted+"\n") // nothing is locked: circulating = total = minted
	}
}

// Only fields known to be public are passed on (allow-lists), so a field the
// node adds later for its own wallet or miner is never exposed by accident.
var (
	publicMining  = []string{"chain", "blocks", "difficulty", "networkhashps", "networkhashps_recent", "pooledtx", "algorithm", "block_reward_miner", "block_reward_dev", "block_reward_poi", "target_spacing"}
	publicAddress = []string{"isvalid", "error", "address", "network", "balance", "balance_units", "spendable", "immature", "nonce", "next_nonce", "pending_out", "tx_count"}
)

func keep(v any, keys []string) any {
	m := asMap(v)
	if m == nil {
		return v
	}
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if x, ok := m[k]; ok {
			out[k] = x
		}
	}
	return out
}

func (s *Server) scrubMining(v any) any {
	out, ok := keep(v, publicMining).(map[string]any)
	if !ok {
		return v
	}
	if st := asMap(asMap(v)["stratum"]); st != nil {
		out["stratum"] = map[string]any{"url": s.Info.Stratum, "connections": st["connections"], "hashrate_estimate": st["hashrate_estimate"]}
	}
	return out
}

// scrubAddress removes what only the node's own wallet knows (ismine, label, index).
func scrubAddress(v any) any { return keep(v, publicAddress) }

func (s *Server) asset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	types := map[string]string{"app.css": "text/css; charset=utf-8", "world.js": "text/javascript; charset=utf-8",
		"explore.js": "text/javascript; charset=utf-8", "voice.js": "text/javascript; charset=utf-8", "logo.png": "image/png"}
	ct, ok := types[name]
	if !ok || s.Assets == nil {
		http.NotFound(w, r)
		return
	}
	b, err := fs.ReadFile(s.Assets, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write(b)
}

func (s *Server) page(name string) http.HandlerFunc {
	types := map[string]string{"swap.html": "text/html; charset=utf-8", "swap.js": "text/javascript; charset=utf-8", "swap.css": "text/css; charset=utf-8", "swap-manifest.json": "application/manifest+json", "index.html": "text/html; charset=utf-8", "site.js": "text/javascript; charset=utf-8", "site-end.js": "text/javascript; charset=utf-8", "site.css": "text/css; charset=utf-8"}
	return func(w http.ResponseWriter, r *http.Request) {
		b, err := fs.ReadFile(site, "site/"+name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", types[name])
		h.Set("Cache-Control", "public, max-age=120")
		if name == "swap.html" && s.BaseAppID != "" {
			b = []byte(strings.Replace(string(b), "<!--base-app-id-->", `<meta name="base:app_id" content="`+html.EscapeString(s.BaseAppID)+`">`, 1))
		}
		if name == "swap.html" { // a wallet's in-app browser may show it; it talks only to this site and the wallet
			h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		}
		if name == "index.html" {
			h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; media-src 'self' data: blob:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		}
		_, _ = w.Write(b)
	}
}

// ---- helpers

func qint(r *http.Request, k string, def, lo, hi int) int {
	v, err := strconv.Atoi(r.URL.Query().Get(k))
	if err != nil {
		return def
	}
	return min(max(v, lo), hi)
}

func blockID(id string) (any, error) {
	if n, err := strconv.Atoi(id); err == nil && n >= 0 && len(id) <= 12 {
		return n, nil
	}
	if reHex64.MatchString(id) {
		return strings.ToLower(id), nil
	}
	return nil, bad("give a block height or a 64-character block hash")
}

func addr(r *http.Request) (string, error) {
	a := r.PathValue("addr")
	if !reAddr.MatchString(a) {
		return "", bad("not an address")
	}
	return a, nil
}

func pid(r *http.Request) (string, error) {
	id := r.PathValue("id")
	if !reID.MatchString(id) {
		return "", bad("bad id")
	}
	return id, nil
}

func mustCall(v any, _ error) any { return v }

// asMap/asList see through values from the node, whatever their Go type, by
// a JSON round trip (the node's results are plain JSON-encodable values).
func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

func asList(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var l []any
	if json.Unmarshal(b, &l) != nil {
		return nil
	}
	return l
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	}
	return 0, false
}

func parseUnits(s string) (uint64, error) {
	w, f, _ := strings.Cut(strings.TrimSpace(s), ".")
	if len(f) > 8 {
		return 0, errors.New("too many decimals")
	}
	f += strings.Repeat("0", 8-len(f))
	a, err := strconv.ParseUint(w, 10, 64)
	if err != nil {
		return 0, err
	}
	b, err := strconv.ParseUint(f, 10, 64)
	if err != nil {
		return 0, err
	}
	return a*100_000_000 + b, nil
}

func fmtUnits(u uint64) string { return fmt.Sprintf("%d.%08d", u/100_000_000, u%100_000_000) }
