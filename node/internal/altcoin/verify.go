package altcoin

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"
)

// VerifyInput runs input idx of tx against the output script it spends,
// with the standard rules relevant to the scripts this package makes:
// push-only scriptSig, P2SH, strict DER low-S signatures with SIGHASH_ALL,
// and OP_CHECKLOCKTIMEVERIFY (BIP65, active on Dogecoin since block
// 3,464,751). Unknown opcodes fail. Used to check every transaction before
// it is broadcast (and by the tests' simulated Dogecoin network).
func VerifyInput(tx *Tx, idx int, prevScript []byte) error {
	return DOGE.VerifyInput(tx, idx, prevScript, 0)
}

// vctx is what a signature check needs beyond the transaction: the chain's
// signing rules and the amount of the coin being spent (Bitcoin Cash signs it).
type vctx struct {
	c      *Chain
	amount int64
}

// VerifyInput on chain c; amount is the value of the coin input idx spends
// (needed for Bitcoin Cash signatures, ignored elsewhere).
func (c *Chain) VerifyInput(tx *Tx, idx int, prevScript []byte, amount int64) error {
	v := vctx{c, amount}
	if idx >= len(tx.In) {
		return errors.New("no such input")
	}
	sig := tx.In[idx].Script
	if !pushOnly(sig) {
		return errors.New("scriptSig is not push-only")
	}
	stack, err := v.run(tx, idx, sig, nil, nil)
	if err != nil {
		return fmt.Errorf("scriptSig: %w", err)
	}
	copyStack := append([][]byte(nil), stack...)
	stack, err = v.run(tx, idx, prevScript, stack, prevScript)
	if err != nil {
		return err
	}
	if len(stack) == 0 || !castBool(stack[len(stack)-1]) {
		return errors.New("script evaluated to false")
	}
	// P2SH: OP_HASH160 <20> OP_EQUAL
	if len(prevScript) == 23 && prevScript[0] == opHash160 && prevScript[1] == 20 && prevScript[22] == opEqual {
		if len(copyStack) == 0 {
			return errors.New("P2SH without redeem script")
		}
		redeem := copyStack[len(copyStack)-1]
		stack, err = v.run(tx, idx, redeem, copyStack[:len(copyStack)-1], redeem)
		if err != nil {
			return fmt.Errorf("redeem script: %w", err)
		}
		if len(stack) == 0 || !castBool(stack[len(stack)-1]) {
			return errors.New("redeem script evaluated to false")
		}
		if len(stack) != 1 {
			return errors.New("extra items left on the stack")
		}
	} else if len(stack) != 1 {
		return errors.New("extra items left on the stack")
	}
	return nil
}

func pushOnly(s []byte) bool {
	for i := 0; i < len(s); {
		op := s[i]
		n, hdr := pushLen(s, i)
		if n < 0 {
			return false
		}
		if op > 0x60 {
			return false
		}
		i += hdr + n
	}
	return true
}

func castBool(b []byte) bool {
	for i, c := range b {
		if c != 0 {
			return !(i == len(b)-1 && c == 0x80)
		}
	}
	return false
}

var halfOrder = new(big.Int).Rsh(new(big.Int).SetBytes([]byte{
	0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xfe,
	0xba, 0xae, 0xdc, 0xe6, 0xaf, 0x48, 0xa0, 0x3b, 0xbf, 0xd2, 0x5e, 0x8c, 0xd0, 0x36, 0x41, 0x41}), 1)

// lowS reports whether a DER signature's S is at most n/2 (standardness).
func lowS(der []byte) bool {
	if len(der) < 8 || der[0] != 0x30 {
		return false
	}
	rl := int(der[3])
	if 4+rl+2 > len(der) {
		return false
	}
	sl := int(der[4+rl+1])
	if 4+rl+2+sl > len(der) {
		return false
	}
	s := new(big.Int).SetBytes(der[4+rl+2 : 4+rl+2+sl])
	return s.Cmp(halfOrder) <= 0
}

func (v vctx) run(tx *Tx, idx int, script []byte, stack [][]byte, scriptCode []byte) ([][]byte, error) {
	var exec []bool // IF/ELSE branch states
	executing := func() bool {
		for _, e := range exec {
			if !e {
				return false
			}
		}
		return true
	}
	pop := func() ([]byte, error) {
		if len(stack) == 0 {
			return nil, errors.New("stack empty")
		}
		v := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		return v, nil
	}
	for i := 0; i < len(script); {
		op := script[i]
		n, hdr := pushLen(script, i)
		if n < 0 {
			return nil, errors.New("push past end of script")
		}
		data := script[i+hdr : i+hdr+n]
		i += hdr + n
		run := executing()
		if op <= opPushData4 {
			if run {
				// minimal pushes only
				if (n <= 75 && op != byte(n) && n > 0) || (op == opPushData1 && n <= 75) || (op == opPushData2 && n <= 0xff) {
					return nil, errors.New("non-minimal push")
				}
				if n == 1 && (data[0] >= 1 && data[0] <= 16 || data[0] == 0x81) {
					return nil, errors.New("non-minimal push of a small number")
				}
				stack = append(stack, append([]byte(nil), data...))
			}
			continue
		}
		switch op {
		case opIf:
			b := false
			if run {
				v, err := pop()
				if err != nil {
					return nil, err
				}
				// MINIMALIF (standard): exactly empty or 0x01
				if len(v) > 1 || (len(v) == 1 && v[0] != 1) {
					return nil, errors.New("OP_IF argument must be 0 or 1")
				}
				b = castBool(v)
			}
			exec = append(exec, b)
			continue
		case opElse:
			if len(exec) == 0 {
				return nil, errors.New("OP_ELSE without OP_IF")
			}
			exec[len(exec)-1] = !exec[len(exec)-1]
			continue
		case opEndIf:
			if len(exec) == 0 {
				return nil, errors.New("OP_ENDIF without OP_IF")
			}
			exec = exec[:len(exec)-1]
			continue
		}
		if !run {
			continue
		}
		switch {
		case op >= op1 && op <= 0x60: // OP_1..OP_16
			stack = append(stack, scriptNum(int64(op-op1+1)))
		case op == 0x4f: // OP_1NEGATE
			stack = append(stack, []byte{0x81})
		case op == opDrop:
			if _, err := pop(); err != nil {
				return nil, err
			}
		case op == opDup:
			if len(stack) == 0 {
				return nil, errors.New("stack empty")
			}
			stack = append(stack, append([]byte(nil), stack[len(stack)-1]...))
		case op == opSize:
			if len(stack) == 0 {
				return nil, errors.New("stack empty")
			}
			stack = append(stack, scriptNum(int64(len(stack[len(stack)-1]))))
		case op == opEqual || op == opEqualVerify:
			a, err := pop()
			if err != nil {
				return nil, err
			}
			b, err := pop()
			if err != nil {
				return nil, err
			}
			eq := bytes.Equal(a, b)
			if op == opEqualVerify {
				if !eq {
					return nil, errors.New("OP_EQUALVERIFY failed")
				}
			} else if eq {
				stack = append(stack, []byte{1})
			} else {
				stack = append(stack, nil)
			}
		case op == opSHA256:
			v, err := pop()
			if err != nil {
				return nil, err
			}
			h := sha256.Sum256(v)
			stack = append(stack, h[:])
		case op == opHash160:
			v, err := pop()
			if err != nil {
				return nil, err
			}
			h := Hash160(v)
			stack = append(stack, h[:])
		case op == opCheckSig:
			pub, err := pop()
			if err != nil {
				return nil, err
			}
			sig, err := pop()
			if err != nil {
				return nil, err
			}
			ok := false
			if len(sig) > 1 {
				ht := uint32(sig[len(sig)-1])
				der := sig[:len(sig)-1]
				if ht != v.c.SigHashType() {
					if v.c.ForkID {
						return nil, errors.New("only SIGHASH_ALL|FORKID signatures are valid here")
					}
					return nil, errors.New("only SIGHASH_ALL signatures are made here")
				}
				if !lowS(der) {
					return nil, errors.New("signature S is not low (non-standard)")
				}
				if len(pub) != 33 || (pub[0] != 2 && pub[0] != 3) {
					return nil, errors.New("public key is not compressed")
				}
				ok = verifySig(pub, der, v.c.sigHashFor(tx, idx, scriptCode, v.amount, ht))
			}
			if !ok && len(sig) > 0 {
				return nil, errors.New("signature does not verify") // NULLFAIL
			}
			if ok {
				stack = append(stack, []byte{1})
			} else {
				stack = append(stack, nil)
			}
		case op == opCLTV:
			if len(stack) == 0 {
				return nil, errors.New("stack empty")
			}
			lt, err := readScriptNum(stack[len(stack)-1], 5)
			if err != nil {
				return nil, err
			}
			if lt < 0 {
				return nil, errors.New("negative lock time")
			}
			txlt := int64(tx.LockTime)
			if (lt < LockTimeThreshold) != (txlt < LockTimeThreshold) {
				return nil, errors.New("lock time kinds differ (height vs time)")
			}
			if lt > txlt {
				return nil, errors.New("lock time not reached in nLockTime")
			}
			if tx.In[idx].Sequence == SequenceFinal {
				return nil, errors.New("input sequence is final: nLockTime would not apply")
			}
		default:
			return nil, fmt.Errorf("opcode 0x%02x not supported", op)
		}
	}
	if len(exec) != 0 {
		return nil, errors.New("unbalanced OP_IF")
	}
	return stack, nil
}
