#!/bin/bash

# CPAMP_Dismantle.sh — Completely remove a native CPA Manager Plus (CPAMP)
# installation that knirv-client's cpamp_bridge.go set up, so the install
# flow can be re-tested from a clean state.
#
# This is the manual, human-triggered counterpart to
# cpamp_bridge.go's dismantleCPAMPInstall/killCPAMPProcess, which replicate
# this same logic (PID file first, then a path-scoped pkill fallback,
# then remove the directory) and run automatically — only when installCPAMP
# itself fails — so a half-finished install never blocks the next launch.
# Run this script by hand (or via `make cpamp-dismantle`) when you want to
# wipe a working install too, e.g. to test the install flow from scratch.
# Keep both in sync by hand if the installer's own layout ever changes.
#
# Scope: CPAMP only. This does NOT touch knirv-client's own embedded
# CLIProxyAPI model bridge config (model_bridge.go's state, including the CPA
# management key) — only what install-cpamp.sh itself created.
#
# Verified by actually running install-cpamp.sh end to end (native,
# CPAMP-only mode) against a live CLIProxyAPI instance: a native CPAMP
# install is entirely self-contained under its install directory — the
# installer creates nothing under $HOME/.config, /etc, systemd, cron, or any
# shell profile; it only ever generates a systemd *unit file* on disk without
# installing or enabling it. So removing the install directory (plus killing
# the running process, which isn't a filesystem artifact) is a complete
# dismantle. Specifically removed:
#   run.sh, cpa-manager-plus.{log,pid,service}, runtime/ (the versioned
#   binary + its config.json), data/ (usage.sqlite + data.key — the SQLite
#   encryption key; defaults to <install dir>/data/data.key, confirmed by a
#   real install, not something documented via env var), downloads/ (cached
#   release tarball), secrets/ (the CPAMP admin key).
#
# A failed or interrupted install can leave the server process running on
# port 18317 even after the files are gone (observed directly while testing
# this install flow) — this script kills it by PID file first, then falls
# back to a pattern match against the install directory's own runtime path,
# so a stale or missing PID file doesn't leave an orphan behind.
#
# Usage:
#   scripts/CPAMP_Dismantle.sh            # prompts for confirmation
#   scripts/CPAMP_Dismantle.sh -y         # no prompt
#   CPAMP_INSTALL_DIR=/path scripts/CPAMP_Dismantle.sh
#
# Defaults to the same directory cpamp_bridge.go's cpampInstallDir() uses:
#   Linux:   ${XDG_CONFIG_HOME:-$HOME/.config}/knirv-client/cpamp
#   macOS:   $HOME/Library/Application Support/knirv-client/cpamp

set -euo pipefail

GREEN='\033[0;32m'
YELLOW='\033[1;33m'
RED='\033[0;31m'
NC='\033[0m'

assume_yes=0
for arg in "$@"; do
  case "$arg" in
    -y|--yes) assume_yes=1 ;;
    -h|--help)
      echo "Usage: $0 [-y|--yes]"
      echo "Removes the native CPA Manager Plus install knirv-client set up."
      echo "Override the target directory with CPAMP_INSTALL_DIR."
      exit 0
      ;;
    *)
      echo -e "${RED}Unknown argument: $arg${NC}" >&2
      exit 1
      ;;
  esac
done

default_install_dir() {
  if [ -n "${CPAMP_INSTALL_DIR:-}" ]; then
    printf '%s' "$CPAMP_INSTALL_DIR"
    return
  fi
  case "$(uname -s)" in
    Darwin)
      printf '%s/Library/Application Support/knirv-client/cpamp' "$HOME"
      ;;
    *)
      printf '%s/knirv-client/cpamp' "${XDG_CONFIG_HOME:-$HOME/.config}"
      ;;
  esac
}

install_dir="$(default_install_dir)"

if [ ! -d "$install_dir" ]; then
  echo -e "${YELLOW}No CPAMP install found at: $install_dir${NC}"
  echo "Nothing to dismantle."
  exit 0
fi

echo "CPAMP install directory: $install_dir"
if [ "$assume_yes" -ne 1 ]; then
  read -r -p "This will stop CPAMP and permanently delete this directory. Continue? [y/N] " reply
  case "$reply" in
    [yY]|[yY][eE][sS]) ;;
    *) echo "Aborted."; exit 1 ;;
  esac
fi

pid_file="$install_dir/cpa-manager-plus.pid"
if [ -f "$pid_file" ]; then
  pid="$(cat "$pid_file" 2>/dev/null || true)"
  if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
    echo "Stopping CPAMP (pid $pid)…"
    kill -TERM "$pid" 2>/dev/null || true
    for _ in $(seq 1 20); do
      kill -0 "$pid" 2>/dev/null || break
      sleep 0.5
    done
    kill -0 "$pid" 2>/dev/null && kill -KILL "$pid" 2>/dev/null || true
  fi
fi

# Fallback: a failed or interrupted install can leave the server running
# even without a (or with a stale) PID file — observed directly while
# testing this script's own install flow. Match processes whose binary path
# is rooted at this specific install directory only, never a bare process
# name, so an unrelated cpa-manager-plus install elsewhere is never touched.
if pgrep -f "^${install_dir}/runtime/.*/cpa-manager-plus( |$)" >/dev/null 2>&1; then
  echo "Stopping orphaned CPAMP process(es) under this install directory…"
  pkill -TERM -f "^${install_dir}/runtime/.*/cpa-manager-plus( |$)" 2>/dev/null || true
  sleep 1
  pkill -KILL -f "^${install_dir}/runtime/.*/cpa-manager-plus( |$)" 2>/dev/null || true
fi

echo "Removing $install_dir…"
rm -rf "$install_dir"

echo -e "${GREEN}✓ CPA Manager Plus fully removed.${NC}"
echo "Next knirv-client launch will reinstall it from scratch."
