package chainnode

import (
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

func TestAmounts(t *testing.T) {
	for in, want := range map[string]uint64{"1": 1e8, "0.05": 5e6, "1.5": 15e7, ".00000001": 1, "21000000": blockchain.MaxSupply} {
		if v, err := ParseAmount(in); err != nil || v != want {
			t.Errorf("%s -> %d %v", in, v, err)
		}
	}
	for _, bad := range []string{"", "1.123456789", "-1", "1e5", "21000000.1", "abc"} {
		if _, err := ParseAmount(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
	if FormatAmount(150000001) != "1.50000001" {
		t.Fatal(FormatAmount(150000001))
	}
}

func call(t *testing.T, s *Service, name string, args ...any) any {
	t.Helper()
	var p []json.RawMessage
	for _, a := range args {
		b, _ := json.Marshal(a)
		p = append(p, b)
	}
	res, err := s.Methods()[name].Fn(p)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

// Wallet spends split across addresses when no single one covers the amount.
func TestWalletSendSplitAndHistory(t *testing.T) {
	c, err := blockchain.Open(blockchain.Regtest, "")
	if err != nil {
		t.Fatal(err)
	}
	w, _, err := wallet.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	w.SetNetwork(blockchain.Regtest.AddrVersion)
	s := New(blockchain.Regtest, c, blockchain.NewMempool(c), w, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a0 := w.DefaultAddress()
	a1, _ := w.NewAddress("second")
	call(t, s, "generatetoaddress", 1, a0)
	call(t, s, "generatetoaddress", 1, a1.Address)
	call(t, s, "generatetoaddress", blockchain.CoinbaseMaturity, blockchain.AddressFromPub(blockchain.KeyFromPhrase("x").Public, 127))
	per, _, _ := blockchain.Regtest.Split(1)
	friend := blockchain.AddressFromPub(blockchain.KeyFromPhrase("friend").Public, 127)
	amt := FormatAmount(per + per/2) // needs both addresses
	res := call(t, s, "sendtoaddress", friend, amt)
	m, ok := res.(map[string]any)
	if !ok || len(m["txids"].([]string)) != 2 {
		t.Fatalf("expected split send: %v", res)
	}
	call(t, s, "generatetoaddress", 1, blockchain.AddressFromPub(blockchain.KeyFromPhrase("x").Public, 127))
	info := call(t, s, "getaddressinfo", friend).(map[string]any)
	if info["balance_units"].(uint64) != per+per/2 {
		t.Fatalf("friend got %v", info["balance"])
	}
	txs := s.walletTxs(0)
	sends := 0
	for _, x := range txs {
		if x.Category == "send" {
			sends++
		}
	}
	if sends != 2 {
		t.Fatalf("history: %d sends", sends)
	}
}
