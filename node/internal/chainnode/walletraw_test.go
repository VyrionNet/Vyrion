package chainnode

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

func rawRig(t *testing.T) (*Service, *wallet.Wallet, string) {
	t.Helper()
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
	other := blockchain.AddressFromPub(blockchain.KeyFromPhrase("x").Public, blockchain.Regtest.AddrVersion)
	call(t, s, "generatetoaddress", 2, w.DefaultAddress())
	call(t, s, "generatetoaddress", blockchain.CoinbaseMaturity, other)
	return s, w, other
}

func callErr(s *Service, name string, args ...any) (any, error) {
	var p []json.RawMessage
	for _, a := range args {
		b, _ := json.Marshal(a)
		p = append(p, b)
	}
	return s.Methods()[name].Fn(p)
}

// createrawtransaction → signrawtransactionwithwallet → sendrawtransaction,
// and listsinceblock picks it up with the right lastblock.
func TestRawTransactionAndListSinceBlock(t *testing.T) {
	s, w, other := rawRig(t)
	mark := s.Chain.Tip().Hash.String()
	friend := blockchain.AddressFromPub(blockchain.KeyFromPhrase("friend").Public, blockchain.Regtest.AddrVersion)
	cr := call(t, s, "createrawtransaction", w.DefaultAddress(), friend, "1.25", "invoice 7").(map[string]any)
	if cr["pubkey_known"] != true || cr["nonce"].(uint64) != 0 {
		t.Fatalf("create: %v", cr)
	}
	if res, err := callErr(s, "sendrawtransaction", cr["hex"]); err == nil {
		t.Fatalf("an unsigned transaction was accepted: %v", res)
	}
	sg := call(t, s, "signrawtransactionwithwallet", cr["hex"]).(map[string]any)
	txid := call(t, s, "sendrawtransaction", sg["hex"]).(string)
	if txid != sg["txid"] {
		t.Fatal("txid mismatch")
	}
	// pending: listed with 0 confirmations
	ls := call(t, s, "listsinceblock", mark).(map[string]any)
	if !hasTx(ls, txid, 0) || ls["lastblock"] != s.Chain.Tip().Hash.String() {
		t.Fatalf("pending not listed: %v", ls)
	}
	call(t, s, "generatetoaddress", 1, other)
	ls = call(t, s, "listsinceblock", mark, 3).(map[string]any)
	if !hasTx(ls, txid, 1) {
		t.Fatalf("confirmed not listed: %v", ls)
	}
	if ls["lastblock"] != s.Chain.NodeAt(s.Chain.Height()-2).Hash.String() {
		t.Fatal("lastblock should be target_confirmations-1 below the tip")
	}
	// from the tip: nothing new
	ls = call(t, s, "listsinceblock", s.Chain.Tip().Hash.String()).(map[string]any)
	if hasTx(ls, txid, -2) {
		t.Fatal("an older transaction was listed again")
	}
	if _, err := callErr(s, "listsinceblock", strings.Repeat("ab", 32)); err == nil {
		t.Fatal("unknown block accepted")
	}
	// a second raw tx gets the next nonce, counting the pending one
	cr2 := call(t, s, "createrawtransaction", w.DefaultAddress(), friend, "0.5").(map[string]any)
	call(t, s, "sendrawtransaction", call(t, s, "signrawtransactionwithwallet", cr2["hex"]).(map[string]any)["hex"])
	cr3 := call(t, s, "createrawtransaction", w.DefaultAddress(), friend, "0.5").(map[string]any)
	if cr3["nonce"].(uint64) != 2 {
		t.Fatalf("nonce %v", cr3["nonce"])
	}
}

func hasTx(ls map[string]any, txid string, confs int64) bool {
	for _, x := range ls["transactions"].([]WalletTx) {
		if x.TxID == txid && (confs < -1 || x.Confirmations == confs) {
			return true
		}
	}
	return false
}

// A transfer from an address this node has no key for: created without a
// public key, signed elsewhere (as the offline signer does), then broadcast.
func TestRawTransactionSignedElsewhere(t *testing.T) {
	s, w, _ := rawRig(t)
	cold, _, err := wallet.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cold.SetNetwork(blockchain.Regtest.AddrVersion)
	call(t, s, "sendtoaddress", cold.DefaultAddress(), "3")
	call(t, s, "generatetoaddress", 1, w.DefaultAddress())
	cr := call(t, s, "createrawtransaction", cold.DefaultAddress(), w.DefaultAddress(), "1").(map[string]any)
	if cr["pubkey_known"] != false {
		t.Fatal("the node should not know the cold key")
	}
	// the hot wallet must not be able to sign it
	if _, err := callErr(s, "signrawtransactionwithwallet", cr["hex"], cold.DefaultAddress()); err == nil {
		t.Fatal("signed with a key the wallet does not have")
	}
	tx, err := blockchain.DecodeUnsigned(cr["hex"].(string), blockchain.Regtest.Magic)
	if err != nil {
		t.Fatal(err)
	}
	h, _ := cold.ParseAddress(cold.DefaultAddress())
	k, err := cold.KeyFor(h)
	if err != nil {
		t.Fatal(err)
	}
	if err := blockchain.SignTransfer(tx, k, blockchain.MinRelayFeeRate); err != nil {
		t.Fatal(err)
	}
	call(t, s, "sendrawtransaction", hex.EncodeToString(tx.Bytes()))
	// another network's transaction is refused by the signer
	if _, err := blockchain.DecodeUnsigned(cr["hex"].(string), blockchain.Mainnet.Magic); err == nil {
		t.Fatal("wrong network accepted")
	}
	// a key that is not the named sender's is refused
	signed := call(t, s, "createrawtransaction", w.DefaultAddress(), cold.DefaultAddress(), "1").(map[string]any)
	tx2, _ := blockchain.DecodeUnsigned(signed["hex"].(string), blockchain.Regtest.Magic)
	if err := blockchain.SignTransfer(tx2, k, blockchain.MinRelayFeeRate); err == nil {
		t.Fatal("signed for another sender's key")
	}
}

// walletnotify and blocknotify run their commands with the txid / hash.
func TestNotifyHooks(t *testing.T) {
	s, w, other := rawRig(t)
	dir := t.TempDir()
	wf, bf := filepath.Join(dir, "wallet.txt"), filepath.Join(dir, "block.txt")
	s.WalletNotify = "echo %s >> " + wf
	s.BlockNotify = "echo %s >> " + bf
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.notifyLoop(ctx)
	time.Sleep(100 * time.Millisecond)
	friend := blockchain.AddressFromPub(blockchain.KeyFromPhrase("friend").Public, blockchain.Regtest.AddrVersion)
	txid := call(t, s, "sendtoaddress", friend, "1").(string)
	waitLines(t, wf, txid, 1)
	call(t, s, "generatetoaddress", 1, other)
	tip := s.Chain.Tip().Hash.String()
	waitLines(t, bf, tip, 1)
	waitLines(t, wf, txid, 2) // pending, then confirmed
	_ = w
}

func waitLines(t *testing.T, path, want string, n int) {
	t.Helper()
	for i := 0; i < 100; i++ {
		b, _ := os.ReadFile(path)
		if strings.Count(string(b), want) >= n {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	b, _ := os.ReadFile(path)
	t.Fatalf("%s: want %d× %s, got %q", path, n, want, b)
}

// After a reorganization, listsinceblock from a block that left the best
// chain lists what happened since the fork and reports the dropped tx.
func TestListSinceBlockReorg(t *testing.T) {
	s, w, other := rawRig(t)
	fork := s.Chain.Height()
	b, _ := blockchain.Open(blockchain.Regtest, "") // a rival copy of the chain up to the fork
	for h := uint64(1); h <= fork; h++ {
		if _, err := b.ProcessBlock(s.Chain.RawBlock(s.Chain.NodeAt(h).Hash)); err != nil {
			t.Fatal(err)
		}
	}
	friend := blockchain.AddressFromPub(blockchain.KeyFromPhrase("friend").Public, blockchain.Regtest.AddrVersion)
	txid := call(t, s, "sendtoaddress", friend, "1").(string)
	call(t, s, "generatetoaddress", 1, other)
	stale := s.Chain.Tip().Hash.String()
	payout, _ := w.ParseAddress(other)
	bm := blockchain.NewMempool(b)
	for i := 0; i < 3; i++ {
		blk := b.MineBlock(payout, bm, 1<<24)
		if blk == nil {
			t.Fatal("mine")
		}
		if _, err := b.ProcessBlock(blk.Bytes()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Chain.ProcessBlock(blk.Bytes()); err != nil {
			t.Fatal(err)
		}
	}
	if s.Chain.IsMain(mustParse(t, stale)) {
		t.Fatal("no reorganization happened")
	}
	ls := call(t, s, "listsinceblock", stale).(map[string]any)
	removed, _ := ls["removed"].([]TxView)
	found := false
	for _, r := range removed {
		found = found || r.TxID == txid
	}
	if !found {
		t.Fatalf("dropped tx not reported: %+v", ls["removed"])
	}
}

func mustParse(t *testing.T, s string) blockchain.Hash {
	h, err := blockchain.ParseHash(s)
	if err != nil {
		t.Fatal(err)
	}
	return h
}
