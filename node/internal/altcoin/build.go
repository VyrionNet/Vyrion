package altcoin

import (
	"errors"
	"fmt"
	"sort"
)

// Fee rates and smallest outputs are per chain (chain.go). Dogecoin's, kept
// from 0.22.1: 1 DOGE/kB and outputs of at least 1 DOGE.
const (
	MinOutput = 1 * Coin // Dogecoin
	FeePerKB  = 1 * Coin // Dogecoin
)

// FeeFor is the fee for a transaction of size bytes on chain c.
func (c *Chain) FeeFor(size int) int64 { return (int64(size)*c.FeePerKB + 999) / 1000 }

// FeeFor is Dogecoin's fee for size bytes.
func FeeFor(size int) int64 { return DOGE.FeeFor(size) }

// UTXO is a spendable output of an address.
type UTXO struct {
	TxID          string
	Vout          uint32
	Value         int64
	Confirmations int
}

// estimated sizes (bytes) of signed P2PKH inputs and outputs
const (
	p2pkhIn  = 148
	p2pkhOut = 34
	p2shOut  = 32
	txBase   = 10
)

// BuildPayment spends the key's UTXOs to pay amount to `to`, with change back
// to the key's own address. Confirmed coins are used first; unconfirmed only
// if allowed. Returns the signed transaction and its fee.
func BuildPayment(k Key, utxos []UTXO, to Address, amount int64, allowUnconfirmed bool) (*Tx, int64, error) {
	return DOGE.BuildPayment(k, utxos, to, amount, allowUnconfirmed)
}

// BuildPayment on chain c.
func (c *Chain) BuildPayment(k Key, utxos []UTXO, to Address, amount int64, allowUnconfirmed bool) (*Tx, int64, error) {
	FeeFor, MinOutput := c.FeeFor, c.MinOutput
	if amount < MinOutput {
		return nil, 0, fmt.Errorf("the smallest %s payment here is %s %s", c.Name, Format(MinOutput), c.Ticker)
	}
	var cands []UTXO
	for _, u := range utxos {
		if u.Confirmations > 0 || allowUnconfirmed {
			cands = append(cands, u)
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if (cands[i].Confirmations > 0) != (cands[j].Confirmations > 0) {
			return cands[i].Confirmations > 0
		}
		return cands[i].Value > cands[j].Value
	})
	outSize := p2pkhOut
	if to.Script {
		outSize = p2shOut
	}
	if to.Witness {
		outSize = 8 + 1 + 1 + len(to.Program)
	}
	var sel []UTXO
	var total int64
	for _, u := range cands {
		sel = append(sel, u)
		total += u.Value
		fee := FeeFor(txBase + len(sel)*p2pkhIn + outSize + p2pkhOut)
		if total >= amount+fee {
			break
		}
		if len(sel) >= 200 {
			break
		}
	}
	feeNoChange := FeeFor(txBase + len(sel)*p2pkhIn + outSize)
	if total < amount+feeNoChange {
		return nil, 0, fmt.Errorf("not enough %s: %s available, %s needed (including about %s network fee)",
			c.Ticker, Format(total), Format(amount+feeNoChange), Format(feeNoChange))
	}
	tx := &Tx{Version: 1}
	for _, u := range sel {
		h, err := IDToHash(u.TxID)
		if err != nil {
			return nil, 0, err
		}
		tx.In = append(tx.In, TxIn{Prev: OutPoint{Hash: h, Index: u.Vout}, Sequence: SequenceFinal})
	}
	tx.Out = append(tx.Out, TxOut{Value: amount, Script: AddressScript(to)})
	fee := FeeFor(txBase + len(sel)*p2pkhIn + outSize + p2pkhOut)
	if change := total - amount - fee; change >= MinOutput {
		tx.Out = append(tx.Out, TxOut{Value: change, Script: P2PKHScript(k.PKH())})
	} else {
		fee = total - amount // small change goes to the fee
	}
	own := P2PKHScript(k.PKH())
	ht := c.SigHashType()
	for i := range tx.In {
		d := c.sigHashFor(tx, i, own, sel[i].Value, ht)
		sig := append(k.Sign(d), byte(ht))
		tx.In[i].Script = pushData(pushData(nil, sig), k.PubKey())
	}
	for i := range tx.In {
		if err := c.VerifyInput(tx, i, own, sel[i].Value); err != nil {
			return nil, 0, fmt.Errorf("internal check of the payment failed: %w", err)
		}
	}
	return tx, fee, nil
}

// BuildHTLCSpend spends an HTLC output (value at prev) to toPKH: a claim
// with the secret when claim is true, otherwise a refund (nLockTime set to
// the contract's lock time). The fee comes out of the output.
func BuildHTLCSpend(k Key, h HTLC, prev OutPoint, value int64, toPKH [20]byte, claim bool, secret [32]byte) (*Tx, int64, error) {
	return DOGE.BuildHTLCSpend(k, h, prev, value, toPKH, claim, secret)
}

// BuildHTLCSpend on chain c.
func (c *Chain) BuildHTLCSpend(k Key, h HTLC, prev OutPoint, value int64, toPKH [20]byte, claim bool, secret [32]byte) (*Tx, int64, error) {
	FeeFor, MinOutput := c.FeeFor, c.MinOutput
	redeem := h.Script()
	tx := &Tx{Version: 1}
	in := TxIn{Prev: prev, Sequence: SequenceFinal}
	if !claim {
		tx.LockTime = h.LockTime
		in.Sequence = SequenceLocked
	}
	tx.In = []TxIn{in}
	// size: base + input (sig 73 + pub 34 + [secret 33] + flag 1 + redeem push ~110) + 1 output
	size := txBase + 41 + 73 + 34 + 1 + 2 + len(redeem) + p2pkhOut
	if claim {
		size += 33
	}
	fee := FeeFor(size)
	if value-fee < MinOutput {
		return nil, 0, errors.New("the contract holds too little to pay its network fee")
	}
	tx.Out = []TxOut{{Value: value - fee, Script: P2PKHScript(toPKH)}}
	ht := c.SigHashType()
	d := c.sigHashFor(tx, 0, redeem, value, ht)
	sig := append(k.Sign(d), byte(ht))
	if claim {
		tx.In[0].Script = ClaimScriptSig(sig, k.PubKey(), secret, redeem)
	} else {
		tx.In[0].Script = RefundScriptSig(sig, k.PubKey(), redeem)
	}
	if err := c.VerifyInput(tx, 0, P2SHScript(redeem), value); err != nil {
		return nil, 0, fmt.Errorf("internal check of the contract spend failed: %w", err)
	}
	return tx, fee, nil
}

// Format shows base units as whole coins with up to 8 decimals.
func Format(v int64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	s := fmt.Sprintf("%d.%08d", v/Coin, v%Coin)
	for len(s) > 0 && s[len(s)-1] == '0' {
		s = s[:len(s)-1]
	}
	if s[len(s)-1] == '.' {
		s = s[:len(s)-1]
	}
	if neg {
		s = "-" + s
	}
	return s
}

// ParseAmount reads an amount like "12.5" (8 decimals at most).
func ParseAmount(s string) (int64, error) {
	var whole, frac int64
	var fdigits int
	dot := false
	if s == "" {
		return 0, errors.New("empty amount")
	}
	for _, c := range s {
		switch {
		case c == '.' && !dot:
			dot = true
		case c >= '0' && c <= '9':
			if dot {
				if fdigits == 8 {
					return 0, errors.New("at most 8 decimals")
				}
				frac = frac*10 + int64(c-'0')
				fdigits++
			} else {
				whole = whole*10 + int64(c-'0')
				if whole > 1e11 {
					return 0, errors.New("amount too large")
				}
			}
		default:
			return 0, errors.New("not an amount")
		}
	}
	for ; fdigits < 8; fdigits++ {
		frac *= 10
	}
	return whole*Coin + frac, nil
}
