package stratum

import (
	"bufio"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

func regtestChain(t *testing.T) (*blockchain.Chain, *blockchain.Mempool) {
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

func startServer(t *testing.T) (*Server, string) {
	c, mp := regtestChain(t)
	s := &Server{Chain: c, Mempool: mp, Difficulty: 0.0001}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	if err := s.Listen(addr); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, addr
}

var miner = blockchain.KeyFromPhrase("stratum test miner")

func TestProtocolAndBadWorker(t *testing.T) {
	s, addr := startServer(t)
	nc, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	rd := bufio.NewScanner(nc)
	call := func(line string) map[string]any {
		nc.Write([]byte(line + "\n"))
		for rd.Scan() {
			var m map[string]any
			json.Unmarshal(rd.Bytes(), &m)
			if m["id"] != nil {
				return m
			}
		}
		t.Fatal("no reply")
		return nil
	}
	sub := call(`{"id":1,"method":"mining.subscribe","params":["test"]}`)
	if res, _ := sub["result"].([]any); len(res) != 3 {
		t.Fatalf("subscribe: %v", sub)
	}
	if r := call(`{"id":2,"method":"mining.authorize","params":["notanaddress","x"]}`); r["result"] != false {
		t.Fatalf("bad address must be refused: %v", r)
	}
	a := blockchain.AddressFromPub(miner.Public, s.Chain.P.AddrVersion)
	if r := call(`{"id":3,"method":"mining.authorize","params":["` + a + `.rig1","x"]}`); r["result"] != true {
		t.Fatalf("authorize: %v", r)
	}
	if r := call(`{"id":4,"method":"mining.submit","params":["` + a + `","nope","00000000","00000000","00000000"]}`); r["result"] != false {
		t.Fatalf("stale job must be rejected: %v", r)
	}
}

// TestRealMinerd mines blocks with the real pooler cpuminer (set MINERD=path).
func TestRealMinerd(t *testing.T) {
	bin := os.Getenv("MINERD")
	if bin == "" {
		t.Skip("set MINERD to a cpuminer binary")
	}
	s, addr := startServer(t)
	a := blockchain.AddressFromPub(miner.Public, s.Chain.P.AddrVersion)
	cmd := exec.Command(bin, "-a", "scrypt", "-t", "2", "-o", "stratum+tcp://"+addr, "-u", a, "-p", "x", "-q")
	out := &lockedBuf{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	deadline := time.Now().Add(90 * time.Second)
	for s.Chain.Height() < 5 && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	st := s.Stats()
	t.Logf("height=%d accepted=%d rejected=%d blocks=%d", s.Chain.Height(), st.SharesAccepted, st.SharesRejected, st.BlocksFound)
	if s.Chain.Height() < 5 {
		t.Fatalf("minerd did not mine blocks; output:\n%s", out.String())
	}
	if st.SharesRejected > 0 {
		t.Logf("minerd output:\n%s", out.String())
	}
	h, _ := blockchain.DecodeAddress(a, s.Chain.P.AddrVersion)
	if s.Chain.Account(h).Balance == 0 {
		t.Fatal("payout address got nothing")
	}
	tail := out.String()
	if i := len(tail) - 1500; i > 0 {
		tail = tail[i:]
	}
	t.Logf("minerd tail:\n%s", tail)
}

// TestRealMinerdVarDiff: harder blocks, so vardiff must raise share difficulty.
func TestRealMinerdVarDiff(t *testing.T) {
	bin := os.Getenv("MINERD")
	if bin == "" {
		t.Skip("set MINERD to a cpuminer binary")
	}
	p := *blockchain.Regtest
	p.PowLimitBits = 0x1f00ffff // ~65k hashes per block
	c, err := blockchain.Open(&p, "")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Chain: c, Mempool: blockchain.NewMempool(c), Difficulty: 0.0005, VarDiff: true, ShareSecs: 0.5}
	if os.Getenv("STRATUM_DEBUG") != "" {
		s.Log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	if err := s.Listen(addr); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := blockchain.AddressFromPub(miner.Public, p.AddrVersion)
	cmd := exec.Command(bin, "-a", "scrypt", "-t", "2", "-o", "stratum+tcp://"+addr, "-u", a, "-p", "x", "-q")
	out := &lockedBuf{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	deadline := time.Now().Add(120 * time.Second)
	for c.Height() < 3 && time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
	}
	st := s.Stats()
	var d float64
	s.mu.Lock()
	for cn := range s.conns {
		cn.mu.Lock()
		d = cn.diff
		cn.mu.Unlock()
	}
	s.mu.Unlock()
	t.Logf("height=%d accepted=%d rejected=%d diff=%.5f hashrate=%.0f H/s reasons=%v", c.Height(), st.SharesAccepted, st.SharesRejected, d, st.HashrateEst, st.RejectReasons)
	if c.Height() < 3 {
		t.Fatalf("no blocks; minerd:\n%s", out.String())
	}
	if d <= 0.0005*4 {
		t.Fatalf("vardiff did not raise difficulty (%.5f)", d)
	}
	if st.SharesRejected*10 > st.SharesAccepted {
		t.Fatalf("too many rejects; minerd:\n%s", out.String())
	}
}

type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestConnectionCapPerIP(t *testing.T) {
	s, addr := startServer(t)
	s.mu.Lock()
	s.MaxConnsPerIP = 2
	s.mu.Unlock()
	var conns []net.Conn
	for i := 0; i < 3; i++ {
		nc, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer nc.Close()
		conns = append(conns, nc)
		time.Sleep(50 * time.Millisecond)
	}
	third := conns[2]
	third.SetReadDeadline(time.Now().Add(time.Second))
	third.Write([]byte(`{"id":1,"method":"mining.subscribe","params":[]}` + "\n"))
	if _, err := bufio.NewReader(third).ReadString('\n'); err == nil {
		t.Fatal("third connection from the same IP should be refused")
	}
	first := conns[0]
	first.SetReadDeadline(time.Now().Add(time.Second))
	first.Write([]byte(`{"id":1,"method":"mining.subscribe","params":[]}` + "\n"))
	if _, err := bufio.NewReader(first).ReadString('\n'); err != nil {
		t.Fatal("first connection should work")
	}
}
