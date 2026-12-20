#!/usr/bin/env bash
# pin_root_anchor.sh (T-232 A1): print the root anchor constants for ONE network.
#
# REVIEW-ONLY. This is a network read of public data, so it runs only with SUP or
# owner clearance (set PIN_ROOT_ANCHOR_CLEARED=1 on that word). It fetches one
# root-signed replication head from a public gateway, verifies it through the SDK
# core (go-package/internal/tools/pinrootanchor: signature, head chain/domain,
# signer == owner_address, Address(public_key) == owner_address, expected
# network_id), and PRINTS the two constant lines for
# go-package/signing/rootanchor.go. It writes no file and edits no code: a human
# pastes the lines, and the SDK's own test (TestRootAnchorPinMatchesAddress)
# re-checks the pasted pair. It never reads root.key, any key file, .env or vault.
#
# Usage:
#   PIN_ROOT_ANCHOR_CLEARED=1 scripts/pin_root_anchor.sh <testnet|mainnet> <gateway-base-url> <expected-network-id>
# Example (values are the operator's, not defaults):
#   PIN_ROOT_ANCHOR_CLEARED=1 scripts/pin_root_anchor.sh testnet https://<public-gateway> <network_id>
set -euo pipefail

[ "${PIN_ROOT_ANCHOR_CLEARED:-}" = 1 ] || { echo "pin_root_anchor: needs SUP/owner clearance: set PIN_ROOT_ANCHOR_CLEARED=1 on that word" >&2; exit 2; }
[ $# -eq 3 ] || { echo "usage: PIN_ROOT_ANCHOR_CLEARED=1 $0 <testnet|mainnet> <gateway-base-url> <expected-network-id>" >&2; exit 2; }
network=$1; base=${2%/}; network_id=$3
case "$network" in testnet|mainnet) ;; *) echo "pin_root_anchor: network must be testnet or mainnet" >&2; exit 2;; esac
case "$base" in https://*) ;; *) echo "pin_root_anchor: gateway URL must be https://" >&2; exit 2;; esac

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
gopkg="$here/../go-package"

# Fetch into memory (no file), bounded size and time, then verify-and-print.
head_json=$(curl -fsS --proto '=https' --max-time 20 --max-filesize 1048576 "$base/oracle/v3/replication/head")
cd "$gopkg"
printf '%s' "$head_json" | GOFLAGS=-mod=readonly GOWORK=off go run ./internal/tools/pinrootanchor -network "$network" -network-id "$network_id"
