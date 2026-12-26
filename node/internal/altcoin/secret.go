package altcoin

import "crypto/sha256"

// Swap secrets are 32 random bytes. Two hashes are refused for any new
// swap or lock: the hash of the empty secret and the hash of 32 zero
// bytes. A zero secret cannot be told apart from "no secret yet" by
// code that reads a contract or an RPC answer, so a swap built on it can
// leave the other side unable to finish.
var (
	emptySecretHash = sha256.Sum256(nil)
	zeroSecretHash  = sha256.Sum256(make([]byte, 32))
)

// WeakSecretHash reports whether hash must not be used for a new swap.
func WeakSecretHash(hash [32]byte) bool {
	return hash == emptySecretHash || hash == zeroSecretHash || hash == ([32]byte{})
}

// SecretMatches reports whether secret is the preimage of hash.
func SecretMatches(secret, hash [32]byte) bool {
	return sha256.Sum256(secret[:]) == hash
}
