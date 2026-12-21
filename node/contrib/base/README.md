# VyrionHTLC: the Base swap contract

`src/VyrionHTLC.sol` holds Base (ETH and USDC) hash time locks for Vyrion
atomic swaps. No owner, no admin, no upgrades, no fees. See the comments in
the source and docs/SWAP.md ("Base").

## Build (must match the wallet's record byte for byte)

solc 0.8.24, optimizer on (200 runs), EVM version cancun, metadata
bytecodeHash none. With Foundry: `forge build` (settings in foundry.toml).
The wallet keeps the resulting runtime code in
`internal/altcoin/htlc_contract.json` and refuses any contract address
whose code differs (with the configured USDC address in its immutable).

## Tests

    forge install foundry-rs/forge-std@v1.9.4 --no-git   # once, into lib/
    forge test

Unit, fuzz (2,000 runs each) and invariant tests (the contract always holds
exactly what its open locks owe). `test/TestToken.sol` is a USDC-like test
token that can freeze addresses or take a transfer fee, plus a re-entrancy
attacker. The Go tests (`internal/altcoin/basetest`) run the same compiled
code in a small built-in EVM, and the wallet's swap tests run against it.

## Deploy

See docs/BASE-DEPLOY.md.

## VyrionSigCheck (signature checker, never deployed)

`src/VyrionSigCheck.sol` checks a wallet's personal_sign signature: plain
ECDSA, ERC-1271 (deployed smart wallets such as the Base app's) and
ERC-6492 (smart wallets not deployed yet). The offer board and the seller's
wallet run its init code inside `eth_call` (no `to`), so it never exists on
chain and can change nothing. The compiled init code is in
`internal/altcoin/sigcheck_contract.json` (solc 0.8.24, optimizer 200 runs,
cancun, no metadata hash). `test/MockSmartWallet.sol` is a test smart wallet
and factory; `anvil-check.sh` checks both on a real EVM node.
