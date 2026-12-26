package rpc

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func testServer() *Server {
	return &Server{User: "user", Pass: "a-long-password", Methods: map[string]Method{
		"ping": {Fn: func(p []json.RawMessage) (any, error) { return "pong", nil }},
	}}
}

func post(s *Server, user, pass, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	r.SetBasicAuth(user, pass)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestAuth(t *testing.T) {
	s := testServer()
	if w := post(s, "user", "a-long-password", `{"method":"ping","params":[],"id":1}`); w.Code != 200 || !strings.Contains(w.Body.String(), "pong") {
		t.Fatalf("good credentials: %d %s", w.Code, w.Body)
	}
	for _, c := range [][2]string{{"user", "a"}, {"user", "a-long-password-x"}, {"usr", "a-long-password"}, {"", ""}} {
		if w := post(s, c[0], c[1], `{"method":"ping","id":1}`); w.Code != 401 {
			t.Errorf("%q/%q accepted: %d", c[0], c[1], w.Code)
		}
	}
}

func TestBatchLimit(t *testing.T) {
	s := testServer()
	one := `{"method":"ping","params":[],"id":1}`
	if w := post(s, "user", "a-long-password", "["+strings.Repeat(one+",", 9)+one+"]"); w.Code != 200 || strings.Count(w.Body.String(), "pong") != 10 {
		t.Fatalf("small batch: %d", w.Code)
	}
	if w := post(s, "user", "a-long-password", "["+strings.Repeat(one+",", MaxBatch)+one+"]"); w.Code != http.StatusBadRequest {
		t.Fatalf("oversized batch: %d", w.Code)
	}
}
