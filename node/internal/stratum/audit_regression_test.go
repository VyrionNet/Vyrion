package stratum

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// F-4: every bogus share costs the server a full scrypt hash before rejection;
// there is no per-connection rate limit, ban or connection cap.
func TestAuditShareFloodCost(t *testing.T) {
	p := *blockchain.Regtest
	p.PowLimitBits = 0x1e0fffff
	c, _ := blockchain.Open(&p, "")
	s := &Server{Chain: c, Mempool: blockchain.NewMempool(c), Difficulty: 1}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	s.Listen(addr)
	defer s.Close()
	nc, _ := net.Dial("tcp", addr)
	nc.SetDeadline(time.Now().Add(20 * time.Second))
	defer nc.Close()
	rd := bufio.NewScanner(nc)
	a := blockchain.AddressFromPub(miner.Public, s.Chain.P.AddrVersion)
	fmt.Fprintf(nc, `{"id":1,"method":"mining.subscribe","params":[]}`+"\n")
	fmt.Fprintf(nc, `{"id":2,"method":"mining.authorize","params":["%s","x"]}`+"\n", a)
	job := ""
	for job == "" && rd.Scan() {
		var m map[string]any
		json.Unmarshal(rd.Bytes(), &m)
		if m["method"] == "mining.notify" {
			job = m["params"].([]any)[0].(string)
		}
	}
	const n = 2000
	start := time.Now()
	go func() {
		for i := 0; i < n; i++ {
			fmt.Fprintf(nc, `{"id":%d,"method":"mining.submit","params":["%s","%s","%08x","%08x","%08x"]}`+"\n", 10+i, a, job, i, uint32(time.Now().Unix()), i)
		}
	}()
	got := 0
	for got < n && rd.Scan() {
		var m map[string]any
		json.Unmarshal(rd.Bytes(), &m)
		if id, ok := m["id"].(float64); ok && id >= 10 {
			got++
		}
	}
	el := time.Since(start)
	t.Logf("server answered %d of %d bogus shares in %v before disconnecting; rejects=%v", got, n, el, s.Stats().RejectReasons)
	if got > 64 {
		t.Errorf("VULNERABLE: flood not cut off (%d bogus shares processed)", got)
	}
}
