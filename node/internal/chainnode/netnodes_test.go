package chainnode

import (
	"io"
	"log/slog"

	"context"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMaskIP(t *testing.T) {
	for in, want := range map[string]string{"73.12.200.5": "73.12.x.x", "2001:db8:1:2::5": "2001:db8:…", "junk": "hidden"} {
		if got := MaskIP(in); got != want {
			t.Errorf("MaskIP(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNetworkNodes(t *testing.T) {
	// "seed": a node that two others connect to.
	seed := newSvc(t)
	for _, ip := range []string{"10.0.0.7", "127.0.0.1"} {
		r := httptest.NewRequest("GET", "/p2p/chain/tip", nil)
		r.RemoteAddr = ip + ":5555"
		r.Header.Set("X-Vyrion-Genesis", seed.genesisHash().String())
		r.Header.Set("X-Vyrion-Height", "42")
		r.Header.Set("X-Vyrion-Version", "0.18.2")
		seed.Handler().ServeHTTP(httptest.NewRecorder(), r)
	}
	srv := httptest.NewServer(seed.Handler())
	defer srv.Close()
	old := httptest.NewServer(http.NotFoundHandler()) // a peer on an older version
	defer old.Close()

	me := newSvc(t)
	me.Peers = func() []string { return []string{srv.URL, old.URL} }
	got := me.NetworkNodes(context.Background())
	if len(got) != 2 {
		t.Fatalf("sources: %+v", got)
	}
	var s, o NetSource
	for _, g := range got {
		if g.Peer == srv.URL {
			s = g
		} else {
			o = g
		}
	}
	if len(s.Nodes) != 2 || s.Error != "" {
		t.Fatalf("seed source: %+v", s)
	}
	you := 0
	for _, n := range s.Nodes {
		if strings.Contains(n.IP, ".0.7") || n.IP == "127.0.0.1" {
			t.Fatalf("IP not hidden: %+v", n)
		}
		if n.Height != 42 || n.Version != "0.18.2" || len(n.ID) != 12 {
			t.Fatalf("node: %+v", n)
		}
		if n.You {
			you++
		}
	}
	if you != 1 { // we asked from 127.0.0.1
		t.Fatalf("expected exactly one entry marked as us, got %d: %+v", you, s.Nodes)
	}
	if o.Error == "" || len(o.Nodes) != 0 {
		t.Fatalf("old peer: %+v", o)
	}
}

func newSvc(t *testing.T) *Service {
	t.Helper()
	c, err := blockchain.Open(blockchain.Regtest, "")
	if err != nil {
		t.Fatal(err)
	}
	return New(blockchain.Regtest, c, blockchain.NewMempool(c), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
}
