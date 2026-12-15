package bizterms

import (
	"crypto/ed25519"
	"encoding/hex"
	"testing"
)

func TestTwoOfThree(t *testing.T) {
	var privs []ed25519.PrivateKey
	var pubs []string
	for i := 0; i < 4; i++ {
		pub, priv, _ := ed25519.GenerateKey(nil)
		privs = append(privs, priv)
		pubs = append(pubs, hex.EncodeToString(pub))
	}
	trusted := pubs[:3]
	tm := &Terms{Network: "test", Seq: 1, Enabled: true, FeeBps: 500, Treasury: "x", Issued: 100,
		Customers: []Customer{{ID: "acme", Name: "Acme", Addr: "a1", Reserved: 2}}}
	tm.Sign(privs[0])
	if tm.Verify(trusted, 200) == nil {
		t.Fatal("one signature accepted")
	}
	tm.Sign(privs[0]) // the same key twice still counts once
	if tm.Verify(trusted, 200) == nil {
		t.Fatal("same key twice accepted")
	}
	tm.Sign(privs[3]) // untrusted key
	if tm.Verify(trusted, 200) == nil {
		t.Fatal("untrusted key counted")
	}
	tm.Sign(privs[2])
	if err := tm.Verify(trusted, 200); err != nil {
		t.Fatal(err)
	}
	tm.FeeBps = 900 // tampering breaks it
	if tm.Verify(trusted, 200) == nil {
		t.Fatal("tampered terms accepted")
	}
	tm.FeeBps = 500
	tm.Customers = append(tm.Customers, Customer{ID: "evil", Name: "x", Addr: "e"})
	if tm.Verify(trusted, 200) == nil {
		t.Fatal("added customer accepted")
	}
	bad := &Terms{Seq: 1, Issued: 1, FeeBps: 2000}
	if bad.Check() == nil {
		t.Fatal("fee above cap accepted")
	}
	exp := &Terms{Seq: 2, Issued: 1, Expires: 50}
	exp.Sign(privs[0])
	exp.Sign(privs[1])
	if exp.Verify(trusted, 60) == nil {
		t.Fatal("expired accepted")
	}
}
