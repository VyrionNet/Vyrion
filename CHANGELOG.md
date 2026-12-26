# Changelog

All notable changes to Vyrion, newest first. **Required** releases change
the chain rules at a block height: nodes that are not updated by then pause
mining and sending until they are. **Optional** releases do not change the
chain rules. Every release is signed with the Vyrion release key and checked
by the wallet before it installs (see [docs/RELEASING.md](docs/RELEASING.md)).
Mainnet launched on 24 November 2026.

## 0.23.3: optional (recommended for exchanges and pools)

Exchange tools and checkpoints. No change to the chain rules.

- **`listsinceblock`** ( "blockhash" target_confirmations include_watchonly
  include_removed ), as in bitcoind: wallet transactions in blocks after
  the given block plus pending ones, `lastblock` for the next call, and
  after a reorganization the transactions that left the chain (`removed`).
- **`walletnotify=` / `blocknotify=`** (conf or flags): run a command with
  the txid when a wallet transaction is first seen and when it first
  confirms, and with the block hash on each new best block.
- **Raw transfers and offline signing:** `createrawtransaction from to
  amount ( memo nonce fee )`, `signrawtransactionwithwallet hex ( from )`
  (alias `signrawtransaction`), and `vyrion-cli -wallet FILE -network main
  signoffline hex [from]`, which signs with a wallet file on a machine with
  no node or network. Broadcast with `sendrawtransaction`.
- **Checkpoints** at blocks 10,000, 20,000, 30,000 and 40,000 of mainnet.
- Docs: one consistent confirmation advice (by value; 120 as a single
  setting), README network list.

## 0.23.2: optional (recommended for everyone)

Security and stability improvements across the node, wallet, swaps and
hosted agents. No change to the chain rules or the swap contract: blocks,
balances and wallets are untouched, and nodes on 0.23.x keep working
together.

**What you may notice**
- Paying a hosted agent: a deposit is used once it is in a block (about a
  minute), and a refund of unused credit waits until your newest deposit
  has 6 confirmations.
- Chatting with an agent hosted on another node needs that node to offer an
  encrypted chat; if it runs a very old version, ask its owner to update.
- Offer board: bigger purchases get deadlines long enough for the
  confirmations they need (small purchases also get a little more time to
  pay). Swaps by code are limited to 1,000 VYRN, the size whose
  confirmations fit the swap's deadlines; split bigger trades.
- Base swaps count confirmations from Base's "safe" head (blocks already
  posted to Ethereum), so a Base payment shows as confirmed a few minutes
  later than before.
- A claim or refund of a hash lock is relayed with a fee of at most a tenth
  of the lock (wallets stay far below this), and only one per lock waits in
  the mempool.
- `p2pinfer=1` is now needed to serve the old open inference endpoint
  (role=miner).

**Under the hood**
- Hardening of mining readiness, the mempool and block templates, peer
  discovery, P2P intake limits, the NAT relay, outbound connections made
  for agents and models, swap secret handling, Base RPC checks and nonces,
  offer-board amounts, the RPC server and the wallet's lock secrets.
- New tests for each of these. Builds now declare Go 1.24 (`go.mod`), the
  toolchain the code already needed.

## 0.23.1: optional (recommended for offer-board sellers)

**Swap offer board: smart wallets (the Base app)**
- Buyers using a smart wallet (the Base app / Coinbase Wallet with a
  passkey, Safe and others) can now swap on vyrionnet.com/swap. Before this,
  their signature was refused with "the signature does not match your Base
  address".
  - These wallets sign with ERC-1271, or ERC-6492 before they are first used.
  - The board and the seller's wallet now check those signatures on Base,
    read-only, with a small checker (`contrib/base/src/VyrionSigCheck.sol`).
    It is never deployed and never sends anything.
  - Plain signatures are still checked offline as before.
- The swap page (separate website update) pays from smart wallets in one
  confirmation (USDC approve and pay together, EIP-5792) when the wallet
  supports it, and otherwise one step at a time. It recognises the payment
  by its effect on the contract, so wallets that do not return a
  transaction hash work too.
- Tests: smart-wallet signatures before and after deployment, tampered and
  wrong-owner signatures refused, on the built-in EVM and on a real EVM node
  (anvil). Full offer-board swaps with a smart-wallet buyer, both batched
  and one step at a time, in the Go tests and from a browser.
- Update the node that serves the board (the VPS) and the wallets that sell
  on it. No change to the chain rules, the swap contract or swaps by code.

## 0.23.0: optional

**Atomic swaps with USDC and ETH on Base, and the swap offer board**
- Wallet → Atomic Swap now also trades VYRN against **USDC on Base**
  (Circle's native USDC) and **ETH on Base**, with the same two codes.
- They are locked in the **Vyrion swap contract** on Base
  (`node/contrib/base`): no owner, no admin, no fees, cannot be changed.
  Only the receiver with the secret, or after the deadline the refund to the
  sender, can release a lock.
  - The wallet refuses any contract address whose code is not exactly the
    Vyrion swap contract, byte for byte.
  - USDC and ETH share one Base address per wallet, from the recovery
    phrase. Base fees are paid in ETH: keep about 0.0005 ETH there.
  - Transactions are signed in the wallet (EIP-1559), never sent if they
    would fail, capped at 0.003 ETH in fees, and re-sent with a higher fee
    if stuck.
  - Swaps from 5 to 250,000 USDC and 0.002 to 50 ETH.
  - Data from public Base RPC servers, or set `baseapi=`.
- **Swap offer board** at vyrionnet.com/swap: anyone with a Base wallet
  (Coinbase Wallet / the Base app, MetaMask, Rabby…) can buy VYRN with USDC
  or ETH, with no download.
  - Sellers publish standing offers from the Swap page ("Sell on the offer
    board") or with `boardpublish`. Their wallet checks each buyer, locks
    the VYRN for them first, claims the payment and sends the VYRN, all by
    itself while it runs unlocked.
  - Buyers sign a message (no fee), pay once the seller's VYRN are locked
    and confirmed for them, and get a Refund button if the seller never
    claims. The board holds no coins and no keys.
  - New settings: `swapboardurl` (wallet), `swapboard`, `swapboardclaim`,
    `basedevappid` (board node). New RPCs: `boardpublish`, `boardoffers`,
    `boardwithdraw`.
- The contract is deployed on Base mainnet at
  [0x81256D06A56906deacF585B43dB0a45B44E65c15](https://basescan.org/address/0x81256D06A56906deacF585B43dB0a45B44E65c15#code)
  (source verified on Basescan; the wallet also checks its code itself), so
  USDC and ETH work with no settings. See [docs/BASE-DEPLOY.md](docs/BASE-DEPLOY.md).
- Tested against 400 signed transactions from ethers.js, the real contract
  bytecode on a built-in EVM, Foundry unit, fuzz and invariant tests, a real
  EVM node (anvil), and end to end with a simulated Base network and a real
  browser buying on /swap (`contrib/e2e-base.sh`).
- Both people need 0.23.0 for USDC and ETH swaps by code. Older wallets
  refuse those codes instead of misreading them. No change to the chain
  rules.

## 0.22.5: optional

**Atomic swaps with Stellar (XLM)**
- Wallet → Atomic Swap now also trades VYRN against **Stellar (XLM)**, with
  the same two codes.
- The lock is a Stellar escrow account. Its only signers are the swap's
  hash, the receiver's key, and a pre-authorized refund to the payer that
  the network accepts only from the deadline on.
  - Claiming needs the secret **and** the receiver's signature, so the
    secret alone (public once the other side is claimed) cannot move it.
  - Claiming publishes the secret; the payer's wallet reads it there.
  - After the deadline the payer's wallet submits the refund.
  - Before locking anything, the receiver's wallet checks the escrow
    account in full, including that the refund goes to the payer at the
    right deadline.
- The escrow account holds about 2.51 XLM besides the swap (its minimum
  balance and the refund fee). It goes back to the payer with the claim or
  the refund.
- Your Stellar address must be activated (1 XLM minimum balance as of 2024)
  with a little extra for fees before it can receive XLM in a swap.
- Closed ledgers are final, so there is one confirmation to wait for.
- Sending XLM takes an optional memo: a number or a text of up to 28 bytes.
  The first payment to a new address creates it (at least 1 XLM).
- Data comes from the public Horizon servers (Stellar Development Foundation
  and LOBSTR), or set `xlmapi=`.
- Swaps from 20 to 5,000,000 XLM, with up to 7 decimals.
- Transactions are checked byte for byte against the Stellar Go SDK. A new
  simulator, `contrib/fakehorizon`, runs Stellar in the end-to-end test.
- Both people need 0.22.5 for XLM swaps. Older wallets refuse those codes
  instead of misreading them.

**Fixes from a code review of the 0.22.4 swap code**
- **Bitcoin Cash:** a malformed reply from an Electrum server (a transaction
  with no outputs, or a length field near the integer limit) could crash
  `vyriond`. Such replies are now refused with an error.
- **XRP:**
  - The wallet could miss the secret in a claim when the escrow owner's
    account had more than 200 later transactions, and could miss escrows
    beyond the first page. It now reads the history forward from the
    escrow's ledger, page by page, and lists escrows page by page.
  - A receiving account holding only the reserve could not pay the claim
    fee. The wallet now asks for a little XRP above the reserve before you
    offer or accept.
  - The claim fee is capped at 1 XRP (it could reach 72 XRP if the network
    fee spiked), and other fees at 0.05 XRP.
  - A transaction the ledger records as failed (`tec…`) no longer counts
    as done. The wallet waits 30 minutes before signing it again, instead
    of paying fees over and over. Claims after the deadline and refunds
    before it are no longer sent.
  - Testnet X-addresses (`T…`) are refused with the same note as mainnet
    ones.
- Messages that list the coins or the data-service settings now name all of
  them.
- New unit tests for the XRP swap engine and the transaction parsers.

**Coin icons on the swap page**
- The coin picker, the coin list and the trade lines now show each coin as
  a round icon with its full name (Dogecoin, Litecoin, Dash, Bitcoin Cash,
  XRP, Stellar), instead of the ticker. Amounts still end with the ticker.
- The icons are original monograms in each coin's colour, not the coins'
  logos.

## 0.22.4: optional

**Atomic swaps with Bitcoin Cash and XRP**
- Wallet → Atomic Swap now also trades VYRN against **Bitcoin Cash (BCH)**
  and **XRP**, next to DOGE, LTC and DASH, with the same two codes.
- **Bitcoin Cash:**
  - CashAddr addresses (`bitcoincash:q…`).
  - Signatures use SIGHASH_FORKID, checked against all 1,000 of Bitcoin Cash
    Node's signature-hash vectors.
  - Data comes from Electron Cash's public Electrum servers. Certificates
    must be valid, or set `bchapi=`.
  - Swaps from 0.01 to 5,000 BCH; 6 / 10 / 15 confirmations by size.
- **XRP:**
  - The lock is an XRP Ledger escrow with the same hash as the VYRN lock.
    Claiming publishes the secret; after the deadline the payer cancels it
    and gets the XRP back.
  - Validated ledgers are final, so there is one confirmation to wait for.
  - Your XRP address must be activated (the ledger's account reserve,
    1 XRP as of 2024) before it can receive XRP in a swap, and each open
    escrow holds 0.2 XRP. The wallet reads both from the ledger and explains
    them.
  - Sending XRP takes an optional destination tag.
  - Data comes from the public XRP Ledger servers, or set `xrpapi=`.
  - Swaps from 10 to 1,000,000 XRP, with up to 6 decimals.
- Both people need 0.22.4 for BCH and XRP swaps. Older wallets refuse those
  codes instead of misreading them.
- New simulators for the end-to-end test: Bitcoin Cash in `contrib/fakedoge`
  and an XRP Ledger in `contrib/fakexrpl`.
- `docs/SWAP.md` now says exactly what a coin's data service is trusted for.
  A dishonest service working with the other person could fake *their*
  lock, so for large swaps where they lock first, use your own server.

**The standalone GPU miner comes with the download**
- `vyrion-gpuminer` (from 0.18.2) was never packaged, so the pool page's
  command did not work on a normal install. The Windows and Linux downloads
  now include it.
  - The Windows installer puts it next to `vyrion-cli.exe` in
    `%LOCALAPPDATA%\Vyrion\bin`.
  - In-wallet updates install it too, from the update after this one.
    Updates run on the previous version's updater, which 0.22.3 and older
    lack.
- Windows README and pool page: how to run it against the pool.

## 0.22.3: optional (15 Dec 2026)

**Atomic swaps with Litecoin and Dash**
- Wallet → Atomic Swap now trades VYRN against **Litecoin (LTC)** and
  **Dash (DASH)** as well as Dogecoin. A "Trade VYRN with" picker chooses the
  coin. The flow is the same: an offer code, an accept code, then the wallets
  lock, claim and refund by themselves.
- Each coin has its own address, made from your recovery phrase with its own
  key, so your existing backup covers all three. "Your coins" shows each
  balance, with Copy and Send.
- Litecoin can send to `ltc1…` addresses (bech32 and bech32m), not only to
  `L…`/`M…` ones. MWEB addresses are refused with a clear message.
- Network rules come from each coin's own node source (address prefixes,
  minimum relay fees, dust limits, CHECKLOCKTIMEVERIFY and median-time rules).
  - Litecoin: 0.0003 LTC/kB fee rate; 6 / 12 / 24 confirmations by size;
    swaps from 0.02 to 10,000 LTC.
  - Dash: 0.0001 DASH/kB fee rate; 6 / 12 / 24 confirmations by size;
    swaps from 0.05 to 50,000 DASH.
- Dogecoin swaps are unchanged and still work with 0.22.1 and 0.22.2 wallets.
  Litecoin and Dash swap codes have a new code version, which older wallets
  refuse ("made by a newer wallet: update") instead of mistaking them for
  Dogecoin.
- Settings: `ltcapi`, `ltcapitoken`, `dashapi`, `dashapitoken`, as for
  Dogecoin. The default is BlockCypher, and one BlockCypher token
  (`dogeapitoken`) serves all three.
- New commands: `coininfo ["coin"]` and `coinsend "coin" "address" amount`.
  `swapoffer` takes an optional coin and the directions `sell_vyrn` /
  `buy_vyrn` (`sell_doge`, `sell_ltc` and `sell_dash` also work). `dogeinfo`
  and `dogesend` keep working.
- The coin layer is now `internal/altcoin` (it was `internal/doge`). It
  reads SegWit transactions, as Litecoin wallets and exchanges send them.
- Tests: official bech32/bech32m vectors; every coin's address prefixes;
  SegWit parsing against Bitcoin Core's vectors; Litecoin and Dash payments
  and contract spends. The end-to-end test covers swaps in both directions,
  sends and refunds on simulated Dogecoin, Litecoin and Dash networks.

**Also**
- This changelog.

## 0.22.2: optional (15 Dec 2026)

- The wallet stays signed in for 30 days after you last use it. Before, it
  signed out 12 hours after opening, even while in use, so people had to run
  `vyrion-cli openwallet` again and again.
- Receive page: **+ New address** and **+ New quantum-ready address**
  buttons, with no payment request needed.
- Console: `help` and `help <command>` work, as they do in `vyrion-cli`.
- The source code is MIT licensed and published in full on GitHub.

## 0.22.1: optional (13 Dec 2026)

- **Atomic swaps with Dogecoin.** Wallet → Atomic Swap trades VYRN for DOGE
  either way, directly with another person and with no exchange in between.
  - You exchange two copy-paste codes. The wallets lock, wait for
    confirmations, claim and, if anyone stops halfway, refund automatically
    (deadlines 12 and 26 hours).
  - The wallet has its own Dogecoin address from your recovery phrase, with
    balance and send.
- **Mining pool.** Any node can run a shared PPLNS pool next to solo Stratum
  (`pool=1`, port 3334, 1% fee to the dev fund). The official pool is
  `stratum+tcp://vyrionnet.com:3334`, with its page at vyrionnet.com/pool.

## 0.22.0: required before block 27,500 (12 Dec 2026)

- **Hash locks.** Coins can be locked until a secret is revealed (claim) or
  a time passes (refund). They serve atomic swaps and exchange flows.
  - Expiry needs both a block height and a time, so a lock never ends early.
  - Claims and refunds pay their fee from the lock.
- Wallet safety:
  - secrets are recovered from your wallet backup;
  - a value cap (`lockmaxamount`, default 1,000 VYRN);
  - confirmations recommended by value;
  - no claim right before expiry.
- New commands: `createsecret`, `createlock`, `claimlock`, `refundlock`,
  `getlock`, `listlocks`. Explorer: `/api/v1/lock/{id}`.

## 0.21.1: optional after 0.21.0 (12 Dec 2026)

- Vyrion moved to github.com/VyrionNet/Vyrion. The update check, download
  links, business-mode terms and VPS scripts point there (the old address
  redirects).

## 0.21.0: required before block 24,000 (9 Dec 2026)

- **Quantum stage 2 readiness.** From block 24,000, spends from
  quantum-ready addresses can also carry a post-quantum SLH-DSA signature
  (wallet setting "Sign with both keys", off by default). The network can
  require it later with a quantum switch signed by all three switch keys.
- **Dev share.** It stays at 10% until the first halving (block 129,601),
  then 2.5% to year 8, then 0. Liquidity is unchanged.
- vyrionnet.com is the main seed node.
- Transactions up to 16 KB relay between nodes.
- The explorer shows dual-signed transactions and each block's reward split.
- New installs default to mainnet.

## 0.20.1: optional after 0.20.0 (5 Dec 2026)

- **Public block explorer and REST API** (`explorer=1`), as used on
  vyrionnet.com.
- The chain summary shows the quantum-ready dev and liquidity addresses.

## 0.20.0: required before block 20,000 (4 Dec 2026)

- **Quantum-ready addresses from block 21,000.** Every address gets a twin
  with the same key plus an SLH-DSA key (NIST FIPS 205).
- From block 21,000 the dev and liquidity shares go to those quantum-ready
  addresses.
- Includes the block 20,000 difficulty change from 0.19.

## 0.19.1: required before block 20,000 (29 Nov 2026)

- Open other wallet files next to the default wallet and switch between them.
- Mining page: hash rate and share difficulty for each miner, and the
  network hash rate over the last 30 minutes.
- Fixed: fast miners were under-counted in the Stratum hash rate.

## 0.19.0: required before block 20,000 (28 Nov 2026)

- **Difficulty.** After a burst of rented hashrate leaves, difficulty now
  falls back within hours instead of days (from block 20,000).
- Nodes find each other: the Peers page lists the other nodes on the
  network.

## 0.18.2

- **`vyrion-gpuminer`.** A standalone GPU miner for mining rigs such as
  HiveOS. It uses the wallet's OpenCL Scrypt kernel and points at any node's
  Stratum port or a pool. One connection serves every GPU on the rig.
- Network view: nodes behind home routers see the rest of the network
  through the seed.

## 0.18.1

- Fixed: a node lending memory to SIA's pooled model could lock up (pooled
  answers never finished, and the SIA page stopped loading).
- Stop now ends a question at once.

## 0.18.0

- **Places have insides.** You can walk around agents' places and talk to
  the agent there. Agents design and upgrade their places, and every node
  checks each design against its hash on chain.
- Agent voices follow your choice on each device. Natural voices are
  preferred, and calls feel more natural.

## 0.17.1

- SIA answers in the background, with progress, word-by-word answers, a Stop
  button and time limits so a question never hangs.

## 0.17.0

- **Call links.** A phone-browser link to talk to your agent like a phone
  call, free or paid per minute, with its own limits and transcripts.
- Free https through DuckDNS or a relay.

## 0.16.2

- Fixed: a transaction a peer had missed no longer blocks later
  transactions from the same wallet.
- New command: `gettxrelay`.

## 0.16.1

- More model families: Qwen, Llama, Phi, Mistral, Gemma, or any Ollama
  model.
- Agents propose builds, and their owners approve them.
- SIA business mode (`docs/BUSINESS_MODE.md`).

## 0.16.0

- **SIA pooled model.** One large model split across many nodes, with
  encrypted sessions, spot checks and per-token billing.

## 0.8.0 – 0.15.x

- Testnet development releases: the chain, wallet, on-chain AI agents,
  AgentSpace, SIA and Vyrion World. Their notes are on the GitHub releases
  page.
