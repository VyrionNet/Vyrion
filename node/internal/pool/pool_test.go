package pool

import (
	"errors"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/stratum"
)

var (
	alice = blockchain.HashPub(blockchain.KeyFromPhrase("pool test alice").Public)
	bob   = blockchain.HashPub(blockchain.KeyFromPhrase("pool test bob").Public)
	dev   = blockchain.HashPub(blockchain.KeyFromPhrase("pool test dev").Public)
	other = blockchain.HashPub(blockchain.KeyFromPhrase("pool test other miner").Public)
)

var genesisOnce sync.Once

func enc(a blockchain.AddrHash) string {
	return blockchain.EncodeAddress(a, blockchain.Regtest.AddrVersion)
}

func TestSplitExact(t *testing.T) {
	sh := []share{{A: bob, D: 10}, {A: alice, D: 3}, {A: bob, D: 1}} // newest last
	// Window 4: alice 3 + bob 1 (the old bob share is outside the window).
	c, fee, n := split(sh, 4, 1_000_000_000, 100, enc(dev), enc)
	if n != 2 || c[enc(alice)] != 742_500_000 || c[enc(bob)] != 247_500_000 || fee != 10_000_000 || c[enc(dev)] != fee {
		t.Fatalf("split %v fee %d n %d", c, fee, n)
	}
	// Partial oldest share: window 5 takes 1 of the 10.
	c, _, _ = split(sh, 5, 1_000_000_000, 100, enc(dev), enc)
	if c[enc(alice)] != 594_000_000 || c[enc(bob)] != 396_000_000 {
		t.Fatalf("partial %v", c)
	}
	// Sum is always exact, dust goes to the fee.
	sh3 := []share{{A: alice, D: 1}, {A: bob, D: 1}, {A: other, D: 1}}
	c, fee, _ = split(sh3, 100, 1_000_000_001, 100, enc(dev), enc)
	var sum uint64
	for _, v := range c {
		sum += v
	}
	if sum != 1_000_000_001 || fee < 10_000_000 {
		t.Fatalf("sum %d fee %d", sum, fee)
	}
	// No shares at all: everything to the fee address.
	c, fee, _ = split(nil, 10, 500, 100, enc(dev), enc)
	if c[enc(dev)] != 500 || fee != 500 {
		t.Fatal("empty window")
	}
}

type env struct {
	t   *testing.T
	c   *blockchain.Chain
	mp  *blockchain.Mempool
	p   *Pool
	dir string
	now time.Time
	sub func(*blockchain.Tx) error
}

func newEnv(t *testing.T) *env {
	genesisOnce.Do(func() {
		g := blockchain.Genesis(blockchain.Regtest)
		if blockchain.HashToBig(g.Header.PoW()).Cmp(blockchain.CompactToBig(g.Header.Bits)) > 0 {
			blockchain.Regtest.GenesisNonce = blockchain.MineGenesisNonce(blockchain.Regtest)
		}
	})
	p := blockchain.Regtest
	c, err := blockchain.Open(p, "")
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, c: c, mp: blockchain.NewMempool(c), dir: t.TempDir(), now: time.Unix(p.GenesisTime, 0)}
	c.Now = func() time.Time { return e.now }
	e.open()
	return e
}

func (e *env) open() {
	p, err := Open(Config{Dir: e.dir, FeePercent: 1, FeeAddr: dev, MinPayout: blockchain.Coin / 100, PayEvery: time.Minute},
		Deps{Chain: e.c, Mempool: e.mp, Submit: func(t *blockchain.Tx) error {
			if e.sub != nil {
				if err := e.sub(t); err != nil {
					return err
				}
			}
			return e.mp.Add(t)
		}, FeeRate: e.mp.MinRate, Stats: func() stratum.Stats { return stratum.Stats{} },
			Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})), Now: func() time.Time { return e.now }})
	if err != nil {
		e.t.Fatal(err)
	}
	e.p = p
}

// mine one block paying to, with mempool txs; returns it.
func (e *env) mine(to blockchain.AddrHash) *blockchain.Block {
	e.now = e.now.Add(60 * time.Second)
	b := e.c.MineBlock(to, e.mp, 1<<22)
	if b == nil {
		e.t.Fatal("mining failed")
	}
	if ok, err := e.c.ProcessBlock(b.Bytes()); err != nil || !ok {
		e.t.Fatalf("block: %v %v", ok, err)
	}
	e.mp.Revalidate()
	return b
}

func (e *env) mineN(to blockchain.AddrHash, n int) {
	for i := 0; i < n; i++ {
		e.mine(to)
	}
}

func (e *env) tick() { e.now = e.now.Add(time.Second); e.p.lastPay = time.Time{}; e.p.Tick() }

func TestPoolLifecycle(t *testing.T) {
	e := newEnv(t)
	e.mineN(other, 3)
	nd := stratumDiff(e.c.NextBits())
	e.p.OnShare(alice, "alice.rig1", 3*nd/4, nd) // window = 2 x nd, these fit
	e.p.OnShare(bob, "bob", nd/4, nd)
	b := e.mine(e.p.Addr)
	e.p.OnPoolBlock(b, alice, "alice.rig1")
	e.p.OnPoolBlock(b, alice, "alice.rig1") // twice: recorded once
	info := e.p.Info()
	if info["blocks_found"].(int) != 1 {
		t.Fatalf("blocks %v", info["blocks_found"])
	}
	r := e.p.st.Rounds[0]
	reward := b.Txs[0].Amount
	wantFee := reward / 100
	if r.Reward != reward || r.Credits[enc(alice)] != (reward-wantFee)*3/4 || r.Credits[enc(bob)] != (reward-wantFee)/4 || r.Status != "immature" {
		t.Fatalf("round %+v reward %d", r, reward)
	}
	var sum uint64
	for _, v := range r.Credits {
		sum += v
	}
	if sum != reward {
		t.Fatalf("credits %d != reward %d", sum, reward)
	}
	// Nothing payable before maturity.
	e.tick()
	if len(e.p.st.Balances) != 0 || len(e.p.st.Payouts) != 0 {
		t.Fatal("paid before maturity")
	}
	e.mineN(other, int(blockchain.CoinbaseMaturity)+1)
	e.tick()
	if e.p.st.Rounds[0].Status != "confirmed" {
		t.Fatalf("not confirmed: %s", e.p.st.Rounds[0].Status)
	}
	// Payouts: alice, bob and the dev fee (all above 0.01 VYRN), one tx each.
	if len(e.p.st.Payouts) != 3 || e.mp.Size() != 3 || len(e.p.st.Balances) != 0 {
		t.Fatalf("payouts %d mempool %d balances %v alert %q", len(e.p.st.Payouts), e.mp.Size(), e.p.st.Balances, e.p.alert)
	}
	// Vanished payouts (a node restart with an empty mempool) are re-broadcast
	// as the very same transactions: same txids, nothing debited twice.
	ids := map[string]bool{}
	for _, x := range e.p.st.Payouts {
		ids[x.TxID] = true
	}
	e.mp = blockchain.NewMempool(e.c)
	e.p.d.Mempool = e.mp
	e.tick()
	if e.mp.Size() != 3 || len(e.p.st.Payouts) != 3 {
		t.Fatalf("re-broadcast: mempool %d payouts %d", e.mp.Size(), len(e.p.st.Payouts))
	}
	for _, tx := range e.mp.All() {
		if !ids[tx.ID().String()] {
			t.Fatal("a different payout transaction was made")
		}
	}
	aliceBefore := e.c.Account(alice).Balance
	e.mine(other)
	e.mineN(other, 6)
	e.tick()
	for _, x := range e.p.st.Payouts {
		if x.Status != "confirmed" {
			t.Fatalf("payout %s %s", x.To, x.Status)
		}
	}
	got := e.c.Account(alice).Balance - aliceBefore
	if got != e.p.st.Paid[enc(alice)] || got == 0 || got >= r.Credits[enc(alice)] || r.Credits[enc(alice)]-got > blockchain.Coin/1000 {
		t.Fatalf("alice received %d, credited %d, paid %d", got, r.Credits[enc(alice)], e.p.st.Paid[enc(alice)])
	}
	if e.c.Account(dev).Balance == 0 {
		t.Fatal("the dev fee was not paid")
	}
	// Restart from disk: same key, same state.
	addr := e.p.Addr
	e.p.Close()
	e.open()
	if e.p.Addr != addr || e.p.st.PaidTotal == 0 || len(e.p.st.Rounds) != 1 {
		t.Fatal("state or key lost on restart")
	}
	m := e.p.Miner(alice)
	if m["paid"].(string) == "0.00000000" || m["balance"].(string) != "0.00000000" {
		t.Fatalf("miner view %v", m)
	}
}

func TestPoolOrphanSolvencyAndRefusal(t *testing.T) {
	e := newEnv(t)
	e.mineN(other, 3)
	nd := stratumDiff(e.c.NextBits())
	// An orphaned round: its hash is not the main chain's block at that height.
	e.p.mu.Lock()
	e.p.st.Rounds = append(e.p.st.Rounds, &Round{Height: 2, Hash: "00ff", Reward: 100, Credits: map[string]uint64{enc(alice): 100}, Status: "immature"})
	e.p.mu.Unlock()
	e.mineN(other, int(blockchain.CoinbaseMaturity)+1)
	e.tick()
	if e.p.st.Rounds[0].Status != "orphaned" || len(e.p.st.Balances) != 0 {
		t.Fatalf("orphan: %s %v", e.p.st.Rounds[0].Status, e.p.st.Balances)
	}
	// A balance the pool address cannot cover: payouts pause, nothing is sent.
	e.p.mu.Lock()
	e.p.st.Balances[enc(alice)] = 5 * blockchain.Coin
	e.p.mu.Unlock()
	e.tick()
	if len(e.p.st.Payouts) != 0 || e.mp.Size() != 0 || e.p.alert == "" {
		t.Fatalf("insolvent payout made: %d alert %q", len(e.p.st.Payouts), e.p.alert)
	}
	// Fund the pool by finding a block; when the node refuses a payout, the balance is restored.
	e.p.OnShare(bob, "bob", nd, nd)
	b := e.mine(e.p.Addr)
	e.p.OnPoolBlock(b, bob, "bob")
	e.p.mu.Lock()
	e.p.st.Balances = map[string]uint64{}
	e.p.mu.Unlock()
	e.mineN(other, int(blockchain.CoinbaseMaturity)+1)
	e.sub = func(*blockchain.Tx) error { return errors.New("refused") }
	e.tick()
	if len(e.p.st.Payouts) != 0 || e.p.st.Balances[enc(bob)] == 0 {
		t.Fatalf("refused payout: payouts %d balance %d", len(e.p.st.Payouts), e.p.st.Balances[enc(bob)])
	}
	e.sub = nil
	e.tick()
	if len(e.p.st.Payouts) == 0 {
		t.Fatal("no payout once the node accepts it")
	}
	// Mining "for" the pool address credits the fee address instead.
	e.p.OnShare(e.p.Addr, "x", 1, nd)
	if e.p.shares[len(e.p.shares)-1].A != dev {
		t.Fatal("pool address share not redirected")
	}
}

func TestPoolDamagedStateRefused(t *testing.T) {
	e := newEnv(t)
	e.p.Close()
	os.WriteFile(e.p.statePath(), []byte("{broken"), 0o600)
	_, err := Open(Config{Dir: e.dir, FeePercent: 1, FeeAddr: dev, MinPayout: blockchain.Coin}, Deps{Chain: e.c, Mempool: e.mp})
	if err == nil {
		t.Fatal("damaged state accepted")
	}
}
