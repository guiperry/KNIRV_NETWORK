#!/usr/bin/env bash
# Starts the built daemon on a temp unix socket and checks the /models/* surface a
# release depends on: all three models registered, HEART idle after startup (the health
# and registry checks never build it; only the /models/heart/decide requests below may),
# the HEAD models route answering 200 or 503, the HEART decision routes mounted under
# /models/heart/decide (POST 200 or 503; GET on the POST-only reason route 405 or 503; never a fabricated answer), HASHER validate/index/verify
# answering. Usage: smoke-models.sh <binary> [--gz]
set -euo pipefail
bin=${1:?usage: smoke-models.sh <binary> [--gz]}
tmp=$(mktemp -d)
pid=
cleanup() { [ -n "$pid" ] && kill "$pid" 2>/dev/null || true; rm -rf "$tmp"; }
trap cleanup EXIT
if [ "${2:-}" = "--gz" ]; then gunzip -c "$bin" > "$tmp/knirvmodels"; chmod +x "$tmp/knirvmodels"; bin="$tmp/knirvmodels"; fi

# The daemon's SDK package deliberately fetches its WASM core on first use in a
# normal installation.  A release smoke test runs before the matching SDK
# artifact is published, however, and must not depend on a remote mutable
# release URL.  Seed its otherwise-isolated cache with the locally built,
# version-pinned core.  This also catches a binary/core digest mismatch.
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
sdk_dir="$script_dir/../../KNIRVSDK"
stamp="$sdk_dir/go-package/internal/core/stamp.go"
sdk_version=$(sed -n 's/^[[:space:]]*Version = "\([^"]*\)".*/\1/p' "$stamp" | head -n 1)
core_src="$sdk_dir/dist/$sdk_version/knirv_core.wasm"
[ -n "$sdk_version" ] && [ -r "$core_src" ] || {
  echo "smoke: missing pinned SDK core (expected $core_src); build KNIRVSDK/dist before smoke testing" >&2
  exit 1
}
mkdir -p "$tmp/sdk/$sdk_version"
cp "$core_src" "$tmp/sdk/$sdk_version/knirv_core.wasm"
chmod 600 "$tmp/sdk/$sdk_version/knirv_core.wasm"

KNIRV_APP_DATA_DIR="$tmp/data" KNIRV_SDK_DATA_DIR="$tmp/sdk" "$bin" --headless --socket-path "$tmp/m.sock" >"$tmp/log" 2>&1 &
pid=$!
for _ in $(seq 1 600); do [ -S "$tmp/m.sock" ] && break; sleep 0.1; done
[ -S "$tmp/m.sock" ] || { echo "smoke: daemon never opened its socket"; cat "$tmp/log"; exit 1; }

get() { curl -sS --unix-socket "$tmp/m.sock" "http://models$1"; }
code() { curl -sS -o /dev/null -w '%{http_code}' --unix-socket "$tmp/m.sock" "http://models$1"; }
fail() { echo "smoke: $1"; cat "$tmp/log"; exit 1; }

reg=$(get /models/registry)
for m in hasher heart head; do echo "$reg" | grep -q "\"name\":\"$m\"" || fail "registry is missing $m: $reg"; done
echo "$(get /models/heart/health)" | grep -q '"loaded":false' || fail "HEART was built by a health check"
echo "$(get /models/registry)" | grep -q '"name":"heart","role":"generator","version":"gorgonite","ready":false,"loaded":false' || fail "registry shows HEART loaded"
for p in /models/head/models; do
  c=$(code "$p"); [ "$c" = 200 ] || [ "$c" = 503 ] || fail "$p returned $c (expected 200 or 503)"
done
echo "$(curl -sS --unix-socket "$tmp/m.sock" -X POST -d '{"prediction":1,"domain":"smoke"}' http://models/models/hasher/validate)" | grep -q '"valid":true' || fail "HASHER validate"
# Evidence index: version and embedder ids are reported (an empty index is fine).
idx=$(get /models/hasher/index/status)
echo "$idx" | grep -q '"index_version":"' || fail "index status has no version: $idx"
echo "$idx" | grep -q '"embedder_ids":\[' || fail "index status has no embedder ids: $idx"
# Verify with no llama up must degrade, never answer: gate uncommitted, not charged, no SUPPORTED/REFUTED.
ver=$(curl -sS --unix-socket "$tmp/m.sock" -X POST -d '{"text":"Paris is the capital of France.","delivery":"inline","budget_ms":3000}' http://models/models/hasher/verify)
echo "$ver" | grep -q '"degraded":true' || fail "verify did not degrade without llama: $ver"
echo "$ver" | grep -q '"gate":"uncommitted"' || fail "verify gate is not uncommitted without llama: $ver"
echo "$ver" | grep -q '"chargeable":false' || fail "a degraded verify is chargeable: $ver"
echo "$ver" | grep -Eq '"verdict":"(SUPPORTED|REFUTED)"' && fail "verify guessed a verdict without llama: $ver"
# HANDS is mounted only when KNIRV_HANDS_ENABLED=1 (pkg/models/flags.go). Its one public route is generate
# (Q169): GET is 405, POST is 200 or 503 (503 while untrained; never a fabricated answer). The other HANDS
# names have no route, so they answer a plain 404 on this socket. train is socket-only and is not probed here,
# because a probe would start a job.
post_code() { curl -sS -o /dev/null -w '%{http_code}' --unix-socket "$tmp/m.sock" -X POST -d "$2" "http://models$1"; }
if [ "${KNIRV_HANDS_ENABLED:-}" = 1 ]; then
  c=$(code /models/hands/generate); [ "$c" = 405 ] || fail "GET /models/hands/generate returned $c (expected 405)"
  c=$(post_code /models/hands/generate '{"prompt":"smoke","n":1}'); [ "$c" = 200 ] || [ "$c" = 503 ] || fail "POST /models/hands/generate returned $c (expected 200 or 503)"
  for n in status health models weights plan act; do
    c=$(code "/models/hands/$n"); [ "$c" = 404 ] || fail "GET /models/hands/$n returned $c (expected 404: no public route)"
    c=$(post_code "/models/hands/$n" '{"prompt":"smoke","n":1}'); [ "$c" = 404 ] || fail "POST /models/hands/$n returned $c (expected 404: no public route)"
  done
fi
# HEART decision core is served under /models/heart/decide once HEART builds. These requests may build HEART,
# so they run after the idle assertions above. Build failure or no checkpoint is a 503 (never a fabricated answer).
c=$(code /models/heart/decide/models); [ "$c" = 200 ] || [ "$c" = 503 ] || fail "/models/heart/decide/models returned $c (expected 200 or 503)"
c=$(post_code /models/heart/decide/reason '{"tokens":[1]}'); [ "$c" = 200 ] || [ "$c" = 503 ] || fail "POST /models/heart/decide/reason returned $c (expected 200 or 503)"
c=$(code /models/heart/decide/reason); [ "$c" = 405 ] || [ "$c" = 503 ] || fail "GET /models/heart/decide/reason returned $c (expected 405 or 503)"
echo "models smoke: ok ($(echo "$reg" | grep -o '"name":"[a-z]*"' | tr '\n' ' '))"
