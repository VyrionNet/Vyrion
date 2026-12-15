package chainnode

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
)

// F-3: a POSTed orphan block with an attacker-chosen X-Vyrion-Peer header makes
// the node send HTTP requests to that URL (server-side request forgery).
func TestAuditPeerHeaderSSRF(t *testing.T) {
	hit := make(chan string, 4)
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit <- r.Method + " " + r.URL.Path }))
	defer internal.Close()
	c, _ := blockchain.Open(blockchain.Regtest, "")
	s := New(blockchain.Regtest, c, blockchain.NewMempool(c), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	node := httptest.NewServer(s.Handler())
	defer node.Close()
	orphan := &blockchain.Block{Header: blockchain.Header{Version: 1, PrevBlock: blockchain.Hash{1}, Time: uint32(time.Now().Unix()), Bits: 0x207fffff},
		Txs: []*blockchain.Tx{{Kind: blockchain.TxCoinbase, Height: 5}}}
	orphan.Header.MerkleRoot = orphan.ComputeMerkle()
	req, _ := http.NewRequest("POST", node.URL+"/p2p/chain/block", bytes.NewReader(orphan.Bytes()))
	req.Header.Set("X-Vyrion-Peer", internal.URL) // e.g. http://192.168.1.1 or a cloud metadata IP
	http.DefaultClient.Do(req)
	select {
	case h := <-hit:
		t.Errorf("VULNERABLE: node fetched attacker-chosen URL: %s", h)
	case <-time.After(700 * time.Millisecond):
	}
}
