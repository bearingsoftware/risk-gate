#!/usr/bin/env bash
# Proves the depguard rules in .golangci.yml: an allowed tree passes and each crossing import fails.
# Needs go and golangci-lint on PATH.
set -u

repo="$(cd "$(dirname "$0")/.." && pwd)"
mod=github.com/bearingsoftware/risk-gate
work="$(mktemp -d)" || exit 1
trap 'rm -rf "$work"' EXIT

# The fixtures live outside the repo, where a mise shim finds no version, so take the pinned tools from here.
if command -v mise >/dev/null; then
  bins="$(cd "$repo" && mise bin-paths)" || exit 1
  PATH="${bins//$'\n'/:}:$PATH"
fi

pkg() { # <tree> <file> [imported package]...
  local file="$work/$1/$2" p name
  name="$(basename "$(dirname "$file")")"
  mkdir -p "$(dirname "$file")"
  {
    echo "package $name"
    shift 2
    if [ $# -gt 0 ]; then
      printf '\nimport (\n'
      for p in $(printf '%s\n' "$@" | LC_ALL=C sort); do printf '\t_ "%s"\n' "$mod/$p"; done
      echo ")"
    fi
  } >"$file"
}

tree() { # <name>
  mkdir -p "$work/$1"
  cp "$repo/.golangci.yml" "$work/$1/"
  printf 'module %s\n\ngo 1.27\n' "$mod" >"$work/$1/go.mod"
  local p
  for p in cmd/x internal/{score,tiers,decision,sarif,gh,classify,run,ghfake}; do
    pkg "$1" "$p/stub.go"
  done
}

lint() { (cd "$work/$1" && golangci-lint run --default=none --enable=depguard ./... 2>&1); }

rc=0

tree clean
pkg clean cmd/x/a.go internal/{score,tiers,decision,sarif,gh,classify,run}
pkg clean internal/score/a.go internal/{tiers,decision}
pkg clean internal/classify/a.go internal/decision
pkg clean internal/run/a.go internal/{score,tiers,decision,sarif,gh,classify}
pkg clean internal/ghfake/a.go internal/gh
pkg clean internal/run/a_test.go internal/ghfake
if out="$(lint clean)"; then
  echo "ok   - allowed imports pass"
else
  echo "FAIL - allowed imports"; echo "$out"; rc=1
fi

n=0
crossing() { # <file> <imported package> <rule message>
  local out code
  n=$((n + 1))
  tree "v$n"
  pkg "v$n" "$1" "$2"
  out="$(lint "v$n")"
  code=$?
  # A missing or misconfigured tool also exits non-zero, so a failure only counts with the rule's message.
  if [ $code -ne 0 ] && grep -qF -- "$3" <<<"$out" && grep -qF -- "(depguard)" <<<"$out"; then
    echo "ok   - $1 cannot import $2"
  else
    echo "FAIL - $1 imported $2: exit $code"; echo "$out"; rc=1
  fi
}

free="score, tiers, decision and sarif stay free of I/O layers"
for from in score tiers decision sarif; do
  for to in internal/gh internal/classify internal/run cmd/x; do
    crossing "internal/$from/a.go" "$to" "$free"
  done
done
for to in internal/{score,tiers,decision,sarif,classify,run,ghfake} cmd/x; do
  crossing internal/gh/a.go "$to" "gh imports no other internal package"
done
crossing internal/classify/a.go internal/run "classify never imports run"
crossing internal/classify/a.go internal/gh "classify never imports gh"
for from in cmd/x internal/run internal/score; do
  crossing "$from/a.go" internal/ghfake "ghfake is for tests only"
done

exit $rc
