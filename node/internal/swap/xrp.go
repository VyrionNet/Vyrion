package swap

// The XRP side of a swap. XRP has accounts and native escrows instead of
// coin outputs and script contracts, so the engine's coin-side steps (lock,
// find the other side's lock, claim or refund, read the secret, follow a
// transaction) come here for XRP:
//
//   - a lock is an EscrowCreate from the funder to the receiver, with the
//     swap hash as a PREIMAGE-SHA-256 condition and CancelAfter at the
//     swap's deadline (no FinishAfter);
//   - the receiver claims with EscrowFinish and the 32-byte secret as the
//     fulfillment, which publishes the secret on the ledger;
//   - after CancelAfter, the funder takes it back with EscrowCancel.
//
// An XRP transaction carries the account's sequence number, which can be
// used once, and a LastLedgerSequence after which it can no longer be
// applied. A stored transaction that expired unapplied is signed again with
// the same sequence; one that was applied stays applied. So nothing can be
// locked, paid or refunded twice. Validated ledgers are final: one
// "confirmation" is enough.

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
)

// xrpSpend remembers what our stored EscrowFinish/EscrowCancel was, so it
// can be signed again if it expires unapplied.
type xrpSpend struct {
	Claim  bool   `json:"claim"`
	Secret string `json:"secret,omitempty"`
}

const (
	xrpLedgerWindow = 20  // ledgers (~80 s) a signed transaction stays valid
	xrpMaxPages     = 500 // account history pages (200 each) to search for a claim
)

func (e *Engine) isXRP(s *Swap) bool {
	c := e.alt(s).Chain
	return c.Ledger && !c.Stellar && !c.EVM
}

func (e *Engine) xrpl(s *Swap) (*altcoin.XRPL, error) {
	a := e.alt(s)
	if a.XRPL == nil {
		return nil, fmt.Errorf("%s is not set up in this wallet", a.Chain.Name)
	}
	return a.XRPL, nil
}

func rippleTime(unix int64) uint32 { return uint32(unix - altcoin.RippleEpoch) }

// xrpParties: who funds the swap's XRP escrow, who receives it, and its deadline.
func (e *Engine) xrpParties(s *Swap) (funder, receiver string, cancelAfter uint32) {
	if s.iLockDoge() {
		return s.MakerD, s.TakerD, rippleTime(s.initExpiry())
	}
	return s.TakerD, s.MakerD, rippleTime(s.respExpiry())
}

func (e *Engine) myXRP(s *Swap) (altcoin.Key, string, error) {
	k, err := e.alt(s).Key()
	if err != nil {
		return k, "", err
	}
	return k, e.alt(s).Net.PKHAddress(k.PKH()), nil
}

// xrpFind finds the swap's escrow in the validated ledger.
func (e *Engine) xrpFind(s *Swap) (altcoin.UTXO, bool, error) {
	x, err := e.xrpl(s)
	if err != nil {
		return altcoin.UTXO{}, false, err
	}
	funder, receiver, cancelAfter := e.xrpParties(s)
	cond := strings.ToUpper(hex.EncodeToString(altcoin.PreimageCondition(s.hash())))
	es, err := x.Escrows(funder)
	if err != nil {
		return altcoin.UTXO{}, false, err
	}
	for _, es := range es {
		if es.Account != funder || es.Destination != receiver || es.Condition != cond {
			continue
		}
		// a lock that pays less, ends earlier, cannot be finished before
		// its deadline, or needs a destination tag is not this swap's
		if es.Amount*altcoin.UnitsPerDrop < s.Doge || es.CancelAfter < cancelAfter || es.FinishAfter != 0 || es.DestTag != nil {
			continue
		}
		st, err := x.Tx(es.PreviousTxnID)
		if err != nil {
			return altcoin.UTXO{}, false, err
		}
		if !st.Found || !st.Validated || st.Type != "EscrowCreate" || st.Sequence == 0 {
			continue
		}
		return altcoin.UTXO{TxID: funder + ":" + strconv.FormatUint(uint64(st.Sequence), 10) + ":" + strconv.FormatUint(uint64(st.Ledger), 10), Vout: 0,
			Value: es.Amount * altcoin.UnitsPerDrop, Confirmations: 1}, true, nil
	}
	return altcoin.UTXO{}, false, nil
}

// xrpEscrowRef reads "owner:seq[:ledger][:0]" (the ledger the escrow was
// created in, where its claim or cancel is searched from).
func xrpEscrowRef(ref string) (string, uint32, error) {
	o, seq, _, err := xrpEscrowRefLedger(ref)
	return o, seq, err
}

func xrpEscrowRefLedger(ref string) (string, uint32, uint32, error) {
	parts := strings.Split(ref, ":")
	if len(parts) < 2 {
		return "", 0, 0, errors.New("escrow unknown")
	}
	n, err := strconv.ParseUint(parts[1], 10, 32)
	if err != nil {
		return "", 0, 0, errors.New("bad escrow reference")
	}
	var lg uint64
	if len(parts) >= 4 { // owner:seq:ledger:vout
		lg, _ = strconv.ParseUint(parts[2], 10, 32)
	}
	return parts[0], uint32(n), uint32(lg), nil
}

// xrpStale: has our stored transaction expired or failed without effect,
// so that it must be signed again? A transaction that did apply is never
// stale.
func (e *Engine) xrpStale(s *Swap, x *altcoin.XRPL, raw, id string) (bool, error) {
	if raw == "" {
		return true, nil
	}
	st, err := x.Tx(id)
	if err != nil {
		return false, err
	}
	if st.Found && st.Validated {
		if st.Result != "tesSUCCESS" { // a tec result used the sequence and fee but changed nothing else
			if s.XFail != st.Result || s.XFailAt == 0 {
				s.XFail, s.XFailAt = st.Result, e.Now().Unix()
				e.event(s, "The XRP Ledger did not apply the transaction (%s); trying again later.", st.Result)
			}
			return true, nil
		}
		s.XFail, s.XFailAt = "", 0
		return false, nil
	}
	b, err := hex.DecodeString(raw)
	if err != nil {
		return true, nil
	}
	t, err := altcoin.ParseXRPTx(b)
	if err != nil {
		return true, nil
	}
	ls, err := x.State()
	if err != nil {
		return false, err
	}
	if ls.Index <= t.LastLedger {
		return false, nil // may still be applied
	}
	// Past its last ledger: it was either applied (and found above) or never will be.
	st, err = x.Tx(id)
	if err != nil {
		return false, err
	}
	return !(st.Found && st.Validated && st.Result == "tesSUCCESS"), nil
}

// xrpSubmit sends a signed blob. Only results that mean "applied or on its
// way" count as sent: tesSUCCESS, terQUEUED, and the "already known" ones
// (tefALREADY; tefPAST_SEQ when the same sequence was already used, which
// xrpStale then sorts out from the ledger). A tec result means the ledger
// will record it as failed: that is an error here, and the stored
// transaction is not trusted to have worked.
func xrpSubmit(x *altcoin.XRPL, raw string) error {
	b, _ := hex.DecodeString(raw)
	res, err := x.Submit(b)
	if err != nil {
		return err
	}
	switch res {
	case "tesSUCCESS", "terQUEUED", "tefALREADY", "tefPAST_SEQ":
		return nil
	case "terPRE_SEQ":
		return errors.New("the XRP Ledger is still applying an earlier transaction of this account; retrying")
	}
	return fmt.Errorf("the XRP Ledger refused the transaction (%s)", res)
}

// xrpWaiting: after a failed (tec) result, wait before signing again, so a
// lasting problem (not enough XRP, say) does not spend fees over and over.
func (e *Engine) xrpWaiting(s *Swap) error {
	if s.XFail == "" {
		return nil
	}
	wait := 3 * e.T.RefundGrace // 30 min (shorter only in regtest time-scaled tests)
	if left := s.XFailAt + int64(wait/time.Second) - e.Now().Unix(); left > 0 {
		return fmt.Errorf("the XRP Ledger did not apply the last transaction (%s); trying again in %d min", s.XFail, (left+59)/60)
	}
	return nil
}

// xrpSpendable: the account's XRP above its reserve (drops), and the state.
func xrpSpendable(x *altcoin.XRPL, addr string) (int64, altcoin.XRPAccount, altcoin.XRPLedgerState, error) {
	ls, err := x.State()
	if err != nil {
		return 0, altcoin.XRPAccount{}, ls, err
	}
	acc, err := x.Account(addr)
	if err != nil {
		return 0, acc, ls, err
	}
	if !acc.Exists {
		return 0, acc, ls, nil
	}
	return acc.Balance - ls.ReserveBase - ls.ReserveInc*acc.OwnerCount, acc, ls, nil
}

// xrpFund creates our escrow (once; adopted if it already exists).
func (e *Engine) xrpFund(s *Swap) error {
	x, err := e.xrpl(s)
	if err != nil {
		return err
	}
	stale, err := e.xrpStale(s, x, s.FundRaw, s.FundTx)
	if err != nil {
		return err
	}
	if !stale {
		return xrpSubmit(x, s.FundRaw)
	}
	// Already locked (e.g. after a crash)? Then adopt it.
	defer func() {
		if s.FundTx != "" && s.XLedger == 0 && s.FundTx != "adopted" {
			if st, err := x.Tx(s.FundTx); err == nil && st.Validated && st.Result == "tesSUCCESS" {
				s.XLedger = st.Ledger
			}
		}
	}()
	if u, ok, err := e.xrpFind(s); err != nil {
		return err
	} else if ok {
		if _, seq, err := xrpEscrowRef(u.TxID); err == nil {
			e.event(s, "Your XRP escrow already exists (sequence %d).", seq)
		}
		if s.FundTx == "" {
			s.FundTx = "adopted"
		}
		return nil
	}
	if err := e.xrpWaiting(s); err != nil {
		return err
	}
	k, me, err := e.myXRP(s)
	if err != nil {
		return err
	}
	free, acc, ls, err := xrpSpendable(x, me)
	if err != nil {
		return err
	}
	drops := s.Doge / altcoin.UnitsPerDrop
	if !acc.Exists {
		return errors.New("your XRP address is not activated: it needs at least the XRP Ledger's account reserve")
	}
	if need := drops + ls.ReserveInc + ls.Fee; free < need {
		return fmt.Errorf("not enough XRP: %s free above the reserve, %s needed (the swap, %s held while the escrow is open, and the fee)",
			altcoin.Format(free*altcoin.UnitsPerDrop), altcoin.Format(need*altcoin.UnitsPerDrop), altcoin.Format(ls.ReserveInc*altcoin.UnitsPerDrop))
	}
	_, receiver, cancelAfter := e.xrpParties(s)
	dst, err := e.alt(s).Net.DecodePKH(receiver)
	if err != nil {
		return err
	}
	d := dst.Hash
	tx := &altcoin.XRPTx{Type: altcoin.XRPEscrowCreate, Sequence: acc.Sequence, Fee: ls.Fee, LastLedger: ls.Index + xrpLedgerWindow,
		Amount: drops, Condition: altcoin.PreimageCondition(s.hash()), CancelAfter: cancelAfter, Destination: &d}
	tx.Sign(k)
	s.FundRaw, s.FundTx = hex.EncodeToString(tx.Blob()), tx.ID()
	e.event(s, "Locking %s XRP in an escrow to %s (fee %s XRP).", altcoin.Format(s.Doge), receiver, altcoin.Format(ls.Fee*altcoin.UnitsPerDrop))
	if err := e.saveLocked(); err != nil {
		return err
	}
	return xrpSubmit(x, s.FundRaw)
}

// xrpSpendTx claims (with the secret) or cancels the escrow to our account.
func (e *Engine) xrpSpendTx(s *Swap, claim bool, secret [32]byte) error {
	x, err := e.xrpl(s)
	if err != nil {
		return err
	}
	stale, err := e.xrpStale(s, x, s.SpendRaw, s.SpendTx)
	if err != nil {
		return err
	}
	if !stale && s.XSpend != nil && s.XSpend.Claim == claim {
		return xrpSubmit(x, s.SpendRaw)
	}
	if err := e.xrpWaiting(s); err != nil {
		return err
	}
	owner, seq, err := xrpEscrowRef(s.OtherFund)
	if err != nil {
		return err
	}
	ow, err := e.alt(s).Net.DecodePKH(owner)
	if err != nil {
		return err
	}
	k, me, err := e.myXRP(s)
	if err != nil {
		return err
	}
	free, acc, ls, err := xrpSpendable(x, me)
	if err != nil {
		return err
	}
	if !acc.Exists {
		return errors.New("your XRP address is not activated")
	}
	// The ledger lets an escrow be finished only before CancelAfter and
	// cancelled only after it (by ledger close time): never send what
	// cannot apply.
	_, _, cancelAfter := e.xrpParties(s)
	closeRT := rippleTime(ls.CloseTime)
	if claim && closeRT >= cancelAfter {
		return errors.New("the XRP escrow's deadline has passed: it can no longer be claimed, only refunded to its owner")
	}
	if !claim && closeRT <= cancelAfter {
		return fmt.Errorf("the XRP escrow can be refunded after %s (ledger time)", when(int64(cancelAfter)+altcoin.RippleEpoch))
	}
	fee := ls.Fee
	if claim {
		fee = altcoin.EscrowFinishFee(ls.Fee)
	}
	if free < fee {
		return fmt.Errorf("your XRP address needs %s XRP above the account reserve to pay the network fee; add a little XRP to it", altcoin.Format(fee*altcoin.UnitsPerDrop))
	}
	o := ow.Hash
	tx := &altcoin.XRPTx{Sequence: acc.Sequence, LastLedger: ls.Index + xrpLedgerWindow, Owner: &o, OfferSequence: &seq}
	what := "Claiming"
	if claim {
		tx.Type, tx.Fee = altcoin.XRPEscrowFinish, fee
		tx.Condition, tx.Fulfillment = altcoin.PreimageCondition(s.hash()), altcoin.PreimageFulfillment(secret)
	} else {
		tx.Type, tx.Fee, what = altcoin.XRPEscrowCancel, fee, "Refunding"
	}
	tx.Sign(k)
	s.SpendRaw, s.SpendTx = hex.EncodeToString(tx.Blob()), tx.ID()
	s.XSpend = &xrpSpend{Claim: claim}
	if claim {
		s.XSpend.Secret = hex.EncodeToString(secret[:])
	}
	e.event(s, "%s %s XRP to your wallet (fee %s XRP).", what, altcoin.Format(s.OtherValue), altcoin.Format(tx.Fee*altcoin.UnitsPerDrop))
	if err := e.saveLocked(); err != nil {
		return err
	}
	return xrpSubmit(x, s.SpendRaw)
}

// xrpRespend sends our claim/refund again (signing it again if it expired).
func (e *Engine) xrpRespend(s *Swap) error {
	if s.XSpend == nil {
		return errors.New("no XRP claim or refund to send")
	}
	var sec [32]byte
	if s.XSpend.Claim {
		b, err := hex.DecodeString(s.XSpend.Secret)
		if err != nil || len(b) != 32 {
			return errors.New("the stored secret is damaged")
		}
		copy(sec[:], b)
	}
	return e.xrpSpendTx(s, s.XSpend.Claim, sec)
}

// xrpSecret looks for the escrow's EscrowFinish (with the secret) or
// EscrowCancel. It reads the owner's history forward from the ledger the
// escrow was created in, page by page, so a busy account (many later
// transactions) cannot hide the claim.
func (e *Engine) xrpSecret(s *Swap) (secret [32]byte, spendTx string, found bool, err error) {
	x, err := e.xrpl(s)
	if err != nil {
		return secret, "", false, err
	}
	var owner string
	var seq, from uint32
	switch {
	case s.OtherFund != "":
		owner, seq, from, err = xrpEscrowRefLedger(s.OtherFund)
	case s.FundTx != "" && s.FundTx != "adopted":
		var st altcoin.XRPTxStatus
		st, err = x.Tx(s.FundTx)
		if err == nil && (!st.Found || !st.Validated || st.Result != "tesSUCCESS") {
			return secret, "", false, nil // our escrow does not exist (yet)
		}
		owner, _, _ = e.xrpParties(s)
		seq, from = st.Sequence, st.Ledger
	default:
		u, ok, err2 := e.xrpFind(s)
		if err2 != nil || !ok {
			return secret, "", false, err2
		}
		owner, seq, from, err = xrpEscrowRefLedger(u.TxID)
	}
	if err != nil {
		return secret, "", false, err
	}
	if from == 0 {
		from = s.XLedger
	}
	var marker any
	for page := 0; page < xrpMaxPages; page++ {
		p, err := x.AccountTxsFrom(owner, from, marker)
		if err != nil {
			return secret, "", false, err
		}
		for i, t := range p.Txs {
			if !t.Validated || t.Result != "tesSUCCESS" || t.Owner != owner || t.OfferSeq != seq {
				continue
			}
			switch t.Type {
			case "EscrowFinish":
				f, _ := hex.DecodeString(t.Fulfill)
				if sec, ok := altcoin.SecretFromFulfillment(f, s.hash()); ok {
					return sec, p.IDs[i], true, nil
				}
			case "EscrowCancel":
				return secret, p.IDs[i], false, nil
			}
		}
		if p.Marker == nil {
			return secret, "", false, nil
		}
		marker = p.Marker
	}
	return secret, "", false, errors.New("the XRP account history is too long to search")
}

// xrpConfs follows one of our transactions: 1 when applied in a validated
// ledger; "not found" when it is unknown, failed or expired (so the engine
// sends it again, which signs it again).
func (e *Engine) xrpConfs(s *Swap, id string) (int, error) {
	x, err := e.xrpl(s)
	if err != nil {
		return 0, err
	}
	if id == "adopted" {
		return 1, nil
	}
	st, err := x.Tx(id)
	if err != nil {
		return 0, err
	}
	if st.Found && st.Validated {
		if st.Result == "tesSUCCESS" {
			return 1, nil
		}
		return 0, notFound
	}
	raw := s.SpendRaw
	if id == s.FundTx {
		raw = s.FundRaw
	}
	if stale, err := e.xrpStale(s, x, raw, id); err != nil {
		return 0, err
	} else if stale {
		return 0, notFound
	}
	return 0, nil
}

var notFound = altcoin.ErrNotFound

// ---- balance and sending ----------------------------------------------------------

func (e *Engine) xrpInfo(a *Alt) (addr string, confirmed, pending int64, err error) {
	k, err := a.Key()
	if err != nil {
		return "", 0, 0, err
	}
	addr = a.Net.PKHAddress(k.PKH())
	if a.XRPL == nil {
		return addr, 0, 0, errors.New("XRP is not set up in this wallet")
	}
	free, acc, ls, err := xrpSpendable(a.XRPL, addr)
	if err != nil {
		return addr, 0, 0, err
	}
	if !acc.Exists {
		return addr, 0, 0, fmt.Errorf("not activated yet: send at least %s XRP (the XRP Ledger's account reserve) to this address", altcoin.Format(ls.ReserveBase*altcoin.UnitsPerDrop))
	}
	if free < 0 {
		free = 0
	}
	return addr, free * altcoin.UnitsPerDrop, 0, nil
}

func (e *Engine) xrpSend(a *Alt, to string, amount int64, tag *uint32) (string, int64, error) {
	if a.XRPL == nil {
		return "", 0, errors.New("XRP is not set up in this wallet")
	}
	if err := a.Chain.CheckAmount(amount); err != nil {
		return "", 0, err
	}
	dst, err := a.Net.DecodePKH(to)
	if err != nil {
		return "", 0, err
	}
	k, err := a.Key()
	if err != nil {
		return "", 0, err
	}
	me := a.Net.PKHAddress(k.PKH())
	if to == me {
		return "", 0, errors.New("that is this wallet's own XRP address")
	}
	free, acc, ls, err := xrpSpendable(a.XRPL, me)
	if err != nil {
		return "", 0, err
	}
	if !acc.Exists {
		return "", 0, errors.New("this wallet's XRP address is not activated yet")
	}
	drops := amount / altcoin.UnitsPerDrop
	// never spend XRP an open swap still has to lock
	var reserved int64
	e.mu.Lock()
	for _, s := range e.st.Swaps {
		if !s.done() && s.Ticker() == "XRP" && e.myCoin(s) == "XRP" && s.FundRaw == "" {
			reserved += s.Doge/altcoin.UnitsPerDrop + ls.ReserveInc + ls.Fee
		}
	}
	e.mu.Unlock()
	if free-drops-ls.Fee < reserved {
		return "", 0, fmt.Errorf("you can send at most %s XRP (the rest is the account reserve or needed for your open swaps)",
			altcoin.Format(max(0, free-reserved-ls.Fee)*altcoin.UnitsPerDrop))
	}
	da, err := a.XRPL.Account(to)
	if err != nil {
		return "", 0, err
	}
	if !da.Exists && drops < ls.ReserveBase {
		return "", 0, fmt.Errorf("that XRP address is not activated yet: the first payment to it must be at least %s XRP", altcoin.Format(ls.ReserveBase*altcoin.UnitsPerDrop))
	}
	d := dst.Hash
	tx := &altcoin.XRPTx{Type: altcoin.XRPPayment, Sequence: acc.Sequence, Fee: ls.Fee, LastLedger: ls.Index + xrpLedgerWindow,
		Amount: drops, Destination: &d, DestTag: tag}
	tx.Sign(k)
	res, err := a.XRPL.Submit(tx.Blob())
	if err != nil {
		return "", 0, err
	}
	if res != "tesSUCCESS" && res != "terQUEUED" {
		if res == "tecDST_TAG_NEEDED" {
			return "", 0, errors.New("that address needs a destination tag (the exchange gives you one)")
		}
		return "", 0, fmt.Errorf("the XRP Ledger refused the payment (%s)", res)
	}
	return tx.ID(), ls.Fee * altcoin.UnitsPerDrop, nil
}

// xrpNeed checks there is enough XRP above the reserve to lock amount.
func (e *Engine) xrpNeed(a *Alt, amount int64) error {
	if a.XRPL == nil {
		return errors.New("XRP is not set up in this wallet")
	}
	k, err := a.Key()
	if err != nil {
		return err
	}
	free, acc, ls, err := xrpSpendable(a.XRPL, a.Net.PKHAddress(k.PKH()))
	if err != nil {
		return fmt.Errorf("could not check your XRP balance: %v", err)
	}
	if !acc.Exists {
		return fmt.Errorf("your XRP address is not activated: send it at least %s XRP first", altcoin.Format(ls.ReserveBase*altcoin.UnitsPerDrop))
	}
	need := amount/altcoin.UnitsPerDrop + ls.ReserveInc + 2*ls.Fee
	if free < need {
		return fmt.Errorf("you need %s XRP free above the account reserve (the swap plus %s held while the escrow is open and the fee); you have %s",
			altcoin.Format(need*altcoin.UnitsPerDrop), altcoin.Format(ls.ReserveInc*altcoin.UnitsPerDrop), altcoin.Format(max(0, free)*altcoin.UnitsPerDrop))
	}
	return nil
}

// xrpCanReceive: an escrow can only be made to an account that exists, and
// the receiver pays the claim's fee, so it needs that much above the reserve.
func (e *Engine) xrpCanReceive(a *Alt) error {
	if a.XRPL == nil {
		return errors.New("XRP is not set up in this wallet")
	}
	k, err := a.Key()
	if err != nil {
		return err
	}
	free, acc, ls, err := xrpSpendable(a.XRPL, a.Net.PKHAddress(k.PKH()))
	if err != nil {
		return fmt.Errorf("could not check your XRP address: %v", err)
	}
	if !acc.Exists {
		r := ls.ReserveBase
		if r == 0 {
			r = 1_000_000
		}
		return fmt.Errorf("your XRP address must be activated before it can receive XRP in a swap: send it at least %s XRP first (the XRP Ledger's account reserve), plus a little for the claim fee", altcoin.Format(r*altcoin.UnitsPerDrop))
	}
	// room for the claim fee even if the network fee rises a lot
	need := 3 * altcoin.EscrowFinishFee(ls.Fee)
	if need < 10_000 {
		need = 10_000 // 0.01 XRP
	}
	if free < need {
		return fmt.Errorf("your XRP address needs at least %s XRP above the account reserve to pay the fee for claiming; add a little XRP to it", altcoin.Format(need*altcoin.UnitsPerDrop))
	}
	return nil
}
