package altcoin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// HASH160 of the compressed public key of private key 1; the expected
// addresses were made with an independent encoder and match the well-known
// ones (Bitcoin 1BgGZ9tc..., Litecoin LVuDpNCS..., Dash XmN7PQYW...).
func TestChainAddresses(t *testing.T) {
	k := KeyFromBytes(append(make([]byte, 31), 1))
	pkh := k.PKH()
	if hex.EncodeToString(pkh[:]) != "751e76e8199196d454941c45d1b3a323f1433bd6" {
		t.Fatal("key 1 hash")
	}
	for _, c := range []struct {
		n          *Net
		pkh, p2sh  string
		alt        string // older P2SH form, if any
		chain      *Chain
		firstChars string
	}{
		{DOGE.Main, "DFpN6QqFfUm3gKNaxN6tNcab1FArL9cZLE", "A37YDYSwz3438rFtm1SLVcQHyD7JeueC9H", "", DOGE, "D"},
		{LTC.Main, "LVuDpNCSSj6pQ7t9Pv6d6sUkLKoqDEVUnJ", "MJaRnao1s62a2zAKSkmG582KbLKianqb7v", "3CNHUhP3uyB9EUtRLsmvFUmvGdjGdkTxJw", LTC, "L"},
		{LTC.Test, "mrCDrCybB6J1vRfbwM5hemdJz73FwDBC8r", "QXHFfTBKYXjaaTH1e7Rox8CcdNPGHVhM59", "", LTC, "m"},
		{DASH.Main, "XmN7PQYWKn5MJFna5fRYgP6mxT2F7xpekE", "7d5vJtfDixGnEFRNcVSRarmaCBZeScHACn", "", DASH, "X"},
		{DASH.Test, "yWziQMcwmKjRdzi7eWjwiQX8EjWcd6dSg6", "8q6jGDZ5rVfQgYqdgkSP3Eaw5hLUXD8Nyi", "", DASH, "y"},
	} {
		if c.n.Chain != c.chain {
			t.Fatalf("%s: wrong chain", c.pkh)
		}
		if got := c.n.PKHAddress(pkh); got != c.pkh {
			t.Errorf("%s %s P2PKH: %s, want %s", c.chain.Ticker, c.n.Name, got, c.pkh)
		}
		if got := c.n.Encode(Address{Hash: pkh, Script: true}); got != c.p2sh {
			t.Errorf("%s %s P2SH: %s, want %s", c.chain.Ticker, c.n.Name, got, c.p2sh)
		}
		a, err := c.n.DecodePKH(c.pkh)
		if err != nil || a.Hash != pkh {
			t.Errorf("%s decode: %v", c.pkh, err)
		}
		if _, err := c.n.DecodePKH(c.p2sh); err == nil {
			t.Errorf("%s: a script address passed as a key address", c.p2sh)
		}
		if a, err := c.n.Decode(c.p2sh); err != nil || !a.Script || a.Hash != pkh {
			t.Errorf("%s decode P2SH: %v", c.p2sh, err)
		}
		if c.alt != "" {
			if a, err := c.n.Decode(c.alt); err != nil || !a.Script || a.Hash != pkh {
				t.Errorf("%s decode old P2SH: %v", c.alt, err)
			}
		}
	}
	// addresses of other coins and networks are refused, with a useful message
	for _, c := range []struct {
		n    *Net
		addr string
		msg  string
	}{
		{LTC.Main, "DFpN6QqFfUm3gKNaxN6tNcab1FArL9cZLE", "not a Litecoin address (they start with L, M, 3 or ltc1)"},
		{DOGE.Main, "LVuDpNCSSj6pQ7t9Pv6d6sUkLKoqDEVUnJ", "not a Dogecoin address"},
		{DASH.Main, "LVuDpNCSSj6pQ7t9Pv6d6sUkLKoqDEVUnJ", "not a Dash address"},
		{DASH.Main, "yWziQMcwmKjRdzi7eWjwiQX8EjWcd6dSg6", "not a Dash address"},
		{LTC.Main, "1BgGZ9tcN4rm9KBzDn7KprQz87SZ26SAMH", "not a Litecoin address"},
		{LTC.Main, "LVuDpNCSSj6pQ7t9Pv6d6sUkLKoqDEVUnK", "checksum"},
		{LTC.Main, "ltcmweb1qqv6sd5dkm8k5ypg9fv4m38dfr5j0xk8wqj4l2dkg0y5v4pzc6mq7xmx2lqmw3rmx0arcmnjmaycw3r2gvnpemd5w6ufgf8wuyhx9xsmxu5v0uchux4", "MWEB"},
		{DOGE.Main, "", "not a Dogecoin address"},
	} {
		if _, err := c.n.Decode(c.addr); err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%q on %s: %v (want %q)", c.addr, c.n.Chain.Ticker, err, c.msg)
		}
	}
}

// BIP 173 / BIP 350 test vectors (decoded with their own prefix).
func TestBech32Vectors(t *testing.T) {
	valid := []struct{ addr, hrp, script string }{
		{"BC1QW508D6QEJXTDG4Y5R3ZARVARY0C5XW7KV8F3T4", "bc", "0014751e76e8199196d454941c45d1b3a323f1433bd6"},
		{"tb1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3q0sl5k7", "tb", "00201863143c14c5166804bd19203356da136c985678cd4d27a1b8c6329604903262"},
		{"bc1pw508d6qejxtdg4y5r3zarvary0c5xw7kw508d6qejxtdg4y5r3zarvary0c5xw7kt5nd6y", "bc", "5128751e76e8199196d454941c45d1b3a323f1433bd6751e76e8199196d454941c45d1b3a323f1433bd6"},
		{"BC1SW50QGDZ25J", "bc", "6002751e"},
		{"bc1zw508d6qejxtdg4y5r3zarvaryvaxxpcs", "bc", "5210751e76e8199196d454941c45d1b3a323"},
		{"bc1p0xlxvlhemja6c4dqv22uapctqupfhlxm9h8z3k2e72q4k9hcz7vqzk5jj0", "bc", "512079be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798"},
	}
	for _, v := range valid {
		ver, prog, err := decodeSegwit(v.hrp, v.addr)
		if err != nil {
			t.Fatalf("%s: %v", v.addr, err)
		}
		n := &Net{HRP: v.hrp}
		a := Address{Witness: true, WitVer: ver, Program: prog}
		if got := hex.EncodeToString(AddressScript(a)); got != v.script {
			t.Errorf("%s: script %s, want %s", v.addr, got, v.script)
		}
		if got := n.Encode(a); got != strings.ToLower(v.addr) {
			t.Errorf("%s: re-encoded as %s", v.addr, got)
		}
	}
	invalid := []struct{ addr, hrp string }{
		{"bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t5", "bc"},                     // bad checksum
		{"bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kemeawh", "bc"},                     // v0 with bech32m checksum
		{"bc1p0xlxvlhemja6c4dqv22uapctqupfhlxm9h8z3k2e72q4k9hcz7vqh2y7hd", "bc"}, // v1 with bech32 checksum
		{"BC13W508D6QEJXTDG4Y5R3ZARVARY0C5XW7KN40WF2", "bc"},                     // invalid program length
		{"bc1rw5uspcuh", "bc"},                                                   // program too short
		{"BC1QR508D6QEJXTDG4Y5R3ZARVARYV98GJ9P", "bc"},                           // invalid v0 length
		{"tb1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3q0sL5k7", "tb"}, // mixed case
		{"bc1zw508d6qejxtdg4y5r3zarvaryvqyzf3du", "bc"},                          // bad padding
		{"tb1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3pjxtptv", "tb"}, // non-zero padding
		{"bc1gmk9yu", "bc"}, // empty data
		{"BC1QW508D6QEJXTDG4Y5R3ZARVARY0C5XW7KV8F3T4", "tb"}, // wrong network
	}
	for _, v := range invalid {
		if _, _, err := decodeSegwit(v.hrp, v.addr); err == nil {
			t.Errorf("%s accepted", v.addr)
		}
	}
	// a Litecoin ltc1 address round-trips and gets the right output script
	prog, _ := hex.DecodeString("751e76e8199196d454941c45d1b3a323f1433bd6")
	la := LTC.Main.Encode(Address{Witness: true, Program: prog})
	if !strings.HasPrefix(la, "ltc1q") {
		t.Fatalf("ltc address %s", la)
	}
	a, err := LTC.Main.Decode(la)
	if err != nil || !a.Witness || hex.EncodeToString(AddressScript(a)) != "0014751e76e8199196d454941c45d1b3a323f1433bd6" {
		t.Fatalf("ltc1 decode: %v %+v", err, a)
	}
	if _, err := DOGE.Main.Decode(la); err == nil {
		t.Fatal("Dogecoin accepted an ltc1 address")
	}
}

// The coins' keys come from separate tags; Dogecoin's must stay as in 0.22.1.
func TestChainKeys(t *testing.T) {
	seed := bytes.Repeat([]byte{7}, 32)
	k0, _ := KeyFromSeed(seed, 0)
	kd, _ := KeyFromSeedTag(seed, DOGE.KeyTag, 0)
	kl, _ := KeyFromSeedTag(seed, LTC.KeyTag, 0)
	ks, _ := KeyFromSeedTag(seed, DASH.KeyTag, 0)
	if !bytes.Equal(k0.PubKey(), kd.PubKey()) {
		t.Fatal("Dogecoin key changed")
	}
	if bytes.Equal(kd.PubKey(), kl.PubKey()) || bytes.Equal(kl.PubKey(), ks.PubKey()) || bytes.Equal(kd.PubKey(), ks.PubKey()) {
		t.Fatal("coins share a key")
	}
	for _, c := range Chains {
		if ChainByTicker(strings.ToLower(c.Ticker)) != c || ChainByTicker(c.Name) != c {
			t.Errorf("%s lookup", c.Ticker)
		}
		if c.MinSwap < 5*c.MinOutput || (c.FeeReserve <= 0 && !c.Token(true)) || len(c.ConfSteps) == 0 { // USDC fees are paid in ETH
			t.Errorf("%s limits", c.Ticker)
		}
	}
	if ChainByTicker("") != DOGE || ChainByTicker("BTC") != nil {
		t.Fatal("lookup of empty / unknown")
	}
	if Mainnet != DOGE.Main || Testnet != DOGE.Test {
		t.Fatal("Mainnet/Testnet must stay Dogecoin")
	}
}

// Every SegWit transaction in Bitcoin Core's tx_valid.json parses, keeps its
// witness, and serializes back to the same bytes; its txid is that of the
// serialization without witness.
func TestParseSegWit(t *testing.T) {
	b, err := os.ReadFile("testdata/tx_valid.json")
	if err != nil {
		t.Fatal(err)
	}
	var vec []json.RawMessage
	if err := json.Unmarshal(b, &vec); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, raw := range vec {
		var row []any
		if json.Unmarshal(raw, &row) != nil || len(row) < 2 {
			continue
		}
		hx, ok := row[1].(string)
		if !ok || len(hx) < 12 || hx[8:12] != "0001" {
			continue
		}
		txb, _ := hex.DecodeString(hx)
		tx, err := ParseTx(txb)
		if err != nil {
			t.Fatalf("segwit tx %s…: %v", hx[:20], err)
		}
		if len(tx.Witness) != len(tx.In) {
			t.Fatal("witness count")
		}
		if !bytes.Equal(withWitness(tx), txb) {
			t.Fatalf("segwit tx %s… does not round-trip", hx[:20])
		}
		legacy, err := ParseTx(tx.Bytes())
		if err != nil || legacy.TxID() != tx.TxID() || legacy.Witness != nil {
			t.Fatalf("stripped form: %v", err)
		}
		n++
	}
	if n < 20 {
		t.Fatalf("only %d segwit vectors", n)
	}
	// MWEB and garbage
	if _, err := ParseTx([]byte{2, 0, 0, 0, 0, 8, 0}); err == nil || !strings.Contains(err.Error(), "MWEB") {
		t.Fatalf("MWEB: %v", err)
	}
	if _, err := ParseTx([]byte{1, 0, 0, 0, 0, 0}); err == nil {
		t.Fatal("empty transaction accepted")
	}
}

func withWitness(t *Tx) []byte {
	var w bytes.Buffer
	legacy := t.Bytes()
	w.Write(legacy[:4])
	w.Write([]byte{0, 1})
	// inputs and outputs as in the legacy form (between version and locktime)
	w.Write(legacy[4 : len(legacy)-4])
	for _, items := range t.Witness {
		writeVarInt(&w, uint64(len(items)))
		for _, it := range items {
			writeVarBytes(&w, it)
		}
	}
	w.Write(legacy[len(legacy)-4:])
	return w.Bytes()
}

// Payments and contract spends on Litecoin and Dash use their own fee rate
// and smallest output, pay ltc1 addresses, and verify.
func TestChainPayments(t *testing.T) {
	k := KeyFromBytes(bytes.Repeat([]byte{3}, 32))
	other := KeyFromBytes(bytes.Repeat([]byte{4}, 32))
	utxo := []UTXO{{TxID: strings.Repeat("11", 32), Vout: 0, Value: 2 * Coin, Confirmations: 3}}
	for _, c := range []*Chain{LTC, DASH} {
		to := Address{Hash: other.PKH()}
		tx, fee, err := c.BuildPayment(k, utxo, to, Coin/2, false)
		if err != nil {
			t.Fatalf("%s payment: %v", c.Ticker, err)
		}
		size := len(tx.Bytes())
		if fee < c.FeeFor(size) || fee > c.FeeFor(size+40) {
			t.Errorf("%s fee %d for %d bytes (rate %d/kB)", c.Ticker, fee, size, c.FeePerKB)
		}
		if len(tx.Out) != 2 || tx.Out[1].Value < c.MinOutput {
			t.Errorf("%s change", c.Ticker)
		}
		if _, _, err := c.BuildPayment(k, utxo, to, c.MinOutput-1, false); err == nil || !strings.Contains(err.Error(), c.Ticker) {
			t.Errorf("%s dust payment: %v", c.Ticker, err)
		}
		if _, _, err := c.BuildPayment(k, utxo, to, 3*Coin, false); err == nil || !strings.Contains(err.Error(), "not enough "+c.Ticker) {
			t.Errorf("%s overspend: %v", c.Ticker, err)
		}
		// contract: claim and refund verify
		var sec [32]byte
		sec[0] = 9
		h := HTLC{Hash: sha256.Sum256(sec[:]), ClaimPKH: other.PKH(), RefundPKH: k.PKH(), LockTime: 1_800_000_000}
		prev := OutPoint{Index: 0}
		if _, _, err := c.BuildHTLCSpend(other, h, prev, Coin, other.PKH(), true, sec); err != nil {
			t.Errorf("%s claim: %v", c.Ticker, err)
		}
		if _, _, err := c.BuildHTLCSpend(k, h, prev, Coin, k.PKH(), false, [32]byte{}); err != nil {
			t.Errorf("%s refund: %v", c.Ticker, err)
		}
	}
	prog, _ := hex.DecodeString("751e76e8199196d454941c45d1b3a323f1433bd6")
	tx, _, err := LTC.BuildPayment(k, utxo, Address{Witness: true, Program: prog}, Coin/2, false)
	if err != nil || hex.EncodeToString(tx.Out[0].Script) != "0014751e76e8199196d454941c45d1b3a323f1433bd6" {
		t.Fatalf("pay ltc1: %v", err)
	}
}
