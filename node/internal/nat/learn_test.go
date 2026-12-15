package nat

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

// A caller that passes the dial-back check is reported (at its own IP);
// one that fails is not.
func TestReachLearn(t *testing.T) {
	for _, reachable := range []bool{true, false} {
		var learned []string
		s := &Server{Probe: func(ctx context.Context, u string) bool { return reachable },
			Learn: func(u string) { learned = append(learned, u) }}
		r := httptest.NewRequest("GET", "/p2p/net/reach?port=9737", nil)
		r.RemoteAddr = "198.51.100.9:40000"
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 200 || strings.Contains(w.Body.String(), `"reachable":true`) != reachable {
			t.Fatalf("reachable=%v: %d %s", reachable, w.Code, w.Body)
		}
		if reachable && (len(learned) != 1 || learned[0] != "http://198.51.100.9:9737") {
			t.Fatalf("learned %v", learned)
		}
		if !reachable && len(learned) != 0 {
			t.Fatalf("learned an unreachable node: %v", learned)
		}
	}
}
