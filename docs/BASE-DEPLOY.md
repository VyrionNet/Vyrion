# Deploying the Base swap contract and the offer board

USDC and ETH swaps (0.23.0) and the offer board at vyrionnet.com/swap need
the Vyrion swap contract (`VyrionHTLC`) deployed once on Base.

**Done 20 Dec 2026:** mainnet contract `0x81256D06A56906deacF585B43dB0a45B44E65c15`
(https://basescan.org/address/0x81256D06A56906deacF585B43dB0a45B44E65c15#code, source verified,
constructor USDC `0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913`). 0.23.0
carries this address; the steps below are kept for reference and for test
networks. Without a contract, Base swaps stay off. No chain rule
of Vyrion changes either way.

The contract has no owner and no admin functions: once deployed, nobody (not
you either) can change it, pause it, or take coins out of it. Deploying it
gives you no control over anyone's coins, and it costs only the gas for one
transaction (well under a dollar on Base).

## 0. Before mainnet

- **Get an independent audit** of `node/contrib/base/src/VyrionHTLC.sol`.
  It is short (about 130 lines) and has unit, fuzz and invariant tests
  (Foundry) plus tests of the wallet's own transactions against the real
  bytecode, but people will lock real money in it. A review by a firm or an
  experienced Solidity auditor is the most convincing thing to show
  Coinbase, exchanges and users.
- **Start on Base Sepolia** (the test network, free test ETH from a faucet)
  and do a few swaps between two test wallets (`-network test`, which uses
  Base Sepolia, with `basecontract=` set).

## 1. Build and check

```bash
cd node/contrib/base
forge install foundry-rs/forge-std@v1.9.4 --no-git   # first time only
forge test                                           # unit, fuzz, invariant
forge build
# The wallet checks the deployed code byte for byte against its own copy:
(cd ../.. && go test ./internal/altcoin/basetest/ -run CodeCheck)
```

The compiler settings are fixed in `foundry.toml` (solc 0.8.24, optimizer
200 runs, EVM cancun, no metadata hash). Do not change them: a different
build gives different bytecode, and wallets would refuse the contract.

## 2. Deploy

Use a fresh deployer account holding a little ETH on Base (0.001 ETH is
plenty). Its key does not matter after deployment.

```bash
# Base Sepolia first (USDC there: 0x036CbD53842c5426634e7929541eC2318f3dCF7e)
forge create src/VyrionHTLC.sol:VyrionHTLC --rpc-url https://sepolia.base.org \
  --interactive --broadcast --constructor-args 0x036CbD53842c5426634e7929541eC2318f3dCF7e

# Base mainnet (Circle's native USDC: 0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913)
forge create src/VyrionHTLC.sol:VyrionHTLC --rpc-url https://mainnet.base.org \
  --interactive --broadcast --constructor-args 0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913
```

`--interactive` asks for the deployer key without it going into your shell
history. Write down the "Deployed to:" address.

Verify the source on Basescan so anyone can read it (free Basescan API key):

```bash
forge verify-contract <address> src/VyrionHTLC.sol:VyrionHTLC --chain base \
  --constructor-args $(cast abi-encode "constructor(address)" 0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913) \
  --etherscan-api-key <key>
```

## 3. Turn it on

- **The VPS (vyrionnet.com):** run the updater with the address. It writes
  `basecontract=` and `swapboard=1` only after the new node is up, and puts
  the old settings back if the node does not start with them:

  ```bash
  ssh -t root@77.216.203.102 "sudo BASE_CONTRACT=0x... bash update-vyrion-vps.sh"
  ```

  Then https://vyrionnet.com/swap shows the board. The node checks the
  contract's code before taking any offer or purchase.
- **Your selling wallet** (your PC): add `basecontract=0x...` to
  `vyrion.conf` (Settings → open the data folder) and restart. Send a little
  ETH (about 0.005) to your Base address (Swap page → Your coins), then
  Swap → "Sell on the offer board". Keep that wallet running and unlocked
  while your offers are up.
- **Everyone else:** the next release carries the address (fill in
  `BaseHTLCMain` in `node/internal/altcoin/chain.go`), so USDC and ETH
  appear in every wallet without settings.
- Optional: `swapboardclaim=1` on the VPS makes the board node send buyers'
  VYRN claims if a seller's wallet is offline at that moment (the VPS wallet
  must be unlocked; the claim fee comes out of the buyer's lock, so it costs
  the VPS nothing).

## 4. The Base app directory (Coinbase)

The Base app (formerly Coinbase Wallet) opens any web app with the user's
wallet connected, and lists apps registered on Base.dev. The /swap page is a
standard web app with a standard wallet connection (EIP-1193/EIP-6963), no
Farcaster manifest needed.

1. Sign in at https://www.base.dev and register a new app with the primary
   URL https://vyrionnet.com/swap.
2. Fill in the metadata: name "Vyrion Swap", icon (the Vyrion logo; upload
   a 1024×1024 PNG), tagline ("Buy VYRN with USDC or ETH, atomic swaps"),
   description, category (finance), screenshots (the page on a phone:
   offers, paying, done).
3. Base.dev gives an app id for a `base:app_id` meta tag: put it on the VPS
   with `sudo BASE_CONTRACT=0x... BASE_APP_ID=<id> bash update-vyrion-vps.sh`
   (or `basedevappid=<id>` in `vyrion.conf`) and the page carries it.
4. Test with https://www.base.dev/preview and in the Base app itself (paste
   the URL into its browser).
5. For featured placement, Base has a separate submission form; an audit
   report, a verified contract on Basescan and real volume help.

## What to tell users

- Buyers need a Vyrion address to receive VYRN (the Vyrion wallet's Receive
  page) and a little ETH on Base for fees.
- If a seller never claims, the buyer presses Refund on the page after 2
  hours; if the buyer never pays, the seller's VYRN come back after 6 hours.
- Sellers: start with small offers. A seller who runs an automated
  standing offer for the public may have obligations where they live
  (money transmission, tax); check before selling large amounts.
