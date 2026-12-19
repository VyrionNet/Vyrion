package altcoin

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

// Bitcoin Cash Node's sighash.json: for each vector the FORKID-enabled hash
// ("regular") and the legacy one. Amount 0, as BCHN evaluates them.
func TestBCHSigHashVectors(t *testing.T) {
	b, err := os.ReadFile("testdata/bch_sighash.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows [][]any
	if err := json.Unmarshal(b, &rows); err != nil {
		t.Fatal(err)
	}
	n, fork := 0, 0
	for _, r := range rows {
		if len(r) != 6 {
			continue
		}
		txb, _ := hex.DecodeString(r[0].(string))
		script, _ := hex.DecodeString(r[1].(string))
		idx := int(r[2].(float64))
		ht := uint32(int32(r[3].(float64)))
		tx, err := ParseTx(txb)
		if err != nil {
			t.Fatalf("vector %d: %v", n, err)
		}
		var reg [32]byte
		if ht&SigHashForkID != 0 {
			reg = tx.SigHashForkID(idx, script, 0, ht)
			fork++
		} else {
			reg = tx.SigHash(idx, script, ht)
		}
		if HashToID(reg) != r[4].(string) {
			t.Fatalf("vector %d (type %#x): forkid hash %s, want %s", n, ht, HashToID(reg), r[4])
		}
		if got := HashToID(tx.SigHash(idx, script, ht)); got != r[5].(string) {
			t.Fatalf("vector %d: legacy hash %s, want %s", n, got, r[5])
		}
		n++
	}
	if n < 900 || fork < 300 {
		t.Fatalf("only %d vectors (%d with the fork bit)", n, fork)
	}
}

// Bitcoin Cash Node cashaddrenc_tests.cpp vectors.
func TestCashAddrVectors(t *testing.T) {
	hashes := []string{"76a04053bda0a88bda5177b86a15c3b29f559873", "cb481232299cd5743151ac4b2d63ae198e7bb0a9", "011f28e473c95f4013d7d53ec5fbc3b42df8ed10"}
	keys := []string{"bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a", "bitcoincash:qr95sy3j9xwd2ap32xkykttr4cvcu7as4y0qverfuy", "bitcoincash:qqq3728yw0y47sqn6l2na30mcw6zm78dzqre909m2r"}
	scripts := []string{"bitcoincash:ppm2qsznhks23z7629mms6s4cwef74vcwvn0h829pq", "bitcoincash:pr95sy3j9xwd2ap32xkykttr4cvcu7as4yc93ky28e", "bitcoincash:pqq3728yw0y47sqn6l2na30mcw6zm78dzq5ucqzc37"}
	tokens := []string{"bitcoincash:zpm2qsznhks23z7629mms6s4cwef74vcwvrqekrq9w", "bitcoincash:zr95sy3j9xwd2ap32xkykttr4cvcu7as4yg2l8d0rh", "bitcoincash:zqq3728yw0y47sqn6l2na30mcw6zm78dzqynk3ta4s"}
	for i, hx := range hashes {
		h, _ := hex.DecodeString(hx)
		var a Address
		copy(a.Hash[:], h)
		if got := BCH.Main.Encode(a); got != keys[i] {
			t.Errorf("key %d: %s, want %s", i, got, keys[i])
		}
		a.Script = true
		if got := BCH.Main.Encode(a); got != scripts[i] {
			t.Errorf("script %d: %s, want %s", i, got, scripts[i])
		}
		for _, s := range []string{keys[i], strings.TrimPrefix(keys[i], "bitcoincash:"), strings.ToUpper(keys[i])} {
			d, err := BCH.Main.DecodePKH(s)
			if err != nil || !bytes.Equal(d.Hash[:], h) {
				t.Errorf("decode %s: %v", s, err)
			}
		}
		if d, err := BCH.Main.Decode(scripts[i]); err != nil || !d.Script || !bytes.Equal(d.Hash[:], h) {
			t.Errorf("decode %s: %v", scripts[i], err)
		}
		if d, err := BCH.Main.Decode(tokens[i]); err != nil || d.Script || !bytes.Equal(d.Hash[:], h) { // token-aware key address: same script
			t.Errorf("decode %s: %v", tokens[i], err)
		}
	}
	// test-vector section: 20 bytes, bchtest script
	h, _ := hex.DecodeString("F5BF48B397DAE70BE82B3CCA4793F8EB2B6CDAC9")
	var a Address
	copy(a.Hash[:], h)
	if got := BCH.Main.Encode(a); got != "bitcoincash:qr6m7j9njldwwzlg9v7v53unlr4jkmx6eylep8ekg2" {
		t.Errorf("vector: %s", got)
	}
	a.Script = true
	if got := BCH.Test.Encode(a); got != "bchtest:pr6m7j9njldwwzlg9v7v53unlr4jkmx6eyvwc0uz5t" {
		t.Errorf("bchtest vector: %s", got)
	}
	// legacy base58 still decodes (1BpEi6Df... is the first vector's key)
	if d, err := BCH.Main.Decode("1BpEi6DfDAUFd7GtittLSdBeYJvcoaVggu"); err != nil || hex.EncodeToString(d.Hash[:]) != hashes[0] {
		t.Errorf("legacy decode: %v", err)
	}
	for _, c := range []struct {
		n      *Net
		s, msg string
	}{
		{BCH.Main, "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6c", "checksum"},
		{BCH.Main, "bchtest:pr6m7j9njldwwzlg9v7v53unlr4jkmx6eyvwc0uz5t", "another network"},
		{BCH.Main, "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6A", "mixed"},
		{BCH.Test, "bitcoincash:qpm2qsznhks23z7629mms6s4cwef74vcwvy22gdx6a", "another network"},
		{BCH.Main, "DFpN6QqFfUm3gKNaxN6tNcab1FArL9cZLE", "not a Bitcoin Cash address"},
	} {
		if _, err := c.n.Decode(c.s); err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%s: %v (want %q)", c.s, err, c.msg)
		}
	}
	if _, err := BCH.Main.DecodePKH(scripts[0]); err == nil {
		t.Error("script address used as a key address")
	}
}

// Bitcoin Cash payments and contract spends sign with SIGHASH_ALL|FORKID
// over the amount; a legacy signature or a wrong amount does not verify.
func TestBCHSigning(t *testing.T) {
	k := KeyFromBytes(bytes.Repeat([]byte{5}, 32))
	other := KeyFromBytes(bytes.Repeat([]byte{6}, 32))
	utxo := []UTXO{{TxID: strings.Repeat("22", 32), Value: Coin, Confirmations: 6}}
	tx, _, err := BCH.BuildPayment(k, utxo, Address{Hash: other.PKH()}, Coin/4, false)
	if err != nil {
		t.Fatal(err)
	}
	sig := tx.In[0].Script[1 : 1+tx.In[0].Script[0]]
	if sig[len(sig)-1] != 0x41 {
		t.Fatalf("sighash type %#x", sig[len(sig)-1])
	}
	own := P2PKHScript(k.PKH())
	if err := BCH.VerifyInput(tx, 0, own, Coin+1); err == nil {
		t.Fatal("verified with the wrong amount")
	}
	if err := DOGE.VerifyInput(tx, 0, own, 0); err == nil {
		t.Fatal("a FORKID signature passed as legacy")
	}
	big := []UTXO{{TxID: strings.Repeat("22", 32), Value: 10 * Coin, Confirmations: 6}}
	dt, _, err := DOGE.BuildPayment(k, big, Address{Hash: other.PKH()}, 2*Coin, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := BCH.VerifyInput(dt, 0, own, 10*Coin); err == nil || !strings.Contains(err.Error(), "FORKID") {
		t.Fatalf("legacy signature on BCH: %v", err)
	}
	var sec [32]byte
	sec[3] = 7
	h := HTLC{Hash: sha256.Sum256(sec[:]), ClaimPKH: other.PKH(), RefundPKH: k.PKH(), LockTime: 1_800_000_000}
	cl, _, err := BCH.BuildHTLCSpend(other, h, OutPoint{}, Coin/2, other.PKH(), true, sec)
	if err != nil {
		t.Fatal(err)
	}
	if err := BCH.VerifyInput(cl, 0, P2SHScript(h.Script()), Coin/2-1); err == nil {
		t.Fatal("claim verified with the wrong amount")
	}
	if got, ok := FindSecret(cl.In[0].Script, h.Hash); !ok || got != sec {
		t.Fatal("secret not found in a BCH claim")
	}
	if _, _, err := BCH.BuildHTLCSpend(k, h, OutPoint{}, Coin/2, k.PKH(), false, [32]byte{}); err != nil {
		t.Fatalf("refund: %v", err)
	}
}

// ---- Electrum client against a local TLS server --------------------------------

type fakeElectrum struct {
	tip     int64
	unspent map[string][]map[string]any // scripthash -> listunspent
	history map[string][]map[string]any
	txs     map[string]string
	sent    []string
	calls   []string
}

func (f *fakeElectrum) serve(t *testing.T, ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer c.Close()
			r := bufio.NewReader(c)
			for {
				line, err := r.ReadBytes('\n')
				if err != nil {
					return
				}
				var q struct {
					ID     int    `json:"id"`
					Method string `json:"method"`
					Params []any  `json:"params"`
				}
				_ = json.Unmarshal(line, &q)
				f.calls = append(f.calls, q.Method)
				var res any
				var eobj any
				switch q.Method {
				case "server.version":
					res = []string{"Fulcrum 1.9", "1.4"}
				case "blockchain.headers.subscribe":
					res = map[string]any{"height": f.tip, "hex": "00"}
				case "blockchain.scripthash.listunspent":
					res = f.unspent[q.Params[0].(string)]
					if res == nil {
						res = []any{}
					}
				case "blockchain.scripthash.get_history":
					res = f.history[q.Params[0].(string)]
					if res == nil {
						res = []any{}
					}
				case "blockchain.transaction.get":
					if hx, ok := f.txs[q.Params[0].(string)]; ok {
						res = hx
					} else {
						eobj = map[string]any{"code": 2, "message": "No such mempool or blockchain transaction"}
					}
				case "blockchain.transaction.broadcast":
					hx := q.Params[0].(string)
					if strings.HasPrefix(hx, "00") {
						eobj = map[string]any{"code": 1, "message": "the transaction was rejected by network rules.\n\nmandatory-script-verify-flag-failed"}
					} else {
						f.sent = append(f.sent, hx)
						raw, _ := hex.DecodeString(hx)
						tx, _ := ParseTx(raw)
						res = tx.TxID()
					}
				}
				// a notification first, to check it is skipped
				c.Write([]byte(`{"jsonrpc":"2.0","method":"blockchain.headers.subscribe","params":[{"height":1}]}` + "\n"))
				out := map[string]any{"jsonrpc": "2.0", "id": q.ID}
				if eobj != nil {
					out["error"] = eobj
				} else {
					out["result"] = res
				}
				b, _ := json.Marshal(out)
				c.Write(append(b, '\n'))
			}
		}(c)
	}
}

func selfSigned(t *testing.T) (tls.Certificate, *x509.CertPool) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "electrum.test"},
		DNSNames: []string{"electrum.test"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pool
}

func TestElectrumClient(t *testing.T) {
	cert, pool := selfSigned(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	k := KeyFromBytes(bytes.Repeat([]byte{8}, 32))
	addr := BCH.Test.PKHAddress(k.PKH())
	sh := scriptHash(P2PKHScript(k.PKH()))
	// a funding transaction paying addr
	fund := &Tx{Version: 2, In: []TxIn{{Prev: OutPoint{Index: 1}, Sequence: SequenceFinal}}, Out: []TxOut{{Value: 5 * Coin, Script: P2PKHScript(k.PKH())}}}
	f := &fakeElectrum{tip: 800_000,
		unspent: map[string][]map[string]any{sh: {{"tx_hash": fund.TxID(), "tx_pos": 0, "height": 799_995, "value": 5 * Coin}, {"tx_hash": strings.Repeat("ab", 32), "tx_pos": 1, "height": 0, "value": 1000}}},
		history: map[string][]map[string]any{sh: {{"tx_hash": fund.TxID(), "height": 799_995}}},
		txs:     map[string]string{fund.TxID(): hex.EncodeToString(fund.Bytes())}}
	go f.serve(t, ln)
	dead, _ := net.Listen("tcp", "127.0.0.1:0") // accepts but never speaks TLS
	go func() {
		for {
			c, err := dead.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	defer dead.Close()
	e := &Electrum{Servers: []string{dead.Addr().String(), ln.Addr().String()}, Net: BCH.Test,
		TLS: &tls.Config{RootCAs: pool, ServerName: "electrum.test"}, Timeout: 3 * time.Second}

	if h, err := e.Height(); err != nil || h != 800_000 {
		t.Fatalf("height %d %v", h, err)
	}
	us, err := e.UTXOs(addr)
	if err != nil || len(us) != 2 || us[0].Confirmations != 6 || us[1].Confirmations != 0 || us[0].Value != 5*Coin {
		t.Fatalf("utxos %+v %v", us, err)
	}
	ids, err := e.AddressTxIDs(addr)
	if err != nil || len(ids) != 1 || ids[0] != fund.TxID() {
		t.Fatalf("history %v %v", ids, err)
	}
	raw, n, err := e.RawTx(fund.TxID())
	if err != nil || n != 6 || !bytes.Equal(raw, fund.Bytes()) {
		t.Fatalf("rawtx %d %v", n, err)
	}
	if _, _, err := e.RawTx(strings.Repeat("cd", 32)); !IsNotFound(err) {
		t.Fatalf("missing tx: %v", err)
	}
	// a real payment built from the UTXOs and broadcast
	tx, _, err := BCH.BuildPayment(k, us, Address{Hash: k.PKH()}, Coin, false)
	if err != nil {
		t.Fatal(err)
	}
	id, err := e.Broadcast(tx.Bytes())
	if err != nil || id != tx.TxID() || len(f.sent) != 1 {
		t.Fatalf("broadcast %s %v", id, err)
	}
	if _, err := e.Broadcast(make([]byte, 60)); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("refused broadcast: %v", err)
	}
	// a server whose certificate is not trusted is never used
	bad := &Electrum{Servers: []string{ln.Addr().String()}, Net: BCH.Test, Timeout: 3 * time.Second}
	if _, err := bad.Height(); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("untrusted certificate accepted: %v", err)
	}
	if _, err := e.UTXOs("DFpN6QqFfUm3gKNaxN6tNcab1FArL9cZLE"); err == nil {
		t.Fatal("Dogecoin address accepted")
	}
}

// Data from a server must never crash the node: zero outputs, lengths that
// run past the end (or would overflow an int), and random bytes all return
// an error.
func TestParseTxHostileInput(t *testing.T) {
	good := (&Tx{Version: 2, In: []TxIn{{Prev: OutPoint{Index: 1}, Sequence: SequenceFinal}}, Out: []TxOut{{Value: 5, Script: []byte{0x51}}}}).Bytes()
	if _, err := ParseTx(good); err != nil {
		t.Fatal(err)
	}
	noOut := (&Tx{Version: 2, In: []TxIn{{Prev: OutPoint{Index: 1}, Sequence: SequenceFinal}}}).Bytes()
	if _, err := ParseTx(noOut); err == nil || !strings.Contains(err.Error(), "without outputs") {
		t.Fatalf("zero outputs: %v", err)
	}
	// input script length 0xff + 0x7fffffffffffffff and 0xffffffffffffffff
	for _, l := range [][]byte{
		{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f},
		{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
		{0xfe, 0xff, 0xff, 0xff, 0x7f},
	} {
		b := append([]byte{2, 0, 0, 0, 1}, make([]byte, 36)...)
		b = append(b, l...)
		if _, err := ParseTx(b); err == nil {
			t.Fatalf("huge length %x accepted", l)
		}
		// the same as a witness item length
		w := append([]byte{2, 0, 0, 0, 0, 1, 1}, make([]byte, 36)...)
		w = append(w, 0, 0xff, 0xff, 0xff, 0xff, 1, 1, 0, 0, 0, 0, 0, 0, 0, 1, 0x51, 1)
		w = append(w, l...)
		if _, err := ParseTx(w); err == nil {
			t.Fatalf("huge witness length %x accepted", l)
		}
	}
	// every truncation and random corruption of a real transaction
	for i := 0; i < len(good); i++ {
		ParseTx(good[:i])
	}
	seed := uint32(1)
	for n := 0; n < 20000; n++ {
		b := append([]byte(nil), good...)
		for k := 0; k < 3; k++ {
			seed = seed*1664525 + 1013904223
			b[int(seed>>8)%len(b)] = byte(seed >> 24)
		}
		ParseTx(b) // must not panic
		r := make([]byte, int(seed%300))
		for i := range r {
			seed = seed*1664525 + 1013904223
			r[i] = byte(seed >> 24)
		}
		ParseTx(r)
	}
}
