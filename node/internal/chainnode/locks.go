package chainnode

// Hash locks (consensus 7, 0.22.0): RPCs and wallet view. The chain rules are
// in blockchain/hashlock.go; this file adds what keeps people out of trouble:
// secrets derived from the wallet seed (a backup recovers them), refusing a
// claim too close to expiry (the secret would be public while the creator
// can already refund), a wallet value cap, and honest, value-scaled advice on
// how many confirmations to wait for.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/rpc"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

// DefaultLockMaxAmount is the wallet's cap on one hash lock unless
// lockmaxamount is set or allow_large is passed.
const DefaultLockMaxAmount = 1_000 * blockchain.Coin

// claimSafety: the wallet refuses a claim with less than this left before
// expiry (unless forced). Once broadcast the secret is public; if the claim
// is mined too late the creator refunds here AND can use the secret elsewhere.
const (
	claimSafetyBlocks = 10
	claimSafetySecs   = 15 * 60
)

// RecommendedConfirmations is how many blocks to wait on a lock (or any
// payment) of this size before acting on it, e.g. before releasing coins on
// another chain. Vyrion is a young proof-of-work chain with modest hash
// power: the more value depends on a block, the deeper it should be.
func RecommendedConfirmations(amount uint64) uint64 {
	switch {
	case amount <= 100*blockchain.Coin:
		return 30
	case amount <= 1_000*blockchain.Coin:
		return 120
	case amount <= 10_000*blockchain.Coin:
		return 360
	}
	return 1_440
}

func confAdvice(amount uint64) string {
	n := RecommendedConfirmations(amount)
	s := fmt.Sprintf("Wait for %d confirmations (about %s at one block a minute) before acting on this lock, for example before locking or releasing coins on another chain.", n, approxDuration(int64(n)*60))
	if amount > 10_000*blockchain.Coin {
		s += " This is a large amount for a young chain: someone with enough hash power could rewrite recent blocks. Consider splitting it into smaller trades."
	}
	return s
}

func approxDuration(secs int64) string {
	switch {
	case secs < 0:
		return "0 min"
	case secs < 3600:
		return fmt.Sprintf("%d min", (secs+59)/60)
	case secs < 48*3600:
		return fmt.Sprintf("%.1f hours", float64(secs)/3600)
	}
	return fmt.Sprintf("%.1f days", float64(secs)/86400)
}

// lockPayee is the address a claim or refund pays and how much (the lock's
// amount less the transaction's fee), from the lock in the chain state.
func (s *Service) lockPayee(t *blockchain.Tx) (blockchain.AddrHash, uint64, bool) {
	if t.Kind != blockchain.TxLock || t.Lock.Op == blockchain.LockCreate {
		return blockchain.AddrHash{}, 0, false
	}
	l, ok, _, _ := s.Chain.Lock(t.Lock.ID)
	if !ok || t.Fee >= l.Amount {
		return blockchain.AddrHash{}, 0, false
	}
	if t.Lock.Op == blockchain.LockClaim {
		return l.Claim, l.Amount - t.Fee, true
	}
	return l.Refund, l.Amount - t.Fee, true
}

var lockOpNames = map[byte]string{blockchain.LockCreate: "create", blockchain.LockClaim: "claim", blockchain.LockRefund: "refund"}

// lockTxView fills a hash lock transaction's view.
func (s *Service) lockTxView(v *TxView, t *blockchain.Tx) {
	v.Kind, v.From = "hashlock", s.addr(t.From())
	v.LockOp = lockOpNames[t.Lock.Op]
	switch t.Lock.Op {
	case blockchain.LockCreate:
		v.LockID = t.ID().String()
		// Not "to": nothing is paid to the claim address until a claim, and
		// deposit scanners that credit "to" must not credit a lock.
		v.To, v.ClaimTo = "", s.addr(t.To)
		v.LockHash = hex.EncodeToString(t.Lock.Hash[:])
		v.RefundTo = s.addr(t.Lock.Refund)
		v.ExpiryHeight, v.ExpiryTime = t.Lock.ExpiryHeight, t.Lock.ExpiryTime
	default:
		v.LockID = t.Lock.ID.String()
		v.To, v.Amount, v.AmountUnits = "", FormatAmount(0), 0
		if to, paid, ok := s.lockPayee(t); ok {
			v.To, v.Amount, v.AmountUnits = s.addr(to), FormatAmount(paid), paid
		}
		if t.Lock.Op == blockchain.LockClaim {
			v.LockSecret = hex.EncodeToString(t.Lock.Secret[:])
		}
	}
}

// lockView describes lock id for getlock / listlocks / the explorer.
func (s *Service) lockView(id blockchain.Hash) (map[string]any, error) {
	l, ok, tip, mtp := s.Chain.Lock(id)
	if !ok {
		if t := s.Mempool.Get(id); t != nil && t.Kind == blockchain.TxLock && t.Lock.Op == blockchain.LockCreate {
			return map[string]any{"lock_id": id.String(), "status": "pending", "confirmations": 0,
				"amount": FormatAmount(t.Amount), "amount_units": t.Amount,
				"claim_address": s.addr(t.To), "refund_address": s.addr(t.Lock.Refund), "owner": s.addr(t.From()),
				"hash": hex.EncodeToString(t.Lock.Hash[:]), "expiry_height": t.Lock.ExpiryHeight, "expiry_time": t.Lock.ExpiryTime,
				"expiry_time_utc":           time.Unix(int64(t.Lock.ExpiryTime), 0).UTC().Format(time.RFC3339),
				"recommended_confirmations": RecommendedConfirmations(t.Amount), "confirmed_enough": false,
				"advice": "Not in a block yet. " + confAdvice(t.Amount)}, nil
		}
		return nil, errors.New("no such hash lock (the lock id is the txid of the transaction that created it)")
	}
	next := tip + 1
	expired := blockchain.LockExpired(l.ExpiryHeight, l.ExpiryTime, next, mtp)
	confs := tip - l.Height + 1
	status := map[byte]string{blockchain.LockActive: "active", blockchain.LockClaimed: "claimed", blockchain.LockRefunded: "refunded"}[l.Status]
	if l.Status == blockchain.LockActive && expired {
		status = "expired"
	}
	blocksLeft := int64(l.ExpiryHeight) - int64(next)
	secsLeft := int64(l.ExpiryTime) - mtp
	v := map[string]any{"lock_id": id.String(), "status": status, "amount": FormatAmount(l.Amount), "amount_units": l.Amount,
		"owner": s.addr(l.Owner), "claim_address": s.addr(l.Claim), "refund_address": s.addr(l.Refund),
		"hash": hex.EncodeToString(l.Hash[:]), "created_height": l.Height, "confirmations": confs,
		"expiry_height": l.ExpiryHeight, "expiry_time": l.ExpiryTime,
		"expiry_time_utc": time.Unix(int64(l.ExpiryTime), 0).UTC().Format(time.RFC3339),
		"chain_height":    tip, "chain_median_time": mtp,
		"recommended_confirmations": RecommendedConfirmations(l.Amount),
		"confirmed_enough":          confs >= RecommendedConfirmations(l.Amount),
		"claimable_now":             l.Status == blockchain.LockActive && !expired,
		"refundable_now":            l.Status == blockchain.LockActive && expired,
		"expiry_rule":               "The lock expires when BOTH the block height reaches expiry_height AND the chain's median time reaches expiry_time. Until then only a claim with the secret works; after that only a refund.",
	}
	if l.Status == blockchain.LockActive && !expired {
		v["blocks_left"], v["seconds_left"] = max(blocksLeft, 0), max(secsLeft, 0)
		var warn []string
		if blocksLeft < claimSafetyBlocks*3 || secsLeft < claimSafetySecs*3 {
			warn = append(warn, "Close to expiry: claim now or not at all. A claim that is not mined before expiry reveals the secret while the creator can still refund.")
		}
		if confs < RecommendedConfirmations(l.Amount) {
			warn = append(warn, fmt.Sprintf("Only %d of the %d recommended confirmations so far.", confs, RecommendedConfirmations(l.Amount)))
		}
		if len(warn) > 0 {
			v["warnings"] = warn
		}
	}
	v["advice"] = confAdvice(l.Amount)
	if l.Status != blockchain.LockActive {
		v["resolved_height"], v["resolved_tx"] = l.ResolvedAt, l.ResolvedTx.String()
		v["paid"], v["fee"] = FormatAmount(l.Amount-l.Fee), FormatAmount(l.Fee)
		if l.Status == blockchain.LockClaimed {
			v["secret"] = hex.EncodeToString(l.Secret[:])
		}
	}
	return v, nil
}

func hex32Param(p []json.RawMessage, i int, what string) ([32]byte, error) {
	var out [32]byte
	str, err := rpc.String(p, i, "", true)
	if err != nil {
		return out, rpc.ParamError{Msg: what + " required (64 hex characters)"}
	}
	b, err := hex.DecodeString(strings.TrimPrefix(strings.TrimSpace(str), "0x"))
	if err != nil || len(b) != 32 {
		return out, rpc.ParamError{Msg: what + " must be 64 hex characters (32 bytes)"}
	}
	copy(out[:], b)
	return out, nil
}

// poolMethods are the public mining pool RPCs (no IP addresses in them).
func (s *Service) poolMethods(add func(name, help string, fn func(p []json.RawMessage) (any, error))) {
	add("getpoolinfo", "getpoolinfo\nThe shared mining pool on this node (setting pool=1): Stratum URL, fee, payout rules, hash rate, miners, current round, blocks found, payouts and 24 h history.", func(p []json.RawMessage) (any, error) {
		if s.Pool == nil {
			return nil, errors.New("this node does not run a mining pool (setting pool=1)")
		}
		return s.Pool.Info(), nil
	})
	add("getpoolminer", "getpoolminer \"address\"\nOne miner in this node's pool: hash rate and workers, share of the current window, immature and payable balance, payouts.", func(p []json.RawMessage) (any, error) {
		if s.Pool == nil {
			return nil, errors.New("this node does not run a mining pool (setting pool=1)")
		}
		a, err := s.addrParam(p, 0)
		if err != nil {
			return nil, err
		}
		return s.Pool.Miner(a), nil
	})
}

// lockMethods are the public (no wallet) hash lock RPCs.
func (s *Service) lockMethods(add func(name, help string, fn func(p []json.RawMessage) (any, error))) {
	add("getlock", "getlock \"lock_id\"\nA hash lock: status (pending, active, expired, claimed, refunded), amount, claim and refund addresses, SHA-256 hash, expiry (height AND median time), confirmations and the confirmations recommended for its value; the secret once claimed. The lock id is the txid of the transaction that created it.", func(p []json.RawMessage) (any, error) {
		id, err := hashParam(p, 0)
		if err != nil {
			return nil, err
		}
		return s.lockView(id)
	})
}

// walletLockMethods are the wallet's hash lock RPCs.
func (s *Service) walletLockMethods(add func(name, help string, fn func(p []json.RawMessage) (any, error)), W func() *wallet.Wallet) {
	add("createsecret", "createsecret\nA new secret for a hash lock, and its SHA-256 hash (what goes into createlock or another chain's HTLC). It is derived from your wallet seed, so your wallet backup recovers it; claimlock finds it by itself. Keep it private until you claim: whoever knows it can claim locks made to its hash. Needs the wallet unlocked.", func(p []json.RawMessage) (any, error) {
		used := s.lockHashes()
		idx, secret, hash, err := W().NewLockSecret(func(h [32]byte) bool { return used[h] })
		if err != nil {
			return nil, err
		}
		return map[string]any{"index": idx, "secret": hex.EncodeToString(secret[:]), "hash": hex.EncodeToString(hash[:]),
			"note": "Share only the hash. The secret is recoverable from your wallet seed (claimlock finds it). Never reuse it for a second trade."}, nil
	})
	add("createlock", "createlock \"claim_address\" amount \"hash\" hours ( \"refund_address\" allow_large )\nLock amount VYRN so that claim_address can take it by revealing the secret whose SHA-256 is hash, until the lock expires `hours` from now; after that it can only be refunded to refund_address (default: your first address). Expiry is both a block height and a time, and needs both, so it can only come later than planned, never sooner. Paid from one address of this wallet. Locks above lockmaxamount (default 1,000 VYRN) need allow_large=true. Returns the lock id (its txid).", func(p []json.RawMessage) (any, error) {
		return s.createLock(W(), p)
	})
	add("claimlock", "claimlock \"lock_id\" ( \"secret\" force )\nClaim a hash lock with its secret (looked up in this wallet if not given). The coins go to the lock's claim address, minus the network fee, which is paid from the lock, so the signing address needs no balance. Refused with less than 10 blocks or 15 minutes left before expiry (the secret becomes public when you broadcast); force=true overrides.", func(p []json.RawMessage) (any, error) {
		return s.spendLock(W(), p, blockchain.LockClaim)
	})
	add("refundlock", "refundlock \"lock_id\"\nRefund an expired hash lock to its refund address (the fee comes from the lock). Anyone can send a refund; it always pays the refund address.", func(p []json.RawMessage) (any, error) {
		return s.spendLock(W(), p, blockchain.LockRefund)
	})
	add("listlocks", "listlocks ( \"address\" include_resolved )\nHash locks that involve this wallet (as creator, claim or refund address), or the given address. include_resolved (default true) also lists claimed and refunded locks.", func(p []json.RawMessage) (any, error) {
		addrs := map[blockchain.AddrHash]bool{}
		if len(p) > 0 && string(p[0]) != "null" && string(p[0]) != `""` {
			h, err := s.addrParam(p, 0)
			if err != nil {
				return nil, err
			}
			addrs[h] = true
		} else {
			for h := range W().Hashes() {
				addrs[h] = true
			}
		}
		resolved := boolParam(p, 1, true)
		var out []map[string]any
		for _, id := range s.Chain.LocksFor(addrs) {
			v, err := s.lockView(id)
			if err != nil {
				continue
			}
			if !resolved && (v["status"] == "claimed" || v["status"] == "refunded") {
				continue
			}
			out = append(out, v)
		}
		for _, t := range s.Mempool.All() { // not yet in a block
			if t.Kind == blockchain.TxLock && t.Lock.Op == blockchain.LockCreate && (addrs[t.From()] || addrs[t.To] || addrs[t.Lock.Refund]) {
				if v, err := s.lockView(t.ID()); err == nil {
					out = append(out, v)
				}
			}
		}
		sort.Slice(out, func(i, j int) bool {
			hi, _ := out[i]["created_height"].(uint64)
			hj, _ := out[j]["created_height"].(uint64)
			if hi != hj {
				return hi == 0 || (hj != 0 && hi > hj)
			}
			return out[i]["lock_id"].(string) < out[j]["lock_id"].(string)
		})
		if out == nil {
			out = []map[string]any{}
		}
		return out, nil
	})
}

// lockHashes are the hashes of all locks in the chain and mempool.
func (s *Service) lockHashes() map[[32]byte]bool {
	used := map[[32]byte]bool{}
	for _, id := range s.Chain.LocksFor(nil) {
		if l, ok, _, _ := s.Chain.Lock(id); ok {
			used[l.Hash] = true
		}
	}
	for _, t := range s.Mempool.All() {
		if t.Kind == blockchain.TxLock && t.Lock.Op == blockchain.LockCreate {
			used[t.Lock.Hash] = true
		}
	}
	return used
}

// signedLockFee signs t with k at the wallet fee rate (fee set, then re-signed).
func (s *Service) signedLockFee(t *blockchain.Tx, k blockchain.Key) {
	t.Sign(k)
	t.Fee = blockchain.FeeFor(t, s.WalletFeeRate())
	t.Sign(k)
}

func (s *Service) createLock(wal *wallet.Wallet, p []json.RawMessage) (any, error) {
	claim, err := s.addrParam(p, 0)
	if err != nil {
		return nil, err
	}
	amount, err := amountParam(p, 1)
	if err != nil {
		return nil, err
	}
	hash, err := hex32Param(p, 2, "hash")
	if err != nil {
		return nil, err
	}
	if hash == sha256.Sum256(nil) || hash == ([32]byte{}) {
		return nil, rpc.ParamError{Msg: "that hash is not of a real secret"}
	}
	var hours float64
	if len(p) < 4 || json.Unmarshal(p[3], &hours) != nil {
		var str string
		if len(p) < 4 || json.Unmarshal(p[3], &str) != nil {
			return nil, rpc.ParamError{Msg: "hours required (time until the lock can be refunded)"}
		}
		if _, err := fmt.Sscanf(strings.TrimSpace(str), "%g", &hours); err != nil {
			return nil, rpc.ParamError{Msg: "hours must be a number"}
		}
	}
	// Wallet bounds: twice the chain's minimum (time to be mined), a day short of its maximum.
	minSecs, maxSecs := 2*s.P.LockMinSecs, s.P.LockMaxSecs-24*3600
	secs := hours * 3600
	if math.IsNaN(secs) || secs < float64(minSecs) || secs > float64(maxSecs) {
		return nil, rpc.ParamError{Msg: fmt.Sprintf("hours must be from %g to %g", float64(minSecs)/3600, float64(maxSecs)/3600)}
	}
	refund, err := wal.ParseAddress(wal.DefaultAddress())
	if err != nil {
		return nil, err
	}
	if len(p) > 4 && string(p[4]) != "null" && string(p[4]) != `""` {
		if refund, err = s.addrParam(p, 4); err != nil {
			return nil, err
		}
	}
	if refund == claim {
		return nil, rpc.ParamError{Msg: "the claim and refund addresses are the same"}
	}
	limit := s.LockMaxAmount.Load()
	if limit == 0 {
		limit = DefaultLockMaxAmount
	}
	if amount > limit && !boolParam(p, 5, false) {
		return nil, fmt.Errorf("%s VYRN is above this wallet's hash lock limit of %s VYRN (setting lockmaxamount). Vyrion is a young chain: for large trades consider several smaller locks, and wait for the recommended confirmations. To go ahead anyway pass allow_large=true", FormatAmount(amount), FormatAmount(limit))
	}
	tip := s.Chain.Height()
	next := tip + 1
	if !s.P.LockActiveAt(next) {
		if s.P.LockHeight == 0 {
			return nil, errors.New("hash locks are not enabled on " + s.P.Name + "net")
		}
		return nil, fmt.Errorf("hash locks start at block %d (now %d)", s.P.LockHeight, tip)
	}
	// The secret behind a claimed lock is public: a new lock to it can be taken at once.
	for _, id := range s.Chain.LocksFor(nil) {
		if l, ok, _, _ := s.Chain.Lock(id); ok && l.Hash == hash && l.Status == blockchain.LockClaimed {
			return nil, errors.New("the secret for this hash was already revealed on chain (an earlier lock was claimed with it); use a new secret")
		}
	}
	mtp := s.Chain.TipMTP()
	expT := uint64(mtp) + uint64(secs)
	expH := next + (uint64(secs)+uint64(s.P.TargetSpacing)-1)/uint64(s.P.TargetSpacing)

	// One source address that covers amount + fee (no splitting: one lock).
	quantum := wal.QuantumHashes()
	type cand struct {
		h     blockchain.AddrHash
		avail uint64
	}
	var cands []cand
	for h := range wal.Hashes() {
		if !s.spendableFrom(quantum[h]) {
			continue
		}
		a := s.Chain.Account(h)
		av := a.Available() - min(a.Available(), s.Mempool.PendingOut(h))
		cands = append(cands, cand{h, av})
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].avail < cands[j].avail })
	var t *blockchain.Tx
	for _, c := range cands {
		k, err := wal.KeyFor(c.h)
		if err != nil {
			return nil, err
		}
		tx := &blockchain.Tx{Kind: blockchain.TxLock, Chain: s.P.Magic, To: claim, Amount: amount, Nonce: s.Mempool.NextNonce(c.h),
			Lock: blockchain.LockOp{Op: blockchain.LockCreate, Refund: refund, Hash: hash, ExpiryHeight: expH, ExpiryTime: expT}}
		s.signedLockFee(tx, k)
		if c.avail >= amount+tx.Fee {
			t = tx
			break
		}
	}
	if t == nil {
		b := s.walletBalanceOf(wal)
		return nil, fmt.Errorf("no single address in this wallet has %s VYRN plus the fee available (wallet spendable: %s VYRN). A lock is paid from one address: send the coins to one address first", FormatAmount(amount), FormatAmount(b.Spendable))
	}
	if err := s.SubmitTx(t); err != nil {
		return nil, err
	}
	_, mine := wal.Hashes()[claim]
	out := map[string]any{"lock_id": t.ID().String(), "txid": t.ID().String(), "amount": FormatAmount(amount), "fee": FormatAmount(t.Fee),
		"from": s.addr(t.From()), "claim_address": s.addr(claim), "refund_address": s.addr(refund), "hash": hex.EncodeToString(hash[:]),
		"expiry_height": expH, "expiry_time": expT, "expiry_time_utc": time.Unix(int64(expT), 0).UTC().Format(time.RFC3339),
		"recommended_confirmations": RecommendedConfirmations(amount),
		"note":                      "Refund with refundlock once BOTH the height and the time have passed. " + confAdvice(amount)}
	if mine {
		out["warning"] = "The claim address is in this wallet: make sure that is what you intended."
	}
	if _, _, ok, _ := wal.FindLockSecret(hash); ok {
		out["secret_in_wallet"] = true
	}
	return out, nil
}

func (s *Service) spendLock(wal *wallet.Wallet, p []json.RawMessage, op byte) (any, error) {
	id, err := hashParam(p, 0)
	if err != nil {
		return nil, err
	}
	l, ok, tip, mtp := s.Chain.Lock(id)
	if !ok {
		if s.Mempool.Get(id) != nil {
			return nil, errors.New("that lock is not in a block yet: wait for it to confirm")
		}
		return nil, errors.New("no such hash lock")
	}
	switch l.Status {
	case blockchain.LockClaimed:
		return nil, errors.New("the lock was already claimed (secret " + hex.EncodeToString(l.Secret[:]) + ")")
	case blockchain.LockRefunded:
		return nil, errors.New("the lock was already refunded")
	}
	next := tip + 1
	expired := blockchain.LockExpired(l.ExpiryHeight, l.ExpiryTime, next, mtp)
	lop := blockchain.LockOp{Op: op, ID: id}
	if op == blockchain.LockClaim {
		if expired {
			return nil, errors.New("the lock has expired: it can only be refunded now")
		}
		if len(p) > 1 && string(p[1]) != "null" && string(p[1]) != `""` {
			if lop.Secret, err = hex32Param(p, 1, "secret"); err != nil {
				return nil, err
			}
		} else {
			_, sec, found, err := wal.FindLockSecret(l.Hash)
			if err != nil {
				return nil, err
			}
			if !found {
				return nil, errors.New("the secret for this lock is not in this wallet: pass it as the second parameter")
			}
			lop.Secret = sec
		}
		if sha256.Sum256(lop.Secret[:]) != l.Hash {
			return nil, errors.New("wrong secret: its SHA-256 is not the lock's hash")
		}
		blocksLeft, secsLeft := int64(l.ExpiryHeight)-int64(next), int64(l.ExpiryTime)-mtp
		if (blocksLeft < claimSafetyBlocks && secsLeft < claimSafetySecs) && !boolParam(p, 2, false) {
			// Expiry needs both: it is close only when both are close.
			return nil, fmt.Errorf("only %d blocks and %s left before this lock can be refunded: if the claim is not mined in time the secret is public and the creator can refund. Pass force=true to claim anyway", max(blocksLeft, 0), approxDuration(max(secsLeft, 0)))
		}
	} else if !expired {
		return nil, fmt.Errorf("the lock can be refunded once block %d is reached and the chain's median time passes %s (now block %d, %s)",
			l.ExpiryHeight, time.Unix(int64(l.ExpiryTime), 0).UTC().Format(time.RFC3339), tip, time.Unix(mtp, 0).UTC().Format(time.RFC3339))
	}
	// Sign with the wallet's first (plain) address: the coins never go to it.
	signer, err := wal.ParseAddress(wal.DefaultAddress())
	if err != nil {
		return nil, err
	}
	k, err := wal.KeyFor(signer)
	if err != nil {
		return nil, err
	}
	t := &blockchain.Tx{Kind: blockchain.TxLock, Chain: s.P.Magic, Nonce: s.Mempool.NextNonce(signer), Lock: lop}
	s.signedLockFee(t, k)
	if t.Fee >= l.Amount {
		return nil, fmt.Errorf("the network fee (%s VYRN) is not less than the lock (%s VYRN)", FormatAmount(t.Fee), FormatAmount(l.Amount))
	}
	if err := s.SubmitTx(t); err != nil {
		return nil, err
	}
	to := l.Claim
	if op == blockchain.LockRefund {
		to = l.Refund
	}
	_, mine := wal.Hashes()[to]
	return map[string]any{"txid": t.ID().String(), "lock_id": id.String(), "paid_to": s.addr(to), "paid_to_this_wallet": mine,
		"amount": FormatAmount(l.Amount - t.Fee), "fee": FormatAmount(t.Fee)}, nil
}
