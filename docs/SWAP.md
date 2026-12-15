# Atomic swaps: VYRN ⇄ DOGE (0.22.1)

Two people trade VYRN for Dogecoin directly, without an exchange or escrow.
Each side locks coins on its own chain, under the same SHA-256 hash: VYRN in a
hash lock ([HASHLOCKS.md](HASHLOCKS.md), consensus 7, block 27,500), and DOGE
in a standard P2SH HTLC with `OP_CHECKLOCKTIMEVERIFY`. Either both sides
claim, or both locks expire and go back to their owners. The wallet does every
step automatically. The people only exchange two codes.

In the wallet: **Wallet → Atomic Swap**. From the command line: the `swap*` and
`doge*` RPCs below.

## The flow

| Step | Maker (made the offer) | Taker (accepted it) |
|---|---|---|
| 1. Agree | Makes an offer and sends the **offer code** | Pastes it and checks the preview; accepts, then sends back the **accept code** |
| 2. Maker locks | Pastes the accept code. The wallet locks the maker's coins under a hash of a new secret (lock lifetime 26 h) | Waits for that lock to confirm |
| 3. Taker locks | Waits for the taker's lock to confirm | The wallet locks the taker's coins under the same hash (lifetime 12 h) |
| 4. Claims | Claims the taker's coins, revealing the secret | Reads the secret from the claim and claims the maker's coins |
| 5. Done | | |

The maker holds the secret, so the maker's lock lasts longest (26 h against
12 h). By the time the taker's lock can be refunded, the maker's is still
locked for hours, and the taker has seen the secret if the maker claimed.

Time limits (all checked by both wallets):

- An offer code is valid for 1 hour.
- An accept code must be used within about 55 minutes. The maker must lock within 1 hour of accepting.
- The taker locks no later than 6 hours after accepting. A wallet that would lock later does not lock at all.
- The maker claims no later than 1 hour before the taker's lock expires, or else it leaves the swap to refund.
- Refunds are sent 10 minutes after expiry (Dogecoin's relay rule uses median time past, which lags).
- Before locking, the taker checks that the maker's lock pays the right person, the right amount and the right hash, and lasts long enough. The maker checks the same about the taker's lock before claiming.

Confirmations waited for before locking second or claiming:

- VYRN locks: as for hash locks (30 up to 100 VYRN, 120 up to 1,000, 360 up to 10,000, otherwise 1,440).
- DOGE locks: 10 up to 10,000 DOGE, 30 up to 100,000, otherwise 60.

Limits: 1 VYRN up to `lockmaxamount` (default 1,000); 10 DOGE up to 1,000,000.

## If someone stops halfway

- **Nobody has locked yet:** either side can cancel. Nothing is lost.
- **Only the maker has locked:** the maker's coins come back automatically after 26 hours.
- **Both have locked and the maker never claims:** the taker's coins come back after 12 hours, and the maker's after 26.
- **The maker claimed:** the secret is public on the chain. The taker's wallet claims as soon as it runs, any time before the maker's lock expires (14+ hours of margin).

The one way to lose coins: a wallet that is offline or locked during its whole
claim window, after the other side has claimed. **Keep the wallet open and
unlocked until the swap shows Done.** Swaps resume after a restart. Their state
is in `<datadir>/swaps/swaps.json`, and the secrets come from the wallet seed.

## The Dogecoin side

- **Your Dogecoin address** comes from the wallet's recovery phrase (a separate key derived with HMAC-SHA256, index 0), so the normal wallet backup covers it. The Atomic Swap page shows its address and balance, and has a form to send DOGE out. DOGE that is being sold in an open swap is held back from sending.
- **No Dogecoin node is needed.** The wallet reads and broadcasts through a public block-data service:
  - by default BlockCypher (free tier: about 100 requests an hour; the wallet checks every 20 seconds only while a swap is active and backs off when it is limited);
  - `dogeapitoken=` sets a BlockCypher token for higher limits;
  - `dogeapi=https://your-blockbook` uses a Blockbook server instead, for example your own.
  - The service is trusted for *data*, not for keys: the wallet checks every transaction it is shown (amount, script, hash) and signs locally. A wrong service can delay a swap, but it cannot redirect coins.
- **Fees:** 1 DOGE per kB, about 0.2–0.4 DOGE per transaction. Outputs are at least 1 DOGE (the rule of Dogecoin nodes 1.14.2–1.14.4).
- **The HTLC script** is the usual one (as in decred/atomicswap):
  `OP_IF OP_SIZE 32 OP_EQUALVERIFY OP_SHA256 <hash> OP_EQUALVERIFY OP_DUP OP_HASH160 <claimer> OP_ELSE <locktime> OP_CHECKLOCKTIMEVERIFY OP_DROP OP_DUP OP_HASH160 <refunder> OP_ENDIF OP_EQUALVERIFY OP_CHECKSIG`.
  Every spend is checked by the wallet's own script interpreter before it is broadcast.

## RPCs

| RPC | What |
|---|---|
| `dogeinfo` | Your Dogecoin address, balance, pending, data service |
| `dogesend <address> <doge>` | Send DOGE out of the swap wallet |
| `swapoffer sell_vyrn\|sell_doge <vyrn> <doge>` | Make an offer; returns the offer code |
| `swappreview <offer code>` | What accepting would mean, in plain words |
| `swapaccept <offer code>` | Accept; returns the accept code |
| `swapstart <accept code>` | Maker: start the swap (locks the maker's coins) |
| `swaplist` / `swapget <id>` | Swaps with stage, status, deadlines and events |
| `swapcancel <id>` | Cancel before anything is locked |

Config: `dogeapi`, `dogeapitoken`; `swaptimescale` (regtest only) shortens all
deadlines for tests.

## Tests

- `internal/doge`: RIPEMD-160 vectors, addresses, 500 Bitcoin Core sighash vectors, real signatures, HTLC claim/refund/attack cases.
- `internal/swap`: unit tests.
- `contrib/e2e-swap.sh`: two nodes and a simulated Dogecoin network (`contrib/fakedoge`, enforcing scripts, fees, dust, double spends and the median-time rule for timelocks). It covers both directions, bad codes, a taker who disappears before locking, and a maker who disappears after the taker locked (both refund).

**Not yet tested against the live Dogecoin network.** Try a small amount first
(for example 1–2 VYRN for 10–20 DOGE) between two wallets you control.
