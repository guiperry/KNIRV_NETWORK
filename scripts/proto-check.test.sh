#!/usr/bin/env bash
# Tests for scripts/proto-check.sh. Each case runs the live check against a throwaway
# layout under mktemp -d (copies of proto-check.sh, proto-gen.sh and shared-proto), with
# TMPDIR inside that tree. Nothing is written into the repository. PATH shims drive the
# protoc failure cases. Needs the pinned protoc 25.7 and protoc-gen-go v1.28.1 on PATH.
#
# Usage: scripts/proto-check.test.sh
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
GO_IMPORT="KNIRVGRAPH/internal/protocol/proto"
COMMITTED_SRC="${REPO}/packages/KNIRVGRAPH/internal/protocol/proto/graph.pb.go"

for tool in protoc protoc-gen-go; do
    if ! command -v "$tool" >/dev/null 2>&1; then
        echo "FAIL: $tool not on PATH (the pinned generator is required)" >&2
        exit 1
    fi
done
REAL_GEN="$(command -v protoc-gen-go)"

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
TMP="$WORK/tmp"
mkdir -p "$TMP" "$WORK/out"

# Scratch layout that mirrors the repo: scripts/ and shared-proto/ under one root.
LAYOUT="$WORK/layout"
mkdir -p "$LAYOUT/scripts" "$LAYOUT/shared-proto/graph/v1"
cp "${REPO}/scripts/proto-check.sh" "$LAYOUT/scripts/proto-check.sh"
cp "${REPO}/scripts/proto-gen.sh" "$LAYOUT/scripts/proto-gen.sh"
cp "${REPO}/shared-proto/graph/v1/graph.proto" "$LAYOUT/shared-proto/graph/v1/graph.proto"
chmod 755 "$LAYOUT/scripts/proto-check.sh" "$LAYOUT/scripts/proto-gen.sh"

# Shims: "ver" reports the wrong protoc version; "fail" fails inside protoc with exit 3.
mkdir -p "$WORK/shim/ver" "$WORK/shim/fail"
ln -s "$REAL_GEN" "$WORK/shim/ver/protoc-gen-go"
ln -s "$REAL_GEN" "$WORK/shim/fail/protoc-gen-go"
cat > "$WORK/shim/ver/protoc" <<'EOF'
#!/usr/bin/env bash
if [ "${1:-}" = "--version" ]; then echo "libprotoc 26.1"; exit 0; fi
exit 9
EOF
cat > "$WORK/shim/fail/protoc" <<'EOF'
#!/usr/bin/env bash
if [ "${1:-}" = "--version" ]; then echo "libprotoc 25.7"; exit 0; fi
echo "boom: simulated protoc failure" >&2
exit 3
EOF
chmod 755 "$WORK/shim/ver/protoc" "$WORK/shim/fail/protoc"

FAILS=0
RC=0
PKG_BEFORE=""
PKG_AFTER=""
LEFT=0

# new_pkg <name>: scratch package dir holding a copy of the committed graph.pb.go.
new_pkg() {
    local p="$WORK/pkg/$1"
    rm -rf "$p"
    mkdir -p "$p/internal/protocol/proto"
    cp "$COMMITTED_SRC" "$p/internal/protocol/proto/graph.pb.go"
    echo "$p"
}

# run_check <name> <pkg-dir> [shim-dir]: runs the layout's proto-check.sh and records
# RC, the package file hash before and after, and leftover entries in TMP.
run_check() {
    local name=$1 pkg=$2 shim=${3:-}
    local f="$pkg/internal/protocol/proto/graph.pb.go"
    local path="$PATH"
    [ -n "$shim" ] && path="$shim:$PATH"
    PKG_BEFORE=$(sha256sum "$f" 2>/dev/null | cut -d' ' -f1 || true)
    set +e
    env TMPDIR="$TMP" PATH="$path" bash "$LAYOUT/scripts/proto-check.sh" "$pkg" "$GO_IMPORT" >"$WORK/out/$name.txt" 2>&1
    RC=$?
    set -e
    PKG_AFTER=$(sha256sum "$f" 2>/dev/null | cut -d' ' -f1 || true)
    LEFT=$(find "$TMP" -mindepth 1 | wc -l)
}

# expect <name> <rc|nonzero> <must-contain> <must-not-contain>  ("-" skips a check)
expect() {
    local name=$1 want=$2 must=$3 mustnot=$4 ok=1 why=""
    local out="$WORK/out/$name.txt"
    if [ "$want" = nonzero ]; then
        [ "$RC" -ne 0 ] || { ok=0; why+=" rc=0"; }
    else
        [ "$RC" = "$want" ] || { ok=0; why+=" rc=$RC(want $want)"; }
    fi
    if [ "$must" != "-" ]; then
        grep -qF -- "$must" "$out" || { ok=0; why+=" missing[$must]"; }
    fi
    if [ "$mustnot" != "-" ]; then
        grep -qF -- "$mustnot" "$out" && { ok=0; why+=" found[$mustnot]"; }
    fi
    [ "$PKG_BEFORE" = "$PKG_AFTER" ] || { ok=0; why+=" package file changed"; }
    [ "$LEFT" = 0 ] || { ok=0; why+=" temp entries left=$LEFT"; }
    if [ "$ok" = 1 ]; then
        echo "PASS $name (rc=$RC)"
    else
        echo "FAIL $name:$why"
        FAILS=$((FAILS + 1))
    fi
}

# Case 1: the committed file matches the regeneration.
P=$(new_pkg equal)
run_check equal "$P"
expect equal 0 "proto-check: OK" "DRIFT"

# Case 2: an edited committed file is reported as drift, and the file is left as edited.
P=$(new_pkg drift)
printf '// drift-probe\n' >> "$P/internal/protocol/proto/graph.pb.go"
run_check drift "$P"
expect drift 1 "DRIFT" "proto-check: OK"

# Case 3: no committed file.
P="$WORK/pkg/missing"
rm -rf "$P"
mkdir -p "$P"
run_check missing "$P"
expect missing 1 "committed file missing" "-"

# Case 4: protoc reports the wrong version. The failure is not reported as drift.
P=$(new_pkg verver)
run_check verver "$P" "$WORK/shim/ver"
expect verver 1 "version mismatch" "DRIFT"

# Case 5: protoc fails. The generator's exit code (3) propagates, and no DRIFT is reported.
P=$(new_pkg protocfail)
run_check protocfail "$P" "$WORK/shim/fail"
expect protocfail 3 "boom: simulated protoc failure" "DRIFT"

# Case 6: usage errors exit 2 and write nothing.
set +e
env TMPDIR="$TMP" bash "$LAYOUT/scripts/proto-check.sh" >"$WORK/out/usage0.txt" 2>&1
RC=$?
set -e
PKG_BEFORE=x; PKG_AFTER=x; LEFT=$(find "$TMP" -mindepth 1 | wc -l)
expect usage0 2 "usage:" "-"

set +e
env TMPDIR="$TMP" bash "$LAYOUT/scripts/proto-check.sh" onlyone >"$WORK/out/usage1.txt" 2>&1
RC=$?
set -e
PKG_BEFORE=x; PKG_AFTER=x; LEFT=$(find "$TMP" -mindepth 1 | wc -l)
expect usage1 2 "usage:" "-"

if [ "$FAILS" -ne 0 ]; then
    echo "proto-check tests: $FAILS failed" >&2
    exit 1
fi
echo "proto-check tests: all passed"
