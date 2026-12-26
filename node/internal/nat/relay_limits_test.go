package nat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A node behind NAT cannot serve pages or scripts on the relay's origin,
// and every relayed reply carries the relay's own security headers.
func TestRelayedHeaders(t *testing.T) {
	for _, c := range []struct{ path, typ, want string }{
		{"/p2p/agent/status", "text/html", "text/plain; charset=utf-8"},
		{"/p2p/agent/status", "application/javascript", "application/octet-stream"},
		{"/p2p/agent/status", "image/svg+xml", "application/octet-stream"},
		{"/p2p/agent/status", "application/json", "application/json"},
		{"/p2p/agent/call/tok", "text/html; charset=utf-8", "text/html; charset=utf-8"},
	} {
		h := http.Header{}
		setRelayedHeaders(h, c.path, c.typ)
		if h.Get("Content-Type") != c.want || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Security-Policy") == "" {
			t.Errorf("%s %s: got %q / %v", c.path, c.typ, h.Get("Content-Type"), h)
		}
	}
}

// One address cannot take every tunnel slot.
func TestRelayTunnelsPerIP(t *testing.T) {
	rl := &Relay{Max: 64, Log: quiet()}
	for i := 0; i < tunnelsPerIP; i++ {
		if _, _, err := rl.tunnelFor(NewSecret(), true, "203.0.113.7"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := rl.tunnelFor(NewSecret(), true, "203.0.113.7"); err == nil {
		t.Fatal("one address got more tunnels than allowed")
	}
	if _, _, err := rl.tunnelFor(NewSecret(), true, "198.51.100.8"); err != nil {
		t.Fatalf("another address refused: %v", err)
	}
}

// A malformed request from a hostile relay is answered with an error, not a crash.
func TestTunnelSurvivesBadRequest(t *testing.T) {
	got := make(chan string, 1)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		b.Write(buf[:n])
		got <- b.String()
	}))
	defer relay.Close()
	tn := &Tunnel{Relay: relay.URL, Secret: NewSecret(), Handler: http.NotFoundHandler()}
	tn.serve(context.Background(), http.DefaultClient, RelayedRequest{ID: "1", Method: "BAD METHOD", Path: "/p2p/agent/x\x00", Query: "%%%"})
	if r := <-got; !strings.Contains(r, `"status":502`) {
		t.Fatalf("reply %s", r)
	}
}
