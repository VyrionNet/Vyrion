package blockchain

import (
	"math/big"
	"strings"
	"testing"
)

func TestAddressesAndVersions(t *testing.T) {
	k := KeyFromPhrase("alice")
	main := AddressFromPub(k.Public, Mainnet.AddrVersion)
	test := AddressFromPub(k.Public, Testnet.AddrVersion)
	if main[0] != 'V' || test[0] != 't' {
		t.Fatalf("prefixes: %s %s", main, test)
	}
	if _, err := DecodeAddress(main, Mainnet.AddrVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeAddress(main, Testnet.AddrVersion); err == nil || !strings.Contains(err.Error(), "different network") {
		t.Fatal("cross-network address must be rejected")
	}
	typo := []byte(main)
	typo[10] = map[bool]byte{true: 'a', false: 'b'}[typo[10] != 'a']
	if _, err := DecodeAddress(string(typo), Mainnet.AddrVersion); err == nil {
		t.Fatal("typo must fail checksum")
	}
	if ChildKey([]byte("seed"), 1).Public.Equal(ChildKey([]byte("seed"), 2).Public) {
		t.Fatal("child keys must differ")
	}
}

func TestBase58RoundTrip(t *testing.T) {
	for _, in := range [][]byte{{0, 0, 1, 2}, {255}, {0}, []byte("hello world")} {
		out, err := Unbase58(Base58(in))
		if err != nil || string(out) != string(in) {
			t.Fatalf("%x -> %s -> %x", in, Base58(in), out)
		}
	}
	if Base58([]byte("hello world")) != "StV1DL6CwTryKyV" {
		t.Fatal("base58 vector")
	}
}

func TestCompactBits(t *testing.T) {
	// Bitcoin genesis bits.
	if BigToCompact(CompactToBig(0x1d00ffff)) != 0x1d00ffff {
		t.Fatal("roundtrip 1d00ffff")
	}
	if Difficulty(0x1d00ffff) != 1 {
		t.Fatalf("difficulty 1: %v", Difficulty(0x1d00ffff))
	}
	want, _ := new(big.Int).SetString("7fffff0000000000000000000000000000000000000000000000000000000000", 16)
	if CompactToBig(0x207fffff).Cmp(want) != 0 {
		t.Fatal("regtest limit")
	}
}

func TestTxAndBlockEncoding(t *testing.T) {
	k := KeyFromPhrase("bob")
	tx := &Tx{Kind: TxTransfer, Chain: Testnet.Magic, To: HashPub(KeyFromPhrase("carol").Public), Amount: 5 * Coin, Fee: testFee, Nonce: 3, Message: []byte("hi")}
	tx.Sign(k)
	if !tx.VerifySig() {
		t.Fatal("sig")
	}
	back, err := DecodeTx(tx.Bytes())
	if err != nil || back.ID() != tx.ID() || !back.VerifySig() {
		t.Fatalf("tx roundtrip: %v", err)
	}
	back.Amount++
	if back.VerifySig() {
		t.Fatal("tampered tx verified")
	}
	cb := &Tx{Kind: TxCoinbase, Height: 7, Payout: HashPub(k.Public), Amount: 12, Message: []byte("pool")}
	b := &Block{Header: Header{Version: 1, Time: 123, Bits: 0x207fffff}, Txs: []*Tx{cb, tx}}
	b.Header.MerkleRoot = b.ComputeMerkle()
	b2, err := DecodeBlock(b.Bytes())
	if err != nil || b2.Header.ID() != b.Header.ID() || len(b2.Txs) != 2 {
		t.Fatalf("block roundtrip: %v", err)
	}
	// Stratum: coinbase = prefix | extranonce | suffix, branch rebuilds root.
	pre, suf := cb.coinbaseParts()
	if string(append(append(pre, cb.ExtraNonce[:]...), suf...)) != string(cb.Bytes()) {
		t.Fatal("coinbase parts")
	}
	ids := []Hash{cb.ID(), tx.ID(), DoubleSHA([]byte("x"))}
	root := ids[0]
	for _, h := range MerkleBranch(ids) {
		root = DoubleSHA(append(root[:], h[:]...))
	}
	if root != MerkleRoot(ids) {
		t.Fatal("merkle branch mismatch")
	}
}

func TestEmissionSchedule(t *testing.T) {
	p := Mainnet
	var total uint64
	for era := uint64(0); era < 64; era++ {
		total += p.Subsidy(era*p.HalvingInterval) * p.HalvingInterval
	}
	if total > MaxSupply || total < MaxSupply*9999/10000 {
		t.Fatalf("total %d vs cap %d", total, MaxSupply)
	}
	m, d, poi := p.Split(0)
	if m+d+poi != p.Subsidy(0) || d != p.Subsidy(0)*1000/10000 {
		t.Fatal("split era 0")
	}
	// After the launch period: miner 50%, dev 10% (no drop), liquidity 0,
	// AI-work reserve 40%; era 1 dev 2.5%; era 2+ dev 0.
	m, d, poi = p.Split(p.LaunchBlocks + 1)
	if s := p.Subsidy(p.LaunchBlocks + 1); m != s/2 || d != s/10 || p.LiquidityShare(p.LaunchBlocks+1) != 0 || poi != s-m-d {
		t.Fatalf("split after launch: %d %d %d", m, d, poi)
	}
	if p.DevBPS(p.HalvingInterval-1) != 1000 || p.DevBPS(p.HalvingInterval) != 250 || p.DevBPS(2*p.HalvingInterval-1) != 250 {
		t.Fatal("dev schedule: 10% to the first halving, then 2.5%")
	}
	// Total dev and liquidity over the whole emission.
	var dev, liq uint64
	for h := uint64(1); h <= p.LaunchBlocks; h++ {
		liq += p.LiquidityShare(h)
	}
	dev = p.LaunchBlocks*(p.Subsidy(1)*LaunchDevBPS/10000) + (p.HalvingInterval-1-p.LaunchBlocks)*(p.Subsidy(1)*1000/10000) +
		p.HalvingInterval*(p.Subsidy(p.HalvingInterval)*250/10000)
	if dev/Coin < 1_181_000 || dev/Coin > 1_181_500 || liq/Coin < 64_600 || liq/Coin > 64_700 {
		t.Fatalf("dev total %d VYRN, liquidity %d VYRN", dev/Coin, liq/Coin)
	}
	t.Logf("dev total %.0f VYRN (%.2f%% of max supply), liquidity %.0f VYRN", float64(dev)/Coin, float64(dev)*100/MaxSupply, float64(liq)/Coin)
	if _, d, _ := p.Split(2 * p.HalvingInterval); d != 0 {
		t.Fatal("dev share must end after era 1")
	}
	t.Logf("initial subsidy %d (%.8f VYRN/block)", p.InitialSubsidy(), float64(p.InitialSubsidy())/Coin)
}

func TestLWMARespondsToHashrate(t *testing.T) {
	p := *Testnet
	p.PowLimitBits = 0x1f7fffff
	times := []int64{0}
	bits := []uint32{0x1e0fffff}
	for i := 1; i <= 61; i++ {
		times = append(times, times[i-1]+30) // blocks twice as fast as target
		bits = append(bits, 0x1e0fffff)
	}
	harder := NextBits(&p, times, bits)
	if CompactToBig(harder).Cmp(CompactToBig(0x1e0fffff)) >= 0 {
		t.Fatal("fast blocks must raise difficulty")
	}
	for i := range times {
		times[i] = int64(i) * 120 // twice as slow
	}
	easier := NextBits(&p, times, bits)
	if CompactToBig(easier).Cmp(CompactToBig(0x1e0fffff)) <= 0 {
		t.Fatal("slow blocks must lower difficulty")
	}
}
