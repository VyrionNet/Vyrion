package main

import (
	"bytes"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

func TestSignOffline(t *testing.T) {
	dir := t.TempDir()
	w, _, err := wallet.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	w.SetNetwork(blockchain.Regtest.AddrVersion)
	if err := w.Encrypt("correct horse"); err != nil {
		t.Fatal(err)
	}
	from, _ := w.ParseAddress(w.DefaultAddress())
	to := blockchain.KeyFromPhrase("friend")
	tx := &blockchain.Tx{Kind: blockchain.TxTransfer, Chain: blockchain.Regtest.Magic, To: blockchain.HashPub(to.Public),
		Amount: blockchain.Coin, Fee: 10_000, Nonce: 4}
	unsigned := hex.EncodeToString(tx.Bytes())
	file := filepath.Join(dir, wallet.FileName)
	t.Setenv("VYRION_WALLET_PASSPHRASE", "")
	var out, errb bytes.Buffer
	if rc := run([]string{"-wallet", file, "-network", "regtest", "signoffline", unsigned, w.DefaultAddress()}, &out, &errb); rc != 1 {
		t.Fatalf("signed without the passphrase: %s", errb.String())
	}
	t.Setenv("VYRION_WALLET_PASSPHRASE", "correct horse")
	out.Reset()
	errb.Reset()
	if rc := run([]string{"-wallet", file, "-network", "regtest", "signoffline", unsigned, w.DefaultAddress()}, &out, &errb); rc != 0 {
		t.Fatalf("rc %d: %s", rc, errb.String())
	}
	signed, err := blockchain.DecodeUnsigned(strings.TrimSpace(out.String()), blockchain.Regtest.Magic)
	if err != nil || !signed.VerifySig() || signed.From() != from || signed.Nonce != 4 {
		t.Fatalf("bad signature: %v", err)
	}
	if !strings.Contains(errb.String(), "amount  1.00000000 VYRN") {
		t.Fatalf("summary: %s", errb.String())
	}
	// the wrong network is refused
	if rc := run([]string{"-wallet", file, "-network", "main", "signoffline", unsigned, w.DefaultAddress()}, &out, &errb); rc != 1 {
		t.Fatal("signed a regtest transaction as mainnet")
	}
}
