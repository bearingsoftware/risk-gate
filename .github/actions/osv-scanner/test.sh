#!/usr/bin/env bash
# Tests scan.sh and scan.py against throwaway repos, with a stand-in scanner. Only the two "live:"
# cases at the end download the real one. Needs bash, git, curl, python3, and go for one live case.
# ok and bad always succeed, and the single-quoted fragments are meant literally.
# shellcheck disable=SC2015,SC2016
set -uo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
export RUNNER_TEMP="$tmp/runner" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid
export GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid
unset OSV_EXCLUDE
mkdir -p "$RUNNER_TEMP" "$tmp/bin" "$tmp/fake"
real_path=$PATH
rc=0 n=0 out=""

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
export SERVE="$tmp/empty" URLS="$tmp/urls" PATH="$tmp/bin:$PATH"

new_repo() {
  n=$((n + 1))
  repo="$tmp/repo$n"
  git init -q -b main "$repo"
  cd "$repo" || exit 1
}
track() { git add -A; }
ok() { echo "ok   - $1"; }
bad() { echo "FAIL - $1"; printf '%s\n' "$out"; rc=1; }
judge() { # <name> <pass|fail> <text the output must contain> <exit code>
  local got=pass
  [ "$4" -eq 0 ] || got=fail
  if [ "$got" = "$2" ] && grep -qF -- "$3" <<<"$out"; then ok "$1"; else bad "$1 (wanted $2 with: $3)"; fi
}
expect() { local code=0; out="$(bash "$here/scan.sh" 2>&1)" || code=$?; judge "$@" $code; }
check() { local code=0; out="$(python3 -I "$here/scan.py" check 2>&1)" || code=$?; judge "$@" $code; }
# scan.py against a stand-in scanner: <name> <pass|fail> <text> <stand-in output> <stand-in status>
stub() {
  local code=0
  printf '#!/bin/sh\ncat <<"OUT"\n%s\nOUT\nexit %s\n' "$4" "$5" >"$tmp/fake/scanner"
  chmod +x "$tmp/fake/scanner"
  out="$(python3 -I "$here/scan.py" run "$tmp/fake/scanner" 2>&1)" || code=$?
  judge "$1" "$2" "$3" $code
}

gomod() { printf 'module example.invalid/a\n\ngo 1.26\n' >"${1:-go.mod}"; }

# --- discovery and exclusions: every name the scanner reads
for name in Cargo.lock Gemfile.lock Pipfile.lock buildscript-gradle.lockfile bun.lock \
  cabal.project.freeze composer.lock conan.lock go.mod gems.locked gradle.lockfile mix.lock \
  npm-shrinkwrap.json package-lock.json package_config.json packages.config packages.lock.json \
  pdm.lock pnpm-lock.yaml poetry.lock pom.xml pubspec.lock pylock.toml renv.lock stack.yaml.lock \
  uv.lock yarn.lock pylock.dev.toml app.deps.json gradle/verification-metadata.xml \
  requirements.txt requirements-dev.txt dev-requirements.txt requirements/base.txt \
  constraints.txt constraints-dev.txt; do
  new_repo; mkdir -p "sub/$(dirname "$name")"; : >"sub/$name"; track
  OSV_EXCLUDE="sub/$name" check "$name is discovered" fail "no lockfile left"
done

new_repo; echo a >a; track
check "a repo with no lockfile fails" fail "no lockfile left"
new_repo; gomod; track
mkdir keep; gomod keep/go.mod; track
OSV_EXCLUDE=$'go.mod\nnope/go.mod' check "an exclude entry matching nothing fails" fail "matches no tracked lockfile"
new_repo; mkdir fix; gomod fix/go.mod; gomod; track
OSV_EXCLUDE=$'\n  fix/go.mod  \n' stub "exclusions are listed" pass "excluded: fix/go.mod" "Scanned x file and found 1 package" 0
grep -qF 'scanning: fix/go.mod' <<<"$out" && bad "excluded file is not scanned" || ok "excluded file is not scanned"
new_repo; gomod "$tmp/outside.mod"; ln -s "$tmp/outside.mod" go.mod; track
check "a symlinked lockfile fails" fail "symlink or missing"
new_repo; gomod; track; rm go.mod
check "a tracked lockfile missing from disk fails" fail "symlink or missing"

# --- ignore files
new_repo; gomod; track
toml() { printf '%b' "$1" >osv-scanner.toml; track; }
good='[[IgnoredVulns]]\nid = "GHSA-x"\nreason = "r"\neffectiveUntil = 2999-01-01\n'
toml "$good"; check "a complete ignore entry is accepted" pass ""
toml '[[PackageOverrides]]\nlicense.override = ["MIT"]\n'
check "a license override needs no name" pass ""
toml '[[PackageOverrides]]\nname = "a"\nignore = true\nreason = "r"\neffectiveUntil = 2999-01-01T00:00:00Z\n'
check "a complete override is accepted" pass ""
refuse() { toml "$2"; check "$1" fail "$3"; }
refuse "an ignore without an id fails" '[[IgnoredVulns]]\nreason = "r"\neffectiveUntil = 2999-01-01\n' "needs an id"
refuse "an ignore without a reason fails" '[[IgnoredVulns]]\nid = "x"\neffectiveUntil = 2999-01-01\n' "needs a reason"
refuse "a blank reason fails" '[[IgnoredVulns]]\nid = "x"\nreason = "  "\neffectiveUntil = 2999-01-01\n' "needs a reason"
refuse "an ignore without expiry fails" '[[IgnoredVulns]]\nid = "x"\nreason = "r"\n' "needs an effectiveUntil"
refuse "an expired ignore fails" '[[IgnoredVulns]]\nid = "x"\nreason = "r"\neffectiveUntil = 2020-01-01\n' "needs an effectiveUntil"
refuse "an expired time fails" '[[IgnoredVulns]]\nid = "x"\nreason = "r"\neffectiveUntil = 2020-01-01T00:00:00Z\n' "needs an effectiveUntil"
refuse "a quoted date fails" '[[IgnoredVulns]]\nid = "x"\nreason = "r"\neffectiveUntil = "2999-01-01"\n' "needs an effectiveUntil"
refuse "the deprecated ignoreUntil fails" "${good}ignoreUntil = 2999-01-01\n" "unsupported key 'ignoreUntil'"
refuse "a differently cased table fails" '[[ignoredvulns]]\nid = "x"\n' "unsupported key 'ignoredvulns'"
refuse "a differently cased key fails" '[[PackageOverrides]]\nIgnore = true\n' "unsupported key 'Ignore'"
refuse "an override ignore needs a reason" '[[PackageOverrides]]\nname = "a"\nignore = true\neffectiveUntil = 2999-01-01\n' "needs a reason"
refuse "a vulnerability ignore needs expiry" '[[PackageOverrides]]\nname = "a"\nreason = "r"\nvulnerability.ignore = true\n' "needs an effectiveUntil"
over='reason = "r"\neffectiveUntil = 2999-01-01\n'
for field in 'ignore = true' 'vulnerability.ignore = true' 'license.ignore = true'; do
  refuse "$field without a name fails" "[[PackageOverrides]]\n$field\n$over" "a package it names"
  refuse "$field with a blank name fails" "[[PackageOverrides]]\nname = \" \"\n$field\n$over" "a package it names"
  refuse "$field with a name pattern fails" "[[PackageOverrides]]\nname = \".*\"\nnameIsRegex = true\n$field\n$over" "a package it names"
done
refuse "an unknown vulnerability key fails" '[[PackageOverrides]]\nvulnerability.other = true\n' "unsupported key 'other'"
refuse "an unknown license key fails" '[[PackageOverrides]]\nlicense.other = true\n' "unsupported key 'other'"
refuse "a list that is not an array fails" 'IgnoredVulns = "x"\n' "must be an array of tables"
refuse "an entry that is not a table fails" 'IgnoredVulns = [1]\n' "must be a table"
refuse "invalid TOML fails" '[[IgnoredVulns]\n' "cannot read as TOML"
rm osv-scanner.toml; track
mkdir docs; printf '[[IgnoredVulns]]\nid = "x"\n' >docs/osv-scanner.toml; track
check "an ignore file away from any lockfile is checked too" fail "needs a reason"
new_repo; gomod; track; printf '%b' "$good" >osv-scanner.toml
check "an untracked ignore file beside a lockfile fails" fail "untracked ignore file"
new_repo; gomod; printf '[[IgnoredVulns]]\nid = "x"\n' >osv-scanner.toml; track
: >"$URLS"; expect "a bad ignore file fails the action" fail "needs a reason"
[ -s "$URLS" ] && bad "nothing is downloaded first" || ok "nothing is downloaded first"

# --- requirements files
reqs() { new_repo; printf '%b' "$1" >requirements.txt; track; }
reqs '# c\n-i https://example.invalid/simple\n--require-hashes\n\nidna==3.15 \\\n    --hash=sha256:ab12\nsix[x] == 1.0 ; python_version > "3"  # c\n'
check "pinned requirements with options, hashes and markers pass" pass ""
unpinned() { reqs "idna==3.15\n$2\n"; check "$1" fail "requirements.txt line 2: $3"; }
unpinned "a bare name fails" 'flask' "not pinned"
unpinned "a range fails" 'flask>=2' "not pinned"
unpinned "a wildcard fails" 'flask==2.*' "not pinned"
unpinned "a second clause fails" 'flask==2.0,<3' "not pinned"
unpinned "a URL fails" 'flask @ https://example.invalid/f.tar.gz' "not pinned"
unpinned "an environment variable fails" 'flask==2.0 ; x == "${X}"' "not pinned"
unpinned "an editable fails" '-e ./pkg' "editable or unsupported"
unpinned "an abbreviated option fails" '--req=other.txt' "editable or unsupported"
unpinned "an option hiding an include fails" '-i https://example.invalid -r x.txt' "editable or unsupported"
unpinned "a BOM or control character fails" 'six==1\rflask' "unexpected control character"
new_repo; printf '\xef\xbb\xbfidna==3.15\n' >requirements.txt; track
check "a byte order mark fails" fail "requirements.txt line 1: unexpected control character"
new_repo; printf 'idna==3.15\n\xff\n' >requirements.txt; track
check "a file that is not UTF-8 fails" fail "not UTF-8"
reqs 'idna==3.15 \\\nflask\n'
check "a continued line is reported where it starts" fail "requirements.txt line 1: not pinned"
for include in '-r gone.txt' '-rgone.txt' '-c gone.txt' '--requirement=gone.txt' '--constraint gone.txt' \
  '-r ../outside.txt' '-r /etc/hostname' '-r https://example.invalid/r.txt'; do
  unpinned "$include fails" "$include" "included file is missing or untracked"
done
reqs '-r extra.txt\n'; echo 'idna==3.15' >extra.txt
check "an untracked include fails" fail "included file is missing or untracked"
track; check "a tracked include passes" pass ""
rm extra.txt; check "an include deleted from disk fails" fail "included file is missing or untracked"
ln -s /etc/hostname extra.txt; check "a symlinked include fails" fail "included file is missing or untracked"
rm extra.txt; printf 'flask\n' >extra.txt
check "an included file is checked too" fail "extra.txt line 1: not pinned"
printf -- '-r requirements.txt\n' >extra.txt; printf -- '-r extra.txt\n' >requirements.txt
check "an include cycle ends" pass ""
# The stand-in records what it is asked to scan.
printf '#!/bin/sh\necho "$*" >>"%s"\necho "Scanned x file and found 1 package"\n' "$tmp/scanned" >"$tmp/fake/recorder"
chmod +x "$tmp/fake/recorder"
record() { : >"$tmp/scanned"; python3 -I "$here/scan.py" run "$tmp/fake/recorder" 2>&1; }
scanned() { grep -qF -- "-L requirements.txt:$repo/$1" "$tmp/scanned"; }
for flag in '-c ' '-c' '--constraint ' '--constraint=' '-r ' '-r' '--requirement ' '--requirement='; do
  reqs "idna==3.15\n${flag}deps/base.in\n"; mkdir deps; echo 'requests==2.19.0' >deps/base.in; track
  out="$(record)" && scanned deps/base.in &&
    ok "'${flag}file' is scanned" || bad "'${flag}file' is scanned"
  reqs "idna==3.15\n${flag}a.in\n"; printf '%s\n' "${flag}b.in" >a.in; echo 'six==1.0' >b.in; track
  out="$(record)" && scanned b.in &&
    ok "nested '${flag}file' is scanned" || bad "nested '${flag}file' is scanned"
  unpinned "'${flag}file' outside the repository fails" "${flag}../outside.txt" "included file is missing or untracked"
  reqs "${flag}extra.in\n"; echo 'six==1.0' >extra.in
  check "'${flag}file' untracked fails" fail "included file is missing or untracked"
done
reqs 'idna==3.15\n-c deps/base.in\n'; mkdir deps; echo 'six==1.0' >deps/base.in; track
printf '[[IgnoredVulns]]\n' >deps/osv-scanner.toml
check "an untracked ignore file beside an included file fails" fail "untracked ignore file"

new_repo; mkdir requirements; echo flask >requirements/base.txt; track
check "requirements/*.txt is checked" fail "requirements/base.txt line 1: not pinned"
new_repo; echo flask >constraints.txt; track
check "constraints*.txt is checked" fail "constraints.txt line 1: not pinned"

# --- results of each scan
new_repo; gomod; track
line="Scanned /x/go.mod file and found 1 package"
stub "a clean scan passes" pass "no vulnerabilities" "$line" 0
stub "vulnerabilities fail" fail "vulnerabilities found" "$line" 1
stub "a lockfile that was not scanned fails" fail "not scanned" "No issues found" 0
stub "a lockfile with no packages fails" fail "no packages found" "Scanned /x/go.mod file and found 0 packages" 0
stub "status 128 is no packages" fail "no packages found" "$line" 128
stub "an error status fails" fail "scan error (status 127)" "$line" 127
for message in "Error running x enricher: y" "failed resolution for x" "Failed to determine version of x" \
  'openAndExtractFromFile("x"): y' "could not extract: x" "Ignored invalid config file at x"; do
  stub "'${message%% *}' in the output fails" fail "scan error" "$message
$line" 0
done
stub "scanner output cannot issue a workflow command" pass "| : :stop-commands: :x" "$line
::stop-commands::x" 0

# The stand-in records its arguments and repeats anything on stdin.
printf '#!/bin/sh\necho "$*" >>"%s"\ncat\necho "%s"\n' "$tmp/args" "$line" >"$tmp/fake/scanner"
chmod +x "$tmp/fake/scanner"
args() { # <name> <lockfile> <parser>
  local code=0
  new_repo; mkdir -p "$(dirname "$2")"; : >"$2"; track; : >"$tmp/args"
  out="$(echo from-stdin | python3 -I "$here/scan.py" run "$tmp/fake/scanner" 2>&1)" || code=$?
  [ $code -eq 0 ] && [ "$(cat "$tmp/args")" = "scan source --no-call-analysis=all -L $3:$repo/$2" ] &&
    ok "$1" || bad "$1: $(cat "$tmp/args")"
}
args "call analysis is off and the parser follows the name" go.mod ""
grep -qF from-stdin <<<"$out" && bad "the scanner gets no stdin" || ok "the scanner gets no stdin"
args "requirements/*.txt is read as requirements" requirements/base.txt requirements.txt
args "constraints*.txt is read as requirements" constraints.txt requirements.txt

new_repo; mkdir 'a,b'; gomod 'a,b/go.mod'; track
stub "a comma in the path fails" fail "splits paths at commas" "$line" 0
new_repo; d="$(printf 'x\n::stop-commands::y')"; mkdir "$d"; : >"$d/go.mod"; track
stub "a hostile directory name is still reported" fail "not scanned" "" 0
grep -q '^::stop' <<<"$out" && bad "a path cannot issue a workflow command" || ok "a path cannot issue a workflow command"
grep -q '^scanning: x?' <<<"$out" && ok "a path cannot split a log line" || bad "a path cannot split a log line"
new_repo; d='$(touch pwned);`touch pwned`'; mkdir "$d"; gomod "$d/go.mod"; track
stub "a shell-like directory name is scanned, not run" pass "1 lockfile(s) scanned" "$line" 0
[ -e pwned ] || [ -e "$d/pwned" ] && bad "file name ran a command" || ok "file name ran no command"

# --- platform and download
new_repo; gomod; track
for fake in "Linux riscv64" "Darwin arm64"; do
  printf '#!/bin/sh\n[ "$1" = -s ] && echo %s || echo %s\n' "${fake% *}" "${fake#* }" >"$tmp/fake/uname"
  chmod +x "$tmp/fake/uname"
  PATH="$tmp/fake:$PATH" expect "$fake is refused" fail "unsupported platform"
done
printf '#!/bin/sh\n[ "$1" = -s ] && echo Linux || echo aarch64\n' >"$tmp/fake/uname"
: >"$URLS"; : >"$tmp/empty"
SERVE="$tmp/empty" PATH="$tmp/fake:$PATH" expect "arm64 checks the arm64 binary" fail "checksum mismatch"
grep -q '_linux_arm64$' "$URLS" && ok "arm64 downloads the arm64 binary" || bad "arm64 URL"
printf '#!/bin/sh\necho "Scanned x file and found 1 package"\n' >"$tmp/tampered"
SERVE="$tmp/tampered" expect "a tampered download is never run" fail "checksum mismatch"
grep -qF 'found 1 package' <<<"$out" && bad "tampered binary ran" || ok "tampered binary did not run"
mkdir "$tmp/plain" && cd "$tmp/plain" || exit 1
expect "a folder that is not a repo fails" fail "not a git repository"

new_repo; gomod; track
real_python="$(command -v python3)"
printf '#!/bin/sh\ncase "$*" in *version_info*) exit 1 ;; esac\nexec "%s" "$@"\n' "$real_python" >"$tmp/fake/python3"
chmod +x "$tmp/fake/python3"
rm "$tmp/fake/uname"
PATH="$tmp/fake:$PATH" expect "an old python3 is refused" fail "needs python3 3.11"
rm "$tmp/fake/python3"

# --- live: the real scanner, downloaded by scan.sh
# A module that is required but never called, in a repo Go could build.
new_repo; mkdir -p 'c:d/requirements'
printf 'module example.invalid/a\n\ngo 1.26\n\nrequire golang.org/x/text v0.3.5\n' >go.mod
printf 'package main\n\nfunc main() {}\n' >main.go
echo 'idna==3.15' >'c:d/requirements/base.txt'
track
if command -v go >/dev/null; then
  PATH=$real_path expect "live: an uncalled vulnerable module fails with go on PATH" fail "go.mod: vulnerabilities found"
  grep -qE 'Scanned .*c:d/requirements/base\.txt file and found' <<<"$out" &&
    ok "live: requirements/*.txt under a colon path is scanned" || bad "live: requirements/*.txt is scanned"
  ! git status --porcelain --ignored | grep -qv '^A ' && [ -z "$(ls -A "$RUNNER_TEMP")" ] &&
    ok "nothing is left in the workspace or RUNNER_TEMP" || bad "files left behind"
else
  bad "live: go is not on PATH, so call analysis is untested"
fi
HTTPS_PROXY=http://127.0.0.1:1 https_proxy=http://127.0.0.1:1 NO_PROXY=github.com,.githubusercontent.com \
  no_proxy=github.com,.githubusercontent.com PATH=$real_path \
  expect "live: an unreachable OSV API fails" fail "scan error"

exit $rc
