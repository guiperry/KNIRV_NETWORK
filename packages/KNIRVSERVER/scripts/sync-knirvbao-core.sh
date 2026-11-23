#!/usr/bin/env bash
# Sync the KNIRVBAO plugin and outer server's embedded knirv_core.wasm files and
# pin constants with the current KNIRVSDK core stamp, so `make release` cannot
# ship a stale pin.
#
# The plugin and outer server both embed the same core. Their version/digest
# pins must match packages/KNIRVSDK/go-package/internal/core/stamp.go. This
# script copies the matching WASM from the SDK dist dir, verifies its SHA-256
# against the stamp digest, and rewrites both sets of constants. Run as a
# pre-step of `knirvbao-build`.
set -euo pipefail

server_dir=$(cd "$(dirname "$0")/.." && pwd)
plugin_dir="$server_dir/pkg/embedded/knirvbao/plugin"
embedded_dir="$server_dir/pkg/embedded/knirvbao"
sdk_dir=${KNIRVSDK_DIR:-"$server_dir/../KNIRVSDK"}
stamp="$sdk_dir/go-package/internal/core/stamp.go"
core_go="$plugin_dir/core.go"
assets_dir="$plugin_dir/assets"
embedded_go="$embedded_dir/embedded.go"
embedded_assets_dir="$embedded_dir/assets"

[ -f "$stamp" ] || { echo "sync-knirvbao-core: cannot find SDK stamp at $stamp" >&2; exit 1; }
[ -f "$core_go" ] || { echo "sync-knirvbao-core: cannot find $core_go" >&2; exit 1; }
[ -f "$embedded_go" ] || { echo "sync-knirvbao-core: cannot find $embedded_go" >&2; exit 1; }

version=$(grep -oP 'Version\s*=\s*"\K[^"]+' "$stamp")
digest=$(grep -oP 'Digest\s*=\s*"\K[^"]+' "$stamp")
[ -n "$version" ] && [ -n "$digest" ] || { echo "sync-knirvbao-core: failed to parse Version/Digest from stamp" >&2; exit 1; }

# Prefer the released dist artifact for this version; fall back to the WASI build.
wasm_src="$sdk_dir/dist/$version/knirv_core.wasm"
if [ ! -f "$wasm_src" ]; then
  wasm_src="$sdk_dir/bindings/wasi/target/wasm32-wasip1/release/knirv_core.wasm"
fi
[ -f "$wasm_src" ] || { echo "sync-knirvbao-core: no knirv_core.wasm for version $version (looked in dist/$version and bindings/wasi build)" >&2; exit 1; }

actual=$(sha256sum "$wasm_src" | awk '{print $1}')
if [ "$actual" != "$digest" ]; then
  echo "sync-knirvbao-core: wasm digest $actual does not match SDK stamp $digest" >&2
  exit 1
fi

mkdir -p "$assets_dir"
cp "$wasm_src" "$assets_dir/knirv_core.wasm"
mkdir -p "$embedded_assets_dir"
cp "$wasm_src" "$embedded_assets_dir/knirv_core.wasm"

# Rewrite the two pin constants without touching anything else in core.go.
tmp=$(mktemp)
awk -v v="$version" -v d="$digest" '
  /^const embeddedCoreVersion = / { print "const embeddedCoreVersion = \"" v "\""; next }
  /^const embeddedCoreDigest = /  { print "const embeddedCoreDigest = \"" d "\"";  next }
  { print }
' "$core_go" > "$tmp"
mv "$tmp" "$core_go"

# Keep the launcher-side core pin in lockstep with the plugin.  The launcher
# needs the core before it can discover root.key / boot.key, so it cannot rely
# on the plugin's nested Go module at runtime.
tmp=$(mktemp)
awk -v v="$version" -v d="$digest" '
  /^[[:space:]]*SDKCoreVersion = / { print "\tSDKCoreVersion = \"" v "\""; next }
  /^[[:space:]]*SDKCoreDigest = /  { print "\tSDKCoreDigest  = \"" d "\""; next }
  { print }
' "$embedded_go" > "$tmp"
mv "$tmp" "$embedded_go"

echo "sync-knirvbao-core: pinned plugin and launcher cores to v$version ($digest)"
