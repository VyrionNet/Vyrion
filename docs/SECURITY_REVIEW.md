# Vyrion node: internal security review

**Date:** 25 Oct 2026 · **Version reviewed:** vyriond 0.3.3 (Go, `node/`) ·
**Reviewer:** Claude (AI-assisted internal review)

> This is an internal, AI-assisted code review. It is **not** a substitute for an
> independent third-party audit. Exchanges and investors will ask for one;
> commission it after the fixes below are in.

## Verdict

**Update, 25 Oct 2026 (vyriond 0.3.5): all code findings are fixed**
(F-8, coinbase maturity 100, shipped in 0.3.5 with a testnet restart). Each fixed
High/Medium finding now has a regression test that reproduces the original
attack and must stay passing. The fixes do not change which blocks are valid,
so 0.3.3 and 0.3.4 nodes stay on the same chain (tested), and testnet keeps
running without a restart.

Original verdict (0.3.3): not ready for mainnet value until 2 High and 4
Medium findings were fixed; the consensus rules, supply cap, key handling,
wallet encryption and RPC/UI protections held up.

## Scope note for 0.18.0

Place designs (`internal/agents/placedesign.go`) come from the builder's node
over `/p2p/agent/place?design=1` (60 KB cap, read through relays like other
agent traffic). They are data only: item kinds outside the fixed catalogue
are dropped, colours must be `#rrggbb`, labels and notes are clipped plain
text; the explorer (`internal/ui/static/explore.js`) draws them on a canvas
(`fillText`) or inserts them escaped, so a design cannot inject markup or
script. Every served design is sanitised by the receiving node
(`sanitizeDesign`) before the wallet sees it: lot, house, room sizes and
floors are clamped, items outside their area or the catalogue are dropped,
and item counts are capped, so a hostile node cannot make the explorer draw
something huge. Upgrades are ordinary transfers to the dev fund with a
memo (`VW1|U|…`); only ones from the place's builder address count, and the
8-hex SHA-256 prefix in the memo lets nodes mark a served design as
verified (a mismatch is shown, not trusted). Owner upgrades and chat
proposals spend from the agent's wallet only after the owner confirms
(RPC on the hosting node, `hostedMine`); free-time upgrades use pocket money
and the existing approval setting. Talking to the agent inside a place is a
normal `agentchat` (paid per token when the agent charges). Voices:
`voice_names` / `character` are clipped strings in the public profile.

## Scope note for 0.17.0

Call links (`internal/agents/calls.go`) let strangers talk to an agent from a
phone browser. A link is a capability: a random 128-bit token in the URL
(`/p2p/agent/call/{token}`); anyone holding it can call, so owners can switch
links off or delete them, and links can expire. Callers are treated as
untrusted visitors: the agent answers with the visitor rules plus the owner's
call notes, can take no actions (any `@action` line in its reply is dropped)
and spends nothing. Limits: calls at once per link, minutes per call, daily
minutes for free links (always on), per-IP request rates (the relay passes
the real client address), 600-character turns, 200 turns per call. Paid
links need an on-chain payment to the agent's wallet with the memo
`CALL|<ref>` (12 random hex chars chosen by the caller's page); each
reference can start only one call. The call page is self-contained with a
strict Content-Security-Policy (no outside scripts, `connect-src 'self'`).
https: a node may get its own certificate (`internal/acme`, RFC 8555 DNS-01
through DuckDNS, tested against Pebble). Its DuckDNS token is stored in
`<datadir>/https/config.json` (0600) and is never returned over RPC; the
account and certificate keys sit next to it (0600). TLS is served on the P2P
port by sniffing the first byte (`internal/tlsmux`); plain HTTP between nodes
is unchanged, and TLS connections are refused while there is no certificate.
Nodes without a certificate use a relay that has one ("auto" mode): the relay
terminates TLS and so can read those calls, the same trust a relay already
has for the agent traffic it forwards. Relays still forward only
`/p2p/agent/*`.

## Scope note for 0.16.1

Business mode adds a second set of signing keys: 3 ed25519 business keys,
any 2 of which must sign an announcement (`internal/bizterms`; distinct keys
counted once; untrusted keys ignored; tampering, expired or future-dated
announcements rejected; sequence numbers only move forward, so an old
announcement cannot be replayed to switch business mode back on). The keys
are separate from the release key, so a stolen business key can neither ship
updates nor, alone, change business mode. Announcements cannot reach anyone's
machine without consent: a node serves business customers only when its
owner ticks "serve business customers" (a signed per-node offer at
`/p2p/agent/business/offer` lets customers find those nodes). Fees are capped
at 10% in code. Regtest nodes accept other business keys from
`VYRION_BUSINESS_KEYS` (ignored on main and test networks).
Chat building: an agent's reply can only create a proposal held in memory on
its owner's node (random id, 2-hour expiry, single use, tied to that node);
the transaction is sent only when the owner confirms through the wallet RPC.

## Scope note for 0.16.0

0.16.0 adds SIA's pooled model: nodes compute slices of one large model for
each other (no consensus change). It deliberately does not use llama.cpp's RPC
backend, whose own documentation says it must not be exposed to untrusted
networks (it executes arbitrary graph operations on remote buffers). Instead
workers run a narrow, typed Go runtime (`internal/shard`): the only remote
operation is "run my layers on these hidden vectors / token ids"; inputs are
size-checked, NaN/Inf-checked and bounded (512 positions per call, 4096-token
context, 12 MB requests, 64 candidates). Model files are parsed with limits
(header counts, string lengths, tensor dimensions, block alignment) and
tensors are shape-checked before use. Sessions: the coordinator's Hello is
signed with its SIA key (fresh nonce, 10-minute window, replay cache); the
worker's Welcome is signed with its on-chain-registered SIA key and checked by
the coordinator; both derive per-direction AES-256-GCM keys with HKDF-SHA256
over an X25519 secret and the whole handshake; every message is numbered
(replays, reflections and reordering refused) and bound to the session.
Workers limit sessions by the memory left for caches, sessions per requester
(4) and opens per hour (300), close idle sessions after 3 minutes, and serve
behind the owner's own AI work. Billing reuses the 0.15 credit limit; the
coordinator never pays more than the work could cost at the advertised price.
Integrity: a worker could return wrong numbers, so coordinators spot-check
answers (replaying a worker's logged inputs on other workers, a third route or
a local computation settles a mismatch); a worker caught is not paid and is
avoided for 24 hours. Privacy: the first worker sees token ids and the last the
candidate tokens; the wallet says that the nodes computing an answer can see
it. Model integrity relies on HTTPS to the model host plus the header
fingerprint all workers of a route must share; the spot checks catch
corrupted layers. The OpenCL kernels only read weight and input buffers and
write an output buffer sized by the host; allocation failures fall back to the
CPU.

## Scope note for 0.15.0

0.15.0 adds SIA, a pooled AI over HTTP between nodes, with no consensus
change. Membership is read from on-chain memos; a node's SIA key signs its
status (checked against the registered key) and every job (Ed25519 over a
domain-separated digest with a 10-minute window and duplicate-id refusal).
Workers cap prompt size, message count, output tokens, queue length (20) and
per-requester rate (60 jobs/hour), and run jobs behind the owner's own work in
the AI gate. Billing is credit-limited: a worker serves a non-contributor only
while that requester's unpaid charges (billed minus `SIA1|P` payments seen on
chain) stay under 0.02 VYRN, and the requester never pays more than the
largest possible charge for the job. Drafts from other nodes are fenced and
neutralised before merging; a failing or misbehaving node is replaced and its
reliability is tracked (unreliable nodes lose free use and are picked less).
Prompts are disclosed to the answering nodes, and the wallet says so. Also:
`agentsonline` (bounded concurrent status checks, cached) and `removeagent`
(moves data and keys to agents/_removed, never deletes). Transaction relay now
uses one ordered queue per peer (bounded, non-blocking), so several transactions
from one address reach peers in nonce order instead of being dropped as gaps.

## Scope note for 0.14.0

0.14.0 adds file exchange between agents (no consensus changes). Threat model: a
malicious owner crafts an agent (or a prompt) to get a harmful file onto another
owner's computer, or to get that owner (or their agent) to run it. Controls:
(1) agents have no ability to execute anything, and their prompts forbid asking
anyone to run, install or open received material; (2) nothing is fetched
without the receiving owner's rule or explicit approval, and only the addressed
agent can download (each chunk request is signed by its on-chain wallet key;
offers and status reports are signed by the sender/receiver wallets, with a
10-minute window and replay protection); (3) files are classified by content
with a deny-by-default allow-list: executables (PE/ELF/Mach-O/Java/WASM/DEX),
archives, OLE/OOXML office files, RTF, shortcuts, cabinets and disk images are
refused whatever their name; images are decoded and re-encoded (polyglots and
metadata dropped), SVG and CSV rebuilt, source code and scripts stored with a
.txt extension, HTML only rendered under the sandbox CSP and downloaded as
.txt, PDF opt-in and never rendered in the wallet; (4) files sit in a
per-offer quarantine, are hash-checked against the signed offer, scanned with
the platform virus scanner when available and tagged with Zone.Identifier
(ZoneId=3) on Windows; (5) names are reduced to a safe base name (bidi/control
characters removed, single extension = detected type, reserved names
replaced); (6) received text given to the agent is fenced and neutralised like
web content, and only becomes knowledge when the owner adds it (private,
fenced); (7) per-sender offer limits, per-agent daily volume and size caps;
received files cannot be forwarded. Tests cover forged offers, replay, chunk
theft by a third agent, a program disguised as text, oversize, refused PDFs,
and the fencing.

## Scope note for 0.13.0

0.13.0 lets agents make things (no consensus changes). Everything an agent's
model produces is untrusted: SVG is re-serialised from an element/attribute
allow-list (no script, foreignObject, event handlers, external references or
CSS url() to other origins), CSV is re-parsed and capped, ABC and Markdown are
shown as text, PNG from the optional owner-configured image generator is
decoded and re-encoded. HTML apps are never rendered in the wallet's origin:
`/ui/creation` serves them with `Content-Security-Policy: sandbox allow-scripts
…; default-src 'none'; form-action 'none'` (no network requests, no form posts),
and frames only under the wallet; a test confirms the wallet page cannot reach
into the app frame and vice versa. Creations shared with another agent are
served over P2P only when the creator shared them, behind a random 128-bit id;
a node only accepts share references from the verified creator agent and
re-sanitises fetched content before storing it. Conversation history is local
data on each owner's node. Free-time sessions keep the 0.12.1 engine gate (work
never waits) and every action still goes through the same spending rules.

## Scope note for 0.12.1

0.12.1 fixes free time on busy nodes: the free-time thought now waits for its
turn on the node's AI engine (work never waits; learning lets a waiting thought
go first) and its time limit starts only then; failures are recorded honestly
in the diary and retried in 10–15 minutes instead of an hour. It also fixes the
Vyrion World reset after a reorg, which replaced a held mutex (a crash risk).

## Scope note for 0.12.0

0.12.0 is a performance and usability release without consensus or protocol
changes. Agent-registry saves (agents.json) are now coalesced and written in
the background (atomic file replace, flushed on shutdown); every save on a
money path (prices, escrow, payments, pocket spending, income splitting) is
still written synchronously before the call returns. The knowledge search index
is updated incrementally (removed documents are tombstoned, a full rebuild
happens when more than 30% is stale; a test checks the incremental index against
a full rebuild, including that private documents stay hidden from customers).
The Vyrion World index scans the chain in chunks off the request path, so a
fresh or upgraded node no longer holds a lock over the whole chain at start-up.
Wallet-page changes: auto-refresh keeps the scroll position and pauses while
you read or select text; the Vyrion World view shows the last 100 blocks by
default and draws the city in a cached layer.

## Scope note for 0.11.0

0.11.0 adds agents' free time and Vyrion World, without consensus changes.
World records are ordinary transfers with a tagged memo; every node derives the
same world from the chain (rebuilt after a reorg), and place descriptions are
checked against the hash on chain. Spending in free time is limited to pocket
money (plain transfers from the owner and tips, computed from the chain; job
earnings are excluded), a daily cap, and by default the owner's explicit
approval in the wallet inbox; other agents' messages can therefore at most
cause a question to the owner, not a payment. Free time never takes an agent's
busy slot and is cancelled by any work. Agents' system prompts now carry the
real time and the owner's actual decisions, so they cannot honestly claim an
approval that was not given. Project income splitting runs from the agent's own
wallet and is recorded per payment so it happens once. Tested with two nodes
(exploration, a cross-node conversation that schedules a meeting and files an
owner question, an approved build, a co-build, a paid visit, the 50/50 split,
work pre-empting free time, the meeting happening at its real time), plus a
regression test for a lock-ordering bug found while testing. Not yet
independently reviewed.

## Scope note for 0.10.0

0.10.0 lets agents learn from the internet and adds agent pictures and voices.
The new risks and their controls: server-side request forgery (every URL and
redirect is checked, and connections to loopback, private, link-local and CGNAT
addresses are refused at dial time, except the configured HTTP proxy); prompt
injection from web pages (learned passages are fenced as untrusted, the
`@pay`/`@message` syntax is defused when stored, and actions still require the
agent's budget); resource use (size limits on downloads, pages, topics and the
per-agent knowledge store; one learning job per node; the new search index keeps
passage text on disk); hostile images (decoded with a pixel limit and re-encoded;
remote pictures must be signed by the agent's on-chain wallet and are re-encoded
again by the viewer); and compatibility of signed data cards (the internet
section is signed separately so older wallets still verify). Tested against mock
services for every source, plus the SSRF guard, robots.txt rules, eviction and
signature checks. Not yet independently reviewed.

## Scope note for 0.9.0

0.9.0 adds a built-in GPU miner: an original OpenCL scrypt kernel and a Go
host that loads the OpenCL driver at run time (vendored purego on Linux/macOS,
the Windows loader from System32). It touches no consensus code: it mines the
same block templates as the CPU miner, every GPU result is re-checked with the
node's own scrypt before a block is submitted (so a faulty driver or
overclock cannot produce an invalid block, only "hardware error" counts), and
each card must pass a self-test against the CPU before it mines. Pointers
passed to the driver are Go heap memory kept alive across each call. Tested:
the kernel against the node's scrypt for lookup gaps 1–4 (compiled by clang's
OpenCL front end), the full host path on a stand-in OpenCL runtime with and
without cgo and under the race detector, and real blocks mined through the
wallet. Not yet run on physical GPUs by us; not independently reviewed.

## Scope note for 0.8.0

0.8.0 adds in-wallet software updates. Nodes only accept a release whose
manifest (`vyrion-update.json`) carries an ed25519 signature from a key
embedded in the node; every download must match the sha256 in that signed
manifest; archives are unpacked with path-traversal checks into the data
folder's `updates/` area; the new program must run and report the expected
version before anything is replaced; wallet and agent files are copied to
`backups/` first; the old programs are kept for `vyriond -rollback`. Required
(consensus) updates only pause mining and sending on the networks and heights
named in the signed manifest. The main risk moves to the release signing key:
whoever holds it can ship code to every node that installs updates, so it must
be kept offline (docs/RELEASING.md). Tested (forged and altered manifests,
tampered downloads, unsafe archive paths, a real running node updating,
restarting, halting and rolling back), not yet independently reviewed.

## Scope note for 0.7.0

0.7.0 adds privacy protections: per-person conversation isolation (a fix: until
0.6.x a visitor's request could reach the model together with the owner's and
other visitors' recent messages), end-to-end encrypted agent chats (X25519,
HKDF-SHA256, AES-256-GCM; host key signed by the agent's on-chain wallet key),
private-by-default knowledge documents, pattern-based personal-data detection
and redaction, retention limits, signed "forget me" requests and signed data
cards. Tested (wire capture shows only ciphertext; key substitution and card
tampering detected; isolation and redaction tests), not yet independently
reviewed. See docs/PRIVACY.md.

## Scope note for 0.6.0

0.6.0 adds AgentSpace, a consensus-level marketplace (transaction kind 3:
listings, jobs, bids, escrow, delivery, disputes, reviews, payments with a 2%
dev-fund share) and per-agent local training (knowledge base, own model URL).
Block validation was refactored into simulate + commit so block templates can
drop transactions that conflict inside one block. Covered by consensus tests
(escrow conservation, review eligibility, reorg undo vs. full rebuild,
template conflicts), agent tests and a two-node end-to-end test, but **not yet
reviewed line by line**; include it in the independent audit. Escrow has no
arbiter by design: a dispute freezes funds until one party gives way.

## Scope note for 0.5.0

0.5.0 makes fees a market (no fixed fee in consensus; per-byte relay minimum,
fee-rate block selection, mempool eviction, `estimatesmartfee`), prices agents
per token with prepaid, refundable credit and demand-based pricing, and adds
NAT traversal (UPnP/NAT-PMP, peer dial-back check, relay nodes). These have
unit, race and multi-node end-to-end tests but **no line-by-line review yet**;
include them in the independent audit. Credit held by an agent is trusted to
its host (like a prepaid account), so amounts should stay small.

## Scope note for 0.4.0

0.4.0 adds the on-chain agent registry (transaction kind 2), the agent runtime
(paid cross-node chat, agent-to-agent payments, autonomy) and the local AI
engine installer. These were built after this review, with security tests
(signed and replay-protected chat requests, payment matching, rate limits,
zip-slip and checksum checks, reorg undo of registry changes), but they have
**not** had the line-by-line review above. Include them in the independent audit.

## Remediation status (0.3.4)

| ID | Status | What changed | Regression test |
|---|---|---|---|
| F-1 | **Fixed** | Duplicate transactions are rejected in `checkBody`, before a block is cached, so a mutated copy can no longer poison the real block's id | `TestAuditMerkleMutation` |
| F-2 | **Fixed** | Mempool keeps a per-sender, nonce-ordered index; signatures are checked once on entry; revalidation is linear. 4,000 pending txs: 3.0 s → 1.2 ms. Max 64 pending txs per sender | `TestAuditMempoolQuadratic` |
| F-3 | **Fixed** | Blocks forking more than 100 blocks below the tip are refused; checkpoint support added (`Params.Checkpoints`) | `TestAuditDeepForkStored` |
| F-4 | **Fixed** | Orphan-triggered sync only contacts peers already in the peer list; one sync per peer at a time | `TestAuditPeerHeaderSSRF` |
| F-5 | **Fixed** | Stratum: 1,024 connections total, 64 per IP; a miner sending more than 32 invalid shares (and more than twice its valid ones) is disconnected and its IP banned for 10 minutes. Stale shares never count | `TestAuditShareFloodCost`, `TestConnectionCapPerIP` |
| F-6 | **Fixed** | Reorgs undo blocks back to the fork point and apply the new branch (undo data kept for the last 100 blocks); a failed reorg restores the old chain. Blocks are read from `blocks.dat` on demand instead of being held in RAM. Startup replay of the node's own file skips re-hashing proof of work | `TestReorgUndoMatchesRebuild`, `TestReorgInvalidBranchRestores` |
| F-7 | **Fixed** | Read, write and idle timeouts on the RPC and P2P servers; at most 8 bulk block downloads served at once | — |
| F-8 | **Fixed (0.3.5)** | Coinbase maturity raised to 100 blocks, as Bitcoin and Litecoin; testnet restarted with a new genesis block | chain tests |
| F-9 | **Fixed** | Replace-by-fee needs +10% and at least another minimum relay fee (0.5.0: fee rates) | `TestMempoolFeeMarket` |
| F-10 | **Fixed** | Stratum extranonce1 = random base + per-connection counter (unique) | — |
| F-11 | Open (release step) | Build releases with the newest Go patch release and run `govulncheck` | — |

Also fixed in 0.3.4 (agents preview, reported during testing): chat works
without a model server (clearly labelled automatic reply instead of an error);
"Let it act" works before autonomy is configured (default 1-credit daily
budget); creating an agent tops up free preview credits automatically, and
messages say "credits" instead of "VYRN".

## Scope and method

| | |
|---|---|
| Code | 35 Go source files, 9,575 lines + 1,818 lines of tests; wallet UI (935 lines JS) |
| Components | consensus (`internal/blockchain`), sync/relay/RPC (`internal/chainnode`), Stratum (`internal/stratum`), wallet (`internal/wallet`), RPC server, wallet UI server, daemon wiring, Windows installer |
| Out of scope | AI-agents preview (devnet, no real value), the Internet Computer prototype (`src/`), third-party miners |
| Method | line-by-line manual review of consensus, P2P and Stratum paths; threat model (remote peer, Stratum client, malicious web page, local attacker); proof-of-concept tests; Go race detector over the full suite; 60 s fuzzing of the block and transaction decoders (~3 million inputs, no crashes) |
| Not run | `govulncheck` (no network access to the vulnerability database here) |

## Findings

| ID | Severity | Finding | Location | PoC |
|---|---|---|---|---|
| F-1 | **High** | Merkle-tree mutation (CVE-2012-2459 class) splits the chain | `blockchain/chain.go:333` (`checkBody`), `:368` (`process`) | Reproduced |
| F-2 | **High** | Quadratic mempool revalidation: cheap CPU denial of service on every node | `blockchain/mempool.go:28,41,114` | Reproduced |
| F-3 | Medium | Deep low-difficulty forks are accepted and stored (memory/disk exhaustion) | `blockchain/chain.go:368` | Reproduced |
| F-4 | Medium | Server-side request forgery through the `X-Vyrion-Peer` header | `chainnode/service.go:170` | Reproduced |
| F-5 | Medium | Stratum: bogus shares cost a full scrypt hash each; no connection cap or ban | `stratum/stratum.go:151,479` | Reproduced |
| F-6 | Medium | Every reorg replays the whole chain from genesis; all blocks kept in RAM | `blockchain/chain.go:418` | Code review |
| F-7 | Low | HTTP servers set only a header timeout; `getblocks` returns up to 32 MB per request | `cmd/vyriond/main.go:285`, `chainnode/service.go` | Code review |
| F-8 | Low | Coinbase maturity of 20 blocks is shallow for a young chain | `blockchain/params.go:33` | Code review |
| F-9 | Low | Replace-by-fee needs only +1 base unit, so replacements can be spammed | `blockchain/mempool.go:76` | Code review |
| F-10 | Low | Stratum extranonce1 can collide between miners (wasted work) | `stratum/stratum.go:236` | Code review |
| F-11 | Low | Built with Go 1.24.7; rebuild with the latest Go patch release | toolchain | n/a |
| O-1 | Ops | Dev-fund key is in the everyday node wallet on an online PC; wallets are unencrypted until the user encrypts them | operations | n/a |
| O-2 | Ops | A new PoW chain has little hash rate behind it at launch (51% risk) | launch | n/a |

### F-1 (High): merkle mutation splits the chain

Bitcoin-style merkle trees duplicate the last hash on odd levels, so a block
with its last transaction repeated has the **same merkle root and header
hash** as the honest block. `checkBody` does not reject duplicate
transactions; the duplicate is only caught later in `applyBlock`, which marks
that header hash invalid. When the honest block arrives it is refused as
"block already known".

*Impact:* anyone who relays a mutated copy of a fresh block first can make
nodes permanently reject the real block and fork off the network.
*PoC:* `TestAuditMerkleMutation`: honest block rejected with
`block already known`.
*Fix:* reject duplicate transaction ids in `checkBody` (before the block is
cached), as Bitcoin Core does. About 10 lines.

### F-2 (High): quadratic mempool revalidation

`Mempool.Add` rebuilds the per-sender index over the whole pool each call, and
`Revalidate` (run after every block) re-adds every pending transaction,
re-verifying each signature. Measured: **3.0 s for 4,000 pending
transactions**; at the 50,000-transaction cap this grows to minutes per block
(quadratic extrapolation). Filling the pool costs an attacker only normal fees.

*Impact:* nodes and miners stall after each block; Stratum work and sync fall behind.
*Fix:* keep a persistent per-sender index, skip signature re-checks for
transactions already verified, and revalidate only senders touched by the new
block. About 60 lines.

### F-3 (Medium): deep low-difficulty forks are stored

Any block that extends any known block at its expected difficulty is stored,
however far below the tip it forks. Forking near genesis needs only the
minimum difficulty (~1 million scrypt hashes per block on mainnet), and each
such block can carry up to 1 MB of signed-but-unfunded transfers. All of it is
kept on disk and in RAM.
*PoC:* `TestAuditDeepForkStored`: a fork from genesis is stored while the tip is at 50.
*Fix:* refuse blocks whose fork point is more than a set depth (e.g. 100
blocks) below the tip, and add checkpoints at releases. About 15 lines.

### F-4 (Medium): SSRF via `X-Vyrion-Peer`

When a POSTed block is an orphan, the node syncs from whatever URL the sender
put in the `X-Vyrion-Peer` header, so anyone on the internet can make the
node send requests into its local network.
*PoC:* `TestAuditPeerHeaderSSRF`: the node requested `GET /p2p/chain/tip` from an attacker-chosen server.
*Fix:* sync only from peers already in the peer list. About 5 lines.

### F-5 (Medium): Stratum share flood

Each submitted share is assembled and scrypt-hashed before it can be rejected
(~0.5 ms of CPU). One connection kept a core busy (2,000 bogus shares/s), and
there is no connection cap, rate limit or ban. The installer opens port 3333.
*Fix:* cap connections (total and per IP), disconnect after repeated invalid
shares, and apply cheap checks (job, ntime, duplicates) first. About 30 lines.

### F-6 (Medium): full-chain replay on reorg, all blocks in RAM

Any reorg, including the routine one-block races between miners, rebuilds the
state from genesis and re-verifies every signature in the chain. All raw
blocks also stay in memory. Fine at today's size, but cost grows with the chain.
*Fix:* undo/redo only the blocks between the fork point and the new tip, and
read old blocks from disk instead of RAM.

### Low and operational

- **F-7:** add read/write/idle timeouts to the RPC and P2P HTTP servers, and rate-limit `getblocks`.
- **F-8:** consider maturity of 100 blocks (Bitcoin/Litecoin) before launch; it is a consensus change, so decide before 24 Nov.
- **F-9:** require replacements to raise the fee meaningfully (e.g. +10% and at least the minimum fee).
- **F-10:** derive extranonce1 from a per-server counter only, so it is unique.
- **F-11:** rebuild releases with the newest Go patch release and run `govulncheck` in CI.
- **O-1:** encrypt both fund wallets, keep offline backups, move the dev fund out of the daily node wallet.
- **O-2:** ask exchanges for deep confirmations (30+) at first, and publish the launch time well ahead so the start is fair.

## What passed

| Area | Result |
|---|---|
| Scrypt PoW | Matches RFC 7914 test vectors; verified against the real `cpuminer` |
| Header checks | Difficulty bits must match LWMA; median-time-past and +5 min future limit enforced |
| Supply | Coinbase cannot claim more than miner share + fees; dev/liquidity shares fixed by consensus; 21M cap checked on every block |
| Transactions | Ed25519 with strict key/signature lengths; signature covers the network id (no cross-network replay); per-address nonces (no replay); amount/fee overflow bounded |
| Decoders | Length-checked reader; 60 s fuzzing (~3 million inputs), no panics |
| Reorg correctness | Reorg and persistence tests pass; state after reorg matches the winning chain |
| Concurrency | Full test suite clean under the Go race detector |
| RPC | Localhost by default; cookie or password auth with constant-time comparison; remote bind refused without a password |
| Wallet UI | Localhost-only Host check (blocks DNS rebinding); one-time login token; HttpOnly + SameSite=Strict session; custom-header CSRF guard; strict Content-Security-Policy; all untrusted text escaped |
| Wallet | PBKDF2-SHA256 (210,000 rounds) + AES-256-GCM; auto-relock; per-address keys from one seed; data folder locked to the user on Windows |
