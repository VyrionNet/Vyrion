sighash.json: Bitcoin Core src/test/data/sighash.json (MIT), legacy signature
hash test vectors; Dogecoin uses the same legacy signature hash.
tx_valid.json: Bitcoin Core src/test/data/tx_valid.json (MIT); real and
crafted valid transactions. Used to check real P2PKH signatures verify with
this package's signature hash and ECDSA code.
