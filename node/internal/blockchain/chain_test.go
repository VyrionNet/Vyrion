package blockchain

import (
	"strings"
	"testing"
	"time"
)

// regtest chain with a fake clock advancing 60s per mined block.
type fixture struct {
	c   *Chain
	mp  *Mempool
	now time.Time
}

func ensureRegtestGenesis() {
	if Regtest.GenesisNonce == 0 {
		g := Genesis(Regtest)
		if HashToBig(g.Header.PoW()).Cmp(CompactToBig(g.Header.Bits)) > 0 {
			Regtest.GenesisNonce = MineGenesisNonce(Regtest)
		}
	}
}

func newFixture(t *testing.T, dir string) *fixture {
	t.Helper()
	ensureRegtestGenesis()
	c, err := Open(Regtest, dir)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{c: c, now: time.Unix(Regtest.GenesisTime, 0)}
	c.Now = func() time.Time { return f.now }
	f.mp = NewMempool(c)
	return f
}

func (f *fixture) mine(t *testing.T, to AddrHash, n int) []*Block {
	t.Helper()
	var out []*Block
	for i := 0; i < n; i++ {
		f.now = f.now.Add(60 * time.Second)
		b := f.c.MineBlock(to, f.mp, 1<<22)
		if b == nil {
			t.Fatal("mining failed")
		}
		if ok, err := f.c.ProcessBlock(b.Bytes()); !ok || err != nil {
			t.Fatalf("block %d rejected: %v", f.c.Height()+1, err)
		}
		out = append(out, b)
	}
	return out
}

var (
	alice  = KeyFromPhrase("alice")
	bob    = KeyFromPhrase("bob")
	aliceA = HashPub(alice.Public)
	bobA   = HashPub(bob.Public)
)

func send(from Key, to AddrHash, amount, nonce uint64) *Tx {
	t := &Tx{Kind: TxTransfer, Chain: Regtest.Magic, To: to, Amount: amount, Fee: testFee, Nonce: nonce}
	t.Sign(from)
	return t
}

func TestMiningRewardsMaturityAndSplit(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, 5)
	acc := f.c.Account(aliceA)
	minerShare, devShare, _ := Regtest.Split(1)
	if acc.Balance != 5*minerShare || acc.Available() != 0 {
		t.Fatalf("immature rewards must be locked: %+v", acc)
	}
	f.mine(t, aliceA, CoinbaseMaturity)
	if f.c.Account(aliceA).Available() != 5*minerShare {
		t.Fatalf("first rewards should have matured: %+v", f.c.Account(aliceA))
	}
	info := f.c.Info()
	n := uint64(5 + CoinbaseMaturity)
	var wantMinted, wantDev, wantLiq, wantPoI uint64
	for h := uint64(1); h <= n; h++ {
		m, d, poi := Regtest.Split(h)
		l := Regtest.LiquidityShare(h)
		if m+d+l+poi != Regtest.Subsidy(h) {
			t.Fatalf("split at %d does not add up", h)
		}
		wantMinted += m + d + l
		wantDev += d
		wantLiq += l
		wantPoI += poi
	}
	if info.Minted != wantMinted || info.PoIAllowance != wantPoI || info.DevPaid != wantDev || info.Liquidity != wantLiq {
		t.Fatalf("accounting %+v", info)
	}
	if Regtest.DevBPS(1) != LaunchDevBPS || devShare != Regtest.Subsidy(1)/10 || Regtest.LiquidityShare(1) != Regtest.Subsidy(1)/10 {
		t.Fatal("launch dev share")
	}
	if Regtest.LiquidityShare(Regtest.LaunchBlocks+1) != 0 || Regtest.DevBPS(Regtest.LaunchBlocks+1) != 1000 {
		t.Fatal("launch period must end")
	}
	if Regtest.LiquidityShare(0) != 0 {
		t.Fatal("nothing before block 1")
	}
	dev, _ := DecodeAddress(Regtest.DevAddress, Regtest.AddrVersion)
	if f.c.Account(dev).Balance != wantDev {
		t.Fatal("dev share not credited")
	}
	liq, _ := DecodeAddress(Regtest.LiquidityAddr, Regtest.AddrVersion)
	if a := f.c.Account(liq); a.Balance != wantLiq || a.Locked == 0 {
		t.Fatalf("liquidity share: %+v want %d (immature part locked)", a, wantLiq)
	}
}

func TestTransfersMempoolAndReplay(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, CoinbaseMaturity+2)
	avail := f.c.Account(aliceA).Available()
	if err := f.mp.Add(send(alice, bobA, avail, 0)); err == nil || !strings.Contains(err.Error(), "insufficient") {
		t.Fatalf("amount+fee over balance must fail: %v", err)
	}
	t1 := send(alice, bobA, 2*Coin, 0)
	t2 := send(alice, bobA, 1*Coin, 1)
	if err := f.mp.Add(t2); err == nil {
		t.Fatal("nonce gap must be rejected")
	}
	if err := f.mp.Add(t1); err != nil {
		t.Fatal(err)
	}
	if err := f.mp.Add(t2); err != nil {
		t.Fatal(err)
	}
	// replace-by-fee for nonce 1
	t2b := &Tx{Kind: TxTransfer, Chain: Regtest.Magic, To: bobA, Amount: Coin, Fee: 5 * testFee, Nonce: 1}
	t2b.Sign(alice)
	if err := f.mp.Add(t2b); err != nil {
		t.Fatalf("RBF: %v", err)
	}
	if f.mp.Size() != 2 {
		t.Fatalf("mempool size %d", f.mp.Size())
	}
	before := f.c.Account(aliceA).Balance
	blocks := f.mine(t, aliceA, 1)
	if len(blocks[0].Txs) != 3 || f.mp.Size() != 0 {
		t.Fatalf("block should include both txs: %d, mempool %d", len(blocks[0].Txs), f.mp.Size())
	}
	minerShare, _, _ := Regtest.Split(f.c.Height())
	if got := f.c.Account(bobA).Balance; got != 3*Coin {
		t.Fatalf("bob balance %d", got)
	}
	wantAlice := before - 3*Coin - testFee - 5*testFee + minerShare + testFee + 5*testFee // alice mined it: fees come back
	if got := f.c.Account(aliceA).Balance; got != wantAlice {
		t.Fatalf("alice balance %d want %d", got, wantAlice)
	}
	if err := f.mp.Add(t1); err == nil {
		t.Fatal("replay of confirmed tx must fail")
	}
	wrongNet := &Tx{Kind: TxTransfer, Chain: Testnet.Magic, To: bobA, Amount: 1, Fee: testFee, Nonce: 2}
	wrongNet.Sign(alice)
	if err := f.mp.Add(wrongNet); err == nil {
		t.Fatal("cross-network replay must fail")
	}
	if loc, ok := f.c.TxLocation(t1.ID()); !ok || loc.Height != f.c.Height() {
		t.Fatal("tx index")
	}
	if len(f.c.AddressTxs(bobA)) != 2 {
		t.Fatal("address index")
	}
}

func TestInvalidBlocksRejected(t *testing.T) {
	f := newFixture(t, "")
	f.mine(t, aliceA, 2)
	f.now = f.now.Add(60 * time.Second)

	tpl := f.c.NewTemplate(aliceA, nil, f.mp)
	good := f.c.MineBlock(aliceA, f.mp, 1<<22)

	over := tpl.Assemble([8]byte{}, uint32(f.now.Unix()), 0)
	over.Txs[0].Amount = tpl.Reward + 1
	over.Header.MerkleRoot = over.ComputeMerkle()
	mineHeader(over)
	if _, err := f.c.ProcessBlock(over.Bytes()); err == nil || !strings.Contains(err.Error(), "coinbase claims") {
		t.Fatalf("over-claim: %v", err)
	}

	badBits := *good
	badBits.Header.Bits = 0x1f00ffff
	if _, err := f.c.ProcessBlock(badBits.Bytes()); err == nil || !strings.Contains(err.Error(), "difficulty bits") {
		t.Fatalf("bits: %v", err)
	}
	future := tpl.Assemble([8]byte{1}, uint32(f.now.Unix()+3600), 0)
	mineHeader(future)
	if _, err := f.c.ProcessBlock(future.Bytes()); err == nil || !strings.Contains(err.Error(), "future") {
		t.Fatalf("future time: %v", err)
	}
	tampered := *good
	tampered.Txs = append([]*Tx{}, good.Txs...)
	tampered.Txs = append(tampered.Txs, send(bob, aliceA, 1, 0))
	if _, err := f.c.ProcessBlock(tampered.Bytes()); err == nil || !strings.Contains(err.Error(), "merkle") {
		t.Fatalf("merkle: %v", err)
	}
	if ok, err := f.c.ProcessBlock(good.Bytes()); !ok || err != nil {
		t.Fatalf("good block: %v", err)
	}
	if _, err := f.c.ProcessBlock(good.Bytes()); err != ErrDuplicate {
		t.Fatal("duplicate")
	}
}

func mineHeader(b *Block) {
	target := CompactToBig(b.Header.Bits)
	for n := uint32(0); ; n++ {
		b.Header.Nonce = n
		if HashToBig(b.Header.PoW()).Cmp(target) <= 0 {
			return
		}
	}
}

func TestReorgToMostWorkChain(t *testing.T) {
	a := newFixture(t, "")
	b := newFixture(t, "")
	shared := a.mine(t, aliceA, 3)
	for _, blk := range shared {
		if _, err := b.c.ProcessBlock(blk.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	b.now = a.now
	aFork := a.mine(t, aliceA, 2) // A: 5 blocks
	bFork := b.mine(t, bobA, 4)   // B: 7 blocks
	if aFork[0].Header.ID() == bFork[0].Header.ID() {
		t.Fatal("forks should differ")
	}
	for _, blk := range bFork {
		if _, err := a.c.ProcessBlock(blk.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	if a.c.Tip().Hash != b.c.Tip().Hash || a.c.Height() != 7 {
		t.Fatalf("A should reorg to B's longer chain: height %d", a.c.Height())
	}
	if a.c.Account(bobA).Balance != b.c.Account(bobA).Balance || a.c.Account(aliceA).Balance != b.c.Account(aliceA).Balance {
		t.Fatal("state after reorg must match")
	}
	if a.c.IsMain(aFork[0].Header.ID()) {
		t.Fatal("old fork should be off the main chain")
	}
}

func TestPersistence(t *testing.T) {
	dir := t.TempDir()
	f := newFixture(t, dir)
	f.mine(t, aliceA, 4)
	tip, bal := f.c.Tip().Hash, f.c.Account(aliceA).Balance
	f.c.Close()
	g := newFixture(t, dir)
	g.now = f.now
	if g.c.Tip().Hash != tip || g.c.Account(aliceA).Balance != bal {
		t.Fatal("chain not restored from disk")
	}
	if loc := g.c.Locator(); len(loc) != 5 {
		t.Fatalf("locator %d", len(loc))
	}
	if n := len(g.c.BlocksAfter([]Hash{g.c.NodeAt(2).Hash}, 10)); n != 2 {
		t.Fatalf("blocks after: %d", n)
	}
}

// testFee comfortably exceeds the minimum relay fee for any test transaction.
const testFee = 10_000
