package altcoin

import (
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
)

// Checking personal_sign signatures from any Base wallet. Ordinary accounts
// sign with ECDSA (checked here). Smart wallets (Coinbase Smart Wallet /
// the Base app with a passkey, Safe, ...) sign with ERC-1271, or ERC-6492
// before they are deployed; those are checked on chain, read-only, by
// running VyrionSigCheck (contrib/base/src) as the init code of an eth_call.

//go:embed sigcheck_contract.json
var sigCheckJSON []byte

var sigCheckInit = func() []byte {
	var c struct{ Init string }
	if err := json.Unmarshal(sigCheckJSON, &c); err != nil {
		panic(err)
	}
	b, err := hex.DecodeString(strings.TrimPrefix(c.Init, "0x"))
	if err != nil || len(b) == 0 {
		panic("sigcheck_contract.json: bad init code")
	}
	return b
}()

// SigCheckCall is the eth_call data (no "to") that checks sig by signer
// over hash: init code + abi.encode(address, bytes32, bytes).
func SigCheckCall(signer EVMAddress, hash [32]byte, sig []byte) []byte {
	out := append([]byte(nil), sigCheckInit...)
	out = append(out, abiWord(signer)...)
	out = append(out, hash[:]...)
	out = append(out, abiWord(big.NewInt(96))...) // offset of the bytes
	out = append(out, abiWord(big.NewInt(int64(len(sig))))...)
	pad := (len(sig) + 31) / 32 * 32
	out = append(out, sig...)
	return append(out, make([]byte, pad-len(sig))...)
}

// IsECDSAFrom says whether sig is a plain 65-byte signature by signer.
func IsECDSAFrom(signer EVMAddress, hash [32]byte, sig []byte) bool {
	if len(sig) != 65 {
		return false
	}
	got, err := RecoverEVMSigner(hash, sig)
	return err == nil && got == signer
}

// MaxWalletSig bounds the signatures accepted (passkey signatures with an
// ERC-6492 wrapper are a few kilobytes).
const MaxWalletSig = 6000

// VerifyWalletSig checks a personal_sign signature by signer over hash, from
// an ordinary account or a smart wallet (deployed or not).
func (b *BaseRPC) VerifyWalletSig(signer EVMAddress, hash [32]byte, sig []byte) (bool, error) {
	if IsECDSAFrom(signer, hash, sig) {
		return true, nil
	}
	if len(sig) == 0 || len(sig) > MaxWalletSig {
		return false, nil
	}
	var res string
	// a gas cap: a smart wallet that is not deployed yet is simulated
	// through its factory, which must not run up an unbounded call
	call := map[string]string{"data": "0x" + hex.EncodeToString(SigCheckCall(signer, hash, sig)), "gas": "0x4c4b40"} // 5,000,000
	if err := b.call("eth_call", &res, call, "latest"); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "revert") {
			return false, nil
		}
		return false, err
	}
	out, err := hex.DecodeString(strings.TrimPrefix(res, "0x"))
	if err != nil {
		return false, errors.New("bad reply checking a signature")
	}
	return len(out) > 0 && out[len(out)-1] == 1, nil
}
