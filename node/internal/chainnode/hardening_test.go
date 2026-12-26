package chainnode

import (
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

// A request claiming a huge height may pause the miner briefly, but a claim
// that never brings a block cannot stop mining for good.
func TestSpoofedHeightCannotHaltMining(t *testing.T) {
	p := *blockchain.Regtest
	p.Name = "spooftest" // MiningReady skips its checks on regtest
	c, err := blockchain.Open(&p, "")
	if err != nil {
		t.Fatal(err)
	}
	s := New(&p, c, blockchain.NewMempool(c), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.MineOffline = true
	if err := s.MiningReady(); err != nil {
		t.Fatalf("ready before the spoof: %v", err)
	}
	r := httptest.NewRequest("GET", "/p2p/chain/tip", nil)
	r.RemoteAddr = "203.0.113.9:5555"
	r.Header.Set("X-Vyrion-Genesis", s.genesisHash().String())
	r.Header.Set("X-Vyrion-Height", "99999999")
	s.noteInbound(r)
	old := staleClaim
	staleClaim = 100 * time.Millisecond
	defer func() { staleClaim = old }()
	if err := s.MiningReady(); err == nil || !strings.Contains(err.Error(), "newer blocks") {
		t.Fatalf("a fresh claim should pause mining: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := s.MiningReady(); err != nil {
		t.Fatalf("an unproven claim still halts mining: %v", err)
	}
}

// createlock refuses the hash of the all-zero secret.
func TestCreateLockRefusesZeroSecretHash(t *testing.T) {
	c, _ := blockchain.Open(blockchain.Regtest, "")
	w, _, err := wallet.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w.SetNetwork(blockchain.Regtest.AddrVersion)
	s := New(blockchain.Regtest, c, blockchain.NewMempool(c), w, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const zeroHash = "66687aadf862bd776c8fc18b8e9f8e20089714856ee233b3902a591d0d5f2925" // sha256 of 32 zero bytes
	_, err = s.createLock(w, params(w.DefaultAddress(), 1.0, zeroHash, 6))
	if err == nil || !strings.Contains(err.Error(), "not of a real secret") {
		t.Fatalf("zero-secret hash accepted: %v", err)
	}
}

func TestIntakeRateLimit(t *testing.T) {
	l := newIntake(1, 5, 1)
	now := time.Now()
	n := 0
	for i := 0; i < 50; i++ {
		if l.allow("203.0.113.1", now) {
			n++
		}
	}
	if n != 5 {
		t.Fatalf("burst let %d through, want 5", n)
	}
	if !l.allow("198.51.100.2", now) {
		t.Fatal("another sender was limited")
	}
	if !l.allow("203.0.113.1", now.Add(2*time.Second)) {
		t.Fatal("tokens did not refill")
	}
}
