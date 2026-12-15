package blockchain

import "testing"

func TestMainnetDevAddress(t *testing.T) {
	if _, err := DecodeAddress(Mainnet.DevAddress, Mainnet.AddrVersion); err != nil {
		t.Fatalf("mainnet dev address invalid: %v", err)
	}
	if Mainnet.LiquidityAddr != "" {
		if _, err := DecodeAddress(Mainnet.LiquidityAddr, Mainnet.AddrVersion); err != nil {
			t.Fatalf("mainnet liquidity address invalid: %v", err)
		}
		if _, err := ParamsFor("main"); err != nil {
			t.Fatal(err)
		}
	}
}
