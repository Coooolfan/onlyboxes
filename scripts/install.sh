#!/usr/bin/env bash
set -euo pipefail

if ! command -v python3 >/dev/null 2>&1; then
  echo "Error: python3 is required but not found." >&2
  echo "Install Python 3 and try again." >&2
  exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
INSTALL_PY="$SCRIPT_DIR/install.py"

if [[ -f "$INSTALL_PY" ]]; then
  exec python3 "$INSTALL_PY" "$@"
fi

# Piped execution (e.g. curl | bash): download install.py from the same origin
# that served this script, so both halves come from one website deployment.
INSTALL_TMPDIR="$(mktemp -d)"
trap 'rm -rf "$INSTALL_TMPDIR"' EXIT

INSTALL_PY_URL="https://onlybox.es/install.py"
echo "Downloading install.py ..."

if command -v curl >/dev/null 2>&1; then
  curl -fsSL "$INSTALL_PY_URL" -o "$INSTALL_TMPDIR/install.py"
elif command -v wget >/dev/null 2>&1; then
  wget -q "$INSTALL_PY_URL" -O "$INSTALL_TMPDIR/install.py"
else
  echo "Error: curl or wget is required." >&2
  exit 1
fi

if [[ ! -t 0 ]] && ( : < /dev/tty ) 2>/dev/null; then
  python3 "$INSTALL_TMPDIR/install.py" ${@+"$@"} < /dev/tty
else
  python3 "$INSTALL_TMPDIR/install.py" ${@+"$@"}
fi
