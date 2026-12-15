package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vyrion-network/vyrion-node/internal/rpc"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

func TestWalletSet(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main")
	other := filepath.Join(root, "mining") // a data folder of another node
	loose := filepath.Join(root, "Desktop")
	for _, d := range []string{main, other, loose} {
		os.MkdirAll(d, 0o700)
	}
	def, _, err := wallet.Open(main)
	if err != nil {
		t.Fatal(err)
	}
	ow, _, _ := wallet.Open(other)
	ow.SetNetwork(70)
	os.WriteFile(filepath.Join(other, "vyrion.conf"), []byte("network=main\n"), 0o600)
	// a backup copy of the mining wallet under another name, and a different one
	b, _ := os.ReadFile(filepath.Join(other, wallet.FileName))
	os.WriteFile(filepath.Join(loose, "mining-copy.dat"), b, 0o600)
	os.MkdirAll(filepath.Join(root, "liq"), 0o700)
	lw, _, _ := wallet.Open(filepath.Join(root, "liq"))
	lw.SetNetwork(70)

	locked := map[string]bool{}
	busy := ""
	ws := &WalletSet{DataDir: main, Version: 70, Default: def,
		Lock: func(p string) (func(), error) {
			if p == busy {
				return nil, ErrFolderInUse
			}
			locked[p] = true
			return func() { delete(locked, p) }, nil
		},
		MethodsFor: func(w *wallet.Wallet) map[string]rpc.Method {
			return map[string]rpc.Method{"getaddress": {Fn: func(p []json.RawMessage) (any, error) { return w.DefaultAddress(), nil }}}
		}}

	// the default wallet can't be added again
	if _, err := ws.Add(main, ""); err == nil || !strings.Contains(err.Error(), "default wallet") {
		t.Fatalf("default: %v", err)
	}
	// a running node owns the folder: refused with a clear message
	busy = filepath.Join(other, "vyriond.lock")
	if _, err := ws.Add(other, "Mining"); err == nil || !strings.Contains(err.Error(), "stop that node first") {
		t.Fatalf("busy: %v", err)
	}
	busy = ""
	id, err := ws.Add(other, "Mining") // a folder works: its wallet.dat is used
	if err != nil {
		t.Fatal(err)
	}
	if !locked[filepath.Join(other, "vyriond.lock")] {
		t.Fatal("the mining folder is not locked while its wallet is open")
	}
	// the same keys under another file name are refused
	if _, err := ws.Add(filepath.Join(loose, "mining-copy.dat"), ""); err == nil || !strings.Contains(err.Error(), "already open") {
		t.Fatalf("duplicate keys: %v", err)
	}
	lid, err := ws.Add(filepath.Join(root, "liq", "wallet.dat"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Add(filepath.Join(root, "missing", "wallet.dat"), ""); err == nil {
		t.Fatal("a missing file was accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "missing", "wallet.dat")); err == nil {
		t.Fatal("a wallet was created where none existed")
	}
	cid, err := ws.Create("Hive wallet")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Create("hive wallet"); err == nil {
		t.Fatal("same name twice")
	}

	// walletrun acts on the chosen wallet
	m := ws.Methods()
	run := func(id, method string) (any, error) {
		p := []json.RawMessage{json.RawMessage(`"` + id + `"`), json.RawMessage(`"` + method + `"`)}
		return m["walletrun"].Fn(p)
	}
	if a, err := run(id, "getaddress"); err != nil || a != ow.DefaultAddress() {
		t.Fatalf("mining wallet: %v %v", a, err)
	}
	if a, _ := run(lid, "getaddress"); a != lw.DefaultAddress() {
		t.Fatalf("liquidity wallet: %v", a)
	}
	if _, err := run(id, "stop"); err == nil {
		t.Fatal("a non-wallet method ran through walletrun")
	}
	ls, _ := m["listwallets"].Fn(nil)
	if n := len(ls.(map[string]any)["wallets"].([]map[string]any)); n != 4 {
		t.Fatalf("listwallets: %d", n)
	}

	// the list survives a restart (and the folder is locked again)
	ws.Close()
	if len(locked) != 0 {
		t.Fatal("locks not released on close")
	}
	ws2 := &WalletSet{DataDir: main, Version: 70, Default: def, Lock: ws.Lock, MethodsFor: ws.MethodsFor}
	busy = filepath.Join(other, "vyriond.lock") // meanwhile the mining node was started
	ws2.Load()
	if _, err := ws2.Get(id); err == nil || !strings.Contains(err.Error(), "not open") {
		t.Fatalf("busy after restart: %v", err)
	}
	if _, err := ws2.Get(cid); err != nil {
		t.Fatalf("created wallet after restart: %v", err)
	}
	busy = ""
	if err := ws2.Retry(id); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if err := ws2.Remove(lid); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "liq", "wallet.dat")); err != nil {
		t.Fatal("removing from the list deleted the file")
	}
	ws2.Close()
}
