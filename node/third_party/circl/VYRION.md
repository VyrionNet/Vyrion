# Vendored: Cloudflare CIRCL (SLH-DSA only)

Source: https://github.com/cloudflare/circl, tag v1.6.5,
commit cfa7c70defd831ffb0792ab2af560bfef43d60ca (5 Aug 2026). License: BSD-3-Clause (LICENSE).

Vyrion uses SLH-DSA-SHA2-128s (NIST FIPS 205) for quantum-ready addresses.
Only these packages are copied: sign, sign/slhdsa, internal/sha3, internal/test, xof.

Changes from upstream (nothing in the SLH-DSA algorithm itself):
- sign/slhdsa/keys.go: removed the cryptobyte Marshal/Unmarshal methods (they need
  golang.org/x/crypto); MarshalBinary/UnmarshalBinary write/read the same bytes directly.
- sign/slhdsa/message.go: imports Go's crypto/sha3 instead of golang.org/x/crypto/sha3
  (only registers SHA3 hashes for pre-hash signing, which Vyrion does not use).
- xof/xof.go: SHAKE only (BLAKE2X and K12 removed; they need golang.org/x/crypto).
- internal/sha3: the s390x assembly file is not copied (pure Go is used everywhere).

Checked: all NIST ACVP vectors pass (1,248 cases: key generation, signing, verification):
  go test github.com/cloudflare/circl/sign/slhdsa -run ACVP -long
