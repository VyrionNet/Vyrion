# Vendored: decred secp256k1 (ISC licence)

Source: https://github.com/decred/dcrd, tag `dcrec/secp256k1/v4.3.0`,
commit 08d8572807872f2b9737f8a118b16c320a04b077, directory `dcrec/secp256k1`.

Included: the curve package and `ecdsa/` (RFC 6979 deterministic signing),
without tests, the `schnorr/` package and the blake256 dependency (only
Schnorr and tests use it; go.mod trimmed accordingly). No code changes.

Used by `internal/doge` to sign Dogecoin transactions for atomic swaps.
