#!/usr/bin/env bash
# Downloads DFINITY's official ICRC ledger suite (ledger + index). This is the
# same audited code every ICRC token on the Internet Computer runs, which is
# what exchanges, wallets and explorers already integrate with.
#
# Pick the newest release tag from:
#   https://github.com/dfinity/ic/releases?q=ledger-suite-icrc
# and pass it in, e.g.:
#   LEDGER_RELEASE=ledger-suite-icrc-2026-XX-XX ./scripts/fetch_ledger.sh
set -euo pipefail

: "${LEDGER_RELEASE:?set LEDGER_RELEASE to a ledger-suite-icrc-YYYY-MM-DD tag}"
BASE="https://github.com/dfinity/ic/releases/download/${LEDGER_RELEASE}"
mkdir -p wasm
for f in ic-icrc1-ledger.wasm.gz ledger.did ic-icrc1-index-ng.wasm.gz index-ng.did; do
  echo "Downloading $f"
  curl -fsSL "${BASE}/${f}" -o "wasm/${f}"
done
echo "Done: ledger suite ${LEDGER_RELEASE} in ./wasm"
