package swap

// The Base side of a swap (ETH or USDC on Base, an Ethereum layer 2). A
// lock lives in the VyrionHTLC contract (contrib/base): the payer locks the
// coins for the receiver behind the swap hash until a deadline; anyone with
// the secret can then send them to the receiver (which publishes the
// secret in the contract), and after the deadline anyone can send them
// back to the payer. A lock's id is computed from its terms, so both
// wallets know it, and the contract refuses the same lock twice.
//
// Before anything moves, the wallet checks that the code at the contract
// address is exactly the contract it was built with, and it simulates every
// transaction first (eth_estimateGas), so one that would fail is not sent.
//
// Base transactions have a nonce (one per account, in order) and no expiry.
// One that is not mined in a few minutes is replaced with the same nonce and
// a higher fee; one whose nonce was used by another transaction (dropped) is
// signed again only if its effect has not happened.

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
)

// BaseConf is a Base coin's connection: RPC servers, the swap contract and
// (for USDC) the token.
type BaseConf struct {
	RPC     *altcoin.BaseRPC
	ChainID uint64
	HTLC    altcoin.EVMAddress
	Token   altcoin.EVMAddress // zero for ETH
	USDC    altcoin.EVMAddress // the token the contract was deployed for

	// Nonces is shared by every BaseConf that signs with the same key (ETH
	// and USDC use one address), so their transactions never share a nonce.
	Nonces *NonceBook

	mu       sync.Mutex
	verified map[string]bool      // RPC servers checked (chain id and contract code)
	retryAt  map[string]time.Time // unreachable servers: when to check them again
	own      NonceBook            // used when Nonces is nil
}

// NonceBook remembers the next nonce we will use per address.
type NonceBook struct {
	mu   sync.Mutex
	next map[altcoin.EVMAddress]uint64
}

func (b *BaseConf) book() *NonceBook {
	if b.Nonces != nil {
		return b.Nonces
	}
	return &b.own
}

// BaseTxRec is one of our transactions (approve, fund or spend): the
// current signed version, every hash sent for its nonce (fee bumps), and
// what it does so it can be signed again.
type BaseTxRec struct {
	Nonce  uint64   `json:"nonce"`
	Raw    string   `json:"raw"`
	Hashes []string `json:"hashes"`
	SentAt int64    `json:"sent_at"`
	To     string   `json:"to"`
	Value  string   `json:"value,omitempty"`
	Data   string   `json:"data"`
	Gas    uint64   `json:"gas"`
	TipCap string   `json:"tip"`
	FeeCap string   `json:"fee_cap"`
}

const (
	baseMaxFeeWei   = 3_000_000_000_000_000 // 0.003 ETH: most a single transaction may cost
	baseClaimGas    = 120_000               // planning numbers (the contract uses about 70k / 140k / 45k)
	baseLockGas     = 220_000
	baseApproveGas  = 60_000
	baseBumpPercent = 25
)

func (e *Engine) isBase(s *Swap) bool { return e.alt(s).Chain.EVM }

func (e *Engine) base(s *Swap) (*BaseConf, error) { return baseOf(e.alt(s)) }

func baseOf(a *Alt) (*BaseConf, error) {
	if a.Base == nil || a.Base.RPC == nil {
		return nil, fmt.Errorf("%s is not set up in this wallet", a.Chain.Name)
	}
	if a.Base.HTLC.IsZero() {
		return nil, errors.New("Base swaps are not available yet: the swap contract is not deployed (or set basecontract=)")
	}
	return a.Base, nil
}

// check verifies (once) the network and the contract's code.
// Check verifies (once) that the RPC server is on the right chain and that
// the contract address holds exactly the Vyrion swap contract.
func (b *BaseConf) Check() error { return b.check() }

func (b *BaseConf) check() error {
	b.mu.Lock()
	if b.verified == nil {
		b.verified, b.retryAt = map[string]bool{}, map[string]time.Time{}
	}
	var todo []string
	for _, srv := range b.RPC.Servers {
		if !b.verified[srv] && time.Now().After(b.retryAt[srv]) {
			todo = append(todo, srv)
		}
	}
	b.mu.Unlock()
	if len(todo) == 0 {
		return b.useVerified()
	}
	// Every server is checked on its own: a failover must never land on a
	// server on another chain or with other code at the contract address.
	var unreachable error
	for _, srv := range todo {
		one := b.RPC.Single(srv)
		id, err := one.ChainID()
		if err != nil {
			unreachable = err
			b.mu.Lock()
			b.retryAt[srv] = time.Now().Add(10 * time.Minute)
			b.mu.Unlock()
			continue
		}
		if id != b.ChainID {
			return fmt.Errorf("the Base RPC server %s is on chain %d, not %d", srv, id, b.ChainID)
		}
		code, err := one.Code(b.HTLC)
		if err != nil {
			unreachable = err
			b.mu.Lock()
			b.retryAt[srv] = time.Now().Add(10 * time.Minute)
			b.mu.Unlock()
			continue
		}
		if err := altcoin.VerifyHTLCCode(code, b.USDC); err != nil {
			return fmt.Errorf("the Base RPC server %s: %w", srv, err)
		}
		b.mu.Lock()
		b.verified[srv] = true
		b.mu.Unlock()
	}
	if err := b.useVerified(); err != nil {
		if unreachable != nil {
			return fmt.Errorf("could not reach a Base RPC server: %w", unreachable)
		}
		return err
	}
	return nil
}

// useVerified points the RPC client at the servers checked so far.
func (b *BaseConf) useVerified() error {
	b.mu.Lock()
	var ok []string
	for _, srv := range b.RPC.Servers {
		if b.verified[srv] {
			ok = append(ok, srv)
		}
	}
	b.mu.Unlock()
	if len(ok) == 0 {
		return errors.New("no Base RPC server checked yet")
	}
	b.RPC.Use(ok)
	return nil
}

func baseKey(a *Alt) (altcoin.Key, altcoin.EVMAddress, error) {
	k, err := a.Key()
	if err != nil {
		return altcoin.Key{}, altcoin.EVMAddress{}, err
	}
	return k, k.EVMAddress(), nil
}

// baseTerms are the swap's lock terms and id.
type baseTerms struct {
	sender, receiver, token altcoin.EVMAddress
	amount                  *big.Int
	hash                    [32]byte
	expiry                  uint64
	id                      [32]byte
}

func (e *Engine) baseTerms(s *Swap) (baseTerms, error) {
	a := e.alt(s)
	var funder, receiver string
	var deadline int64
	if s.iLockDoge() {
		funder, receiver, deadline = s.MakerD, s.TakerD, s.initExpiry()
	} else {
		funder, receiver, deadline = s.TakerD, s.MakerD, s.respExpiry()
	}
	f, err1 := altcoin.ParseEVMAddress(funder)
	r, err2 := altcoin.ParseEVMAddress(receiver)
	if err1 != nil || err2 != nil {
		return baseTerms{}, errors.New("bad Base address in the swap")
	}
	t := baseTerms{sender: f, receiver: r, token: a.Base.Token, amount: a.Chain.BaseAmount(s.Doge), hash: s.hash(), expiry: uint64(deadline)}
	t.id = altcoin.BaseLockID(t.sender, t.receiver, t.token, t.amount, t.hash, t.expiry)
	return t, nil
}

func idHex(id [32]byte) string { return "0x" + hex.EncodeToString(id[:]) }

// baseFind reads the swap's lock from the contract.
func (e *Engine) baseFind(s *Swap) (altcoin.UTXO, bool, error) {
	b, err := e.base(s)
	if err != nil {
		return altcoin.UTXO{}, false, err
	}
	if err := b.check(); err != nil {
		return altcoin.UTXO{}, false, err
	}
	t, err := e.baseTerms(s)
	if err != nil {
		return altcoin.UTXO{}, false, err
	}
	l, err := b.RPC.Lock(b.HTLC, t.id)
	if err != nil {
		return altcoin.UTXO{}, false, err
	}
	if l.State == altcoin.HTLCNone {
		return altcoin.UTXO{}, false, nil
	}
	// the id commits to every term, but check what is stored anyway
	if l.Sender != t.sender || l.Receiver != t.receiver || l.Token != t.token || l.Amount.Cmp(t.amount) != 0 || l.Hash != t.hash || l.Expiry != t.expiry {
		return altcoin.UTXO{}, false, errors.New("the Base lock does not match the swap")
	}
	head, err := b.safeHead()
	if err != nil {
		return altcoin.UTXO{}, false, err
	}
	confs := 0
	if head >= l.Block {
		confs = int(head-l.Block) + 1
	}
	return altcoin.UTXO{TxID: idHex(t.id), Value: s.Doge, Confirmations: confs}, true, nil
}

// unsafeMargin: blocks taken off the latest head when a server has no
// "safe" head (10 minutes on Base).
const unsafeMargin = 300

// safeHead is the newest Base block already posted to Ethereum ("safe"):
// blocks after it come only from the sequencer and could still change, so
// confirmations are counted from here.
func (b *BaseConf) safeHead() (uint64, error) {
	if h, err := b.RPC.Head("safe"); err == nil && h.Number > 0 {
		return h.Number, nil
	}
	h, err := b.RPC.Head("latest")
	if err != nil {
		return 0, err
	}
	if h.Number < unsafeMargin {
		return 0, nil
	}
	return h.Number - unsafeMargin, nil
}

// ---- sending transactions ---------------------------------------------------------------

// baseNonce picks the next nonce for addr: the network's pending count or
// one past the last we used, whichever is higher.
func (b *BaseConf) nonce(addr altcoin.EVMAddress) (uint64, error) {
	n, err := b.RPC.Nonce(addr, "pending")
	if err != nil {
		return 0, err
	}
	nb := b.book()
	nb.mu.Lock()
	defer nb.mu.Unlock()
	if nb.next == nil {
		nb.next = map[altcoin.EVMAddress]uint64{}
	}
	if m := nb.next[addr]; m > n {
		n = m
	}
	nb.next[addr] = n + 1
	return n, nil
}

// fees returns the tip and fee cap to offer.
func (b *BaseConf) fees() (*big.Int, *big.Int, error) {
	head, err := b.RPC.Head("latest")
	if err != nil {
		return nil, nil, err
	}
	tip := b.RPC.TipCap()
	fc := new(big.Int).Add(new(big.Int).Mul(head.BaseFee, big.NewInt(2)), tip)
	return tip, fc, nil
}

func pct(v *big.Int, p int64) *big.Int {
	return new(big.Int).Div(new(big.Int).Mul(v, big.NewInt(100+p)), big.NewInt(100))
}

// baseSend simulates, signs and sends a transaction, recording it as kind.
func (e *Engine) baseSend(s *Swap, kind string, a *Alt, to altcoin.EVMAddress, value *big.Int, data []byte) error {
	b := a.Base
	k, from, err := baseKey(a)
	if err != nil {
		return err
	}
	if value == nil {
		value = new(big.Int)
	}
	est, err := b.RPC.EstimateGas(from, to, value, data)
	if err != nil {
		return fmt.Errorf("the Base network would refuse this transaction: %v", baseErr(err))
	}
	gas := est + est/4 + 10_000
	tip, fc, err := b.fees()
	if err != nil {
		return err
	}
	if cost := new(big.Int).Mul(fc, new(big.Int).SetUint64(gas)); cost.Cmp(big.NewInt(baseMaxFeeWei)) > 0 {
		return fmt.Errorf("Base network fees are unusually high right now (%s ETH for this transaction); trying again later", altcoin.FormatWei(cost))
	}
	bal, err := b.RPC.Balance(from)
	if err != nil {
		return err
	}
	need := new(big.Int).Add(value, new(big.Int).Mul(fc, new(big.Int).SetUint64(gas)))
	if bal.Cmp(need) < 0 {
		return fmt.Errorf("not enough ETH on Base for this transaction and its network fee: %s needed, %s available", altcoin.FormatWei(need), altcoin.FormatWei(bal))
	}
	n, err := b.nonce(from)
	if err != nil {
		return err
	}
	rec := &BaseTxRec{Nonce: n, To: to.String(), Value: value.String(), Data: hex.EncodeToString(data), Gas: gas, TipCap: tip.String(), FeeCap: fc.String()}
	if err := e.baseSign(s, kind, a, k, rec); err != nil {
		return err
	}
	return e.baseBroadcast(b, rec)
}

func baseErr(err error) string {
	var re *altcoin.RPCError
	if errors.As(err, &re) {
		if d, ok := re.Data.(string); ok && len(d) >= 10 {
			if name := htlcErrorName(d[2:10]); name != "" {
				return re.Message + " (" + name + ")"
			}
		}
		return re.Message
	}
	return err.Error()
}

// htlcErrorName names the contract's custom errors from their selectors.
func htlcErrorName(sel string) string {
	for _, n := range []string{"BadTerms()", "Exists()", "NotLocked()", "WrongSecret()", "Expired()", "NotExpired()", "TransferFailed()"} {
		x := altcoin.Selector(n)
		if hex.EncodeToString(x[:]) == strings.ToLower(sel) {
			return strings.TrimSuffix(n, "()")
		}
	}
	return ""
}

func (e *Engine) baseSign(s *Swap, kind string, a *Alt, k altcoin.Key, rec *BaseTxRec) error {
	to, _ := altcoin.ParseEVMAddress(rec.To)
	value, _ := new(big.Int).SetString(rec.Value, 10)
	tip, _ := new(big.Int).SetString(rec.TipCap, 10)
	fc, _ := new(big.Int).SetString(rec.FeeCap, 10)
	data, _ := hex.DecodeString(rec.Data)
	if value == nil {
		value = new(big.Int)
	}
	tx := &altcoin.EVMTx{ChainID: a.Base.ChainID, Nonce: rec.Nonce, TipCap: tip, FeeCap: fc, Gas: rec.Gas, To: to, Value: value, Data: data}
	tx.Sign(k)
	h := tx.Hash()
	rec.Raw = hex.EncodeToString(tx.Raw())
	rec.Hashes = append(rec.Hashes, "0x"+hex.EncodeToString(h[:]))
	rec.SentAt = e.Now().Unix()
	if s.BaseTx == nil {
		s.BaseTx = map[string]*BaseTxRec{}
	}
	s.BaseTx[kind] = rec
	switch kind {
	case "fund":
		s.FundRaw, s.FundTx = rec.Raw, rec.Hashes[len(rec.Hashes)-1]
	case "spend":
		s.SpendRaw, s.SpendTx = rec.Raw, rec.Hashes[len(rec.Hashes)-1]
	}
	return e.saveLocked()
}

func (e *Engine) baseBroadcast(b *BaseConf, rec *BaseTxRec) error {
	raw, _ := hex.DecodeString(rec.Raw)
	if _, err := b.RPC.Send(raw); err != nil && !altcoin.IsKnownTx(err) && !altcoin.IsNonceUsed(err) {
		return fmt.Errorf("the Base network refused the transaction: %v", baseErr(err))
	}
	return nil
}

// baseTxState is what happened to a recorded transaction.
type baseTxState int

const (
	baseNone    baseTxState = iota // nothing recorded
	basePending                    // sent, not mined
	baseMined                      // mined and successful
	baseFailed                     // mined and reverted (nonce and fee used, nothing else)
	baseDropped                    // its nonce was used by another transaction
)

// baseCheck looks up a recorded transaction (any of its fee bumps).
func (e *Engine) baseCheck(s *Swap, kind string, b *BaseConf, from altcoin.EVMAddress) (baseTxState, altcoin.BaseReceipt, error) {
	rec := s.BaseTx[kind]
	if rec == nil {
		return baseNone, altcoin.BaseReceipt{}, nil
	}
	for _, h := range rec.Hashes {
		r, err := b.RPC.Receipt(h)
		if err != nil {
			return 0, r, err
		}
		if r.Found {
			if r.Success {
				return baseMined, r, nil
			}
			return baseFailed, r, nil
		}
	}
	mined, err := b.RPC.Nonce(from, "latest")
	if err != nil {
		return 0, altcoin.BaseReceipt{}, err
	}
	if mined > rec.Nonce {
		// the nonce is used, but none of ours is mined: look once more (a
		// receipt can show up between the two queries)
		for _, h := range rec.Hashes {
			if r, err := b.RPC.Receipt(h); err == nil && r.Found {
				if r.Success {
					return baseMined, r, nil
				}
				return baseFailed, r, nil
			}
		}
		return baseDropped, altcoin.BaseReceipt{}, nil
	}
	return basePending, altcoin.BaseReceipt{}, nil
}

// basePush re-sends a pending transaction, replacing it with a higher fee
// when it has waited too long.
func (e *Engine) basePush(s *Swap, kind string, a *Alt) error {
	rec := s.BaseTx[kind]
	bump := e.T.RefundGrace / 5 // 2 minutes
	if e.Now().Unix()-rec.SentAt < int64(bump/time.Second) {
		return e.baseBroadcast(a.Base, rec)
	}
	k, _, err := baseKey(a)
	if err != nil {
		return err
	}
	tip, _ := new(big.Int).SetString(rec.TipCap, 10)
	fc, _ := new(big.Int).SetString(rec.FeeCap, 10)
	ntip, nfc := pct(tip, baseBumpPercent), pct(fc, baseBumpPercent)
	if _, cur, err := a.Base.fees(); err == nil && cur.Cmp(nfc) > 0 {
		nfc = cur
	}
	if new(big.Int).Mul(nfc, new(big.Int).SetUint64(rec.Gas)).Cmp(big.NewInt(baseMaxFeeWei)) > 0 {
		return e.baseBroadcast(a.Base, rec) // at the cap: wait
	}
	rec.TipCap, rec.FeeCap = ntip.String(), nfc.String()
	e.event(s, "The Base transaction is taking a while; sending it again with a higher fee.")
	if err := e.baseSign(s, kind, a, k, rec); err != nil {
		return err
	}
	return e.baseBroadcast(a.Base, rec)
}

// baseFailedWait: after a failed (reverted) transaction, wait before trying
// again.
func (e *Engine) baseFailedWait(s *Swap, kind string) error {
	if s.XFail == "" {
		s.XFail, s.XFailAt = kind+" reverted", e.Now().Unix()
		e.event(s, "The Base network did not apply the %s transaction (it reverted); trying again later.", kind)
		e.saveLocked()
	}
	wait := 3 * e.T.RefundGrace
	if left := s.XFailAt + int64(wait/time.Second) - e.Now().Unix(); left > 0 {
		return fmt.Errorf("the last Base transaction failed; trying again in %d min", (left+59)/60)
	}
	s.XFail, s.XFailAt = "", 0
	delete(s.BaseTx, kind)
	return nil
}

// ---- the swap steps ------------------------------------------------------------------------

// baseFund locks our coins (approving the contract for USDC first).
func (e *Engine) baseFund(s *Swap) error {
	b, err := e.base(s)
	if err != nil {
		return err
	}
	if err := b.check(); err != nil {
		return err
	}
	a := e.alt(s)
	_, from, err := baseKey(a)
	if err != nil {
		return err
	}
	t, err := e.baseTerms(s)
	if err != nil {
		return err
	}
	if t.sender != from {
		return errors.New("the swap's Base funding address is not this wallet's")
	}
	// already locked (by this or an earlier attempt)?
	if l, err := b.RPC.Lock(b.HTLC, t.id); err != nil {
		return err
	} else if l.State != altcoin.HTLCNone {
		if s.FundTx == "" {
			s.FundTx = "adopted"
			e.event(s, "Your Base lock %s already exists.", idHex(t.id))
		}
		return nil
	}
	st, _, err := e.baseCheck(s, "fund", b, from)
	if err != nil {
		return err
	}
	switch st {
	case basePending:
		return e.basePush(s, "fund", a)
	case baseMined:
		return nil // the lock read above may lag a moment behind
	case baseFailed:
		if err := e.baseFailedWait(s, "fund"); err != nil {
			return err
		}
	}
	if b.Token != (altcoin.EVMAddress{}) {
		al, err := b.RPC.Allowance(b.Token, from, b.HTLC)
		if err != nil {
			return err
		}
		if al.Cmp(t.amount) < 0 {
			ast, ar, err := e.baseCheck(s, "approve", b, from)
			if err != nil {
				return err
			}
			switch ast {
			case basePending:
				return e.basePush(s, "approve", a)
			case baseMined:
				// Mined a while ago yet the allowance is short: another of our
				// USDC locks used it. Approve again rather than wait forever.
				if head, herr := b.RPC.Head("latest"); herr != nil || head.Number <= ar.Block+5 {
					return errors.New("waiting for the USDC approval to show")
				}
				delete(s.BaseTx, "approve")
			case baseFailed:
				if err := e.baseFailedWait(s, "approve"); err != nil {
					return err
				}
			}
			bal, err := b.RPC.TokenBalance(b.Token, from)
			if err != nil {
				return err
			}
			if bal.Cmp(t.amount) < 0 {
				return fmt.Errorf("not enough USDC on Base: %s needed, %s available", altcoin.Format(s.Doge), altcoin.Format(a.Chain.BaseUnits(bal)))
			}
			e.event(s, "Allowing the swap contract to take %s USDC for the lock.", altcoin.Format(s.Doge))
			if err := e.baseSend(s, "approve", a, b.Token, nil, altcoin.ERC20ApproveData(b.HTLC, t.amount)); err != nil {
				return err
			}
			return errors.New("waiting for the USDC approval to be mined")
		}
	}
	value := new(big.Int)
	if b.Token == (altcoin.EVMAddress{}) {
		value = t.amount
	}
	e.event(s, "Locking %s %s on Base for %s, refundable to you from %s.", altcoin.Format(s.Doge), a.Chain.Ticker, t.receiver, when(int64(t.expiry)))
	return e.baseSend(s, "fund", a, b.HTLC, value, altcoin.HTLCLockData(t.receiver, t.token, t.amount, t.hash, t.expiry))
}

// baseSpendTx claims (with the secret) or refunds the lock.
func (e *Engine) baseSpendTx(s *Swap, claim bool, secret [32]byte) error {
	b, err := e.base(s)
	if err != nil {
		return err
	}
	if err := b.check(); err != nil {
		return err
	}
	a := e.alt(s)
	_, from, err := baseKey(a)
	if err != nil {
		return err
	}
	t, err := e.baseTerms(s)
	if err != nil {
		return err
	}
	l, err := b.RPC.Lock(b.HTLC, t.id)
	if err != nil {
		return err
	}
	if l.State == altcoin.HTLCClaimed || l.State == altcoin.HTLCRefunded {
		return nil // done (by us or anyone)
	}
	if l.State != altcoin.HTLCLocked {
		return errors.New("the Base lock does not exist")
	}
	st, _, err := e.baseCheck(s, "spend", b, from)
	if err != nil {
		return err
	}
	if st == basePending && s.XSpend != nil && s.XSpend.Claim == claim {
		return e.basePush(s, "spend", a)
	}
	if st == baseFailed {
		if err := e.baseFailedWait(s, "spend"); err != nil {
			return err
		}
	}
	head, err := b.RPC.Head("latest")
	if err != nil {
		return err
	}
	var data []byte
	what := "Refunding"
	if claim {
		what = "Claiming"
		// the next block's time is about now: never claim at or after expiry
		if uint64(max(head.Time, e.Now().Unix())) >= t.expiry {
			return errors.New("the Base lock's deadline has passed: it can no longer be claimed, only refunded to its owner")
		}
		data = altcoin.HTLCClaimData(t.id, secret)
	} else {
		if uint64(head.Time) < t.expiry {
			return fmt.Errorf("the Base lock can be refunded from %s (block time)", when(int64(t.expiry)))
		}
		data = altcoin.HTLCRefundData(t.id)
	}
	s.XSpend = &xrpSpend{Claim: claim}
	if claim {
		s.XSpend.Secret = hex.EncodeToString(secret[:])
	}
	e.event(s, "%s %s %s on Base.", what, altcoin.Format(s.Doge), a.Chain.Ticker)
	return e.baseSend(s, "spend", a, b.HTLC, nil, data)
}

func (e *Engine) baseRespend(s *Swap) error {
	if s.XSpend == nil {
		return errors.New("no Base claim or refund to send")
	}
	var sec [32]byte
	if s.XSpend.Claim {
		b, err := hex.DecodeString(s.XSpend.Secret)
		if err != nil || len(b) != 32 {
			return errors.New("the stored secret is damaged")
		}
		copy(sec[:], b)
	}
	return e.baseSpendTx(s, s.XSpend.Claim, sec)
}

// baseSecret reads the secret from the contract once the lock is claimed.
func (e *Engine) baseSecret(s *Swap) (secret [32]byte, spendTx string, found bool, err error) {
	b, err := e.base(s)
	if err != nil {
		return secret, "", false, err
	}
	t, err := e.baseTerms(s)
	if err != nil {
		return secret, "", false, err
	}
	l, err := b.RPC.Lock(b.HTLC, t.id)
	if err != nil {
		return secret, "", false, err
	}
	switch l.State {
	case altcoin.HTLCClaimed:
		sec, err := b.RPC.Secret(b.HTLC, t.id)
		if err != nil {
			return secret, "", false, err
		}
		if !altcoin.SecretMatches(sec, t.hash) {
			return secret, "", false, errors.New("the Base lock is claimed but its secret does not match the swap")
		}
		return sec, "claim of " + idHex(t.id), true, nil
	case altcoin.HTLCRefunded:
		return secret, "refund of " + idHex(t.id), false, nil
	}
	return secret, "", false, nil
}

// baseConfs follows one of our transactions by hash.
func (e *Engine) baseConfs(s *Swap, id string) (int, error) {
	b, err := e.base(s)
	if err != nil {
		return 0, err
	}
	if id == "adopted" {
		u, ok, err := e.baseFind(s)
		if err != nil {
			return 0, err
		}
		if !ok {
			return 0, notFound
		}
		return u.Confirmations, nil
	}
	kind := "spend"
	if id == s.FundTx {
		kind = "fund"
	}
	_, from, err := baseKey(e.alt(s))
	if err != nil {
		return 0, err
	}
	st, r, err := e.baseCheck(s, kind, b, from)
	if err != nil {
		return 0, err
	}
	switch st {
	case baseMined:
		head, err := b.safeHead()
		if err != nil {
			return 0, err
		}
		if head < r.Block {
			return 0, nil
		}
		return int(head-r.Block) + 1, nil
	case baseFailed, baseDropped, baseNone:
		if kind == "fund" { // a dropped lock may have been made by an earlier version
			if u, ok, err := e.baseFind(s); err == nil && ok {
				return u.Confirmations, nil
			}
		}
		return 0, notFound
	}
	return 0, nil
}

// ---- balances and sending ------------------------------------------------------------------

func (e *Engine) baseInfo(a *Alt) (addr string, confirmed, pending int64, err error) {
	_, from, err := baseKey(a)
	if err != nil {
		return "", 0, 0, err
	}
	addr = from.String()
	if a.Base == nil || a.Base.RPC == nil {
		return addr, 0, 0, fmt.Errorf("%s is not set up in this wallet", a.Chain.Name)
	}
	if a.Chain.Token(true) {
		v, err := a.Base.RPC.TokenBalance(a.Base.Token, from)
		if err != nil {
			return addr, 0, 0, err
		}
		return addr, a.Chain.BaseUnits(v), 0, nil
	}
	v, err := a.Base.RPC.Balance(from)
	if err != nil {
		return addr, 0, 0, err
	}
	return addr, a.Chain.BaseUnits(v), 0, nil
}

// baseSendCoin pays ETH or USDC to an address (not part of a swap).
func (e *Engine) baseSendCoin(a *Alt, to string, amount int64) (string, int64, error) {
	if a.Base == nil || a.Base.RPC == nil {
		return "", 0, fmt.Errorf("%s is not set up in this wallet", a.Chain.Name)
	}
	if err := a.Chain.CheckAmount(amount); err != nil {
		return "", 0, err
	}
	dst, err := altcoin.ParseEVMAddress(to)
	if err != nil {
		return "", 0, err
	}
	_, from, err := baseKey(a)
	if err != nil {
		return "", 0, err
	}
	if dst == from {
		return "", 0, errors.New("that is this wallet's own Base address")
	}
	if dst == a.Base.HTLC || (a.Base.Token != (altcoin.EVMAddress{}) && dst == a.Base.Token) {
		return "", 0, errors.New("that is a contract address, not a wallet: coins sent there would be lost")
	}
	amt := a.Chain.BaseAmount(amount)
	// never spend what an open swap still has to lock
	var reserved int64
	e.mu.Lock()
	for _, s := range e.st.Swaps {
		if !s.done() && s.Ticker() == a.Chain.Ticker && e.myCoin(s) == a.Chain.Ticker && s.FundTx == "" {
			reserved += s.Doge
		}
	}
	e.mu.Unlock()
	_, conf, _, err := e.baseInfo(a)
	if err != nil {
		return "", 0, err
	}
	if conf-amount < reserved {
		return "", 0, fmt.Errorf("you can send at most %s %s (the rest is needed for your open swaps)", altcoin.Format(max(0, conf-reserved)), a.Chain.Ticker)
	}
	s := &Swap{} // throwaway record for the signer
	if a.Chain.Token(true) {
		err = e.baseSendPlain(s, a, a.Base.Token, nil, altcoin.ERC20TransferData(dst, amt))
	} else {
		err = e.baseSendPlain(s, a, dst, amt, nil)
	}
	if err != nil {
		return "", 0, err
	}
	rec := s.BaseTx["send"]
	fc, _ := new(big.Int).SetString(rec.FeeCap, 10)
	fee := a.Chain.BaseUnits(new(big.Int).Mul(fc, new(big.Int).SetUint64(rec.Gas)))
	if a.Chain.Token(true) {
		fee = new(big.Int).Quo(new(big.Int).Mul(fc, new(big.Int).SetUint64(rec.Gas)), altcoin.WeiPerUnit).Int64() // in ETH units
	}
	return rec.Hashes[0], fee, nil
}

// baseSendPlain is baseSend without saving the engine state (sends).
func (e *Engine) baseSendPlain(s *Swap, a *Alt, to altcoin.EVMAddress, value *big.Int, data []byte) error {
	b := a.Base
	k, from, err := baseKey(a)
	if err != nil {
		return err
	}
	if value == nil {
		value = new(big.Int)
	}
	est, err := b.RPC.EstimateGas(from, to, value, data)
	if err != nil {
		return fmt.Errorf("the Base network would refuse this payment: %v", baseErr(err))
	}
	gas := est + est/5
	tip, fc, err := b.fees()
	if err != nil {
		return err
	}
	bal, err := b.RPC.Balance(from)
	if err != nil {
		return err
	}
	need := new(big.Int).Add(value, new(big.Int).Mul(fc, new(big.Int).SetUint64(gas)))
	if bal.Cmp(need) < 0 {
		return fmt.Errorf("not enough ETH on Base for this payment and its network fee: %s needed, %s available", altcoin.FormatWei(need), altcoin.FormatWei(bal))
	}
	n, err := b.nonce(from)
	if err != nil {
		return err
	}
	tx := &altcoin.EVMTx{ChainID: b.ChainID, Nonce: n, TipCap: tip, FeeCap: fc, Gas: gas, To: to, Value: value, Data: data}
	tx.Sign(k)
	h := tx.Hash()
	if _, err := b.RPC.Send(tx.Raw()); err != nil {
		return fmt.Errorf("the Base network refused the payment: %v", baseErr(err))
	}
	s.BaseTx = map[string]*BaseTxRec{"send": {Nonce: n, Gas: gas, FeeCap: fc.String(), Hashes: []string{"0x" + hex.EncodeToString(h[:])}}}
	return nil
}

// baseGasNeed is the ETH (wei) to keep for a transaction of `gas`.
func baseGasNeed(b *BaseConf, gas uint64) (*big.Int, error) {
	_, fc, err := b.fees()
	if err != nil {
		return nil, err
	}
	return new(big.Int).Mul(fc, new(big.Int).SetUint64(gas)), nil
}

// baseNeed: enough of the coin to lock amount, and ETH for the fees.
func (e *Engine) baseNeed(a *Alt, amount int64) error {
	b, err := baseOf(a)
	if err != nil {
		return err
	}
	if err := b.check(); err != nil {
		return err
	}
	_, from, err := baseKey(a)
	if err != nil {
		return err
	}
	gas := uint64(baseLockGas)
	if a.Chain.Token(true) {
		gas += baseApproveGas
	}
	gasWei, err := baseGasNeed(b, gas)
	if err != nil {
		return err
	}
	gasWei.Mul(gasWei, big.NewInt(2)) // room for a fee bump
	eth, err := b.RPC.Balance(from)
	if err != nil {
		return err
	}
	if a.Chain.Token(true) {
		bal, err := b.RPC.TokenBalance(b.Token, from)
		if err != nil {
			return err
		}
		if a.Chain.BaseUnits(bal) < amount {
			return fmt.Errorf("you need %s USDC on Base; you have %s", altcoin.Format(amount), altcoin.Format(a.Chain.BaseUnits(bal)))
		}
		if eth.Cmp(gasWei) < 0 {
			return fmt.Errorf("you need about %s ETH on Base for the network fees (USDC swaps pay them in ETH); you have %s", altcoin.FormatWei(gasWei), altcoin.FormatWei(eth))
		}
		return nil
	}
	need := new(big.Int).Add(a.Chain.BaseAmount(amount), gasWei)
	if eth.Cmp(need) < 0 {
		return fmt.Errorf("you need %s ETH on Base (the swap plus network fees); you have %s", altcoin.FormatWei(need), altcoin.FormatWei(eth))
	}
	return nil
}

// baseCanReceive: the receiver claims from its own address and pays the
// fee in ETH.
func (e *Engine) baseCanReceive(a *Alt) error {
	b, err := baseOf(a)
	if err != nil {
		return err
	}
	if err := b.check(); err != nil {
		return err
	}
	_, from, err := baseKey(a)
	if err != nil {
		return err
	}
	gasWei, err := baseGasNeed(b, baseClaimGas)
	if err != nil {
		return err
	}
	gasWei.Mul(gasWei, big.NewInt(3))
	if min := big.NewInt(20_000_000_000_000); gasWei.Cmp(min) < 0 { // 0.00002 ETH
		gasWei = min
	}
	eth, err := b.RPC.Balance(from)
	if err != nil {
		return err
	}
	if eth.Cmp(gasWei) < 0 {
		return fmt.Errorf("your Base address needs about %s ETH for the network fee of the claim; send a little ETH (on Base) to %s first", altcoin.FormatWei(gasWei), from)
	}
	return nil
}
