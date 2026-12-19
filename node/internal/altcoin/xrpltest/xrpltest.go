// Package xrpltest is a simulated XRP Ledger for tests (go test and
// contrib/fakexrpl): a JSON-RPC handler with the methods the wallet uses
// (server_info, ledger, account_info, account_objects, account_tx, tx,
// submit), paging with markers like the real servers. It enforces what
// matters for swaps:
//
//   - signatures (the signing key must belong to the account),
//   - sequence numbers (each used once) and LastLedgerSequence expiry,
//   - fees (10 drops; an EscrowFinish with a fulfillment 360),
//   - reserves (1 XRP per account, 0.2 XRP per escrow) and activation,
//   - escrows: the destination must exist; a finish needs the right
//     fulfillment and must come before CancelAfter; a cancel only after it;
//     time is each ledger's close time.
package xrpltest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
)

const (
	reserveBase = 1_000_000 // drops
	reserveInc  = 200_000
	baseFee     = 10
)

type account struct {
	balance int64
	seq     uint32
	owners  int64
	history []string // tx hashes, oldest first
}

type escrow struct {
	owner, dest string
	amount      int64
	cond        []byte
	cancelAfter uint32
	finishAfter uint32
	prevTx      string
	destTag     *uint32
}

type txRec struct {
	tx        *altcoin.XRPTx
	hash      string
	validated bool
	result    string
	ledger    uint32
}

// Ledger is the simulated ledger.
type Ledger struct {
	mu       sync.Mutex
	index    uint32
	close    int64 // unix
	accounts map[string]*account
	escrows  map[string]*escrow // owner:seq
	txs      map[string]*txRec
	queue    []*txRec
	order    []string // every tx hash in applied order (for paging)
	Now      func() time.Time
	Log      bool
}

// New starts an empty ledger at index 1000 (time.Now as its clock).
func New() *Ledger {
	return &Ledger{index: 1000, close: time.Now().Unix(), accounts: map[string]*account{}, escrows: map[string]*escrow{}, txs: map[string]*txRec{}, Now: time.Now}
}

func addr(id [20]byte) string { return altcoin.XRPAddress(id) }

func (l *Ledger) acct(a string) *account { return l.accounts[a] }

// Close closes a ledger: queued transactions are applied in order.
func (l *Ledger) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.index++
	l.close = l.Now().Unix()
	q := l.queue
	l.queue = nil
	for _, r := range q {
		r.result = l.apply(r.tx, r.hash)
		r.validated, r.ledger = true, l.index
		l.order = append(l.order, r.hash)
		if l.Log {
			log.Printf("ledger %d: %s %s -> %s", l.index, typeName(r.tx.Type), r.hash[:12], r.result)
		}
	}
}

func typeName(t uint16) string {
	return map[uint16]string{0: "Payment", 1: "EscrowCreate", 2: "EscrowFinish", 4: "EscrowCancel"}[t]
}

func (l *Ledger) note(a, hash string) {
	if x := l.accounts[a]; x != nil {
		x.history = append(x.history, hash)
	}
}

// apply runs a transaction whose sequence and fee were checked on submit.
// tec results use the sequence and the fee and change nothing else.
func (l *Ledger) apply(t *altcoin.XRPTx, hash string) string {
	from := addr(t.Account)
	a := l.acct(from)
	if a == nil || a.seq != t.Sequence {
		return "tefPAST_SEQ"
	}
	if t.LastLedger != 0 && l.index > t.LastLedger {
		return "tefMAX_LEDGER"
	}
	a.seq++
	a.balance -= t.Fee
	l.note(from, hash)
	rt := uint32(l.close - altcoin.RippleEpoch)
	free := a.balance - reserveBase - reserveInc*a.owners
	switch t.Type {
	case altcoin.XRPPayment:
		to := addr(*t.Destination)
		d := l.acct(to)
		if d == nil && t.Amount < reserveBase {
			return "tecNO_DST_INSUF_XRP"
		}
		if t.Amount > free {
			return "tecUNFUNDED_PAYMENT"
		}
		if d == nil {
			d = &account{seq: 1}
			l.accounts[to] = d
		}
		a.balance -= t.Amount
		d.balance += t.Amount
		l.note(to, hash)
	case altcoin.XRPEscrowCreate:
		to := addr(*t.Destination)
		if l.acct(to) == nil {
			return "tecNO_DST"
		}
		if t.CancelAfter != 0 && t.CancelAfter <= rt {
			return "tecNO_PERMISSION"
		}
		if t.Amount+reserveInc > free {
			return "tecUNFUNDED"
		}
		a.balance -= t.Amount
		a.owners++
		l.escrows[fmt.Sprintf("%s:%d", from, t.Sequence)] = &escrow{from, to, t.Amount, t.Condition, t.CancelAfter, t.FinishAfter, hash, t.DestTag}
		l.note(to, hash)
	case altcoin.XRPEscrowFinish, altcoin.XRPEscrowCancel:
		key := fmt.Sprintf("%s:%d", addr(*t.Owner), *t.OfferSequence)
		e := l.escrows[key]
		if e == nil {
			return "tecNO_TARGET"
		}
		if t.Type == altcoin.XRPEscrowFinish {
			if e.cancelAfter != 0 && rt >= e.cancelAfter { // too late
				return "tecNO_PERMISSION"
			}
			if e.finishAfter != 0 && rt <= e.finishAfter {
				return "tecNO_PERMISSION"
			}
			if len(e.cond) > 0 {
				if len(t.Fulfillment) != 36 || hex.EncodeToString(t.Condition) != hex.EncodeToString(e.cond) {
					return "tecCRYPTOCONDITION_ERROR"
				}
				h := sha256.Sum256(t.Fulfillment[4:])
				if hex.EncodeToString(altcoin.PreimageCondition(h)) != hex.EncodeToString(e.cond) {
					return "tecCRYPTOCONDITION_ERROR"
				}
			}
			l.acct(e.dest).balance += e.amount
		} else {
			if e.cancelAfter == 0 || rt <= e.cancelAfter { // too early
				return "tecNO_PERMISSION"
			}
			l.acct(e.owner).balance += e.amount
		}
		l.acct(e.owner).owners--
		delete(l.escrows, key)
		if e.owner != from {
			l.note(e.owner, hash)
		}
		if e.dest != from && e.dest != e.owner {
			l.note(e.dest, hash)
		}
	default:
		return "temUNKNOWN"
	}
	return "tesSUCCESS"
}

// Submit checks and queues a signed blob (applied at the next Close).
func (l *Ledger) Submit(blob string) (string, string) {
	b, err := hex.DecodeString(blob)
	if err != nil {
		return "temMALFORMED", ""
	}
	t, err := altcoin.ParseXRPTx(b)
	if err != nil {
		return "temMALFORMED", ""
	}
	if err := t.VerifySignature(); err != nil {
		return "temBAD_SIGNATURE", ""
	}
	hash := t.ID()
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.txs[hash]; ok {
		return "tefALREADY", hash
	}
	a := l.acct(addr(t.Account))
	if a == nil {
		return "terNO_ACCOUNT", hash
	}
	switch {
	case t.Sequence < a.seq:
		return "tefPAST_SEQ", hash
	case t.Sequence > a.seq:
		return "terPRE_SEQ", hash
	case t.LastLedger != 0 && t.LastLedger <= l.index:
		return "tefMAX_LEDGER", hash
	}
	min := int64(baseFee)
	if t.Type == altcoin.XRPEscrowFinish && len(t.Fulfillment) > 0 {
		min = altcoin.EscrowFinishFee(baseFee)
	}
	if t.Fee < min {
		return "telINSUF_FEE_P", hash
	}
	for _, q := range l.queue { // one per sequence in the open ledger
		if q.tx.Account == t.Account && q.tx.Sequence == t.Sequence {
			return "tefPAST_SEQ", hash
		}
	}
	r := &txRec{tx: t, hash: hash}
	l.txs[hash] = r
	l.queue = append(l.queue, r)
	return "tesSUCCESS", hash
}

func drops(v int64) string { return strconv.FormatInt(v, 10) }

func (l *Ledger) txJSON(r *txRec) map[string]any {
	t := r.tx
	m := map[string]any{"hash": r.hash, "TransactionType": typeName(t.Type), "Account": addr(t.Account), "Sequence": t.Sequence,
		"Fee": drops(t.Fee), "validated": r.validated, "meta": map[string]any{"TransactionResult": r.result}, "ledger_index": r.ledger}
	if t.Owner != nil {
		m["Owner"] = addr(*t.Owner)
	}
	if t.OfferSequence != nil {
		m["OfferSequence"] = *t.OfferSequence
	}
	if len(t.Fulfillment) > 0 {
		m["Fulfillment"] = strings.ToUpper(hex.EncodeToString(t.Fulfillment))
	}
	if !r.validated {
		m["meta"] = map[string]any{}
	}
	return m
}

func (l *Ledger) handle(method string, p map[string]any) (any, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	str := func(k string) string { s, _ := p[k].(string); return s }
	switch method {
	case "server_info":
		return map[string]any{"info": map[string]any{"load_factor": 1, "validated_ledger": map[string]any{
			"seq": l.index, "base_fee_xrp": 0.00001, "reserve_base_xrp": 1, "reserve_inc_xrp": 0.2}}}, ""
	case "ledger":
		return map[string]any{"ledger_index": l.index, "ledger": map[string]any{"close_time": l.close - altcoin.RippleEpoch}}, ""
	case "account_info":
		a := l.acct(str("account"))
		if a == nil {
			return nil, "actNotFound"
		}
		return map[string]any{"account_data": map[string]any{"Balance": drops(a.balance), "Sequence": a.seq, "OwnerCount": a.owners}}, ""
	case "account_objects":
		who := str("account")
		if l.acct(who) == nil {
			return nil, "actNotFound"
		}
		var keys []string
		for k := range l.escrows {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		start, limit := pageArgs(p, 400)
		var out []map[string]any
		var next any
		n := 0
		for _, k := range keys {
			e := l.escrows[k]
			if e.owner != who && e.dest != who {
				continue
			}
			n++
			if n <= start {
				continue
			}
			if len(out) == limit {
				next = strconv.Itoa(n - 1)
				break
			}
			o := map[string]any{"LedgerEntryType": "Escrow", "Account": e.owner, "Destination": e.dest, "Amount": drops(e.amount), "PreviousTxnID": e.prevTx}
			if e.destTag != nil {
				o["DestinationTag"] = *e.destTag
			}
			if len(e.cond) > 0 {
				o["Condition"] = strings.ToUpper(hex.EncodeToString(e.cond))
			}
			if e.cancelAfter != 0 {
				o["CancelAfter"] = e.cancelAfter
			}
			if e.finishAfter != 0 {
				o["FinishAfter"] = e.finishAfter
			}
			out = append(out, o)
		}
		res := map[string]any{"account_objects": out}
		if next != nil {
			res["marker"] = next
		}
		return res, ""
	case "account_tx":
		a := l.acct(str("account"))
		if a == nil {
			return nil, "actNotFound"
		}
		min := int64(-1)
		if v, ok := p["ledger_index_min"].(float64); ok {
			min = int64(v)
		}
		fwd, _ := p["forward"].(bool)
		var list []*txRec
		for _, h := range a.history {
			r := l.txs[h]
			if r == nil || !r.validated || (min >= 0 && int64(r.ledger) < min) {
				continue
			}
			list = append(list, r)
		}
		if !fwd {
			for i, j := 0, len(list)-1; i < j; i, j = i+1, j-1 {
				list[i], list[j] = list[j], list[i]
			}
		}
		start, limit := pageArgs(p, 200)
		var out []map[string]any
		res := map[string]any{}
		for i := start; i < len(list); i++ {
			if len(out) == limit {
				res["marker"] = strconv.Itoa(i)
				break
			}
			j := l.txJSON(list[i])
			out = append(out, map[string]any{"tx": j, "meta": j["meta"], "validated": true})
		}
		res["transactions"] = out
		return res, ""
	case "tx":
		r := l.txs[strings.ToUpper(str("transaction"))]
		if r == nil {
			return nil, "txnNotFound"
		}
		return l.txJSON(r), ""
	}
	return nil, "unknownCmd"
}

// pageArgs reads limit and marker (here: the index to continue from).
func pageArgs(p map[string]any, max int) (start, limit int) {
	limit = max
	if v, ok := p["limit"].(float64); ok && int(v) > 0 && int(v) < max {
		limit = int(v)
	}
	if m, ok := p["marker"].(string); ok {
		start, _ = strconv.Atoi(m)
	}
	return
}

// Handler is the JSON-RPC endpoint (POST /) plus test helpers:
// /faucet?addr=&amount= (XRP) and /balance/<addr>.
func (l *Ledger) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string           `json:"method"`
			Params []map[string]any `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", 400)
			return
		}
		p := map[string]any{}
		if len(req.Params) > 0 {
			p = req.Params[0]
		}
		var res any
		var code string
		if req.Method == "submit" {
			blob, _ := p["tx_blob"].(string)
			er, hash := l.Submit(blob)
			if er != "tesSUCCESS" && l.Log {
				log.Printf("submit refused: %s", er)
			}
			res = map[string]any{"engine_result": er, "tx_json": map[string]any{"hash": hash}}
		} else {
			res, code = l.handle(req.Method, p)
		}
		w.Header().Set("Content-Type", "application/json")
		if code != "" {
			json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"status": "error", "error": code}})
			return
		}
		b, _ := json.Marshal(res)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		if m == nil {
			m = map[string]any{}
		}
		m["status"] = "success"
		json.NewEncoder(w).Encode(map[string]any{"result": m})
	})
	mux.HandleFunc("/faucet", func(w http.ResponseWriter, r *http.Request) {
		x, _ := strconv.ParseFloat(r.URL.Query().Get("amount"), 64)
		if err := l.Fund(r.URL.Query().Get("addr"), int64(x*1e6)); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/balance/", func(w http.ResponseWriter, r *http.Request) {
		bal := l.Balance(strings.TrimPrefix(r.URL.Path, "/balance/"))
		json.NewEncoder(w).Encode(map[string]any{"confirmed": altcoin.Format(bal * altcoin.UnitsPerDrop)})
	})
	return mux
}

// Fund adds drops to an account, creating it.
func (l *Ledger) Fund(a string, drops int64) error {
	if _, err := altcoin.XRP.Test.DecodePKH(a); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	acc := l.accounts[a]
	if acc == nil {
		acc = &account{seq: 1}
		l.accounts[a] = acc
	}
	acc.balance += drops
	return nil
}

// Balance of an account in drops (0 if it does not exist).
func (l *Ledger) Balance(a string) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if acc := l.accounts[a]; acc != nil {
		return acc.balance
	}
	return 0
}

// Escrows counts the escrows held.
func (l *Ledger) Escrows() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.escrows)
}

// Result of a transaction ("" if unknown or not yet validated).
func (l *Ledger) Result(hash string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.txs[strings.ToUpper(hash)]; r != nil && r.validated {
		return r.result
	}
	return ""
}
