package blockchain

import (
	"crypto/ed25519"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"
)

const pqFee = 200_000 // a dual-signed transfer is ~8 KB

func dualSend(t *testing.T, k Key, to AddrHash, amount, nonce uint64) *Tx {
	t.Helper()
	tx := &Tx{Kind: TxTransfer, Chain: Regtest.Magic, To: to, Amount: amount, Fee: pqFee, Nonce: nonce}
	if err := tx.SignDual(k); err != nil {
		t.Fatal(err)
	}
	return tx
}

func hybridSend(t *testing.T, k Key, to AddrHash, amount, nonce uint64) *Tx {
	t.Helper()
	h, err := k.Hybrid()
	if err != nil {
		t.Fatal(err)
	}
	tx := &Tx{Kind: TxTransfer, Chain: Regtest.Magic, To: to, Amount: amount, Fee: pqFee, Nonce: nonce}
	tx.Sign(h)
	return tx
}

// switchTx is a quantum switch signed by the regtest switch keys (all of them
// unless only says otherwise), paid by payer.
func switchTx(payer Key, nonce, activateAt uint64, only ...int) *Tx {
	tx := &Tx{Kind: TxQuantum, Chain: Regtest.Magic, Fee: testFee, Nonce: nonce,
		Quantum: QuantumOp{Switch: QuantumSwitchRequire, ActivateAt: activateAt}}
	keys := []int{0, 1, 2}
	if len(only) > 0 {
		keys = only
	}
	for _, i := range keys {
		tx.Quantum.SignSwitch(Regtest.Magic, i, RegtestSwitchKey(i).Private)
	}
	tx.Sign(payer)
	return tx
}

// inBlock tries to add one block carrying the template's txs plus extra.
func (f *fixture) inBlock(t *testing.T, extra ...*Tx) error {
	t.Helper()
	f.now = f.now.Add(60e9)
	tpl := f.c.NewTemplate(aliceA, nil, f.mp)
	b := tpl.Assemble([8]byte{}, uint32(f.now.Unix()), 0)
	b.Txs = append(b.Txs, extra...)
	b.Header.MerkleRoot = b.ComputeMerkle()
	mineHeader(b)
	_, err := f.c.ProcessBlock(b.Bytes())
	return err
}

func aliceQAddr(t *testing.T) AddrHash {
	h, err := alice.Hybrid()
	if err != nil {
		t.Fatal(err)
	}
	return HashPub(HybridPub(h.Public, h.PQPub))
}

func TestDualSignatureEncodingAndID(t *testing.T) {
	tx := dualSend(t, alice, bobA, 5*Coin, 0)
	if len(tx.Sig) != DualSigSize || !tx.HasPQSig() || tx.From() != aliceQAddr(t) {
		t.Fatalf("sig %d bytes, from ok %v", len(tx.Sig), tx.From() == aliceQAddr(t))
	}
	if !tx.VerifySig() {
		t.Fatal("dual signature not valid")
	}
	dec, err := DecodeTx(tx.Bytes())
	if err != nil || !dec.VerifySig() || dec.ID() != tx.ID() {
		t.Fatalf("round trip: %v", err)
	}
	// The ID commits to the SLH-DSA signature's hash, not its bytes.
	if tx.ID() == DoubleSHA(tx.Bytes()) {
		t.Fatal("dual-signed tx id should be the pruning-friendly form")
	}
	// Either half broken: invalid. Changing the SLH-DSA half changes the ID.
	for _, pos := range []int{3, 64 + 100, DualSigSize - 1} {
		bad := *tx
		bad.Sig = append([]byte(nil), tx.Sig...)
		bad.Sig[pos] ^= 1
		if bad.VerifySig() {
			t.Fatalf("flipping byte %d kept the signature valid", pos)
		}
		if pos >= 64 && bad.ID() == tx.ID() {
			t.Fatal("ID does not commit to the post-quantum signature")
		}
	}
	// No malleability: the Ed25519 half of a dual signature is not a valid
	// lone signature, so stripping the post-quantum half can't produce a
	// second valid form of the transaction (with another id).
	stripped := *tx
	stripped.Sig = append([]byte(nil), tx.Sig[:64]...)
	if stripped.VerifySig() {
		t.Fatal("stripped dual signature verifies as Ed25519-only")
	}
	// ...and an Ed25519-only signature can't be extended with someone else's SLH-DSA half.
	lone := hybridSend(t, alice, bobA, 5*Coin, 0)
	grafted := *lone
	grafted.Sig = append(append([]byte(nil), lone.Sig...), tx.Sig[64:]...)
	if grafted.VerifySig() {
		t.Fatal("Ed25519-only signature plus a borrowed SLH-DSA half verified")
	}
	// A plain (32-byte) key can't carry a post-quantum signature.
	plain := send(alice, bobA, Coin, 0)
	plain.Sig = append(plain.Sig, tx.Sig[64:]...)
	if plain.VerifySig() {
		t.Fatal("plain key with a dual signature verified")
	}
	if err := CheckSigAt(Regtest, plain, Regtest.PQHeight, 0); err == nil {
		t.Fatal("plain key with a dual signature passed the size check")
	}
	// The post-quantum signature is over the same message as the Ed25519 one:
	// moving it to another transaction fails.
	other := dualSend(t, alice, bobA, 6*Coin, 0)
	mixed := *other
	mixed.Sig = append(append([]byte(nil), other.Sig[:64]...), tx.Sig[64:]...)
	if mixed.VerifySig() {
		t.Fatal("post-quantum signature from another transaction accepted")
	}
	// Fees: TxSize counts the whole signature.
	if sz := TxSize(tx); sz != len(tx.Bytes()) || sz < 7900 {
		t.Fatalf("TxSize %d, bytes %d", sz, len(tx.Bytes()))
	}
}

func TestSwitchSignatures(t *testing.T) {
	p := Regtest
	good := switchTx(alice, 0, 500)
	if err := checkQuantumStateless(p, good); err != nil {
		t.Fatal(err)
	}
	dec, err := DecodeTx(good.Bytes())
	if err != nil || dec.Quantum != good.Quantum || !dec.VerifySig() {
		t.Fatalf("round trip: %v", err)
	}
	// 2 of 3 is not enough, and order matters.
	if err := checkQuantumStateless(p, switchTx(alice, 0, 500, 0, 1)); err == nil || !strings.Contains(err.Error(), "3 of 3") {
		t.Fatalf("2 of 3: %v", err)
	}
	swapped := switchTx(alice, 0, 500)
	swapped.Quantum.KeySigs[0], swapped.Quantum.KeySigs[1] = swapped.Quantum.KeySigs[1], swapped.Quantum.KeySigs[0]
	if checkQuantumStateless(p, swapped) == nil {
		t.Fatal("swapped key signatures accepted")
	}
	// The keys sign the height and the network: changing either breaks them.
	moved := *good
	moved.Quantum.ActivateAt = 501
	if checkQuantumStateless(p, &moved) == nil {
		t.Fatal("changed start height accepted")
	}
	other := *good
	other.Chain = Mainnet.Magic
	if checkQuantumStateless(p, &other) == nil {
		t.Fatal("switch signed for regtest accepted for another network")
	}
	// A switch can't move coins.
	pay := switchTx(alice, 0, 500)
	pay.Amount = 1
	pay.Sign(alice)
	if CheckTxStateless(p, pay) == nil {
		t.Fatal("switch with an amount accepted")
	}
	// The payer's signature covers the payload.
	tampered := *good
	tampered.Quantum.KeySigs[2][0] ^= 1
	if tampered.VerifySig() {
		t.Fatal("payer signature does not cover the switch")
	}
}

func TestStage2Rules(t *testing.T) {
	f := newFixture(t, "")
	aliceQ := aliceQAddr(t)
	f.mine(t, aliceQ, 105)
	f.mine(t, aliceA, int(Regtest.HybridHeight-1)-int(f.c.Height())) // tip 149: next is HybridHeight

	// Stage 1: Ed25519-only spends from quantum-ready addresses work.
	if err := f.mp.Add(hybridSend(t, alice, bobA, Coin, 0)); err != nil {
		t.Fatal(err)
	}
	f.mine(t, aliceA, 1)
	// Dual signature before PQHeight: refused by mempool and blocks.
	early := dualSend(t, alice, bobA, Coin, 1)
	if err := f.mp.Add(early); err == nil || !strings.Contains(err.Error(), "from block 200") {
		t.Fatalf("mempool before PQHeight: %v", err)
	}
	if err := f.inBlock(t, early); err == nil {
		t.Fatal("block with a dual signature before PQHeight accepted")
	}
	// The switch is refused before PQHeight too.
	if err := f.mp.Add(switchTx(bob, 0, 400)); err == nil || !strings.Contains(err.Error(), "from block 200") {
		t.Fatalf("switch before PQHeight: %v", err)
	}
	f.mine(t, aliceA, int(Regtest.PQHeight-1)-int(f.c.Height())) // tip 199: next is PQHeight

	// Stage 2 readiness: a dual-signed spend goes through mempool and a block.
	if err := f.mp.Add(early); err != nil {
		t.Fatalf("dual signature at PQHeight: %v", err)
	}
	before := f.c.Account(bobA).Balance
	f.mine(t, aliceA, 1)
	if f.c.Account(bobA).Balance != before+Coin {
		t.Fatal("dual-signed spend not applied")
	}
	if _, ok := f.c.TxLocation(early.ID()); !ok {
		t.Fatal("dual-signed spend not indexed by its id")
	}
	// Ed25519-only spends from quantum-ready addresses still work (switch not set).
	if err := f.mp.Add(hybridSend(t, alice, bobA, Coin, 2)); err != nil {
		t.Fatal(err)
	}
	f.mine(t, aliceA, 1)

	// The switch: too soon, too late, partial keys all refused.
	next := f.c.Height() + 1
	if err := f.mp.Add(switchTx(bob, 0, next+Regtest.PQSwitchMinDelay-1)); err == nil || !strings.Contains(err.Error(), "too soon") {
		t.Fatalf("switch too soon: %v", err)
	}
	if err := f.mp.Add(switchTx(bob, 0, next+Regtest.PQSwitchMaxDelay+1)); err == nil || !strings.Contains(err.Error(), "too far") {
		t.Fatalf("switch too far: %v", err)
	}
	if err := f.mp.Add(switchTx(bob, 0, next+50, 0, 2)); err == nil {
		t.Fatal("switch with 2 of 3 keys accepted")
	}
	if err := f.inBlock(t, switchTx(bob, 0, next+50, 1, 2)); err == nil {
		t.Fatal("block with a 2-of-3 switch accepted")
	}
	next = f.c.Height() + 1
	activate := next + 20
	sw := switchTx(bob, 0, activate)
	if err := f.mp.Add(sw); err != nil {
		t.Fatalf("valid switch: %v", err)
	}
	pend := hybridSend(t, alice, bobA, Coin, 3) // Ed25519-only, pending when the switch lands
	if err := f.mp.Add(pend); err != nil {
		t.Fatal(err)
	}
	f.mine(t, aliceA, 1)
	if req, _ := f.c.PQRequiredAt(); req != activate {
		t.Fatalf("PQRequiredAt %d, want %d", req, activate)
	}
	// Only once.
	if err := f.mp.Add(switchTx(bob, 1, activate+5)); err == nil || !strings.Contains(err.Error(), "already set") {
		t.Fatalf("second switch: %v", err)
	}
	if err := f.inBlock(t, switchTx(bob, 1, f.c.Height()+30)); err == nil {
		t.Fatal("block with a second switch accepted")
	}
	// Until the start height, Ed25519-only spends still work.
	f.mine(t, aliceA, int(activate-2)-int(f.c.Height())) // tip activate-2
	if err := f.mp.Add(hybridSend(t, alice, bobA, Coin, 4)); err != nil {
		t.Fatalf("Ed25519-only spend before the start: %v", err)
	}
	// A pending Ed25519-only spend is dropped when the next block would need both.
	late := hybridSend(t, alice, bobA, Coin, 5)
	f.mine(t, aliceA, 1) // tip activate-1: next block requires both signatures
	if err := f.mp.Add(late); err == nil || !strings.Contains(err.Error(), "post-quantum") {
		t.Fatalf("Ed25519-only spend at the start: %v", err)
	}
	if err := f.inBlock(t, late); err == nil {
		t.Fatal("block with an Ed25519-only quantum-ready spend accepted after the switch")
	}
	// Dual-signed spends and plain addresses keep working.
	if err := f.mp.Add(dualSend(t, alice, bobA, Coin, 5)); err != nil {
		t.Fatalf("dual-signed spend after the switch: %v", err)
	}
	if err := f.mp.Add(send(alice, bobA, Coin, 0)); err != nil {
		t.Fatalf("plain address after the switch: %v", err)
	}
	f.mine(t, aliceA, 1)
	if f.c.Account(aliceQ).Nonce != 6 || f.c.Account(aliceA).Nonce != 1 || f.c.Account(bobA).Nonce != 1 {
		t.Fatalf("nonces %d %d", f.c.Account(aliceQ).Nonce, f.c.Account(aliceA).Nonce)
	}
}

// A reorg that removes the switch block must unset it, and the result must
// match a full rebuild; a node replaying the chain from disk gets the same.
func TestSwitchReorgAndRestart(t *testing.T) {
	dir := t.TempDir()
	a := newFixture(t, dir)
	b := newFixture(t, "")
	shared := a.mine(t, aliceA, int(Regtest.PQHeight)+2)
	b.now = a.now
	for _, blk := range shared {
		if _, err := b.c.ProcessBlock(blk.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	act := a.c.Height() + 30
	if err := a.mp.Add(switchTx(alice, 0, act)); err != nil {
		t.Fatal(err)
	}
	a.mine(t, aliceA, 1)
	if req, _ := a.c.PQRequiredAt(); req != act {
		t.Fatalf("switch not set: %d", req)
	}
	// Restart from disk: the switch is replayed.
	a.c.Close()
	re, err := Open(Regtest, dir)
	if err != nil {
		t.Fatal(err)
	}
	if req, _ := re.PQRequiredAt(); req != act {
		t.Fatalf("after restart PQRequiredAt %d, want %d", req, act)
	}
	re.Now = a.c.Now
	a.c = re
	a.mp = NewMempool(re)
	// B builds a longer branch without the switch.
	for _, blk := range b.mine(t, bobA, 3) {
		if _, err := a.c.ProcessBlock(blk.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	if a.c.Tip().Hash != b.c.Tip().Hash {
		t.Fatal("A did not reorg")
	}
	if req, _ := a.c.PQRequiredAt(); req != 0 {
		t.Fatalf("switch survived the reorg: %d", req)
	}
	got, info, _, _, _ := stateSnapshot(a.c)
	a.c.mu.Lock()
	if _, err := a.c.rebuild(a.c.best); err != nil {
		t.Fatal(err)
	}
	a.c.mu.Unlock()
	want, winfo, _, _, _ := stateSnapshot(a.c)
	if !reflect.DeepEqual(got, want) || info != winfo {
		t.Fatal("undo reorg differs from rebuild")
	}
	// The switch tx went back to A's mempool or can be re-sent: it applies on the new branch.
	if err := a.mp.Add(switchTx(alice, 0, a.c.Height()+20)); err != nil && !strings.Contains(err.Error(), "already in mempool") {
		t.Fatal(err)
	}
}

func TestRegtestSwitchKeysAndMainnetPins(t *testing.T) {
	if len(Regtest.PQSwitchKeys) != 3 || Regtest.PQSwitchKeys[0] != hex.EncodeToString(RegtestSwitchKey(0).Public) {
		t.Fatal("regtest switch keys")
	}
	if Mainnet.PQHeight != 24_000 || Mainnet.PQSwitchMinDelay != 1_440 || Mainnet.PQSwitchMaxDelay != 525_600 {
		t.Fatalf("mainnet stage 2 params changed: %d %d %d", Mainnet.PQHeight, Mainnet.PQSwitchMinDelay, Mainnet.PQSwitchMaxDelay)
	}
	if Mainnet.PQHeight <= Mainnet.HybridHeight || Regtest.PQHeight <= Regtest.HybridHeight {
		t.Fatal("stage 2 must come after stage 1")
	}
	want := []string{ // the business-mode keys (internal/bizterms.TrustedKeys)
		"24c01b70d7a406a0555a3f77d55b822bd3b2bfb6622790f9be238f9b1197c92a",
		"8005e9aba99e1eae760e464ce5dc7b696ce22be58ce96742c7f1c9ccd302518e",
		"fb4624bfca8cf4c72829009b0e1d26106c5737974fa86714fa0e571e62500a4d",
	}
	if !reflect.DeepEqual(Mainnet.PQSwitchKeys, want) {
		t.Fatal("mainnet switch keys changed")
	}
	for _, k := range Mainnet.PQSwitchKeys {
		if b, err := hex.DecodeString(k); err != nil || len(b) != ed25519.PublicKeySize {
			t.Fatalf("bad key %s", k)
		}
	}
	if Testnet.PQHeight != 0 {
		t.Fatal("testnet has no stage 1, so no stage 2")
	}
	if ConsensusVersion < 6 {
		t.Fatalf("consensus %d", ConsensusVersion)
	}
}

func TestMainnetSeeds(t *testing.T) {
	want := []string{"http://vyrionnet.com:9737", "http://77.216.203.102:9737", "http://24.115.249.51:9737"}
	if !reflect.DeepEqual(Mainnet.Seeds, want) {
		t.Fatalf("mainnet seeds %v", Mainnet.Seeds)
	}
}
