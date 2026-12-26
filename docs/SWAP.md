# Atomic swaps: VYRN ⇄ DOGE, LTC, DASH, BCH, XRP, XLM, USDC, ETH

Two people trade VYRN for Dogecoin (0.22.1), Litecoin or Dash (0.22.3),
Bitcoin Cash or XRP (0.22.4), Stellar (0.22.5), or USDC and ETH on Base
(0.23.0) directly, without an exchange or a middleman. From 0.23.0, anyone
with a Base wallet (Coinbase Wallet, MetaMask, Rabby…) can also buy VYRN on
the **swap offer board** at vyrionnet.com/swap (see "Base" below).
Each side locks coins on its own chain, under the same SHA-256 hash:

- VYRN goes in a hash lock ([HASHLOCKS.md](HASHLOCKS.md), consensus 7, block 27,500).
- Dogecoin, Litecoin, Dash and Bitcoin Cash go in a standard P2SH HTLC with
  `OP_CHECKLOCKTIMEVERIFY`.
- XRP goes in an XRP Ledger escrow: a PREIMAGE-SHA-256 condition on the same
  hash, with `CancelAfter` at the deadline (see "XRP" below).
- XLM goes in a Stellar escrow account whose only signers are the same hash,
  the receiver's key and a pre-authorized refund (see "Stellar" below).
- USDC and ETH on Base go in the Vyrion swap contract (`VyrionHTLC`, no
  owner, no fees, cannot be changed) under the same hash (see "Base" below).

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

| | Dogecoin | Litecoin | Dash | Bitcoin Cash | XRP | Stellar |
|---|---|---|---|---|---|---|
| Your address starts with | D | L | X | bitcoincash:q | r | G |
| Swap size | 10 – 1,000,000 DOGE | 0.02 – 10,000 LTC | 0.05 – 50,000 DASH | 0.01 – 5,000 BCH | 10 – 1,000,000 XRP | 20 – 5,000,000 XLM |
| Confirmations waited for | 10 up to 10,000 DOGE, 30 up to 100,000, then 60 | 6 up to 50 LTC, 12 up to 500, then 24 | 6 up to 200 DASH, 12 up to 2,000, then 24 | 6 up to 10 BCH, 10 up to 100, then 15 | 1 validated ledger (final) | 1 closed ledger (final) |
| Fee the wallet pays | 1 DOGE/kB (about 0.2–0.4 DOGE a transaction) | 0.0003 LTC/kB | 0.0001 DASH/kB | 2 sat/byte | the ledger's current fee (12 drops normally; a claim about 360; at most 0.05 XRP, a claim at most 1 XRP) | the going rate per operation (100 stroops normally, at most 0.001 XLM) |
| Smallest output (also change) | 1 DOGE | 0.001 LTC | 0.0001 DASH | 0.00001 BCH | – | – |
| Kept on top of a swap | 1 DOGE | 0.001 LTC | 0.001 DASH | 0.0001 BCH | the 0.2 XRP an open escrow holds, and fees | the escrow account's 2.51 XLM (returned), and fees |
| Can send to | D, A, 9 | L, M, 3, ltc1 (not MWEB) | X, 7 | CashAddr (q, p, z, r; with or without `bitcoincash:`), or legacy 1, 3 | r (with an optional destination tag; not X-addresses) | G (with an optional memo; not M-addresses) |
| Data service | BlockCypher | BlockCypher | BlockCypher | public Electrum servers | public XRP Ledger servers | public Horizon servers |
| Settings | `dogeapi`, `dogeapitoken` | `ltcapi`, `ltcapitoken` | `dashapi`, `dashapitoken` | `bchapi` | `xrpapi` | `xlmapi` |

VYRN: from 1 VYRN up to `lockmaxamount` (default 1,000). Confirmations as for
hash locks: 30 up to 100 VYRN, 120 up to 1,000, 360 up to 10,000, otherwise
1,440. A swap by code is limited to 1,000 VYRN whatever `lockmaxamount` says:
larger locks need more confirmations than its deadlines leave time for.
Base locks count confirmations from Base's "safe" head (blocks already
posted to Ethereum).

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
- **CHECKLOCKTIMEVERIFY and median time** are active on all four UTXO coins
  (Litecoin BIP65 at 918,684, CSV at 1,201,536; Dash BIP65 at 619,382, CSV at
  622,944; Bitcoin Cash BIP65 at 388,381, CSV at 419,328).
- **Bitcoin Cash** (Bitcoin Cash Node): CashAddr prefix `bitcoincash`, legacy
  versions 0/5, minimum relay fee 1,000 sat/kB, dust relay fee 1,000.
  Signatures must use SIGHASH_FORKID: a BIP143-style hash that includes the
  amount being spent. The wallet signs that way and checks it against all
  1,000 of Bitcoin Cash Node's signature-hash test vectors.

The wallet pays well above each minimum fee, so swap transactions confirm
promptly.

## XRP

XRP has accounts instead of coin outputs, and the XRP Ledger has escrow
built in. A swap's XRP lock is an **EscrowCreate** from the side that pays
XRP to the side that receives it:

- `Condition`: PREIMAGE-SHA-256 over the swap's 32-byte secret, the same
  hash as the VYRN lock;
- `CancelAfter`: the swap's deadline (26 h for the offer maker's lock, 12 h
  for the taker's);
- no `FinishAfter`, and no destination tag.

The receiver claims with **EscrowFinish**, giving the secret as the
fulfillment. This publishes the secret, and the other wallet reads it from
the ledger. After `CancelAfter`, the payer takes the XRP back with
**EscrowCancel**. Before locking its own coins, each wallet checks the other
side's escrow in the validated ledger: payer, receiver, amount, condition,
deadline, and no FinishAfter or destination tag.

XRP rules to know:

- **Activation:** an XRP address only exists once it holds the account
  reserve (1 XRP as of 2024; the wallet reads the current value from the
  ledger). An escrow can only pay an address that exists. So a wallet that
  will *receive* XRP in a swap must be activated first, and the wallet says
  so before an offer or accept. The first payment to a new address must be
  at least the reserve.
- **Owner reserve:** each open escrow holds 0.2 XRP of the payer's balance
  until it is finished or cancelled. "Your coins" shows what is free above
  the reserves.
- **Finality:** a validated ledger is final (about 4 seconds), so one
  validation is enough. There are no block confirmations to wait for.
- **Sending:** `coinsend XRP r… amount tag` takes the destination tag an
  exchange asks for. X-addresses are refused with a note to use the r…
  address and tag.
- **Failed transactions:** the ledger can record a transaction as failed
  (a `tec…` result): it used its sequence number and fee but did nothing
  else. The wallet never counts it as done, and waits 30 minutes before
  signing again, so a lasting problem does not spend fees over and over. It
  also never sends a claim after the deadline or a refund before it, and a
  receiver needs a little XRP above the reserve for the claim fee.
- **Finding the claim:** the wallet reads the escrow owner's history forward
  from the ledger the escrow was made in, page by page, so a busy account
  cannot hide the claim (and its secret).
- **Transactions expire, and are never doubled.** Each XRP transaction has
  the account's sequence number, which can be used once, and a last ledger
  after which it can no longer be applied (about 80 seconds here). A stored
  escrow, claim or refund that expired unapplied is signed again with the
  same sequence. One that was applied stays applied, so nothing is ever
  locked, paid or refunded twice.
- **Amounts:** XRP has 6 decimals, and offers are limited to that.
  Internally the swap keeps every coin in 8-decimal units, so 1 XRP =
  100,000,000 units = 1,000,000 drops.
- **Encoding and signing** use the XRP Ledger's binary format and
  secp256k1. They are checked against ripple-binary-codec's official escrow
  vectors and a real signed EscrowFinish (signature and transaction hash).

## Stellar

Stellar has no escrow object, but its accounts can have several signers
with weights, signers that are a SHA-256 hash (the "signature" is the
preimage), and pre-authorized transactions. A swap's XLM lock is a new
**escrow account** E that the payer creates and funds in one transaction:

1. `CreateAccount` E with the swap amount plus E's reserve (2.5 XLM for its
   minimum balance and 0.01 XLM for the refund fee).
2. `BumpSequence` E to a number chosen in advance: `(current ledger + 120)
   << 32`. The transaction is valid for 60 seconds only, so E is created
   well before that ledger and the bump always applies. Knowing E's
   sequence lets the payer pre-authorize E's refund in the same
   transaction.
3. `SetOptions` on E, three signers:
   - the **refund**, weight 2: a pre-authorized transaction that merges E
     back to the payer, valid only from the deadline on;
   - **hashX** of the swap hash, weight 1;
   - the **receiver's key**, weight 1;

   and E's own key gets weight 0, with all thresholds 2.

The receiver claims with a transaction signed by its key **and** the secret:
a payment of the amount from E to itself, and a merge of E (its reserve) back
to the payer. The claim publishes the secret as one of the transaction's
signatures, and the payer's wallet reads it there. After the deadline the
payer's wallet submits the refund; anyone could.

Why this is safe:

- **The secret alone moves nothing.** Once the payer of the VYRN side claims,
  the secret is public. Every operation on E needs weight 2: the secret
  (1) plus the receiver's signature (1), or the pre-authorized refund (2).
  E's own key has no power left.
- **The payer cannot take it back early.** The only other signer is the
  refund, which the network accepts only from the deadline on.
- **The receiver checks E in full** before locking anything: exactly these
  three signers with these weights, E's own key at 0, thresholds 2/2/2, no
  other entries or sponsorships, enough XLM for the amount plus E's minimum
  balance, and that the pre-authorized refund is exactly a merge to the
  payer at the swap's deadline with E's current sequence number.
- **A refund is only sent when it will apply.** It is E's one
  pre-authorized transaction: if it went into a ledger and failed, its
  sequence number would be used up for good. So the wallet sends it only
  when E's sequence is below the ledger's (the merge rule) and the payer's
  account exists to receive it. The wallet itself never deletes your
  Stellar account.

Stellar rules to know:

- **Activation:** an address exists once it holds the minimum balance (1 XLM
  as of 2024; the wallet reads the base reserve from the ledger). The
  receiver's own account sends the claim and pays its fee, so a wallet that
  will receive XLM in a swap must be activated, with a little extra. The
  first payment to a new address creates it and must be at least 1 XLM.
- **Escrow reserve:** the escrow account holds about 2.51 XLM besides the
  swap. It goes back to the payer with the claim or the refund.
- **Timing:** a claim is possible a few minutes after the lock (once the
  ledger passes E's sequence); swaps take longer than that anyway.
- **Finality:** a closed ledger (about 5 seconds) is final.
- **Sending:** `coinsend XLM G… amount memo` takes the memo an exchange asks
  for: a number (memo id) or a text of up to 28 bytes. Muxed `M…` addresses
  are refused with a note to use the `G…` address and memo.
- **Transactions expire, and are never doubled.** Each transaction has the
  account's sequence number, which can be used once, and a time after which
  it can no longer apply (60 seconds here). One that expired unapplied is
  signed again; one that applied stays applied. A transaction the ledger
  records as failed is not counted as done, and the wallet waits before
  trying again.
- **Amounts:** XLM has 7 decimals (stroops), and offers are limited to that.
  1 XLM = 100,000,000 swap units = 10,000,000 stroops.
- **Keys:** the wallet's Stellar key is an ed25519 key derived from its
  coin key, so the recovery phrase covers it. E's key is derived from the
  payer's key and the swap, and has no power once E is set up.
- **Encoding and signing** use Stellar's XDR and ed25519. They are checked
  byte for byte against signed transactions from the Stellar Go SDK's own
  tests (create account, payment, merge, bump sequence, signers, hashX,
  pre-authorized transactions) and against the escrow transactions built
  with the SDK's own XDR types.

## Base: USDC and ETH

Base is Coinbase's Ethereum layer 2. 0.23.0 swaps VYRN against **USDC on
Base** (Circle's native USDC) and **ETH on Base**, two ways:

1. **By code**, like every other coin: Wallet → Atomic Swap → USDC or ETH.
2. **On the swap offer board** (vyrionnet.com/swap): a seller publishes a
   standing offer from the Vyrion wallet; buyers open the page in any Base
   wallet and buy VYRN without installing anything but needing a Vyrion
   address to receive the VYRN.

### The contract

`node/contrib/base/src/VyrionHTLC.sol` (Solidity 0.8.24, about 130 lines):

- `lock(receiver, token, amount, hash, expiry)`: token is ETH (zero address)
  or the USDC address fixed at deployment, nothing else. The expiry must be
  in the future and at most 7 days away. For USDC the contract checks it
  received exactly `amount` (a token that charges fees is refused).
- `claim(id, secret)`: before the expiry, with `sha256(secret) == hash`.
  Anyone may send it; the coins always go to the receiver. The secret is
  stored on chain (`secrets(id)`) and in the `Claimed` event.
- `refund(id)`: from the expiry on. Anyone may send it; the coins always go
  back to the sender.
- The lock id is `keccak256(abi.encode(sender, receiver, token, amount, hash,
  expiry))`, so the other side can compute it from the swap's terms and
  read the lock with `locks(id)`.
- No owner, no admin, no pause, no upgrade, no fee. Reentrancy cannot pay
  twice: the state changes before any transfer.
- Build: solc 0.8.24, optimizer 200 runs, EVM cancun, metadata hash off. The
  wallet carries the expected runtime bytecode and refuses to use a contract
  address whose code differs from it byte for byte (with the USDC address
  filled in).

### What the wallet does

- One Base address per wallet, made from the recovery phrase; USDC and ETH
  share it. **Base fees are paid in ETH**, so keep a little ETH (about 0.0005)
  there even to move USDC.
- Transactions are EIP-1559 (type 2), signed in the wallet (RFC 6979, low S),
  with the fee cap at twice the base fee plus the tip; the wallet refuses to
  pay more than 0.003 ETH for one transaction. It estimates gas first and
  never sends a transaction that would revert. A stuck transaction is
  re-sent with a 25% higher fee.
- USDC: approve exactly the amount, then lock.
- Confirmations: USDC 10 blocks up to 1,000, 60 up to 25,000, then 300;
  ETH 10 up to 0.5, 60 up to 10, then 300 (a Base block is 2 seconds).
- Swap sizes: 5 to 250,000 USDC (6 decimals), 0.002 to 50 ETH.
- Claims are never sent once the next block could be at or past the expiry;
  refunds only once the latest block's time has passed it.
- `coinsend USDC|ETH 0x… amount` refuses contract addresses (coins sent to a
  contract are often lost).
- Data: public Base RPC servers (mainnet.base.org, publicnode, llamarpc), or
  `baseapi=` with your own (comma-separated).
- The mainnet contract: `0x81256D06A56906deacF585B43dB0a45B44E65c15`
  (https://basescan.org/address/0x81256D06A56906deacF585B43dB0a45B44E65c15#code, source verified).
  Built into 0.23.0; `basecontract=` overrides it (wallets still check the
  code), `baseapi=` sets RPC servers, `baseusdc=` is for test networks only.

### The swap offer board

- **Seller** (Vyrion wallet, Swap page → "Sell on the offer board", or
  `boardpublish USDC 0.25 20 1000`): price per VYRN, smallest purchase, total
  for sale, buyers at once (1–20), hours the offer stays up. The offer is
  signed with the seller's Vyrion address. The wallet must stay running and
  unlocked while the offer is up, with a little ETH at its Base address.
- **Buyer** (vyrionnet.com/swap, any Base wallet):
  1. Picks an offer, enters the amount and a Vyrion address, and signs a
     message (EIP-191; no transaction, no fee) naming offer, amount, price,
     Vyrion address and paying address.
  2. The seller's wallet sees the purchase within about 15 seconds and
     checks it itself (signature, amounts, that the buyer holds the coins).
     It locks the VYRN for the buyer's Vyrion address.
  3. Once that lock has its confirmations, the page lets the buyer pay:
     approve (USDC) and lock in the contract, for the seller's Base address,
     under the same hash. Deadlines grow with the purchase, so its
     confirmations always fit: up to 100 VYRN the buyer can pay until 1 hour
     after the start, the payment expires after 2.5 hours and the VYRN lock
     after 6.5 hours; up to 1,000 VYRN about 2.5 h / 4 h / 8 h (the page
     shows the exact times). Before enabling payment the board checks the VYRN lock:
     right address, amount and hash, confirmed, and lasting at least 3 hours
     past the payment's expiry; the page checks the contract and terms again.
     Smart wallets (the Base app with a passkey, Safe, ...) sign with
     ERC-1271, or ERC-6492 before first use; the board and the seller's
     wallet check those on Base, read-only (`VyrionSigCheck`, never
     deployed, run inside eth_call). From such wallets the page pays in one
     confirmation (approve + pay, EIP-5792) when the wallet supports it.
  4. The seller's wallet claims the payment, which publishes the secret, and
     then sends the claim of the buyer's VYRN lock itself (anyone may; the
     VYRN can only go to the buyer). The page can also ask the board to send
     it, and shows the `claimlock` command for doing it by hand.
  5. If the seller never claims, the page offers **Refund** once the payment expires.
- The board (`swapboard=1` on the node that serves the explorer) holds no
  coins and no keys; it relays signed offers and purchases. Limits: one
  purchase in progress per buyer, 5 purchases per IP an hour, 10 offers per
  seller, 500 in all; purchases are kept three days. With `swapboardclaim=1` it
  also sends buyers' VYRN claims from its node's wallet if a seller's wallet
  does not.
- Settings: `swapboard`, `swapboardclaim` (board node); `swapboardurl`
  (seller's wallet; default https://vyrionnet.com on mainnet, `off` for none).
- API: `GET /api/v1/board/info`, `/offers`, `/take/{id}`, `/takes?maker=`;
  `POST /api/v1/board/offer`, `/withdraw`, `/quote`, `/take`, `/update`,
  `/take/{id}/claim`.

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
  - Bitcoin Cash uses Electron Cash's public Electrum servers by default
    (TLS; certificates must be valid). `bchapi=electrum:host:port,…` picks
    others, and `bchapi=https://…` uses a Blockbook server.
  - XRP uses the public XRP Ledger servers (xrplcluster.com, s1/s2.ripple.com)
    by default. `xrpapi=https://…,https://…` picks others, for example your
    own `rippled`.
  - Stellar uses the public Horizon servers of the Stellar Development
    Foundation and LOBSTR by default. `xlmapi=https://…,https://…` picks
    others, for example your own Horizon.
  - **What the service is trusted for.** The wallet signs locally, so a
    service never holds or redirects your keys. It checks every transaction
    it builds, and every transaction of the other side it is shown (amount,
    script or escrow terms, hash). But the wallet relies on the service to
    say *whether* the other side's lock really exists and is confirmed. A
    dishonest service working together with the other person could claim a
    lock exists when it does not. The wallet would then lock its own coins,
    and the other person could take them. This only matters when the other
    person locks the other coin first (you sell VYRN to an offer maker who
    pays in DOGE, LTC, DASH, BCH, XRP or XLM). For large swaps of that kind, point
    the setting at a server you run yourself or trust. VYRN locks are always
    checked by your own node.
- **The wallet only makes legacy transactions** (P2PKH and P2SH). These are
  standard on all four UTXO coins; Dogecoin, Dash and Bitcoin Cash have no
  SegWit. It still reads Litecoin SegWit transactions, since coins sent to
  you may come in one, and Litecoin can pay `ltc1…` addresses.
- **The HTLC script** is the usual one (as in decred/atomicswap):
  `OP_IF OP_SIZE 32 OP_EQUALVERIFY OP_SHA256 <hash> OP_EQUALVERIFY OP_DUP OP_HASH160 <claimer> OP_ELSE <locktime> OP_CHECKLOCKTIMEVERIFY OP_DROP OP_DUP OP_HASH160 <refunder> OP_ENDIF OP_EQUALVERIFY OP_CHECKSIG`.
  The wallet's own script interpreter checks every spend before it is
  broadcast.

## Codes and versions

- **Dogecoin swaps** use version-1 codes, exactly as in 0.22.1. 0.22.1,
  0.22.2 and 0.22.3 wallets can swap DOGE with each other.
- **Litecoin, Dash, Bitcoin Cash, XRP and Stellar swaps** use version-2 codes that
  name the coin. An older wallet refuses them with "made by a newer wallet:
  update this wallet", or "update this wallet" for a coin it does not know.
  It can never mistake one for a Dogecoin code. Both people need 0.22.3 for
  LTC and DASH, 0.22.4 for BCH and XRP, 0.22.5 for XLM, and 0.23.0 for USDC
  and ETH.
- An accept code must name the same coin as its offer. Both sides' addresses
  must be plain key addresses of that coin's network.

## RPCs

| RPC | What |
|---|---|
| `coininfo ( "coin" )` | Address, balance (XRP, XLM: free above the reserve or minimum balance), pending, limits and data service for each coin (or one) |
| `coinsend "coin" "address" amount ( tag_or_memo )` | Send DOGE, LTC, DASH, BCH, XRP, XLM, USDC or ETH out of the wallet (XRP destination tag; XLM memo, a number or up to 28 bytes of text) |
| `dogeinfo`, `dogesend "address" amount` | The same for Dogecoin (0.22.1 names) |
| `swapoffer "sell_vyrn\|buy_vyrn" vyrn amount ( "coin" )` | Make an offer (coin DOGE by default; `sell_doge`, `sell_ltc`, `sell_dash`, `sell_bch`, `sell_xrp`, `sell_xlm` also work). Returns the offer code |
| `swappreview "offer code"` | What accepting would mean, in plain words |
| `swapaccept "offer code"` | Accept; returns the accept code |
| `swapstart "accept code"` | Maker: start the swap (locks the maker's coins) |
| `swaplist` / `swapget "id"` | Swaps with coin, stage, status, deadlines and events |
| `swapcancel "id"` | Cancel before anything is locked |
| `boardpublish "USDC\|ETH" price vyrn_min vyrn_max ( max_open hours )` | Sell VYRN on the swap offer board |
| `boardoffers` / `boardwithdraw "id"` | This wallet's board offers; take one off the board |

Config: `dogeapi`, `dogeapitoken`, `ltcapi`, `ltcapitoken`, `dashapi`,
`dashapitoken`, `bchapi`, `xrpapi`, `xlmapi`, `baseapi`, `basecontract`,
`baseusdc` (test networks), `swapboardurl`, `swapboard`, `swapboardclaim`. The test-only setting `swaptimescale` (regtest only) shortens
all deadlines.

## Tests

- **`internal/altcoin`:**
  - RIPEMD-160 vectors and 500 Bitcoin Core sighash vectors
  - real signatures and HTLC claim/refund/attack cases
  - official bech32/bech32m vectors (BIP 173/350)
  - every coin's address prefixes, checked against an independent encoder
  - SegWit parsing against Bitcoin Core's vectors
  - Litecoin and Dash payments and contract spends
  - Bitcoin Cash: all 1,000 of Bitcoin Cash Node's signature-hash vectors
    (FORKID and legacy), its CashAddr vectors, FORKID signing (a wrong
    amount or a legacy signature fails), and the Electrum client against a
    local TLS server (an untrusted certificate is refused)
  - XRP: ripple-binary-codec's EscrowCreate/EscrowCancel/EscrowFinish
    encodings, a real signed EscrowFinish (signature and hash), signing
    and tampering, conditions and fulfillments, addresses
  - Stellar: signed envelopes from the Stellar Go SDK's tests, the escrow
    transactions against the SDK's own XDR types, StrKey vectors, memos,
    amounts
  - the transaction parsers against truncated, corrupted and hostile input
    (zero outputs, lengths near the integer limit): an error, never a crash
  - Base: Keccak-256, RLP and EIP-1559 signing checked against 400 signed
    transactions and 259 accounts from ethers.js; EIP-55, EIP-191, ABI
  - Base contract: the real bytecode on a built-in EVM (`basetest`): ETH and
    USDC lock, claim and refund, bad terms, fee-charging and frozen tokens,
    reentrancy, each failure's custom error; and Foundry (`contrib/base`):
    unit, fuzz (2,000 runs) and invariant tests, plus the wallet's own code
    against anvil (`anvil-check.sh`)
- **`internal/swap`:**
  - codes, deadlines and amount limits for each coin
  - version-1 codes stay Dogecoin and 0.22.1-compatible
  - coin mix-ups between offer and accept are refused
  - the Base engine against the simulated chain: USDC lock/claim/secret,
    ETH refund, refunds finishing (also when someone else sends them), wrong
    contract or chain refused, a stuck transaction re-sent and adopted
  - the offer board end to end (`boardlink_test.go`): publish, a buyer's
    signed purchase, the seller's lock, the buyer's Base lock, the claim and
    the buyer's VYRN; a buyer who cannot pay is refused before anything is
    locked; `internal/board`: forged offers, updates and secrets refused,
    the pay check
  - the XRP engine against a simulated ledger: escrow checks, finding the
    claim behind 450 later transactions, the claim-fee rule, deadlines, and
    backing off after a failed result
  - the Stellar engine against a simulated network: lock, claim, secret,
    refund (and no refund that could fail), the escrow checks (wrong
    deadline, payer, hash, amount, signers or thresholds), that the secret
    alone or the receiver alone cannot move the escrow, expired locks signed
    again, adopting a lock after a crash, failed claims, sending with memos
- **`contrib/e2e-swap.sh`:** two nodes and simulated networks:
  - `contrib/fakedoge -coin` for Dogecoin, Litecoin, Dash and Bitcoin Cash
    enforces scripts, fees, each coin's dust limit, double spends, the
    median-time rule for timelocks, and FORKID signatures;
  - `contrib/fakexrpl` for the XRP Ledger enforces signatures, sequences,
    last-ledger expiry, fees, reserves, activation and escrow rules;
  - `contrib/fakehorizon` for Stellar enforces signatures and signer
    weights (ed25519, hashX, pre-authorized), thresholds, sequences, time
    bounds, fees, minimum balances and the merge rules.

  The test covers:
  - DOGE both ways, VYRN→LTC, DASH→VYRN, VYRN→XRP, XRP→VYRN, VYRN→BCH,
    VYRN→XLM and XLM→VYRN
  - sending LTC to a bech32 address, DASH, BCH (with and without its
    prefix), XRP with a destination tag and XLM with memos; the activation
    rules
  - bad codes
  - a taker who disappears before locking
  - a maker who disappears after the taker locked (the DOGE, LTC, XRP and
    XLM locks all refund)
- **`contrib/e2e-base.sh`:** two nodes, one serving the explorer with the
  offer board, and `contrib/fakebase` (the real contract on the built-in EVM,
  a block a second). VYRN→USDC and ETH→VYRN by code; Base sends (contracts
  and bad addresses refused); the offer board bought from a real browser
  (Chromium with a Base wallet announced over EIP-6963:
  `contrib/base/e2e-browser.py`), once with USDC and once with ETH; a USDC
  lock refunded when the other side disappears; no Base transaction may
  revert.

**Try small amounts first on a coin's live network** between two wallets you
control. For example: 1 VYRN for 0.05 LTC, 0.1 DASH, 0.01 BCH, 10 XRP or
20 XLM, 5 USDC or 0.002 ETH.
