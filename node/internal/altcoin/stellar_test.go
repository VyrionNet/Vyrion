package altcoin

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// Signed envelopes from the Stellar Go SDK's tests (txnbuild/
// transaction_test.go, github.com/stellar/go @aab2ea4, Apache-2.0). ed25519
// signatures are deterministic, so building the same transaction must give
// exactly these bytes.
const (
	sdkSeed0 = "SBPQUZ6G4FZNWFHKUWC5BEYWF6R52E3SEP7R3GWYSM2XTKGF5LNTWW4R"
	sdkSeed1 = "SBMSVD4KKELKGZXHBUQTIROWUAPQASDX7KEJITARP4VMZ6KLUHOGPTYW"
	sdkSeedP = "SDY4PF6F6OWWERZT6OL2LVNREHUGHKALUI5W4U2JK4GAKPAC2RM43OAU"
)

func mustSeed(t *testing.T, s string) ed25519.PrivateKey {
	t.Helper()
	k, err := XLMSeedKey(s)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func mustAddr(t *testing.T, s string) [32]byte {
	t.Helper()
	k, err := DecodeXLMAddress(s)
	if err != nil {
		t.Fatal(s, err)
	}
	return k
}

func checkEnv(t *testing.T, name string, tx *XLMTx, want string) {
	t.Helper()
	if got := tx.EnvelopeB64(); got != want {
		t.Fatalf("%s:\n got %s\nwant %s", name, got, want)
	}
	b, _ := base64.StdEncoding.DecodeString(want)
	p, err := ParseXLMEnvelope(b)
	if err != nil {
		t.Fatalf("%s: parse: %v", name, err)
	}
	if p.EnvelopeB64() != want {
		t.Fatalf("%s: parse and write again differs", name)
	}
}

func TestXLMSDKVectors(t *testing.T) {
	k0, k1, kp := mustSeed(t, sdkSeed0), mustSeed(t, sdkSeed1), mustSeed(t, sdkSeedP)
	if XLMAddress(XLMPub(k0)) != "GDQNY3PBOJOKYZSRMK2S7LHHGWZIUISD4QORETLMXEWXBI7KFZZMKTL3" {
		t.Fatal("address of seed 0")
	}
	if XLMAddress(XLMPub(kp)) != "GDK3YEHGI3ORGVO7ZEV2XF4SV5JU3BOKHMHPP4QFJ74ZRIIRROZ7ITOJ" {
		t.Fatal("address of the preauth seed")
	}
	sign := func(tx *XLMTx, ks ...ed25519.PrivateKey) *XLMTx {
		for _, k := range ks {
			tx.Sign(XLMTestPassphrase, k)
		}
		return tx
	}
	ten := int64(100_000_000)
	checkEnv(t, "create account", sign(&XLMTx{Source: XLMPub(k0), Fee: 100, Seq: 9605939170639898, Ops: []XLMOp{
		{Type: XLMCreateAccount, Dest: mustAddr(t, "GCCOBXW2XQNUSL467IEILE6MMCNRR66SSVL4YQADUNYYNUVREF3FIV2Z"), Amount: ten}}}, k0),
		"AAAAAgAAAADg3G3hclysZlFitS+s5zWyiiJD5B0STWy5LXCj6i5yxQAAAGQAIiCNAAAAGgAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAAAAAAAACE4N7avBtJL576CIWTzGCbGPvSlVfMQAOjcYbSsSF2VAAAAAAF9eEAAAAAAAAAAAHqLnLFAAAAQB7MjKIwNEOTIjbEeV+QIjaQp/ZpV5qpbkbDaU54gkfdTOFOUxZq66lTS5FOfP5fmPIVD8InQ00Usy2SmzFC/wc=")
	checkEnv(t, "payment", sign(&XLMTx{Source: XLMPub(k0), Fee: 100, Seq: 9605939170639899, Ops: []XLMOp{
		{Type: XLMPayment, Dest: mustAddr(t, "GB7BDSZU2Y27LYNLALKKALB52WS2IZWYBDGY6EQBLEED3TJOCVMZRH7H"), Amount: ten}}}, k0),
		"AAAAAgAAAADg3G3hclysZlFitS+s5zWyiiJD5B0STWy5LXCj6i5yxQAAAGQAIiCNAAAAGwAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAAAQAAAAB+Ecs01jX14asC1KAsPdWlpGbYCM2PEgFZCD3NLhVZmAAAAAAAAAAABfXhAAAAAAAAAAAB6i5yxQAAAEDXBkKYzThQi3/XhJqGzfh/EjaAx/4zK3xBT1/JDNtdkk/kxn4qxHVx++xiV72lqZXxiphNwflA8C7mC8Dvim0E")
	checkEnv(t, "bump sequence", sign(&XLMTx{Source: XLMPub(k1), Fee: 100, Seq: 9606132444168200, Ops: []XLMOp{
		{Type: XLMBumpSequence, BumpTo: 9606132444168300}}}, k1),
		"AAAAAgAAAAAlyvHaD8duz+iEXkJUUbsHkklIlH46oMrMMYrt0odkfgAAAGQAIiC6AAAACAAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAACwAiILoAAABsAAAAAAAAAAHSh2R+AAAAQJ3Y0klngAqW69ETgBCuo8OQsx4i/6wg6WugDtOfq2hw6MElCQXJJMJRLgo2waDvwNOrWTUU9T3q95Yk0K3PHwo=")
	checkEnv(t, "account merge", sign(&XLMTx{Source: XLMPub(k0), Fee: 100, Seq: 40385577484299, Ops: []XLMOp{
		{Type: XLMAccountMerge, Dest: mustAddr(t, "GAS4V4O2B7DW5T7IQRPEEVCRXMDZESKISR7DVIGKZQYYV3OSQ5SH5LVP")}}}, k0),
		"AAAAAgAAAADg3G3hclysZlFitS+s5zWyiiJD5B0STWy5LXCj6i5yxQAAAGQAACS7AAAACwAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAACAAAAAAlyvHaD8duz+iEXkJUUbsHkklIlH46oMrMMYrt0odkfgAAAAAAAAAB6i5yxQAAAECf1HDoBOuPhkKcL9Ll12to6yrRXZg7MmemWf7nca8j0vHDQpti+/OIsT2DOF0YJKEAncQt2CvJ+cefgly8668A")
	checkEnv(t, "signer", sign(&XLMTx{Source: XLMPub(k0), Fee: 100, Seq: 40385577484326, Ops: []XLMOp{
		{Type: XLMSetOptions, Signer: &XLMSigner{Type: XLMSignerEd25519, Key: XLMPub(k1), Weight: 4}}}}, k0),
		"AAAAAgAAAADg3G3hclysZlFitS+s5zWyiiJD5B0STWy5LXCj6i5yxQAAAGQAACS7AAAAJgAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAABQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQAAAAAlyvHaD8duz+iEXkJUUbsHkklIlH46oMrMMYrt0odkfgAAAAQAAAAAAAAAAeoucsUAAABAX4JlCvsDY/ETs+/EoNK0NrO5ZrbwOK+XqR5KnPcqMSw6/xkpJoFp3laqCjcVhdCQfS/hqpdfn/DPKdTHBeDLAQ==")
	checkEnv(t, "master weight", sign(&XLMTx{Source: XLMPub(k0), Fee: 100, Seq: 40385577484321, Ops: []XLMOp{
		{Type: XLMSetOptions, MasterWeight: u32p(10)}}}, k0),
		"AAAAAgAAAADg3G3hclysZlFitS+s5zWyiiJD5B0STWy5LXCj6i5yxQAAAGQAACS7AAAAIQAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAABQAAAAAAAAAAAAAAAAAAAAEAAAAKAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAeoucsUAAABAiMR9luF2eXzLBuufIXSBMrNp5VUgCtRRI0+RgAxerFhE4RhXPlq5pcOhsCp+mTQJsVVCxIIq3I0MePGmEoBWAw==")
	checkEnv(t, "thresholds", sign(&XLMTx{Source: XLMPub(k0), Fee: 100, Seq: 40385577484323, Ops: []XLMOp{
		{Type: XLMSetOptions, Low: u32p(1), Med: u32p(2), High: u32p(2)}}}, k0),
		"AAAAAgAAAADg3G3hclysZlFitS+s5zWyiiJD5B0STWy5LXCj6i5yxQAAAGQAACS7AAAAIwAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAABQAAAAAAAAAAAAAAAAAAAAAAAAABAAAAAQAAAAEAAAACAAAAAQAAAAIAAAAAAAAAAAAAAAAAAAAB6i5yxQAAAEBcEXBW8xLcaMWTrVpTkJXd51ER2boDY+X2hJ3Kb9F/3XK34kFVO5N35E2A7JIlRMRYqu/AgbGAK9Lrr3x+tSEL")
	// pre-authorized transaction: the future tx (unsigned), and the signer
	future := &XLMTx{Source: XLMPub(kp), Fee: 100, Seq: 4353383146192899, Ops: []XLMOp{
		{Type: XLMCreateAccount, Dest: mustAddr(t, "GCCOBXW2XQNUSL467IEILE6MMCNRR66SSVL4YQADUNYYNUVREF3FIV2Z"), Amount: ten}}}
	checkEnv(t, "future", future, "AAAAAgAAAADVvBDmRt0TVd/JK6uXkq9TTYXKOw738gVP+ZihEYuz9AAAAGQAD3dhAAAAAwAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAAAAAAAACE4N7avBtJL576CIWTzGCbGPvSlVfMQAOjcYbSsSF2VAAAAAAF9eEAAAAAAAAAAAA=")
	checkEnv(t, "preauth signer", sign(&XLMTx{Source: XLMPub(kp), Fee: 500, Seq: 4353383146192898, Ops: []XLMOp{
		{Type: XLMSetOptions, Signer: &XLMSigner{Type: XLMSignerPreAuth, Key: future.Hash(XLMTestPassphrase), Weight: 2}}}}, kp),
		"AAAAAgAAAADVvBDmRt0TVd/JK6uXkq9TTYXKOw738gVP+ZihEYuz9AAAAfQAD3dhAAAAAgAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAABQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQAAAAGPXOumKQj5/MjKKSmjQXe4G4g9nK/mkyzmmROMIZnjtQAAAAIAAAAAAAAAARGLs/QAAABAutrV0Cg03KwfFbzkCGiNxAldLsqQZKRjbsqHZyy2Nu4ouEDHQeIOKLWCLymOp21kKmGGqTYekPXVbGHyujh0DA==")
	// hashX: the signer, then a payment "signed" with the preimage
	pre := []byte("this is a preimage for hashx transactions on the stellar network")
	checkEnv(t, "hashx signer", sign(&XLMTx{Source: XLMPub(kp), Fee: 500, Seq: 4353383146192900, Ops: []XLMOp{
		{Type: XLMSetOptions, Signer: &XLMSigner{Type: XLMSignerHashX, Key: sha256.Sum256(pre), Weight: 1}}}}, kp),
		"AAAAAgAAAADVvBDmRt0TVd/JK6uXkq9TTYXKOw738gVP+ZihEYuz9AAAAfQAD3dhAAAABAAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAABQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQAAAAL7JYG+aCH7iEhT/BWL06rHIhtYklHqyQdwLuk9li6jBQAAAAEAAAAAAAAAARGLs/QAAABAhwcHwm3DsBcqCCy1uzmXo73W7FTxMAes+qHABuHERruvb1ygqwRWA9pjHSUQnoJYCYH4GhY9qrIQYC/MkNeFBw==")
	hx := &XLMTx{Source: XLMPub(kp), Fee: 100, Seq: 4353383146192903, Ops: []XLMOp{
		{Type: XLMPayment, Dest: mustAddr(t, "GCCOBXW2XQNUSL467IEILE6MMCNRR66SSVL4YQADUNYYNUVREF3FIV2Z"), Amount: ten}}}
	hx.SignHashX(pre)
	checkEnv(t, "hashx payment", hx, "AAAAAgAAAADVvBDmRt0TVd/JK6uXkq9TTYXKOw738gVP+ZihEYuz9AAAAGQAD3dhAAAABwAAAAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAAAQAAAACE4N7avBtJL576CIWTzGCbGPvSlVfMQAOjcYbSsSF2VAAAAAAAAAAABfXhAAAAAAAAAAABli6jBQAAAEB0aGlzIGlzIGEgcHJlaW1hZ2UgZm9yIGhhc2h4IHRyYW5zYWN0aW9ucyBvbiB0aGUgc3RlbGxhciBuZXR3b3Jr")
}

// StrKey vectors (strkey/main_test.go of the same SDK).
func TestXLMStrKey(t *testing.T) {
	if _, err := strkeyDecode(strkeyAccount, "GA3D5KRYM6CB7OWQ6TWYRR3Z4T7GNZLKERYNZGGA5SOAOPIFY6YQHES5"); err != nil {
		t.Fatal(err)
	}
	for v, s := range map[byte]string{strkeySeed: "SBU2RRGLXH3E5CQHTD3ODLDF2BWDCYUSSBLLZ5GNW7JXHDIYKXZWHOKR",
		strkeyPreAuth: "TBU2RRGLXH3E5CQHTD3ODLDF2BWDCYUSSBLLZ5GNW7JXHDIYKXZWHXL7", strkeyHashX: "XBU2RRGLXH3E5CQHTD3ODLDF2BWDCYUSSBLLZ5GNW7JXHDIYKXZWGTOG"} {
		b, err := strkeyDecode(v, s)
		if err != nil || strkeyEncode(v, b) != s {
			t.Fatalf("%s: %v", s, err)
		}
	}
	for _, bad := range []string{
		"GA3D5KRYM6CB7OWQ6TWYRR3Z4T7GNZLKERYNZGGA5SOAOPIFY6YQHES4", // checksum
		"GA3D5KRYM6CB7OWQ6TWYRR3Z4T7GNZLKERYNZGGA5SOAOPIFY6YQHES",  // short
		"ga3d5krym6cb7owq6twyrr3z4t7gnzlkerynzgga5soaopify6yqhes5", // lower case
		"SBU2RRGLXH3E5CQHTD3ODLDF2BWDCYUSSBLLZ5GNW7JXHDIYKXZWHOKR", // a secret seed is not an address
		"MA7QYNF7SOWQ3GLR2BGMZEHXAVIRZA4KVWLTJJFC7MGXUA74P7UJVAAAAAAAAAAAAAJLK",
		"rPEPPER7kfTD9w2To4CQk6UCfuHM9c6GDY",
	} {
		if _, err := DecodeXLMAddress(bad); err == nil {
			t.Fatalf("%s accepted", bad)
		}
	}
}

// The escrow transactions, against envelopes built with the Stellar Go
// SDK's own XDR types (github.com/stellar/go/xdr, keypair and network at
// aab2ea4) by a small generator: testdata/xlm_escrow.json.
func TestXLMEscrowMatchesSDK(t *testing.T) {
	b, err := os.ReadFile("testdata/xlm_escrow.json")
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]string
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	funder, recv, esc := mustSeed(t, sdkSeed0), mustSeed(t, sdkSeed1), mustSeed(t, "SBZVMB74Z76QZ3ZOY7UTDFYKMEGKW5XFJEB6PFKBF4UYSSWHG4EDH7PY")
	var secret [32]byte
	for i := range secret {
		secret[i] = byte(i + 1)
	}
	e := &XLMEscrow{Funder: XLMPub(funder), Receiver: XLMPub(recv), Escrow: XLMPub(esc), Hash: sha256.Sum256(secret[:]),
		Deadline: 1800000000, Seq: 123456789 << 32}
	if XLMAddress(e.Escrow) != v["escrow_address"] || XLMAddress(e.Funder) != v["funder_address"] || XLMAddress(e.Receiver) != v["receiver_address"] {
		t.Fatal("addresses")
	}
	if XLMHashXKey(e.Hash) != v["hashx"] {
		t.Fatal("hashX key")
	}
	r := e.RefundTx()
	rh := r.Hash(XLMTestPassphrase)
	if hex.EncodeToString(rh[:]) != v["refund_hash"] || XLMPreAuthKey(rh) != v["refund_preauth"] {
		t.Fatal("refund hash")
	}
	checkEnv(t, "refund", r, v["refund"])
	f := e.FundTx(XLMTestPassphrase, 9605939170639898, 100, 2_500_000_000, XLMEscrowReserve(5_000_000), 1799990000)
	f.Sign(XLMTestPassphrase, funder)
	f.Sign(XLMTestPassphrase, esc)
	if fh := f.Hash(XLMTestPassphrase); hex.EncodeToString(fh[:]) != v["fund_hash"] {
		t.Fatal("fund hash")
	}
	checkEnv(t, "fund", f, v["fund"])
	c := e.ClaimTx(XLMTestPassphrase, 40385577484299, 100, 2_500_000_000, true, 1799990100)
	c.Sign(XLMTestPassphrase, recv)
	c.SignHashX(secret[:])
	checkEnv(t, "claim", c, v["claim"])
	var sigs [][]byte
	for _, s := range c.Sigs {
		sigs = append(sigs, s.Sig)
	}
	if got, ok := XLMSecretFromSigs(sigs, e.Hash); !ok || got != secret {
		t.Fatal("secret not read back from the claim")
	}
	id := uint64(1234567)
	p := &XLMTx{Source: XLMPub(funder), Fee: 100, Seq: 9605939170639899, MaxTime: 1799990200, MemoID: &id,
		Ops: []XLMOp{{Type: XLMPayment, Dest: XLMPub(recv), Amount: 123_4567890}}}
	p.Sign(XLMTestPassphrase, funder)
	checkEnv(t, "payment with memo", p, v["pay_memo"])
	ct := &XLMTx{Source: XLMPub(funder), Fee: 100, Seq: 9605939170639900, MaxTime: 1799990300, MemoText: "vyrion 12345",
		Ops: []XLMOp{{Type: XLMCreateAccount, Dest: XLMPub(recv), Amount: 15_000_000}}}
	ct.Sign(XLMTestPassphrase, funder)
	checkEnv(t, "create account with a text memo", ct, v["create_memo_text"])
	for in, want := range map[string]string{"123": "id 123", "18446744073709551615": "id 18446744073709551615", "abc 1": "text abc 1", "": ""} {
		id, text, err := ParseXLMMemo(in)
		got := ""
		if id != nil {
			got = fmt.Sprintf("id %d", *id)
		} else if text != "" {
			got = "text " + text
		}
		if err != nil || got != want {
			t.Fatalf("memo %q: %q %v", in, got, err)
		}
	}
	if _, _, err := ParseXLMMemo(strings.Repeat("x", 29)); err == nil {
		t.Fatal("29-byte memo accepted")
	}
}

func TestXLMAmounts(t *testing.T) {
	for s, want := range map[string]int64{"10.0000000": 100_000_000, "0.0000001": 1, "123.45": 1_234_500_000, "7": 70_000_000} {
		if got, err := ParseXLMAmount(s); err != nil || got != want {
			t.Fatalf("%s: %d %v", s, got, err)
		}
	}
	for _, bad := range []string{"", "-1", "1.00000001", "abc", ".5", "1e5"} {
		if _, err := ParseXLMAmount(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	if FormatXLMAmount(1_234_500_001) != "123.4500001" {
		t.Fatal(FormatXLMAmount(1_234_500_001))
	}
}

// Server data never crashes the parser.
func TestXLMParseHostile(t *testing.T) {
	b, _ := os.ReadFile("testdata/xlm_escrow.json")
	var v map[string]string
	json.Unmarshal(b, &v)
	good, _ := base64.StdEncoding.DecodeString(v["fund"])
	for i := 0; i < len(good); i++ {
		ParseXLMEnvelope(good[:i])
	}
	seed := uint32(7)
	for n := 0; n < 20000; n++ {
		c := append([]byte(nil), good...)
		for k := 0; k < 3; k++ {
			seed = seed*1664525 + 1013904223
			c[int(seed>>8)%len(c)] = byte(seed >> 24)
		}
		ParseXLMEnvelope(c)
	}
	huge := append([]byte(nil), good[:len(good)-72]...) // signature count
	huge = append(huge, 0xff, 0xff, 0xff, 0xff)
	if _, err := ParseXLMEnvelope(huge); err == nil {
		t.Fatal("huge signature count accepted")
	}
}
