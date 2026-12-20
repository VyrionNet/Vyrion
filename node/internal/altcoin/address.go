// Package altcoin is a small layer for the UTXO coins Vyrion swaps against
// (Dogecoin, Litecoin, Dash): keys derived from the Vyrion wallet seed,
// legacy (non-SegWit) transactions, P2PKH and P2SH hash time-locked
// contracts, a script verifier used to check every transaction before it is
// broadcast, and clients for public data services. It never runs a node of
// those coins.
package altcoin

import (
	"bytes"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// Net is one network of a chain: its address prefixes (chainparams.cpp).
type Net struct {
	Name       string
	PubKey     byte     // P2PKH address version
	Script     byte     // P2SH address version
	ScriptAlt  byte     // older P2SH version still accepted (Litecoin "3..."), 0 = none
	HRP        string   // bech32 prefix for segwit addresses (send only), "" = none
	CashAddr   string   // CashAddr prefix (Bitcoin Cash): addresses are shown in that form
	Alphabet   string   // base58 alphabet ("" = Bitcoin's; XRP has its own)
	NoScript   bool     // the chain has no script addresses (XRP accounts)
	Passphrase string   // Stellar network passphrase
	ChainID    uint64   // Base (EVM) chain id
	Token      string   // Base: the ERC-20 contract (USDC), "" for ETH
	HTLC       string   // Base: the swap contract ("" until deployed)
	RPC        []string // Base: default public JSON-RPC servers
	Starts     string   // what its addresses start with (for messages)
	Chain      *Chain
}

// Mainnet and Testnet are Dogecoin's (set in chain.go), as in 0.22.1.
var Mainnet, Testnet *Net

const b58 = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

func base58Encode(b []byte) string { return base58EncodeA(b58, b) }

func base58EncodeA(alpha string, b []byte) string {
	x := new(big.Int).SetBytes(b)
	r := new(big.Int)
	base := big.NewInt(58)
	var out []byte
	for x.Sign() > 0 {
		x.DivMod(x, base, r)
		out = append(out, alpha[r.Int64()])
	}
	for _, c := range b {
		if c != 0 {
			break
		}
		out = append(out, alpha[0])
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return string(out)
}

func base58Decode(s string) ([]byte, error) { return base58DecodeA(b58, s) }

func base58DecodeA(alpha, s string) ([]byte, error) {
	x := new(big.Int)
	base := big.NewInt(58)
	for _, c := range []byte(s) {
		i := bytes.IndexByte([]byte(alpha), c)
		if i < 0 {
			return nil, errors.New("invalid base58 character")
		}
		x.Mul(x, base)
		x.Add(x, big.NewInt(int64(i)))
	}
	out := x.Bytes()
	for _, c := range []byte(s) {
		if c != alpha[0] {
			break
		}
		out = append([]byte{0}, out...)
	}
	return out, nil
}

func checkEncode(version byte, payload []byte) string { return checkEncodeA(b58, version, payload) }

func checkEncodeA(alpha string, version byte, payload []byte) string {
	b := append([]byte{version}, payload...)
	sum := DoubleSHA256(b)
	return base58EncodeA(alpha, append(b, sum[:4]...))
}

func checkDecode(s string) (byte, []byte, error) { return checkDecodeA(b58, s) }

func checkDecodeA(alpha, s string) (byte, []byte, error) {
	b, err := base58DecodeA(alpha, s)
	if err != nil {
		return 0, nil, err
	}
	if len(b) < 5 {
		return 0, nil, errors.New("address too short")
	}
	sum := DoubleSHA256(b[:len(b)-4])
	if !bytes.Equal(sum[:4], b[len(b)-4:]) {
		return 0, nil, errors.New("address checksum does not match (typo?)")
	}
	return b[0], b[1 : len(b)-4], nil
}

// Address is a decoded address: a 20-byte hash and whether it is P2SH (a
// script) or P2PKH (a key); or, for a segwit address (Litecoin, send only),
// a witness version and program.
type Address struct {
	Hash    [20]byte
	Script  bool
	Witness bool
	WitVer  byte
	Program []byte
}

// IsPKH: a plain key address (what swap contracts need for both sides).
func (a Address) IsPKH() bool { return !a.Script && !a.Witness }

func (n *Net) Encode(a Address) string {
	if a.Witness {
		return encodeSegwit(n.HRP, a.WitVer, a.Program)
	}
	if n.CashAddr != "" {
		typ := byte(0)
		if a.Script {
			typ = 1
		}
		return cashEncode(n.CashAddr, typ, a.Hash[:])
	}
	v := n.PubKey
	if a.Script {
		v = n.Script
	}
	if n.Alphabet != "" {
		return checkEncodeA(n.Alphabet, v, a.Hash[:])
	}
	return checkEncode(v, a.Hash[:])
}

func (n *Net) alpha() string {
	if n.Alphabet != "" {
		return n.Alphabet
	}
	return b58
}

func (n *Net) wrong() error {
	name := "Dogecoin"
	if n.Chain != nil {
		name = n.Chain.Name
	}
	if n.Name == "main" {
		return fmt.Errorf("not a %s address (they start with %s)", name, n.Starts)
	}
	return fmt.Errorf("not a %s %snet address (they start with %s)", name, n.Name, n.Starts)
}

// Decode parses an address of this network.
func (n *Net) Decode(s string) (Address, error) {
	s = strings.TrimSpace(s)
	if n.ChainID != 0 {
		return Address{}, errors.New("internal: Base addresses are read with ParseEVMAddress")
	}
	if n.Passphrase != "" { // Stellar keys are not hashes: see DecodeXLMAddress
		return Address{}, errors.New("internal: Stellar addresses are read with DecodeXLMAddress")
	}
	if n.CashAddr != "" && (strings.Contains(s, ":") || (len(s) >= 42 && strings.ContainsAny(strings.ToLower(s[:1]), "qpzr"))) {
		typ, h, err := cashDecode(n.CashAddr, s)
		if err != nil {
			if strings.Contains(err.Error(), "checksum") {
				return Address{}, err
			}
			return Address{}, fmt.Errorf("%v (%s)", n.wrong(), err)
		}
		var a Address
		copy(a.Hash[:], h)
		a.Script = typ == 1 || typ == 3
		return a, nil
	}
	if n.HRP != "" && strings.HasPrefix(strings.ToLower(s), n.HRP+"mweb1") {
		return Address{}, errors.New("MWEB (private) addresses are not supported: use a normal address")
	}
	if n.HRP != "" && strings.HasPrefix(strings.ToLower(s), n.HRP+"1") {
		ver, prog, err := decodeSegwit(n.HRP, s)
		if err != nil {
			return Address{}, fmt.Errorf("%v (%s)", n.wrong(), err)
		}
		return Address{Witness: true, WitVer: ver, Program: prog}, nil
	}
	if n.NoScript && (strings.HasPrefix(s, "X") || strings.HasPrefix(s, "T")) && len(s) >= 46 { // mainnet X..., testnet T...
		return Address{}, errors.New("X-addresses are not supported: use the r... address and enter the destination tag separately")
	}
	v, p, err := checkDecodeA(n.alpha(), s)
	if err != nil {
		if strings.Contains(err.Error(), "checksum") {
			return Address{}, err
		}
		return Address{}, n.wrong()
	}
	if len(p) != 20 {
		return Address{}, n.wrong()
	}
	var a Address
	copy(a.Hash[:], p)
	switch {
	case v == n.PubKey:
	case !n.NoScript && (v == n.Script || (n.ScriptAlt != 0 && v == n.ScriptAlt)):
		a.Script = true
	default:
		return Address{}, n.wrong()
	}
	return a, nil
}

// DecodePKH parses a plain key address (as swap codes must carry).
func (n *Net) DecodePKH(s string) (Address, error) {
	a, err := n.Decode(s)
	if err != nil {
		return a, err
	}
	if !a.IsPKH() {
		return Address{}, errors.New("a swap needs a plain key address (" + n.Chain.Ticker + " addresses made by a Vyrion wallet)")
	}
	return a, nil
}

// PKHAddress is the P2PKH address of a 20-byte key hash.
func (n *Net) PKHAddress(pkh [20]byte) string { return n.Encode(Address{Hash: pkh}) }

// ScriptAddress is the P2SH address of a redeem script.
func (n *Net) ScriptAddress(redeem []byte) string {
	return n.Encode(Address{Hash: Hash160(redeem), Script: true})
}
