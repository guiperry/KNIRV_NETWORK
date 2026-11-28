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

mode=${1:-sync}
case "$mode" in
  sync|--verify) ;;
  *)
    echo "usage: $(basename "$0") [--verify]" >&2
    exit 2
    ;;
esac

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
# Refuse a symlink at any component of a destination path below the server
# root. This covers both wasm assets (plain cp follows a symlinked destination),
# both pin files, and the parent dirs that hold the pin rewrites' temp files.
# Every check runs before any mkdir/cp/mktemp, so refusal writes nothing.
# Symlinks at or above the server root, and a swap after this check, are out
# of scope.
refuse_symlink_chain() {
  local path=$1 rel part cur
  local -a parts
  rel=${path#"$server_dir"/}
  [ "$rel" != "$path" ] || { echo "sync-knirvbao-core: destination $path is outside $server_dir" >&2; exit 1; }
  cur=$server_dir
  IFS=/ read -r -a parts <<< "$rel"
  for part in "${parts[@]}"; do
    [ -n "$part" ] || continue
    cur="$cur/$part"
    if [ -L "$cur" ]; then
      echo "sync-knirvbao-core: refusing symlink $cur" >&2
      exit 1
    fi
  done
}
refuse_symlink_chain "$core_go"
refuse_symlink_chain "$embedded_go"
refuse_symlink_chain "$assets_dir/knirv_core.wasm"
refuse_symlink_chain "$embedded_assets_dir/knirv_core.wasm"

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

if [ "$mode" = "sync" ]; then
  mkdir -p "$assets_dir"
  cp "$wasm_src" "$assets_dir/knirv_core.wasm"
  mkdir -p "$embedded_assets_dir"
  cp "$wasm_src" "$embedded_assets_dir/knirv_core.wasm"

  # Rewrite the two pin constants without touching anything else in core.go.
  # Rewrites are not atomic across both files, but temp files stay beside their
  # destination and are removed if a later step fails.
  # Mode retention is verified by the chmod restores below. `stat -L` resolves
  # a regular file; symlinks are refused above, so -L is equivalent to stat -c
  # here rather than being tested in its own right.
  core_go_mode=$(stat -Lc %a "$core_go")
  core_tmp=
  embedded_tmp=
  trap 'rm -f "$core_tmp" "$embedded_tmp"' EXIT
  core_tmp=$(mktemp "$plugin_dir/.core.go.XXXXXX")
  embedded_tmp=$(mktemp "$embedded_dir/.embedded.go.XXXXXX")
  awk -v v="$version" -v d="$digest" '
    /^const embeddedCoreVersion = / { print "const embeddedCoreVersion = \"" v "\""; next }
    /^const embeddedCoreDigest = /  { print "const embeddedCoreDigest = \"" d "\"";  next }
    { print }
  ' "$core_go" > "$core_tmp"
  mv "$core_tmp" "$core_go"
  chmod "$core_go_mode" "$core_go"

  # Keep the launcher-side core pin in lockstep with the plugin. The launcher
  # needs the core before it can discover root.key / boot.key, so it cannot rely
  # on the plugin's nested Go module at runtime.
  embedded_go_mode=$(stat -Lc %a "$embedded_go")
  awk -v v="$version" -v d="$digest" '
    /^[[:space:]]*SDKCoreVersion[[:space:]]*=/ { print "\tSDKCoreVersion = \"" v "\""; next }
    /^[[:space:]]*SDKCoreDigest[[:space:]]*=/  { print "\tSDKCoreDigest  = \"" d "\""; next }
    { print }
  ' "$embedded_go" > "$embedded_tmp"
  mv "$embedded_tmp" "$embedded_go"
  chmod "$embedded_go_mode" "$embedded_go"
  trap - EXIT
fi

# A successful copy is insufficient: fail the build unless every generated
# pin and both embedded copies are byte-for-byte tied to the SDK stamp.
expect_line() {
  local file=$1 expected=$2 label=$3
  grep -Fqx "$expected" "$file" || {
    echo "sync-knirvbao-core: $label does not match SDK stamp" >&2
    exit 1
  }
}

expect_sha256() {
  local file=$1 label=$2
  [ -f "$file" ] || { echo "sync-knirvbao-core: missing $label: $file" >&2; exit 1; }
  local got
  got=$(sha256sum "$file" | awk '{print $1}')
  [ "$got" = "$digest" ] || {
    echo "sync-knirvbao-core: $label digest $got does not match SDK stamp $digest" >&2
    exit 1
  }
}

expect_line "$core_go" "const embeddedCoreVersion = \"$version\"" "plugin core version"
expect_line "$core_go" "const embeddedCoreDigest = \"$digest\"" "plugin core digest"
expect_line "$embedded_go" "$(printf '\tSDKCoreVersion = \"%s\"' "$version")" "launcher core version"
expect_line "$embedded_go" "$(printf '\tSDKCoreDigest  = \"%s\"' "$digest")" "launcher core digest"
expect_sha256 "$assets_dir/knirv_core.wasm" "plugin core asset"
expect_sha256 "$embedded_assets_dir/knirv_core.wasm" "launcher core asset"

echo "sync-knirvbao-core: verified plugin and launcher cores at v$version ($digest)"
