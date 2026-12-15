# Changelog

All notable changes to Vyrion, newest first. **Required** releases change
the chain rules at a block height: nodes that are not updated by then pause
mining and sending until they are. **Optional** releases do not change the
chain rules. Every release is signed with the Vyrion release key and checked
by the wallet before it installs (see [docs/RELEASING.md](docs/RELEASING.md)).
Mainnet launched on 24 November 2026.

## 0.22.3: optional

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
