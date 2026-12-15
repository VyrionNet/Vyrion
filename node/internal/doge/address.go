// Package doge is a small Dogecoin layer for Vyrion atomic swaps: keys
// derived from the Vyrion wallet seed, legacy (non-SegWit) transactions,
// P2PKH and P2SH hash time-locked contracts, a script verifier used to check
// every transaction before it is broadcast, and clients for public
// Dogecoin data services. It never runs a Dogecoin node.
package doge

import (
	"bytes"
	"errors"
	"math/big"
)

// Net is a Dogecoin network's address prefixes (Dogecoin Core chainparams.cpp).
type Net struct {
	Name   string
	PubKey byte // P2PKH address version
	Script byte // P2SH address version
}

var (
	Mainnet = &Net{Name: "main", PubKey: 30, Script: 22}   // D..., 9.../A...
	Testnet = &Net{Name: "test", PubKey: 113, Script: 196} // n..., 2...
)

// Coin is 1 DOGE in koinu.
const Coin = 100_000_000

const b58 = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

func base58Encode(b []byte) string {
	x := new(big.Int).SetBytes(b)
	r := new(big.Int)
	base := big.NewInt(58)
	var out []byte
	for x.Sign() > 0 {
		x.DivMod(x, base, r)
		out = append(out, b58[r.Int64()])
	}
	for _, c := range b {
		if c != 0 {
			break
		}
		out = append(out, '1')
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return string(out)
}

func base58Decode(s string) ([]byte, error) {
	x := new(big.Int)
	base := big.NewInt(58)
	for _, c := range []byte(s) {
		i := bytes.IndexByte([]byte(b58), c)
		if i < 0 {
			return nil, errors.New("invalid base58 character")
		}
		x.Mul(x, base)
		x.Add(x, big.NewInt(int64(i)))
	}
	out := x.Bytes()
	for _, c := range []byte(s) {
		if c != '1' {
			break
		}
		out = append([]byte{0}, out...)
	}
	return out, nil
}

func checkEncode(version byte, payload []byte) string {
	b := append([]byte{version}, payload...)
	sum := DoubleSHA256(b)
	return base58Encode(append(b, sum[:4]...))
}

func checkDecode(s string) (byte, []byte, error) {
	b, err := base58Decode(s)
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

// Address is a decoded Dogecoin address: a 20-byte hash and whether it is
// P2SH (a script) or P2PKH (a key).
type Address struct {
	Hash   [20]byte
	Script bool
}

func (n *Net) Encode(a Address) string {
	v := n.PubKey
	if a.Script {
		v = n.Script
	}
	return checkEncode(v, a.Hash[:])
}

// Decode parses a Dogecoin address of this network.
func (n *Net) Decode(s string) (Address, error) {
	v, p, err := checkDecode(s)
	if err != nil {
		return Address{}, err
	}
	if len(p) != 20 {
		return Address{}, errors.New("not a Dogecoin address")
	}
	var a Address
	copy(a.Hash[:], p)
	switch v {
	case n.PubKey:
	case n.Script:
		a.Script = true
	default:
		if n == Mainnet {
			return Address{}, errors.New("not a Dogecoin mainnet address (they start with D, A or 9)")
		}
		return Address{}, errors.New("not a Dogecoin " + n.Name + "net address")
	}
	return a, nil
}

// PKHAddress is the P2PKH address of a 20-byte key hash.
func (n *Net) PKHAddress(pkh [20]byte) string { return n.Encode(Address{Hash: pkh}) }

// ScriptAddress is the P2SH address of a redeem script.
func (n *Net) ScriptAddress(redeem []byte) string {
	return n.Encode(Address{Hash: Hash160(redeem), Script: true})
}
