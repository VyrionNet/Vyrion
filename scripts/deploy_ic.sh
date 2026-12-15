#!/usr/bin/env bash
# Deploy Vyrion to the Internet Computer MAINNET.
#
#   mining -> VYRN ledger (minting account = mining, starts EMPTY) -> index -> brain -> agent_nft
#
# Before running:
#   1. ./scripts/deploy_local.sh works end to end on your machine.
#   2. Ledger wasm downloaded:  LEDGER_RELEASE=ledger-suite-icrc-YYYY-MM-DD ./scripts/fetch_ledger.sh
#   3. dfx identity for deploying is selected and funded with cycles (see docs/DEPLOY_MAINNET.md).
#   4. Export the two principals that must NOT be your deployer identity:
#        export DEVFUND_PRINCIPAL=...    # receives the 5% -> 2.5% -> 0 dev share
#        export TREASURY_PRINCIPAL=...   # receives agent mint fees and compute fees
#
# Optional:
#   GENESIS_UNIX        network start (default: next full hour, UTC). Nodes must use the same value.
#   CYCLES_PER_CANISTER default 2T (2_000_000_000_000)
#   LEDGER_CYCLES       default 8T  (the ledger pays to create its own archive canisters)
set -euo pipefail
cd "$(dirname "$0")/.."

NET=ic
CYCLES_PER_CANISTER="${CYCLES_PER_CANISTER:-2000000000000}"
LEDGER_CYCLES="${LEDGER_CYCLES:-8000000000000}"
: "${DEVFUND_PRINCIPAL:?export DEVFUND_PRINCIPAL (dev fund owner, ideally a hardware wallet or multisig)}"
: "${TREASURY_PRINCIPAL:?export TREASURY_PRINCIPAL (protocol treasury owner)}"
[ -f wasm/ic-icrc1-ledger.wasm.gz ] || { echo "Missing ledger wasm: run scripts/fetch_ledger.sh first"; exit 1; }

ME=$(dfx identity get-principal)
WHO=$(dfx identity whoami)
if [ "$WHO" = "default" ] || [ "$WHO" = "anonymous" ]; then
  echo "Use a dedicated, password-protected identity: dfx identity new vyrion-deployer && dfx identity use vyrion-deployer"; exit 1
fi
for p in "$DEVFUND_PRINCIPAL" "$TREASURY_PRINCIPAL"; do
  [ "$p" != "$ME" ] || { echo "DEVFUND/TREASURY must not be the deployer identity ($ME)"; exit 1; }
done

if [ -z "${GENESIS_UNIX:-}" ]; then
  now=$(date -u +%s); GENESIS_UNIX=$(( (now / 3600 + 1) * 3600 ))
fi
GENESIS_NS="${GENESIS_UNIX}000000000"
LOGO_B64=$(base64 -w0 assets/vyrion-icon-128.png)

echo "=================== VYRION MAINNET DEPLOY ==================="
echo " deployer identity : $WHO ($ME)"
echo " dev fund          : $DEVFUND_PRINCIPAL"
echo " treasury          : $TREASURY_PRINCIPAL"
echo " genesis           : $GENESIS_UNIX ($(date -u -d @"$GENESIS_UNIX" 2>/dev/null || date -u -r "$GENESIS_UNIX"))"
echo " cycles balance    : $(dfx cycles balance --network $NET 2>/dev/null || echo unknown)"
echo " needs roughly     : $(( (4 * CYCLES_PER_CANISTER + LEDGER_CYCLES) / 1000000000000 ))T cycles + fees"
echo "This creates REAL canisters, spends REAL cycles, and the mining contract becomes"
echo "the only way VYRN can ever be minted. test_mode is OFF (no faucet)."
read -r -p "Type DEPLOY to continue: " ok
[ "$ok" = "DEPLOY" ] || { echo "Aborted."; exit 1; }

echo "== Creating canisters =="
for c in mining brain agent_nft vyrn_index; do
  dfx canister create "$c" --network $NET --with-cycles "$CYCLES_PER_CANISTER" || true
done
dfx canister create vyrn_ledger --network $NET --with-cycles "$LEDGER_CYCLES" || true
MINING=$(dfx canister id mining --network $NET)
LEDGER=$(dfx canister id vyrn_ledger --network $NET)
INDEX=$(dfx canister id vyrn_index --network $NET)
BRAIN=$(dfx canister id brain --network $NET)
NFT=$(dfx canister id agent_nft --network $NET)

echo "== mining (sole minter) =="
# Launch parameters: 21M cap, hourly epochs, ~4-year halvings, dev 5% -> 2.5% -> 0.
# Stake minimums start at 0 (nobody holds VYRN before mining starts); raise them
# by upgrading the mining canister once coins circulate. quorum 3: run at least
# three independent validators from day one or epochs pay nothing.
dfx deploy mining --network $NET --argument "(record {
  params = opt record {
    max_supply = 2_100_000_000_000_000;
    initial_epoch_reward = 29_945_245_265;
    halving_interval_epochs = 35_064;
    epoch_secs = 3_600;
    genesis_ns = ${GENESIS_NS};
    dev_bps_by_era = vec { 500; 250 };
    validator_bps = 1_000;
    min_miner_stake = 0;
    min_validator_stake = 0;
    unbonding_epochs = 168;
    report_quorum = 3;
    slash_bps = 2_000;
    slash_quorum = 2;
    max_units_per_miner = 50_000_000;
    grace_epochs = 24;
  };
  dev_account = record { owner = principal \"${DEVFUND_PRINCIPAL}\" };
  admins = vec { principal \"${ME}\" };
  test_mode = false;
})"

echo "== VYRN ledger (empty; minting account = mining) =="
dfx deploy vyrn_ledger --network $NET --argument "(variant { Init = record {
  token_symbol = \"VYRN\";
  token_name = \"Vyrion\";
  decimals = opt 8;
  minting_account = record { owner = principal \"${MINING}\" };
  transfer_fee = 10_000;
  metadata = vec { record { \"icrc1:logo\"; variant { Text = \"data:image/png;base64,${LOGO_B64}\" } } };
  feature_flags = opt record { icrc2 = true };
  initial_balances = vec {};
  archive_options = record {
    num_blocks_to_archive = 1000;
    trigger_threshold = 2000;
    controller_id = principal \"${ME}\";
    cycles_for_archive_creation = opt 2_000_000_000_000;
  };
}})"
dfx canister call mining set_vyrn_ledger "(principal \"${LEDGER}\")" --network $NET

echo "== index =="
dfx deploy vyrn_index --network $NET --argument "(opt variant { Init = record {
  ledger_id = principal \"${LEDGER}\";
  retrieve_blocks_from_ledger_interval_seconds = opt 10;
}})"

echo "== brain (on-chain Llama 3.1 8B via DFINITY's LLM canister) =="
dfx deploy brain --network $NET --argument "(record {
  admins = vec { principal \"${ME}\" };
  allowed_callers = vec { principal \"${NFT}\" };
  onchain = variant { IcLlm };
})"

echo "== agent_nft =="
dfx deploy agent_nft --network $NET --argument "(record { config = record {
  name = \"Vyrion Agents\";
  symbol = \"VYRA\";
  description = \"Every token is an on-chain AI agent with its own memory, wallet and keys.\";
  supply_cap = 100_000;
  mint_price = 100_000_000;
  mint_enabled = true;
  compute_fee = 100_000;
  mesh_fee = 1_000_000;
  max_turns = 6;
  min_autonomy_interval_secs = 300;
  default_price_per_think = 0;
  vyrn_ledger = opt principal \"${LEDGER}\";
  brain = opt principal \"${BRAIN}\";
  treasury = record { owner = principal \"${TREASURY_PRINCIPAL}\" };
  ecdsa_key_name = \"key_1\";
  admins = vec { principal \"${ME}\" };
}})"

echo "== Verifying fair launch =="
echo -n "minting account (must be mining $MINING): "; dfx canister call vyrn_ledger icrc1_minting_account --network $NET
echo -n "total supply (must be 0):                "; dfx canister call vyrn_ledger icrc1_total_supply --network $NET
dfx canister call mining fair_launch_info --network $NET

cat > mainnet-nodes.conf <<EOF
# Add to every validator's vyrion.conf (miners need genesisunix + epochsecs too).
genesisunix=${GENESIS_UNIX}
epochsecs=3600
chain=dfx
dfxnetwork=ic
dfxcanister=${MINING}
EOF

cat <<EOF

Deployed. Canister IDs are saved in canister_ids.json (commit it).
  mining      $MINING
  vyrn_ledger $LEDGER
  vyrn_index  $INDEX
  brain       $BRAIN
  agent_nft   $NFT
Node settings written to mainnet-nodes.conf.

NEXT (do not skip):
  1. Start at least 3 independent validators before genesis.
  2. Move control to a DAO or multisig, then remove yourself (docs/DEPLOY_MAINNET.md, step 7).
  3. Keep cycles topped up: dfx canister status <name> --network ic
EOF
