package altcoin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestRIPEMD160Vectors(t *testing.T) {
	for in, want := range map[string]string{
		"":                           "9c1185a5c5e9fc54612808977ee8f548b2258d31",
		"a":                          "0bdc9d2d256b3ee9daae347be6f4dc835a467ffe",
		"abc":                        "8eb208f7e05d987a9b044a8e98c6b087f15a0bfc",
		"message digest":             "5d0689ef49d2fae572b881b123a85ffa21595f36",
		"abcdefghijklmnopqrstuvwxyz": "f71c27109c692c1b56bbdceb5b9d2865b3708dbc",
		"abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq":       "12a053384a9c0c88e405a06c27dcf49ada62eb2b",
		"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789": "b0e20b6e3116640286ed3a87a5713079b21f5189",
		strings.Repeat("1234567890", 8):                                  "9b752e45573d4b39f4dbd3323cab82bf63326bfb",
	} {
		got := ripemd160([]byte(in))
		if hex.EncodeToString(got[:]) != want {
			t.Errorf("ripemd160(%q) = %x, want %s", in, got, want)
		}
	}
	got := ripemd160([]byte(strings.Repeat("a", 1_000_000)))
	if hex.EncodeToString(got[:]) != "52783243c1697bdbe16d37f97f68f08325dc1528" {
		t.Error("ripemd160 of a million a's")
	}
}

func TestKeyAndAddress(t *testing.T) {
	one := make([]byte, 32)
	one[31] = 1
	k := KeyFromBytes(one)
	if hex.EncodeToString(k.PubKey()) != "0279be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798" {
		t.Fatal("public key of 1")
	}
	pkh := k.PKH()
	if hex.EncodeToString(pkh[:]) != "751e76e8199196d454941c45d1b3a323f1433bd6" {
		t.Fatal("hash160")
	}
	if got := checkEncode(0, pkh[:]); got != "1BgGZ9tcN4rm9KBzDn7KprQz87SZ26SAMH" { // Bitcoin's well-known address of key 1
		t.Fatalf("base58check %s", got)
	}
	a := Mainnet.PKHAddress(pkh)
	if a[0] != 'D' {
		t.Fatalf("mainnet address %s", a)
	}
	back, err := Mainnet.Decode(a)
	if err != nil || back.Hash != pkh || back.Script {
		t.Fatal("decode")
	}
	if _, err := Mainnet.Decode(a[:len(a)-1] + "x"); err == nil {
		t.Fatal("typo accepted")
	}
	if _, err := Testnet.Decode(a); err == nil {
		t.Fatal("mainnet address accepted on testnet")
	}
	h := HTLC{LockTime: 1_800_000_000}
	if s := Mainnet.ScriptAddress(h.Script()); s[0] != 'A' && s[0] != '9' {
		t.Fatalf("P2SH address %s", s)
	}
	// Seed-derived keys are deterministic and distinct.
	seed := []byte("0123456789abcdef0123456789abcdef")
	k1, _ := KeyFromSeed(seed, 0)
	k2, _ := KeyFromSeed(seed, 0)
	k3, _ := KeyFromSeed(seed, 1)
	if string(k1.PubKey()) != string(k2.PubKey()) || string(k1.PubKey()) == string(k3.PubKey()) {
		t.Fatal("seed derivation")
	}
}

// Bitcoin Core's legacy signature hash vectors (Dogecoin uses the same).
func TestSigHashVectors(t *testing.T) {
	b, err := os.ReadFile("testdata/sighash.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows [][]any
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if len(r) != 5 {
			continue
		}
		raw, _ := hex.DecodeString(r[0].(string))
		script, _ := hex.DecodeString(r[1].(string))
		idx := int(r[2].(float64))
		ht := uint32(int32(r[3].(float64)))
		tx, err := ParseTx(raw)
		if err != nil {
			t.Fatalf("vector %d: parse: %v", n, err)
		}
		if hex.EncodeToString(tx.Bytes()) != r[0].(string) {
			t.Fatalf("vector %d: re-serialization differs", n)
		}
		got := HashToID(tx.SigHash(idx, script, ht))
		if got != r[4].(string) {
			t.Fatalf("vector %d: sighash %s, want %s", n, got, r[4])
		}
		n++
	}
	if n < 500 {
		t.Fatalf("only %d vectors", n)
	}
}

func keyN(n byte) Key {
	b := make([]byte, 32)
	b[31] = n
	b[0] = 0x11
	return KeyFromBytes(b)
}

func TestPaymentAndHTLC(t *testing.T) {
	alice, bob := keyN(1), keyN(2)
	secret := sha256.Sum256([]byte("swap secret"))
	hash := sha256.Sum256(secret[:])
	h := HTLC{Hash: hash, ClaimPKH: bob.PKH(), RefundPKH: alice.PKH(), LockTime: 1_800_000_000}
	// Alice funds the contract from a P2PKH coin.
	utxo := []UTXO{{TxID: strings.Repeat("ab", 32), Vout: 1, Value: 50 * Coin, Confirmations: 3}}
	p2sh, _ := Testnet.Decode(Testnet.ScriptAddress(h.Script()))
	fund, fee, err := BuildPayment(alice, utxo, p2sh, 20*Coin, false)
	if err != nil {
		t.Fatal(err)
	}
	if fund.Out[0].Value != 20*Coin || fund.Out[1].Value != 30*Coin-fee || fee <= 0 || fee > Coin {
		t.Fatalf("funding outputs %v fee %d", fund.Out, fee)
	}
	if _, err := ParseTx(fund.Bytes()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := BuildPayment(alice, utxo, p2sh, 60*Coin, false); err == nil || !strings.Contains(err.Error(), "not enough DOGE") {
		t.Fatalf("overspend: %v", err)
	}
	if _, _, err := BuildPayment(alice, []UTXO{{TxID: utxo[0].TxID, Value: 50 * Coin}}, p2sh, 2*Coin, false); err == nil {
		t.Fatal("unconfirmed coin used")
	}
	prev := OutPoint{Hash: fund.Hash(), Index: 0}
	lock := P2SHScript(h.Script())

	// Bob claims with the secret.
	claim, _, err := BuildHTLCSpend(bob, h, prev, 20*Coin, bob.PKH(), true, secret)
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := FindSecret(claim.In[0].Script, hash); !ok || s != secret {
		t.Fatal("secret not found in the claim")
	}
	// Wrong secret, wrong key, tampered output: all fail.
	bad, _, _ := BuildHTLCSpend(bob, h, prev, 20*Coin, bob.PKH(), true, sha256.Sum256([]byte("wrong")))
	if bad != nil {
		t.Fatal("built a claim with a wrong secret") // BuildHTLCSpend self-verifies
	}
	if _, _, err := BuildHTLCSpend(alice, h, prev, 20*Coin, alice.PKH(), true, secret); err == nil {
		t.Fatal("claim by the refund key")
	}
	tam := *claim
	tam.Out = []TxOut{{Value: claim.Out[0].Value, Script: P2PKHScript(alice.PKH())}}
	if VerifyInput(&tam, 0, lock) == nil {
		t.Fatal("redirected claim verified")
	}
	// A 33-byte "secret" that hashes right would still be refused by OP_SIZE 32:
	// simulate by building a script sig with a 33-byte push.
	long := append(append([]byte{}, secret[:]...), 0)
	h2 := HTLC{Hash: sha256.Sum256(long), ClaimPKH: bob.PKH(), RefundPKH: alice.PKH(), LockTime: 1_800_000_000}
	tx := &Tx{Version: 1, In: []TxIn{{Prev: prev, Sequence: SequenceFinal}}, Out: []TxOut{{Value: 19 * Coin, Script: P2PKHScript(bob.PKH())}}}
	d := tx.SigHash(0, h2.Script(), SigHashAll)
	sig := append(bob.Sign(d), SigHashAll)
	s := pushData(pushData(pushData(nil, sig), bob.PubKey()), long)
	tx.In[0].Script = pushData(append(s, op1), h2.Script())
	if err := VerifyInput(tx, 0, P2SHScript(h2.Script())); err == nil || !strings.Contains(err.Error(), "EQUALVERIFY") {
		t.Fatalf("33-byte secret: %v", err)
	}

	// Alice refunds after the lock time.
	refund, _, err := BuildHTLCSpend(alice, h, prev, 20*Coin, alice.PKH(), false, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	if refund.LockTime != h.LockTime || refund.In[0].Sequence == SequenceFinal {
		t.Fatal("refund lock time / sequence")
	}
	early := *refund
	early.LockTime = h.LockTime - 1
	early.In = append([]TxIn(nil), refund.In...)
	dd := early.SigHash(0, h.Script(), SigHashAll)
	early.In[0].Script = RefundScriptSig(append(alice.Sign(dd), SigHashAll), alice.PubKey(), h.Script())
	if err := VerifyInput(&early, 0, lock); err == nil {
		t.Fatal("refund before the lock time verified")
	}
	fin := *refund
	fin.In = []TxIn{{Prev: prev, Sequence: SequenceFinal}}
	dd = fin.SigHash(0, h.Script(), SigHashAll)
	fin.In[0].Script = RefundScriptSig(append(alice.Sign(dd), SigHashAll), alice.PubKey(), h.Script())
	if err := VerifyInput(&fin, 0, lock); err == nil {
		t.Fatal("refund with a final sequence verified")
	}
	if _, _, err := BuildHTLCSpend(bob, h, prev, 20*Coin, bob.PKH(), false, [32]byte{}); err == nil {
		t.Fatal("refund by the claim key")
	}
	// Contract parsing.
	p, err := ParseHTLC(h.Script())
	if err != nil || p != h {
		t.Fatalf("parse %v %+v", err, p)
	}
	sc := h.Script()
	sc[len(sc)-1] = opEqual
	if _, err := ParseHTLC(sc); err == nil {
		t.Fatal("tampered contract parsed")
	}
	if _, err := ParseHTLC(HTLC{LockTime: 400_000}.Script()); err == nil {
		t.Fatal("height lock time accepted")
	}
}

func TestAmounts(t *testing.T) {
	for s, v := range map[string]int64{"1": Coin, "0.5": Coin / 2, "12.34567891": 1234567891, "100": 100 * Coin} {
		got, err := ParseAmount(s)
		if err != nil || got != v {
			t.Errorf("%s: %d %v", s, got, err)
		}
		if Format(v) != strings.TrimSuffix(s, ".0") {
			t.Errorf("format %d = %s", v, Format(v))
		}
	}
	for _, s := range []string{"", "1.123456789", "abc", "1..2", "-1"} {
		if _, err := ParseAmount(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

// Real P2PKH spends from Bitcoin Core's tx_valid.json verify with this
// package's signature hash and ECDSA (same legacy format as Dogecoin).
func TestRealP2PKHSignatures(t *testing.T) {
	b, err := os.ReadFile("testdata/tx_valid.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows [][]any
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, r := range rows {
		if len(r) != 3 {
			continue
		}
		prevs, ok := r[0].([]any)
		if !ok {
			continue
		}
		raw, err := hex.DecodeString(r[1].(string))
		if err != nil {
			continue
		}
		tx, err := ParseTx(raw)
		if err != nil {
			continue
		}
		for _, pv := range prevs {
			p := pv.([]any)
			if len(p) < 3 {
				continue
			}
			// prevout script in Core's text form: P2PKH is "DUP HASH160 0x14 <hex> EQUALVERIFY CHECKSIG"
			f := strings.Fields(p[2].(string))
			if len(f) != 6 || f[0] != "DUP" || f[1] != "HASH160" || f[2] != "0x14" || f[4] != "EQUALVERIFY" || f[5] != "CHECKSIG" {
				continue
			}
			pkh, err := hex.DecodeString(strings.TrimPrefix(f[3], "0x"))
			if err != nil || len(pkh) != 20 {
				continue
			}
			ph, _ := hex.DecodeString(p[0].(string))
			idx := -1
			for i, in := range tx.In {
				if HashToID(in.Prev.Hash) == hex.EncodeToString(ph) && in.Prev.Index == uint32(p[1].(float64)) {
					idx = i
				}
			}
			if idx < 0 {
				continue
			}
			// scriptSig: <sig> <pubkey>
			s := tx.In[idx].Script
			n1, h1 := pushLen(s, 0)
			if n1 <= 0 || h1+n1 >= len(s) {
				continue
			}
			sig := s[h1 : h1+n1]
			n2, h2 := pushLen(s, h1+n1)
			if n2 <= 0 {
				continue
			}
			pub := s[h1+n1+h2 : h1+n1+h2+n2]
			if sig[len(sig)-1] != SigHashAll {
				continue
			}
			var p20 [20]byte
			copy(p20[:], pkh)
			if Hash160(pub) != p20 {
				continue
			}
			d := tx.SigHash(idx, P2PKHScript(p20), SigHashAll)
			if _, err := parseStrict(sig[:len(sig)-1]); err != nil {
				continue // old non-strict DER encodings are not made here
			}
			if !verifySig(pub, sig[:len(sig)-1], d) {
				t.Fatalf("real signature did not verify: %s input %d", r[1].(string)[:16], idx)
			}
			checked++
		}
	}
	if checked < 2 {
		t.Fatalf("only %d real signatures checked", checked)
	}
	t.Logf("%d real P2PKH signatures verified", checked)
}
