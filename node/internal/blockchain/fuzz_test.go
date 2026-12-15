package blockchain

import "testing"

func FuzzDecode(f *testing.F) {
	f.Add(Genesis(Regtest).Bytes())
	tx := &Tx{Kind: TxTransfer, Chain: 1, Amount: 5, Fee: testFee}
	tx.Sign(KeyFromPhrase("x"))
	f.Add(tx.Bytes())
	f.Fuzz(func(t *testing.T, b []byte) {
		if blk, err := DecodeBlock(b); err == nil {
			_ = blk.ComputeMerkle()
			_ = blk.Bytes()
		}
		if t2, err := DecodeTx(b); err == nil {
			_ = t2.VerifySig()
			_ = t2.ID()
		}
	})
}
