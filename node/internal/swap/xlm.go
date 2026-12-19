package swap

// The Stellar (XLM) side of a swap. Stellar has no escrow object, so a lock
// is an escrow account (altcoin/stellar.go):
//
//   - the funder creates account E holding the swap amount plus its
//     reserve; in the same transaction E's own key loses all power and gets
//     three signers: hashX(swap hash) and the receiver's key (weight 1
//     each, thresholds 2), and a pre-authorized refund (weight 2) that
//     merges E back to the funder from the deadline on;
//   - the receiver claims with the secret and its signature: the amount to
//     itself, the rest (E's reserve) back to the funder. That publishes the
//     secret on the ledger, where the funder's wallet reads it;
//   - after the deadline the refund is submitted (by the funder's wallet;
//     anyone could).
//
// E's sequence number after setup is chosen in advance, (ledger + margin)
// << 32, so the refund can be pre-authorized in the same transaction. The
// lock is valid only for a short time (xlmWindow), which keeps E's
// starting sequence below that. The receiver's wallet checks the escrow
// account in full (signers, weights, thresholds, no other entries, enough
// XLM, and that the refund is exactly the expected merge to the funder at
// the deadline) before treating it as the swap's lock.
//
// A signed transaction carries a sequence number that can be used once and
// a time after which it can no longer apply. One that expired unapplied is
// signed again; one that applied stays applied. Closed ledgers are final.

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
)

const (
	xlmWindow    = 60  // seconds (ledger time) a signed transaction stays valid
	xlmSeqMargin = 120 // ledgers between "now" and the escrow's sequence
	xlmMaxPages  = 50  // pages of history / signer lists to read
)

func (e *Engine) isXLM(s *Swap) bool { return e.alt(s).Chain.Stellar }

func (e *Engine) horizon(s *Swap) (*altcoin.Horizon, error) {
	a := e.alt(s)
	if a.Horizon == nil {
		return nil, fmt.Errorf("%s is not set up in this wallet", a.Chain.Name)
	}
	return a.Horizon, nil
}

// xlmKey is this wallet's Stellar key and address.
func xlmKey(a *Alt) (ed25519.PrivateKey, string, error) {
	k, err := a.Key()
	if err != nil {
		return nil, "", err
	}
	ek := k.Ed25519()
	return ek, altcoin.XLMAddress(altcoin.XLMPub(ek)), nil
}

// xlmParties: who funds the swap's escrow, who receives it, and the
// deadline (unix) from which the refund is valid.
func (e *Engine) xlmParties(s *Swap) (funder, receiver string, deadline int64) {
	if s.iLockDoge() {
		return s.MakerD, s.TakerD, s.initExpiry()
	}
	return s.TakerD, s.MakerD, s.respExpiry()
}

// xlmFunding: is this wallet the one that funds the escrow?
func (s *Swap) xlmFunding() bool { return (s.Role == "maker") == s.iLockDoge() }

// xlmEscrow is the swap's escrow description for account E with sequence seq.
func (e *Engine) xlmEscrow(s *Swap, esc [32]byte, seq int64) (*altcoin.XLMEscrow, error) {
	funder, receiver, deadline := e.xlmParties(s)
	f, err1 := altcoin.DecodeXLMAddress(funder)
	r, err2 := altcoin.DecodeXLMAddress(receiver)
	if err1 != nil || err2 != nil {
		return nil, errors.New("bad Stellar address in the swap")
	}
	return &altcoin.XLMEscrow{Funder: f, Receiver: r, Escrow: esc, Hash: s.hash(), Deadline: deadline, Seq: seq}, nil
}

// xlmMyEscrowKey: the escrow account key this wallet uses when it funds.
func (e *Engine) xlmMyEscrowKey(s *Swap) (ed25519.PrivateKey, error) {
	k, _, err := xlmKey(e.alt(s))
	if err != nil {
		return nil, err
	}
	return altcoin.XLMEscrowKey(k, s.hash(), s.T0), nil
}

// xlmCheckEscrow: is account acc exactly this swap's escrow, holding at
// least the amount (stroops) plus its minimum balance?
func (e *Engine) xlmCheckEscrow(s *Swap, acc altcoin.XLMAccount, baseReserve int64) error {
	ek, err := altcoin.DecodeXLMAddress(acc.ID)
	if err != nil {
		return err
	}
	es, err := e.xlmEscrow(s, ek, acc.Seq)
	if err != nil {
		return err
	}
	pass := e.alt(s).Net.Passphrase
	want := map[string]uint32{
		altcoin.XLMHashXKey(es.Hash):                    1,
		altcoin.XLMAddress(es.Receiver):                 1,
		altcoin.XLMPreAuthKey(es.RefundTx().Hash(pass)): 2,
	}
	seen := 0
	for _, sg := range acc.Signers {
		if sg.Key == acc.ID { // its own key (master), listed with weight 0 or not at all
			if sg.Weight != 0 {
				return errors.New("the escrow account's own key still has power")
			}
			continue
		}
		w, ok := want[sg.Key]
		if !ok || w != sg.Weight {
			if strings.HasPrefix(sg.Key, "T") {
				return errors.New("the escrow account's refund is not the expected one (wrong deadline or owner)")
			}
			return errors.New("the escrow account has other signers")
		}
		seen++
	}
	if seen != len(want) {
		return errors.New("the escrow account lacks a signer")
	}
	if acc.Low != 2 || acc.Med != 2 || acc.High != 2 {
		return errors.New("the escrow account's thresholds are not 2/2/2")
	}
	if acc.Subentries != 3 || acc.Sponsoring != 0 || acc.Sponsored != 0 || acc.Sponsor != "" || acc.Selling != 0 {
		return errors.New("the escrow account has other entries or sponsorships")
	}
	if need := s.Doge/altcoin.UnitsPerStroop + acc.MinBalance(baseReserve); acc.Balance < need {
		return fmt.Errorf("the escrow account holds %s XLM, less than the %s XLM the swap needs", altcoin.FormatXLMAmount(acc.Balance), altcoin.FormatXLMAmount(need))
	}
	return nil
}

// xlmFind finds the swap's escrow account: our own (derived) when we fund
// it, else among the accounts that list the receiver as a signer.
func (e *Engine) xlmFind(s *Swap) (altcoin.UTXO, bool, error) {
	h, err := e.horizon(s)
	if err != nil {
		return altcoin.UTXO{}, false, err
	}
	ld, err := h.Ledger()
	if err != nil {
		return altcoin.UTXO{}, false, err
	}
	var cands []altcoin.XLMAccount
	if s.xlmFunding() {
		ek, err := e.xlmMyEscrowKey(s)
		if err != nil {
			return altcoin.UTXO{}, false, err
		}
		acc, err := h.Account(altcoin.XLMAddress(altcoin.XLMPub(ek)))
		if err != nil {
			return altcoin.UTXO{}, false, err
		}
		if acc.Exists {
			cands = append(cands, acc)
		}
	} else {
		_, receiver, _ := e.xlmParties(s)
		all, err := h.AccountsWithSigner(receiver, xlmMaxPages)
		if err != nil {
			return altcoin.UTXO{}, false, err
		}
		hx := altcoin.XLMHashXKey(s.hash())
		for _, a := range all {
			if _, ok := a.Signer(hx); ok {
				cands = append(cands, a)
			}
		}
	}
	var lastErr error
	for _, a := range cands {
		if err := e.xlmCheckEscrow(s, a, ld.BaseReserve); err != nil {
			lastErr = err
			continue
		}
		return altcoin.UTXO{TxID: a.ID, Value: s.Doge, Confirmations: 1}, true, nil
	}
	if lastErr != nil && s.xlmFunding() {
		return altcoin.UTXO{}, false, fmt.Errorf("your Stellar escrow account is not as expected: %v", lastErr)
	}
	return altcoin.UTXO{}, false, nil
}

// xlmEscrowRef reads "E[:vout]".
func xlmEscrowRef(ref string) ([32]byte, string, error) {
	addr, _, _ := strings.Cut(ref, ":")
	k, err := altcoin.DecodeXLMAddress(addr)
	if err != nil {
		return k, "", errors.New("escrow account unknown")
	}
	return k, addr, nil
}

func xlmParse(raw string) (*altcoin.XLMTx, error) {
	b, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, err
	}
	return altcoin.ParseXLMEnvelope(b)
}

// xlmStale: has our stored transaction expired or failed without effect,
// so that it must be signed again? One that applied is never stale.
func (e *Engine) xlmStale(s *Swap, h *altcoin.Horizon, raw, id string) (bool, error) {
	if raw == "" {
		return true, nil
	}
	ti, err := h.Tx(id)
	if err != nil {
		return false, err
	}
	if ti.Found {
		if !ti.Successful { // it used the sequence and fee, but nothing else
			if s.XFail != "tx_failed" || s.XFailAt == 0 {
				s.XFail, s.XFailAt = "tx_failed", e.Now().Unix()
				e.event(s, "The Stellar network did not apply the transaction (an operation failed); trying again later.")
			}
			return true, nil
		}
		s.XFail, s.XFailAt = "", 0
		return false, nil
	}
	t, err := xlmParse(raw)
	if err != nil {
		return true, nil
	}
	if t.MaxTime == 0 {
		return false, nil // never expires (the refund)
	}
	ld, err := h.Ledger()
	if err != nil {
		return false, err
	}
	if uint64(ld.CloseTime) <= t.MaxTime {
		return false, nil // may still apply
	}
	// Expired: it applied (and is found) or never will.
	ti, err = h.Tx(id)
	if err != nil {
		return false, err
	}
	return !(ti.Found && ti.Successful), nil
}

// xlmSubmit sends a signed envelope. "success" and "pending" count as sent;
// tx_bad_seq may mean the same transaction already applied (xlmStale sorts
// that out from the ledger). Anything else is an error.
func xlmSubmit(h *altcoin.Horizon, raw string) error {
	res, err := h.Submit(raw)
	if err != nil {
		return err
	}
	switch res {
	case "success", "pending", "tx_bad_seq":
		return nil
	case "tx_too_early":
		return errors.New("the Stellar network does not accept this transaction yet (its time has not come)")
	}
	return fmt.Errorf("the Stellar network refused the transaction (%s)", res)
}

// xlmWaiting: after a failed transaction, wait before signing again.
func (e *Engine) xlmWaiting(s *Swap) error {
	if s.XFail == "" {
		return nil
	}
	wait := 3 * e.T.RefundGrace
	if left := s.XFailAt + int64(wait/time.Second) - e.Now().Unix(); left > 0 {
		return fmt.Errorf("the Stellar network did not apply the last transaction; trying again in %d min", (left+59)/60)
	}
	return nil
}

// xlmFund creates our escrow account (once; adopted if it already exists).
func (e *Engine) xlmFund(s *Swap) error {
	h, err := e.horizon(s)
	if err != nil {
		return err
	}
	stale, err := e.xlmStale(s, h, s.FundRaw, s.FundTx)
	if err != nil {
		return err
	}
	if !stale {
		return xlmSubmit(h, s.FundRaw)
	}
	if u, ok, err := e.xlmFind(s); err != nil {
		return err
	} else if ok {
		e.event(s, "Your Stellar escrow account %s already exists.", u.TxID)
		if s.FundTx == "" {
			s.FundTx = "adopted"
		}
		return nil
	}
	if err := e.xlmWaiting(s); err != nil {
		return err
	}
	a := e.alt(s)
	k, me, err := xlmKey(a)
	if err != nil {
		return err
	}
	ek, err := e.xlmMyEscrowKey(s)
	if err != nil {
		return err
	}
	esc := altcoin.XLMPub(ek)
	if acc, err := h.Account(altcoin.XLMAddress(esc)); err != nil {
		return err
	} else if acc.Exists {
		// created, but not as a swap escrow: never fund it (a funding
		// transaction would fail anyway, since the account exists)
		return errors.New("your Stellar escrow account exists but is not set up as expected; the swap cannot lock XLM")
	}
	ld, err := h.Ledger()
	if err != nil {
		return err
	}
	acc, err := h.Account(me)
	if err != nil {
		return err
	}
	if !acc.Exists {
		return errors.New("your Stellar address is not activated: it needs at least the network's minimum balance (1 XLM)")
	}
	fee := h.FeePerOp(ld.BaseFee)
	stroops := s.Doge / altcoin.UnitsPerStroop
	reserve := altcoin.XLMEscrowReserve(ld.BaseReserve)
	if need, free := stroops+reserve+5*fee, acc.Spendable(ld.BaseReserve); free < need {
		return fmt.Errorf("not enough XLM: %s free above your minimum balance, %s needed (the swap, %s held in the escrow account and returned to you, and the fee)",
			altcoin.Format(free*altcoin.UnitsPerStroop), altcoin.Format(need*altcoin.UnitsPerStroop), altcoin.Format(reserve*altcoin.UnitsPerStroop))
	}
	es, err := e.xlmEscrow(s, esc, int64(ld.Seq+xlmSeqMargin)<<32)
	if err != nil {
		return err
	}
	if es.Funder != altcoin.XLMPub(k) {
		return errors.New("the swap's Stellar funding address is not this wallet's")
	}
	pass := a.Net.Passphrase
	tx := es.FundTx(pass, acc.Seq+1, uint32(fee), stroops, reserve, uint64(ld.CloseTime+xlmWindow))
	tx.Sign(pass, k)
	tx.Sign(pass, ek)
	id := tx.Hash(pass)
	s.FundRaw, s.FundTx = tx.EnvelopeB64(), hex.EncodeToString(id[:])
	_, receiver, deadline := e.xlmParties(s)
	e.event(s, "Locking %s XLM in escrow account %s for %s, refundable to you from %s (fee %s XLM).", altcoin.Format(s.Doge),
		altcoin.XLMAddress(esc), receiver, when(deadline), altcoin.Format(int64(tx.Fee)*altcoin.UnitsPerStroop))
	if err := e.saveLocked(); err != nil {
		return err
	}
	return xlmSubmit(h, s.FundRaw)
}

// xlmSpendTx claims (with the secret) or refunds the escrow.
func (e *Engine) xlmSpendTx(s *Swap, claim bool, secret [32]byte) error {
	h, err := e.horizon(s)
	if err != nil {
		return err
	}
	stale, err := e.xlmStale(s, h, s.SpendRaw, s.SpendTx)
	if err != nil {
		return err
	}
	if !stale && s.XSpend != nil && s.XSpend.Claim == claim {
		return xlmSubmit(h, s.SpendRaw)
	}
	if err := e.xlmWaiting(s); err != nil {
		return err
	}
	ek, eaddr, err := xlmEscrowRef(s.OtherFund)
	if err != nil {
		return err
	}
	a := e.alt(s)
	pass := a.Net.Passphrase
	ld, err := h.Ledger()
	if err != nil {
		return err
	}
	ea, err := h.Account(eaddr)
	if err != nil {
		return err
	}
	if !ea.Exists {
		return errors.New("the Stellar escrow account no longer exists (already claimed or refunded)")
	}
	es, err := e.xlmEscrow(s, ek, ea.Seq)
	if err != nil {
		return err
	}
	_, _, deadline := e.xlmParties(s)
	var tx *altcoin.XLMTx
	what := "Refunding"
	if claim {
		what = "Claiming"
		// the refund is valid from the deadline: claim only before it
		if ld.CloseTime >= deadline {
			return errors.New("the Stellar escrow's deadline has passed: it can no longer be claimed safely, only refunded to its owner")
		}
		if ea.Seq >= int64(ld.Seq+1)<<32 {
			return errors.New("the Stellar escrow account is only a few minutes old; it can be claimed shortly")
		}
		k, me, err := xlmKey(a)
		if err != nil {
			return err
		}
		if es.Receiver != altcoin.XLMPub(k) {
			return errors.New("this wallet is not the receiver of the Stellar escrow")
		}
		acc, err := h.Account(me)
		if err != nil {
			return err
		}
		if !acc.Exists {
			return errors.New("your Stellar address is not activated")
		}
		fee := h.FeePerOp(ld.BaseFee)
		fa, err := h.Account(altcoin.XLMAddress(es.Funder))
		if err != nil {
			return err
		}
		merge := fa.Exists // the reserve goes back to the funder if it can
		if n := map[bool]int64{true: 2, false: 1}[merge]; acc.Spendable(ld.BaseReserve) < n*fee {
			return fmt.Errorf("your Stellar address needs %s XLM above its minimum balance to pay the network fee; add a little XLM to it", altcoin.Format(n*fee*altcoin.UnitsPerStroop))
		}
		tx = es.ClaimTx(pass, acc.Seq+1, uint32(fee), s.Doge/altcoin.UnitsPerStroop, merge, uint64(ld.CloseTime+xlmWindow))
		tx.Sign(pass, k)
		tx.SignHashX(secret[:])
	} else {
		if ld.CloseTime < deadline {
			return fmt.Errorf("the Stellar escrow can be refunded from %s (ledger time)", when(deadline))
		}
		// The refund is the escrow's one pre-authorized transaction: if it
		// were included but failed, its sequence number would be used up
		// for good. So send it only when it will apply: the escrow's
		// sequence is below the ledger's (AccountMerge's rule), and the
		// funder's account, which receives the merge, exists.
		if ea.Seq >= int64(ld.Seq+1)<<32 {
			return errors.New("the Stellar escrow can be refunded once a few more ledgers have closed")
		}
		fa, err := h.Account(altcoin.XLMAddress(es.Funder))
		if err != nil {
			return err
		}
		if !fa.Exists {
			return fmt.Errorf("your Stellar address %s must exist to receive the refund: send it at least %s XLM first",
				altcoin.XLMAddress(es.Funder), altcoin.Format(2*ld.BaseReserve*altcoin.UnitsPerStroop))
		}
		if ea.Subentries != xlmOtherSigners(ea) || ea.Balance < ea.MinBalance(ld.BaseReserve)+altcoin.XLMRefundFee {
			return errors.New("the Stellar escrow account is not in a state the refund can apply to")
		}
		tx = es.RefundTx() // pre-authorized: no signature
	}
	id := tx.Hash(pass)
	s.SpendRaw, s.SpendTx = tx.EnvelopeB64(), hex.EncodeToString(id[:])
	s.XSpend = &xrpSpend{Claim: claim}
	if claim {
		s.XSpend.Secret = hex.EncodeToString(secret[:])
	}
	e.event(s, "%s %s XLM to your wallet (fee %s XLM).", what, altcoin.Format(s.Doge), altcoin.Format(int64(tx.Fee)*altcoin.UnitsPerStroop))
	if err := e.saveLocked(); err != nil {
		return err
	}
	return xlmSubmit(h, s.SpendRaw)
}

// xlmRespend sends our claim/refund again (signing it again if it expired).
func (e *Engine) xlmRespend(s *Swap) error {
	if s.XSpend == nil {
		return errors.New("no Stellar claim or refund to send")
	}
	var sec [32]byte
	if s.XSpend.Claim {
		b, err := hex.DecodeString(s.XSpend.Secret)
		if err != nil || len(b) != 32 {
			return errors.New("the stored secret is damaged")
		}
		copy(sec[:], b)
	}
	return e.xlmSpendTx(s, s.XSpend.Claim, sec)
}

// xlmSecret looks through the escrow account's transactions for the claim
// (whose signatures include the secret) or the refund.
func (e *Engine) xlmSecret(s *Swap) (secret [32]byte, spendTx string, found bool, err error) {
	h, err := e.horizon(s)
	if err != nil {
		return secret, "", false, err
	}
	var eaddr string
	switch {
	case s.OtherFund != "":
		_, eaddr, err = xlmEscrowRef(s.OtherFund)
	case s.xlmFunding():
		var ek ed25519.PrivateKey
		ek, err = e.xlmMyEscrowKey(s)
		if err == nil {
			eaddr = altcoin.XLMAddress(altcoin.XLMPub(ek))
		}
	default:
		u, ok, err2 := e.xlmFind(s)
		if err2 != nil || !ok {
			return secret, "", false, err2
		}
		eaddr = u.TxID
	}
	if err != nil {
		return secret, "", false, err
	}
	hash := s.hash()
	cursor := ""
	for page := 0; page < xlmMaxPages; page++ {
		txs, next, err := h.AccountTxs(eaddr, cursor)
		if err != nil {
			return secret, "", false, err
		}
		for _, t := range txs {
			if !t.Successful {
				continue
			}
			if sec, ok := altcoin.XLMSecretFromSigs(t.Signatures, hash); ok {
				return sec, t.Hash, true, nil
			}
			// the refund: the escrow merging itself away without the secret
			if tx, err := xlmParse(t.Envelope); err == nil && tx.Source == mustXLM(eaddr) && len(tx.Ops) == 1 && tx.Ops[0].Type == altcoin.XLMAccountMerge {
				return secret, t.Hash, false, nil
			}
		}
		if next == "" {
			return secret, "", false, nil
		}
		cursor = next
	}
	return secret, "", false, errors.New("the Stellar escrow account's history is too long to search")
}

func mustXLM(addr string) [32]byte {
	k, _ := altcoin.DecodeXLMAddress(addr)
	return k
}

// xlmConfs follows one of our transactions: 1 once in a closed ledger and
// successful; "not found" when unknown, failed or expired (the engine then
// sends it again, which signs it again).
func (e *Engine) xlmConfs(s *Swap, id string) (int, error) {
	h, err := e.horizon(s)
	if err != nil {
		return 0, err
	}
	if id == "adopted" {
		return 1, nil
	}
	ti, err := h.Tx(id)
	if err != nil {
		return 0, err
	}
	if ti.Found {
		if ti.Successful {
			return 1, nil
		}
		return 0, notFound
	}
	raw := s.SpendRaw
	if id == s.FundTx {
		raw = s.FundRaw
	}
	if stale, err := e.xlmStale(s, h, raw, id); err != nil {
		return 0, err
	} else if stale {
		return 0, notFound
	}
	return 0, nil
}

// ---- balance and sending ----------------------------------------------------------

func (e *Engine) xlmInfo(a *Alt) (addr string, confirmed, pending int64, err error) {
	_, addr, err = xlmKey(a)
	if err != nil {
		return "", 0, 0, err
	}
	if a.Horizon == nil {
		return addr, 0, 0, errors.New("Stellar is not set up in this wallet")
	}
	ld, err := a.Horizon.Ledger()
	if err != nil {
		return addr, 0, 0, err
	}
	acc, err := a.Horizon.Account(addr)
	if err != nil {
		return addr, 0, 0, err
	}
	if !acc.Exists {
		return addr, 0, 0, fmt.Errorf("not activated yet: send at least %s XLM (the Stellar network's minimum balance) to this address", altcoin.Format(2*ld.BaseReserve*altcoin.UnitsPerStroop))
	}
	return addr, max(0, acc.Spendable(ld.BaseReserve)) * altcoin.UnitsPerStroop, 0, nil
}

func (e *Engine) xlmSend(a *Alt, to string, amount int64, memo string) (string, int64, error) {
	h := a.Horizon
	if h == nil {
		return "", 0, errors.New("Stellar is not set up in this wallet")
	}
	if err := a.Chain.CheckAmount(amount); err != nil {
		return "", 0, err
	}
	memoID, memoText, err := altcoin.ParseXLMMemo(memo)
	if err != nil {
		return "", 0, err
	}
	dst, err := altcoin.DecodeXLMAddress(to)
	if err != nil {
		return "", 0, err
	}
	k, me, err := xlmKey(a)
	if err != nil {
		return "", 0, err
	}
	if to == me {
		return "", 0, errors.New("that is this wallet's own Stellar address")
	}
	ld, err := h.Ledger()
	if err != nil {
		return "", 0, err
	}
	acc, err := h.Account(me)
	if err != nil {
		return "", 0, err
	}
	if !acc.Exists {
		return "", 0, errors.New("this wallet's Stellar address is not activated yet")
	}
	fee := h.FeePerOp(ld.BaseFee)
	stroops := amount / altcoin.UnitsPerStroop
	// never spend XLM an open swap still has to lock
	var reserved int64
	e.mu.Lock()
	for _, s := range e.st.Swaps {
		if !s.done() && s.Ticker() == "XLM" && e.myCoin(s) == "XLM" && s.FundRaw == "" {
			reserved += s.Doge/altcoin.UnitsPerStroop + altcoin.XLMEscrowReserve(ld.BaseReserve) + 5*fee
		}
	}
	e.mu.Unlock()
	free := acc.Spendable(ld.BaseReserve)
	if free-stroops-fee < reserved {
		return "", 0, fmt.Errorf("you can send at most %s XLM (the rest is the minimum balance or needed for your open swaps)",
			altcoin.Format(max(0, free-reserved-fee)*altcoin.UnitsPerStroop))
	}
	da, err := h.Account(to)
	if err != nil {
		return "", 0, err
	}
	op := altcoin.XLMOp{Type: altcoin.XLMPayment, Dest: dst, Amount: stroops}
	if !da.Exists {
		if stroops < 2*ld.BaseReserve {
			return "", 0, fmt.Errorf("that Stellar address is not activated yet: the first payment to it must be at least %s XLM", altcoin.Format(2*ld.BaseReserve*altcoin.UnitsPerStroop))
		}
		op.Type = altcoin.XLMCreateAccount
	}
	tx := &altcoin.XLMTx{Source: altcoin.XLMPub(k), Fee: uint32(fee), Seq: acc.Seq + 1, MaxTime: uint64(ld.CloseTime + xlmWindow),
		MemoID: memoID, MemoText: memoText, Ops: []altcoin.XLMOp{op}}
	tx.Sign(a.Net.Passphrase, k)
	res, err := h.Submit(tx.EnvelopeB64())
	if err != nil {
		return "", 0, err
	}
	if res != "success" && res != "pending" {
		return "", 0, fmt.Errorf("the Stellar network refused the payment (%s)", res)
	}
	id := tx.Hash(a.Net.Passphrase)
	return hex.EncodeToString(id[:]), fee * altcoin.UnitsPerStroop, nil
}

// xlmNeed checks there is enough XLM above the minimum balance to lock amount.
func (e *Engine) xlmNeed(a *Alt, amount int64) error {
	if a.Horizon == nil {
		return errors.New("Stellar is not set up in this wallet")
	}
	_, me, err := xlmKey(a)
	if err != nil {
		return err
	}
	ld, err := a.Horizon.Ledger()
	if err != nil {
		return fmt.Errorf("could not check your XLM balance: %v", err)
	}
	acc, err := a.Horizon.Account(me)
	if err != nil {
		return fmt.Errorf("could not check your XLM balance: %v", err)
	}
	if !acc.Exists {
		return fmt.Errorf("your Stellar address is not activated: send it at least %s XLM first", altcoin.Format(2*ld.BaseReserve*altcoin.UnitsPerStroop))
	}
	fee := a.Horizon.FeePerOp(ld.BaseFee)
	reserve := altcoin.XLMEscrowReserve(ld.BaseReserve)
	need := amount/altcoin.UnitsPerStroop + reserve + 10*fee
	if free := acc.Spendable(ld.BaseReserve); free < need {
		return fmt.Errorf("you need %s XLM free above your minimum balance (the swap plus %s held in the escrow account, returned to you, and fees); you have %s",
			altcoin.Format(need*altcoin.UnitsPerStroop), altcoin.Format(reserve*altcoin.UnitsPerStroop), altcoin.Format(max(0, free)*altcoin.UnitsPerStroop))
	}
	return nil
}

// xlmCanReceive: the claim comes from the receiver's own account (it pays
// the fee), so that account must exist with a little XLM to spare.
func (e *Engine) xlmCanReceive(a *Alt) error {
	if a.Horizon == nil {
		return errors.New("Stellar is not set up in this wallet")
	}
	_, me, err := xlmKey(a)
	if err != nil {
		return err
	}
	ld, err := a.Horizon.Ledger()
	if err != nil {
		return fmt.Errorf("could not check your Stellar address: %v", err)
	}
	acc, err := a.Horizon.Account(me)
	if err != nil {
		return fmt.Errorf("could not check your Stellar address: %v", err)
	}
	if !acc.Exists {
		return fmt.Errorf("your Stellar address must be activated before it can receive XLM in a swap: send it at least %s XLM first (the network's minimum balance), plus a little for the claim fee", altcoin.Format(2*ld.BaseReserve*altcoin.UnitsPerStroop))
	}
	need := max(3*2*a.Horizon.FeePerOp(ld.BaseFee), 100_000) // 0.01 XLM
	if acc.Spendable(ld.BaseReserve) < need {
		return fmt.Errorf("your Stellar address needs at least %s XLM above its minimum balance to pay the fee for claiming; add a little XLM to it", altcoin.Format(need*altcoin.UnitsPerStroop))
	}
	return nil
}

// xlmOtherSigners counts an account's signers besides its own key.
func xlmOtherSigners(a altcoin.XLMAccount) int64 {
	var n int64
	for _, s := range a.Signers {
		if s.Key != a.ID {
			n++
		}
	}
	return n
}
