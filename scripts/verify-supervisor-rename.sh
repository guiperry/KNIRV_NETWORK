#!/usr/bin/env bash
# PREP13-02 (M0r step 1): supervisor-identifier baseline and gate for the pivot rename.
#
# Counts Go code lines in KNIRV_CORP scan roots that contain "supervisor" (case-insensitive),
# and reports comment-only and string-only hits separately (they are not counted).
#
# Modes:
#   (default)          report-only: print counts, exit 0 (unless config error)
#   --enforce          fail (exit 1) when a file's code count rises above the baseline,
#                      or a file with no baseline entry has code hits
#   --write-baseline   rewrite the baseline from the current tree (owner step; not a gate)
#
# Allow-list (verify-supervisor-rename.allow): one entry per line,
#   repo-relative file | fixed string that must occur in a code line | expected count
# Entries are counted and subtracted from the code count; a count mismatch fails --enforce.
#
# Env:
#   SUP_GATE_ROOT      directory that contains KNIRV_CORP/ (default: the KNIRV dir above KNIRV_NETWORK)
#   SUP_GATE_ALLOW     allow file (default: verify-supervisor-rename.allow next to this script)
#   SUP_GATE_BASELINE  baseline file (default: verify-supervisor-rename.baseline next to this script)
#
# Exit: 0 ok or report-only; 1 enforce failure; 2 config error.
# Known approximation: a "code" hit is any non-comment line where "supervisor" remains after
# double-quoted and backquoted string literals are removed. Identifiers inside multi-line raw
# strings are counted as code.
set -u

here="$(cd "$(dirname "$0")" && pwd)"
ROOT="${SUP_GATE_ROOT:-$(cd "$here/../.." && pwd)}"
ALLOW="${SUP_GATE_ALLOW:-$here/verify-supervisor-rename.allow}"
BASE="${SUP_GATE_BASELINE:-$here/verify-supervisor-rename.baseline}"
SCAN_DIRS='KNIRV_CORP/packages/cli KNIRV_CORP/packages/server/full_source/backend_server'

mode=report
case "${1:-}" in
  "") mode=report ;;
  --enforce) mode=enforce ;;
  --write-baseline) mode=write ;;
  *) echo "verify-supervisor-rename: usage: $0 [--enforce|--write-baseline]" >&2; exit 2 ;;
esac

config_error() { echo "verify-supervisor-rename: config error: $*" >&2; exit 2; }

[ -d "$ROOT/KNIRV_CORP" ] || config_error "missing $ROOT/KNIRV_CORP"
[ -f "$ALLOW" ] || config_error "allow file missing: $ALLOW"

work="$(mktemp -d "${TMPDIR:-/tmp}/verify-supervisor-rename.XXXXXX")" || config_error "mktemp failed"
trap 'rm -rf -- "$work"' EXIT

# ---- per-file scan ---------------------------------------------------------
# Output per file: path TAB code TAB comment TAB string
# Allowed code hits are removed from code and reported in the allow-count lines (ALLOWCNT).
scan_file() {
  local rel="$1" abs="$ROOT/$1"
  awk -v RELPATH="$rel" -v ALLOWFILE="$ALLOW" '
    BEGIN {
      n = 0
      while ((getline l < ALLOWFILE) > 0) {
        if (l ~ /^[ \t]*(#|$)/) continue
        m = split(l, f, "|")
        if (m != 3) continue
        p = f[1]; s = f[2]; e = f[3]
        gsub(/^[ \t]+|[ \t]+$/, "", p); gsub(/^[ \t]+|[ \t]+$/, "", e)
        gsub(/^[ \t]+|[ \t]+$/, "", s)
        if (p == RELPATH) { ap[n] = p; as[n] = s; ae[n] = e; ac[n] = 0; n++ }
      }
      code = 0; com = 0; str = 0
    }
    {
      low = tolower($0)
      if (index(low, "supervisor") == 0) next
      if ($0 ~ /^[ \t]*\/\//) { com++; next }
      s = $0
      gsub(/"([^"\\]|\\.)*"/, "", s)
      gsub(/`[^`]*`/, "", s)
      if (tolower(s) !~ /supervisor/) { str++; next }
      for (i = 0; i < n; i++) if (index($0, as[i]) > 0) { ac[i]++; allowed = 1; break }
      if (allowed) { allowed = 0; next }
      code++
    }
    END {
      printf "%s\t%d\t%d\t%d\n", RELPATH, code + 0, com + 0, str + 0
      for (i = 0; i < n; i++) printf "ALLOWCNT\t%s\t%s\t%s\t%d\n", ap[i], as[i], ae[i], ac[i]
    }' "$abs"
}

: > "$work/files"
for d in $SCAN_DIRS; do
  [ -d "$ROOT/$d" ] || config_error "missing scan root $ROOT/$d"
  find "$ROOT/$d" -name '*.go' \
    -not -path '*/vendor/*' -not -path '*/node_modules/*' -not -path '*/.git/*' \
    -print 2>>"$work/find.err" | sed "s#^$ROOT/##" >> "$work/files"
done
[ -s "$work/find.err" ] && { cat "$work/find.err" >&2; config_error "find failed"; }

: > "$work/scan"
while IFS= read -r rel; do
  scan_file "$rel" >> "$work/scan" || config_error "awk failed on $rel"
done < "$work/files"

# ---- totals and report -----------------------------------------------------
awk -F'\t' '$1 != "ALLOWCNT" && $2 > 0 { print }' "$work/scan" | sort > "$work/current"
tot_code=$(awk -F'\t' '$1 != "ALLOWCNT" { s += $2 } END { print s + 0 }' "$work/scan")
tot_com=$(awk -F'\t' '$1 != "ALLOWCNT" { s += $3 } END { print s + 0 }' "$work/scan")
tot_str=$(awk -F'\t' '$1 != "ALLOWCNT" { s += $4 } END { print s + 0 }' "$work/scan")
tot_allow=$(awk -F'\t' '$1 == "ALLOWCNT" { s += $5 } END { print s + 0 }' "$work/scan")
nfiles=$(awk -F'\t' '$1 != "ALLOWCNT"' "$work/scan" | wc -l | tr -d ' ')

# allow-list count check (both directions): expected must equal found
awk -F'\t' '$1 == "ALLOWCNT" && $5 != $4 { printf "ALLOW COUNT MISMATCH: %s | %s | expected %s, found %s\n", $2, $3, $4, $5 }' \
  "$work/scan" > "$work/allowmis"
mis=$(wc -l < "$work/allowmis" | tr -d ' ')

# ---- write-baseline mode ---------------------------------------------------
if [ "$mode" = write ]; then
  { echo "# verify-supervisor-rename.baseline: code-hit count per file (path<TAB>count)."; \
    echo "# Written by: verify-supervisor-rename.sh --write-baseline. Files not listed count as 0."; \
    awk -F'\t' '$1 != "ALLOWCNT" && $2 > 0 { printf "%s\t%d\n", $1, $2 }' "$work/scan" | sort; } > "$BASE" \
    || config_error "cannot write baseline $BASE"
  echo "verify-supervisor-rename: baseline written: $BASE ($tot_code code hits in $nfiles files)"
  exit 0
fi

echo "verify-supervisor-rename: files scanned $nfiles; code hits $tot_code; comment-only $tot_com; string-only $tot_str; allowlisted $tot_allow; allow mismatches $mis"
if [ -s "$work/allowmis" ]; then echo "== allow-list count mismatches:"; cat "$work/allowmis"; fi

# ---- baseline comparison ---------------------------------------------------
rises=0
if [ -f "$BASE" ]; then
  awk -F'\t' 'NR == FNR { if ($0 !~ /^#/ && NF == 2) base[$1] = $2; next }
    { cur = $2; b = ($1 in base) ? base[$1] : 0;
      if (cur > b) printf "RISE: %s code %d > baseline %d\n", $1, cur, b }' \
    "$BASE" "$work/current" > "$work/rises"
  rises=$(wc -l < "$work/rises" | tr -d ' ')
  if [ "$rises" -gt 0 ]; then echo "== code hits above baseline:"; cat "$work/rises"; fi
else
  echo "verify-supervisor-rename: no baseline file at $BASE (run --write-baseline; report-only)"
  rises=0
  [ "$mode" = enforce ] && { echo "verify-supervisor-rename: FAIL (enforce with no baseline)"; exit 1; }
fi

if [ "$mode" = report ]; then
  echo "verify-supervisor-rename: report-only (rises above baseline: $rises; not enforced)"
  exit 0
fi
if [ "$rises" -eq 0 ] && [ "$mis" -eq 0 ]; then
  echo "verify-supervisor-rename: clean"
  exit 0
fi
echo "verify-supervisor-rename: FAIL (rises $rises; allow mismatches $mis)"
exit 1
