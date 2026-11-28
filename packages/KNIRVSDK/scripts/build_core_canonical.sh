#!/usr/bin/env bash
# Canonical build of the SDK core knirv_core.wasm (WASI build, the one the Go
# package embeds and verify-sdk-core checks).
#
# Why: Cargo's crate disambiguator (-C metadata) includes each package's absolute
# source path, so the same sources built from two checkout paths produce two
# different wasm files (see scripts/sdk-dist.mjs, repro). --remap-path-prefix does
# not change that. This script takes the checkout path out of the build: it copies
# core/ and bindings/wasi/ to ONE fixed absolute build root, builds there with the
# pinned toolchain, and writes the wasm plus its .sha256 record.
#
# usage: build_core_canonical.sh [OUT_DIR]
#   OUT_DIR                 where knirv_core.wasm and knirv_core.wasm.sha256 are
#                           written (default: <SDK>/dist/<version>, the version from
#                           go-package/internal/core/stamp.go)
#   KNIRV_CORE_CANON        fixed build root (default /tmp/knirv-core-build). When set it
#                           must be an absolute path whose basename is exactly
#                           knirv-core-build, under /tmp or under KNIRV_CORE_SCRATCH_PREFIX
#                           (an absolute directory, not / or HOME), with no . or .. parts,
#                           no trailing slash, no symlink at the root or its -target dir.
#                           Set-but-empty is refused. Anything else is refused before any rm.
#   KNIRV_CORE_SCRATCH_PREFIX  optional absolute directory allowed as a parent of CANON
#   KNIRV_CORE_TOOLCHAIN    required rustc and cargo version (default 1.94.1, the
#                           release toolchain recorded in dist/<version>/manifest.json)
#
# Network: cargo fetches crates from crates.io for --locked; nothing else is
# downloaded (no wasm, no release artifact). The script never runs wasm-opt or npm.
set -euo pipefail

SDK=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
TOOLCHAIN=${KNIRV_CORE_TOOLCHAIN:-1.94.1}

fail() { echo "build_core_canonical: $*" >&2; exit 1; }

# The build root is removed with rm -rf below, so every rm target is checked first.
# The default is fixed; an override is accepted only in the allowlisted shape.
if [ "${KNIRV_CORE_CANON+set}" = set ]; then CANON=$KNIRV_CORE_CANON; else CANON=/tmp/knirv-core-build; fi
TARGET_DIR="$CANON-target"

# real_under ROOT PATH: succeeds when PATH (symlinks resolved) lies inside ROOT (symlinks resolved).
real_under() {
  local r p
  r=$(realpath -m -- "$1") || return 1
  p=$(realpath -m -- "$2") || return 1
  case "$p/" in "$r"/*) return 0 ;; esac
  return 1
}

check_canon() {
  local c=$1 base parent under=0 p
  [ -n "$c" ] || fail "KNIRV_CORE_CANON is set but empty"
  case "$c" in /*) ;; *) fail "KNIRV_CORE_CANON must be an absolute path: '$c'" ;; esac
  case "$c" in */) fail "KNIRV_CORE_CANON must not end with /: '$c'" ;; esac
  case "$c" in *//*) fail "KNIRV_CORE_CANON must not contain //: '$c'" ;; esac
  case "/$c/" in */./*|*/../*) fail "KNIRV_CORE_CANON must not contain . or .. parts: '$c'" ;; esac
  base=${c##*/}
  [ "$base" = knirv-core-build ] || fail "KNIRV_CORE_CANON basename must be exactly knirv-core-build: '$c'"
  parent=${c%/*}
  [ -n "$parent" ] || parent=/
  case "$parent" in /|"$HOME") fail "refusing parent '$parent' for the build root" ;; esac

  if real_under /tmp "$parent"; then under=1; fi
  if [ -n "${KNIRV_CORE_SCRATCH_PREFIX:-}" ]; then
    p=$KNIRV_CORE_SCRATCH_PREFIX
    case "$p" in /*) ;; *) fail "KNIRV_CORE_SCRATCH_PREFIX must be absolute: '$p'" ;; esac
    case "$p" in */) fail "KNIRV_CORE_SCRATCH_PREFIX must not end with /: '$p'" ;; esac
    case "/$p/" in */./*|*/../*) fail "KNIRV_CORE_SCRATCH_PREFIX must not contain . or .. parts" ;; esac
    case "$p" in /|"$HOME") fail "refusing KNIRV_CORE_SCRATCH_PREFIX '$p'" ;; esac
    [ ! -L "$p" ] || fail "refusing symlink KNIRV_CORE_SCRATCH_PREFIX: '$p'"
    if real_under "$p" "$parent"; then under=1; fi
  fi
  [ "$under" = 1 ] || fail "parent of KNIRV_CORE_CANON must be /tmp or KNIRV_CORE_SCRATCH_PREFIX: '$parent'"

  # Nothing that is itself a symlink may be removed, and the build root must not
  # lead into the checkout.
  [ ! -L "$c" ] || fail "refusing symlink at build root: '$c'"
  [ ! -L "$c-target" ] || fail "refusing symlink at target dir: '$c-target'"
  real_under "$SDK" "$parent" && fail "KNIRV_CORE_CANON must not be inside the checkout ($SDK)"
  return 0
}

check_canon "$CANON"

# Fail closed unless the pinned toolchain is the one on PATH. No rustup call: the
# CI step installs the toolchain (dtolnay/rust-toolchain with toolchain: 1.94.1).
cargo_ver=$(cargo --version | awk '{print $2}') || fail "cargo not found"
rustc_ver=$(rustc --version | awk '{print $2}') || fail "rustc not found"
[ "$cargo_ver" = "$TOOLCHAIN" ] || fail "cargo is $cargo_ver, need $TOOLCHAIN"
[ "$rustc_ver" = "$TOOLCHAIN" ] || fail "rustc is $rustc_ver, need $TOOLCHAIN"

stamp="$SDK/go-package/internal/core/stamp.go"
version=$(grep -oP '^\s*Version\s*=\s*"\K[^"]+' "$stamp" || true)
[ -n "$version" ] || fail "cannot read Version from $stamp"
OUT=${1:-$SDK/dist/$version}
case "$OUT" in /*) ;; *) OUT="$PWD/$OUT" ;; esac

# Fresh build root every run, so no file from an earlier source tree can leak in.
rm -rf "$CANON" "$TARGET_DIR"
mkdir -p "$CANON"
(cd "$SDK" && tar --exclude=target -cf - core bindings/wasi) | tar -C "$CANON" -xf -

# Remap the paths that end up as strings in the wasm (panic and file!() locations):
# the build root, the cargo home (registry sources) and the toolchain sysroot (std
# sources). Without this the digest also depends on the runner's home directories.
# The crate disambiguator is already fixed by the canonical root above.
CARGO_HOME_DIR=${CARGO_HOME:-$HOME/.cargo}
SYSROOT=$(rustc --print sysroot)
REMAP="--remap-path-prefix=$CANON=/knirv-core --remap-path-prefix=$CARGO_HOME_DIR=/cargo-home --remap-path-prefix=$SYSROOT=/rust-sysroot"

CARGO_TARGET_DIR="$TARGET_DIR" RUSTFLAGS="${RUSTFLAGS:-} $REMAP" cargo build --release --locked --target wasm32-wasip1 \
  --manifest-path "$CANON/bindings/wasi/Cargo.toml"

mkdir -p "$OUT"
cp "$TARGET_DIR/wasm32-wasip1/release/knirv_core.wasm" "$OUT/knirv_core.wasm"
(cd "$OUT" && sha256sum knirv_core.wasm > knirv_core.wasm.sha256)
echo "build_core_canonical: root=$CANON version=$version toolchain=$TOOLCHAIN"
echo "build_core_canonical: $(cut -d' ' -f1 "$OUT/knirv_core.wasm.sha256")  $OUT/knirv_core.wasm"
