// Command fakexrpl is a simulated XRP Ledger for swap tests: a JSON-RPC
// server with the methods the wallet uses (server_info, ledger,
// account_info, account_objects, account_tx, tx, submit). It enforces what
// matters for swaps:
//
//   - signatures (the signing key must belong to the account),
//   - sequence numbers (each used once) and LastLedgerSequence expiry,
//   - fees (10 drops; an EscrowFinish with a fulfillment 360),
//   - reserves (1 XRP per account, 0.2 XRP per escrow) and activation,
//   - escrows: the destination must exist; a finish needs the right
//     fulfillment and must come before CancelAfter; a cancel only after it;
//     time is each ledger's close time.
//
// A ledger closes every -every. Test helpers: /faucet?addr=&amount= (XRP)
// and /balance/<addr>.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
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
}

type txRec struct {
	tx        *altcoin.XRPTx
	hash      string
	validated bool
	result    string
	ledger    uint32
}

type ledger struct {
	mu       sync.Mutex
	index    uint32
	close    int64 // unix
	accounts map[string]*account
	escrows  map[string]*escrow // owner:seq
	txs      map[string]*txRec
	queue    []*txRec
}

func addr(id [20]byte) string { return altcoin.XRPAddress(id) }

func (l *ledger) acct(a string) *account { return l.accounts[a] }

func (l *ledger) closeLedger() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.index++
	l.close = time.Now().Unix()
	q := l.queue
	l.queue = nil
	for _, r := range q {
		r.result = l.apply(r.tx, r.hash)
		r.validated, r.ledger = true, l.index
		log.Printf("ledger %d: %s %s -> %s", l.index, typeName(r.tx.Type), r.hash[:12], r.result)
	}
}

func typeName(t uint16) string {
	return map[uint16]string{0: "Payment", 1: "EscrowCreate", 2: "EscrowFinish", 4: "EscrowCancel"}[t]
}

func (l *ledger) note(a, hash string) {
	if x := l.accounts[a]; x != nil {
		x.history = append(x.history, hash)
	}
}

// apply runs a transaction whose sequence and fee were checked on submit.
// tec results use the sequence and the fee and change nothing else.
func (l *ledger) apply(t *altcoin.XRPTx, hash string) string {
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
		l.escrows[fmt.Sprintf("%s:%d", from, t.Sequence)] = &escrow{from, to, t.Amount, t.Condition, t.CancelAfter, t.FinishAfter, hash}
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

func (l *ledger) submit(blob string) (string, string) {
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

func (l *ledger) txJSON(r *txRec) map[string]any {
	t := r.tx
	m := map[string]any{"hash": r.hash, "TransactionType": typeName(t.Type), "Account": addr(t.Account), "Sequence": t.Sequence,
		"Fee": drops(t.Fee), "validated": r.validated, "meta": map[string]any{"TransactionResult": r.result}}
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

func (l *ledger) handle(method string, p map[string]any) (any, string) {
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
		var out []map[string]any
		for _, e := range l.escrows {
			if e.owner != who && e.dest != who {
				continue
			}
			o := map[string]any{"LedgerEntryType": "Escrow", "Account": e.owner, "Destination": e.dest, "Amount": drops(e.amount), "PreviousTxnID": e.prevTx}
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
		return map[string]any{"account_objects": out}, ""
	case "account_tx":
		a := l.acct(str("account"))
		if a == nil {
			return nil, "actNotFound"
		}
		var out []map[string]any
		for i := len(a.history) - 1; i >= 0; i-- {
			r := l.txs[a.history[i]]
			if r == nil || !r.validated {
				continue
			}
			j := l.txJSON(r)
			out = append(out, map[string]any{"tx": j, "meta": j["meta"], "validated": true})
		}
		return map[string]any{"transactions": out}, ""
	case "tx":
		r := l.txs[strings.ToUpper(str("transaction"))]
		if r == nil {
			return nil, "txnNotFound"
		}
		return l.txJSON(r), ""
	}
	return nil, "unknownCmd"
}

func main() {
	listen := flag.String("listen", "127.0.0.1:47110", "address")
	every := flag.Duration("every", time.Second, "ledger interval")
	flag.Parse()
	l := &ledger{index: 1000, close: time.Now().Unix(), accounts: map[string]*account{}, escrows: map[string]*escrow{}, txs: map[string]*txRec{}}
	go func() {
		for range time.Tick(*every) {
			l.closeLedger()
		}
	}()
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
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
			er, hash := l.submit(blob)
			if er != "tesSUCCESS" {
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
	http.HandleFunc("/faucet", func(w http.ResponseWriter, r *http.Request) {
		a := r.URL.Query().Get("addr")
		if _, err := altcoin.XRP.Test.DecodePKH(a); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		x, _ := strconv.ParseFloat(r.URL.Query().Get("amount"), 64)
		l.mu.Lock()
		acc := l.accounts[a]
		if acc == nil {
			acc = &account{seq: 1}
			l.accounts[a] = acc
		}
		acc.balance += int64(x * 1e6)
		l.mu.Unlock()
		fmt.Fprintln(w, "ok")
	})
	http.HandleFunc("/balance/", func(w http.ResponseWriter, r *http.Request) {
		a := strings.TrimPrefix(r.URL.Path, "/balance/")
		l.mu.Lock()
		var bal int64
		if acc := l.accounts[a]; acc != nil {
			bal = acc.balance
		}
		l.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"confirmed": altcoin.Format(bal * altcoin.UnitsPerDrop)})
	})
	log.Printf("fake XRP Ledger on %s, a ledger every %s", *listen, *every)
	log.Fatal(http.ListenAndServe(*listen, nil))
}
