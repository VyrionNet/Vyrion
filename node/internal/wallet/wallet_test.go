package wallet

import (
	"encoding/hex"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPrincipalTextVectors(t *testing.T) {
	if got := PrincipalText([]byte{}); got != "aaaaa-aa" {
		t.Fatalf("management canister: %s", got)
	}
	if got := PrincipalText([]byte{0x04}); got != "2vxsx-fae" {
		t.Fatalf("anonymous: %s", got)
	}
	p, err := ParsePrincipal("2vxsx-fae")
	if err != nil || len(p) != 1 || p[0] != 4 {
		t.Fatalf("parse anonymous: %v %v", p, err)
	}
	if _, err := ParsePrincipal("2vxsx-fai"); err == nil {
		t.Fatal("bad checksum accepted")
	}
}

// Vectors from the ICRC-1 standard's textual account encoding section.
func TestICRC1AccountVectors(t *testing.T) {
	owner := "k2t6j-2nvnp-4zjm3-25dtz-6xhaa-c7boj-5gayf-oj3xs-i43lp-teztq-6ae"
	p, err := ParsePrincipal(owner)
	if err != nil {
		t.Fatal(err)
	}
	var sub [32]byte
	for i := range sub {
		sub[i] = byte(i + 1)
	}
	a := Account{Owner: p, Subaccount: sub}
	want := owner + "-dfxgiyy.102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
	if a.String() != want {
		t.Fatalf("got  %s\nwant %s", a.String(), want)
	}
	back, err := ParseAccount(want)
	if err != nil || back.Subaccount != sub {
		t.Fatalf("roundtrip: %v", err)
	}
	one := Account{Owner: p, Subaccount: SubaccountFor(1)}
	if one.String() != owner+"-6cc627i.1" {
		t.Fatalf("subaccount 1: %s", one.String())
	}
	if def, err := ParseAccount(owner); err != nil || !def.IsDefault() {
		t.Fatal("default account")
	}
	if _, err := ParseAccount(owner + "-aaaaaaa.1"); err == nil {
		t.Fatal("bad account checksum accepted")
	}
}

func TestWalletLifecycle(t *testing.T) {
	dir := t.TempDir()
	w, created, err := Open(dir)
	if err != nil || !created {
		t.Fatal(err)
	}
	addr0 := w.DefaultAddress()
	if !strings.HasPrefix(addr0, "t") {
		t.Fatalf("testnet address should start with t: %q", addr0)
	}
	if !strings.HasSuffix(w.PrincipalText(), "-qe") && len(w.PrincipalText()) != 63 {
		// self-authenticating principals are 29 bytes → 63 chars
		t.Fatalf("principal text length %d", len(w.PrincipalText()))
	}
	a1, err := w.NewAddress("savings")
	if err != nil || a1.Index != 1 || a1.Address == addr0 {
		t.Fatalf("new address %+v", a1)
	}
	if err := w.SetLabel(a1.Address, "rainy day"); err != nil {
		t.Fatal(err)
	}

	sig, err := w.SignMessage(addr0, "hello vyrion")
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := w.VerifyMessage(addr0, sig, "hello vyrion"); !ok {
		t.Fatal("signature should verify")
	}
	if ok, _ := w.VerifyMessage(addr0, sig, "hello vyrion!"); ok {
		t.Fatal("altered message must not verify")
	}
	if ok, _ := w.VerifyMessage(a1.Address, sig, "hello vyrion"); ok {
		t.Fatal("a different address must not verify")
	}
	if _, err := w.AddBook("2vxsx-fae", "anon"); err == nil {
		t.Fatal("non-chain address accepted in book")
	}
	other := blockchain.AddressFromPub(blockchain.KeyFromPhrase("friend").Public, DefaultVersion)
	if _, err := w.AddBook(other, "friend"); err != nil {
		t.Fatal(err)
	}

	// Encrypt → locked → unlock → auto-relock.
	if err := w.Encrypt("short"); err == nil {
		t.Fatal("short passphrase accepted")
	}
	if err := w.Encrypt("correct horse battery"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Signer(); err != ErrLocked {
		t.Fatal("should be locked after encrypting")
	}
	if _, err := w.NewAddress("x"); err != ErrLocked {
		t.Fatal("new address while locked")
	}
	if len(w.Addresses()) != 2 || w.DefaultAddress() != addr0 {
		t.Fatal("addresses must stay visible while locked")
	}
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	if strings.Contains(string(raw), `"seed": "`) {
		t.Fatal("seed written in plaintext after encryption")
	}
	if err := w.Unlock("wrong pass phrase", 60); err != ErrWrongPass {
		t.Fatalf("wrong pass: %v", err)
	}
	now := time.Now()
	w.Now = func() time.Time { return now }
	if err := w.Unlock("correct horse battery", 60); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Signer(); err != nil {
		t.Fatal("should be unlocked")
	}
	w.Now = func() time.Time { return now.Add(61 * time.Second) }
	if _, err := w.Signer(); err != ErrLocked {
		t.Fatal("should auto-relock")
	}
	if err := w.ChangePassphrase("correct horse battery", "new passphrase 2"); err != nil {
		t.Fatal(err)
	}

	// Reopen: same principal, labels, book; encrypted and locked.
	w2, created, err := Open(dir)
	if err != nil || created {
		t.Fatal(err)
	}
	if w2.PrincipalText() != w.PrincipalText() || !w2.Info().Locked || len(w2.Book()) != 1 {
		t.Fatalf("reopen mismatch: %+v", w2.Info())
	}
	if w2.LabelFor(a1.Address) != "rainy day" {
		t.Fatal("label lost")
	}
	if err := w2.Unlock("new passphrase 2", 10); err != nil {
		t.Fatal(err)
	}
	seed, _ := w2.Seed()
	if b, _ := hex.DecodeString(seed); len(b) != 32 {
		t.Fatal("seed")
	}
	if err := w2.Backup(dir); err != nil {
		t.Fatal(err)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "vyrion-wallet-backup-*.dat")); len(m) != 1 {
		t.Fatal("backup not written")
	}
}
