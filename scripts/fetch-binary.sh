#!/bin/sh
# fetch-binary.sh — provision ./asmeta in a checkout without requiring a Go
# toolchain.
#
# Downloads the prebuilt binary attached to the GitHub release on top of
# CHANGELOG.md (the last one this checkout contains), and falls back to
# building from source when there is no usable asset (unsupported platform,
# missing release) or the download fails. Exits non-zero only when neither path
# works. Commits after that release are not in the downloaded binary.
#
# Set ASMETA_BUILD_FROM_SOURCE=1 to skip the download and always compile
# locally (for users who prefer not to run prebuilt binaries):
#   ASMETA_BUILD_FROM_SOURCE=1 scripts/fetch-binary.sh
set -eu

cd "$(dirname "$0")/.."

VERSION="$(sed -n 's/^## v\([0-9][0-9.]*\) .*/\1/p' CHANGELOG.md | head -n 1)"
if [ -z "$VERSION" ]; then
  echo "fetch-binary: could not read a version from CHANGELOG.md" >&2
  exit 1
fi

case "$(uname -s)" in
  Darwin) OS=darwin ;;
  Linux)  OS=linux ;;
  *)      OS="" ;;
esac
case "$(uname -m)" in
  arm64 | aarch64) ARCH=arm64 ;;
  x86_64)          ARCH=amd64 ;;
  *)               ARCH="" ;;
esac

URL="https://github.com/asumaran/asmeta/releases/download/v${VERSION}/asmeta-${OS}-${ARCH}"

if [ "${ASMETA_BUILD_FROM_SOURCE:-0}" = "1" ]; then
  echo "fetch-binary: ASMETA_BUILD_FROM_SOURCE=1, skipping release download"
elif [ -n "$OS" ] && [ -n "$ARCH" ] && command -v curl >/dev/null 2>&1; then
  tmp="$(mktemp)"
  if curl -fsSL --retry 2 -o "$tmp" "$URL"; then
    chmod +x "$tmp"
    mv "$tmp" asmeta
    echo "fetch-binary: installed asmeta-${OS}-${ARCH} from release v${VERSION}"
    exit 0
  fi
  rm -f "$tmp"
  echo "fetch-binary: no usable release asset at ${URL}; falling back to go build" >&2
fi

if command -v go >/dev/null 2>&1; then
  go build -ldflags "-X main.version=v${VERSION}-source" -o asmeta .
  echo "fetch-binary: built asmeta from source (v${VERSION}-source)"
  exit 0
fi

echo "fetch-binary: could not download a release binary and Go is not installed" >&2
exit 1
