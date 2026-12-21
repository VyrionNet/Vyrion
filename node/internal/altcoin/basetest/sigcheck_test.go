package basetest

import (
	"bytes"
	"math/big"
	"net/http/httptest"
	"testing"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
)

// VerifyWalletSig accepts signatures from ordinary accounts and from smart
// wallets before (ERC-6492) and after (ERC-1271) deployment, and nothing
// else.
func TestVerifyWalletSig(t *testing.T) {
	w := newWorld(t)
	srv := httptest.NewServer(w.c.Handler())
	defer srv.Close()
	rpc := &altcoin.BaseRPC{Servers: []string{srv.URL}}
	msg := []byte("Vyrion swap: buy 5 VYRN for 5 USDC")
	hash := altcoin.EIP191Hash(msg)
	other := altcoin.EIP191Hash([]byte("something else"))
	check := func(name string, signer altcoin.EVMAddress, h [32]byte, sig []byte, want bool) {
		t.Helper()
		ok, err := rpc.VerifyWalletSig(signer, h, sig)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if ok != want {
			t.Errorf("%s: got %v, want %v", name, ok, want)
		}
	}
	// ordinary account
	check("EOA", w.alice.EVMAddress(), hash, w.alice.SignEIP191(msg), true)
	check("EOA, other key", w.bob.EVMAddress(), hash, w.alice.SignEIP191(msg), false)
	check("EOA, other message", w.alice.EVMAddress(), other, w.alice.SignEIP191(msg), false)

	owner := altcoin.KeyFromBytes(bytes.Repeat([]byte{9}, 32))
	sw := w.c.SmartWalletAddr(owner.EVMAddress())
	if w.c.SmartWalletDeployed(sw) {
		t.Fatal("wallet deployed too early")
	}
	// not deployed yet: ERC-6492
	sig6492 := w.c.SmartWalletSign(owner, hash)
	check("6492", sw, hash, sig6492, true)
	check("6492, other message", sw, other, sig6492, false)
	check("6492, claimed by another address", w.bob.EVMAddress(), hash, sig6492, false)
	thief := altcoin.KeyFromBytes(bytes.Repeat([]byte{8}, 32))
	check("6492 signed by another owner", sw, hash, w.c.SmartWalletSign(thief, hash), false)
	bad := append([]byte(nil), sig6492...)
	bad[len(bad)-32-96+5] ^= 1 // inside the owner's ECDSA signature
	check("6492, tampered", sw, hash, bad, false)
	if w.c.SmartWalletDeployed(sw) {
		t.Fatal("the check deployed the wallet for real")
	}
	// a plain ECDSA signature by the owner is not the wallet's signature
	check("owner's ECDSA for the wallet", sw, hash, owner.SignEIP191(msg), false)

	// deploy it: ERC-1271
	w.c.Fund(owner.EVMAddress(), eth, nil)
	w.send(owner, w.c.SmartWallets(), new(big.Int), altcoin.ABICall("createAccount(address)", owner.EVMAddress()))
	if !w.c.SmartWalletDeployed(sw) {
		t.Fatal("wallet not deployed")
	}
	sig1271 := w.c.SmartWalletSign(owner, hash)
	if bytes.Equal(sig1271, sig6492) {
		t.Fatal("expected a plain 1271 signature once deployed")
	}
	check("1271", sw, hash, sig1271, true)
	check("1271, other message", sw, other, sig1271, false)
	check("6492 after deployment", sw, hash, sig6492, true) // still valid: the wrapper is skipped
	check("empty", sw, hash, nil, false)
	check("junk", sw, hash, []byte{1, 2, 3}, false)
}
