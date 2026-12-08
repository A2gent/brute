#!/usr/bin/env bash

set -euo pipefail

if ! command -v curl >/dev/null 2>&1; then
  echo "error: curl is required but was not found in PATH." >&2
  exit 1
fi

if ! command -v tar >/dev/null 2>&1; then
  echo "error: tar is required but was not found in PATH." >&2
  exit 1
fi

REPO="${BRUTE_GITHUB_REPO:-A2gent/brute}"
REF="${BRUTE_GITHUB_REF:-main}"
ARCHIVE_URL="https://github.com/${REPO}/archive/${REF}.tar.gz"
TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/brute-install-XXXXXX")"

cleanup() {
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT

prebuilt_asset() {
  [[ "$(uname -s)" == Linux ]] || return 1
  case "$(uname -m)" in
    x86_64 | amd64) echo brute-linux-amd64 ;;
    aarch64 | arm64)
      if [[ "$(getconf LONG_BIT 2>/dev/null)" == 32 ]]; then echo brute-linux-armv6; else echo brute-linux-arm64; fi
      ;;
    armv6l | armv7l | armv8l) echo brute-linux-armv6 ;;
    *) return 1 ;;
  esac
}

if [[ "$REF" == main && -z "${BRUTE_FROM_SOURCE:-}" ]] && ASSET="$(prebuilt_asset)"; then
  echo "Downloading prebuilt ${ASSET} from ${REPO}..."
  if curl -fsSL "https://github.com/${REPO}/releases/download/latest/${ASSET}" -o "$TMP_DIR/brute"; then
    INSTALL_DIR="${AAGENT_INSTALL_DIR:-$HOME/.local/bin}"
    PRIMARY_BIN="${AAGENT_PRIMARY_BIN:-brute}"
    mkdir -p "$INSTALL_DIR"
    install -m 0755 "$TMP_DIR/brute" "$INSTALL_DIR/$PRIMARY_BIN"
    echo "Installed: $INSTALL_DIR/$PRIMARY_BIN"
    case ":$PATH:" in
      *":$INSTALL_DIR:"*) ;;
      *) echo "Add to your shell profile: export PATH=\"$INSTALL_DIR:\$PATH\"" ;;
    esac
    exit 0
  fi
  echo "Prebuilt binary unavailable, building from source instead."
fi

echo "Downloading ${REPO}@${REF}..."
curl -fsSL "$ARCHIVE_URL" -o "$TMP_DIR/brute.tar.gz"
tar -xzf "$TMP_DIR/brute.tar.gz" -C "$TMP_DIR"

SRC_DIR="$(find "$TMP_DIR" -mindepth 1 -maxdepth 1 -type d | head -n 1)"
if [[ -z "$SRC_DIR" || ! -f "$SRC_DIR/install.sh" ]]; then
  echo "error: downloaded archive does not contain install.sh at repo root." >&2
  exit 1
fi

(
  cd "$SRC_DIR"
  ./install.sh
)
