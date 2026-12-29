#!/usr/bin/env bash
# Tests scan.sh against throwaway repos. The one "live:" case downloads through scan.sh; the rest use
# the archive fetched at the start, or a stand-in. Needs bash, git, curl and python3.
# ok and bad always succeed, and the single-quoted fragments are meant literally.
# shellcheck disable=SC2015,SC2016
set -uo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export RUNNER_TEMP="$tmp/runner" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid
export GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid
mkdir -p "$RUNNER_TEMP" "$tmp/bin" "$tmp/fake"
real_path=$PATH
rc=0 n=0 out=""

version="$(sed -n 's/^VERSION=//p' "$here/scan.sh")"
case "$(uname -m)" in x86_64) arch=x64 ;; *) arch=arm64 ;; esac
curl -fsSL --retry 3 --max-time 300 -o "$tmp/archive" \
  "https://github.com/gitleaks/gitleaks/releases/download/v$version/gitleaks_${version}_linux_$arch.tar.gz" ||
  { echo "FAIL - cannot download gitleaks"; exit 1; }

# Stands in for curl: serves $SERVE to the -o path and records the URL.
cat >"$tmp/bin/curl" <<'CURL'
#!/usr/bin/env bash
while [ $# -gt 1 ]; do
  [ "$1" = -o ] && dest=$2
  shift
done
echo "$1" >>"$URLS"
cp "$SERVE" "$dest"
CURL
chmod +x "$tmp/bin/curl"
export SERVE="$tmp/archive" URLS="$tmp/urls" PATH="$tmp/bin:$PATH"

new_repo() {
  n=$((n + 1))
  repo="$tmp/repo$n"
  git init -q -b main "$repo"
  cd "$repo" || exit 1
}
commit() { git add -A && git commit -qm "${1:-change}"; }
# Built at run time so that no credential-shaped string is ever committed here.
secret() { python3 -c 'import secrets,string; print("ghp_" + "".join(secrets.choice(string.ascii_letters + string.digits) for _ in range(36)))'; }
leak() { printf 'token = "%s"\n' "$token" >"${1:-app.cfg}"; }
scan() { out="$(bash "$here/scan.sh" 2>&1)"; }
ok() { echo "ok   - $1"; }
bad() { echo "FAIL - $1"; printf '%s\n' "${out//$token/<token>}"; rc=1; }
expect() { # <name> <pass|fail> <text the output must contain>
  local code=0 got=pass
  scan || code=$?
  [ $code -eq 0 ] || got=fail
  if [ "$got" = "$2" ] && grep -qF -- "$3" <<<"$out" && ! grep -qF -- "$token" <<<"$out"; then
    ok "$1"
  else
    bad "$1 (wanted $2 with: $3)"
  fi
}
token="$(secret)"

new_repo; echo hello >a; commit
PATH=$real_path expect "live: a clean repo passes with the real download" pass "commits scanned"
[ -z "$(git status --porcelain --ignored)" ] && [ -z "$(ls -A "$RUNNER_TEMP")" ] &&
  ok "nothing is left in the workspace or RUNNER_TEMP" || bad "files left behind"

new_repo; leak; commit; rm app.cfg; commit
expect "a secret removed later is still found" fail "rule=github-pat file=app.cfg line=1"

new_repo; echo a >a; commit; git checkout -q -b other; leak; commit; git checkout -q main
expect "a secret on another branch is found" fail "secrets found"

new_repo; echo a >a; commit; git checkout -q -b other; echo b >a; commit; git checkout -q main
echo c >a; commit; git merge -q other >/dev/null 2>&1; leak a; commit merge; echo d >a; commit
merge="$(git rev-parse HEAD~1)"
expect "a secret added while resolving a merge is found" fail "commit=$merge"

new_repo; leak; echo 'app.cfg -diff' >.gitattributes; commit
expect "a -diff attribute does not hide a secret" fail "secrets found"

new_repo; leak; commit
printf '%s:app.cfg:github-pat:1\n' "$(git rev-parse HEAD)" >.gitleaksignore; commit
expect ".gitleaksignore is honoured" pass "commits scanned"

new_repo; leak; printf '[extend]\nuseDefault = true\n[allowlist]\npaths = ["app.cfg"]\n' >.gitleaks.toml; commit
expect ".gitleaks.toml is honoured" pass "commits scanned"
grep -qF '::warning::' <<<"$out" && bad "no warning when defaults are extended" || ok "no warning when defaults are extended"

new_repo; leak; printf '[[rules]]\nid = "none"\nregex = "nothing-matches-this"\n' >.gitleaks.toml; commit
expect "a config that drops the default rules warns" pass "::warning::.gitleaks.toml does not extend"

new_repo; leak; commit
printf '[extend]\nuseDefault = true\n[allowlist]\npaths = ["app.cfg"]\n' >"$tmp/allow.toml"
GITLEAKS_CONFIG="$tmp/allow.toml" expect "GITLEAKS_CONFIG in the environment is ignored" fail "secrets found"
GITLEAKS_CONFIG_TOML="$(cat "$tmp/allow.toml")" expect "GITLEAKS_CONFIG_TOML in the environment is ignored" fail "secrets found"

new_repo; leak "$(printf 'x\n::stop-commands::y ##[add-mask]z')"; commit
expect "a hostile file name is still reported" fail "rule=github-pat"
grep -q 'rule=github-pat.*add-mask' <<<"$out" &&
  ok "a file name cannot split a finding across lines" || bad "a file name cannot split a finding across lines"
grep -Ev '^::(error|warning)::' <<<"$out" | grep -qE '::|##\[' &&
  bad "a file name cannot issue a workflow command" || ok "a file name cannot issue a workflow command"

new_repo; echo a >a; printf '[[rules]]\nid = "x"\nregex = "(::stop-commands::y"\n' >.gitleaks.toml; commit
expect "gitleaks rejecting the config fails" fail "stop-commands"
grep -Ev '^::(error|warning)::' <<<"$out" | grep -qE '::|##\[' &&
  bad "gitleaks output cannot issue a workflow command" || ok "gitleaks output cannot issue a workflow command"

# The report is deleted unprinted, so look inside it with a stand-in report.py.
new_repo; leak; commit; mkdir "$tmp/peek"; cp "$here/scan.sh" "$tmp/peek/"
printf 'import sys\nif sys.argv[1] == "findings": print(open(sys.argv[2]).read())\n' >"$tmp/peek/report.py"
out="$(bash "$tmp/peek/scan.sh" 2>&1)"
grep -qF REDACTED <<<"$out" && ! grep -qF -- "$token" <<<"$out" &&
  ok "the report holds no secret" || bad "the report holds no secret"

new_repo; printf 'token = "%s" # gitleaks:allow\n' "$token" >app.cfg; commit
expect "an inline allow comment does not hide a secret" fail "secrets found"

# A zip inside `depth - 1` other zips. Git rewrites CRLF in a file marked text,
# which breaks a zip that happens to hold one, so pad until it holds none.
archive() {
  python3 - "$1" "$token" <<'PY'
import io, sys, zipfile
data, pad = b"\r\n", 0
while b"\r\n" in data:
    name, data = "app.cfg", f'token = "{sys.argv[2]}"\n{"#" * pad}'.encode()
    for n in range(int(sys.argv[1])):
        buffer = io.BytesIO()
        with zipfile.ZipFile(buffer, "w", zipfile.ZIP_DEFLATED) as z:
            z.writestr(name, data)
        name, data = f"inner{n}.zip", buffer.getvalue()
    pad += 1
open("bundle.zip", "wb").write(data)
PY
}
for depth in 1 2; do
  new_repo; archive $depth; commit
  expect "a secret $depth archive(s) deep is found" fail "file=bundle.zip!"
done
for attribute in diff -diff text; do
  new_repo; archive 1; mv bundle.zip BUNDLE.ZIP; echo "*.ZIP $attribute" >.gitattributes; commit
  expect "an archive with the $attribute attribute is opened" fail "file=BUNDLE.ZIP!"
done
new_repo; printf 'x\0\ntoken = "%s"\n' "$token" >app.cfg; commit
expect "a NUL byte does not hide a secret" fail "file=app.cfg line=2"
new_repo; leak; echo 'app.cfg binary' >.gitattributes; commit; rm .gitattributes
expect "an uncommitted attributes change does not matter" fail "secrets found"

# --- archive names gitleaks does not know
tarball() { # <file> <tar compression flag>
  mkdir -p "$tmp/tar" && leak "$tmp/tar/app.cfg" && tar -C "$tmp/tar" -c"$2"f "$repo/$1" app.cfg
}
for pair in tgz:z tbz2:j txz:J TGZ:z; do
  new_repo; tarball "b.${pair%:*}" "${pair#*:}"; commit
  expect "a .${pair%:*} file fails" fail "cannot open b.${pair%:*}"
done
rm b.TGZ; commit
expect "a removed archive still fails" fail "cannot open b.TGZ"
GITLEAKS_ACCEPT=b.TGZ expect "an accepted path passes" pass "b.TGZ: accepted unscanned"
GITLEAKS_ACCEPT=$'b.TGZ\nc.tgz' expect "an accept entry matching nothing fails" fail "c.tgz: matches no such archive"
new_repo; tarball ok.tgz z; cp ok.tgz $'\nok.tgz'; commit
GITLEAKS_ACCEPT=ok.tgz expect "an accepted path does not cover a name with a leading newline" fail "cannot open"
grep -qF 'GITLEAKS_ACCEPT: ${{ inputs.accept-unscanned }}' "$here/action.yml" &&
  ok "the action passes accept-unscanned on" || bad "the action passes accept-unscanned on"

# --- what the repo's own config weakens
new_repo; echo a >a; commit
expect "counts are stated without a config" pass "has 0 allowlist(s), 0 disabled rule(s), 0 .gitleaksignore line(s)"
config() { printf '%b' "$1" >.gitleaks.toml; commit; }
extend='[extend]\nuseDefault = true\n'
new_repo; printf '# c\n\na:b:1\nc:d:2\n' >.gitleaksignore
config "${extend}disabledRules = [\"github-pat\"]\n[[allowlists]]\npaths = [\"nothing/here\"]\n[[rules]]\nid = \"x\"\nregex = \"abc\"\n[[rules.allowlists]]\nregexes = [\"nothing-here\"]\n"
expect "allowlists, disabled rules and ignore lines are counted" pass "has 2 allowlist(s), 1 disabled rule(s), 2 .gitleaksignore line(s)"
grep -qF '::warning::gitleaks: disabled rule: github-pat' <<<"$out" && ok "a disabled rule warns" || bad "a disabled rule warns"
grep -qF 'matches everything' <<<"$out" && bad "a narrow allowlist does not warn" || ok "a narrow allowlist does not warn"
catch_all() { new_repo; config "$extend$2"; expect "$1" pass "::warning::gitleaks: allowlist 1 matches everything"; }
catch_all "a catch-all path warns" '[allowlist]\npaths = [".*"]\n'
catch_all "a catch-all regex warns" '[[allowlists]]\nregexes = [".+"]\n'
catch_all "a pattern matching the empty string warns" '[[allowlists]]\nregexes = ["^$"]\n'
catch_all "an empty stopword warns" '[[allowlists]]\nstopwords = [""]\n'
catch_all "a catch-all rule allowlist warns" '[[rules]]\nid = "x"\nregex = "abc"\n[rules.allowlist]\nregexes = [".*"]\n'
new_repo; config "${extend}[[allowlists]]\nregexes = ['[[:alpha:]](?i)zz']\n"
expect "a pattern that cannot be checked warns" pass "allowlist 1 has an uncheckable pattern"

new_repo; printf '%b' "$extend" >base.toml; config '[extend]\npath = "base.toml"\n'
expect "an extended config is followed" pass "commits scanned"
grep -qF '::warning::' <<<"$out" && bad "defaults found through extend path" || ok "defaults found through extend path"
new_repo; printf '[[rules]]\nid = "none"\nregex = "nothing[-]here"\n[[allowlists]]\npaths = ["^docs/"]\n' >base.toml
config '[extend]\npath = "base.toml"\n'
expect "an extended config without defaults warns" pass "does not extend the default rules"
grep -qF 'has 1 allowlist(s)' <<<"$out" && ok "extended allowlists are counted" || bad "extended allowlists are counted"
new_repo; printf '%b[[allowlists]]\npaths = ["^docs/"]\n' "$extend" >two.toml; printf '[extend]\npath = "two.toml"\n' >one.toml
config '[extend]\npath = "one.toml"\n'
expect "useDefault deeper than gitleaks reads warns" pass "does not extend the default rules"
grep -qF 'has 1 allowlist(s)' <<<"$out" && ok "a twice-extended allowlist is counted" || bad "a twice-extended allowlist is counted"
new_repo; config '[extend]\npath = "gone.toml"\n'
expect "an unreadable extended config warns" fail "cannot read the extended config"
new_repo; config '[[rules]\n'
expect "invalid TOML fails before the scan" fail "not valid TOML"

# --- log lines and statuses gitleaks can give, from a stand-in binary
# It must drain its input, or the writer can die of SIGPIPE and fail the pipeline.
printf '#!/bin/sh\ncat >/dev/null\n' >"$tmp/fake/sha256sum"
chmod +x "$tmp/fake/sha256sum"
stub() { # <name> <text the output must contain> <log line> <status>
  mkdir -p "$tmp/stub"
  printf '#!/bin/sh\necho "INF 1 commits scanned."\necho "%s"\nexit %s\n' "$3" "$4" >"$tmp/stub/gitleaks"
  chmod +x "$tmp/stub/gitleaks"
  tar -czf "$tmp/stub.tgz" -C "$tmp/stub" gitleaks
  rm -f "$tmp/fake/uname"
  SERVE="$tmp/stub.tgz" PATH="$tmp/fake:$PATH" expect "$1" fail "$2"
}
new_repo; echo a >a; commit
stub "an ERR line fails" "reported an error" "1:00PM ERR x" 0
stub "an FTL line fails" "reported an error" "1:00PM FTL x" 0
stub "a fatal: line fails" "reported an error" "fatal: x" 0
stub "an unexpected exit status fails" "exited with status 7" "INF x" 7
rm "$tmp/fake/sha256sum"

# git's arguments: --full-history changes nothing without a path, so only the call shows it.
real_git="$(command -v git)"
printf '#!/bin/sh\necho "$*" >>"%s"\nexec "%s" "$@"\n' "$tmp/git-calls" "$real_git" >"$tmp/fake/git"
chmod +x "$tmp/fake/git"
PATH="$tmp/fake:$PATH" expect "gitleaks runs git log" pass "commits scanned"
[ "$(grep -cE -- ' log -p -U0 -m --full-history --all ' "$tmp/git-calls")" = 2 ] &&
  ok "both git logs cover merges, full history and all refs" || bad "git log arguments"
rm "$tmp/fake/git"

real_python="$(command -v python3)"
printf '#!/bin/sh\ncase "$*" in *version_info*) exit 1 ;; esac\nexec "%s" "$@"\n' "$real_python" >"$tmp/fake/python3"
chmod +x "$tmp/fake/python3"
PATH="$tmp/fake:$PATH" expect "an old python3 is refused" fail "needs python3 3.11"
rm "$tmp/fake/python3"

mkdir "$tmp/plain" && cd "$tmp/plain" || exit 1
expect "a folder that is not a repo fails" fail "not a git repository"

new_repo; echo a >a; commit; echo b >a; commit
git clone -q --depth 1 "file://$repo" "$tmp/shallow" && cd "$tmp/shallow" || exit 1
expect "a shallow clone fails" fail "shallow clone"

new_repo
expect "a repo with no commits fails" fail "no commits were scanned"

new_repo; echo a >a; commit; echo b >b; commit
blob="$(git rev-parse HEAD~1:a)"
rm -f ".git/objects/${blob:0:2}/${blob:2}"
expect "a failing git log fails the scan" fail "reported an error"

new_repo; echo a >a; commit
for fake in "Linux riscv64" "Darwin arm64"; do
  printf '#!/bin/sh\n[ "$1" = -s ] && echo %s || echo %s\n' "${fake% *}" "${fake#* }" >"$tmp/fake/uname"
  chmod +x "$tmp/fake/uname"
  PATH="$tmp/fake:$PATH" expect "$fake is refused" fail "unsupported platform"
done

printf '#!/bin/sh\n[ "$1" = -s ] && echo Linux || echo aarch64\n' >"$tmp/fake/uname"
: >"$URLS"; : >"$tmp/empty"
SERVE="$tmp/empty" PATH="$tmp/fake:$PATH" expect "arm64 checks the arm64 archive" fail "checksum mismatch"
grep -q '_linux_arm64\.tar\.gz$' "$URLS" && ok "arm64 downloads the arm64 archive" || bad "arm64 URL"

# A tampered archive whose binary would report a clean scan.
printf '#!/bin/sh\necho "INF 1 commits scanned."\n' >"$tmp/fake/gitleaks"
chmod +x "$tmp/fake/gitleaks"
tar -czf "$tmp/tampered" -C "$tmp/fake" gitleaks
SERVE="$tmp/tampered" expect "a tampered download is never run" fail "checksum mismatch"
grep -qF 'commits scanned' <<<"$out" && bad "tampered binary ran" || ok "tampered binary did not run"

exit $rc
