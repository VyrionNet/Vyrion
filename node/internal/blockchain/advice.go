package blockchain

// RecommendedConfs is how many blocks to wait on a lock (or any payment) of
// this size before acting on it, e.g. before releasing coins on another
// chain. Vyrion is a young proof-of-work chain with modest hash power: the
// more value depends on a block, the deeper it should be. Advice for
// wallets and swaps, not a consensus rule.
func RecommendedConfs(amount uint64) uint64 {
	switch {
	case amount <= 100*Coin:
		return 30
	case amount <= 1_000*Coin:
		return 120
	case amount <= 10_000*Coin:
		return 360
	}
	return 1_440
}
