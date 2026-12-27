#!/usr/bin/env bash
# DVE-U31 grep gate: fails if pre-rename NRV names remain in KNIRV_NETWORK or
# KNIRV_CORP, except the explicit, narrow allowlist in verify-nrv-rename.allow.
#
# Pattern: nrv_source|NrvSource|NRVSource|NetworkResolutionVector|NRVSystem|NRVTrace
# Scans working trees (tracked and untracked), excluding .git node_modules .ua dist target .next.
#
# Allowlist rules (see verify-nrv-rename.allow):
#   - exact repo-relative file path (no globs) + fixed-string that must occur in the line;
#   - each entry carries an expected match count. A count mismatch fails the gate in
#     both directions, so a widened pattern, a duplicated line or a stale entry is caught.
#   - only tags (a), (b) and (d) are accepted.
#
# Env (for tests and for scanning another tree; default is the enclosing repo):
#   NRV_GATE_ROOT   directory that contains KNIRV_NETWORK/ and KNIRV_CORP/
#   NRV_GATE_ALLOW  allowlist file (default: verify-nrv-rename.allow next to this script)
#
# Exit: 0 clean; 1 unallowlisted hits or allowlist count mismatch; 2 gate configuration error.
set -u

here="$(cd "$(dirname "$0")" && pwd)"
ROOT="${NRV_GATE_ROOT:-$(cd "$here/.." && pwd)}"
ALLOW="${NRV_GATE_ALLOW:-$here/verify-nrv-rename.allow}"
PAT='nrv_source|NrvSource|NRVSource|NetworkResolutionVector|NRVSystem|NRVTrace'
REPOS='KNIRV_NETWORK KNIRV_CORP'

work="$(mktemp -d "${TMPDIR:-/tmp}/verify-nrv-rename.XXXXXX")" || { echo "verify-nrv-rename: config error: mktemp failed" >&2; exit 2; }
trap 'rm -rf -- "$work"' EXIT

config_error() { echo "verify-nrv-rename: config error: $*" >&2; exit 2; }

trim() {
  local s="$1"
  s="${s#"${s%%[![:space:]]*}"}"
  s="${s%"${s##*[![:space:]]}"}"
  printf '%s' "$s"
}

for r in $REPOS; do
  [ -d "$ROOT/$r" ] || config_error "missing $ROOT/$r"
done
[ -f "$ALLOW" ] || config_error "allowlist missing: $ALLOW"

# ---- parse and validate the allowlist -------------------------------------
keys=(); pats=(); exps=(); tags=(); counts=()
lineno=0
while IFS= read -r raw || [ -n "$raw" ]; do
  lineno=$((lineno + 1))
  case "$raw" in ''|'#'*) continue ;; esac
  IFS='|' read -r f_tag f_key f_pat f_exp f_extra <<< "$raw"
  [ -z "${f_extra:-}" ] || config_error "allowlist line $lineno: more than 4 fields (a '|' inside a pattern is not allowed)"
  tag="$(trim "${f_tag:-}")"; key="$(trim "${f_key:-}")"; pat="$(trim "${f_pat:-}")"; exp="$(trim "${f_exp:-}")"
  case "$tag" in
    "(a) "*|"(b) "*|"(d) "*) ;;
    *) config_error "allowlist line $lineno: tag must start with '(a) ', '(b) ' or '(d) ' (got '$tag')" ;;
  esac
  case "$key" in
    KNIRV_NETWORK/*|KNIRV_CORP/*) ;;
    *) config_error "allowlist line $lineno: path must start with KNIRV_NETWORK/ or KNIRV_CORP/" ;;
  esac
  case "$key" in *[*?[]*) config_error "allowlist line $lineno: globs are not allowed in paths" ;; esac
  case "$key" in *..*) config_error "allowlist line $lineno: '..' is not allowed in paths" ;; esac
  [ -n "$pat" ] || config_error "allowlist line $lineno: empty pattern"
  [[ "$exp" =~ ^[0-9]+$ ]] || config_error "allowlist line $lineno: expected count must be a non-negative integer"
  keys+=("$key"); pats+=("$pat"); exps+=("$exp"); tags+=("$tag"); counts+=(0)
done < "$ALLOW"

# ---- collect hits ---------------------------------------------------------
# A git work tree is scanned by its source files only: tracked files plus untracked files
# that are not ignored (so gitignored coverage, test reports and session logs do not count).
# A directory without .git (fixtures) is walked with grep -r.
# Both modes skip .git node_modules .ua dist target .next.
(
  cd "$ROOT" || exit 2
  for r in $REPOS; do
    if [ -e "$r/.git" ]; then
      git -C "$r" ls-files -z --cached --others --exclude-standard 2>>"$work/grep.err" \
        | while IFS= read -r -d '' f; do
          case "$f" in
            .ua/*|*/.ua/*|node_modules/*|*/node_modules/*|dist/*|*/dist/*|target/*|*/target/*|.next/*|*/.next/*) continue ;;
            scripts/verify-nrv-rename*) continue ;;  # the gate's own files define the pattern; not scanned
          esac
          [ -f "$r/$f" ] || continue
          grep -IHn -E "$PAT" -- "$r/$f" 2>>"$work/grep.err" || true
        done
    else
      grep -rIHn \
        --exclude-dir=.git --exclude-dir=node_modules --exclude-dir=.ua \
        --exclude-dir=dist --exclude-dir=target --exclude-dir=.next \
        --exclude='verify-nrv-rename*' -E "$PAT" "$r" 2>>"$work/grep.err" || true
    fi
  done
) > "$work/hits"
grep_rc=$?
if [ $grep_rc -gt 1 ] || [ -s "$work/grep.err" ]; then
  cat "$work/grep.err" >&2
  config_error "grep failed (rc=$grep_rc)"
fi

# ---- match every hit against the allowlist -------------------------------
total=0; allowed=0; unallowed=0
: > "$work/unallowed"
while IFS= read -r line || [ -n "$line" ]; do
  total=$((total + 1))
  file="${line%%:*}"
  rest="${line#*:}"
  content="${rest#*:}"
  hit_idx=-1
  for i in "${!keys[@]}"; do
    if [ "$file" = "${keys[$i]}" ] && [[ "$content" == *"${pats[$i]}"* ]]; then
      hit_idx=$i
      break
    fi
  done
  if [ "$hit_idx" -ge 0 ]; then
    counts[$hit_idx]=$(( ${counts[$hit_idx]} + 1 ))
    allowed=$((allowed + 1))
  else
    unallowed=$((unallowed + 1))
    printf '%s\n' "$line" >> "$work/unallowed"
  fi
done < "$work/hits"

# ---- allowlist count check (both directions) ------------------------------
mismatch=0
: > "$work/mismatch"
for i in "${!keys[@]}"; do
  if [ "${counts[$i]}" -ne "${exps[$i]}" ]; then
    mismatch=$((mismatch + 1))
    printf 'ALLOWLIST COUNT MISMATCH: %s | %s | expected %s, found %s | %s\n' \
      "${keys[$i]}" "${pats[$i]}" "${exps[$i]}" "${counts[$i]}" "${tags[$i]}" >> "$work/mismatch"
  fi
done

# ---- per-tag summary -------------------------------------------------------
ca=0; cb=0; cd_=0
for i in "${!keys[@]}"; do
  case "${tags[$i]}" in
    "(a) "*) ca=$((ca + counts[i])) ;;
    "(b) "*) cb=$((cb + counts[i])) ;;
    "(d) "*) cd_=$((cd_ + counts[i])) ;;
  esac
done

if [ -s "$work/unallowed" ]; then
  echo "== unallowlisted hits (U1-pending or new; not on the allowlist):"
  cut -c1-220 "$work/unallowed"
fi
if [ -s "$work/mismatch" ]; then
  echo "== allowlist entries whose count does not match the tree:"
  cat "$work/mismatch"
fi
echo "verify-nrv-rename: hit lines $total; allowlisted $allowed (a: $ca, b: $cb, d: $cd_); unallowlisted $unallowed; allowlist mismatches $mismatch (entries: ${#keys[@]})"

if [ "$unallowed" -eq 0 ] && [ "$mismatch" -eq 0 ]; then
  echo "verify-nrv-rename: clean"
  exit 0
fi
echo "verify-nrv-rename: FAIL"
exit 1
