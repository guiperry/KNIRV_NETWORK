#!/usr/bin/env bash
# run_tlc.sh - model-check every spec in this folder with TLC.
#
# Each *.cfg is run once per INVARIANT / PROPERTY line it declares, so TLC
# (which stops at the first violation) reports a counterexample for every
# violated property rather than just the first.  Output goes to results/.
#
# Usage: tla/run_tlc.sh [cfg-glob]       e.g. tla/run_tlc.sh 'Checkpoint*'
# Env:   TLA2TOOLS (default ~/.local/share/tla/tla2tools.jar), JAVA (default java)
set -u
DIR="$(cd "$(dirname "$0")" && pwd)"
JAR="${TLA2TOOLS:-$HOME/.local/share/tla/tla2tools.jar}"
JAVA="${JAVA:-java}"
GLOB="${1:-*}"
OUT="$DIR/results"
mkdir -p "$OUT"
SUMMARY="$OUT/SUMMARY.txt"
: > "$SUMMARY"
cd "$DIR"
for cfg in $GLOB.cfg; do
  [ -f "$cfg" ] || continue
  base="${cfg%.cfg}"
  spec="${base%%_*}"                     # Foo_variant.cfg -> Foo.tla
  [ -f "$spec.tla" ] || { echo "no $spec.tla for $cfg" | tee -a "$SUMMARY"; continue; }
  header=$(grep -vE '^\s*(INVARIANT|PROPERTY)\b' "$cfg")
  mapfile -t props < <(grep -E '^\s*(INVARIANT|PROPERTY)\b' "$cfg" | grep -v 'TypeOK')
  typeok=$(grep -E '^\s*INVARIANT\s+TypeOK' "$cfg" || true)
  [ ${#props[@]} -eq 0 ] && props=("$typeok")
  for p in "${props[@]}"; do
    name=$(echo "$p" | awk '{print $2}')
    tmpdir=$(mktemp -d)
    cp "$spec.tla" "$tmpdir/"
    { echo "$header"; echo "$typeok"; [ "$p" != "$typeok" ] && echo "$p"; } > "$tmpdir/$spec.cfg"
    log="$OUT/${base}__${name}.log"
    ( cd "$tmpdir" && timeout "${TLC_TIMEOUT:-1800}" "$JAVA" -XX:+UseParallelGC -cp "$JAR" tlc2.TLC \
        -workers "${TLC_WORKERS:-2}" -deadlock -cleanup -config "$spec.cfg" "$spec.tla" ) > "$log" 2>&1
    rc=$?
    if grep -qE "is violated|was violated" "$log"; then verdict="VIOLATED"
    elif grep -q "Temporal properties were violated\|property .* is violated" "$log"; then verdict="VIOLATED"
    elif grep -q "Model checking completed. No error has been found" "$log"; then verdict="holds"
    else verdict="ERROR(rc=$rc)"; fi
    states=$(grep -Eo '[0-9,]+ distinct states found' "$log" | tail -1)
    printf '%-34s %-32s %-10s %s\n' "$base" "$name" "$verdict" "$states" | tee -a "$SUMMARY"
    rm -rf "$tmpdir"
  done
done
