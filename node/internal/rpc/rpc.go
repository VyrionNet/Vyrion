// Package rpc is a Bitcoin-Core-style JSON-RPC server: HTTP POST, basic auth
// (rpcuser/rpcpassword or the .cookie file), JSON-RPC 1.0 and 2.0 requests.
package rpc

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

const CookieFile = ".cookie"
const cookieUser = "__cookie__"

// Method handles one RPC call. params are the raw positional parameters.
type Method struct {
	Help string
	Fn   func(params []json.RawMessage) (any, error)
}

type Server struct {
	User, Pass string
	Methods    map[string]Method
}

type request struct {
	JSONRPC string            `json:"jsonrpc"`
	ID      any               `json:"id"`
	Method  string            `json:"method"`
	Params  []json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string    `json:"jsonrpc,omitempty"`
	Result  any       `json:"result"`
	Error   *rpcError `json:"error"`
	ID      any       `json:"id"`
}

// Error codes match bitcoind where they overlap.
const (
	ErrParse          = -32700
	ErrInvalidRequest = -32600
	ErrMethodNotFound = -32601
	ErrInvalidParams  = -32602
	ErrMisc           = -1
)

type ParamError struct{ Msg string }

func (e ParamError) Error() string { return e.Msg }

// WriteCookie creates datadir/.cookie with a random password (0600) and
// returns the credentials, like bitcoind does when no rpcpassword is set.
func WriteCookie(dataDir string) (user, pass string, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return
	}
	user, pass = cookieUser, hex.EncodeToString(b)
	err = os.WriteFile(filepath.Join(dataDir, CookieFile), []byte(user+":"+pass), 0o600)
	return
}

func RemoveCookie(dataDir string) { _ = os.Remove(filepath.Join(dataDir, CookieFile)) }

// ReadCookie is used by vyrion-cli.
func ReadCookie(dataDir string) (user, pass string, err error) {
	b, err := os.ReadFile(filepath.Join(dataDir, CookieFile))
	if err != nil {
		return "", "", err
	}
	u, p, ok := strings.Cut(strings.TrimSpace(string(b)), ":")
	if !ok {
		return "", "", fmt.Errorf("malformed cookie file")
	}
	return u, p, nil
}

// MaxBatch is the most calls one JSON-RPC batch may hold.
const MaxBatch = 1000

// sameSecret compares fixed-size digests, so neither the content nor the
// length of the expected value leaks through timing.
func sameSecret(got, want string) bool {
	a, b := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "JSON-RPC server handles only POST requests", http.StatusMethodNotAllowed)
		return
	}
	u, p, ok := r.BasicAuth()
	if !ok || !sameSecret(u, s.User) || !sameSecret(p, s.Pass) {
		w.Header().Set("WWW-Authenticate", `Basic realm="jsonrpc"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "[") { // batch
		var reqs []request
		if err := json.Unmarshal(body, &reqs); err != nil {
			_ = json.NewEncoder(w).Encode(response{Error: &rpcError{ErrParse, "parse error"}})
			return
		}
		if len(reqs) > MaxBatch {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(response{Error: &rpcError{ErrInvalidRequest, fmt.Sprintf("a batch may hold at most %d calls", MaxBatch)}})
			return
		}
		out := make([]response, len(reqs))
		for i, rq := range reqs {
			out[i] = s.call(rq)
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	var rq request
	if err := json.Unmarshal(body, &rq); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(response{Error: &rpcError{ErrParse, "parse error"}})
		return
	}
	resp := s.call(rq)
	if resp.Error != nil {
		code := http.StatusInternalServerError
		if resp.Error.Code == ErrMethodNotFound {
			code = http.StatusNotFound
		}
		w.WriteHeader(code)
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Server) call(rq request) response {
	resp := response{ID: rq.ID}
	if rq.JSONRPC == "2.0" {
		resp.JSONRPC = "2.0"
	}
	if rq.Method == "" {
		resp.Error = &rpcError{ErrInvalidRequest, "missing method"}
		return resp
	}
	if rq.Method == "help" {
		resp.Result = s.help(rq.Params)
		return resp
	}
	m, ok := s.Methods[rq.Method]
	if !ok {
		resp.Error = &rpcError{ErrMethodNotFound, "Method not found"}
		return resp
	}
	res, err := m.Fn(rq.Params)
	if err != nil {
		code := ErrMisc
		if _, ok := err.(ParamError); ok {
			code = ErrInvalidParams
		}
		resp.Error = &rpcError{code, err.Error()}
		return resp
	}
	resp.Result = Normalize(res)
	return resp
}

func (s *Server) help(params []json.RawMessage) string { return Help(s.Methods, params) }

// Help is the text of the "help" command for a set of methods: the list, or
// one command's details with help <command>.
func Help(methods map[string]Method, params []json.RawMessage) string {
	if len(params) > 0 {
		var name string
		_ = json.Unmarshal(params[0], &name)
		if m, ok := methods[name]; ok {
			return name + "\n" + m.Help
		}
		return "help: unknown command: " + name
	}
	names := make([]string, 0, len(methods))
	for k := range methods {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, k := range names {
		first, _, _ := strings.Cut(methods[k].Help, "\n")
		fmt.Fprintf(&b, "%-18s %s\n", k, first)
	}
	b.WriteString("help <command>     detailed help\n")
	return b.String()
}

// Param helpers -------------------------------------------------------------

func Int(params []json.RawMessage, i int, def int64) (int64, error) {
	if i >= len(params) {
		return def, nil
	}
	var v int64
	if err := json.Unmarshal(params[i], &v); err != nil {
		var s string
		if json.Unmarshal(params[i], &s) == nil {
			if n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
				return n, nil
			}
		}
		return 0, ParamError{fmt.Sprintf("param %d must be an integer", i+1)}
	}
	return v, nil
}

func String(params []json.RawMessage, i int, def string, required bool) (string, error) {
	if i >= len(params) {
		if required {
			return "", ParamError{fmt.Sprintf("missing param %d", i+1)}
		}
		return def, nil
	}
	var s string
	if err := json.Unmarshal(params[i], &s); err != nil {
		return "", ParamError{fmt.Sprintf("param %d must be a string", i+1)}
	}
	return s, nil
}

// Normalize turns a nil slice result into an empty one so clients get []
// instead of null (bitcoind behaves the same way).
func Normalize(v any) any {
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice && rv.IsNil() {
		return reflect.MakeSlice(rv.Type(), 0, 0).Interface()
	}
	return v
}
