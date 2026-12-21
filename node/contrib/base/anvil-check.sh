#!/usr/bin/env bash
# Runs the wallet's Base swap code against a real EVM node: Foundry's anvil
# (chain id 84532), with TestToken and VyrionHTLC deployed by forge.
# Needs forge, anvil and cast on PATH (or FOUNDRY=/path/to/bin), and Go.
set -euo pipefail
cd "$(dirname "$0")"
F=${FOUNDRY:-}
[ -n "$F" ] && PATH="$F:$PATH"
PORT=48545
anvil --chain-id 84532 --port $PORT --block-time 1 --silent & AP=$!
trap 'kill $AP 2>/dev/null' EXIT
sleep 2
RPC=http://127.0.0.1:$PORT
# anvil's first two well-known dev keys
DEPLOYER=ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80
MAKER=59c6995e998f97a5a0044966f0945389dc9e86dae88c7a8412f4603b6b78690d
TAKER=0000000000000000000000000000000000000000000000000000000000000abc
TOKEN=$(forge create test/TestToken.sol:TestToken --rpc-url $RPC --private-key 0x$DEPLOYER --broadcast 2>/dev/null | awk '/Deployed to:/{print $3}')
HTLC=$(forge create src/VyrionHTLC.sol:VyrionHTLC --rpc-url $RPC --private-key 0x$DEPLOYER --broadcast --constructor-args $TOKEN 2>/dev/null | awk '/Deployed to:/{print $3}')
echo "token $TOKEN, contract $HTLC"
MADDR=$(cast wallet address --private-key 0x$MAKER)
TADDR=$(cast wallet address --private-key 0x$TAKER)
cast send --rpc-url $RPC --private-key 0x$DEPLOYER $TOKEN "mint(address,uint256)" $MADDR 1000000000 >/dev/null
cast send --rpc-url $RPC --private-key 0x$DEPLOYER $TADDR --value 0.05ether >/dev/null
cd ../..
BASE_TEST_RPC=$RPC BASE_TEST_HTLC=$HTLC BASE_TEST_USDC=$TOKEN BASE_TEST_MAKER_KEY=$MAKER BASE_TEST_TAKER_KEY=$TAKER \
  go test -count=1 -run TestBaseOnRealNode -v ./internal/swap/ 2>&1 | grep -v INFO
# smart-wallet signatures (ERC-1271 / ERC-6492) through the deployless checker
cd contrib/base
FACTORY=$(forge create test/MockSmartWallet.sol:MockSmartWalletFactory --rpc-url $RPC --private-key 0x$DEPLOYER --broadcast 2>/dev/null | awk '/Deployed to:/{print $3}')
OWNER=00000000000000000000000000000000000000000000000000000000000c0ffe
cast send --rpc-url $RPC --private-key 0x$DEPLOYER $(cast wallet address --private-key 0x$OWNER) --value 0.05ether >/dev/null
echo "wallet factory $FACTORY"
cd ../..
BASE_TEST_RPC=$RPC BASE_TEST_WALLET_FACTORY=$FACTORY BASE_TEST_WALLET_OWNER_KEY=$OWNER \
  go test -count=1 -run TestSigCheckOnRealNode -v ./internal/altcoin/basetest/
