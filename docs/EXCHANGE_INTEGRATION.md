# Exchange & wallet integration

Vyrion is its own proof-of-work chain. The node, `vyriond`, speaks
bitcoind-style JSON-RPC, so the usual exchange workflow (one deposit address
per customer, poll for confirmations, send withdrawals from a hot wallet)
carries over almost unchanged. The main difference from Bitcoin is that Vyrion
uses **accounts** (balance + nonce per address) instead of UTXOs.

## Running a node

```bash
vyriond -network main -rpcuser exchange -rpcpassword <long-random> -rpcbind 127.0.0.1
```

Keep RPC on localhost or a private network. Data: `blocks-main-<id>/`, `wallet.dat`
(back it up; encrypt with `encryptwallet`).

## Facts for the integration team

| Item | Value |
|---|---|
| Ticker / decimals | VYRN / 8 (1 VYRN = 100,000,000 base units) |
| Address format | Base58Check, version byte 70 → starts with `V` (testnet `t`) |
| Block time | 60 s |
| Recommended confirmations | 30 deposits (about 30 minutes); mined coins mature after 100 blocks |
| Fee | Market fee rate per byte (bitcoind style). Default relay minimum 0.0001 VYRN/kB (≈ 0.000015 VYRN for a plain transfer); `estimatesmartfee`, `settxfee`, `paytxfee=` work as in bitcoind. Not a consensus rule |
| Memo | optional, up to 64 bytes, public |
| Tx replay protection | network id in every tx + per-address nonce |
| Reorgs | possible (most-work chain), as with any PoW chain |
| Ports | P2P 9737, RPC 9736 |

## Deposits

1. `getnewaddress "customer-123"` → a `V…` address per customer (each has its
   own key, all derived from the wallet seed).
2. Poll `listtransactions 1000` (category `receive`) or, per address,
   `getaddresstxids <address>` and `gettransaction <txid>`.
3. Credit when `confirmations >= 30`. Re-check before crediting large amounts:
   `confirmations` drops to 0 or the tx disappears if a reorg removes it.

## Withdrawals

- `sendfrom <hot-wallet-address> <customer-address> <amount> ( "memo" )`
  sends from one specific address (recommended for exchanges), or
  `sendtoaddress <address> <amount>` lets the wallet pick the source.
- The returned txid confirms in the next block in normal conditions.
- Several withdrawals from the same address in one block are fine: the wallet
  assigns consecutive nonces automatically.
- To raise the fee of a stuck tx, resend with the same nonce and a higher fee
  (`sendrawtransaction`; replace-by-fee).

## Sweeping deposits

Because balances live on addresses, move deposits to the hot wallet with
`sendfrom <deposit-address> <hot-address> <amount-minus-fee>`. Sweeping is
optional; `sendtoaddress` can also pay from several addresses at once (one
transaction per source address).

## Quantum-ready addresses (from block 21,000) and dual signatures (from block 24,000)

- Every wallet address has a **quantum-ready twin** (`getquantumaddress <index>`):
  also a `V…` address, committing to an Ed25519 key *and* an SLH-DSA key
  (NIST FIPS 205). Deposits to them work like any other address; nothing
  changes for your deposit handling.
- Spends from quantum-ready addresses carry a 64-byte public key (32 bytes more
  than usual). From block 24,000 they may also carry an **SLH-DSA signature**
  (7,856 bytes; a transfer is then about 8 KB and its fee grows with its size).
  This is off by default (`setdualsign true` turns it on). If the network ever
  sets the **quantum switch** (a transaction signed by three published keys,
  shown in `getblockchaininfo` → `quantum`), it becomes required from the
  switch's start height for quantum-ready addresses, and the wallet adds it by
  itself. Regular addresses keep working either way.
- **Transaction ids**: always take the txid from the node (`sendfrom`,
  `sendrawtransaction`, `gettransaction`). For a dual-signed transaction the id
  commits to SHA-256 of the SLH-DSA signature rather than the signature itself
  (so old signatures can be pruned later), so it is *not* the double SHA-256 of
  the raw hex.
- Public API: `/api/v1/fees` gives `transfer_fee_quantum_ready` and
  `transfer_fee_dual_signed`; `/api/v1/status` → `quantum` gives the stage.

## Hash locks (from block 27,500)

A new transaction kind, `hashlock` (`lock_op` = `create`, `claim` or
`refund`), lets coins be locked until a secret is revealed or a time passes
(atomic swaps; details in [`HASHLOCKS.md`](HASHLOCKS.md)).

- A lock **create** pays nobody yet: its `to` is empty and the would-be
  receiver is in `claim_address`. **Do not credit it.**
- A **claim** or **refund** pays real coins: `to` is the address paid and
  `amount` what it received. In `listtransactions` they show as `lock-claim` /
  `lock-refund` (not `receive`).
- If you credit only `kind == "transfer"` / category `receive`, nothing
  changes; a claim paid to a deposit address shows in that address's balance
  and can be swept as usual.
- `getlock <lock_id>` (or `GET /api/v1/lock/{lock_id}`) gives a lock's status
  and the confirmations recommended for its value (30 up to 100 VYRN, 120 up
  to 1,000, 360 up to 10,000, 1,440 above).

## Useful RPCs

| Need | Method |
|---|---|
| Height / sync | `getblockchaininfo` (`blocks`, `headers`, `initialblockdownload`) |
| Balance of any address | `getaddressinfo <address>` |
| Wallet balances | `getbalances` (spendable, immature, pending in/out) |
| Validate | `validateaddress <address>` |
| Tx by id | `gettransaction <txid>`, `getrawtransaction <txid> true` |
| Blocks | `getblockhash <height>`, `getblock <hash> 2` |
| Broadcast signed tx | `sendrawtransaction <hex>` |
| Supply | `getblockchaininfo` → `supply.minted` (circulating = minted; no locked allocations) |

## Public API (no node needed)

For a quick look-up, a listing site or a mobile wallet, the public explorer at
https://vyrionnet.com has a free JSON API (base URL
`https://vyrionnet.com/api/v1`, open CORS, about 20 requests per second per
IP). For deposits and withdrawals an exchange should still run its own node.

| Endpoint | What |
|---|---|
| `GET /status` | height, best block, difficulty, hash rate, supply, chain_id, addr_version |
| `GET /block/{height or hash}?verbose=1` | a block (`verbose=2` with full transactions) |
| `GET /tx/{txid}` | a transaction with confirmations |
| `GET /address/{address}` | balance, spendable, `next_nonce` for signing |
| `GET /address/{address}/txids?limit=50&skip=0` | transactions of an address |
| `GET /lock/{lock_id}` | a hash lock: status, amount, addresses, expiry, recommended confirmations |
| `POST /tx` with `{"hex": "..."}` | broadcast a signed transaction |
| `GET /fees` | fee rate and the fee of a transfer |
| `GET /supply/circulating`, `/supply/total`, `/supply/max` | plain numbers for CoinGecko / CoinMarketCap |

## Supply verification for listing reviews

- Genesis pays nobody (`getblock <genesis-hash> 2`).
- `getblockchaininfo` → `supply` reports minted coins, dev share paid and the
  AI-work reserve, recomputed by the node from every block.
- Max supply 21,000,000 VYRN and the reward split are consensus rules in
  `node/internal/blockchain/params.go`.
