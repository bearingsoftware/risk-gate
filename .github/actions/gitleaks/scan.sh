#!/usr/bin/env bash
# Scans every ref of the repository in the working directory with a pinned gitleaks.
set -euo pipefail

fail() { echo "::error::gitleaks: $1"; exit 1; }
# Log text carries repo content: break anything the runner would read as a workflow command.
sanitise() { tr '\r' ' ' | sed -e ':a' -e 's/::/: :/' -e 'ta' -e 's/##\[/## [/g'; }

# renovate: datasource=github-releases depName=gitleaks/gitleaks
VERSION=8.30.1
SHA256_X64=551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb
SHA256_ARM64=e4a487ee7ccd7d3a7f7ec08657610aa3606637dab924210b3aee62570fb4b080

platform="$(uname -s)/$(uname -m)"
case "$platform" in
  Linux/x86_64) arch=x64 sha=$SHA256_X64 ;;
  Linux/aarch64 | Linux/arm64) arch=arm64 sha=$SHA256_ARM64 ;;
  *) fail "unsupported platform $platform: only Linux x64 and arm64" ;;
esac

here="$(cd "$(dirname "$0")" && pwd)"
python3 -I -c 'import sys; sys.exit(sys.version_info < (3, 11))' || fail "needs python3 3.11 or newer"
top="$(git rev-parse --show-toplevel 2>/dev/null)" || fail "not a git repository"
cd "$top"
[ "$(git rev-parse --is-shallow-repository)" = false ] ||
  fail "shallow clone, the history scan would be partial: check out with fetch-depth: 0"

# gitleaks picks archives by name and does not know these, so they would pass unopened.
git log --all -m --full-history --diff-filter=d --format= --name-only -z |
  python3 -I "$here/report.py" archives ||
  fail "history holds archives that cannot be scanned"

work="$(mktemp -d "${RUNNER_TEMP:?}/gitleaks.XXXXXX")"
trap 'rm -rf "$work"' EXIT

curl -fsSL --retry 3 --retry-all-errors --connect-timeout 20 --max-time 300 \
  -o "$work/gitleaks.tar.gz" \
  "https://github.com/gitleaks/gitleaks/releases/download/v${VERSION}/gitleaks_${VERSION}_linux_${arch}.tar.gz" ||
  fail "download failed"
echo "$sha  $work/gitleaks.tar.gz" | sha256sum -c --status - || fail "checksum mismatch"
tar -xzf "$work/gitleaks.tar.gz" -C "$work" gitleaks

python3 -I "$here/report.py" config "$top"

# A config from the job's environment would replace the repo's own.
unset GITLEAKS_CONFIG GITLEAKS_CONFIG_TOML

# A committed .gitattributes could decide which files are text. git reads it from the work tree,
# the current directory and the index, so run git from an empty folder with no index.
gitdir="$(git rev-parse --absolute-git-dir)"
mkdir "$work/empty"
unset GIT_ATTR_SOURCE
config=()
[ ! -f .gitleaks.toml ] || config=(--config .gitleaks.toml)

# scan <name> <git log options>: writes $work/<name>.json and sets $status.
scan() {
  status=0
  GIT_DIR="$gitdir" GIT_INDEX_FILE="$work/no-index" \
    "$work/gitleaks" git --no-banner --no-color --redact --exit-code 3 \
    --ignore-gitleaks-allow --max-archive-depth 2 \
    --report-format json --report-path "$work/$1.json" \
    "${config[@]}" --gitleaks-ignore-path "$top" \
    --log-opts="$2" "$work/empty" >"$work/$1.log" 2>&1 || status=$?
  sanitise <"$work/$1.log"
  # gitleaks exits 0 when git log fails or yields nothing, so read the log too.
  if grep -Eq '(^| )(ERR|FTL) |fatal:' "$work/$1.log"; then fail "gitleaks reported an error"; fi
  case "$status" in
    0 | 3) ;;
    *) fail "gitleaks exited with status $status" ;;
  esac
}

# -m with --all scans merge commits, where conflict resolutions land.
# --text reads files holding NUL bytes too.
scan text "-m --full-history --all --text"
text=$status
grep -Eq '(^| )[1-9][0-9]* commits scanned' "$work/text.log" || fail "no commits were scanned"

# gitleaks only opens an archive that git calls binary, which --text prevents.
paths=""
for ext in zip tar gz bz2 xz zst 7z rar br lz4 sz; do
  paths="$paths :(icase)*.$ext"
done
scan archives "-m --full-history --all --diff-filter=d --$paths"

if [ "$text" = 3 ] || [ "$status" = 3 ]; then
  [ "$text" != 3 ] || python3 -I "$here/report.py" findings "$work/text.json"
  [ "$status" != 3 ] || python3 -I "$here/report.py" findings "$work/archives.json"
  fail "secrets found"
fi
