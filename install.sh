#!/usr/bin/env bash

set -euo pipefail

MIN_GO_MINOR=25
GO_CACHE_DIR="${AAGENT_GO_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/brute/go}"

go_is_recent() {
  local minor
  minor="$("$1" env GOVERSION 2>/dev/null | sed -nE 's/^go1\.([0-9]+).*/\1/p')"
  [[ -n "$minor" && "$minor" -ge "$MIN_GO_MINOR" ]]
}

go_platform() {
  local os arch
  case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) return 1 ;;
  esac
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    armv6l | armv7l | armv8l) arch=armv6l ;;
    i386 | i686) arch=386 ;;
    *) return 1 ;;
  esac
  if [[ "$os" == linux && "$arch" == arm64 && "$(getconf LONG_BIT 2>/dev/null)" == 32 ]]; then
    arch=armv6l
  fi
  echo "$os-$arch"
}

download_go() {
  local platform version
  if ! platform="$(go_platform)"; then
    echo "error: Go 1.$MIN_GO_MINOR+ is required and no prebuilt Go exists for $(uname -s)/$(uname -m)." >&2
    exit 1
  fi
  version="$(curl -fsSL "https://go.dev/VERSION?m=text" | head -n 1)"
  echo "Downloading $version for $platform into $GO_CACHE_DIR..."
  rm -rf "$GO_CACHE_DIR"
  mkdir -p "$GO_CACHE_DIR"
  curl -fsSL "https://go.dev/dl/$version.$platform.tar.gz" | tar -xz -C "$GO_CACHE_DIR" --strip-components=1
}

GO_BIN="$(command -v go || true)"
if [[ -z "$GO_BIN" ]] || ! go_is_recent "$GO_BIN"; then
  GO_BIN="$GO_CACHE_DIR/bin/go"
  if ! go_is_recent "$GO_BIN"; then
    download_go
  fi
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$SCRIPT_DIR"

if [[ ! -f "go.mod" || ! -f "cmd/aagent/main.go" ]]; then
  echo "error: run this script from the brute repository root." >&2
  exit 1
fi

INSTALL_DIR="${AAGENT_INSTALL_DIR:-$HOME/.local/bin}"
PRIMARY_BIN="${AAGENT_PRIMARY_BIN:-brute}"
TMP_BIN="$(mktemp "${TMPDIR:-/tmp}/brute-build-XXXXXX")"

cleanup() {
  rm -f "$TMP_BIN"
}
trap cleanup EXIT

echo "Building brute CLI..."
"$GO_BIN" build -o "$TMP_BIN" ./cmd/aagent

mkdir -p "$INSTALL_DIR"
install -m 0755 "$TMP_BIN" "$INSTALL_DIR/$PRIMARY_BIN"

echo "Installed:"
echo "  $INSTALL_DIR/$PRIMARY_BIN"

case ":$PATH:" in
  *":$INSTALL_DIR:"*)
    echo "PATH already contains $INSTALL_DIR"
    ;;
  *)
    echo
    echo "Add this to your shell profile to use the command from any directory:"
    echo "  export PATH=\"$INSTALL_DIR:\$PATH\""
    ;;
esac

echo
echo "Try:"
echo "  $PRIMARY_BIN --help"
echo "  $PRIMARY_BIN --port 0"
