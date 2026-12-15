module github.com/vyrion-network/vyrion-node

go 1.22

require (
	github.com/cloudflare/circl v1.6.5
	github.com/decred/dcrd/dcrec/secp256k1/v4 v4.3.0
	github.com/ebitengine/purego v0.8.4
)

// Vendored (Apache-2.0): loads OpenCL for the GPU miner without cgo.
replace github.com/ebitengine/purego => ./third_party/purego

// Vendored (BSD-3-Clause): SLH-DSA (FIPS 205) from Cloudflare CIRCL v1.6.5,
// commit cfa7c70defd831ffb0792ab2af560bfef43d60ca; see third_party/circl/VYRION.md.
replace github.com/cloudflare/circl => ./third_party/circl

// Vendored (ISC): secp256k1 + ECDSA from decred dcrd dcrec/secp256k1/v4.3.0,
// for Dogecoin atomic swaps; see third_party/secp256k1/VYRION.md.
replace github.com/decred/dcrd/dcrec/secp256k1/v4 => ./third_party/secp256k1
