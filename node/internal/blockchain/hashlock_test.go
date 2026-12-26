package blockchain

import (
	"crypto/sha256"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var (
	carol  = KeyFromPhrase("carol (watchtower, empty account)")
	carolA = HashPub(carol.Public)
)

func secretPair(tag string) (secret, hash [32]byte) {
	secret = sha256.Sum256([]byte("vyrion test secret " + tag))
	hash = sha256.Sum256(secret[:])
	return
}

func lockTx(from Key, nonce uint64, claim, refund AddrHash, amount uint64, hash [32]byte, expH, expT uint64) *Tx {
	t := &Tx{Kind: TxLock, Chain: Regtest.Magic, To: claim, Amount: amount, Fee: testFee, Nonce: nonce,
		Lock: LockOp{Op: LockCreate, Refund: refund, Hash: hash, ExpiryHeight: expH, ExpiryTime: expT}}
	t.Sign(from)
	return t
}

func claimTx(signer Key, nonce uint64, id Hash, secret [32]byte, fee uint64) *Tx {
	t := &Tx{Kind: TxLock, Chain: Regtest.Magic, Fee: fee, Nonce: nonce, Lock: LockOp{Op: LockClaim, ID: id, Secret: secret}}
	t.Sign(signer)
	return t
}

func refundTx(signer Key, nonce uint64, id Hash, fee uint64) *Tx {
	t := &Tx{Kind: TxLock, Chain: Regtest.Magic, Fee: fee, Nonce: nonce, Lock: LockOp{Op: LockRefund, ID: id}}
	t.Sign(signer)
	return t
}

// mtp is the median time past the next block will be judged by.
func (f *fixture) mtp() uint64 { return uint64(f.c.MinTime() - 1) }

func TestLockEncodingAndStateless(t *testing.T) {
	_, h := secretPair("a")
	s, _ := secretPair("a")
	for _, tx := range []*Tx{
		lockTx(alice, 3, bobA, aliceA, 5*Coin, h, 500, 1_900_000_000),
		claimTx(carol, 0, Hash{1, 2}, s, 50_000),
		refundTx(bob, 7, Hash{9}, 50_000),
	} {
		dec, err := DecodeTx(tx.Bytes())
		if err != nil || !reflect.DeepEqual(dec, tx) || !dec.VerifySig() || dec.ID() != tx.ID() {
			t.Fatalf("op %d round trip: %v", tx.Lock.Op, err)
		}
		if TxSize(tx) != len(tx.Bytes()) {
			t.Fatalf("op %d size %d vs %d", tx.Lock.Op, TxSize(tx), len(tx.Bytes()))
		}
		if err := CheckTxStateless(Regtest, tx); err != nil {
			t.Fatalf("op %d: %v", tx.Lock.Op, err)
		}
	}
	// Unknown operation: not even decodable.
	bad := lockTx(alice, 0, bobA, aliceA, Coin, h, 500, 1_900_000_000)
	raw := bad.Bytes()
	raw[2+4+1+32] = 9 // version, kind, chain, pubkey length+key, then op
	if _, err := DecodeTx(raw); err == nil {
		t.Fatal("unknown lock op decoded")
	}
	cases := map[string]*Tx{
		"tiny":       lockTx(alice, 0, bobA, aliceA, MinLockAmount-1, h, 500, 1_900_000_000),
		"no claim":   lockTx(alice, 0, AddrHash{}, aliceA, Coin, h, 500, 1_900_000_000),
		"no refund":  lockTx(alice, 0, bobA, AddrHash{}, Coin, h, 500, 1_900_000_000),
		"no hash":    lockTx(alice, 0, bobA, aliceA, Coin, [32]byte{}, 500, 1_900_000_000),
		"no time":    lockTx(alice, 0, bobA, aliceA, Coin, h, 500, 0),
		"no height":  lockTx(alice, 0, bobA, aliceA, Coin, h, 0, 1_900_000_000),
		"no lock id": claimTx(carol, 0, Hash{}, s, 1000),
	}
	withAmount := claimTx(carol, 0, Hash{1}, s, 1000)
	withAmount.Amount = 5
	withAmount.Sign(carol)
	cases["claim with amount"] = withAmount
	for name, tx := range cases {
		if CheckTxStateless(Regtest, tx) == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// The secret is signed: changing it breaks the signature.
	c := claimTx(carol, 0, Hash{1}, s, 1000)
	c.Lock.Secret[0] ^= 1
	if c.VerifySig() {
		t.Fatal("signature does not cover the secret")
	}
	if c := claimTx(carol, 0, Hash{1}, s, 1000); c.SenderCost() != 0 || lockTx(alice, 0, bobA, aliceA, Coin, h, 1, 1).SenderCost() != Coin+testFee {
		t.Fatal("SenderCost")
	}
}

func TestLockLifecycle(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, int(Regtest.LockHeight)-2) // tip LockHeight-2
	secret, hash := secretPair("swap1")

	// Before LockHeight: refused.
	early := lockTx(alice, 0, bobA, aliceA, 10*Coin, hash, f.c.Height()+20, f.mtp()+3600)
	if err := f.mp.Add(early); err == nil || !strings.Contains(err.Error(), "from block 220") {
		t.Fatalf("before LockHeight: %v", err)
	}
	if err := f.inBlock(t, early); err == nil || !strings.Contains(err.Error(), "from block 220") {
		t.Fatalf("block with a lock before LockHeight: %v", err)
	}
	f.mine(t, aliceA, 1) // tip LockHeight-1: next block is LockHeight
	if err := f.inBlock(t, lockTx(alice, 0, bobA, aliceA, 10*Coin, hash, f.c.Height()+20, f.mtp()+3600)); err != nil {
		t.Fatalf("lock at LockHeight: %v", err)
	}
	// (that block is in the chain now: the lock exists)
	h := f.c.Height()
	locks := f.c.LocksFor(map[AddrHash]bool{bobA: true})
	if len(locks) != 1 {
		t.Fatalf("locks for bob: %d", len(locks))
	}
	id := locks[0]
	l, ok, _, _ := f.c.Lock(id)
	if !ok || l.Status != LockActive || l.Amount != 10*Coin || l.Claim != bobA || l.Refund != aliceA || l.Owner != aliceA || l.Height != h {
		t.Fatalf("lock record %+v", l)
	}
	if !slices.Contains(f.c.AddressTxs(bobA), id) {
		t.Fatal("the claim address's history does not show the lock")
	}

	// Expiry bounds.
	next := f.c.Height() + 1
	for name, tx := range map[string]*Tx{
		"height too soon": lockTx(alice, 1, bobA, aliceA, Coin, hash, next+Regtest.LockMinBlocks-1, f.mtp()+3600),
		"time too soon":   lockTx(alice, 1, bobA, aliceA, Coin, hash, next+20, f.mtp()+Regtest.LockMinSecs-1),
		"height too far":  lockTx(alice, 1, bobA, aliceA, Coin, hash, next+Regtest.LockMaxBlocks+1, f.mtp()+3600),
		"time too far":    lockTx(alice, 1, bobA, aliceA, Coin, hash, next+20, f.mtp()+Regtest.LockMaxSecs+1),
	} {
		if err := f.mp.Add(tx); err == nil {
			t.Errorf("%s accepted", name)
		}
	}

	// Claim: wrong secret, fee as large as the lock: refused.
	if err := f.mp.Add(claimTx(carol, 0, id, [32]byte{7}, 50_000)); err == nil || !strings.Contains(err.Error(), "wrong secret") {
		t.Fatalf("wrong secret: %v", err)
	}
	if err := f.mp.Add(claimTx(carol, 0, id, secret, 10*Coin)); err == nil {
		t.Fatal("fee equal to the lock accepted")
	}
	// No refund before expiry.
	if err := f.mp.Add(refundTx(carol, 0, id, 50_000)); err == nil || !strings.Contains(err.Error(), "can be refunded once") {
		t.Fatalf("early refund: %v", err)
	}
	// Carol has no coins at all, but can submit the claim: the fee comes out of the lock,
	// and the coins go to Bob, not to her.
	if f.c.Account(carolA).Balance != 0 {
		t.Fatal("carol should be empty")
	}
	cl := claimTx(carol, 0, id, secret, 50_000)
	if err := f.mp.Add(cl); err != nil {
		t.Fatalf("claim by an empty account: %v", err)
	}
	bobBefore := f.c.Account(bobA).Balance
	f.mine(t, aliceA, 1)
	if got := f.c.Account(bobA).Balance - bobBefore; got != 10*Coin-50_000 {
		t.Fatalf("bob got %d", got)
	}
	if a := f.c.Account(carolA); a.Balance != 0 || a.Nonce != 1 {
		t.Fatalf("carol %+v", a)
	}
	l, _, _, _ = f.c.Lock(id)
	if l.Status != LockClaimed || l.Secret != secret || l.ResolvedTx != cl.ID() || l.Fee != 50_000 {
		t.Fatalf("after claim %+v", l)
	}
	if !slices.Contains(f.c.AddressTxs(bobA), cl.ID()) {
		t.Fatal("bob's history does not show the claim")
	}
	// Only once; no refund after a claim.
	if err := f.mp.Add(claimTx(bob, 0, id, secret, 50_000)); err == nil || !strings.Contains(err.Error(), "already claimed") {
		t.Fatalf("second claim: %v", err)
	}
	if err := f.inBlock(t, refundTx(alice, 1, id, 50_000)); err == nil {
		t.Fatal("refund after claim accepted in a block")
	}
}

// Expiry needs BOTH the height and the median time: neither alone ends the
// claim window or opens the refund.
func TestLockExpiryNeedsHeightAndTime(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, int(Regtest.LockHeight)+1)
	s1, h1 := secretPair("height-first")
	s2, h2 := secretPair("time-first")
	next := f.c.Height() + 1
	// Lock 1: height comes quickly (5 blocks), time far (2 hours).
	l1 := lockTx(alice, 0, bobA, aliceA, 3*Coin, h1, next+5, f.mtp()+2*3600)
	// Lock 2: time comes quickly (60 s), height far (200 blocks).
	l2 := lockTx(alice, 1, bobA, aliceA, 3*Coin, h2, next+200, f.mtp()+Regtest.LockMinSecs)
	for _, tx := range []*Tx{l1, l2} {
		if err := f.mp.Add(tx); err != nil {
			t.Fatal(err)
		}
	}
	f.mine(t, aliceA, 1)
	id1, id2 := l1.ID(), l2.ID()
	f.mine(t, aliceA, 15) // 15 blocks, 15 minutes
	// Lock 1: height passed, time not → not expired: claim yes, refund no.
	// Lock 2: time passed, height not → not expired either.
	for _, id := range []Hash{id1, id2} {
		if err := f.mp.Add(refundTx(carol, 0, id, 50_000)); err == nil {
			t.Fatalf("refund with only one of height/time passed (lock %x)", id[:4])
		}
	}
	if err := f.mp.Add(claimTx(carol, 0, id2, s2, 50_000)); err != nil {
		t.Fatalf("claim while only time has passed: %v", err)
	}
	f.mine(t, aliceA, 1)
	// Lock 1: let 2 hours of median time pass.
	f.mine(t, aliceA, 130)
	if err := f.mp.Add(claimTx(carol, 1, id1, s1, 50_000)); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("claim after expiry: %v", err)
	}
	aliceBefore := f.c.Account(aliceA).Balance
	rf := refundTx(carol, 1, id1, 50_000) // anyone can refund; coins go to the refund address
	if err := f.mp.Add(rf); err != nil {
		t.Fatalf("refund after expiry: %v", err)
	}
	f.mine(t, aliceA, 1)
	l, _, _, _ := f.c.Lock(id1)
	if l.Status != LockRefunded || l.ResolvedTx != rf.ID() {
		t.Fatalf("lock 1 %+v", l)
	}
	// alice mined that block too: look at the refund alone
	_ = aliceBefore
	if !slices.Contains(f.c.AddressTxs(aliceA), rf.ID()) {
		t.Fatal("refund not in the refund address's history")
	}
	_, h3 := secretPair("open2")
	if err := f.inBlock(t, lockTx(alice, 2, bobA, aliceA, Coin, h3, f.c.Height()+20, f.mtp()+3600)); err != nil {
		t.Fatal(err)
	}
	checkConserved(t, f)
	if f.c.Account(carolA).Balance != 0 {
		t.Fatal("the watchtower kept coins")
	}
}

// A lock and its claim in the same block; two claims racing; pending claims
// dropped once the lock is resolved.
func TestLockSameBlockAndRaces(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, int(Regtest.LockHeight)+1)
	secret, hash := secretPair("race")
	lk := lockTx(alice, 0, bobA, aliceA, 2*Coin, hash, f.c.Height()+20, f.mtp()+3600)
	if err := f.inBlock(t, lk, claimTx(carol, 0, lk.ID(), secret, 50_000)); err != nil {
		t.Fatalf("lock + claim in one block: %v", err)
	}
	if l, _, _, _ := f.c.Lock(lk.ID()); l.Status != LockClaimed {
		t.Fatal("not claimed")
	}
	// Two claims of one lock in a block: invalid.
	s2, h2 := secretPair("race2")
	lk2 := lockTx(alice, 1, bobA, aliceA, 2*Coin, h2, f.c.Height()+20, f.mtp()+3600)
	if err := f.inBlock(t, lk2); err != nil {
		t.Fatal(err)
	}
	if err := f.inBlock(t, claimTx(carol, 1, lk2.ID(), s2, 50_000), claimTx(bob, 0, lk2.ID(), s2, 50_000)); err == nil {
		t.Fatal("two claims of one lock in a block")
	}
	// Two claims from different signers: the mempool keeps one per lock. A
	// rival at a lower fee is refused; a rival paying 10% more replaces it.
	c1, c2 := claimTx(carol, 1, lk2.ID(), s2, 60_000), claimTx(bob, 0, lk2.ID(), s2, 50_000)
	if err := f.mp.Add(c1); err != nil {
		t.Fatal(err)
	}
	if err := f.mp.Add(c2); err == nil {
		t.Fatal("a second, cheaper claim of one lock was accepted")
	}
	c3 := claimTx(bob, 0, lk2.ID(), s2, 70_000)
	if err := f.mp.Add(c3); err != nil {
		t.Fatalf("a claim paying 10%% more should replace the pending one: %v", err)
	}
	if f.mp.Get(c1.ID()) != nil {
		t.Fatal("the outbid claim stayed in the mempool")
	}
	f.mine(t, aliceA, 1)
	f.mp.Revalidate()
	if f.mp.Get(c3.ID()) != nil {
		t.Fatal("a claim of a resolved lock stayed in the mempool")
	}
	l, _, _, _ := f.c.Lock(lk2.ID())
	if l.Status != LockClaimed {
		t.Fatal("lock 2 not claimed")
	}
	// A lock still open, then check coins are conserved.
	_, h3 := secretPair("open")
	if err := f.inBlock(t, lockTx(alice, 2, bobA, aliceA, 3*Coin, h3, f.c.Height()+20, f.mtp()+3600)); err != nil {
		t.Fatal(err)
	}
	checkConserved(t, f)
}

// checkConserved: balances + coins held in active locks + AgentSpace escrow
// equal the coins mined.
func checkConserved(t *testing.T, f *fixture) {
	t.Helper()
	info := f.c.Info()
	var sum, locked uint64
	f.c.mu.RLock()
	for _, a := range f.c.state.Accounts {
		sum += a.Balance
	}
	for _, j := range f.c.state.Space.Jobs {
		sum += j.Escrow
	}
	for _, l := range f.c.state.Locks {
		if l.Status == LockActive {
			locked += l.Amount
		}
	}
	f.c.mu.RUnlock()
	if locked == 0 {
		t.Fatal("test expects an open lock")
	}
	if sum+locked != info.Minted {
		t.Fatalf("accounts %d + locked %d != minted %d", sum, locked, info.Minted)
	}
}

// Reorgs undo locks, claims and their index entries; a restart rebuilds them.
func TestLockReorgAndRestart(t *testing.T) {
	dir := t.TempDir()
	a := newFixture(t, dir)
	b := newFixture(t, "")
	shared := a.mine(t, aliceA, int(Regtest.LockHeight)+2)
	b.now = a.now
	for _, blk := range shared {
		if _, err := b.c.ProcessBlock(blk.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	secret, hash := secretPair("reorg")
	lk := lockTx(alice, 0, bobA, aliceA, 4*Coin, hash, a.c.Height()+30, a.mtp()+3600)
	if err := a.inBlock(t, lk, claimTx(carol, 0, lk.ID(), secret, 50_000)); err != nil {
		t.Fatal(err)
	}
	lk2 := lockTx(alice, 1, bobA, aliceA, 4*Coin, hash, a.c.Height()+30, a.mtp()+3600)
	if err := a.mp.Add(lk2); err != nil {
		t.Fatal(err)
	}
	a.mine(t, aliceA, 1)
	// restart from disk
	a.c.Close()
	re, err := Open(Regtest, dir)
	if err != nil {
		t.Fatal(err)
	}
	re.Now = a.c.Now
	a.c, a.mp = re, NewMempool(re)
	if l, ok, _, _ := a.c.Lock(lk.ID()); !ok || l.Status != LockClaimed || l.Secret != secret {
		t.Fatalf("after restart: %+v", l)
	}
	if l, ok, _, _ := a.c.Lock(lk2.ID()); !ok || l.Status != LockActive {
		t.Fatal("active lock lost on restart")
	}
	// B's longer branch has neither.
	for _, blk := range b.mine(t, bobA, 4) {
		if _, err := a.c.ProcessBlock(blk.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	if a.c.Tip().Hash != b.c.Tip().Hash {
		t.Fatal("no reorg")
	}
	if _, ok, _, _ := a.c.Lock(lk.ID()); ok {
		t.Fatal("lock survived the reorg")
	}
	if len(a.c.LocksFor(nil)) != 0 {
		t.Fatal("locks left after reorg")
	}
	for _, id := range []Hash{lk.ID(), lk2.ID()} {
		if slices.Contains(a.c.AddressTxs(bobA), id) || slices.Contains(a.c.AddressTxs(aliceA), id) {
			t.Fatal("index kept a reorged-out lock")
		}
	}
	got, info, _, _, _ := stateSnapshot(a.c)
	a.c.mu.Lock()
	if _, err := a.c.rebuild(a.c.best); err != nil {
		t.Fatal(err)
	}
	a.c.mu.Unlock()
	want, winfo, _, _, _ := stateSnapshot(a.c)
	if !reflect.DeepEqual(got, want) || info != winfo {
		t.Fatal("undo differs from rebuild")
	}
}

func TestLockParams(t *testing.T) {
	if Mainnet.LockHeight != 27_500 || Mainnet.LockMinBlocks != 30 || Mainnet.LockMinSecs != 1_800 {
		t.Fatalf("mainnet lock params changed: %d %d %d", Mainnet.LockHeight, Mainnet.LockMinBlocks, Mainnet.LockMinSecs)
	}
	if Mainnet.LockHeight <= Mainnet.PQHeight || Regtest.LockHeight <= Regtest.PQHeight {
		t.Fatal("locks come after stage 2")
	}
	if Testnet.LockHeight != 0 || ConsensusVersion != 7 {
		t.Fatal("testnet has no locks; consensus 7")
	}
	if !LockExpired(10, 100, 10, 100) || LockExpired(10, 100, 9, 1000) || LockExpired(10, 100, 1000, 99) {
		t.Fatal("LockExpired needs both")
	}
}
