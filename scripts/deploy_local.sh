#!/usr/bin/env bash
# Local end-to-end deploy + smoke test:
#   VYRN ledger (ICRC-1/2/3) → index → brain → agent_nft → mint → think
# Requires: dfx, Rust with wasm32-unknown-unknown, ./wasm populated by fetch_ledger.sh
set -euo pipefail

TOKEN_NAME="${TOKEN_NAME:-Vyrion}"
TOKEN_SYMBOL="${TOKEN_SYMBOL:-VYRN}"
COLLECTION_NAME="${COLLECTION_NAME:-Vyrion Agents}"
COLLECTION_SYMBOL="${COLLECTION_SYMBOL:-VYRA}"
FEE=10000                      # 0.0001 VYRN (8 decimals)
COMPUTE_FEE=100000             # 0.001 VYRN per thought, kept by protocol
MINT_PRICE=1000000000          # 10 VYRN to self-mint an agent
SUPPLY_CAP=10000
LOGO_B64=$(base64 -w0 "$(dirname "$0")/../assets/vyrion-icon-128.png")
# Placeholder = offline stand-in. IcLlm = real Llama 3.1 8B: on mainnet it uses
# DFINITY's LLM canister; locally it needs `ollama serve` + `ollama pull llama3.1:8b`
# and the llm canister pulled with `dfx deps pull && dfx deps deploy` (see README).
ONCHAIN_BACKEND="${ONCHAIN_BACKEND:-Placeholder}"

dfx start --background --clean
trap 'echo "Leave the replica running? Stop it with: dfx stop"' EXIT

ME=$(dfx identity get-principal)
# Treasury must differ from the minting account (transfers to the minting
# account are burns), so it gets its own identity.
dfx identity new treasury --storage-mode plaintext 2>/dev/null || true
TREASURY=$(dfx --identity treasury identity get-principal)
dfx canister create --all
LEDGER=$(dfx canister id vyrn_ledger)
MINING=$(dfx canister id mining)
dfx identity new devfund --storage-mode plaintext 2>/dev/null || true
DEVFUND=$(dfx --identity devfund identity get-principal)

echo "== Mining (sole minter; fair launch) =="
# Local demo: 30-second epochs, quorum of 1. Mainnet uses the defaults
# (pass params = null): 21M cap, hourly epochs, 4-year halving, dev 5% -> 2.5% -> 0.
GENESIS_NS="$(date +%s)000000000"
dfx deploy mining --argument "(record {
  params = opt record {
    max_supply = 2_100_000_000_000_000;
    initial_epoch_reward = 29_945_245_265;
    halving_interval_epochs = 35_064;
    epoch_secs = 30;
    genesis_ns = ${GENESIS_NS};
    dev_bps_by_era = vec { 500; 250 };
    validator_bps = 1_000;
    min_miner_stake = 1_000_000_000;
    min_validator_stake = 5_000_000_000;
    unbonding_epochs = 4;
    report_quorum = 1;
    slash_bps = 2_000;
    slash_quorum = 1;
    max_units_per_miner = 50_000_000;
    grace_epochs = 0;
  };
  dev_account = record { owner = principal \"${DEVFUND}\" };
  admins = vec { principal \"${ME}\" };
  test_mode = true;
})"
BRAIN=$(dfx canister id brain)
NFT=$(dfx canister id agent_nft)

echo "== VYRN ledger (ICRC-1/2/3) =="
dfx deploy vyrn_ledger --argument "(variant { Init = record {
  token_symbol = \"${TOKEN_SYMBOL}\";
  token_name = \"${TOKEN_NAME}\";
  decimals = opt 8;
  minting_account = record { owner = principal \"${MINING}\" };
  transfer_fee = ${FEE};
  metadata = vec { record { \"icrc1:logo\"; variant { Text = \"data:image/png;base64,${LOGO_B64}\" } } };
  feature_flags = opt record { icrc2 = true };
  initial_balances = vec {};
  archive_options = record {
    num_blocks_to_archive = 1000;
    trigger_threshold = 2000;
    controller_id = principal \"${ME}\";
    cycles_for_archive_creation = opt 10_000_000_000_000;
  };
}})"

dfx canister call mining set_vyrn_ledger "(principal \"${LEDGER}\")"

echo "== Index canister (exchanges/wallets read history from here) =="
dfx deploy vyrn_index --argument "(opt variant { Init = record {
  ledger_id = principal \"${LEDGER}\";
  retrieve_blocks_from_ledger_interval_seconds = opt 5;
}})"

echo "== Brain =="
dfx deploy brain --argument "(record {
  admins = vec { principal \"${ME}\" };
  allowed_callers = vec { principal \"${NFT}\" };
  onchain = variant { ${ONCHAIN_BACKEND} };
})"

echo "== Agent collection =="
dfx deploy agent_nft --argument "(record { config = record {
  name = \"${COLLECTION_NAME}\";
  symbol = \"${COLLECTION_SYMBOL}\";
  description = \"Every token is an on-chain AI agent with its own memory, wallet and keys.\";
  supply_cap = ${SUPPLY_CAP};
  mint_price = ${MINT_PRICE};
  mint_enabled = true;
  compute_fee = ${COMPUTE_FEE};
  mesh_fee = 1_000_000;
  max_turns = 6;
  min_autonomy_interval_secs = 300;
  default_price_per_think = 0;
  vyrn_ledger = opt principal \"${LEDGER}\";
  brain = opt principal \"${BRAIN}\";
  treasury = record { owner = principal \"${TREASURY}\" };
  ecdsa_key_name = \"dfx_test_key\";
  admins = vec { principal \"${ME}\" };
}})"

echo "== Smoke test =="
# Ledger started EMPTY. Local test_mode faucet stands in for mined coins.
for who in alice bob carol dave; do dfx identity new $who --storage-mode plaintext 2>/dev/null || true; done
ALICE=$(dfx --identity alice identity get-principal)
BOB=$(dfx --identity bob identity get-principal)
CAROL=$(dfx --identity carol identity get-principal)
DAVE=$(dfx --identity dave identity get-principal)
for P in $ALICE $BOB $CAROL $DAVE; do
  dfx canister call mining test_faucet "(principal \"$P\", 10_000_000_000)"
done

echo "-- mining: carol mines, dave validates"
dfx --identity carol canister call vyrn_ledger icrc2_approve "(record { spender = record { owner = principal \"${MINING}\" }; amount = 2_000_000_000 })"
dfx --identity dave  canister call vyrn_ledger icrc2_approve "(record { spender = record { owner = principal \"${MINING}\" }; amount = 6_000_000_000 })"
dfx --identity carol canister call mining register '(variant { Miner }, 1_000_000_000, "node://carol")'
dfx --identity dave  canister call mining register '(variant { Validator }, 5_000_000_000, "node://dave")'
EPOCH=$(dfx canister call mining current_epoch | grep -o '[0-9_]*' | tr -d _ | head -1)
echo "waiting for epoch ${EPOCH} to end..."; sleep 32
dfx --identity dave canister call mining submit_report "(${EPOCH}, vec { record { principal \"${CAROL}\"; 1_000 : nat64 } }, vec {})"
for i in $(seq 0 $EPOCH); do dfx canister call mining finalize_next || true; done
dfx canister call mining get_epoch "(${EPOCH})"
dfx --identity carol   canister call mining claim '(null)'
dfx --identity dave    canister call mining claim '(null)'
dfx --identity devfund canister call mining claim '(null)'
dfx canister call mining fair_launch_info

for who in alice bob; do
  dfx --identity $who canister call vyrn_ledger icrc2_approve "(record { spender = record { owner = principal \"${NFT}\" }; amount = 5_000_000_000 })"
done

# Alice's agent #1 and Bob's agent #2
dfx --identity alice canister call agent_nft mint_agent '("Ava", "a sharp, friendly market analyst")'
dfx --identity bob   canister call agent_nft mint_agent '("Bo", "a meticulous on-chain researcher")'
dfx --identity alice canister call agent_nft set_skills '(1, vec { "markets"; "macro" })'
dfx --identity bob   canister call agent_nft set_skills '(2, vec { "research"; "defi" })'
dfx --identity bob   canister call agent_nft set_price '(2, 50_000)'

echo "-- owner talks to own agent"
dfx --identity alice canister call agent_nft think '(1, "What should I watch this week?")'

echo "-- fund Ava's own wallet so she can pay other agents"
AVA_SUB=$(dfx canister call agent_nft agent_account '(1)' | grep -o 'blob "[^"]*"' | head -1)
dfx --identity alice canister call vyrn_ledger icrc1_transfer "(record { to = record { owner = principal \"${NFT}\"; subaccount = opt ${AVA_SUB} }; amount = 1_000_000_000 })"
dfx canister call agent_nft agent_spendable '(1)'

echo "-- agent-to-agent message (Ava pays Bo)"
dfx --identity alice canister call agent_nft find_agents '(opt "research", 5)'
dfx --identity alice canister call agent_nft agent_message '(1, 2, "What is your read on DeFi yields?")'

echo "-- multi-turn conversation"
dfx --identity alice canister call agent_nft agent_converse '(1, 2, "Let us compare notes on this week.", 3)'

echo "-- autonomy: Ava gets a goal and a daily budget, then acts on her own"
dfx --identity alice canister call agent_nft set_autonomy '(1, opt record { goal = "Gather research on DeFi from other agents"; interval_secs = 3600; daily_budget = 500_000_000 })'
dfx --identity alice canister call agent_nft think_and_act '(1, "Ask a research agent for one DeFi insight.")'
dfx canister call agent_nft run_autonomy_now '(1)'

echo "-- results"
dfx --identity alice canister call agent_nft get_memory '(1)'
dfx --identity bob   canister call agent_nft get_agent '(2)'
dfx canister call agent_nft agent_public_key '(1)'
dfx canister call agent_nft get_transactions '(0, 50)'

echo
echo "Ledger:    ${LEDGER}"
echo "Index:     $(dfx canister id vyrn_index)"
echo "Brain:     ${BRAIN}"
echo "Agent NFT: ${NFT}"
