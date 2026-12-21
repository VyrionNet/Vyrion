package basetest

import (
	"encoding/hex"
	"math/big"
	"os"
	"testing"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
)

// The signature checker on a real EVM node (contrib/base/anvil-check.sh):
// the mock smart wallet factory deployed by forge, a wallet signing before
// and after it exists.
func TestSigCheckOnRealNode(t *testing.T) {
	url := os.Getenv("BASE_TEST_RPC")
	fac := os.Getenv("BASE_TEST_WALLET_FACTORY")
	if url == "" || fac == "" {
		t.Skip("BASE_TEST_RPC / BASE_TEST_WALLET_FACTORY not set")
	}
	rpc := &altcoin.BaseRPC{Servers: []string{url}}
	factory, _ := altcoin.ParseEVMAddress(fac)
	kb, _ := hex.DecodeString(os.Getenv("BASE_TEST_WALLET_OWNER_KEY"))
	owner := altcoin.KeyFromBytes(kb)
	out, err := rpc.Call(altcoin.EVMAddress{}, factory, altcoin.ABICall("getAddress(address)", owner.EVMAddress()))
	if err != nil || len(out) < 32 {
		t.Fatal(err)
	}
	w := Addr(out[12:32])
	msg := []byte("Vyrion swap: real node check")
	hash, other := altcoin.EIP191Hash(msg), altcoin.EIP191Hash([]byte("x"))
	check := func(name string, signer Addr, h [32]byte, sig []byte, want bool) {
		t.Helper()
		ok, err := rpc.VerifyWalletSig(signer, h, sig)
		if err != nil || ok != want {
			t.Fatalf("%s: got %v (%v), want %v", name, ok, err, want)
		}
		t.Logf("%s: %v", name, ok)
	}
	check("EOA", owner.EVMAddress(), hash, owner.SignEIP191(msg), true)
	s6492 := SmartWalletSig(owner, w, factory, hash, false)
	check("6492 (not deployed)", w, hash, s6492, true)
	check("6492, other message", w, other, s6492, false)
	if code, _ := rpc.Code(w); len(code) > 0 {
		t.Fatal("the check deployed the wallet for real")
	}
	// deploy it for real
	chainID, _ := rpc.ChainID()
	n, _ := rpc.Nonce(owner.EVMAddress(), "pending")
	head, _ := rpc.Head("latest")
	tx := &altcoin.EVMTx{ChainID: chainID, Nonce: n, TipCap: big.NewInt(1e9), FeeCap: new(big.Int).Add(new(big.Int).Mul(head.BaseFee, big.NewInt(2)), big.NewInt(1e9)),
		Gas: 1_000_000, To: factory, Value: new(big.Int), Data: altcoin.ABICall("createAccount(address)", owner.EVMAddress())}
	tx.Sign(owner)
	if _, err := rpc.Send(tx.Raw()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		if code, _ := rpc.Code(w); len(code) > 0 {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if code, _ := rpc.Code(w); len(code) == 0 {
		t.Fatal("wallet not deployed")
	}
	check("1271 (deployed)", w, hash, SmartWalletSig(owner, w, factory, hash, true), true)
	check("6492 after deployment", w, hash, s6492, true)
	check("1271, other message", w, other, SmartWalletSig(owner, w, factory, hash, true), false)
}
