package wallet

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"strings"
)

// Internet Computer principals and ICRC-1 account text encoding.
//
//   principal (self-authenticating) = sha224(DER(ed25519 pubkey)) || 0x02
//   principal text = base32(crc32be(bytes) || bytes), lowercase, '-' every 5
//   account text   = principal                              (default subaccount)
//                  | principal-<checksum>.<hex subaccount>   (ICRC-1 standard)

var derPrefix = []byte{0x30, 0x2a, 0x30, 0x05, 0x06, 0x03, 0x2b, 0x65, 0x70, 0x03, 0x21, 0x00}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// DERPublicKey wraps a raw Ed25519 key in the DER form the IC expects.
func DERPublicKey(pub ed25519.PublicKey) []byte {
	return append(append([]byte{}, derPrefix...), pub...)
}

// SelfAuthenticating returns the principal bytes for a public key.
func SelfAuthenticating(pub ed25519.PublicKey) []byte {
	h := sha256.Sum224(DERPublicKey(pub))
	return append(h[:], 0x02)
}

// PrincipalText encodes principal bytes in the IC's textual form.
func PrincipalText(p []byte) string {
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.ChecksumIEEE(p))
	s := strings.ToLower(b32.EncodeToString(append(crc[:], p...)))
	var groups []string
	for len(s) > 5 {
		groups = append(groups, s[:5])
		s = s[5:]
	}
	groups = append(groups, s)
	return strings.Join(groups, "-")
}

// ParsePrincipal decodes and checksum-verifies principal text.
func ParsePrincipal(text string) ([]byte, error) {
	raw := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(text), "-", ""))
	b, err := b32.DecodeString(raw)
	if err != nil || len(b) < 4 || len(b) > 33 {
		return nil, errors.New("not a valid principal")
	}
	p := b[4:]
	if binary.BigEndian.Uint32(b[:4]) != crc32.ChecksumIEEE(p) {
		return nil, errors.New("principal checksum mismatch")
	}
	if PrincipalText(p) != strings.TrimSpace(strings.ToLower(text)) {
		return nil, errors.New("principal is not in canonical form")
	}
	return p, nil
}

// Account is an ICRC-1 account.
type Account struct {
	Owner      []byte
	Subaccount [32]byte
}

func (a Account) IsDefault() bool { return a.Subaccount == [32]byte{} }

// String returns the ICRC-1 textual encoding.
func (a Account) String() string {
	p := PrincipalText(a.Owner)
	if a.IsDefault() {
		return p
	}
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.ChecksumIEEE(append(append([]byte{}, a.Owner...), a.Subaccount[:]...)))
	check := strings.ToLower(b32.EncodeToString(crc[:]))
	sub := strings.TrimLeft(hex.EncodeToString(a.Subaccount[:]), "0")
	return fmt.Sprintf("%s-%s.%s", p, check, sub)
}

// ParseAccount accepts principal text or principal-checksum.subaccount.
func ParseAccount(text string) (Account, error) {
	text = strings.TrimSpace(strings.ToLower(text))
	var a Account
	dot := strings.LastIndex(text, ".")
	if dot < 0 {
		p, err := ParsePrincipal(text)
		if err != nil {
			return a, err
		}
		a.Owner = p
		return a, nil
	}
	head, subHex := text[:dot], text[dot+1:]
	dash := strings.LastIndex(head, "-")
	if dash < 0 || subHex == "" || len(subHex) > 64 || strings.HasPrefix(subHex, "0") {
		return a, errors.New("not a valid account")
	}
	p, err := ParsePrincipal(head[:dash])
	if err != nil {
		return a, err
	}
	if len(subHex)%2 == 1 {
		subHex = "0" + subHex
	}
	sb, err := hex.DecodeString(subHex)
	if err != nil {
		return a, errors.New("bad subaccount hex")
	}
	a.Owner = p
	copy(a.Subaccount[32-len(sb):], sb)
	if a.IsDefault() {
		return a, errors.New("default subaccount must use the plain principal form")
	}
	if a.String() != text {
		return a, errors.New("account checksum mismatch")
	}
	return a, nil
}

// SubaccountFor returns the subaccount for receive-address index i (0 = default).
func SubaccountFor(i uint32) [32]byte {
	var s [32]byte
	binary.BigEndian.PutUint32(s[28:], i)
	return s
}
