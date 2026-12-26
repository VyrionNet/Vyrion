package altcoin

// A JSON-RPC client for Base nodes (the standard Ethereum API), and the
// calls the swap contract (contrib/base/VyrionHTLC.sol) answers. Like the
// other data services, an RPC server is trusted to report the other side's
// lock truthfully; everything this wallet signs is built here, and every
// transaction is first simulated (eth_estimateGas), so one that would fail
// is never sent.

import (
	"bytes"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type BaseRPC struct {
	Servers []string
	HTTP    *http.Client
	usable  []string // when set, only these servers are used (checked ones)
	mu      sync.Mutex
	next    int
	id      int
}

func (b *BaseRPC) Name() string { return "Base RPC servers" }

// Use limits calls to these servers (nil: all of Servers).
func (b *BaseRPC) Use(servers []string) {
	b.mu.Lock()
	b.usable = append([]string(nil), servers...)
	b.mu.Unlock()
}

// Single is a client for one of the servers only (to check each one).
func (b *BaseRPC) Single(server string) *BaseRPC {
	return &BaseRPC{Servers: []string{server}, HTTP: b.HTTP}
}

// RPCError is an error the node returned (a revert, a bad nonce...).
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data"`
}

func (e *RPCError) Error() string { return e.Message }

// call runs one JSON-RPC method, trying up to three servers. An error the
// node itself returned is an answer: it is not retried elsewhere.
func (b *BaseRPC) call(method string, out any, params ...any) error {
	if len(b.Servers) == 0 {
		return errors.New("no Base RPC servers set")
	}
	hc := b.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 25 * time.Second}
	}
	if params == nil {
		params = []any{}
	}
	var last error
	b.mu.Lock()
	servers := b.Servers
	if len(b.usable) > 0 {
		servers = b.usable
	}
	b.mu.Unlock()
	for try := 0; try < len(servers) && try < 3; try++ {
		b.mu.Lock()
		srv := servers[b.next%len(servers)]
		b.id++
		id := b.id
		b.mu.Unlock()
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		req, _ := http.NewRequest("POST", srv, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "vyrion-wallet")
		resp, err := hc.Do(req)
		if err == nil {
			data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			resp.Body.Close()
			switch {
			case resp.StatusCode == 429 || resp.StatusCode == 503:
				err = ErrRateLimited
			case resp.StatusCode != 200:
				err = fmt.Errorf("HTTP %d: %s", resp.StatusCode, trimMsg(data))
			default:
				var r struct {
					Result json.RawMessage `json:"result"`
					Error  *RPCError       `json:"error"`
				}
				if err = json.Unmarshal(data, &r); err == nil {
					if r.Error != nil {
						return r.Error
					}
					if out != nil {
						if len(r.Result) == 0 {
							return errors.New("empty reply from the Base RPC server")
						}
						return json.Unmarshal(r.Result, out)
					}
					return nil
				}
				err = fmt.Errorf("bad reply from %s: %v", srv, err)
			}
		}
		last = err
		b.mu.Lock()
		b.next++
		b.mu.Unlock()
	}
	return last
}

func parseQty(s string) (*big.Int, error) {
	if !strings.HasPrefix(s, "0x") {
		return nil, fmt.Errorf("bad number %q", s)
	}
	if s == "0x" || s == "0x0" {
		return new(big.Int), nil
	}
	v, ok := new(big.Int).SetString(s[2:], 16)
	if !ok {
		return nil, fmt.Errorf("bad number %q", s)
	}
	return v, nil
}

func qty(v *big.Int) string { return "0x" + v.Text(16) }

func (b *BaseRPC) qty(method string, params ...any) (*big.Int, error) {
	var s string
	if err := b.call(method, &s, params...); err != nil {
		return nil, err
	}
	return parseQty(s)
}

func (b *BaseRPC) ChainID() (uint64, error) {
	v, err := b.qty("eth_chainId")
	if err != nil {
		return 0, err
	}
	return v.Uint64(), nil
}

// BaseHead is the latest block: number, time and base fee.
type BaseHead struct {
	Number  uint64
	Time    int64
	BaseFee *big.Int
}

// Head reads a block by tag ("latest", "safe", "finalized").
func (b *BaseRPC) Head(tag string) (BaseHead, error) {
	var r struct {
		Number    string `json:"number"`
		Timestamp string `json:"timestamp"`
		BaseFee   string `json:"baseFeePerGas"`
	}
	if err := b.call("eth_getBlockByNumber", &r, tag, false); err != nil {
		return BaseHead{}, err
	}
	n, err1 := parseQty(r.Number)
	t, err2 := parseQty(r.Timestamp)
	if err1 != nil || err2 != nil {
		return BaseHead{}, errors.New("bad block from the Base RPC server")
	}
	h := BaseHead{Number: n.Uint64(), Time: t.Int64(), BaseFee: new(big.Int)}
	if r.BaseFee != "" {
		if f, err := parseQty(r.BaseFee); err == nil {
			h.BaseFee = f
		}
	}
	return h, nil
}

func (b *BaseRPC) Balance(a EVMAddress) (*big.Int, error) {
	return b.qty("eth_getBalance", a.String(), "latest")
}

// Nonce is the next nonce, counting pending transactions ("pending") or
// only mined ones ("latest").
func (b *BaseRPC) Nonce(a EVMAddress, tag string) (uint64, error) {
	v, err := b.qty("eth_getTransactionCount", a.String(), tag)
	if err != nil {
		return 0, err
	}
	return v.Uint64(), nil
}

// Call runs a read-only contract call at the latest block.
func (b *BaseRPC) Call(from, to EVMAddress, data []byte) ([]byte, error) {
	var s string
	msg := map[string]any{"to": to.String(), "data": "0x" + hex.EncodeToString(data)}
	if !from.IsZero() {
		msg["from"] = from.String()
	}
	if err := b.call("eth_call", &s, msg, "latest"); err != nil {
		return nil, err
	}
	return hex.DecodeString(strings.TrimPrefix(s, "0x"))
}

// EstimateGas simulates a transaction; a revert comes back as an error.
func (b *BaseRPC) EstimateGas(from, to EVMAddress, value *big.Int, data []byte) (uint64, error) {
	msg := map[string]any{"from": from.String(), "to": to.String(), "data": "0x" + hex.EncodeToString(data)}
	if value != nil && value.Sign() > 0 {
		msg["value"] = qty(value)
	}
	v, err := b.qty("eth_estimateGas", msg)
	if err != nil {
		return 0, err
	}
	return v.Uint64(), nil
}

// TipCap is the priority fee to offer: the node's suggestion, at least
// 0.001 gwei (Base's usual), at most 2 gwei.
func (b *BaseRPC) TipCap() *big.Int {
	floor, ceil := big.NewInt(1_000_000), big.NewInt(2_000_000_000)
	v, err := b.qty("eth_maxPriorityFeePerGas")
	if err != nil || v.Cmp(floor) < 0 {
		return floor
	}
	if v.Cmp(ceil) > 0 {
		return ceil
	}
	return v
}

// Send broadcasts a signed transaction; it returns its hash. "already
// known" and "nonce too low" are reported as errors the caller can tell
// apart (IsKnownTx, IsNonceUsed).
func (b *BaseRPC) Send(raw []byte) (string, error) {
	var h string
	err := b.call("eth_sendRawTransaction", &h, "0x"+hex.EncodeToString(raw))
	return h, err
}

// IsKnownTx: the node already has this exact transaction (geth: "already
// known"; reth / anvil: "transaction already imported"; Nethermind:
// "AlreadyKnown").
func IsKnownTx(err error) bool {
	var e *RPCError
	if !errors.As(err, &e) {
		return false
	}
	m := strings.ToLower(e.Message)
	return strings.Contains(m, "already known") || strings.Contains(m, "already imported") || strings.Contains(m, "known transaction") || strings.Contains(m, "alreadyknown")
}

// IsNonceUsed: the nonce is already used by a mined transaction.
func IsNonceUsed(err error) bool {
	var e *RPCError
	if !errors.As(err, &e) {
		return false
	}
	m := strings.ToLower(e.Message)
	return strings.Contains(m, "nonce too low") || strings.Contains(m, "oldnonce")
}

// BaseReceipt is a mined transaction's outcome.
type BaseReceipt struct {
	Found   bool
	Success bool
	Block   uint64
	GasUsed uint64
}

func (b *BaseRPC) Receipt(hash string) (BaseReceipt, error) {
	var r *struct {
		Status      string `json:"status"`
		BlockNumber string `json:"blockNumber"`
		GasUsed     string `json:"gasUsed"`
	}
	if err := b.call("eth_getTransactionReceipt", &r, hash); err != nil {
		return BaseReceipt{}, err
	}
	if r == nil || r.BlockNumber == "" {
		return BaseReceipt{}, nil
	}
	n, err := parseQty(r.BlockNumber)
	if err != nil {
		return BaseReceipt{}, err
	}
	g, _ := parseQty(r.GasUsed)
	rc := BaseReceipt{Found: true, Success: r.Status == "0x1", Block: n.Uint64()}
	if g != nil {
		rc.GasUsed = g.Uint64()
	}
	return rc, nil
}

// Code is the deployed code at an address (empty: no contract).
func (b *BaseRPC) Code(a EVMAddress) ([]byte, error) {
	var s string
	if err := b.call("eth_getCode", &s, a.String(), "latest"); err != nil {
		return nil, err
	}
	return hex.DecodeString(strings.TrimPrefix(s, "0x"))
}

// ---- ERC-20 -----------------------------------------------------------------------------------

func (b *BaseRPC) TokenBalance(token, who EVMAddress) (*big.Int, error) {
	r, err := b.Call(EVMAddress{}, token, ABICall("balanceOf(address)", who))
	if err != nil {
		return nil, err
	}
	w, err := ABIWords(r)
	if err != nil || len(w) < 1 {
		return nil, errors.New("bad token balance reply")
	}
	return WordUint(w[0]), nil
}

func (b *BaseRPC) Allowance(token, owner, spender EVMAddress) (*big.Int, error) {
	r, err := b.Call(EVMAddress{}, token, ABICall("allowance(address,address)", owner, spender))
	if err != nil {
		return nil, err
	}
	w, err := ABIWords(r)
	if err != nil || len(w) < 1 {
		return nil, errors.New("bad allowance reply")
	}
	return WordUint(w[0]), nil
}

// ---- the swap contract ------------------------------------------------------------------------

// Lock states (VyrionHTLC.State).
const (
	HTLCNone     = 0
	HTLCLocked   = 1
	HTLCClaimed  = 2
	HTLCRefunded = 3
)

// BaseLock is one lock in the contract.
type BaseLock struct {
	Sender, Receiver EVMAddress
	Token            EVMAddress // zero: ETH
	Amount           *big.Int
	Hash             [32]byte
	Expiry           uint64
	State            int
	Block            uint64 // block it was locked in
}

// BaseLockID is the contract's lockId(): keccak256(abi.encode(sender,
// receiver, token, amount, hash, expiry)).
func BaseLockID(sender, receiver, token EVMAddress, amount *big.Int, hash [32]byte, expiry uint64) [32]byte {
	return Keccak256(ABIEncode(sender, receiver, token, amount, hash, expiry))
}

// Calls the wallet sends to the contract.
func HTLCLockData(receiver, token EVMAddress, amount *big.Int, hash [32]byte, expiry uint64) []byte {
	return ABICall("lock(address,address,uint256,bytes32,uint64)", receiver, token, amount, hash, expiry)
}
func HTLCClaimData(id, secret [32]byte) []byte { return ABICall("claim(bytes32,bytes32)", id, secret) }
func HTLCRefundData(id [32]byte) []byte        { return ABICall("refund(bytes32)", id) }
func ERC20ApproveData(spender EVMAddress, amount *big.Int) []byte {
	return ABICall("approve(address,uint256)", spender, amount)
}
func ERC20TransferData(to EVMAddress, amount *big.Int) []byte {
	return ABICall("transfer(address,uint256)", to, amount)
}

// Lock reads a lock (State HTLCNone: no such lock).
func (b *BaseRPC) Lock(contract EVMAddress, id [32]byte) (BaseLock, error) {
	r, err := b.Call(EVMAddress{}, contract, ABICall("locks(bytes32)", id))
	if err != nil {
		return BaseLock{}, err
	}
	w, err := ABIWords(r)
	if err != nil || len(w) != 8 {
		return BaseLock{}, errors.New("bad reply from the swap contract (is the contract address right?)")
	}
	var l BaseLock
	var e [3]error
	l.Sender, e[0] = WordAddr(w[0])
	l.Receiver, e[1] = WordAddr(w[1])
	l.Token, e[2] = WordAddr(w[2])
	for _, x := range e {
		if x != nil {
			return BaseLock{}, x
		}
	}
	l.Amount = WordUint(w[3])
	l.Hash = w[4]
	l.Expiry = WordUint(w[5]).Uint64()
	l.State = int(WordUint(w[6]).Int64())
	l.Block = WordUint(w[7]).Uint64()
	return l, nil
}

// Secret reads the secret of a claimed lock (zero if not claimed).
func (b *BaseRPC) Secret(contract EVMAddress, id [32]byte) ([32]byte, error) {
	r, err := b.Call(EVMAddress{}, contract, ABICall("secrets(bytes32)", id))
	if err != nil {
		return [32]byte{}, err
	}
	w, err := ABIWords(r)
	if err != nil || len(w) != 1 {
		return [32]byte{}, errors.New("bad reply from the swap contract")
	}
	return w[0], nil
}

// FormatWei shows wei as ETH with up to 8 decimals ("0.00012345").
func FormatWei(w *big.Int) string {
	units := new(big.Int).Quo(w, big.NewInt(1e10))
	return Format(units.Int64())
}

func uitoa(v uint64) string { return strconv.FormatUint(v, 10) }

//go:embed htlc_contract.json
var htlcContractJSON []byte

// VerifyHTLCCode checks that code (from eth_getCode) is exactly the
// VyrionHTLC contract this wallet was built with, deployed for usdc: the
// compiled runtime code with the USDC address filled into its immutable.
// A wrong or swapped contract address is refused before any coins move.
func VerifyHTLCCode(code []byte, usdc EVMAddress) error {
	var c struct {
		Runtime string `json:"runtime"`
		Refs    []struct {
			Start, Length int
		} `json:"usdc_refs"`
	}
	if err := json.Unmarshal(htlcContractJSON, &c); err != nil {
		return err
	}
	want, err := hex.DecodeString(c.Runtime)
	if err != nil {
		return err
	}
	for _, r := range c.Refs {
		if r.Length != 32 || r.Start+32 > len(want) {
			return errors.New("bad contract record")
		}
		copy(want[r.Start+12:r.Start+32], usdc[:])
	}
	if len(code) == 0 {
		return errors.New("there is no contract at the Base swap contract address")
	}
	if !bytes.Equal(code, want) {
		return errors.New("the contract at the Base swap contract address is not the Vyrion swap contract")
	}
	return nil
}
