package altcoin

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
)

const (
	op0             = 0x00
	opPushData1     = 0x4c
	opPushData2     = 0x4d
	opPushData4     = 0x4e
	op1             = 0x51
	opIf            = 0x63
	opElse          = 0x67
	opEndIf         = 0x68
	opDrop          = 0x75
	opDup           = 0x76
	opSize          = 0x82
	opEqual         = 0x87
	opEqualVerify   = 0x88
	opSHA256        = 0xa8
	opHash160       = 0xa9
	opCodeSeparator = 0xab
	opCheckSig      = 0xac
	opCLTV          = 0xb1
)

// LockTimeThreshold: lock times at or above this are unix times.
const LockTimeThreshold = 500_000_000

// pushLen returns the data length and header length of the opcode at s[i]
// (0, 1 for non-push opcodes); -1 if the push runs past the end.
func pushLen(s []byte, i int) (n, hdr int) {
	op := s[i]
	switch {
	case op >= 1 && op <= 75:
		n, hdr = int(op), 1
	case op == opPushData1:
		if i+1 >= len(s) {
			return -1, 0
		}
		n, hdr = int(s[i+1]), 2
	case op == opPushData2:
		if i+2 >= len(s) {
			return -1, 0
		}
		n, hdr = int(binary.LittleEndian.Uint16(s[i+1:])), 3
	case op == opPushData4:
		if i+4 >= len(s) {
			return -1, 0
		}
		n, hdr = int(binary.LittleEndian.Uint32(s[i+1:])), 5
	default:
		return 0, 1
	}
	if i+hdr+n > len(s) {
		return -1, 0
	}
	return n, hdr
}

// pushData appends a minimal push of b.
func pushData(s []byte, b []byte) []byte {
	switch {
	case len(b) == 0:
		return append(s, op0)
	case len(b) <= 75:
		s = append(s, byte(len(b)))
	case len(b) <= 0xff:
		s = append(s, opPushData1, byte(len(b)))
	default:
		s = append(s, opPushData2, byte(len(b)), byte(len(b)>>8))
	}
	return append(s, b...)
}

// scriptNum encodes n as a minimal script number (n >= 0).
func scriptNum(n int64) []byte {
	if n == 0 {
		return nil
	}
	var b []byte
	for v := n; v > 0; v >>= 8 {
		b = append(b, byte(v))
	}
	if b[len(b)-1]&0x80 != 0 {
		b = append(b, 0)
	}
	return b
}

func readScriptNum(b []byte, maxLen int) (int64, error) {
	if len(b) > maxLen {
		return 0, errors.New("script number too long")
	}
	if len(b) == 0 {
		return 0, nil
	}
	if b[len(b)-1]&0x7f == 0 && (len(b) == 1 || b[len(b)-2]&0x80 == 0) {
		return 0, errors.New("non-minimal script number")
	}
	var v int64
	for i, c := range b {
		v |= int64(c) << (8 * i)
	}
	if b[len(b)-1]&0x80 != 0 {
		v &^= int64(0x80) << (8 * (len(b) - 1))
		v = -v
	}
	return v, nil
}

// P2PKHScript is OP_DUP OP_HASH160 <pkh> OP_EQUALVERIFY OP_CHECKSIG.
func P2PKHScript(pkh [20]byte) []byte {
	return append(pushData([]byte{opDup, opHash160}, pkh[:]), opEqualVerify, opCheckSig)
}

// P2SHScript is OP_HASH160 <hash160(redeem)> OP_EQUAL.
func P2SHScript(redeem []byte) []byte {
	h := Hash160(redeem)
	return append(pushData([]byte{opHash160}, h[:]), opEqual)
}

// AddressScript is the output script paying address a.
func AddressScript(a Address) []byte {
	if a.Witness { // OP_n <program>
		op := byte(0)
		if a.WitVer > 0 {
			op = 0x50 + a.WitVer
		}
		return pushData([]byte{op}, a.Program)
	}
	if a.Script {
		return append(pushData([]byte{opHash160}, a.Hash[:]), opEqual)
	}
	return P2PKHScript(a.Hash)
}

// HTLC is a hash time-locked contract: before LockTime only the claim key's
// owner can spend, by revealing the 32-byte secret whose SHA-256 is Hash;
// from LockTime (a unix time) the refund key's owner can.
type HTLC struct {
	Hash      [32]byte
	ClaimPKH  [20]byte
	RefundPKH [20]byte
	LockTime  uint32
}

// Script is the redeem script:
//
//	OP_IF OP_SIZE 32 OP_EQUALVERIFY OP_SHA256 <hash> OP_EQUALVERIFY OP_DUP OP_HASH160 <claim>
//	OP_ELSE <locktime> OP_CHECKLOCKTIMEVERIFY OP_DROP OP_DUP OP_HASH160 <refund>
//	OP_ENDIF OP_EQUALVERIFY OP_CHECKSIG
//
// OP_SIZE 32 pins the secret to 32 bytes, as Vyrion hash locks require.
func (h HTLC) Script() []byte {
	s := []byte{opIf, opSize}
	s = pushData(s, scriptNum(32))
	s = append(s, opEqualVerify, opSHA256)
	s = pushData(s, h.Hash[:])
	s = append(s, opEqualVerify, opDup, opHash160)
	s = pushData(s, h.ClaimPKH[:])
	s = append(s, opElse)
	s = pushData(s, scriptNum(int64(h.LockTime)))
	s = append(s, opCLTV, opDrop, opDup, opHash160)
	s = pushData(s, h.RefundPKH[:])
	s = append(s, opEndIf, opEqualVerify, opCheckSig)
	return s
}

// ParseHTLC recognizes exactly the script HTLC.Script makes.
func ParseHTLC(s []byte) (HTLC, error) {
	var h HTLC
	if len(s) < 90 {
		return h, errors.New("not a swap contract")
	}
	// Rebuild from the variable parts and compare byte for byte.
	i := 6 // OP_IF OP_SIZE 01 20 OP_EQUALVERIFY OP_SHA256
	if s[i] != 32 {
		return h, errors.New("not a swap contract")
	}
	copy(h.Hash[:], s[i+1:i+33])
	i += 33 + 3 // hash, OP_EQUALVERIFY OP_DUP OP_HASH160
	if i >= len(s) || s[i] != 20 {
		return h, errors.New("not a swap contract")
	}
	copy(h.ClaimPKH[:], s[i+1:i+21])
	i += 21 + 1 // pkh, OP_ELSE
	if i >= len(s) {
		return h, errors.New("not a swap contract")
	}
	n := int(s[i])
	if n < 1 || n > 5 || i+1+n > len(s) {
		return h, errors.New("not a swap contract")
	}
	lt, err := readScriptNum(s[i+1:i+1+n], 5)
	if err != nil || lt < LockTimeThreshold || lt > 0xffffffff {
		return h, errors.New("swap contract lock time is not a time")
	}
	h.LockTime = uint32(lt)
	i += 1 + n + 4 // OP_CLTV OP_DROP OP_DUP OP_HASH160
	if i+21 > len(s) || s[i] != 20 {
		return h, errors.New("not a swap contract")
	}
	copy(h.RefundPKH[:], s[i+1:i+21])
	if !bytes.Equal(h.Script(), s) {
		return h, errors.New("not a swap contract")
	}
	return h, nil
}

// ClaimScriptSig spends an HTLC with the secret:
// <sig> <pubkey> <secret> OP_TRUE <redeem>.
func ClaimScriptSig(sig, pub []byte, secret [32]byte, redeem []byte) []byte {
	s := pushData(nil, sig)
	s = pushData(s, pub)
	s = pushData(s, secret[:])
	s = append(s, op1)
	return pushData(s, redeem)
}

// RefundScriptSig spends an expired HTLC: <sig> <pubkey> OP_FALSE <redeem>.
func RefundScriptSig(sig, pub []byte, redeem []byte) []byte {
	s := pushData(nil, sig)
	s = pushData(s, pub)
	s = append(s, op0)
	return pushData(s, redeem)
}

// FindSecret looks for a 32-byte push whose SHA-256 is hash in a scriptSig
// (how the other side of a swap learns the secret from a claim).
func FindSecret(scriptSig []byte, hash [32]byte) ([32]byte, bool) {
	var out [32]byte
	for i := 0; i < len(scriptSig); {
		n, hdr := pushLen(scriptSig, i)
		if n < 0 {
			break
		}
		if n == 32 {
			d := scriptSig[i+hdr : i+hdr+32]
			if sha256.Sum256(d) == hash {
				copy(out[:], d)
				return out, true
			}
		}
		i += hdr + n
	}
	return out, false
}
