package doge

import (
	"errors"
	"fmt"
	"sort"
)

// Policy (Dogecoin Core 1.14.6+): the recommended fee is 0.01 DOGE/kB and
// the dust limit 0.01 DOGE, but nodes 1.14.2-1.14.4 reject outputs under
// 1 DOGE, so outputs here are always at least 1 DOGE. The fee rate is set
// well above the minimum so swap transactions confirm promptly.
const (
	MinOutput = 1 * Coin
	FeePerKB  = 1 * Coin // koinu per 1000 bytes (≈0.2-0.4 DOGE per swap transaction)
)

// FeeFor is the fee for a transaction of size bytes.
func FeeFor(size int) int64 { return (int64(size)*FeePerKB + 999) / 1000 }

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
	if amount < MinOutput {
		return nil, 0, fmt.Errorf("the smallest Dogecoin payment here is %d DOGE", MinOutput/Coin)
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
		return nil, 0, fmt.Errorf("not enough DOGE: %s available, %s needed (including about %s network fee)",
			Format(total), Format(amount+feeNoChange), Format(feeNoChange))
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
	for i := range tx.In {
		d := tx.SigHash(i, own, SigHashAll)
		sig := append(k.Sign(d), SigHashAll)
		tx.In[i].Script = pushData(pushData(nil, sig), k.PubKey())
	}
	for i := range tx.In {
		if err := VerifyInput(tx, i, own); err != nil {
			return nil, 0, fmt.Errorf("internal check of the payment failed: %w", err)
		}
	}
	return tx, fee, nil
}

// BuildHTLCSpend spends an HTLC output (value at prev) to toPKH: a claim
// with the secret when claim is true, otherwise a refund (nLockTime set to
// the contract's lock time). The fee comes out of the output.
func BuildHTLCSpend(k Key, h HTLC, prev OutPoint, value int64, toPKH [20]byte, claim bool, secret [32]byte) (*Tx, int64, error) {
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
	d := tx.SigHash(0, redeem, SigHashAll)
	sig := append(k.Sign(d), SigHashAll)
	if claim {
		tx.In[0].Script = ClaimScriptSig(sig, k.PubKey(), secret, redeem)
	} else {
		tx.In[0].Script = RefundScriptSig(sig, k.PubKey(), redeem)
	}
	if err := VerifyInput(tx, 0, P2SHScript(redeem)); err != nil {
		return nil, 0, fmt.Errorf("internal check of the contract spend failed: %w", err)
	}
	return tx, fee, nil
}

// Format shows koinu as DOGE with up to 8 decimals.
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

// ParseAmount reads a DOGE amount like "12.5".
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
