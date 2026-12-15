package blockchain

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cloudflare/circl/sign/slhdsa"
)

// The way SLHKeyFromEdSeed feeds FIPS 205 key generation (SK.seed, SK.prf,
// PK.seed from a stream) gives NIST's own answers for SLH-DSA-SHA2-128s.
func TestSLHKeygenMatchesNIST(t *testing.T) {
	read := func(name string) map[string]any {
		f, err := os.Open("../../third_party/circl/sign/slhdsa/testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		z, _ := gzip.NewReader(f)
		var v map[string]any
		if err := json.NewDecoder(z).Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	prompts, results := read("keyGen_prompt.json.gz"), read("keyGen_results.json.gz")
	want := map[float64]map[string]string{}
	for _, g := range results["testGroups"].([]any) {
		gm := g.(map[string]any)
		for _, tc := range gm["tests"].([]any) {
			m := tc.(map[string]any)
			want[m["tcId"].(float64)] = map[string]string{"pk": m["pk"].(string)}
		}
	}
	n := 0
	for _, g := range prompts["testGroups"].([]any) {
		gm := g.(map[string]any)
		if gm["parameterSet"] != "SLH-DSA-SHA2-128s" {
			continue
		}
		for _, tc := range gm["tests"].([]any) {
			m := tc.(map[string]any)
			var stream []byte
			for _, k := range []string{"skSeed", "skPrf", "pkSeed"} {
				b, _ := hex.DecodeString(m[k].(string))
				stream = append(stream, b...)
			}
			pk, _, err := slhdsa.GenerateKey(bytes.NewReader(stream), SLHParams)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := pk.MarshalBinary()
			if !strings.EqualFold(hex.EncodeToString(got), want[m["tcId"].(float64)]["pk"]) {
				t.Fatalf("NIST case %v: got %x", m["tcId"], got)
			}
			n++
		}
	}
	if n == 0 {
		t.Fatal("no SLH-DSA-SHA2-128s key generation vectors found")
	}
	t.Logf("%d NIST key generation cases match", n)
}

// Known answers pinned forever: if these change, every quantum-ready address
// already in use would point to a different SLH-DSA key (coins locked in
// stage 2). Never update these values; fix the code instead.
func TestHybridKnownAnswers(t *testing.T) {
	seed := sha256.Sum256([]byte("vyrion hybrid known answer"))
	pub, priv, err := SLHKeyFromEdSeed(seed[:])
	if err != nil {
		t.Fatal(err)
	}
	const wantPub = "c0b96b15f340e2c0257a0317842dbe5b286976ce927c420372de68141b5fdc4e"
	k := KeyFromSeed(seed[:])
	addr := EncodeAddress(HashPub(HybridPub(k.Public, pub)), Mainnet.AddrVersion)
	const wantAddr = "VNYi48kyv74KrpqeRysmiPT6eSKpUAkQ7c"
	if hex.EncodeToString(pub) != wantPub || addr != wantAddr {
		t.Fatalf("derivation changed: %x %s", pub, addr)
	}
	// The derived key works for stage 2: it signs, and the signature checks
	// against the committed public key only.
	msg := slhdsa.NewMessage([]byte("stage 2 readiness"))
	sig, err := slhdsa.SignDeterministic(&priv, msg, []byte("vyrion"))
	if err != nil || len(sig) != 7856 {
		t.Fatalf("sign: %v len %d", err, len(sig))
	}
	var pk slhdsa.PublicKey
	pk.ID = SLHParams
	if err := pk.UnmarshalBinary(pub); err != nil {
		t.Fatal(err)
	}
	if !slhdsa.Verify(&pk, msg, sig, []byte("vyrion")) {
		t.Fatal("signature from the derived key does not verify")
	}
	sig[100] ^= 1
	if slhdsa.Verify(&pk, msg, sig, []byte("vyrion")) {
		t.Fatal("tampered signature verified")
	}
	// Same seed, same key, every time; a different seed gives a different key.
	again, _, _ := SLHKeyFromEdSeed(seed[:])
	other := sha256.Sum256([]byte("other"))
	diff, _, _ := SLHKeyFromEdSeed(other[:])
	if !bytes.Equal(pub, again) || bytes.Equal(pub, diff) {
		t.Fatal("derivation is not deterministic per seed")
	}
	// The hybrid address differs from the plain one, and the domain matters.
	if HashPub(k.Public) == HashPub(HybridPub(k.Public, pub)) {
		t.Fatal("hybrid and plain addresses collide")
	}
}

// Activation: before HybridHeight a hybrid spend is refused by the mempool and
// in blocks; from HybridHeight it works. Plain keys work throughout, and the
// signature covers the SLH-DSA half of the key.
func TestHybridActivation(t *testing.T) {
	ensureRegtestGenesis()
	p := *Regtest
	p.HybridHeight = 110
	c, err := Open(&p, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(p.GenesisTime, 0)
	c.Now = func() time.Time { return now }
	mp := NewMempool(c)
	ah, err := alice.Hybrid()
	if err != nil {
		t.Fatal(err)
	}
	aliceQ := HashPub(HybridPub(ah.Public, ah.PQPub))
	if aliceQ == aliceA {
		t.Fatal("same address")
	}
	mine := func(to AddrHash, n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			now = now.Add(60 * time.Second)
			b := c.MineBlock(to, mp, 1<<22)
			if ok, err := c.ProcessBlock(b.Bytes()); !ok || err != nil {
				t.Fatalf("block %d: %v", c.Height()+1, err)
			}
		}
	}
	// Mining to a quantum-ready address works before activation (it's just an address).
	mine(aliceQ, 103)
	if c.Account(aliceQ).Available() == 0 {
		t.Fatal("no mature coins on the quantum-ready address")
	}
	mkTx := func(k Key, nonce uint64) *Tx {
		tx := &Tx{Kind: TxTransfer, Chain: p.Magic, To: bobA, Amount: 1_000_000, Fee: testFee, Nonce: nonce}
		tx.Sign(k)
		return tx
	}
	hyb := mkTx(ah, 0)
	if len(hyb.PubKey) != HybridPubSize || hyb.From() != aliceQ || !hyb.VerifySig() {
		t.Fatalf("hybrid tx: key %d bytes, from ok %v, sig ok %v", len(hyb.PubKey), hyb.From() == aliceQ, hyb.VerifySig())
	}
	// It survives encoding (old limit was 32 bytes for the key).
	dec, err := DecodeTx(hyb.Bytes())
	if err != nil || dec.From() != aliceQ || !dec.VerifySig() {
		t.Fatalf("round trip: %v", err)
	}
	// The Ed25519 signature covers the SLH-DSA key: swapping it breaks the tx.
	forged := *hyb
	forged.PubKey = append([]byte(nil), hyb.PubKey...)
	forged.PubKey[40] ^= 1
	if forged.VerifySig() {
		t.Fatal("changing the SLH-DSA half kept the signature valid")
	}
	// Before activation (next block is 104 < 110): refused.
	if err := mp.Add(hyb); err == nil || !strings.Contains(err.Error(), "block 110") {
		t.Fatalf("mempool before activation: %v", err)
	}
	inBlock := func(tx *Tx) error {
		now = now.Add(60 * time.Second)
		tpl := c.NewTemplate(aliceA, nil, mp)
		b := tpl.Assemble([8]byte{}, uint32(now.Unix()), 0)
		b.Txs = append(b.Txs, tx)
		b.Header.MerkleRoot = b.ComputeMerkle()
		mineHeader(b)
		_, err := c.ProcessBlock(b.Bytes())
		return err
	}
	if err := inBlock(hyb); err == nil || !strings.Contains(err.Error(), "quantum-ready") {
		t.Fatalf("block before activation: %v", err)
	}
	// Plain keys keep working before and after.
	if err := mp.Add(mkTx(bob, 0)); err == nil {
		// bob has no coins: the point is the error is about funds, not keys
	} else if strings.Contains(err.Error(), "key") {
		t.Fatalf("plain key refused: %v", err)
	}
	mine(aliceA, 109-int(c.Height())) // tip 109: the next block is 110
	if err := mp.Add(hyb); err != nil {
		t.Fatalf("mempool at activation: %v", err)
	}
	mine(aliceA, 1)
	if c.Height() != 110 || c.Account(bobA).Balance != 1_000_000 || c.Account(aliceQ).Nonce != 1 {
		t.Fatalf("hybrid spend not in block 110: height %d bob %d nonce %d", c.Height(), c.Account(bobA).Balance, c.Account(aliceQ).Nonce)
	}
	// Bad key sizes are refused at any height.
	bad := mkTx(alice, 0)
	bad.PubKey = append(append([]byte(nil), alice.Public...), 1, 2, 3)
	if err := CheckPubKeyAt(&p, bad, 200); err == nil {
		t.Fatal("35-byte key accepted")
	}
	if _, err := DecodeTx(append([]byte{TxVersion, TxTransfer, 0, 0, 0, 0, 65}, make([]byte, 65)...)); err == nil {
		t.Fatal("65-byte key decoded")
	}
}

// Dev and liquidity payouts switch to their quantum-ready addresses at HybridHeight.
func TestHybridDevLiquidityAddresses(t *testing.T) {
	ensureRegtestGenesis()
	p := *Regtest
	p.HybridHeight = 4
	dq, _ := KeyFromPhrase("dev q").Hybrid()
	lq, _ := KeyFromPhrase("liq q").Hybrid()
	p.DevAddressHybrid = EncodeAddress(HashPub(HybridPub(dq.Public, dq.PQPub)), p.AddrVersion)
	p.LiquidityAddrHybrid = EncodeAddress(HashPub(HybridPub(lq.Public, lq.PQPub)), p.AddrVersion)
	if p.DevAddressAt(3) != p.DevAddress || p.DevAddressAt(4) != p.DevAddressHybrid || p.LiquidityAddrAt(3) != p.LiquidityAddr || p.LiquidityAddrAt(5) != p.LiquidityAddrHybrid {
		t.Fatal("address switch heights")
	}
	c, err := Open(&p, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(p.GenesisTime, 0)
	c.Now = func() time.Time { return now }
	for i := 0; i < 6; i++ {
		now = now.Add(60 * time.Second)
		b := c.MineBlock(aliceA, nil, 1<<22)
		if ok, err := c.ProcessBlock(b.Bytes()); !ok || err != nil {
			t.Fatal(err)
		}
	}
	oldDev, _ := DecodeAddress(p.DevAddress, p.AddrVersion)
	newDev, _ := DecodeAddress(p.DevAddressHybrid, p.AddrVersion)
	_, dev, _ := p.Split(1)
	if c.Account(oldDev).Balance != 3*dev || c.Account(newDev).Balance != 3*dev {
		t.Fatalf("dev old %d new %d, want %d each", c.Account(oldDev).Balance, c.Account(newDev).Balance, 3*dev)
	}
	oldLiq, _ := DecodeAddress(p.LiquidityAddr, p.AddrVersion)
	newLiq, _ := DecodeAddress(p.LiquidityAddrHybrid, p.AddrVersion)
	if l := p.LiquidityShare(1); c.Account(oldLiq).Balance != 3*l || c.Account(newLiq).Balance != 3*l {
		t.Fatalf("liquidity old %d new %d", c.Account(oldLiq).Balance, c.Account(newLiq).Balance)
	}
}

func TestMainnetHybridHeight(t *testing.T) {
	if Mainnet.HybridHeight != 21_000 || Testnet.HybridHeight != 0 || ConsensusVersion < 5 {
		t.Fatalf("mainnet %d testnet %d consensus %d", Mainnet.HybridHeight, Testnet.HybridHeight, ConsensusVersion)
	}
	if !Mainnet.HybridActive(21_000) || Mainnet.HybridActive(20_999) {
		t.Fatal("activation boundary")
	}
}

// Mainnet dev and liquidity payouts from block 21,000: the quantum-ready
// addresses of the same wallets (from the vyrion-quantum-address tool).
func TestMainnetHybridPayoutAddresses(t *testing.T) {
	m := Mainnet
	if m.DevAddressAt(20_999) != "VXuG3Km3Y4PAx5FYHUUxY2QyTS8jwpQa75" || m.LiquidityAddrAt(20_999) != "VHs8buiDnzX7htNPKdvDyczCwZGMCuRMHJ" {
		t.Fatal("payout addresses before 21,000 changed")
	}
	if m.DevAddressAt(21_000) != "VF3oyKuXULuH7EAVfbumr6QaDfRnQ2fudm" || m.LiquidityAddrAt(21_000) != "VGMif76x9B8oVXB79N3A4PnqrWsQdsoKr1" {
		t.Fatal("payout addresses from 21,000")
	}
	for _, a := range []string{m.DevAddressHybrid, m.LiquidityAddrHybrid} {
		if _, err := DecodeAddress(a, m.AddrVersion); err != nil {
			t.Fatalf("%s is not a valid mainnet address: %v", a, err)
		}
	}
	if m.DevAddressHybrid == m.DevAddress || m.LiquidityAddrHybrid == m.LiquidityAddr || m.DevAddressHybrid == m.LiquidityAddrHybrid {
		t.Fatal("addresses must all differ")
	}
}
