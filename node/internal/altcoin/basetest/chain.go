package basetest

import (
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
)

//go:embed contracts/*.bin contracts/*.bin-runtime
var contracts embed.FS

// Bytecode returns a compiled contract ("VyrionHTLC", "TestToken",
// "Reenter"): init code (runtime=false) or deployed code.
func Bytecode(name string, runtime bool) []byte {
	f := "contracts/" + name + ".bin"
	if runtime {
		f += "-runtime"
	}
	b, err := contracts.ReadFile(f)
	if err != nil {
		panic(err)
	}
	out, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil {
		panic(err)
	}
	return out
}

type block struct {
	number  uint64
	time    uint64
	baseFee *big.Int
}

// Receipt is a mined transaction's outcome.
type Receipt struct {
	Hash    string
	From    Addr
	To      Addr
	Block   uint64
	Success bool
	GasUsed uint64
	Logs    []Log
	Revert  []byte
}

type pendingTx struct {
	tx   *decodedTx
	raw  []byte
	hash string
}

// Chain is the simulated network. Every transaction goes to the pool;
// with AutoMine (the default) each one is mined in its own block at once.
type Chain struct {
	mu            sync.Mutex
	ChainID       uint64
	Now           func() time.Time
	AutoMine      bool
	Log           bool
	NoSafeLag     bool // "safe" and "finalized" are the latest block (unit tests)
	BaseFee       *big.Int
	st            state
	blocks        []block
	receipts      map[string]*Receipt
	pool          map[Addr]map[uint64]pendingTx
	Deployer      Addr // funded account that deployed the contracts
	walletFactory Addr // the mock smart wallet factory, once deployed (SmartWallets)
	HTLC          Addr
	USDC          Addr
}

// New makes a chain with the swap contract and a test USDC deployed.
func New(chainID uint64) *Chain {
	c := &Chain{ChainID: chainID, Now: time.Now, AutoMine: true, BaseFee: big.NewInt(10_000_000), // 0.01 gwei
		st: state{}, receipts: map[string]*Receipt{}, pool: map[Addr]map[uint64]pendingTx{}}
	c.blocks = []block{{number: 0, time: uint64(c.Now().Unix()), baseFee: c.BaseFee}}
	c.Deployer = Addr{0xde, 0xad}
	c.st.get(c.Deployer).balance.SetString("1000000000000000000000", 10)
	c.USDC = c.deploy(Bytecode("TestToken", false))
	c.HTLC = c.deploy(append(Bytecode("VyrionHTLC", false), altcoin.ABIEncode(c.USDC)...))
	return c
}

func (c *Chain) head() block { return c.blocks[len(c.blocks)-1] }

func (c *Chain) newBlock() block {
	t := uint64(c.Now().Unix())
	if h := c.head(); t <= h.time {
		t = h.time + 1
	}
	b := block{number: c.head().number + 1, time: t, baseFee: new(big.Int).Set(c.BaseFee)}
	c.blocks = append(c.blocks, b)
	return b
}

func (c *Chain) deploy(init []byte) Addr {
	acc := c.st.get(c.Deployer)
	addr := ContractAddress(c.Deployer, acc.nonce)
	acc.nonce++
	b := c.newBlock()
	v := &vm{st: c.st, env: env{origin: c.Deployer, number: b.number, time: b.time, baseFee: b.baseFee, chainID: c.ChainID}}
	if _, ok := v.create(c.Deployer, addr, new(big.Int), init, 10_000_000); !ok {
		panic("deploy failed")
	}
	c.st = v.st
	return addr
}

// Mine closes a block (including pooled transactions).
func (c *Chain) Mine() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.mineLocked()
}

func (c *Chain) mineLocked() {
	b := c.newBlock()
	for from, byNonce := range c.pool {
		for {
			p, ok := byNonce[c.st.get(from).nonce]
			if !ok {
				break
			}
			delete(byNonce, p.tx.nonce)
			c.apply(p, b)
		}
	}
}

// Fund gives an address ETH (wei) and test USDC (base units).
func (c *Chain) Fund(a Addr, wei, usdc *big.Int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if wei != nil {
		c.st.get(a).balance.Add(c.st.get(a).balance, wei)
	}
	if usdc != nil && usdc.Sign() > 0 {
		c.callAsLocked(c.Deployer, c.USDC, altcoin.ABICall("mint(address,uint256)", a, usdc))
	}
}

// CallAs runs a state-changing call from any address (test set-up:
// freezing addresses, token fees).
func (c *Chain) CallAs(from, to Addr, data []byte) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.callAsLocked(from, to, data)
}

func (c *Chain) callAsLocked(from, to Addr, data []byte) ([]byte, bool) {
	b := c.newBlock()
	v := &vm{st: c.st, env: env{origin: from, number: b.number, time: b.time, baseFee: b.baseFee, chainID: c.ChainID}}
	out, ok, _ := v.call(from, to, new(big.Int), data, 10_000_000, false)
	c.st = v.st
	return out, ok
}

// SetTime moves the clock (tests).
func (c *Chain) Balance(a Addr) *big.Int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return new(big.Int).Set(c.st.get(a).balance)
}

func (c *Chain) TokenBalance(a Addr) *big.Int {
	out, _ := c.View(c.USDC, altcoin.ABICall("balanceOf(address)", a))
	return new(big.Int).SetBytes(out)
}

// View runs a read-only call at the head.
func (c *Chain) View(to Addr, data []byte) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.vmAt(Addr{}, c.st.clone())
	out, ok, _ := v.call(Addr{}, to, new(big.Int), data, 10_000_000, false)
	return out, ok
}

func (c *Chain) vmAt(origin Addr, st state) *vm {
	h := c.head()
	t := uint64(c.Now().Unix())
	if t < h.time {
		t = h.time
	}
	return &vm{st: st, env: env{origin: origin, number: h.number + 1, time: t, baseFee: h.baseFee, chainID: c.ChainID}}
}

func (c *Chain) Receipt(hash string) *Receipt {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.receipts[hash]
}

// Head is the latest block number.
func (c *Chain) Head() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.head().number
}

// ---- transactions ----------------------------------------------------------------------

type decodedTx struct {
	chainID, nonce, gas uint64
	tip, feeCap, value  *big.Int
	to                  Addr
	data                []byte
	from                Addr
}

func decodeTx(raw []byte) (*decodedTx, error) {
	if len(raw) < 2 || raw[0] != 2 {
		return nil, errors.New("only EIP-1559 transactions are supported")
	}
	items, rest, err := rlpDecode(raw[1:])
	if err != nil || len(rest) != 0 || items.list == nil || len(items.list) != 12 {
		return nil, errors.New("bad transaction encoding")
	}
	f := items.list
	num := func(i int) *big.Int { return new(big.Int).SetBytes(f[i].str) }
	t := &decodedTx{chainID: num(0).Uint64(), nonce: num(1).Uint64(), tip: num(2), feeCap: num(3), gas: num(4).Uint64(), value: num(6), data: f[7].str}
	if len(f[5].str) != 20 {
		return nil, errors.New("contract creation is not supported here")
	}
	copy(t.to[:], f[5].str)
	unsigned := &altcoin.EVMTx{ChainID: t.chainID, Nonce: t.nonce, TipCap: t.tip, FeeCap: t.feeCap, Gas: t.gas, To: t.to, Value: t.value, Data: t.data}
	sig := make([]byte, 65)
	if len(f[10].str) > 32 || len(f[11].str) > 32 || len(f[9].str) > 1 {
		return nil, errors.New("bad signature")
	}
	copy(sig[32-len(f[10].str):32], f[10].str)
	copy(sig[64-len(f[11].str):64], f[11].str)
	if len(f[9].str) == 1 {
		sig[64] = f[9].str[0]
	}
	if s := new(big.Int).SetBytes(sig[32:64]); s.Cmp(halfN) > 0 {
		return nil, errors.New("signature with high S")
	}
	from, err := altcoin.RecoverEVMSigner(unsigned.SigHash(), sig)
	if err != nil {
		return nil, err
	}
	t.from = from
	return t, nil
}

var halfN, _ = new(big.Int).SetString("7fffffffffffffffffffffffffffffff5d576e7357a4501ddfe92f46681b20a0", 16)

func intrinsic(data []byte) uint64 {
	g := uint64(21000)
	for _, b := range data {
		if b == 0 {
			g += 4
		} else {
			g += 16
		}
	}
	return g
}

// Submit adds a raw transaction; it returns its hash or the node's error.
func (c *Chain) Submit(raw []byte) (string, error) {
	t, err := decodeTx(raw)
	if err != nil {
		return "", err
	}
	h := altcoin.Keccak256(raw)
	hash := "0x" + hex.EncodeToString(h[:])
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.receipts[hash] != nil {
		return "", errors.New("already known")
	}
	if t.chainID != c.ChainID {
		return "", errors.New("invalid chain id")
	}
	acc := c.st.get(t.from)
	if t.nonce < acc.nonce {
		return "", errors.New("nonce too low")
	}
	if t.gas < intrinsic(t.data) {
		return "", errors.New("intrinsic gas too low")
	}
	if t.feeCap.Cmp(c.head().baseFee) < 0 {
		return "", errors.New("max fee per gas less than block base fee")
	}
	cost := new(big.Int).Mul(t.feeCap, new(big.Int).SetUint64(t.gas))
	cost.Add(cost, t.value)
	if acc.balance.Cmp(cost) < 0 {
		return "", errors.New("insufficient funds for gas * price + value")
	}
	if c.pool[t.from] == nil {
		c.pool[t.from] = map[uint64]pendingTx{}
	}
	if old, ok := c.pool[t.from][t.nonce]; ok {
		if old.hash == hash {
			return "", errors.New("already known")
		}
		// replacement needs +10% on both fees
		need := func(x *big.Int) *big.Int {
			return new(big.Int).Div(new(big.Int).Mul(x, big.NewInt(110)), big.NewInt(100))
		}
		if t.tip.Cmp(need(old.tx.tip)) < 0 || t.feeCap.Cmp(need(old.tx.feeCap)) < 0 {
			return "", errors.New("replacement transaction underpriced")
		}
	}
	c.pool[t.from][t.nonce] = pendingTx{tx: t, raw: raw, hash: hash}
	if c.AutoMine {
		c.mineLocked()
	}
	return hash, nil
}

func (c *Chain) apply(p pendingTx, b block) {
	t := p.tx
	acc := c.st.get(t.from)
	price := new(big.Int).Add(b.baseFee, t.tip)
	if price.Cmp(t.feeCap) > 0 {
		price = new(big.Int).Set(t.feeCap)
	}
	acc.nonce++
	v := &vm{st: c.st, env: env{origin: t.from, number: b.number, time: b.time, baseFee: b.baseFee, chainID: c.ChainID}}
	gas := t.gas - intrinsic(t.data)
	out, ok, left := v.call(t.from, t.to, t.value, t.data, gas, false)
	used := t.gas - left
	c.st = v.st
	acc = c.st.get(t.from)
	fee := new(big.Int).Mul(price, new(big.Int).SetUint64(used))
	acc.balance.Sub(acc.balance, fee)
	r := &Receipt{Hash: p.hash, From: t.from, To: t.to, Block: b.number, Success: ok, GasUsed: used, Logs: v.logs}
	if !ok {
		r.Revert = out
	}
	c.receipts[p.hash] = r
	if c.Log {
		log.Printf("fakebase: block %d tx %s… %s gas %d", b.number, p.hash[:12], map[bool]string{true: "ok", false: "REVERTED"}[ok], used)
	}
}

// simulate runs a call on a copy of the state (eth_call, eth_estimateGas).
func (c *Chain) simulate(from, to Addr, value *big.Int, data []byte) ([]byte, bool, uint64) {
	st := c.st.clone()
	if value.Sign() > 0 {
		need := new(big.Int).Set(value)
		if st.get(from).balance.Cmp(need) < 0 {
			return nil, false, 0
		}
	}
	v := c.vmAt(from, st)
	gas := uint64(10_000_000)
	out, ok, left := v.call(from, to, value, data, gas, false)
	return out, ok, gas - left + intrinsic(data)
}

// simulateCreate runs init code on a copy of the state and returns what
// it returns (eth_call with no "to").
func (c *Chain) simulateCreate(from Addr, value *big.Int, init []byte) ([]byte, bool) {
	st := c.st.clone()
	v := c.vmAt(from, st)
	addr := ContractAddress(from, st.get(from).nonce)
	f := &frame{vm: v, code: init, addr: addr, caller: from, value: value, gas: 30_000_000}
	out, err := f.run()
	return out, err == nil
}

// ---- RLP decoding ----------------------------------------------------------------------------

type rlpVal struct {
	str  []byte
	list []rlpVal
}

func rlpDecode(b []byte) (rlpVal, []byte, error) {
	if len(b) == 0 {
		return rlpVal{}, nil, errors.New("rlp: empty")
	}
	p := b[0]
	switch {
	case p < 0x80:
		return rlpVal{str: b[:1]}, b[1:], nil
	case p <= 0xb7:
		n := int(p - 0x80)
		if len(b) < 1+n {
			return rlpVal{}, nil, errors.New("rlp: short")
		}
		return rlpVal{str: b[1 : 1+n]}, b[1+n:], nil
	case p <= 0xbf:
		ll := int(p - 0xb7)
		if len(b) < 1+ll {
			return rlpVal{}, nil, errors.New("rlp: short")
		}
		n := int(new(big.Int).SetBytes(b[1 : 1+ll]).Int64())
		if n < 0 || len(b) < 1+ll+n {
			return rlpVal{}, nil, errors.New("rlp: short")
		}
		return rlpVal{str: b[1+ll : 1+ll+n]}, b[1+ll+n:], nil
	default:
		var n, hdr int
		if p <= 0xf7 {
			n, hdr = int(p-0xc0), 1
		} else {
			ll := int(p - 0xf7)
			if len(b) < 1+ll {
				return rlpVal{}, nil, errors.New("rlp: short")
			}
			n, hdr = int(new(big.Int).SetBytes(b[1:1+ll]).Int64()), 1+ll
		}
		if n < 0 || len(b) < hdr+n {
			return rlpVal{}, nil, errors.New("rlp: short")
		}
		body := b[hdr : hdr+n]
		out := rlpVal{list: []rlpVal{}}
		for len(body) > 0 {
			it, rest, err := rlpDecode(body)
			if err != nil {
				return rlpVal{}, nil, err
			}
			out.list = append(out.list, it)
			body = rest
		}
		return out, b[hdr+n:], nil
	}
}

// ---- JSON-RPC ----------------------------------------------------------------------------------

func hexq(v *big.Int) string { return "0x" + v.Text(16) }
func hexu(v uint64) string   { return fmt.Sprintf("0x%x", v) }

func parseHexBytes(s string) ([]byte, error) { return hex.DecodeString(strings.TrimPrefix(s, "0x")) }

func parseAddr(s string) (Addr, error) {
	b, err := parseHexBytes(s)
	if err != nil || len(b) != 20 {
		return Addr{}, errors.New("bad address")
	}
	return Addr(b), nil
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data,omitempty"`
}

func (c *Chain) blockJSON(b block) map[string]any {
	return map[string]any{"number": hexu(b.number), "timestamp": hexu(b.time), "baseFeePerGas": hexq(b.baseFee), "hash": fmt.Sprintf("0x%064x", b.number)}
}

func (c *Chain) rpc(method string, params []json.RawMessage) (any, *rpcErr) {
	str := func(i int) string {
		if i >= len(params) {
			return ""
		}
		var s string
		json.Unmarshal(params[i], &s)
		return s
	}
	type callMsg struct {
		From, To, Data, Input, Value string
	}
	msg := func() (Addr, Addr, *big.Int, []byte, *rpcErr) {
		var m callMsg
		if len(params) == 0 || json.Unmarshal(params[0], &m) != nil {
			return Addr{}, Addr{}, nil, nil, &rpcErr{-32602, "bad call", ""}
		}
		var from Addr
		if m.From != "" {
			from, _ = parseAddr(m.From)
		}
		var to Addr
		if m.To != "" { // no "to": run the data as init code (eth_call only)
			var err error
			if to, err = parseAddr(m.To); err != nil {
				return Addr{}, Addr{}, nil, nil, &rpcErr{-32602, "bad to", ""}
			}
		}
		d := m.Data
		if d == "" {
			d = m.Input
		}
		data, _ := parseHexBytes(d)
		val := new(big.Int)
		if m.Value != "" {
			val.SetString(strings.TrimPrefix(m.Value, "0x"), 16)
		}
		return from, to, val, data, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch method {
	case "eth_chainId":
		return hexu(c.ChainID), nil
	case "eth_blockNumber":
		return hexu(c.head().number), nil
	case "eth_getBlockByNumber":
		tag := str(0)
		switch tag {
		case "latest", "pending", "":
			return c.blockJSON(c.head()), nil
		case "safe", "finalized":
			n := len(c.blocks) - 1
			lag := 5
			if tag == "finalized" {
				lag = 20
			}
			if c.NoSafeLag {
				lag = 0
			}
			return c.blockJSON(c.blocks[max(0, n-lag)]), nil
		default:
			n, ok := new(big.Int).SetString(strings.TrimPrefix(tag, "0x"), 16)
			if !ok || !n.IsUint64() || n.Uint64() >= uint64(len(c.blocks)) {
				return nil, nil
			}
			return c.blockJSON(c.blocks[n.Uint64()]), nil
		}
	case "eth_getBalance":
		a, err := parseAddr(str(0))
		if err != nil {
			return nil, &rpcErr{-32602, "bad address", ""}
		}
		return hexq(c.st.get(a).balance), nil
	case "eth_getTransactionCount":
		a, err := parseAddr(str(0))
		if err != nil {
			return nil, &rpcErr{-32602, "bad address", ""}
		}
		n := c.st.get(a).nonce
		if str(1) == "pending" {
			for c.pool[a] != nil {
				if _, ok := c.pool[a][n]; !ok {
					break
				}
				n++
			}
		}
		return hexu(n), nil
	case "eth_getCode":
		a, err := parseAddr(str(0))
		if err != nil {
			return nil, &rpcErr{-32602, "bad address", ""}
		}
		return "0x" + hex.EncodeToString(c.st.get(a).code), nil
	case "eth_maxPriorityFeePerGas":
		return hexu(1_000_000), nil
	case "eth_gasPrice":
		return hexq(new(big.Int).Add(c.head().baseFee, big.NewInt(1_000_000))), nil
	case "eth_call":
		from, to, val, data, e := msg()
		if e != nil {
			return nil, e
		}
		var out []byte
		var ok bool
		if to.IsZero() {
			out, ok = c.simulateCreate(from, val, data)
		} else {
			out, ok, _ = c.simulate(from, to, val, data)
		}
		if !ok {
			return nil, &rpcErr{3, "execution reverted", "0x" + hex.EncodeToString(out)}
		}
		return "0x" + hex.EncodeToString(out), nil
	case "eth_estimateGas":
		from, to, val, data, e := msg()
		if e != nil {
			return nil, e
		}
		out, ok, used := c.simulate(from, to, val, data)
		if !ok {
			return nil, &rpcErr{3, "execution reverted", "0x" + hex.EncodeToString(out)}
		}
		return hexu(used), nil
	case "eth_sendRawTransaction":
		raw, err := parseHexBytes(str(0))
		if err != nil {
			return nil, &rpcErr{-32602, "bad transaction", ""}
		}
		c.mu.Unlock()
		h, err := c.Submit(raw)
		c.mu.Lock()
		if err != nil {
			return nil, &rpcErr{-32000, err.Error(), ""}
		}
		return h, nil
	case "eth_getTransactionReceipt":
		r := c.receipts[strings.ToLower(str(0))]
		if r == nil {
			return nil, nil
		}
		st := "0x0"
		if r.Success {
			st = "0x1"
		}
		return map[string]any{"transactionHash": r.Hash, "blockNumber": hexu(r.Block), "status": st, "gasUsed": hexu(r.GasUsed),
			"from": r.From.String(), "to": r.To.String(), "logs": []any{}}, nil
	}
	return nil, &rpcErr{-32601, "method not found: " + method, ""}
}

// Handler serves JSON-RPC (POST /) plus GET /faucet?addr=&eth=&usdc= and
// GET /info (contract addresses), for contrib/fakebase.
func (c *Chain) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == "OPTIONS" {
			return
		}
		if r.Method == "GET" {
			switch r.URL.Path {
			case "/faucet":
				a, err := altcoin.ParseEVMAddress(r.URL.Query().Get("addr"))
				if err != nil {
					http.Error(w, err.Error(), 400)
					return
				}
				eth, _ := new(big.Float).SetString(firstNonEmpty(r.URL.Query().Get("eth"), "0"))
				usdc, _ := new(big.Float).SetString(firstNonEmpty(r.URL.Query().Get("usdc"), "0"))
				wei, _ := new(big.Float).Mul(eth, big.NewFloat(1e18)).Int(nil)
				u, _ := new(big.Float).Mul(usdc, big.NewFloat(1e6)).Int(nil)
				c.Fund(a, wei, u)
				json.NewEncoder(w).Encode(map[string]any{"ok": true})
			case "/info":
				json.NewEncoder(w).Encode(map[string]any{"chain_id": c.ChainID, "htlc": c.HTLC.String(), "usdc": c.USDC.String(), "head": c.Head()})
			default:
				http.NotFound(w, r)
			}
			return
		}
		var req struct {
			ID     json.RawMessage   `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req) != nil {
			http.Error(w, "bad request", 400)
			return
		}
		res, e := c.rpc(req.Method, req.Params)
		out := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if e != nil {
			out["error"] = e
		} else {
			out["result"] = res
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
