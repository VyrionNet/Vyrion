# Atomic swaps: VYRN ⇄ DOGE, LTC, DASH

Two people trade VYRN for Dogecoin (0.22.1), Litecoin or Dash (0.22.3)
directly, without an exchange or escrow. Each side locks coins on its own
chain, under the same SHA-256 hash:

- VYRN goes in a hash lock ([HASHLOCKS.md](HASHLOCKS.md), consensus 7, block 27,500).
- The other coin goes in a standard P2SH HTLC with `OP_CHECKLOCKTIMEVERIFY`.

Either both sides claim, or both locks expire and go back to their owners.
The wallet does every step automatically; the people only exchange two codes.

In the wallet: **Wallet → Atomic Swap**. Pick the coin under "Trade VYRN
with". From the command line, use the `swap*` and `coin*` RPCs below.

## The flow

| Step | Maker (made the offer) | Taker (accepted it) |
|---|---|---|
| 1. Agree | Makes an offer and sends the **offer code** | Pastes it and checks the preview. Accepts, then sends back the **accept code** |
| 2. Maker locks | Pastes the accept code. The wallet locks the maker's coins under a hash of a new secret (lock lifetime 26 h) | Waits for that lock to confirm |
| 3. Taker locks | Waits for the taker's lock to confirm | The wallet locks the taker's coins under the same hash (lifetime 12 h) |
| 4. Claims | Claims the taker's coins, revealing the secret | Reads the secret from the claim and claims the maker's coins |
| 5. Done | | |

The maker holds the secret, so the maker's lock lasts longest (26 h against
12 h). When the taker's lock can be refunded, the maker's is still locked for
hours. If the maker has claimed, the taker has already seen the secret.

Time limits, checked by both wallets:

- An offer code is valid for 1 hour.
- An accept code must be used within about 55 minutes. The maker must lock within 1 hour of accepting.
- The taker locks no later than 6 hours after accepting. A wallet that would lock later does not lock at all.
- The maker claims no later than 1 hour before the taker's lock expires. Otherwise it leaves the swap to refund.
- Refunds are sent 10 minutes after expiry and retried until accepted. All three coins relay a time-locked transaction only once the median time of recent blocks has passed the deadline, and that time lags.
- Before locking, the taker checks the maker's lock: it must pay the right person the right amount under the right hash, and last long enough. The maker checks the same about the taker's lock before claiming.

## The coins

| | Dogecoin | Litecoin | Dash |
|---|---|---|---|
| Your address starts with | D | L | X |
| Swap size | 10 – 1,000,000 DOGE | 0.02 – 10,000 LTC | 0.05 – 50,000 DASH |
| Confirmations waited for | 10 up to 10,000 DOGE, 30 up to 100,000, then 60 | 6 up to 50 LTC, 12 up to 500, then 24 | 6 up to 200 DASH, 12 up to 2,000, then 24 |
| Fee rate the wallet pays | 1 DOGE/kB (about 0.2–0.4 DOGE a transaction) | 0.0003 LTC/kB | 0.0001 DASH/kB |
| Smallest output (also change) | 1 DOGE | 0.001 LTC | 0.0001 DASH |
| Kept for fees on top of a swap | 1 DOGE | 0.001 LTC | 0.001 DASH |
| Can send to | D, A, 9 | L, M, 3, ltc1 (not MWEB) | X, 7 |
| Settings | `dogeapi`, `dogeapitoken` | `ltcapi`, `ltcapitoken` | `dashapi`, `dashapitoken` |

VYRN: from 1 VYRN up to `lockmaxamount` (default 1,000). Confirmations as for
hash locks: 30 up to 100 VYRN, 120 up to 1,000, 360 up to 10,000, otherwise
1,440.

Where the numbers come from: each coin's own node source (`chainparams.cpp`,
`policy/policy.h`).

- **Address prefixes:**
  - Dogecoin 30/22
  - Litecoin 48/50 (plus the older 5) and bech32 "ltc"
  - Dash 76/16
- **Minimum relay fee and dust:**
  - Litecoin: 1,000 sat/kB minimum; dust relay fee 30,000, so dust is about 5,460 sat
  - Dash: 1,000 duffs/kB minimum; dust relay fee 3,000, so dust is 546 duffs
  - Dogecoin 1.14.2–1.14.4 nodes refuse outputs under 1 DOGE
- **CHECKLOCKTIMEVERIFY and median time** are active on all three (Litecoin
  BIP65 at 918,684, CSV at 1,201,536; Dash BIP65 at 619,382, CSV at 622,944).

The wallet pays well above each minimum fee, so swap transactions confirm
promptly.

## If someone stops halfway

- **Nobody has locked yet:** either side can cancel. Nothing is lost.
- **Only the maker has locked:** the maker's coins come back automatically after 26 hours.
- **Both have locked and the maker never claims:** the taker's coins come back after 12 hours, and the maker's after 26.
- **The maker claimed:** the secret is now public on the chain. The taker's wallet claims as soon as it runs, any time before the maker's lock expires (14+ hours of margin).

The one way to lose coins is a wallet that stays offline or locked for its
whole claim window after the other side has claimed. **Keep the wallet open
and unlocked until the swap shows Done.**

Swaps resume after a restart. Their state is in `<datadir>/swaps/swaps.json`,
and the secrets come from the wallet seed.

## The other coins' side

- **Your coin addresses** come from the wallet's recovery phrase, so the
  normal wallet backup covers them. Each coin has its own key, derived with
  HMAC-SHA256 under its own tag at index 0.
  - The Atomic Swap page shows each address and balance, with Copy and Send.
  - Coins being sold in an open swap are held back from sending.
- **No node of those coins is needed.** The wallet reads and broadcasts
  through a public block-data service:
  - by default BlockCypher. Its free tier allows about 100 requests an hour,
    shared by all coins. The wallet checks every 90 seconds per active swap,
    and only while a swap is active; it backs off when limited.
  - `dogeapitoken=` sets a BlockCypher token for higher limits. It is used
    for LTC and DASH too, unless `ltcapitoken=` / `dashapitoken=` are set.
  - `dogeapi=`, `ltcapi=`, `dashapi=` set a Blockbook server instead
    (`https://…`), for example your own.
  - The service is trusted for *data*, not for keys. The wallet checks every
    transaction it is shown (amount, script, hash) and signs locally. A wrong
    service can delay a swap, but it cannot redirect coins.
- **The wallet only makes legacy transactions** (P2PKH and P2SH). These are
  standard on all three coins; Dogecoin and Dash have no SegWit. It still
  reads Litecoin SegWit transactions, since coins sent to you may come in
  one, and Litecoin can pay `ltc1…` addresses.
- **The HTLC script** is the usual one (as in decred/atomicswap):
  `OP_IF OP_SIZE 32 OP_EQUALVERIFY OP_SHA256 <hash> OP_EQUALVERIFY OP_DUP OP_HASH160 <claimer> OP_ELSE <locktime> OP_CHECKLOCKTIMEVERIFY OP_DROP OP_DUP OP_HASH160 <refunder> OP_ENDIF OP_EQUALVERIFY OP_CHECKSIG`.
  The wallet's own script interpreter checks every spend before it is
  broadcast.

## Codes and versions

- **Dogecoin swaps** use version-1 codes, exactly as in 0.22.1. 0.22.1,
  0.22.2 and 0.22.3 wallets can swap DOGE with each other.
- **Litecoin and Dash swaps** use version-2 codes that name the coin. An
  older wallet refuses them with "made by a newer wallet: update this
  wallet", so it can never mistake a Litecoin or Dash code for a Dogecoin
  one. Both people need 0.22.3 for LTC and DASH.
- An accept code must name the same coin as its offer. Both sides' addresses
  must be plain key addresses of that coin's network.

## RPCs

| RPC | What |
|---|---|
| `coininfo ( "coin" )` | Address, balance, pending, limits and data service for each coin (or one) |
| `coinsend "coin" "address" amount` | Send DOGE, LTC or DASH out of the wallet |
| `dogeinfo`, `dogesend "address" amount` | The same for Dogecoin (0.22.1 names) |
| `swapoffer "sell_vyrn\|buy_vyrn" vyrn amount ( "coin" )` | Make an offer (coin DOGE by default; `sell_doge`, `sell_ltc`, `sell_dash` also work). Returns the offer code |
| `swappreview "offer code"` | What accepting would mean, in plain words |
| `swapaccept "offer code"` | Accept; returns the accept code |
| `swapstart "accept code"` | Maker: start the swap (locks the maker's coins) |
| `swaplist` / `swapget "id"` | Swaps with coin, stage, status, deadlines and events |
| `swapcancel "id"` | Cancel before anything is locked |

Config: `dogeapi`, `dogeapitoken`, `ltcapi`, `ltcapitoken`, `dashapi`,
`dashapitoken`. The test-only setting `swaptimescale` (regtest only) shortens
all deadlines.

## Tests

- **`internal/altcoin`:**
  - RIPEMD-160 vectors and 500 Bitcoin Core sighash vectors
  - real signatures and HTLC claim/refund/attack cases
  - official bech32/bech32m vectors (BIP 173/350)
  - every coin's address prefixes, checked against an independent encoder
  - SegWit parsing against Bitcoin Core's vectors
  - Litecoin and Dash payments and contract spends
- **`internal/swap`:**
  - codes, deadlines and amount limits for each coin
  - version-1 codes stay Dogecoin and 0.22.1-compatible
  - coin mix-ups between offer and accept are refused
- **`contrib/e2e-swap.sh`:** two nodes and simulated Dogecoin, Litecoin and
  Dash networks. The simulator (`contrib/fakedoge -coin`) enforces scripts,
  fees, each coin's dust limit, double spends and the median-time rule for
  timelocks. The test covers:
  - DOGE both ways, VYRN→LTC and DASH→VYRN
  - sending LTC to a bech32 address and DASH out of the wallet
  - bad codes
  - a taker who disappears before locking
  - a maker who disappears after the taker locked (DOGE and LTC both refund)

**Litecoin and Dash have not yet been tested on their live networks.** Try a
small amount first between two wallets you control. For example: 1 VYRN for
0.05 LTC, or 1 VYRN for 0.1 DASH.
