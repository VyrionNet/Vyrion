package basetest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"math/big"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
)

// The compiled VyrionHTLC contract, run in the simulated EVM.

type world struct {
	t     *testing.T
	c     *Chain
	now   time.Time
	alice altcoin.Key // payer
	bob   altcoin.Key // receiver
	eve   altcoin.Key // a third party
}

var eth = big.NewInt(1e18)

func newWorld(t *testing.T) *world {
	w := &world{t: t, now: time.Unix(1_800_000_000, 0)}
	w.c = New(8453)
	w.c.Now = func() time.Time { return w.now }
	w.alice = altcoin.KeyFromBytes(bytes.Repeat([]byte{1}, 32))
	w.bob = altcoin.KeyFromBytes(bytes.Repeat([]byte{2}, 32))
	w.eve = altcoin.KeyFromBytes(bytes.Repeat([]byte{3}, 32))
	for _, k := range []altcoin.Key{w.alice, w.bob, w.eve} {
		w.c.Fund(k.EVMAddress(), new(big.Int).Mul(eth, big.NewInt(10)), big.NewInt(1_000_000_000)) // 10 ETH, 1,000 USDC
	}
	return w
}

// send signs and submits a transaction; it returns the receipt.
func (w *world) send(k altcoin.Key, to Addr, value *big.Int, data []byte) *Receipt {
	w.t.Helper()
	n, _ := new(big.Int).SetString(w.rpcNonce(k.EVMAddress()), 0)
	tx := &altcoin.EVMTx{ChainID: 8453, Nonce: n.Uint64(), TipCap: big.NewInt(1_000_000), FeeCap: big.NewInt(100_000_000), Gas: 500_000, To: to, Value: value, Data: data}
	tx.Sign(k)
	h, err := w.c.Submit(tx.Raw())
	if err != nil {
		w.t.Fatal(err)
	}
	return w.c.Receipt(h)
}

func (w *world) rpcNonce(a Addr) string {
	w.c.mu.Lock()
	defer w.c.mu.Unlock()
	return hexu(w.c.st.get(a).nonce)
}

func (w *world) lockOf(id [32]byte) altcoin.BaseLock {
	out, ok := w.c.View(w.c.HTLC, altcoin.ABICall("locks(bytes32)", id))
	if !ok {
		w.t.Fatal("locks() failed")
	}
	words, _ := altcoin.ABIWords(out)
	if len(words) != 8 {
		w.t.Fatalf("locks() returned %d words", len(words))
	}
	l := altcoin.BaseLock{Amount: altcoin.WordUint(words[3]), Hash: words[4], Expiry: altcoin.WordUint(words[5]).Uint64(),
		State: int(altcoin.WordUint(words[6]).Int64()), Block: altcoin.WordUint(words[7]).Uint64()}
	l.Sender, _ = altcoin.WordAddr(words[0])
	l.Receiver, _ = altcoin.WordAddr(words[1])
	l.Token, _ = altcoin.WordAddr(words[2])
	return l
}

// reverted checks that a transaction failed with the contract's custom error.
func reverted(t *testing.T, r *Receipt, errSig string) {
	t.Helper()
	sel := altcoin.Selector(errSig)
	if r.Success || len(r.Revert) < 4 || !bytes.Equal(r.Revert[:4], sel[:]) {
		t.Fatalf("expected revert %s, got success=%v data=%x", errSig, r.Success, r.Revert)
	}
}

func secretPair(b byte) ([32]byte, [32]byte) {
	var s [32]byte
	s[0] = b
	return s, sha256.Sum256(s[:])
}

func TestHTLCETH(t *testing.T) {
	w := newWorld(t)
	s, h := secretPair(7)
	exp := uint64(w.now.Unix() + 3600)
	amt := new(big.Int).Div(eth, big.NewInt(10)) // 0.1 ETH
	a, b := w.alice.EVMAddress(), w.bob.EVMAddress()
	id := altcoin.BaseLockID(a, b, Addr{}, amt, h, exp)
	// lockId() in the contract agrees with Go
	out, _ := w.c.View(w.c.HTLC, altcoin.ABICall("lockId(address,address,address,uint256,bytes32,uint64)", a, b, Addr{}, amt, h, exp))
	if !bytes.Equal(out, id[:]) {
		t.Fatalf("lockId differs: %x vs %x", out, id)
	}
	// wrong value is refused
	reverted(t, w.send(w.alice, w.c.HTLC, big.NewInt(1), altcoin.HTLCLockData(b, Addr{}, amt, h, exp)), "BadTerms()")
	r := w.send(w.alice, w.c.HTLC, amt, altcoin.HTLCLockData(b, Addr{}, amt, h, exp))
	if !r.Success {
		t.Fatalf("lock failed: %x", r.Revert)
	}
	l := w.lockOf(id)
	if l.State != altcoin.HTLCLocked || l.Sender != a || l.Receiver != b || l.Amount.Cmp(amt) != 0 || l.Hash != h || l.Expiry != exp || l.Block != r.Block {
		t.Fatalf("stored lock %+v", l)
	}
	if len(r.Logs) != 1 || r.Logs[0].Topics[1] != id {
		t.Fatal("Locked event")
	}
	// the same lock again is refused
	reverted(t, w.send(w.alice, w.c.HTLC, amt, altcoin.HTLCLockData(b, Addr{}, amt, h, exp)), "Exists()")
	// refund before expiry, and a wrong secret, are refused
	reverted(t, w.send(w.alice, w.c.HTLC, new(big.Int), altcoin.HTLCRefundData(id)), "NotExpired()")
	wrong, _ := secretPair(8)
	reverted(t, w.send(w.eve, w.c.HTLC, new(big.Int), altcoin.HTLCClaimData(id, wrong)), "WrongSecret()")
	// anyone may claim, but the coins go to the receiver
	bob0 := w.c.Balance(b)
	if r := w.send(w.eve, w.c.HTLC, new(big.Int), altcoin.HTLCClaimData(id, s)); !r.Success {
		t.Fatalf("claim failed: %x", r.Revert)
	}
	if got := new(big.Int).Sub(w.c.Balance(b), bob0); got.Cmp(amt) != 0 {
		t.Fatalf("receiver got %s", got)
	}
	out, _ = w.c.View(w.c.HTLC, altcoin.ABICall("secrets(bytes32)", id))
	if !bytes.Equal(out, s[:]) {
		t.Fatal("secret not stored")
	}
	if w.lockOf(id).State != altcoin.HTLCClaimed {
		t.Fatal("state")
	}
	// nothing more can happen to it
	w.now = w.now.Add(2 * time.Hour)
	reverted(t, w.send(w.alice, w.c.HTLC, new(big.Int), altcoin.HTLCRefundData(id)), "NotLocked()")
	reverted(t, w.send(w.bob, w.c.HTLC, new(big.Int), altcoin.HTLCClaimData(id, s)), "NotLocked()")
}

func TestHTLCUSDCAndRefund(t *testing.T) {
	w := newWorld(t)
	s, h := secretPair(9)
	exp := uint64(w.now.Unix() + 3600)
	amt := big.NewInt(250_000_000) // 250 USDC
	a, b := w.alice.EVMAddress(), w.bob.EVMAddress()
	// without approval the lock fails
	if r := w.send(w.alice, w.c.HTLC, new(big.Int), altcoin.HTLCLockData(b, w.c.USDC, amt, h, exp)); r.Success {
		t.Fatal("lock without approval accepted")
	}
	if r := w.send(w.alice, w.c.USDC, new(big.Int), altcoin.ERC20ApproveData(w.c.HTLC, amt)); !r.Success {
		t.Fatal("approve")
	}
	// ETH sent with a token lock is refused
	reverted(t, w.send(w.alice, w.c.HTLC, big.NewInt(1), altcoin.HTLCLockData(b, w.c.USDC, amt, h, exp)), "BadTerms()")
	r := w.send(w.alice, w.c.HTLC, new(big.Int), altcoin.HTLCLockData(b, w.c.USDC, amt, h, exp))
	if !r.Success {
		t.Fatalf("lock: %x", r.Revert)
	}
	id := altcoin.BaseLockID(a, b, w.c.USDC, amt, h, exp)
	if w.c.TokenBalance(w.c.HTLC).Cmp(amt) != 0 || w.c.TokenBalance(a).Int64() != 750_000_000 {
		t.Fatal("token balances after lock")
	}
	// at expiry: no claim, refund (by anyone) to the payer
	w.now = time.Unix(int64(exp), 0)
	reverted(t, w.send(w.bob, w.c.HTLC, new(big.Int), altcoin.HTLCClaimData(id, s)), "Expired()")
	if r := w.send(w.eve, w.c.HTLC, new(big.Int), altcoin.HTLCRefundData(id)); !r.Success {
		t.Fatalf("refund: %x", r.Revert)
	}
	if w.c.TokenBalance(a).Int64() != 1_000_000_000 || w.c.TokenBalance(w.c.HTLC).Sign() != 0 {
		t.Fatal("refund did not return the USDC")
	}
	if w.lockOf(id).State != altcoin.HTLCRefunded {
		t.Fatal("state")
	}
}

func TestHTLCRefusesBadTerms(t *testing.T) {
	w := newWorld(t)
	_, h := secretPair(1)
	b := w.bob.EVMAddress()
	now := uint64(w.now.Unix())
	amt := big.NewInt(1000)
	other := w.c.deployToken(t)
	for name, c := range map[string]struct {
		to     Addr
		token  Addr
		amount *big.Int
		hash   [32]byte
		exp    uint64
		value  *big.Int
	}{
		"zero receiver": {Addr{}, Addr{}, amt, h, now + 600, amt},
		"to yourself":   {w.alice.EVMAddress(), Addr{}, amt, h, now + 600, amt},
		"zero amount":   {b, Addr{}, new(big.Int), h, now + 600, new(big.Int)},
		"zero hash":     {b, Addr{}, amt, [32]byte{}, now + 600, amt},
		"expiry passed": {b, Addr{}, amt, h, now - 1, amt},
		"over 7 days":   {b, Addr{}, amt, h, now + 8*86400, amt},
		"other token":   {b, other, amt, h, now + 600, new(big.Int)},
	} {
		r := w.send(w.alice, w.c.HTLC, c.value, altcoin.HTLCLockData(c.to, c.token, c.amount, c.hash, c.exp))
		if sel := altcoin.Selector("BadTerms()"); r.Success || !bytes.HasPrefix(r.Revert, sel[:]) {
			t.Fatalf("%s: success=%v revert=%x", name, r.Success, r.Revert)
		}
	}
}

func (c *Chain) deployToken(t *testing.T) Addr {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deploy(Bytecode("TestToken", false))
}

// A token that takes a fee on transfers must be refused (the amount that
// arrives would not be the amount locked).
func TestHTLCRefusesFeeOnTransfer(t *testing.T) {
	w := newWorld(t)
	_, h := secretPair(2)
	amt := big.NewInt(100_000_000)
	w.c.CallAs(w.c.Deployer, w.c.USDC, altcoin.ABICall("setFee(uint256)", big.NewInt(100))) // 1%
	w.send(w.alice, w.c.USDC, new(big.Int), altcoin.ERC20ApproveData(w.c.HTLC, amt))
	reverted(t, w.send(w.alice, w.c.HTLC, new(big.Int), altcoin.HTLCLockData(w.bob.EVMAddress(), w.c.USDC, amt, h, uint64(w.now.Unix()+600))), "BadTerms()")
	if w.c.TokenBalance(w.alice.EVMAddress()).Int64() != 1_000_000_000 {
		t.Fatal("the failed lock moved tokens")
	}
}

// If USDC freezes the receiver, the claim fails and nothing is revealed;
// the payer refunds after expiry.
func TestHTLCFrozenReceiver(t *testing.T) {
	w := newWorld(t)
	s, h := secretPair(3)
	exp := uint64(w.now.Unix() + 600)
	amt := big.NewInt(10_000_000)
	a, b := w.alice.EVMAddress(), w.bob.EVMAddress()
	w.send(w.alice, w.c.USDC, new(big.Int), altcoin.ERC20ApproveData(w.c.HTLC, amt))
	w.send(w.alice, w.c.HTLC, new(big.Int), altcoin.HTLCLockData(b, w.c.USDC, amt, h, exp))
	id := altcoin.BaseLockID(a, b, w.c.USDC, amt, h, exp)
	w.c.CallAs(w.c.Deployer, w.c.USDC, altcoin.ABICall("setFrozen(address,bool)", b, big.NewInt(1)))
	reverted(t, w.send(w.bob, w.c.HTLC, new(big.Int), altcoin.HTLCClaimData(id, s)), "TransferFailed()")
	out, _ := w.c.View(w.c.HTLC, altcoin.ABICall("secrets(bytes32)", id))
	if !bytes.Equal(out, make([]byte, 32)) {
		t.Fatal("a failed claim left the secret behind")
	}
	w.now = time.Unix(int64(exp), 0)
	if r := w.send(w.alice, w.c.HTLC, new(big.Int), altcoin.HTLCRefundData(id)); !r.Success {
		t.Fatal("refund after a failed claim")
	}
}

// A payer contract that re-enters refund() when it receives ETH cannot get
// paid twice; the contract's balance stays right.
func TestHTLCReentrancy(t *testing.T) {
	w := newWorld(t)
	_, h := secretPair(4)
	c := w.c
	c.mu.Lock()
	re := c.deploy(append(Bytecode("Reenter", false), altcoin.ABIEncode(c.HTLC)...))
	c.mu.Unlock()
	exp := uint64(w.now.Unix() + 600)
	amt := new(big.Int).Div(eth, big.NewInt(100))
	if r := w.send(w.alice, re, amt, altcoin.ABICall("lockFor(address,bytes32,uint64)", w.bob.EVMAddress(), h, exp)); !r.Success {
		t.Fatalf("lockFor: %x", r.Revert)
	}
	// a second lock by someone else, so the contract holds more than one
	other := altcoin.BaseLockID(w.eve.EVMAddress(), w.bob.EVMAddress(), Addr{}, amt, h, exp)
	w.send(w.eve, c.HTLC, amt, altcoin.HTLCLockData(w.bob.EVMAddress(), Addr{}, amt, h, exp))
	w.now = time.Unix(int64(exp), 0)
	id := altcoin.BaseLockID(re, w.bob.EVMAddress(), Addr{}, amt, h, exp)
	r := w.send(w.alice, c.HTLC, new(big.Int), altcoin.HTLCRefundData(id))
	// the re-entrant refund reverts inside receive(), so the whole refund fails
	reverted(t, r, "TransferFailed()")
	if got := c.Balance(c.HTLC); got.Cmp(new(big.Int).Mul(amt, big.NewInt(2))) != 0 {
		t.Fatalf("contract balance %s after the re-entrancy attempt", got)
	}
	if w.lockOf(other).State != altcoin.HTLCLocked {
		t.Fatal("the other lock was touched")
	}
}

// The wallet recognises the deployed contract, and nothing else.
func TestHTLCCodeCheck(t *testing.T) {
	w := newWorld(t)
	w.c.mu.Lock()
	code := w.c.st.get(w.c.HTLC).code
	tok := w.c.st.get(w.c.USDC).code
	w.c.mu.Unlock()
	if err := altcoin.VerifyHTLCCode(code, w.c.USDC); err != nil {
		t.Fatal(err)
	}
	if altcoin.VerifyHTLCCode(code, w.c.Deployer) == nil {
		t.Fatal("accepted for another USDC address")
	}
	if altcoin.VerifyHTLCCode(tok, w.c.USDC) == nil || altcoin.VerifyHTLCCode(nil, w.c.USDC) == nil {
		t.Fatal("accepted another contract / no contract")
	}
}

// The swap page appends Base's builder-code suffix (ERC-8021) to its
// transactions' calldata; the contract and the token must ignore it.
func TestBuilderCodeSuffixIgnored(t *testing.T) {
	w := newWorld(t)
	suffix, _ := hex.DecodeString("62635f313077736f3167350b0080218021802180218021802180218021")
	with := func(d []byte) []byte { return append(append([]byte(nil), d...), suffix...) }
	secret := sha256.Sum256([]byte("builder"))
	hash := sha256.Sum256(secret[:])
	amt := big.NewInt(25_000_000)
	exp := uint64(w.now.Unix() + 7200)
	if r := w.send(w.alice, w.c.USDC, new(big.Int), with(altcoin.ERC20ApproveData(w.c.HTLC, amt))); !r.Success {
		t.Fatal("approve with suffix failed")
	}
	if r := w.send(w.alice, w.c.HTLC, new(big.Int), with(altcoin.HTLCLockData(w.bob.EVMAddress(), w.c.USDC, amt, hash, exp))); !r.Success {
		t.Fatalf("lock with suffix failed: %x", r.Revert)
	}
	id := altcoin.BaseLockID(w.alice.EVMAddress(), w.bob.EVMAddress(), w.c.USDC, amt, hash, exp)
	if l := w.lockOf(id); l.State != altcoin.HTLCLocked || l.Amount.Cmp(amt) != 0 || l.Expiry != exp {
		t.Fatalf("lock: %+v", l)
	}
	// ETH lock and its refund, both with the suffix
	eamt := big.NewInt(1e15)
	if r := w.send(w.alice, w.c.HTLC, eamt, with(altcoin.HTLCLockData(w.bob.EVMAddress(), altcoin.EVMAddress{}, eamt, hash, exp))); !r.Success {
		t.Fatalf("ETH lock with suffix failed: %x", r.Revert)
	}
	eid := altcoin.BaseLockID(w.alice.EVMAddress(), w.bob.EVMAddress(), altcoin.EVMAddress{}, eamt, hash, exp)
	w.now = w.now.Add(3 * time.Hour)
	w.c.Mine()
	if r := w.send(w.eve, w.c.HTLC, new(big.Int), with(altcoin.HTLCRefundData(eid))); !r.Success {
		t.Fatalf("refund with suffix failed: %x", r.Revert)
	}
	if l := w.lockOf(eid); l.State != altcoin.HTLCRefunded {
		t.Fatalf("ETH lock state %d", l.State)
	}
	if r := w.send(w.bob, w.c.HTLC, new(big.Int), with(altcoin.HTLCClaimData(id, secret))); r.Success {
		t.Fatal("claim after expiry succeeded")
	}
}
