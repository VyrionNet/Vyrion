// Command fakedoge is a simulated Dogecoin, Litecoin or Dash network (-coin)
// for swap tests: a
// Blockbook-compatible HTTP API over an in-memory chain that mines a block
// every -every, keeps a real UTXO set, checks every transaction's scripts
// with internal/doge's verifier (signatures, HTLC, CHECKLOCKTIMEVERIFY),
// refuses double spends and enforces Dogecoin's relay rule for time locks
// (nLockTime below the median time of the last 11 blocks). Test use only.
//
//	fakedoge -listen 127.0.0.1:46100 -every 1s
//	POST /faucet?addr=<address>&amount=<DOGE>   pays an address (next block)
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
)

type coin struct {
	value   int64
	script  []byte
	txid    string
	spentBy string // txid (mempool or chain)
}

type txRec struct {
	raw    []byte
	height int64 // 0 = mempool
}

type chain struct {
	mu      sync.Mutex
	net     *altcoin.Net
	times   []int64          // block times
	coins   map[string]*coin // "txid:vout"
	txs     map[string]*txRec
	mempool []string
	byAddr  map[string][]string
}

func (c *chain) height() int64 { return int64(len(c.times)) }

func (c *chain) mtp() int64 {
	n := len(c.times)
	k := min(11, n)
	if k == 0 {
		return 0
	}
	t := append([]int64(nil), c.times[n-k:]...)
	sort.Slice(t, func(i, j int) bool { return t[i] < t[j] })
	return t[k/2]
}

func (c *chain) addrOf(script []byte) string {
	// P2PKH: 76 a9 14 <20> 88 ac ; P2SH: a9 14 <20> 87
	var a altcoin.Address
	switch {
	case len(script) == 25 && script[0] == 0x76 && script[1] == 0xa9 && script[2] == 20:
		copy(a.Hash[:], script[3:23])
	case len(script) == 23 && script[0] == 0xa9 && script[1] == 20:
		copy(a.Hash[:], script[2:22])
		a.Script = true
	default:
		return ""
	}
	return c.net.Encode(a)
}

func (c *chain) index(txid string, tx *altcoin.Tx) {
	seen := map[string]bool{}
	add := func(a string) {
		if a != "" && !seen[a] {
			seen[a] = true
			c.byAddr[a] = append(c.byAddr[a], txid)
		}
	}
	for _, o := range tx.Out {
		add(c.addrOf(o.Script))
	}
	for _, in := range tx.In {
		if p := c.coins[fmt.Sprintf("%s:%d", altcoin.HashToID(in.Prev.Hash), in.Prev.Index)]; p != nil {
			add(c.addrOf(p.script))
		}
	}
}

func (c *chain) accept(raw []byte) (string, error) {
	tx, err := altcoin.ParseTx(raw)
	if err != nil {
		return "", err
	}
	id := tx.TxID()
	if _, ok := c.txs[id]; ok {
		return "", fmt.Errorf("txn-already-known")
	}
	var in int64
	for i, x := range tx.In {
		k := fmt.Sprintf("%s:%d", altcoin.HashToID(x.Prev.Hash), x.Prev.Index)
		p := c.coins[k]
		if p == nil {
			return "", fmt.Errorf("missing inputs")
		}
		if p.spentBy != "" {
			return "", fmt.Errorf("txn-mempool-conflict (already spent by %s)", p.spentBy)
		}
		if err := c.net.Chain.VerifyInput(tx, i, p.script, p.value); err != nil { // Bitcoin Cash signs the amount
			return "", fmt.Errorf("mandatory-script-verify-flag-failed (%v)", err)
		}
		in += p.value
	}
	var out int64
	for _, o := range tx.Out {
		// each network's real dust limit for a P2PKH output
		if o.Value < map[string]int64{"DOGE": 1_000_000, "LTC": 5_460, "DASH": 546, "BCH": 546}[c.net.Chain.Ticker] {
			return "", fmt.Errorf("dust")
		}
		out += o.Value
	}
	if out > in {
		return "", fmt.Errorf("bad-txns-in-belowout")
	}
	if fee := in - out; fee*1000 < int64(len(raw))*c.net.Chain.FeePerKB/10 { // a tenth of the wallet's rate: the network minimum
		return "", fmt.Errorf("min relay fee not met")
	}
	if tx.LockTime != 0 {
		final := true
		for _, x := range tx.In {
			if x.Sequence != altcoin.SequenceFinal {
				final = false
			}
		}
		lt := int64(tx.LockTime)
		limit := c.height() + 1
		if lt >= altcoin.LockTimeThreshold {
			limit = c.mtp() // relay policy: LOCKTIME_MEDIAN_TIME_PAST
		}
		if !final && lt >= limit {
			return "", fmt.Errorf("non-final")
		}
	}
	for _, x := range tx.In {
		c.coins[fmt.Sprintf("%s:%d", altcoin.HashToID(x.Prev.Hash), x.Prev.Index)].spentBy = id
	}
	c.index(id, tx)
	for i, o := range tx.Out {
		c.coins[fmt.Sprintf("%s:%d", id, i)] = &coin{value: o.Value, script: o.Script, txid: id}
	}
	c.txs[id] = &txRec{raw: raw}
	c.mempool = append(c.mempool, id)
	return id, nil
}

func (c *chain) mine() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.times = append(c.times, time.Now().Unix())
	for _, id := range c.mempool {
		c.txs[id].height = c.height()
	}
	c.mempool = nil
}

func (c *chain) faucet(addr string, amount int64) (string, error) {
	a, err := c.net.Decode(addr)
	if err != nil {
		return "", err
	}
	var prev [32]byte
	rand.Read(prev[:])
	tx := &altcoin.Tx{Version: 1, In: []altcoin.TxIn{{Prev: altcoin.OutPoint{Hash: prev}, Script: []byte{0x51}, Sequence: altcoin.SequenceFinal}},
		Out: []altcoin.TxOut{{Value: amount, Script: altcoin.AddressScript(a)}}}
	id := tx.TxID()
	c.txs[id] = &txRec{raw: tx.Bytes()}
	c.mempool = append(c.mempool, id)
	c.coins[id+":0"] = &coin{value: amount, script: tx.Out[0].Script, txid: id}
	c.index(id, tx)
	return id, nil
}

func (c *chain) confs(id string) int {
	t := c.txs[id]
	if t == nil || t.height == 0 {
		return 0
	}
	return int(c.height() - t.height + 1)
}

func main() {
	listen := flag.String("listen", "127.0.0.1:46100", "address")
	every := flag.Duration("every", time.Second, "block interval")
	coinFlag := flag.String("coin", "DOGE", "coin to simulate: DOGE, LTC, DASH or BCH (testnet addresses)")
	flag.Parse()
	ch := altcoin.ChainByTicker(*coinFlag)
	if ch != nil && ch.Ledger {
		log.Fatalf("%s is simulated by contrib/fakexrpl", ch.Ticker)
	}
	if ch == nil {
		log.Fatalf("unknown coin %q", *coinFlag)
	}
	c := &chain{net: ch.Test, coins: map[string]*coin{}, txs: map[string]*txRec{}, byAddr: map[string][]string{}}
	for i := 0; i < 11; i++ {
		c.times = append(c.times, time.Now().Unix()-int64(11-i)*60)
	}
	go func() {
		for range time.Tick(*every) {
			c.mine()
		}
	}()
	js := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	http.HandleFunc("/api", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		js(w, map[string]any{"blockbook": map[string]any{"bestHeight": c.height()}, "backend": map[string]any{"mtp": c.mtp()}})
	})
	http.HandleFunc("/api/v2/utxo/", func(w http.ResponseWriter, r *http.Request) {
		addr := strings.TrimPrefix(r.URL.Path, "/api/v2/utxo/")
		c.mu.Lock()
		defer c.mu.Unlock()
		out := []map[string]any{}
		for k, p := range c.coins {
			if p.spentBy != "" || c.addrOf(p.script) != addr {
				continue
			}
			id, vout, _ := strings.Cut(k, ":")
			n, _ := strconv.Atoi(vout)
			out = append(out, map[string]any{"txid": id, "vout": n, "value": strconv.FormatInt(p.value, 10), "confirmations": c.confs(id)})
		}
		js(w, out)
	})
	http.HandleFunc("/api/v2/address/", func(w http.ResponseWriter, r *http.Request) {
		addr := strings.TrimPrefix(r.URL.Path, "/api/v2/address/")
		c.mu.Lock()
		defer c.mu.Unlock()
		ids := append([]string(nil), c.byAddr[addr]...)
		for i, j := 0, len(ids)-1; i < j; i, j = i+1, j-1 {
			ids[i], ids[j] = ids[j], ids[i]
		}
		js(w, map[string]any{"address": addr, "txids": ids})
	})
	http.HandleFunc("/api/v2/tx/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/api/v2/tx/")
		c.mu.Lock()
		defer c.mu.Unlock()
		t := c.txs[id]
		if t == nil {
			w.WriteHeader(404)
			js(w, map[string]any{"error": "Transaction not found"})
			return
		}
		js(w, map[string]any{"txid": id, "hex": hex.EncodeToString(t.raw), "confirmations": c.confs(id)})
	})
	http.HandleFunc("/api/v2/sendtx/", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		raw, err := hex.DecodeString(strings.TrimSpace(string(b)))
		c.mu.Lock()
		defer c.mu.Unlock()
		if err == nil {
			var id string
			if id, err = c.accept(raw); err == nil {
				log.Printf("accepted %s", id)
				js(w, map[string]any{"result": id})
				return
			}
		}
		log.Printf("refused: %v", err)
		w.WriteHeader(400)
		js(w, map[string]any{"error": map[string]any{"message": err.Error()}})
	})
	http.HandleFunc("/faucet", func(w http.ResponseWriter, r *http.Request) {
		amt, err := altcoin.ParseAmount(r.URL.Query().Get("amount"))
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		id, err := c.faucet(r.URL.Query().Get("addr"), amt)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		js(w, map[string]any{"txid": id})
	})
	http.HandleFunc("/balance/", func(w http.ResponseWriter, r *http.Request) {
		addr := strings.TrimPrefix(r.URL.Path, "/balance/")
		c.mu.Lock()
		defer c.mu.Unlock()
		var conf, pend int64
		for _, p := range c.coins {
			if p.spentBy == "" && c.addrOf(p.script) == addr {
				if c.confs(p.txid) > 0 {
					conf += p.value
				} else {
					pend += p.value
				}
			}
		}
		js(w, map[string]any{"confirmed": altcoin.Format(conf), "pending": altcoin.Format(pend)})
	})
	log.Printf("fake %s network on %s, a block every %s", ch.Name, *listen, *every)
	log.Fatal(http.ListenAndServe(*listen, nil))
}
