package altcoin

import (
	"crypto/sha256"
	"testing"
)

func TestWeakSecretHash(t *testing.T) {
	var zero [32]byte
	if !WeakSecretHash(sha256.Sum256(zero[:])) || !WeakSecretHash(sha256.Sum256(nil)) || !WeakSecretHash(zero) {
		t.Fatal("weak hashes not refused")
	}
	s := sha256.Sum256([]byte("real"))
	h := sha256.Sum256(s[:])
	if WeakSecretHash(h) || !SecretMatches(s, h) || SecretMatches(zero, h) {
		t.Fatal("real secret handling")
	}
	// A zero secret does match its own hash: callers must judge a revealed
	// secret by the hash, never by "is it all zeros".
	if !SecretMatches(zero, sha256.Sum256(zero[:])) {
		t.Fatal("zero secret should match its hash")
	}
}
