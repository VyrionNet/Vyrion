package basetest

import (
	"math/big"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
)

// A mock smart wallet for tests (contrib/base/test/MockSmartWallet.sol),
// shaped like Coinbase Smart Wallet where it matters: it signs with
// ERC-1271 over a hash bound to the wallet, with a wrapped signature;
// before it is deployed it signs with ERC-6492 (factory + calldata +
// inner signature + magic); it sends transactions through its owner
// (an ordinary key) calling execute(target, value, data).

var erc6492Magic = func() []byte {
	b := make([]byte, 32)
	for i := range b {
		if i%2 == 0 {
			b[i] = 0x64
		} else {
			b[i] = 0x92
		}
	}
	return b
}()

// SmartWallets deploys the mock wallet factory (once) and returns it.
func (c *Chain) SmartWallets() Addr {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.walletFactory.IsZero() {
		c.walletFactory = c.deploy(Bytecode("MockSmartWalletFactory", false))
	}
	return c.walletFactory
}

// SmartWalletAddr is the (counterfactual) wallet address of owner.
func (c *Chain) SmartWalletAddr(owner Addr) Addr {
	f := c.SmartWallets()
	out, ok := c.View(f, altcoin.ABICall("getAddress(address)", owner))
	if !ok || len(out) < 32 {
		panic("getAddress failed")
	}
	return Addr(out[12:32])
}

// SmartWalletDeployed says whether the wallet has code.
func (c *Chain) SmartWalletDeployed(w Addr) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.st.get(w).code) > 0
}

// SmartWalletSign signs hash for owner's smart wallet the way the wallet
// would answer personal_sign (hash is the EIP-191 hash): ERC-1271 if the
// wallet is deployed, ERC-6492 otherwise.
func (c *Chain) SmartWalletSign(owner altcoin.Key, hash [32]byte) []byte {
	w := c.SmartWalletAddr(owner.EVMAddress())
	return SmartWalletSig(owner, w, c.SmartWallets(), hash, c.SmartWalletDeployed(w))
}

// SmartWalletSig builds the mock wallet's signature (also for a real node).
func SmartWalletSig(owner altcoin.Key, w, factory Addr, hash [32]byte, deployed bool) []byte {
	inner := keccakBound(hash, w)
	ecdsa := owner.SignHash(inner)
	// abi.encode(uint256 0, bytes ecdsa)
	wrapped := append(w32(big.NewInt(0)), w32(big.NewInt(64))...)
	wrapped = append(wrapped, dynBytes(ecdsa)...)
	if deployed {
		return wrapped
	}
	// abi.encode(address factory, bytes createAccount(owner), bytes wrapped) ++ magic
	data := altcoin.ABICall("createAccount(address)", owner.EVMAddress())
	head := append(w32(addrInt(factory)), w32(big.NewInt(96))...)
	d1 := dynBytes(data)
	head = append(head, w32(big.NewInt(int64(96+len(d1))))...)
	out := append(append(head, d1...), dynBytes(wrapped)...)
	return append(out, erc6492Magic...)
}

func keccakBound(hash [32]byte, w Addr) [32]byte {
	b := append(append([]byte(nil), hash[:]...), w32(new(big.Int).SetBytes(w[:]))...)
	return altcoin.Keccak256(b)
}

func w32(x *big.Int) []byte {
	b := make([]byte, 32)
	x.FillBytes(b)
	return b
}

func dynBytes(b []byte) []byte {
	out := w32(big.NewInt(int64(len(b))))
	pad := (len(b) + 31) / 32 * 32
	out = append(out, b...)
	return append(out, make([]byte, pad-len(b))...)
}

func addrInt(a Addr) *big.Int { return new(big.Int).SetBytes(a[:]) }
