#!/usr/bin/env bash
# Regenerate <package>/internal/protocol/proto/graph.pb.go from shared-proto with
# pinned generator versions. Called by `make proto` in packages/KNIRVGRAPH and
# packages/KNIRVCHAIN (DVE-D3-1). Schema is not changed by this script.
#
# Usage: scripts/proto-gen.sh <package-dir> <go-import-path>
#   scripts/proto-gen.sh /abs/packages/KNIRVGRAPH KNIRVGRAPH/internal/protocol/proto
#
# PROTO_OUT_ROOT (optional): write under this root instead of <package-dir>; used by
# scripts/proto-check.sh so the drift check never writes into the tree.
#
# Pins = the versions that produced the committed graph.pb.go headers
#   protoc         "libprotoc 25.7"   (header: protoc v4.25.7)
#   protoc-gen-go  "protoc-gen-go v1.28.1"
# Any other version fails before anything is written.
set -euo pipefail

PROTOC_PIN="libprotoc 25.7"
PROTOC_GEN_GO_PIN="protoc-gen-go v1.28.1"
WKT_INCLUDE="${PROTO_WKT_INCLUDE:-/usr/local/include}"

if [ "$#" -ne 2 ]; then
    echo "usage: $0 <package-dir> <go-import-path>" >&2
    exit 2
fi

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PKG_DIR="$1"
GO_IMPORT="$2"
PROTO_DIR="${ROOT}/shared-proto"
OUT_DIR="${PROTO_OUT_ROOT:-${PKG_DIR}}/internal/protocol/proto"

for tool in protoc protoc-gen-go; do
    if ! command -v "$tool" >/dev/null 2>&1; then
        echo "proto: $tool not found on PATH (need the pinned version)" >&2
        exit 1
    fi
done

got="$(protoc --version)"
if [ "$got" != "$PROTOC_PIN" ]; then
    echo "proto: protoc version mismatch: want '$PROTOC_PIN', got '$got'" >&2
    exit 1
fi

got="$(protoc-gen-go --version)"
if [ "$got" != "$PROTOC_GEN_GO_PIN" ]; then
    echo "proto: protoc-gen-go version mismatch: want '$PROTOC_GEN_GO_PIN', got '$got'" >&2
    exit 1
fi

if [ ! -f "${PROTO_DIR}/graph/v1/graph.proto" ]; then
    echo "proto: missing ${PROTO_DIR}/graph/v1/graph.proto" >&2
    exit 1
fi

TMP_OUT="$(mktemp -d)"
trap 'rm -rf "$TMP_OUT"' EXIT

# Output lands in $TMP_OUT/graph/v1/graph.pb.go (paths=source_relative); it is
# copied into the package only after protoc succeeds.
protoc -I "$PROTO_DIR" -I "$WKT_INCLUDE" \
    --go_out="$TMP_OUT" --go_opt=paths=source_relative \
    --go_opt="Mgraph/v1/graph.proto=${GO_IMPORT};proto" \
    graph/v1/graph.proto

mkdir -p "$OUT_DIR"
cp "$TMP_OUT/graph/v1/graph.pb.go" "$OUT_DIR/graph.pb.go"
echo "proto: wrote ${OUT_DIR}/graph.pb.go (protoc 25.7, protoc-gen-go v1.28.1)"
