package poolminer

import (
	"context"
	"encoding/binary"
	"log/slog"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/stratum"
)

func regtest(t *testing.T) (*blockchain.Chain, *blockchain.Mempool) {
	p := blockchain.Regtest
	g := blockchain.Genesis(p)
	if blockchain.HashToBig(g.Header.PoW()).Cmp(blockchain.CompactToBig(g.Header.Bits)) > 0 {
		p.GenesisNonce = blockchain.MineGenesisNonce(p)
	}
	c, err := blockchain.Open(p, "")
	if err != nil {
		t.Fatal(err)
	}
	return c, blockchain.NewMempool(c)
}

func freeAddr(t *testing.T) string {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	a := ln.Addr().String()
	ln.Close()
	return a
}

// mine does on the CPU what a GPU does: scan nonces of the work until a hash
// meets the share target, then submit it.
func mine(t *testing.T, c *Client, dev int, round uint32) (bool, error) {
	t.Helper()
	for i := 0; i < 200; i++ {
		wk, err := c.Work(dev, round)
		if err != nil {
			time.Sleep(50 * time.Millisecond)
			continue
		}
		time.Sleep(30 * time.Millisecond) // like a GPU batch: newer work may arrive meanwhile
		if wk.Stale() {
			continue // the GPU loop drops stale work between batches
		}
		hdr := append([]byte(nil), wk.Header...)
		for n := uint32(0); n < 1<<22; n++ {
			binary.LittleEndian.PutUint32(hdr[76:], n)
			if blockchain.HashToBig(blockchain.Hash(blockchain.PoWHash(hdr))).Cmp(wk.Target) <= 0 {
				return wk.Submit(n)
			}
		}
		t.Fatal("no share found")
	}
	t.Fatal("no work from the pool")
	return false, nil
}

func TestPoolMining(t *testing.T) {
	ch, mp := regtest(t)
	srv := &stratum.Server{Chain: ch, Mempool: mp, Difficulty: 0.0001, Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))}
	addr := freeAddr(t)
	if err := srv.Listen(addr); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	key := blockchain.KeyFromPhrase("hive rig test")
	payout := blockchain.AddressFromPub(key.Public, blockchain.Regtest.AddrVersion)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dead := freeAddr(t) // nothing listens here: the client must fail over
	c := &Client{URLs: []string{"stratum+tcp://" + dead, "stratum+tcp://" + addr}, User: payout + ".rig1", Pass: "x"}
	go c.Run(ctx)

	// Shares from two GPUs and several rounds: all accepted, none duplicate.
	seen := map[string]bool{}
	for dev := 0; dev < 2; dev++ {
		for round := uint32(0); round < 6; round++ {
			wk, err := waitWork(c, dev, round)
			if err != nil {
				t.Fatal(err)
			}
			k := string(wk.Header[36:68]) // merkle root differs per GPU and round
			if seen[k] {
				t.Fatalf("GPU %d round %d got the same work as another", dev, round)
			}
			seen[k] = true
			ok, err := mine(t, c, dev, round)
			if !ok {
				// a new block can make a share stale; that is fine once
				if err != nil && strings.Contains(err.Error(), "stale") {
					continue
				}
				t.Fatalf("share rejected: %v", err)
			}
		}
	}
	st := c.State()
	if !st.Connected || st.Accepted < 4 || !strings.Contains(st.Pool, addr) {
		t.Fatalf("state %+v", st)
	}
	ss := srv.Stats()
	if ss.SharesAccepted != st.Accepted || ss.BlocksFound == 0 {
		t.Fatalf("server saw %+v, client %+v", ss, st)
	}
	if ch.Height() == 0 {
		t.Fatal("no block reached the chain")
	}
	// the block pays the rig's address
	ph, _ := blockchain.DecodeAddress(payout, blockchain.Regtest.AddrVersion)
	if ch.Account(ph).Balance == 0 {
		t.Fatal("the miner's address got nothing")
	}
	if st.Blocks == 0 {
		t.Fatal("the client did not notice its block")
	}
	t.Logf("shares %d accepted, %d stale; blocks %d; chain height %d", st.Accepted, st.Stale, st.Blocks, ch.Height())

	// A worker name that is not a Vyrion address is refused clearly.
	bad := &Client{URLs: []string{"stratum+tcp://" + addr}, User: "notanaddress.rig", Pass: "x"}
	bctx, bcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer bcancel()
	go bad.Run(bctx)
	time.Sleep(1500 * time.Millisecond)
	if bs := bad.State(); bs.Connected || !strings.Contains(bs.Error, "Vyrion address") {
		t.Fatalf("bad worker: %+v", bs)
	}
}

func waitWork(c *Client, dev int, round uint32) (*workT, error) {
	for i := 0; i < 600; i++ {
		if w, err := c.Work(dev, round); err == nil {
			return &workT{Header: w.Header}, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil, errWait
}

type workT struct{ Header []byte }

var errWait = &waitErr{}

type waitErr struct{}

func (*waitErr) Error() string { return "no work from the pool" }

// Blocks harder than shares (like the real network): ordinary shares are
// accepted at the pool's difficulty, vardiff raises it, and an occasional
// share is a block.
func TestPoolSharesAndVarDiff(t *testing.T) {
	p := *blockchain.Regtest
	p.PowLimitBits = 0x1f00ffff // ~65k hashes per block
	ch, err := blockchain.Open(&p, "")
	if err != nil {
		t.Fatal(err)
	}
	srv := &stratum.Server{Chain: ch, Mempool: blockchain.NewMempool(ch), Difficulty: 0.0005, VarDiff: true, ShareSecs: 0.5,
		Log: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))}
	addr := freeAddr(t)
	if err := srv.Listen(addr); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	key := blockchain.KeyFromPhrase("hive vardiff test")
	payout := blockchain.AddressFromPub(key.Public, p.AddrVersion)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &Client{URLs: []string{"stratum+tcp://" + addr}, User: payout, Pass: "x"}
	go c.Run(ctx)
	firstDiff := 0.0
	deadline := time.Now().Add(5 * time.Minute)
	for round := uint32(0); time.Now().Before(deadline); round++ {
		if _, err := mine(t, c, int(round%4), round); err != nil && !strings.Contains(err.Error(), "stale") {
			t.Fatalf("share: %v", err)
		}
		st := c.State()
		if firstDiff == 0 {
			firstDiff = st.Difficulty
		}
		if st.Accepted >= 40 && st.Blocks >= 1 && st.Difficulty > firstDiff {
			break
		}
	}
	st := c.State()
	t.Logf("accepted %d, stale %d, rejected %d, blocks %d, difficulty %.6g -> %.6g, chain height %d", st.Accepted, st.Stale, st.Rejected, st.Blocks, firstDiff, st.Difficulty, ch.Height())
	if st.Accepted < 40 || st.Rejected != 0 || st.Blocks == 0 || st.Difficulty <= firstDiff || ch.Height() == 0 {
		t.Fatal("expected many accepted shares, a block, and a higher difficulty")
	}
	if uint64(ch.Height()) > st.Accepted/2 {
		t.Fatal("almost every share was a block: shares are not easier than blocks")
	}
}
