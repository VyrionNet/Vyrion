package explorer

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/vyrion-network/vyrion-node/internal/board"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

const goodAddr = "VXuG3Km3Y4PAx5FYHUUxY2QyTS8jwpQa75"

func fakeServer(t *testing.T) (*Server, *[]string) {
	t.Helper()
	var calls []string
	s := &Server{
		Call: func(method string, params ...any) (any, error) {
			calls = append(calls, method)
			switch method {
			case "getblockchaininfo":
				return map[string]any{"blocks": uint64(21500), "bestblockhash": strings.Repeat("ab", 32), "difficulty": 575.0,
					"supply": map[string]any{"minted": "1075000.00000000"}, "initialblockdownload": false}, nil
			case "getmininginfo":
				return map[string]any{"blocks": uint64(21500), "networkhashps": 1.4e10, "difficulty": 575.0,
					"mining_address": "Vsecret", "generate": true, "hashespersec": 12, "gpu_devices": []string{"RTX"},
					"stratum": map[string]any{"url": "x", "workers": []any{map[string]any{"ip": "1.2.3.4"}}, "connections": 3, "hashrate_estimate": 5.0}}, nil
			case "getmempoolinfo":
				return map[string]any{"size": 2}, nil
			case "getrawmempool":
				return []string{"aa", "bb"}, nil
			case "getaddressinfo", "validateaddress":
				return map[string]any{"isvalid": true, "address": params[0], "balance": "5.00000000", "ismine": true, "label": "dev", "index": 0, "next_nonce": 4}, nil
			case "getaddresstxids":
				return []map[string]any{{"txid": strings.Repeat("1", 64)}}, nil
			case "getrawtransaction":
				if params[0] == strings.Repeat("1", 64) {
					return map[string]any{"txid": params[0]}, nil
				}
				return nil, errors.New("transaction not found")
			case "getblockhash":
				if params[0].(int) > 21500 {
					return nil, errors.New("block height out of range")
				}
				return strings.Repeat("cd", 32), nil
			case "getblockheader":
				return nil, errors.New("block not found")
			case "estimatesmartfee":
				return map[string]any{"feerate": "0.00010000", "units_per_byte": uint64(10), "transfer_fee": "0.00001500"}, nil
			case "getplacedesign": // a typed value, as the node returns
				return struct {
					Place   map[string]any `json:"place"`
					Mine    bool           `json:"mine"`
					Pending bool           `json:"design_pending"`
				}{map[string]any{"id": params[0]}, true, true}, nil
			}
			return map[string]any{"method": method}, nil
		},
		Broadcast: func(hex string) (any, error) { return strings.Repeat("e", 64), nil },
		Avatar:    func(ctx context.Context, id string) []byte { return []byte("\x89PNG") },
		Assets:    fstest.MapFS{"world.js": {Data: []byte("//w")}, "secret.txt": {Data: []byte("no")}},
		Info:      Info{Network: "main", Stratum: "stratum+tcp://vyrionnet.com:3333", HybridHeight: 21000},
	}
	return s, &calls
}

func do(t *testing.T, h http.Handler, method, path, body, remote string) (*http.Response, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if remote != "" {
		req.RemoteAddr = remote
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	b, _ := io.ReadAll(w.Result().Body)
	return w.Result(), string(b)
}

func TestWalletDetailsNeverLeak(t *testing.T) {
	s, _ := fakeServer(t)
	h := s.Handler()
	for _, p := range []string{"/api/v1/address/" + goodAddr, "/api/v1/validate/" + goodAddr, "/api/v1/mining", "/api/v1/status",
		"/api/v1/world/place/abc/design"} {
		r, b := do(t, h, "GET", p, "", "")
		if r.StatusCode != 200 {
			t.Fatalf("%s: %d %s", p, r.StatusCode, b)
		}
		for _, bad := range []string{"ismine", "label", `"index"`, "Vsecret", "mining_address", "generate", "hashespersec", "gpu_", "1.2.3.4", "workers", `"mine"`, "design_pending"} {
			if strings.Contains(b, bad) {
				t.Errorf("%s leaks %q: %s", p, bad, b)
			}
		}
		if r.Header.Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("%s: no CORS header", p)
		}
	}
	_, b := do(t, h, "GET", "/api/v1/address/"+goodAddr, "", "")
	if !strings.Contains(b, `"next_nonce":4`) || !strings.Contains(b, `"balance":"5.00000000"`) {
		t.Errorf("address lost public fields: %s", b)
	}
	_, b = do(t, h, "GET", "/api/v1/mining", "", "")
	if !strings.Contains(b, "stratum+tcp://vyrionnet.com:3333") || !strings.Contains(b, `"connections":3`) {
		t.Errorf("mining lost public stratum fields: %s", b)
	}
}

func TestOnlyAllowedCallsAndInputChecks(t *testing.T) {
	s, calls := fakeServer(t)
	h := s.Handler()
	cases := map[string]int{
		"/api/v1/address/not-an-address":        400,
		"/api/v1/tx/xyz":                        400,
		"/api/v1/tx/" + strings.Repeat("2", 64): 404,
		"/api/v1/tx/" + strings.Repeat("1", 64): 200,
		"/api/v1/block/hello":                   400,
		"/api/v1/blockhash/-1":                  400,
		"/api/v1/nope":                          404,
		"/api/v1/search?q=99999999":             404,
		"/api/v1/search?q=21000":                200,
		"/api/v1/world/place/..%2F..%2Fetc":     400,
		"/assets/secret.txt":                    404,
		"/assets/world.js":                      200,
		"/api/v1/agent/abc/avatar.png":          200,
		"/ui/agent-avatar?id=abc":               200,
	}
	for p, want := range cases {
		if r, b := do(t, h, "GET", p, "", ""); r.StatusCode != want {
			t.Errorf("%s: got %d want %d (%s)", p, r.StatusCode, want, b)
		}
	}
	for _, c := range *calls {
		ok := c == "sendrawtransaction"
		for _, a := range AllowedMethods {
			ok = ok || a == c
		}
		if !ok {
			t.Errorf("called %s, which is not allowed", c)
		}
	}
}

func TestBroadcast(t *testing.T) {
	s, _ := fakeServer(t)
	h := s.Handler()
	r, b := do(t, h, "POST", "/api/v1/tx", `{"hex":"0102ab"}`, "")
	if r.StatusCode != 200 || !strings.Contains(b, strings.Repeat("e", 64)) {
		t.Fatalf("broadcast: %d %s", r.StatusCode, b)
	}
	for _, body := range []string{`{"hex":"zz"}`, `{"hex":"abc"}`, `{oops`, ``} {
		if r, b := do(t, h, "POST", "/api/v1/tx", body, "10.0.0.9:1"); r.StatusCode != 400 {
			t.Errorf("body %q: %d %s", body, r.StatusCode, b)
		}
	}
	if r, _ := do(t, h, "GET", "/api/v1/tx", "", ""); r.StatusCode == 200 {
		t.Error("GET /tx should not broadcast")
	}
}

func TestFeesAndSupply(t *testing.T) {
	s, _ := fakeServer(t)
	h := s.Handler()
	_, b := do(t, h, "GET", "/api/v1/fees", "", "")
	var m map[string]any
	if err := json.Unmarshal([]byte(b), &m); err != nil {
		t.Fatal(err, b)
	}
	if m["transfer_fee_quantum_ready"] != "0.00001820" { // 1500 + 32 bytes x 10 units
		t.Errorf("quantum fee: %v", m["transfer_fee_quantum_ready"])
	}
	if m["transfer_fee_dual_signed"] != "0.00080390" { // 1500 + 7889 bytes x 10 units
		t.Errorf("dual-signed fee: %v", m["transfer_fee_dual_signed"])
	}
	if _, b := do(t, h, "GET", "/api/v1/supply/circulating", "", ""); b != "1075000.00000000\n" {
		t.Errorf("circulating: %q", b)
	}
	if _, b := do(t, h, "GET", "/api/v1/supply/max", "", ""); b != "21000000\n" {
		t.Errorf("max: %q", b)
	}
	_, b = do(t, h, "GET", "/api/v1/status", "", "")
	if !strings.Contains(b, `"quantum_ready_active":true`) {
		t.Errorf("status: %s", b)
	}
}

func TestRateLimitAndProxyIP(t *testing.T) {
	s, _ := fakeServer(t)
	h := s.Handler()
	limited := 0
	for i := 0; i < 100; i++ {
		if r, _ := do(t, h, "GET", "/api/v1/chain", "", "203.0.113.7:5555"); r.StatusCode == 429 {
			limited++
		}
	}
	if limited == 0 {
		t.Fatal("no rate limit")
	}
	// another client is not affected
	if r, _ := do(t, h, "GET", "/api/v1/chain", "", "203.0.113.8:5555"); r.StatusCode != 200 {
		t.Fatal("other client limited")
	}
	// X-Forwarded-For is only trusted from the local reverse proxy
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "198.51.100.1:1"
	req.Header.Set("X-Forwarded-For", "1.1.1.1")
	if clientIP(req) != "198.51.100.1" {
		t.Error("trusted X-Forwarded-For from a non-local address")
	}
	req.RemoteAddr = "127.0.0.1:9"
	req.Header.Set("X-Forwarded-For", "6.6.6.6, 9.9.9.9")
	if clientIP(req) != "9.9.9.9" {
		t.Error("did not use the proxy's client address")
	}
}

func TestSitePages(t *testing.T) {
	s, _ := fakeServer(t)
	h := s.Handler()
	for _, p := range []string{"/", "/site.js", "/site.css", "/site-end.js", "/robots.txt"} {
		r, b := do(t, h, "GET", p, "", "")
		if r.StatusCode != 200 || len(b) < 10 {
			t.Errorf("%s: %d", p, r.StatusCode)
		}
	}
	r, _ := do(t, h, "GET", "/", "", "")
	if csp := r.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("CSP: %q", csp)
	}
}

func TestBlockLookupWithTxidExplains(t *testing.T) {
	s, _ := fakeServer(t)
	inner := s.Call
	s.Call = func(method string, params ...any) (any, error) {
		switch method {
		case "getblock":
			return nil, errors.New("block not found")
		case "getrawtransaction":
			if params[0] == strings.Repeat("1", 64) {
				return map[string]any{"txid": params[0], "blockheight": 19797, "blockhash": strings.Repeat("b", 64)}, nil
			}
		}
		return inner(method, params...)
	}
	r, b := do(t, s.Handler(), "GET", "/api/v1/block/"+strings.Repeat("1", 64)+"?verbose=0", "", "")
	if r.StatusCode != 404 || !strings.Contains(b, "is a transaction id, not a block hash: it is in block 19797") {
		t.Fatalf("%d %s", r.StatusCode, b)
	}
	if r, b := do(t, s.Handler(), "GET", "/api/v1/block/"+strings.Repeat("2", 64), "", ""); r.StatusCode != 404 || strings.Contains(b, "transaction id") {
		t.Fatalf("unknown hash: %d %s", r.StatusCode, b)
	}
}

func TestSwapPageAndBoard(t *testing.T) {
	s, _ := fakeServer(t)
	h := s.Handler()
	if r, _ := do(t, h, "GET", "/swap", "", ""); r.StatusCode == 200 {
		t.Fatal("/swap served without a board")
	}
	if r, _ := do(t, h, "GET", "/api/v1/board/info", "", ""); r.StatusCode != 404 {
		t.Fatal("board API without a board")
	}
	s, _ = fakeServer(t)
	s.Board = &board.Board{Dir: t.TempDir(), Network: "main", ChainID: 8453}
	s.BaseAppID = `abc"><script>`
	h = s.Handler()
	r, b := do(t, h, "GET", "/swap", "", "")
	if r.StatusCode != 200 || !strings.Contains(b, "Buy VYRN") {
		t.Fatalf("/swap: %d", r.StatusCode)
	}
	if csp := r.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "style-src 'self';") || strings.Contains(csp, "unsafe") {
		t.Errorf("swap CSP: %q", csp)
	}
	if strings.Contains(b, "<script>") || !strings.Contains(b, `name="base:app_id" content="abc&#34;&gt;&lt;script&gt;"`) {
		t.Error("app id not escaped")
	}
	for _, p := range []string{"/swap.js", "/swap.css", "/swap-manifest.json", "/api/v1/board/info", "/api/v1/board/offers"} {
		if r, _ := do(t, h, "GET", p, "", ""); r.StatusCode != 200 {
			t.Errorf("%s: %d", p, r.StatusCode)
		}
	}
}
