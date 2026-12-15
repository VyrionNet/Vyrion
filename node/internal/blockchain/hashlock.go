package blockchain

// Hash locks (consensus 7, from Params.LockHeight): the account-chain
// equivalent of a Bitcoin HTLC, for atomic swaps and conditional payments.
//
//	Lock:   the sender moves Amount into a lock with a SHA-256 hash, a claim
//	        address, a refund address and an expiry given as BOTH a block
//	        height and a time (seconds, compared with the median time past).
//	Claim:  valid only before expiry: reveals the 32-byte secret whose SHA-256
//	        is the hash; Amount minus the fee goes to the claim address.
//	Refund: valid only once the block height AND the median time past have
//	        both reached the expiry; Amount minus the fee goes to the refund
//	        address.
//
// Claims and refunds may be signed by anyone (a watchtower, or a buyer whose
// claim address holds nothing yet): the coins can only go to the addresses
// fixed in the lock, and the fee is paid out of the locked amount, so the
// signer needs no balance. A lock is claimed or refunded at most once; its id
// is the id of the transaction that created it. Expiry needs both height and
// time so that neither fast blocks (a big miner joining) nor a stalled chain
// can make a lock expire earlier in real time than its creator promised, and
// a claim and a refund can never be valid in the same block.

import (
	"crypto/sha256"
	"errors"
	"fmt"
)

const (
	TxLock = 5 // hash lock: create, claim or refund

	LockCreate = 1
	LockClaim  = 2
	LockRefund = 3

	// MinLockAmount: a lock must hold enough to pay for its own claim or
	// refund, even signed with both keys of a quantum-ready address.
	MinLockAmount = Coin / 100 // 0.01 VYRN
)

// Lock status.
const (
	LockActive   = 0
	LockClaimed  = 1
	LockRefunded = 2
)

// LockOp is the payload of a hash lock transaction. Create uses Tx.Amount
// (the locked amount) and Tx.To (the claim address); claim and refund use ID.
type LockOp struct {
	Op           byte
	Refund       AddrHash // create: where a refund goes
	Hash         [32]byte // create: SHA-256 of the secret
	ExpiryHeight uint64   // create
	ExpiryTime   uint64   // create: unix seconds, compared with median time past
	ID           Hash     // claim, refund: the lock (its create transaction's id)
	Secret       [32]byte // claim
}

// HashLock is a lock in the chain state. Resolved locks are kept (with how
// they ended) so wallets and explorers can show them and read the secret.
type HashLock struct {
	Owner        AddrHash // who locked the coins
	Claim        AddrHash
	Refund       AddrHash
	Amount       uint64
	Hash         [32]byte
	ExpiryHeight uint64
	ExpiryTime   uint64
	Height       uint64 // block that created it
	Status       byte
	ResolvedAt   uint64 // block that claimed or refunded it
	ResolvedTx   Hash
	Fee          uint64   // fee paid out of the lock when it was resolved
	Secret       [32]byte // when claimed
}

// LockExpired reports whether a lock with this expiry is expired for a block
// at height whose parent's median time past is mtp: both must have passed.
func LockExpired(expiryHeight, expiryTime, height uint64, mtp int64) bool {
	return height >= expiryHeight && mtp >= 0 && uint64(mtp) >= expiryTime
}

// LockActiveAt reports whether hash locks are valid in a block at height.
func (p *Params) LockActiveAt(height uint64) bool {
	return p.LockHeight > 0 && height >= p.LockHeight
}

// SenderCost is what a transaction takes from its sender's balance: the
// amount plus the fee, except for claims and refunds, whose fee is paid out
// of the lock.
func (t *Tx) SenderCost() uint64 {
	if t.Kind == TxLock && t.Lock.Op != LockCreate {
		return 0
	}
	return t.Amount + t.Fee
}

// checkLockStateless checks a hash lock transaction's own fields.
func checkLockStateless(t *Tx) error {
	l := &t.Lock
	if t.Fee > MaxSupply {
		return errors.New("fee out of range")
	}
	if len(t.Message) != 0 {
		return errors.New("a hash lock carries no memo")
	}
	switch l.Op {
	case LockCreate:
		switch {
		case t.Amount < MinLockAmount || t.Amount > MaxSupply:
			return fmt.Errorf("a lock must hold at least %s VYRN", FormatUnits(MinLockAmount))
		case t.To == (AddrHash{}) || l.Refund == (AddrHash{}):
			return errors.New("a lock needs a claim address and a refund address")
		case l.Hash == [32]byte{}:
			return errors.New("a lock needs the SHA-256 hash of a secret")
		case l.ExpiryHeight == 0 || l.ExpiryTime == 0:
			return errors.New("a lock needs an expiry height and an expiry time")
		}
	case LockClaim, LockRefund:
		if t.Amount != 0 || t.To != (AddrHash{}) {
			return errors.New("a claim or refund carries no amount or address (they come from the lock)")
		}
		if l.ID == (Hash{}) {
			return errors.New("which lock?")
		}
	default:
		return errors.New("unknown hash lock operation")
	}
	return nil
}

// checkLockCreateAt checks a new lock's expiry for a block at height whose
// parent's median time past is mtp.
func checkLockCreateAt(p *Params, t *Tx, height uint64, mtp int64) error {
	l := &t.Lock
	if !p.LockActiveAt(height) {
		return errors.New("hash locks are valid from block " + itoa(p.LockHeight))
	}
	if l.ExpiryHeight < height+p.LockMinBlocks || l.ExpiryHeight > height+p.LockMaxBlocks {
		return fmt.Errorf("lock expiry height %d must be %d to %d blocks after block %d", l.ExpiryHeight, p.LockMinBlocks, p.LockMaxBlocks, height)
	}
	now := uint64(max(mtp, 0))
	if l.ExpiryTime < now+p.LockMinSecs || l.ExpiryTime > now+p.LockMaxSecs {
		return fmt.Errorf("lock expiry time %d must be %d to %d seconds after the chain's median time %d", l.ExpiryTime, p.LockMinSecs, p.LockMaxSecs, now)
	}
	return nil
}

// checkLockSpend checks a claim or refund of lock rec in a block at height
// (parent median time past mtp).
func checkLockSpend(p *Params, t *Tx, rec *HashLock, height uint64, mtp int64) error {
	l := &t.Lock
	if !p.LockActiveAt(height) {
		return errors.New("hash locks are valid from block " + itoa(p.LockHeight))
	}
	if rec == nil {
		return errors.New("no such lock")
	}
	switch rec.Status {
	case LockClaimed:
		return errors.New("the lock was already claimed")
	case LockRefunded:
		return errors.New("the lock was already refunded")
	}
	if t.Fee >= rec.Amount {
		return errors.New("the fee must be less than the locked amount")
	}
	expired := LockExpired(rec.ExpiryHeight, rec.ExpiryTime, height, mtp)
	switch l.Op {
	case LockClaim:
		if expired {
			return errors.New("the lock has expired: it can only be refunded now")
		}
		if sha256.Sum256(l.Secret[:]) != rec.Hash {
			return errors.New("wrong secret: its SHA-256 does not match the lock")
		}
	case LockRefund:
		if !expired {
			return fmt.Errorf("the lock can be refunded once block %d and median time %d have both passed", rec.ExpiryHeight, rec.ExpiryTime)
		}
	}
	return nil
}

// applyLock runs a hash lock transaction on the block overlay. The sender's
// SenderCost has already been taken.
func applyLock(p *Params, t *Tx, id Hash, locks map[Hash]*HashLock, view func(Hash) *HashLock,
	get func(AddrHash) *Account, height uint64, mtp int64) error {
	l := &t.Lock
	if l.Op == LockCreate {
		if err := checkLockCreateAt(p, t, height, mtp); err != nil {
			return err
		}
		if view(id) != nil { // cannot happen: ids are unique; belt and braces
			return errors.New("lock already exists")
		}
		locks[id] = &HashLock{Owner: t.From(), Claim: t.To, Refund: l.Refund, Amount: t.Amount, Hash: l.Hash,
			ExpiryHeight: l.ExpiryHeight, ExpiryTime: l.ExpiryTime, Height: height}
		return nil
	}
	rec := view(l.ID)
	if err := checkLockSpend(p, t, rec, height, mtp); err != nil {
		return err
	}
	nr := *rec
	nr.ResolvedAt, nr.ResolvedTx, nr.Fee = height, id, t.Fee
	to := rec.Refund
	if l.Op == LockClaim {
		nr.Status, nr.Secret, to = LockClaimed, l.Secret, rec.Claim
	} else {
		nr.Status = LockRefunded
	}
	get(to).Balance += rec.Amount - t.Fee
	locks[l.ID] = &nr
	return nil
}

// FormatUnits formats base units as VYRN with 8 decimals.
func FormatUnits(u uint64) string { return fmt.Sprintf("%d.%08d", u/Coin, u%Coin) }
