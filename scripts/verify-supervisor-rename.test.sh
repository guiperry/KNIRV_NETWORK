#!/usr/bin/env bash
# Tests for verify-supervisor-rename.sh (PREP13-02). Synthetic fixtures only: no repo files are
# read or written. Each fixture tree lives in a mktemp dir and is removed on exit.
set -u

here="$(cd "$(dirname "$0")" && pwd)"
GATE="$here/verify-supervisor-rename.sh"

work="$(mktemp -d "${TMPDIR:-/tmp}/verify-supervisor-rename-test.XXXXXX")" || { echo "cannot create work dir" >&2; exit 2; }
trap 'rm -rf -- "$work"' EXIT

pass=0; fail=0; rc=0; out=""
ROOT="$work/tree"
ALLOW="$work/allow"
BASE="$work/baseline"

run_gate() { # [args...] -> sets rc and out
  out="$(SUP_GATE_ROOT="$ROOT" SUP_GATE_ALLOW="$ALLOW" SUP_GATE_BASELINE="$BASE" bash "$GATE" "$@" 2>&1)"
  rc=$?
}
check() { # name want_rc
  if [ "$rc" -eq "$2" ]; then pass=$((pass + 1)); echo "ok   $1 (rc=$rc)"
  else fail=$((fail + 1)); echo "FAIL $1 (want rc=$2, got rc=$rc)"; printf '%s\n' "$out" | sed 's/^/     | /'; fi
}
check_out() { # name substring
  if printf '%s' "$out" | grep -qF -- "$2"; then pass=$((pass + 1)); echo "ok   $1 (output has: $2)"
  else fail=$((fail + 1)); echo "FAIL $1 (output lacks: $2)"; printf '%s\n' "$out" | sed 's/^/     | /'; fi
}

mkdir -p "$ROOT/KNIRV_CORP/packages/cli" "$ROOT/KNIRV_CORP/packages/server/full_source/backend_server"
printf '%s\n' \
  'package x' \
  '// supervisor comment only' \
  'var s = "supervisor literal"' \
  'var supervisorID = 1' \
  'func supervisorStart() {}' > "$ROOT/KNIRV_CORP/packages/cli/a.go"
: > "$ALLOW"

# 1. config error when KNIRV_CORP is missing
rm -rf "$work/empty"; mkdir -p "$work/empty"
out="$(SUP_GATE_ROOT="$work/empty" SUP_GATE_ALLOW="$ALLOW" bash "$GATE" 2>&1)"; rc=$?
check "missing KNIRV_CORP is a config error" 2

# 2. report-only: 2 code, 1 comment-only, 1 string-only; exit 0
run_gate
check "report-only exits 0" 0
check_out "report counts code hits" "code hits 2; comment-only 1; string-only 1"

# 3. write baseline records the file's code count
run_gate --write-baseline
check "--write-baseline exits 0" 0
grep -qF "$(printf 'KNIRV_CORP/packages/cli/a.go\t2')" "$BASE"; rc=$?
check "baseline records a.go = 2" 0

# 4. enforce on unchanged tree is clean
run_gate --enforce
check "enforce clean on baseline" 0
check_out "enforce reports clean" "clean"

# 5. a new code hit is a rise
printf 'var supervisorNew = 2\n' >> "$ROOT/KNIRV_CORP/packages/cli/a.go"
run_gate --enforce
check "enforce fails on a rise" 1
check_out "rise names the file" "RISE: KNIRV_CORP/packages/cli/a.go code 3 > baseline 2"

# 6. a decrease is not a failure
printf 'package x\n' > "$ROOT/KNIRV_CORP/packages/cli/a.go"
run_gate --enforce
check "enforce passes when hits decrease" 0

# 7. a new file with code hits is a rise (baseline 0)
printf 'package y\nvar supervisorB = 1\n' > "$ROOT/KNIRV_CORP/packages/server/full_source/backend_server/b.go"
run_gate --enforce
check "new file with code hits fails enforce" 1
check_out "new file is a rise from 0" "RISE: KNIRV_CORP/packages/server/full_source/backend_server/b.go code 1 > baseline 0"
rm -f "$ROOT/KNIRV_CORP/packages/server/full_source/backend_server/b.go"

# 8. allow entry: counted and subtracted; count must match
printf 'package x\nvar supervisorID = 1\n' > "$ROOT/KNIRV_CORP/packages/cli/a.go"
printf '%s\n' 'KNIRV_CORP/packages/cli/a.go | supervisorID | 1' > "$ALLOW"
run_gate
check "allow entry with matching count is accepted" 0
check_out "allowlisted count reported" "allowlisted 1"

# 9. allow entry with a wrong expected count fails enforce
printf '%s\n' 'KNIRV_CORP/packages/cli/a.go | supervisorID | 5' > "$ALLOW"
run_gate --enforce
check "allow count mismatch fails enforce" 1
check_out "mismatch is named" "ALLOW COUNT MISMATCH"
: > "$ALLOW"

# 10. enforce without a baseline file fails
rm -f "$BASE"
run_gate --enforce
check "enforce without baseline fails" 1

echo
echo "verify-supervisor-rename tests: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
