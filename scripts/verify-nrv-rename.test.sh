#!/usr/bin/env bash
# Tests for verify-nrv-rename.sh (DVE-U31 grep gate). Synthetic fixtures only:
# no repo files are read or written. Each fixture tree is built from the shipped
# allowlist, so the test checks the real entries and the gate logic together.
set -u

here="$(cd "$(dirname "$0")" && pwd)"
GATE="$here/verify-nrv-rename.sh"
ALLOW_REAL="$here/verify-nrv-rename.allow"

work="$(mktemp -d "${TMPDIR:-/tmp}/verify-nrv-rename-test.XXXXXX")" || { echo "cannot create work dir" >&2; exit 2; }
trap 'rm -rf -- "$work"' EXIT

pass=0; fail=0; rc=0; out=""

trim() {
  local s="$1"
  s="${s#"${s%%[![:space:]]*}"}"
  s="${s%"${s##*[![:space:]]}"}"
  printf '%s' "$s"
}

# run_gate ROOT ALLOW -> sets rc and out
run_gate() {
  out="$(NRV_GATE_ROOT="$1" NRV_GATE_ALLOW="$2" bash "$GATE" 2>&1)"
  rc=$?
}

check() { # name want_rc
  if [ "$rc" -eq "$2" ]; then
    pass=$((pass + 1)); echo "ok   $1 (rc=$rc)"
  else
    fail=$((fail + 1)); echo "FAIL $1 (want rc=$2, got rc=$rc)"; printf '%s\n' "$out" | sed 's/^/     | /'
  fi
}

check_out() { # name substring
  if printf '%s' "$out" | grep -qF -- "$2"; then
    pass=$((pass + 1)); echo "ok   $1 (output has: $2)"
  else
    fail=$((fail + 1)); echo "FAIL $1 (output lacks: $2)"; printf '%s\n' "$out" | sed 's/^/     | /'
  fi
}

# build_tree ROOT ALLOW: one line per allowlist entry, repeated expected-count times
build_tree() {
  local root="$1" allow="$2" raw f_tag f_key f_pat f_exp key pat exp n j
  mkdir -p "$root/KNIRV_NETWORK" "$root/KNIRV_CORP"
  while IFS= read -r raw || [ -n "$raw" ]; do
    case "$raw" in ''|'#'*) continue ;; esac
    IFS='|' read -r f_tag f_key f_pat f_exp <<< "$raw"
    key="$(trim "$f_key")"; pat="$(trim "$f_pat")"; exp="$(trim "$f_exp")"
    mkdir -p "$(dirname "$root/$key")"
    for ((j = 0; j < exp; j++)); do printf '%s\n' "$pat" >> "$root/$key"; done
  done < "$allow"
}

# fresh_case NAME -> prints a new empty case dir
fresh_case() { local d="$work/$1"; [ ! -e "$d" ] || { echo "duplicate case $1" >&2; exit 2; }; mkdir -p "$d"; printf '%s' "$d"; }

ENTRY_COUNT=$(grep -cvE '^\s*(#|$)' "$ALLOW_REAL")

# ---- 1. shipped allowlist against a tree built from it -----------------------
root="$(fresh_case real)"; build_tree "$root" "$ALLOW_REAL"
run_gate "$root" "$ALLOW_REAL"
check "real allowlist, tree built from it -> clean" 0
check_out "real allowlist: summary counts" "allowlisted 17 (a: 6, b: 4, d: 7); unallowlisted 0; allowlist mismatches 0"
check_out "real allowlist: entry count matches file" "entries: $ENTRY_COUNT)"

# ---- 2. mutants on the real-shaped tree ---------------------------------------
# M1 widened: an entry pattern broadened so it matches more lines than its expected count
allow="$work/m1.allow"; cp "$ALLOW_REAL" "$allow"
sed -i 's/renames the JSON field nrvSource \/ nrv_source to | 1/nrv_source | 1/' "$allow"
root="$(fresh_case m1)"; build_tree "$root" "$ALLOW_REAL"
run_gate "$root" "$allow"
check "M1 widened pattern -> FAIL" 1
check_out "M1 reports count mismatch" "ALLOWLIST COUNT MISMATCH"

# M2 removed entry: allowlisted line stays in tree, no entry covers it -> FAIL, listed
allow="$work/m2.allow"; grep -vF 'ctx.Value(legacyNRVTraceIDKey)' "$ALLOW_REAL" > "$allow"
root="$(fresh_case m2)"; build_tree "$root" "$ALLOW_REAL"
run_gate "$root" "$allow"
check "M2 allowlist entry removed -> FAIL" 1
check_out "M2 lists the now-unallowlisted line" "ctx.Value(legacyNRVTraceIDKey)"

# M3 stale: allowlisted line deleted from the tree, entry still present -> FAIL
root="$(fresh_case m3)"; build_tree "$root" "$ALLOW_REAL"
f="$root/KNIRV_CORP/packages/server/full_source/backend_server/internal/services/plugins/fintech/verification_trail_tracer.go"
grep -vF 'const legacyNRVTraceIDKey = "nrv_trace_id"' "$f" > "$f.new" && mv -- "$f.new" "$f"
run_gate "$root" "$ALLOW_REAL"
check "M3 allowlisted line removed from tree (stale entry) -> FAIL" 1
check_out "M3 reports expected 1, found 0" "expected 1, found 0"

# M4 new old-name use in a non-allowlisted file -> FAIL, listed
root="$(fresh_case m4)"; build_tree "$root" "$ALLOW_REAL"
d="$root/KNIRV_CORP/packages/server/full_source/backend_server/internal/services/plugins/fintech"
printf 'var x = NRVTrace{}\n' >> "$d/evidence_builder.go"
run_gate "$root" "$ALLOW_REAL"
check "M4 new NRVTrace use in non-allowlisted file -> FAIL" 1
check_out "M4 lists evidence_builder.go" "KNIRV_CORP/packages/server/full_source/backend_server/internal/services/plugins/fintech/evidence_builder.go:"

# M5 allowlisted line duplicated in the same file -> FAIL (count 2 vs expected 1)
root="$(fresh_case m5)"; build_tree "$root" "$ALLOW_REAL"
f="$root/KNIRV_CORP/packages/server/full_source/backend_server/internal/services/plugins/fintech/evidence_pack.go"
printf 'DeprecatedNRVTrace *TrailTraceEvidence\n' >> "$f"
run_gate "$root" "$ALLOW_REAL"
check "M5 allowlisted line duplicated -> FAIL" 1
check_out "M5 reports expected 1, found 2" "expected 1, found 2"

# M6 path widened to a glob -> config error (exit 2), not a silent pass
allow="$work/m6.allow"; sed 's#KNIRV_CORP/packages/server/full_source/backend_server/internal/services/plugins/fintech/evidence_pack.go#KNIRV_CORP/packages/server/full_source/backend_server/internal/services/plugins/fintech/*.go#' "$ALLOW_REAL" > "$allow"
root="$(fresh_case m6)"; build_tree "$root" "$ALLOW_REAL"
run_gate "$root" "$allow"
check "M6 glob in allowlisted path -> config error" 2

# ---- 3. exclusions and config errors on small fixtures ------------------------
root="$(fresh_case excl)"; mkdir -p "$root/KNIRV_CORP/node_modules/x" "$root/KNIRV_NETWORK/.next" "$root/KNIRV_CORP/.ua" "$root/KNIRV_CORP/dist"
printf 'NRVTrace\n' > "$root/KNIRV_CORP/node_modules/x/a.js"
printf 'NRVSource\n' > "$root/KNIRV_NETWORK/.next/b.js"
printf 'NRVTrace\n' > "$root/KNIRV_CORP/.ua/c.md"
printf 'NRVTrace\n' > "$root/KNIRV_CORP/dist/d.js"
: > "$root/empty.allow"
run_gate "$root" "$root/empty.allow"
check "excluded dirs (node_modules, .next, .ua, dist) are ignored -> clean" 0

# git work tree: gitignored artifacts do not count; untracked non-ignored source does
root="$(fresh_case gitmode)"; mkdir -p "$root/KNIRV_CORP"
git -C "$root/KNIRV_NETWORK" init -q 2>/dev/null || { mkdir -p "$root/KNIRV_NETWORK" && git -C "$root/KNIRV_NETWORK" init -q; }
printf 'coverage/\n' > "$root/KNIRV_NETWORK/.gitignore"
mkdir -p "$root/KNIRV_NETWORK/coverage"; printf 'NRVTrace in coverage report\n' > "$root/KNIRV_NETWORK/coverage/go_coverage.html"
printf 'package x\n// NRVTrace\n' > "$root/KNIRV_NETWORK/untracked.go"
: > "$root/empty.allow"
run_gate "$root" "$root/empty.allow"
check "git mode: ignored coverage not counted, untracked source counted -> FAIL" 1
check_out "git mode: untracked source is listed" "KNIRV_NETWORK/untracked.go:2:"
if printf '%s' "$out" | grep -qF "coverage/go_coverage.html"; then fail=$((fail + 1)); echo "FAIL git mode: ignored file was scanned"; else pass=$((pass + 1)); echo "ok   git mode: ignored file not scanned"; fi
# empty the file (no hits) so the next run is clean
: > "$root/KNIRV_NETWORK/untracked.go"
run_gate "$root" "$root/empty.allow"
check "git mode: after removing untracked source -> clean" 0

root="$(fresh_case cfg_missing_root)"
run_gate "$root/nope" "$ALLOW_REAL"
check "missing root -> config error" 2

small="$(fresh_case small)"; mkdir -p "$small/KNIRV_CORP/p" "$small/KNIRV_NETWORK"; printf 'NRVTrace\n' > "$small/KNIRV_CORP/p/q.go"
t="$work/small.allow"
bad() { # name line
  printf '%s\n' "$2" > "$t"; run_gate "$small" "$t"; check "$1" 2
}
bad "wrong tag (c) -> config error" "(c) docs | KNIRV_CORP/p/q.go | NRVTrace | 1"
bad "glob path -> config error" "(d) x | KNIRV_CORP/p/*.go | NRVTrace | 1"
bad "'..' in path -> config error" "(d) x | KNIRV_CORP/p/../p/q.go | NRVTrace | 1"
bad "path outside KNIRV_ roots -> config error" "(d) x | packages/q.go | NRVTrace | 1"
bad "empty pattern (widen to whole file) -> config error" "(d) x | KNIRV_CORP/p/q.go |  | 1"
bad "'|' inside pattern (5 fields) -> config error" "(d) x | KNIRV_CORP/p/q.go | a | b | 1"
bad "non-numeric count -> config error" "(d) x | KNIRV_CORP/p/q.go | NRVTrace | many"
bad "missing count -> config error" "(d) x | KNIRV_CORP/p/q.go | NRVTrace"
printf '(d) x | KNIRV_CORP/p/q.go | NRVTrace | 1\n' > "$t"; run_gate "$small" "$t"; check "valid minimal entry -> clean" 0

echo
echo "verify-nrv-rename tests: $pass passed, $fail failed"
[ "$fail" -eq 0 ]
