// Package xlmtest is a small simulated Stellar network with a Horizon-like
// HTTP API, for the swap tests and contrib/fakehorizon. It applies the
// operations a swap uses with stellar-core's rules for them: sequence
// numbers, time bounds, fees, minimum balances, signer weights and
// thresholds (ed25519, hashX and pre-authorized transaction signers, which
// are removed once used), and AccountMerge's checks. It is not
// stellar-core; the encoding is checked against the Stellar SDK elsewhere.
package xlmtest

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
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

type signer struct {
	typ    int32
	key    [32]byte
	weight uint32
}

type account struct {
	id         [32]byte
	seq        int64
	balance    int64
	master     uint32
	low, med   uint32
	high       uint32
	signers    []signer
	subentries int64
}

func (a *account) clone() *account {
	c := *a
	c.signers = append([]signer(nil), a.signers...)
	return &c
}

type txRec struct {
	hash       string
	ledger     uint32
	successful bool
	env        string
	sigs       [][]byte
	created    time.Time
	token      int
}

// Ledger is the simulated network. Lock-free use is not safe: use the
// methods, which lock.
type Ledger struct {
	mu          sync.Mutex
	Passphrase  string
	Seq         uint32 // last closed ledger
	CloseTime   time.Time
	BaseFee     int64
	BaseReserve int64
	Now         func() time.Time
	Log         bool
	accounts    map[[32]byte]*account
	txs         map[string]*txRec
	order       []*txRec
	byAcct      map[[32]byte][]*txRec
}

func New() *Ledger {
	l := &Ledger{Passphrase: altcoin.XLMTestPassphrase, Seq: 1000, BaseFee: 100, BaseReserve: 5_000_000, Now: time.Now,
		accounts: map[[32]byte]*account{}, txs: map[string]*txRec{}, byAcct: map[[32]byte][]*txRec{}}
	l.CloseTime = l.Now()
	return l
}

// Close closes a ledger (the next transactions go into the one after).
func (l *Ledger) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.Seq++
	l.CloseTime = l.Now()
}

// Fund creates or tops up an account (like friendbot).
func (l *Ledger) Fund(addr string, stroops int64) error {
	k, err := altcoin.DecodeXLMAddress(addr)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if a := l.accounts[k]; a != nil {
		a.balance += stroops
		return nil
	}
	l.accounts[k] = &account{id: k, seq: int64(l.Seq+1) << 32, balance: stroops, master: 1}
	return nil
}

func (l *Ledger) Balance(addr string) int64 {
	k, _ := altcoin.DecodeXLMAddress(addr)
	l.mu.Lock()
	defer l.mu.Unlock()
	if a := l.accounts[k]; a != nil {
		return a.balance
	}
	return -1
}

func (l *Ledger) Exists(addr string) bool { return l.Balance(addr) >= 0 }

// Result is a transaction's outcome: "success", "failed" or "".
func (l *Ledger) Result(hash string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.txs[hash]
	switch {
	case t == nil:
		return ""
	case t.successful:
		return "success"
	}
	return "failed"
}

func (l *Ledger) minBalance(a *account) int64 { return (2 + a.subentries) * l.BaseReserve }

// weight of the signatures that satisfy acct (nil: an account that does
// not exist yet, which only its own key can sign for); marks used ones.
func (l *Ledger) weight(acct *account, id [32]byte, h [32]byte, sigs []altcoin.XLMSig, used []bool, usedPre *[]signer) uint32 {
	var cands []signer
	if acct == nil {
		cands = []signer{{altcoin.XLMSignerEd25519, id, 1}}
	} else {
		if acct.master > 0 {
			cands = append(cands, signer{altcoin.XLMSignerEd25519, id, acct.master})
		}
		cands = append(cands, acct.signers...)
	}
	var w uint32
	for _, s := range cands {
		switch s.typ {
		case altcoin.XLMSignerPreAuth:
			if s.key == h {
				w += s.weight
				*usedPre = append(*usedPre, s)
			}
		case altcoin.XLMSignerHashX:
			for i, sg := range sigs {
				if sg.Hint == [4]byte(s.key[28:]) && sha256.Sum256(sg.Sig) == s.key {
					w += s.weight
					used[i] = true
					break
				}
			}
		case altcoin.XLMSignerEd25519:
			for i, sg := range sigs {
				if sg.Hint == [4]byte(s.key[28:]) && len(sg.Sig) == 64 && ed25519.Verify(s.key[:], h[:], sg.Sig) {
					w += s.weight
					used[i] = true
					break
				}
			}
		}
	}
	return w
}

func threshold(a *account, level int) uint32 {
	if a == nil {
		return 0
	}
	return [3]uint32{a.low, a.med, a.high}[level]
}

// opLevel: 0 low, 1 medium, 2 high (stellar-core's thresholds per operation).
func opLevel(op *altcoin.XLMOp) int {
	switch op.Type {
	case altcoin.XLMBumpSequence:
		return 0
	case altcoin.XLMAccountMerge:
		return 2
	case altcoin.XLMSetOptions:
		if op.MasterWeight != nil || op.Low != nil || op.Med != nil || op.High != nil || op.Signer != nil {
			return 2
		}
	}
	return 1
}

// Submit applies a base64 envelope; it returns the Horizon result: "" when
// applied successfully, else a code like "tx_bad_seq" or
// "tx_failed: op_underfunded".
func (l *Ledger) Submit(envB64 string) (hash string, code string) {
	b, err := base64.StdEncoding.DecodeString(envB64)
	if err != nil {
		return "", "tx_malformed"
	}
	tx, err := altcoin.ParseXLMEnvelope(b)
	if err != nil {
		return "", "tx_malformed"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	h := tx.Hash(l.Passphrase)
	hash = hex.EncodeToString(h[:])
	if l.txs[hash] != nil {
		return hash, "tx_bad_seq" // already applied (its sequence is used)
	}
	now := l.Now()
	src := l.accounts[tx.Source]
	switch {
	case src == nil:
		return hash, "tx_no_source_account"
	case len(tx.Ops) == 0:
		return hash, "tx_missing_operation"
	case tx.MinTime != 0 && uint64(now.Unix()) < tx.MinTime:
		return hash, "tx_too_early"
	case tx.MaxTime != 0 && uint64(now.Unix()) > tx.MaxTime:
		return hash, "tx_too_late"
	case int64(tx.Fee) < l.BaseFee*int64(len(tx.Ops)):
		return hash, "tx_insufficient_fee"
	case tx.Seq != src.seq+1:
		return hash, "tx_bad_seq"
	}
	charge := l.BaseFee * int64(len(tx.Ops))
	if src.balance-l.minBalance(src) < charge {
		return hash, "tx_insufficient_balance"
	}
	// signatures (checked before anything applies)
	used := make([]bool, len(tx.Sigs))
	var usedPre []signer
	if l.weight(src, tx.Source, h, tx.Sigs, used, &usedPre) < max(threshold(src, 0), 1) {
		return hash, "tx_bad_auth"
	}
	for i := range tx.Ops {
		op := &tx.Ops[i]
		id := tx.Source
		if op.Source != nil {
			id = *op.Source
		}
		a := l.accounts[id]
		need := max(threshold(a, opLevel(op)), 1)
		if l.weight(a, id, h, tx.Sigs, used, &usedPre) < need {
			return hash, "tx_failed: op_bad_auth"
		}
	}
	for _, u := range used {
		if !u {
			return hash, "tx_bad_auth_extra"
		}
	}
	// fee and sequence are taken even if an operation fails
	src.balance -= charge
	src.seq = tx.Seq
	ledger := l.Seq + 1
	work := map[[32]byte]*account{}
	get := func(k [32]byte) *account {
		if a, ok := work[k]; ok {
			return a
		}
		if a := l.accounts[k]; a != nil {
			work[k] = a.clone()
			return work[k]
		}
		return nil
	}
	touched := map[[32]byte]bool{tx.Source: true}
	opCode := ""
	for i := range tx.Ops {
		op := &tx.Ops[i]
		id := tx.Source
		if op.Source != nil {
			id = *op.Source
		}
		touched[id] = true
		if op.Type != altcoin.XLMBumpSequence && op.Type != altcoin.XLMSetOptions {
			touched[op.Dest] = true
		}
		a := get(id)
		if a == nil {
			opCode = "op_no_source_account"
			break
		}
		if opCode = l.apply(op, a, id, get, work, ledger); opCode != "" {
			break
		}
	}
	rec := &txRec{hash: hash, ledger: ledger, successful: opCode == "", env: envB64, created: now, token: len(l.order) + 1}
	for _, s := range tx.Sigs {
		rec.sigs = append(rec.sigs, s.Sig)
	}
	if opCode == "" {
		for k, a := range work {
			if a == nil {
				delete(l.accounts, k)
			} else {
				l.accounts[k] = a
			}
		}
	}
	// one-time (pre-authorized) signers are removed once used
	for _, a := range l.accounts {
		for _, p := range usedPre {
			for j := 0; j < len(a.signers); j++ {
				if a.signers[j].typ == altcoin.XLMSignerPreAuth && a.signers[j].key == p.key {
					a.signers = append(a.signers[:j], a.signers[j+1:]...)
					a.subentries--
					j--
				}
			}
		}
	}
	l.txs[hash] = rec
	l.order = append(l.order, rec)
	for k := range touched {
		l.byAcct[k] = append(l.byAcct[k], rec)
	}
	if l.Log {
		log.Printf("fakehorizon: tx %s… ledger %d: %s", hash[:12], ledger, map[bool]string{true: "success", false: "failed " + opCode}[rec.successful])
	}
	if opCode != "" {
		return hash, "tx_failed: " + opCode
	}
	return hash, ""
}

func (l *Ledger) apply(op *altcoin.XLMOp, a *account, id [32]byte, get func([32]byte) *account, work map[[32]byte]*account, ledger uint32) string {
	avail := func(x *account) int64 { return x.balance - l.minBalance(x) }
	switch op.Type {
	case altcoin.XLMCreateAccount:
		if get(op.Dest) != nil {
			return "op_already_exists"
		}
		if op.Amount < 2*l.BaseReserve {
			return "op_low_reserve"
		}
		if avail(a) < op.Amount {
			return "op_underfunded"
		}
		a.balance -= op.Amount
		work[op.Dest] = &account{id: op.Dest, seq: int64(ledger) << 32, balance: op.Amount, master: 1}
	case altcoin.XLMPayment:
		d := get(op.Dest)
		if d == nil {
			return "op_no_destination"
		}
		if op.Amount <= 0 {
			return "op_malformed"
		}
		if avail(a) < op.Amount {
			return "op_underfunded"
		}
		a.balance -= op.Amount
		d.balance += op.Amount
	case altcoin.XLMSetOptions:
		if op.MasterWeight != nil {
			a.master = *op.MasterWeight
		}
		if op.Low != nil {
			a.low = *op.Low
		}
		if op.Med != nil {
			a.med = *op.Med
		}
		if op.High != nil {
			a.high = *op.High
		}
		if s := op.Signer; s != nil {
			if s.Type == altcoin.XLMSignerEd25519 && s.Key == id {
				return "op_bad_signer"
			}
			found := false
			for j := range a.signers {
				if a.signers[j].typ == s.Type && a.signers[j].key == s.Key {
					found = true
					if s.Weight == 0 {
						a.signers = append(a.signers[:j], a.signers[j+1:]...)
						a.subentries--
					} else {
						a.signers[j].weight = s.Weight
					}
					break
				}
			}
			if !found && s.Weight > 0 {
				if len(a.signers) >= 20 {
					return "op_too_many_signers"
				}
				a.signers = append(a.signers, signer{s.Type, s.Key, s.Weight})
				a.subentries++
				if a.balance < l.minBalance(a) {
					return "op_low_reserve"
				}
			}
		}
	case altcoin.XLMAccountMerge:
		if op.Dest == id {
			return "op_malformed"
		}
		d := get(op.Dest)
		if d == nil {
			return "op_no_account"
		}
		if a.subentries != int64(len(a.signers)) {
			return "op_has_sub_entries"
		}
		if a.seq >= int64(ledger)<<32 {
			return "op_seqnum_too_far"
		}
		d.balance += a.balance
		work[id] = nil
	case altcoin.XLMBumpSequence:
		if op.BumpTo < 0 {
			return "op_bad_seq"
		}
		if op.BumpTo > a.seq {
			a.seq = op.BumpTo
		}
	default:
		return "op_not_supported"
	}
	return ""
}

// ---- Horizon API ------------------------------------------------------------------

func (l *Ledger) accountJSON(a *account) map[string]any {
	addr := altcoin.XLMAddress(a.id)
	signers := []map[string]any{}
	for _, s := range a.signers {
		var key, typ string
		switch s.typ {
		case altcoin.XLMSignerEd25519:
			key, typ = altcoin.XLMAddress(s.key), "ed25519_public_key"
		case altcoin.XLMSignerHashX:
			key, typ = altcoin.XLMHashXKey(s.key), "sha256_hash"
		case altcoin.XLMSignerPreAuth:
			key, typ = altcoin.XLMPreAuthKey(s.key), "preauth_tx"
		}
		signers = append(signers, map[string]any{"key": key, "type": typ, "weight": s.weight})
	}
	sort.Slice(signers, func(i, j int) bool { return signers[i]["key"].(string) < signers[j]["key"].(string) })
	signers = append(signers, map[string]any{"key": addr, "type": "ed25519_public_key", "weight": a.master})
	return map[string]any{"id": addr, "account_id": addr, "paging_token": addr, "sequence": strconv.FormatInt(a.seq, 10),
		"subentry_count": a.subentries, "num_sponsoring": 0, "num_sponsored": 0,
		"thresholds": map[string]any{"low_threshold": a.low, "med_threshold": a.med, "high_threshold": a.high},
		"balances":   []map[string]any{{"asset_type": "native", "balance": altcoin.FormatXLMAmount(a.balance), "selling_liabilities": "0.0000000", "buying_liabilities": "0.0000000"}},
		"signers":    signers}
}

func txJSON(t *txRec) map[string]any {
	var sigs []string
	for _, s := range t.sigs {
		sigs = append(sigs, base64.StdEncoding.EncodeToString(s))
	}
	return map[string]any{"id": t.hash, "hash": t.hash, "ledger": t.ledger, "successful": t.successful, "envelope_xdr": t.env,
		"signatures": sigs, "paging_token": strconv.Itoa(t.token), "created_at": t.created.UTC().Format(time.RFC3339)}
}

func records(r []map[string]any) map[string]any {
	if r == nil {
		r = []map[string]any{}
	}
	return map[string]any{"_embedded": map[string]any{"records": r}}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func notFound(w http.ResponseWriter) {
	writeJSON(w, 404, map[string]any{"status": 404, "title": "Resource Missing"})
}

// Handler serves the Horizon subset the wallet uses, plus /friendbot.
func (l *Ledger) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimRight(r.URL.Path, "/")
		q := r.URL.Query()
		switch {
		case r.Method == "POST" && path == "/transactions":
			r.ParseForm()
			hash, code := l.Submit(r.PostForm.Get("tx"))
			if code == "" {
				l.mu.Lock()
				t := txJSON(l.txs[hash])
				l.mu.Unlock()
				writeJSON(w, 200, t)
				return
			}
			txc, opc, _ := strings.Cut(code, ": ")
			codes := map[string]any{"transaction": txc}
			if opc != "" {
				codes["operations"] = []string{opc}
			}
			writeJSON(w, 400, map[string]any{"status": 400, "title": "Transaction Failed", "extras": map[string]any{"result_codes": codes}})
		case path == "/ledgers":
			l.mu.Lock()
			rec := map[string]any{"sequence": l.Seq, "closed_at": l.CloseTime.UTC().Format(time.RFC3339),
				"base_fee_in_stroops": l.BaseFee, "base_reserve_in_stroops": l.BaseReserve}
			l.mu.Unlock()
			writeJSON(w, 200, records([]map[string]any{rec}))
		case path == "/fee_stats":
			writeJSON(w, 200, map[string]any{"last_ledger_base_fee": "100", "fee_charged": map[string]any{"p90": "100"}})
		case path == "/friendbot":
			if err := l.Fund(q.Get("addr"), 10_000*10_000_000); err != nil {
				writeJSON(w, 400, map[string]any{"detail": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"successful": true})
		case path == "/accounts" && q.Get("signer") != "":
			k, err := altcoin.DecodeXLMAddress(q.Get("signer"))
			if err != nil {
				writeJSON(w, 400, map[string]any{"detail": "bad signer"})
				return
			}
			cursor := q.Get("cursor")
			l.mu.Lock()
			var out []map[string]any
			var ids []string
			byID := map[string]*account{}
			for _, a := range l.accounts {
				has := a.id == k && a.master > 0
				for _, s := range a.signers {
					if s.typ == altcoin.XLMSignerEd25519 && s.key == k {
						has = true
					}
				}
				if has {
					id := altcoin.XLMAddress(a.id)
					ids = append(ids, id)
					byID[id] = a
				}
			}
			sort.Strings(ids)
			for _, id := range ids {
				if id > cursor && len(out) < 200 {
					out = append(out, l.accountJSON(byID[id]))
				}
			}
			l.mu.Unlock()
			writeJSON(w, 200, records(out))
		case strings.HasPrefix(path, "/accounts/") && strings.HasSuffix(path, "/transactions"):
			k, err := altcoin.DecodeXLMAddress(strings.TrimSuffix(strings.TrimPrefix(path, "/accounts/"), "/transactions"))
			if err != nil {
				notFound(w)
				return
			}
			cur, _ := strconv.Atoi(q.Get("cursor"))
			limit, _ := strconv.Atoi(q.Get("limit"))
			if limit <= 0 || limit > 200 {
				limit = 10
			}
			l.mu.Lock()
			var out []map[string]any
			for _, t := range l.byAcct[k] {
				if t.token > cur && len(out) < limit && (t.successful || q.Get("include_failed") == "true") {
					out = append(out, txJSON(t))
				}
			}
			l.mu.Unlock()
			writeJSON(w, 200, records(out))
		case strings.HasPrefix(path, "/accounts/"):
			k, err := altcoin.DecodeXLMAddress(strings.TrimPrefix(path, "/accounts/"))
			if err != nil {
				notFound(w)
				return
			}
			l.mu.Lock()
			a := l.accounts[k]
			var j map[string]any
			if a != nil {
				j = l.accountJSON(a)
			}
			l.mu.Unlock()
			if j == nil {
				notFound(w)
				return
			}
			writeJSON(w, 200, j)
		case strings.HasPrefix(path, "/transactions/"):
			l.mu.Lock()
			t := l.txs[strings.ToLower(strings.TrimPrefix(path, "/transactions/"))]
			var j map[string]any
			if t != nil {
				j = txJSON(t)
			}
			l.mu.Unlock()
			if j == nil {
				notFound(w)
				return
			}
			writeJSON(w, 200, j)
		default:
			notFound(w)
		}
	})
}

// String describes the ledger (debugging).
func (l *Ledger) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return fmt.Sprintf("ledger %d, %d accounts, %d transactions", l.Seq, len(l.accounts), len(l.order))
}
