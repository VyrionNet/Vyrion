sighash.json: Bitcoin Core src/test/data/sighash.json (MIT), legacy signature
hash test vectors; Dogecoin uses the same legacy signature hash.
tx_valid.json: Bitcoin Core src/test/data/tx_valid.json (MIT); real and
crafted valid transactions. Used to check real P2PKH signatures verify with
this package's signature hash and ECDSA code.
bch_sighash.json: Bitcoin Cash Node src/test/data/sighash.json (MIT, commit 0757601),
signature hash vectors with the SIGHASH_FORKID (BIP143-style) hash for
hash types with the fork bit, evaluated with amount 0 as in BCHN.
xlm_escrow.json: Stellar envelopes for the swap escrow transactions (lock,
claim, refund, payments with memos), built with the Stellar Go SDK's own XDR
types (github.com/stellar/go xdr, keypair, network at aab2ea4, Apache-2.0)
by xlm_escrow_gen.go.txt, to cross-check stellar.go's encoder. The SDK test
vectors quoted in stellar_test.go come from the same SDK's txnbuild and
strkey tests (Apache-2.0).
- `evm_ethers.json`: EIP-1559 transactions and accounts signed by ethers.js (MIT, github.com/ethers-io/ethers.js), for the Base signing tests.
