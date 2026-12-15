# Vyrion mining pool (node 0.22.1)

Any Vyrion node can run a shared mining pool next to its solo Stratum
server. The official one runs on **stratum+tcp://vyrionnet.com:3334**
(page: https://vyrionnet.com/pool/). Solo mining stays on port 3333.

## How it pays

- **PPLNS.** When the pool finds a block, its reward (the miner's half of the
  block plus fees) is shared over the last shares worth 2x the network
  difficulty, in proportion to each miner's work.
- **Fee.** 1% of each block, paid to the dev fund address (settings
  `poolfee`, `poolfeeaddress`).
- **Maturity.** Credits become payable after 101 confirmations. Credits of an
  orphaned block are dropped.
- **Payouts.** Automatic, one ordinary transaction per miner, once a balance
  reaches `poolminpayout` (default 1 VYRN); the network fee comes out of the
  payout. Checked every `poolpayinterval` minutes (default 10).

## Money safety

- A payout is signed once and stored before it is broadcast, and the balance
  is debited at the same moment. If the transaction disappears (a restart, a
  reorg) the identical transaction is re-broadcast, same nonce and txid, so a
  miner can never be paid twice.
- No payout is made unless the pool address holds enough spendable coins; the
  pool raises an alert and waits instead.
- State is written atomically (with a .bak copy) after every change of money.
  A damaged state file stops the pool from starting rather than losing balances.
- The pool key (`<datadir>/pool/pool.key`) is separate from the node's wallet.
  Back it up: it holds miners' rewards until they are paid.

## Settings

| Setting | Default | |
|---|---|---|
| `pool` | 0 | 1 runs the pool |
| `poolport` | 3334 | its Stratum port (bind address = `stratumbind`) |
| `poolfee` | 1 | percent, 0 to 10 |
| `poolfeeaddress` | dev fund | where the fee goes |
| `poolminpayout` | 1 | VYRN, from 0.01 |
| `poolpayinterval` | 10 | minutes |

## API

`getpoolinfo`, `getpoolminer "address"`; public: `GET /api/v1/pool` and
`GET /api/v1/pool/miner/{address}`. Neither shows miners' IP addresses.

## On the VPS

`contrib/vps/enable-pool-vps.sh` turns the pool on (backs up the config, opens
port 3334, restarts, rolls back if the pool does not start), installs the page
from `contrib/site/pool/index.html` and prints where the key is.

Tests: `go test ./internal/pool/` and `contrib/e2e-pool.sh` (two Stratum
miners, payouts, fee, restart).
