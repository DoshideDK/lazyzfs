#!/usr/bin/env bash
set -euo pipefail

# Install or update the lazyzfs Yazi plugin (zfs-restore.yazi) and safely merge
# the `r` keybinding into Yazi's keymap.toml without clobbering existing config.
#
# Usage:
#   ./scripts/install-yazi-plugin.sh [--config-dir DIR] [--mode hard|soft] [--force]

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd -- "${SCRIPT_DIR}/.." && pwd)"

if [[ -x "${REPO_ROOT}/bin/lazyzfs" ]]; then
  exec "${REPO_ROOT}/bin/lazyzfs" init yazi --install "$@"
elif command -v lazyzfs >/dev/null 2>&1; then
  exec lazyzfs init yazi --install "$@"
elif command -v go >/dev/null 2>&1; then
  cd "${REPO_ROOT}"
  exec go run ./cmd/lazyzfs init yazi --install "$@"
else
  echo "Error: neither lazyzfs binary nor go toolchain was found in PATH." >&2
  exit 1
fi
