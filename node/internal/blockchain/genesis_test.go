package blockchain

import "testing"

// Hard-coded genesis blocks must satisfy their own proof of work.
func TestGenesisBlocksValid(t *testing.T) {
	want := map[string]string{
		"main":    "b0a08016cba5959e8726c2221438fe07447a65728539eec4a4434456bfa9dc6b",
		"test":    "e4b8be6651dfda2984f4f9ac4e6f9c96ad1934844523e637697a611a4aef51e7",
		"regtest": "7b0ec7c59696e68c5793636b77d082c31f2ad20c7e14695b7255be831e1318b3",
	}
	for _, p := range []*Params{Mainnet, Testnet, Regtest} {
		g := Genesis(p)
		if HashToBig(g.Header.PoW()).Cmp(CompactToBig(g.Header.Bits)) > 0 {
			t.Errorf("%s genesis fails PoW", p.Name)
		}
		if got := g.Header.ID().String(); got != want[p.Name] {
			t.Errorf("%s genesis id %s", p.Name, got)
		}
	}
}
