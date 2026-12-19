sighash.json: Bitcoin Core src/test/data/sighash.json (MIT), legacy signature
hash test vectors; Dogecoin uses the same legacy signature hash.
tx_valid.json: Bitcoin Core src/test/data/tx_valid.json (MIT); real and
crafted valid transactions. Used to check real P2PKH signatures verify with
this package's signature hash and ECDSA code.
bch_sighash.json: Bitcoin Cash Node src/test/data/sighash.json (MIT, commit 0757601),
signature hash vectors with the SIGHASH_FORKID (BIP143-style) hash for
hash types with the fork bit, evaluated with amount 0 as in BCHN.
