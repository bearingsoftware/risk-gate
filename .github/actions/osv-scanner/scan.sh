#!/usr/bin/env bash
# Scans every tracked lockfile of the repository in the working directory with a pinned osv-scanner.
set -euo pipefail

fail() { echo "::error::osv-scanner: $1"; exit 1; }

# renovate: datasource=github-releases depName=google/osv-scanner
VERSION=2.8.1
SHA256_AMD64=57f5f728d1d2e5fe74c38e9e900d3ce707316b206360cfc3a798eb997d183b1f
SHA256_ARM64=883a9bd165b837e92a745ec87d7a307d663420009f553d1a78415a399a7d63fc

platform="$(uname -s)/$(uname -m)"
case "$platform" in
  Linux/x86_64) arch=amd64 sha=$SHA256_AMD64 ;;
  Linux/aarch64 | Linux/arm64) arch=arm64 sha=$SHA256_ARM64 ;;
  *) fail "unsupported platform $platform: only Linux x64 and arm64" ;;
esac

here="$(cd "$(dirname "$0")" && pwd)"
python3 -I -c 'import sys; sys.exit(sys.version_info < (3, 11))' || fail "needs python3 3.11 or newer"
top="$(git rev-parse --show-toplevel 2>/dev/null)" || fail "not a git repository"
cd "$top"

# Refuse a bad exclude list or ignore file before anything is downloaded.
python3 -I "$here/scan.py" check

work="$(mktemp -d "${RUNNER_TEMP:?}/osv-scanner.XXXXXX")"
trap 'rm -rf "$work"' EXIT

curl -fsSL --retry 3 --retry-all-errors --connect-timeout 20 --max-time 300 \
  -o "$work/osv-scanner" \
  "https://github.com/google/osv-scanner/releases/download/v${VERSION}/osv-scanner_linux_${arch}" ||
  fail "download failed"
echo "$sha  $work/osv-scanner" | sha256sum -c --status - || fail "checksum mismatch"
chmod +x "$work/osv-scanner"

python3 -I "$here/scan.py" run "$work/osv-scanner"
