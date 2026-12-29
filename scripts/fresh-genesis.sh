#!/usr/bin/env bash
# T-932 (OQ-1321 B, OQ-1345): fresh genesis for the 1 trillion NRN cap.
# Resets the TESTNET and PRODUCTION Oracle ledgers in the same pass. Nothing is deleted:
# the old ledger files are moved into a timestamped backup next to the data directory.
#
# OWNER-ONLY. Workers never run `reset` on a live host. See scripts/fresh-genesis.md.
#
# Usage:
#   scripts/fresh-genesis.sh precheck --network testnet|production|both
#   scripts/fresh-genesis.sh reset    --network testnet|production|both --yes-i-am-the-owner
#
# Environment (no defaults for the data dirs; the script refuses to guess them):
#   ORACLE_DATA_DIR_TESTNET     Oracle data dir of the testnet node (holds state_log.json)
#   ORACLE_DATA_DIR_PRODUCTION  Oracle data dir of the production node
#   KNIRVORACLE_DIR             KNIRVORACLE module root (default: the repo's KNIRV_NETWORK package)
#
# precheck is READ-ONLY: it runs cmd/supplyreport, prints issued-versus-burned, every
# non-genesis balance and whether the ledger cap matches the configured cap.
# Exit 3 = stale cap only (expected before a reset). Exit 2 = non-genesis balances or a
# torn tail (the owner decides).
# reset refuses to run when precheck reports non-genesis balances or a torn tail; a stale
# cap is what reset fixes, so it is allowed.
# Network order is always testnet, then production.
set -euo pipefail

# Configured cap: 1,000,000,000,000 NRN at 18 decimals, in base units.
EXPECT_CAP="1000000000000000000000000000000"

# Same ledger files as scripts/testnet-fresh-genesis.sh (kept in sync by hand).
FILES=(state_log.json state_log.json.leaves checkpoint_records.json mmr_leaf_log.json
  audit_mmr_leaf_log.json oracle_height.json replication_heads.json rollups.json)

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
KNIRVORACLE_DIR="${KNIRVORACLE_DIR:-$REPO_ROOT/KNIRV_NETWORK/packages/KNIRVORACLE}"

usage() { sed -n '2,20p' "$0" >&2; exit 1; }

[ $# -ge 1 ] || usage
MODE="$1"; shift
NETWORK=""
OWNER_ACK=0
while [ $# -gt 0 ]; do
  case "$1" in
    --network) NETWORK="${2:-}"; shift 2 ;;
    --yes-i-am-the-owner) OWNER_ACK=1; shift ;;
    *) echo "unknown argument: $1" >&2; usage ;;
  esac
done

case "$MODE" in precheck|reset) ;; *) echo "unknown mode: $MODE" >&2; usage ;; esac
case "$NETWORK" in
  testnet) NETS=(testnet) ;;
  production) NETS=(production) ;;
  both) NETS=(testnet production) ;;
  "") echo "--network is required (testnet|production|both); there is no default" >&2; exit 1 ;;
  *) echo "refusing unknown network: $NETWORK" >&2; exit 1 ;;
esac

data_dir_for() {
  local var="ORACLE_DATA_DIR_$(echo "$1" | tr '[:lower:]' '[:upper:]')"
  local dir="${!var:-}"
  if [ -z "$dir" ]; then
    echo "$var is not set; set it to the $1 Oracle data directory" >&2
    exit 1
  fi
  printf '%s' "$dir"
}

ORACLE_RUNNING_PATTERN='^(knirv-server|knirvserver|backend_server|knirvoracle)'
oracle_running() {
  ps -eo comm= | awk -v p="$ORACLE_RUNNING_PATTERN" '$1 ~ p {found=1} END {exit !found}'
}

# Rank of a precheck exit code for combining networks (higher = more severe).
precheck_rank() {
  case "$1" in
    0) echo 0 ;;
    3) echo 1 ;;
    1) echo 2 ;;
    2) echo 3 ;;
    *) echo 4 ;;
  esac
}

# Build the real supplyreport binary once and run it directly. `go run` exits 1 for ANY
# non-zero program exit, which would hide the 2 (blocking) and 3 (stale cap) codes.
SUPPLYREPORT_BIN=""
build_supplyreport() {
  [ -n "$SUPPLYREPORT_BIN" ] && return 0
  SUPPLYREPORT_TMP="$(mktemp -d)"
  trap 'rm -rf "$SUPPLYREPORT_TMP"' EXIT
  (cd "$KNIRVORACLE_DIR" && go build -o "$SUPPLYREPORT_TMP/supplyreport" ./cmd/supplyreport) \
    || { echo "go build ./cmd/supplyreport failed in $KNIRVORACLE_DIR" >&2; exit 1; }
  SUPPLYREPORT_BIN="$SUPPLYREPORT_TMP/supplyreport"
}

run_precheck() {
  local net="$1" dir="$2" rc=0
  echo "== precheck: $net ($dir)"
  [ -d "$dir" ] || { echo "no Oracle data directory at $dir" >&2; return 1; }
  build_supplyreport
  "$SUPPLYREPORT_BIN" --network "$net" --data-dir "$dir" --expect-cap "$EXPECT_CAP" || rc=$?
  return "$rc"
}

case "$MODE" in
  precheck)
    # Combined exit code, most severe wins: 0 < 3 (stale cap) < 1 (error) < 2 (blocking) < other.
    worst=0; worst_rank=0
    for net in "${NETS[@]}"; do
      dir="$(data_dir_for "$net")"
      rc=0; run_precheck "$net" "$dir" || rc=$?
      r="$(precheck_rank "$rc")"
      if [ "$r" -gt "$worst_rank" ]; then worst_rank="$r"; worst="$rc"; fi
    done
    exit "$worst"
    ;;

  reset)
    [ "$OWNER_ACK" -eq 1 ] || { echo "reset is owner-only: pass --yes-i-am-the-owner after reading the runbook" >&2; exit 1; }
    if oracle_running; then
      echo "KNIRV Oracle processes are running. Stop them first." >&2
      exit 1
    fi
    # Refuse before moving anything: every selected network must pass precheck cleanly.
    for net in "${NETS[@]}"; do
      dir="$(data_dir_for "$net")"
      rc=0; run_precheck "$net" "$dir" >/dev/null || rc=$?
      case "$rc" in
        0|3) ;;
        2) echo "precheck blocks reset for $net (non-genesis balances or torn tail); nothing moved" >&2; exit 1 ;;
        *) echo "precheck failed for $net (rc=$rc); nothing moved" >&2; exit 1 ;;
      esac
    done
    for net in "${NETS[@]}"; do
      dir="$(data_dir_for "$net")"
      backup="${dir}.backup-$(date +%Y%m%d-%H%M%S)-${net}"
      mkdir -m 700 "$backup"
      for f in "${FILES[@]}"; do
        if [ -e "$dir/$f" ]; then
          mv -- "$dir/$f" "$backup/"
          echo "[$net] moved $f"
        fi
      done
      echo "[$net] old ledger is in $backup"
    done
    echo "Next: start each node with the new Oracle build; the genesis is written on first start"
    echo "with the configured cap. Then run: scripts/fresh-genesis.sh precheck --network $NETWORK"
    echo "and confirm cap_ok is true and the issued/burned report reads 0 burned."
    ;;
esac
