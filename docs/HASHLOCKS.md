# Hash locks (from block 27,500, release 0.22.0)

A hash lock holds VYRN on chain until one of two things happens:

- **Claim**: anyone shows the *secret* whose SHA-256 is the lock's hash. The
  coins go to the lock's **claim address** (always that address, whoever
  sends the claim).
- **Refund**: once the lock has **expired**, the coins go back to its
  **refund address** (again, whoever sends it).

This is the building block for atomic swaps with Litecoin, Dogecoin, Bitcoin
and other chains with hash time-locked contracts (HTLCs), for payment
channels and for escrow-like exchange flows.

## The rules (consensus)

| Rule | Value |
|---|---|
| Hash | SHA-256 of a secret of exactly **32 bytes** |
| Expiry | a block height **and** a time (unix seconds). The lock expires only when **both** have passed: height ≥ expiry height **and** the chain's median time past (median of the last 11 block times) ≥ expiry time |
| Claim | only before expiry, with the right secret |
| Refund | only after expiry |
| Expiry range (mainnet) | 30 blocks and 30 minutes at least; 1,051,200 blocks and 2 years at most |
| Smallest lock | 0.01 VYRN |
| Fee of a claim or refund | paid **out of the lock** (it must be less than the lock), so the sender needs no balance; a claim can be sent from a brand-new empty wallet, or by a watchtower |
| Records | every lock stays in the chain state with its status; a claimed lock shows the secret |

Claim and refund can never both be valid at the same moment, and a lock
can be resolved only once.

**Why height and time:** the time part guarantees a minimum *wall-clock*
duration even if blocks come fast (a burst of hash power); the height part
guarantees a minimum number of blocks even if miners push timestamps forward
(limited to 5 minutes ahead anyway). With both required, a lock can only
expire **later** than planned, never sooner. The honest flip side: if the
network stalls (no blocks), a refund also waits until enough blocks are mined.

## Wallet RPCs

| Method | What |
|---|---|
| `createsecret` | a new 32-byte secret and its hash. Derived from the wallet seed, so the wallet backup recovers it; `claimlock` finds it by itself |
| `createlock "claim_address" amount "hash" hours ( "refund_address" allow_large )` | lock coins; expiry is `hours` from now in both time and blocks. Paid from one address. Refund address defaults to your first address |
| `claimlock "lock_id" ( "secret" force )` | claim (secret looked up in the wallet if omitted). Refused with fewer than 10 blocks **and** 15 minutes left before expiry unless `force=true` (see below) |
| `refundlock "lock_id"` | refund an expired lock |
| `getlock "lock_id"` | status (`pending`, `active`, `expired`, `claimed`, `refunded`), amounts, addresses, hash, expiry, blocks/seconds left, confirmations and the confirmations **recommended for its value**, warnings, the secret once claimed |
| `listlocks ( "address" include_resolved )` | locks involving this wallet or an address |

The lock id is the txid of the transaction that created it. Public API:
`GET https://vyrionnet.com/api/v1/lock/{lock_id}`.

### Built-in safety

- **Value cap.** One lock above `lockmaxamount` (default 1,000 VYRN, set in
  `vyrion.conf`) is refused unless `allow_large=true` is passed.
- **Confirmations scaled to value.** Vyrion is a young proof-of-work chain
  with modest hash power, and someone with enough hash power could rewrite
  recent blocks. `getlock` recommends waiting, before acting on a lock (for
  example before locking coins on the other chain):

  | Lock amount | Recommended confirmations |
  |---|---|
  | up to 100 VYRN | 30 (≈ 30 min) |
  | up to 1,000 VYRN | 120 (≈ 2 h) |
  | up to 10,000 VYRN | 360 (≈ 6 h) |
  | above | 1,440 (≈ 1 day), and consider splitting the trade |

- **Late claims refused.** Broadcasting a claim makes the secret public. If
  that claim were mined after expiry, the creator could refund here *and* use
  the secret on the other chain. The wallet refuses a claim this close to
  expiry unless forced.
- **Revealed hashes refused.** `createlock` refuses a hash whose secret was
  already revealed by an earlier claim.
- **Secrets never reused.** `createsecret` skips any hash already used in a
  lock on chain.
- **Not counted as income.** A lock to your address is shown as "claimable by
  you" and is *not* in your balance or pending income until you claim it.

## Atomic swap with Litecoin or Dogecoin

The wallet does all of this by itself for Dogecoin (from 0.22.1), Litecoin and Dash (from 0.22.3), Bitcoin Cash and XRP (from 0.22.4; XRP uses an XRP Ledger escrow), and Stellar (from 0.22.5; an escrow account): Wallet → Atomic Swap, two copy-paste codes; see [SWAP.md](SWAP.md). This section describes the manual steps, for other coins or your own tools.

Two people, **Alice** (has VYRN, wants LTC) and **Bob** (has LTC, wants VYRN).
The party who makes the secret is the **initiator**; here Alice.

1. Alice: `createsecret`, and sends Bob only the **hash**.
2. Alice locks VYRN to Bob's Vyrion address:
   `createlock <Bob's V address> 100 <hash> 48`, a **48-hour** expiry.
3. Bob checks the lock with `getlock <lock_id>`: claim address is his,
   amount and hash are right, `status` is `active`, and he waits for
   `confirmed_enough: true` (the recommended confirmations for the amount).
4. Bob locks LTC in an HTLC to Alice's LTC key with the same hash and a
   **24-hour** time lock (template below).
5. Alice waits for enough LTC confirmations, then claims the LTC with the
   secret. The secret is now public on the Litecoin chain.
6. Bob reads the secret from Alice's LTC claim and runs
   `claimlock <lock_id> <secret>` on Vyrion **well before** the 48 hours end.

If anyone stops halfway, both get refunds after their time locks.

### Timeout ordering (the rule that makes it safe)

- The **initiator's** lock (made first, by the secret holder) must expire
  **later** than the responder's: here 48 h on Vyrion against 24 h on LTC.
- Leave at least **12 hours** between the two expiries (ideally the
  initiator's is twice the responder's), so the responder has time to see
  the secret and get a claim mined even with slow blocks or fee spikes.
- The responder should never lock while the initiator's lock has less time
  left than his own lock plus that margin.
- Use **time-based** locks on the other chain too (unix time, not block
  heights), so both sides measure the same clock. Note that LTC/DOGE also
  compare against their median time past, which lags real time a little
  (≈ 30 min on LTC, ≈ 10 min on DOGE).

### HTLC script for Litecoin / Dogecoin (P2SH or P2WSH)

```
OP_IF
    OP_SIZE 32 OP_EQUALVERIFY
    OP_SHA256 <32-byte hash> OP_EQUALVERIFY
    OP_DUP OP_HASH160 <claimer pubkey hash>
OP_ELSE
    <unix expiry time> OP_CHECKLOCKTIMEVERIFY OP_DROP
    OP_DUP OP_HASH160 <refund pubkey hash>
OP_ENDIF
OP_EQUALVERIFY OP_CHECKSIG
```

- **`OP_SIZE 32 OP_EQUALVERIFY` is required.** Vyrion accepts only 32-byte
  secrets. Without that check the other side could make a hash of a longer
  secret, claim on the other chain with it, and leave you unable to claim on
  Vyrion. Never accept an HTLC that lacks it.
- The expiry must be a unix time (any value ≥ 500,000,000 is read as a time
  by `OP_CHECKLOCKTIMEVERIFY`), and the refund transaction must set
  `nLockTime` to at least that value and a non-final input sequence.
- The hash function must be **SHA-256** (not HASH160 or RIPEMD-160).
- Try the whole flow with small amounts first (or on testnet).

## For exchanges and explorers

- A lock is a new transaction kind, `hashlock`, with `lock_op` `create`,
  `claim` or `refund`.
- A **create** does **not** pay anybody: its `to` is empty and the would-be
  receiver is in `claim_address`. Do not credit it as a deposit.
- A **claim** or **refund** pays real coins: `to` is the address paid and
  `amount` what it received (the lock less the fee). In the wallet's
  `listtransactions` they appear as `lock-claim` / `lock-refund`.
- If you credit deposits only from `kind == "transfer"` and category
  `receive`, nothing changes for you; claims to a deposit address stay on that
  address (visible in its balance) until swept.
- Coins in an open lock still belong to users: supply figures are unchanged
  (circulating = minted).
