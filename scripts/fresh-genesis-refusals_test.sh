#!/usr/bin/env bash
# T-932 test (co-authored t37): refusal and stale-cap paths of scripts/fresh-genesis.sh.
# Scratch only. Ledger dirs are fixtures under a mktemp dir; `go` and `ps` are stubs on PATH,
# so no real Oracle, no real ledger, no real go build (the real binary and exit codes are
# checked by the gate's fixture steps). Usage: fresh-genesis-refusals_test.sh SCRIPT
set -u
SCRIPT="${1:?usage: $0 path/to/fresh-genesis.sh}"
PASS=0; FAIL=0
ok()   { PASS=$((PASS+1)); echo "ok   $1"; }
bad()  { FAIL=$((FAIL+1)); echo "FAIL $1"; }
check() { # name want got
  if [ "$3" -eq "$2" ]; then ok "$1 (rc=$3)"; else bad "$1: rc=$3 want $2"; fi
}
expect_text() { # name pattern file
  if grep -q -- "$2" "$3"; then ok "$1"; else bad "$1: '$2' not in output"; sed 's/^/     | /' "$3"; fi
}
T=$(mktemp -d "${TMPDIR:-/tmp}/t932-test.XXXXXX")
trap 'rm -rf "$T"' EXIT
mkdir -p "$T/bin"
printf '#!/usr/bin/env bash\nexit 0\n' > "$T/bin/ps"   # no Oracle process running
# stub supplyreport binary: per-network exit code via GO_RC_TESTNET / GO_RC_PRODUCTION,
# else GO_RC, else 0. `go build -o OUT ./cmd/supplyreport` copies it to OUT.
cat > "$T/supplyreport-stub" <<'EOF'
#!/usr/bin/env bash
net=""; prev=""
for a in "$@"; do [ "$prev" = --network ] && net="$a"; prev="$a"; done
var="GO_RC_$(printf '%s' "$net" | tr '[:lower:]' '[:upper:]')"
echo "stub supplyreport: network=$net"
exit "${!var:-${GO_RC:-0}}"
EOF
cat > "$T/bin/go" <<'EOF'
#!/usr/bin/env bash
# stub go: build copies the stub supplyreport to -o OUT; anything else is refused
if [ "$1" = build ]; then
  out=""; prev=""
  for a in "$@"; do [ "$prev" = -o ] && out="$a"; prev="$a"; done
  cp "$STUB_SUPPLYREPORT" "$out" && exit 0
  exit 1
fi
echo "stub go: unexpected call: $*" >&2; exit 1
EOF
chmod +x "$T/bin/ps" "$T/bin/go" "$T/supplyreport-stub"
export STUB_SUPPLYREPORT="$T/supplyreport-stub"
export PATH="$T/bin:$PATH"

RC=0
run() { RC=0; "$SCRIPT" "$@" > "$T/out" 2>&1 || RC=$?; }
rung() { export GO_RC="$1"; shift; run "$@"; }   # stub precheck exit code, then run

run; check "no args refused" 1 "$RC"
run bogus --network testnet; check "unknown mode refused" 1 "$RC"
run precheck; check "precheck without --network refused" 1 "$RC"
expect_text "no-default message" "there is no default" "$T/out"
run precheck --network mainnet; check "unknown network refused" 1 "$RC"
expect_text "unknown network message" "refusing unknown network: mainnet" "$T/out"
run reset --network testnet; check "reset without owner ack refused" 1 "$RC"
expect_text "owner-only message" "owner-only" "$T/out"
run reset --network both --yes-i-am-the-owner; check "reset with unset data dirs refused" 1 "$RC"
expect_text "unset dir message" "ORACLE_DATA_DIR_TESTNET is not set" "$T/out"

mkdir -p "$T/testnet" "$T/production"
for d in testnet production; do echo '{}' > "$T/$d/state_log.json"; echo '{}' > "$T/$d/rollups.json"; done
export ORACLE_DATA_DIR_TESTNET="$T/testnet" ORACLE_DATA_DIR_PRODUCTION="$T/production" KNIRVORACLE_DIR="$T"

# combined precheck exit code across networks: blocking 2 must win over stale-cap 3 (and error 1)
pmix() { # testnet_rc production_rc want
  export GO_RC_TESTNET="$1" GO_RC_PRODUCTION="$2"; run precheck --network both
  unset GO_RC_TESTNET GO_RC_PRODUCTION
  check "precheck both testnet=$1 production=$2 combined rc $3" "$3" "$RC"
}
pmix 3 2 2; pmix 2 3 2; pmix 1 3 1; pmix 3 1 1; pmix 3 0 3; pmix 0 3 3; pmix 0 0 0; pmix 2 2 2

rung 2 reset --network testnet --yes-i-am-the-owner; check "reset blocked by precheck rc 2" 1 "$RC"
expect_text "precheck block message" "precheck blocks reset for testnet" "$T/out"
if [ -f "$T/testnet/state_log.json" ] && [ -f "$T/testnet/rollups.json" ]; then ok "ledger untouched after blocked reset"; else bad "ledger moved despite blocked reset"; fi
if ls -d "$T"/testnet.backup-* >/dev/null 2>&1; then bad "backup dir created on blocked reset"; else ok "no backup dir on blocked reset"; fi

rung 1 reset --network testnet --yes-i-am-the-owner; check "reset blocked by precheck failure rc 1" 1 "$RC"
if [ -f "$T/testnet/state_log.json" ]; then ok "ledger untouched after failed precheck"; else bad "ledger moved after failed precheck"; fi

rung 3 reset --network testnet --yes-i-am-the-owner; check "reset allowed on stale cap rc 3" 0 "$RC"
if [ ! -f "$T/testnet/state_log.json" ]; then ok "testnet ledger moved out"; else bad "testnet ledger not moved"; fi
bk=$(ls -d "$T"/testnet.backup-* 2>/dev/null | head -1)
if [ -n "$bk" ] && [ -f "$bk/state_log.json" ]; then ok "backup holds old state_log.json"; else bad "backup missing old ledger"; fi

rm -rf "$T/production"; mkdir -p "$T/testnet"; echo "{}" > "$T/testnet/rollups.json"   # fixture: testnet must be intact again
rung 0 reset --network both --yes-i-am-the-owner; check "reset both with missing production dir refused" 1 "$RC"
if [ -f "$T/testnet/rollups.json" ]; then ok "testnet untouched when production refuses (order testnet then production, precheck first)"; else bad "testnet moved though production refused"; fi

echo "---"; echo "PASS=$PASS FAIL=$FAIL"
[ "$FAIL" -eq 0 ]
