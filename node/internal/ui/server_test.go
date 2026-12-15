package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/rpc"
)

func testServer(t *testing.T, now *time.Time) (*Server, http.Handler) {
	t.Helper()
	m := map[string]rpc.Method{"getinfo": {Help: "getinfo\nNode summary.", Fn: func([]json.RawMessage) (any, error) { return map[string]int{"blocks": 7}, nil }}}
	s := New(m, nil)
	s.Now = func() time.Time { return *now }
	s.SessionFile = filepath.Join(t.TempDir(), "ui-sessions.json")
	return s, s.Handler()
}

func req(method, url string, body string) *http.Request {
	r := httptest.NewRequest(method, url, strings.NewReader(body))
	r.Host = "127.0.0.1:8732"
	r.RemoteAddr = "127.0.0.1:50000"
	return r
}

func login(t *testing.T, s *Server, h http.Handler) *http.Cookie {
	t.Helper()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req("GET", "/ui/login?token="+s.NewLoginToken(), ""))
	for _, c := range rr.Result().Cookies() {
		if c.Name == cookieName {
			return c
		}
	}
	t.Fatal("no session cookie")
	return nil
}

func call(h http.Handler, c *http.Cookie, body string) (*httptest.ResponseRecorder, map[string]any) {
	rq := req("POST", "/ui/api", body)
	rq.Header.Set("X-Vyrion", "1")
	if c != nil {
		rq.AddCookie(c)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, rq)
	var m map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &m)
	return rr, m
}

func TestSessionSlides(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s, h := testServer(t, &now)
	c := login(t, s, h)
	if c.MaxAge != int(sessionTTL.Seconds()) || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie: %+v", c)
	}
	// used every day for 90 days: never signed out, and the browser keeps
	// getting a fresh cookie expiry
	for d := 0; d < 90; d++ {
		now = now.Add(24 * time.Hour)
		rr, _ := call(h, c, `{"method":"getinfo"}`)
		if rr.Code != 200 {
			t.Fatalf("day %d: signed out (%d)", d, rr.Code)
		}
		ref := false
		for _, nc := range rr.Result().Cookies() {
			if nc.Name == cookieName && nc.Value == c.Value && nc.MaxAge == int(sessionTTL.Seconds()) {
				ref = true
			}
		}
		if !ref {
			t.Fatalf("day %d: cookie not refreshed", d)
		}
	}
	// calls within the hour do not rewrite the cookie or the file each time
	now = now.Add(10 * time.Minute)
	if rr, _ := call(h, c, `{"method":"getinfo"}`); len(rr.Result().Cookies()) != 0 {
		t.Fatal("cookie re-sent within the hour")
	}
	// a crash (no SaveSessions): the extended expiry was already saved
	s2, h2 := testServer(t, &now)
	s2.SessionFile = s.SessionFile
	s2.LoadSessions()
	if rr, _ := call(h2, c, `{"method":"getinfo"}`); rr.Code != 200 {
		t.Fatalf("after restart: %d", rr.Code)
	}
	// unused for 30 days: signed out
	now = now.Add(sessionTTL + time.Minute)
	if rr, _ := call(h2, c, `{"method":"getinfo"}`); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expired session still works: %d", rr.Code)
	}
	// no cookie / wrong cookie / missing header
	if rr, _ := call(h2, nil, `{"method":"getinfo"}`); rr.Code != http.StatusUnauthorized {
		t.Fatal("no cookie accepted")
	}
	if rr, _ := call(h2, &http.Cookie{Name: cookieName, Value: "x"}, `{"method":"getinfo"}`); rr.Code != http.StatusUnauthorized {
		t.Fatal("wrong cookie accepted")
	}
}

func TestSessionLimitAndTokens(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s, h := testServer(t, &now)
	first := login(t, s, h)
	for i := 0; i < maxSessions+5; i++ {
		now = now.Add(time.Minute)
		login(t, s, h)
	}
	if len(s.sessions) > maxSessions {
		t.Fatalf("%d sessions kept", len(s.sessions))
	}
	if rr, _ := call(h, first, `{"method":"getinfo"}`); rr.Code != http.StatusUnauthorized {
		t.Fatal("the least recently used session should have been dropped")
	}
	// a login link works once and only for 2 minutes
	tok := s.NewLoginToken()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req("GET", "/ui/login?token="+tok, ""))
	rr2 := httptest.NewRecorder()
	h.ServeHTTP(rr2, req("GET", "/ui/login?token="+tok, ""))
	if rr.Code != http.StatusSeeOther || rr2.Code != http.StatusUnauthorized {
		t.Fatalf("token reuse: %d %d", rr.Code, rr2.Code)
	}
	tok = s.NewLoginToken()
	now = now.Add(3 * time.Minute)
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req("GET", "/ui/login?token="+tok, ""))
	if rr.Code != http.StatusUnauthorized {
		t.Fatal("old login link accepted")
	}
}

func TestConsoleHelp(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s, h := testServer(t, &now)
	c := login(t, s, h)
	_, m := call(h, c, `{"method":"help","params":[]}`)
	if r, _ := m["result"].(string); !strings.Contains(r, "getinfo") || !strings.Contains(r, "help <command>") {
		t.Fatalf("help: %v", m)
	}
	_, m = call(h, c, `{"method":"help","params":["getinfo"]}`)
	if r, _ := m["result"].(string); !strings.Contains(r, "Node summary") {
		t.Fatalf("help getinfo: %v", m)
	}
	// help is not reachable without a session either
	if rr, _ := call(h, nil, `{"method":"help"}`); rr.Code != http.StatusUnauthorized {
		t.Fatal("help without a session")
	}
}
