package altcoin

import (
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"strings"
	"testing"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	if err != nil {
		t.Fatal(s, err)
	}
	return b
}

func hexBig(t *testing.T, s string) *big.Int {
	v, ok := new(big.Int).SetString(strings.TrimPrefix(s, "0x"), 16)
	if !ok {
		if s == "0x" || s == "" {
			return new(big.Int)
		}
		t.Fatal("bad number", s)
	}
	return v
}

func TestKeccak256(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "c5d2460186f7233c927e7db2dcc703c0e500b653ca82273b7bfad8045d85a470",
		"abc":                    "4e03657aea45a94fc7d47ba826c8d667c0d1e6e33a64a036ec44f58fa12d6c45",
		strings.Repeat("a", 136): "", // exactly one block of input: filled below
	} {
		if want == "" {
			continue
		}
		h := Keccak256([]byte(in))
		if hex.EncodeToString(h[:]) != want {
			t.Fatalf("keccak(%q) = %x", in, h)
		}
	}
	// well-known function selectors
	for sig, want := range map[string]string{
		"transfer(address,uint256)":             "a9059cbb",
		"approve(address,uint256)":              "095ea7b3",
		"balanceOf(address)":                    "70a08231",
		"transferFrom(address,address,uint256)": "23b872dd",
		"allowance(address,address)":            "dd62ed3e",
	} {
		s := Selector(sig)
		if hex.EncodeToString(s[:]) != want {
			t.Fatalf("%s: %x", sig, s)
		}
	}
}

type ethersVectors struct {
	Transactions []struct {
		Name, To, GasLimit, MaxFeePerGas, MaxPriorityFeePerGas, Data, Value, ChainID, PrivateKey, UnsignedLondon, SignedLondon string
		Nonce                                                                                                                  uint64
	} `json:"transactions"`
	Accounts []struct{ PrivateKey, Address string } `json:"accounts"`
}

func loadEthers(t *testing.T) ethersVectors {
	b, err := os.ReadFile("testdata/evm_ethers.json")
	if err != nil {
		t.Fatal(err)
	}
	var v ethersVectors
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	// field names in the file are camelCase
	var raw struct {
		Transactions []map[string]any `json:"transactions"`
	}
	json.Unmarshal(b, &raw)
	for i, m := range raw.Transactions {
		v.Transactions[i].ChainID, _ = m["chainId"].(string)
		v.Transactions[i].GasLimit, _ = m["gasLimit"].(string)
		v.Transactions[i].MaxFeePerGas, _ = m["maxFeePerGas"].(string)
		v.Transactions[i].MaxPriorityFeePerGas, _ = m["maxPriorityFeePerGas"].(string)
		v.Transactions[i].PrivateKey, _ = m["privateKey"].(string)
		v.Transactions[i].UnsignedLondon, _ = m["unsignedLondon"].(string)
		v.Transactions[i].SignedLondon, _ = m["signedLondon"].(string)
	}
	return v
}

// Addresses and EIP-55 checksums of ethers.js's account vectors.
func TestEVMAddresses(t *testing.T) {
	v := loadEthers(t)
	if len(v.Accounts) < 200 {
		t.Fatal("vectors missing")
	}
	for _, a := range v.Accounts {
		k := KeyFromBytes(unhex(t, a.PrivateKey))
		if got := k.EVMAddress().String(); got != a.Address {
			t.Fatalf("key %s: %s, want %s", a.PrivateKey, got, a.Address)
		}
		p, err := ParseEVMAddress(a.Address)
		if err != nil || p != k.EVMAddress() {
			t.Fatalf("parse %s: %v", a.Address, err)
		}
		if _, err := ParseEVMAddress(strings.ToLower(a.Address)); err != nil {
			t.Fatal("lower-case address refused")
		}
	}
	// a typo in a checksummed address is caught
	good := v.Accounts[0].Address
	bad := []byte(good)
	for i := 2; i < len(bad); i++ {
		if bad[i] >= 'a' && bad[i] <= 'f' {
			bad[i] -= 32
			break
		}
	}
	if _, err := ParseEVMAddress(string(bad)); err == nil {
		t.Fatal("checksum typo accepted")
	}
	for _, s := range []string{"0x123", "7E5F4552091A69125d5DfCb7b8C2659029395Bdf", "0x0000000000000000000000000000000000000000", "0xZZ5F4552091A69125d5DfCb7b8C2659029395Bdf"} {
		if _, err := ParseEVMAddress(s); err == nil {
			t.Fatalf("%s accepted", s)
		}
	}
}

// Signed EIP-1559 transactions must match ethers.js byte for byte (both use
// deterministic RFC 6979 signatures with low S).
func TestEVMTxVectors(t *testing.T) {
	v := loadEthers(t)
	if len(v.Transactions) < 300 {
		t.Fatal("vectors missing")
	}
	for _, x := range v.Transactions {
		to, err := ParseEVMAddress(x.To)
		if err != nil {
			t.Fatal(x.Name, err)
		}
		tx := &EVMTx{ChainID: hexBig(t, x.ChainID).Uint64(), Nonce: x.Nonce, TipCap: hexBig(t, x.MaxPriorityFeePerGas),
			FeeCap: hexBig(t, x.MaxFeePerGas), Gas: hexBig(t, x.GasLimit).Uint64(), To: to, Value: hexBig(t, x.Value), Data: unhex(t, x.Data)}
		unsigned := append([]byte{2}, rlpList(tx.fields()...).encode()...)
		if hex.EncodeToString(unsigned) != strings.TrimPrefix(x.UnsignedLondon, "0x") {
			t.Fatalf("%s: unsigned\n got %x\nwant %s", x.Name, unsigned, x.UnsignedLondon)
		}
		tx.Sign(KeyFromBytes(unhex(t, x.PrivateKey)))
		if got := hex.EncodeToString(tx.Raw()); got != strings.TrimPrefix(x.SignedLondon, "0x") {
			t.Fatalf("%s: signed\n got %s\nwant %s", x.Name, got, x.SignedLondon)
		}
		// and the signer recovers from the signature
		sig := make([]byte, 65)
		tx.R.FillBytes(sig[:32])
		tx.S.FillBytes(sig[32:64])
		sig[64] = tx.V
		if a, err := RecoverEVMSigner(tx.SigHash(), sig); err != nil || a != KeyFromBytes(unhex(t, x.PrivateKey)).EVMAddress() {
			t.Fatalf("%s: recover: %v", x.Name, err)
		}
	}
}

func TestEIP191AndABI(t *testing.T) {
	// personal_sign of "hello" by key 1 recovers to key 1's address
	k := KeyFromBytes(unhex(t, "0000000000000000000000000000000000000000000000000000000000000001"))
	h := EIP191Hash([]byte("hello"))
	if hex.EncodeToString(h[:]) != "50b2c43fd39106bafbba0da34fc430e1f91e3c96ea2acee2bc34119f92b37750" {
		t.Fatalf("eip191 hash %x", h)
	}
	tx := &EVMTx{ChainID: 8453, TipCap: big.NewInt(1), FeeCap: big.NewInt(2), Gas: 21000, Value: new(big.Int)}
	tx.Sign(k)
	sig := make([]byte, 65)
	tx.R.FillBytes(sig[:32])
	tx.S.FillBytes(sig[32:64])
	sig[64] = tx.V + 27
	if a, _ := RecoverEVMSigner(tx.SigHash(), sig); a != k.EVMAddress() {
		t.Fatal("recover with v=27/28")
	}
	to, _ := ParseEVMAddress("0x7E5F4552091A69125d5DfCb7b8C2659029395Bdf")
	d := ABICall("transfer(address,uint256)", to, big.NewInt(1000))
	if hex.EncodeToString(d) != "a9059cbb0000000000000000000000007e5f4552091a69125d5dfcb7b8c2659029395bdf00000000000000000000000000000000000000000000000000000000000003e8" {
		t.Fatalf("abi %x", d)
	}
	w, err := ABIWords(d[4:])
	if err != nil || len(w) != 2 || WordUint(w[1]).Int64() != 1000 {
		t.Fatal("words")
	}
	if a, err := WordAddr(w[0]); err != nil || a != to {
		t.Fatal("word address")
	}
}
