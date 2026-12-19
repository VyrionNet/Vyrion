package altcoin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func acct(t *testing.T, a string) [20]byte {
	t.Helper()
	d, err := XRP.Main.DecodePKH(a)
	if err != nil {
		t.Fatalf("%s: %v", a, err)
	}
	return d.Hash
}

// ripple-binary-codec test fixtures (escrow-*-tx.json / -binary.json).
func TestXRPCodecFixtures(t *testing.T) {
	for a, want := range map[string]string{
		"r4jQDHCUvgcBAa5EzcB1D8BHGcjYP9eBC2": "ee5f7cf61504c7cf7e0c22562eb19cc7acb0fcba",
		"rHb9CJAWyB4rj91VRWn96DkukG4bwdtyTh": "b5f762798a53d543a014caf8b297cff8f2f937e8",
		"rMYPppnVNQ7crMizv8D6wF45kYuSupygyr": "e151ca3207bab5b91d2f0e4d35ecdfd4551c69a1",
	} {
		h := acct(t, a)
		if hex.EncodeToString(h[:]) != want {
			t.Errorf("%s: %x", a, h)
		}
		if XRPAddress(h) != a {
			t.Errorf("%s re-encodes as %s", a, XRPAddress(h))
		}
	}
	cond, _ := hex.DecodeString("A0258020E3B0C44298FC1C149AFBF4C8996FB92427AE41E4649B934CA495991B7852B855810100")
	dst := acct(t, "rHb9CJAWyB4rj91VRWn96DkukG4bwdtyTh")
	create := &XRPTx{Type: XRPEscrowCreate, Account: acct(t, "r4jQDHCUvgcBAa5EzcB1D8BHGcjYP9eBC2"), Amount: 100, CancelAfter: 630000001,
		FinishAfter: 630000000, Condition: cond, Destination: &dst, DestTag: u32p(23480)}
	if got := strings.ToUpper(hex.EncodeToString(create.Blob())); got != "1200012E00005BB82024258D09812025258D0980614000000000000064701127A0258020E3B0C44298FC1C149AFBF4C8996FB92427AE41E4649B934CA495991B7852B8558101008114EE5F7CF61504C7CF7E0C22562EB19CC7ACB0FCBA8314B5F762798A53D543A014CAF8B297CFF8F2F937E8" {
		t.Fatalf("EscrowCreate:\n%s", got)
	}
	owner := acct(t, "r4jQDHCUvgcBAa5EzcB1D8BHGcjYP9eBC2")
	cancel := &XRPTx{Type: XRPEscrowCancel, Account: owner, Owner: &owner, OfferSequence: u32p(25)}
	if got := strings.ToUpper(hex.EncodeToString(cancel.Blob())); got != "1200042019000000198114EE5F7CF61504C7CF7E0C22562EB19CC7ACB0FCBA8214EE5F7CF61504C7CF7E0C22562EB19CC7ACB0FCBA" {
		t.Fatalf("EscrowCancel:\n%s", got)
	}
	// a real signed EscrowFinish: encoding, signature and transaction hash
	fo := acct(t, "rMYPppnVNQ7crMizv8D6wF45kYuSupygyr")
	pub, _ := hex.DecodeString("028DB04DA8B702272B2A29FAF3DBCF40D01386208E6A9541DB497BE962FEF96A9C")
	sig, _ := hex.DecodeString("3045022100E3C860D54E88AFA8584FBED99AA38BCB512AB1D69D87F3F71EF38ACB6EA4B7A202204CC1BB34DAA221416DB8946B583D4F33C7E22C130F9FA49353FB6ADB2DF6C69D")
	fin := &XRPTx{Type: XRPEscrowFinish, Flags: 2147483648, Sequence: 3, OfferSequence: u32p(2), Fee: 10, SigningPubKey: pub, TxnSignature: sig, Account: fo, Owner: &fo}
	wantBlob := "1200022280000000240000000320190000000268400000000000000A7321028DB04DA8B702272B2A29FAF3DBCF40D01386208E6A9541DB497BE962FEF96A9C74473045022100E3C860D54E88AFA8584FBED99AA38BCB512AB1D69D87F3F71EF38ACB6EA4B7A202204CC1BB34DAA221416DB8946B583D4F33C7E22C130F9FA49353FB6ADB2DF6C69D8114E151CA3207BAB5B91D2F0E4D35ECDFD4551C69A18214E151CA3207BAB5B91D2F0E4D35ECDFD4551C69A1"
	if got := strings.ToUpper(hex.EncodeToString(fin.Blob())); got != wantBlob {
		t.Fatalf("EscrowFinish:\n%s", got)
	}
	if err := fin.VerifySignature(); err != nil {
		t.Fatalf("real signature: %v", err)
	}
	if fin.ID() != "1A76D4BA47A53A66B539D4BD4C30826A5E51C78D0B7344758EACAC77A6753C3C" {
		t.Fatalf("hash %s", fin.ID())
	}
	// parsing gives back the same transactions
	for _, tx := range []*XRPTx{create, cancel, fin} {
		p, err := ParseXRPTx(tx.Blob())
		if err != nil || !bytes.Equal(p.Blob(), tx.Blob()) {
			t.Fatalf("parse: %v", err)
		}
	}
	if _, err := ParseXRPTx(append(fin.Blob()[:3], fin.Blob()...)); err == nil {
		t.Fatal("garbage parsed")
	}
}

func TestXRPSignAndConditions(t *testing.T) {
	k := KeyFromBytes(bytes.Repeat([]byte{9}, 32))
	other := KeyFromBytes(bytes.Repeat([]byte{10}, 32))
	var sec [32]byte
	sec[5] = 1
	h := sha256.Sum256(sec[:])
	cond := PreimageCondition(h)
	if len(cond) != 39 || !strings.HasSuffix(strings.ToUpper(hex.EncodeToString(cond)), "810120") {
		t.Fatalf("condition %x", cond)
	}
	f := PreimageFulfillment(sec)
	if got, ok := SecretFromFulfillment(f, h); !ok || got != sec {
		t.Fatal("fulfillment")
	}
	if _, ok := SecretFromFulfillment(f, [32]byte{1}); ok {
		t.Fatal("fulfillment matched another hash")
	}
	dst := other.PKH()
	tx := &XRPTx{Type: XRPEscrowCreate, Sequence: 7, Fee: 12, LastLedger: 1000, Amount: 25_000_000, Condition: cond, CancelAfter: 800_000_000, Destination: &dst}
	tx.Sign(k)
	if tx.Account != k.PKH() || tx.VerifySignature() != nil {
		t.Fatal("own signature")
	}
	p, err := ParseXRPTx(tx.Blob())
	if err != nil || p.VerifySignature() != nil || p.ID() != tx.ID() || *p.Destination != dst || p.Amount != 25_000_000 {
		t.Fatalf("parsed: %v", err)
	}
	p.Amount++ // tampering breaks the signature
	if p.VerifySignature() == nil {
		t.Fatal("tampered transaction verified")
	}
	p.Amount--
	p.Account = dst // another account cannot use this key
	if p.VerifySignature() == nil {
		t.Fatal("signed for another account")
	}
	if EscrowFinishFee(10) != 360 {
		t.Fatalf("finish fee %d", EscrowFinishFee(10))
	}
	// addresses: r..., no script addresses, X-addresses explained
	a := XRP.Main.PKHAddress(k.PKH())
	if !strings.HasPrefix(a, "r") {
		t.Fatal(a)
	}
	if _, err := XRP.Main.Decode("X7AcgcsBL6XDcUb289X4mJ8djcdyKaB5hJDWMArnXr61cqZ"); err == nil || !strings.Contains(err.Error(), "destination tag") {
		t.Fatalf("X-address: %v", err)
	}
	if _, err := XRP.Test.Decode("T7YChPFWifjCAXLEtg5N74c7fSAYsvSokwcmBPBUZWhxH5P"); err == nil || !strings.Contains(err.Error(), "destination tag") {
		t.Fatalf("testnet X-address: %v", err)
	}
	if _, err := XRP.Main.Decode("DFpN6QqFfUm3gKNaxN6tNcab1FArL9cZLE"); err == nil {
		t.Fatal("Dogecoin address accepted as XRP")
	}
	if XRP.CheckAmount(Coin/1_000_000) != nil || XRP.CheckAmount(Coin/1_000_000+1) == nil || DOGE.CheckAmount(1) != nil {
		t.Fatal("decimals check")
	}
}
