#!/usr/bin/env bash
# Drift check for <package>/internal/protocol/proto/graph.pb.go (DVE-D3-2).
# Regenerates graph.pb.go from shared-proto into a temp dir with the pinned
# generator (scripts/proto-gen.sh, via PROTO_OUT_ROOT) and diffs the result
# against the committed file. It never writes into the tree.
#
# Usage: scripts/proto-check.sh <package-dir> <go-import-path>
#   scripts/proto-check.sh /abs/packages/KNIRVGRAPH KNIRVGRAPH/internal/protocol/proto
#
# Exit codes: 0 = committed file matches the regeneration; 1 = drift, missing
# committed file, or no regenerated output; 2 = usage error. A failed regeneration
# (version pin, protoc error) exits with the generator's own non-zero code (set -e).
set -euo pipefail

if [ "$#" -ne 2 ]; then
    echo "usage: $0 <package-dir> <go-import-path>" >&2
    exit 2
fi

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PKG_DIR="$1"
GO_IMPORT="$2"
COMMITTED="${PKG_DIR}/internal/protocol/proto/graph.pb.go"

if [ ! -f "$COMMITTED" ]; then
    echo "proto-check: committed file missing: ${COMMITTED}" >&2
    exit 1
fi

TMP_ROOT="$(mktemp -d)"
trap 'rm -rf "$TMP_ROOT"' EXIT

# proto-gen.sh runs under set -e: a version-pin or protoc failure stops this
# script here, before any diff, so a failed regeneration is never reported as
# "no drift".
PROTO_OUT_ROOT="$TMP_ROOT" "${ROOT}/scripts/proto-gen.sh" "$PKG_DIR" "$GO_IMPORT"

REGEN="${TMP_ROOT}/internal/protocol/proto/graph.pb.go"
if [ ! -f "$REGEN" ]; then
    echo "proto-check: regeneration produced no graph.pb.go" >&2
    exit 1
fi

if diff -u "$COMMITTED" "$REGEN"; then
    echo "proto-check: OK, ${COMMITTED} matches the pinned regeneration"
else
    echo "proto-check: DRIFT, ${COMMITTED} differs from the pinned regeneration (run 'make proto' and commit the result)" >&2
    exit 1
fi
