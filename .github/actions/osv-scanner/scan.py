"""Lockfile discovery, ignore-file rules and per-lockfile scans for scan.sh.

Usage, from the repository root: scan.py check | scan.py run <osv-scanner binary>
"""

import datetime
import os
import re
import subprocess
import sys
import tomllib
from typing import Any, NoReturn

# Basenames osv-scanner 2.8.1 reads in a source scan; `is_lockfile` adds the patterns.
NAMES = {
    "Cargo.lock",
    "Gemfile.lock",
    "Pipfile.lock",
    "buildscript-gradle.lockfile",
    "bun.lock",
    "cabal.project.freeze",
    "composer.lock",
    "conan.lock",
    "go.mod",
    "gems.locked",
    "gradle.lockfile",
    "mix.lock",
    "npm-shrinkwrap.json",
    "package-lock.json",
    "package_config.json",
    "packages.config",
    "packages.lock.json",
    "pdm.lock",
    "pnpm-lock.yaml",
    "poetry.lock",
    "pom.xml",
    "pubspec.lock",
    "pylock.toml",
    "renv.lock",
    "stack.yaml.lock",
    "uv.lock",
    "yarn.lock",
}
CONFIG = "osv-scanner.toml"
PINNED = re.compile(
    r"[A-Za-z0-9][A-Za-z0-9._-]*[ \t]*(\[[A-Za-z0-9._, \t-]*\])?"
    r"[ \t]*==[ \t]*[A-Za-z0-9][A-Za-z0-9.+!_-]*"
)
HASHES = re.compile(r"([ \t]+--hash[= \t][A-Za-z0-9]+:[A-Fa-f0-9]+)+$")
INCLUDE = re.compile(
    r"(?:-[rc][ \t]*|--(?:requirement|constraint)[= \t][ \t]*)([^ \t]+)"
)
# Global options that neither add requirements nor change which versions are named.
OPTION = re.compile(
    r"(-i|-f|--index-url|--extra-index-url|--find-links|--trusted-host|--no-binary"
    r"|--only-binary|--use-feature)[= \t][ \t]*[^ \t]+"
    r"|--(no-index|require-hashes|prefer-binary|pre)"
)
TOP_KEYS = {"IgnoredVulns", "PackageOverrides", "GoVersionOverride", "ScanGoModVersion"}
IGNORE_KEYS = {"id", "reason", "effectiveUntil"}
OVERRIDE_KEYS = {
    "name",
    "version",
    "ecosystem",
    "group",
    "nameIsRegex",
    "ignore",
    "vulnerability",
    "license",
    "effectiveUntil",
    "reason",
}


def clean(value: str) -> str:
    """Make repo content safe to log: no line breaks and no workflow commands."""
    text = "".join(c if c.isprintable() else "?" for c in value)
    while "::" in text:
        text = text.replace("::", ": :")
    return text.replace("##[", "## [")


def die(message: str) -> NoReturn:
    sys.exit(f"::error::osv-scanner: {clean(message)}")


def is_requirements(path: str) -> bool:
    folder, name = os.path.split(path)
    return name.endswith(".txt") and (
        "requirements" in name
        or name.startswith("constraints")
        or os.path.basename(folder) == "requirements"
    )


def is_lockfile(path: str) -> bool:
    folder, name = os.path.split(path)
    return (
        name in NAMES
        or is_requirements(path)
        or name.endswith(".deps.json")
        or re.fullmatch(r"pylock\.[^.]+\.toml", name) is not None
        or (
            name == "verification-metadata.xml" and os.path.basename(folder) == "gradle"
        )
    )


def tracked() -> list[str]:
    git = ["git", "ls-files", "-z"]
    out = subprocess.run(git, check=True, capture_output=True)  # noqa: S603
    return [os.fsdecode(p) for p in out.stdout.split(b"\0") if p]


def in_future(value: object) -> bool:
    if isinstance(value, datetime.datetime):
        now = datetime.datetime.now(datetime.UTC)
        return (value if value.tzinfo else value.replace(tzinfo=datetime.UTC)) > now
    if isinstance(value, datetime.date):
        return value > datetime.datetime.now(datetime.UTC).date()
    return False


def keys_within(table: object, allowed: set[str], where: str) -> dict[str, Any]:
    # osv-scanner matches keys without regard to case, so only exact spellings pass:
    # otherwise `ignoredvulns` would be applied but never checked here.
    if not isinstance(table, dict):
        die(f"{where} must be a table")
    unknown = sorted(set(table) - allowed)
    if unknown:
        die(f"{where}: unsupported key {unknown[0]!r}")
    return table


def logical_lines(path: str) -> list[tuple[int, str]]:
    """(first line number, text) with comments dropped and continuations joined."""
    with open(path, "rb") as f:
        raw = f.read()
    try:
        text = raw.decode("utf-8").replace("\r\n", "\n")
    except UnicodeDecodeError:
        die(f"{path}: not UTF-8")
    out: list[tuple[int, str]] = []
    start, joined = 0, ""
    for number, line in enumerate(text.split("\n"), 1):
        # A BOM or a stray line break is read differently by pip and the scanner.
        if not line.replace("\t", " ").isprintable():
            die(f"{path} line {number}: unexpected control character or BOM")
        line = re.sub(r"(^|[ \t]+)#.*$", "", line)
        start = start or number
        if line.endswith("\\"):
            joined += line[:-1]
            continue
        if (joined + line).strip():
            out.append((start, (joined + line).strip()))
        start, joined = 0, ""
    if joined.strip():
        out.append((start, joined.strip()))
    return out


def check_requirements(path: str, files: set[str], seen: dict[str, bool]) -> None:
    """Fail on anything the scanner would skip or guess a version for.

    `seen` gets every file reached, and whether it names a requirement of its own.
    """
    if path in seen:
        return
    seen[path] = False
    for number, line in logical_lines(path):
        where = f"{path} line {number}"
        include = INCLUDE.fullmatch(line)
        if include:
            name = include[1].strip("\"'")
            target = os.path.normpath(os.path.join(os.path.dirname(path), name))
            if (
                target not in files
                or os.path.islink(target)
                or not os.path.isfile(target)
            ):
                die(f"{where}: included file is missing or untracked")
            check_requirements(target, files, seen)
        elif line.startswith("-"):
            if not OPTION.fullmatch(line):
                die(f"{where}: editable or unsupported option")
        # pip expands ${VAR}; the scanner drops the whole line.
        elif "${" in line or not PINNED.fullmatch(
            HASHES.sub("", line).split(";")[0].strip()
        ):
            die(f"{where}: not pinned with ==")
        else:
            seen[path] = True


def require_reason_and_expiry(entry: dict[str, Any], where: str) -> None:
    reason = entry.get("reason")
    if not isinstance(reason, str) or not reason.strip():
        die(f"{where} needs a reason")
    if not in_future(entry.get("effectiveUntil")):
        die(f"{where} needs an effectiveUntil date in the future")


def entries(data: dict[str, Any], key: str, path: str) -> list[object]:
    value = data.get(key, [])
    if not isinstance(value, list):
        die(f"{path}: {key} must be an array of tables")
    return value


def check_config(path: str) -> None:
    try:
        with open(path, "rb") as f:
            data = tomllib.load(f)
    except (OSError, tomllib.TOMLDecodeError, UnicodeDecodeError) as e:
        die(f"{path}: cannot read as TOML ({type(e).__name__})")
    keys_within(data, TOP_KEYS, path)
    for n, raw in enumerate(entries(data, "IgnoredVulns", path), 1):
        where = f"{path}: IgnoredVulns entry {n}"
        entry = keys_within(raw, IGNORE_KEYS, where)
        if not isinstance(entry.get("id"), str) or not entry["id"].strip():
            die(f"{where} needs an id")
        require_reason_and_expiry(entry, where)
    for n, raw in enumerate(entries(data, "PackageOverrides", path), 1):
        where = f"{path}: PackageOverrides entry {n}"
        entry = keys_within(raw, OVERRIDE_KEYS, where)
        vuln = keys_within(entry.get("vulnerability", {}), {"ignore"}, where)
        lic = keys_within(entry.get("license", {}), {"ignore", "override"}, where)
        hides = entry.get("ignore", False) or vuln.get("ignore", False)
        if hides or lic.get("ignore", False):
            name = entry.get("name")
            if (
                not isinstance(name, str)
                or not name.strip()
                or entry.get("nameIsRegex", False)
            ):
                die(f"{where} can only ignore a package it names, not a pattern")
        if hides:
            require_reason_and_expiry(entry, where)


def plan() -> tuple[list[str], set[str]]:
    """The files to scan, after all checks, and which of them are requirements."""
    files = tracked()
    found = sorted(p for p in files if is_lockfile(p))
    wanted = os.environ.get("OSV_EXCLUDE", "").splitlines()
    excluded = {line.strip() for line in wanted if line.strip()}
    for path in sorted(excluded):
        if path not in found:
            die(f"exclude entry {path!r} matches no tracked lockfile")
        if sys.argv[1] == "run":
            print(f"excluded: {clean(path)}")
    locks = [p for p in found if p not in excluded]
    configs = {p for p in files if os.path.basename(p) == CONFIG}
    seen: dict[str, bool] = {}
    for path in locks:
        if is_requirements(path) and os.path.isfile(path) and not os.path.islink(path):
            check_requirements(path, set(files), seen)
    # The scanner never follows -c, so each included file is scanned in its own right.
    included = sorted(p for p, named in seen.items() if named and p not in locks)
    for path in included:
        if sys.argv[1] == "run":
            print(f"included: {clean(path)}")
    requirements = {p for p in locks if is_requirements(p)} | set(included)
    locks += included
    for path in locks:
        if os.path.islink(path) or not os.path.isfile(path):
            die(f"{path}: tracked lockfile is a symlink or missing")
        beside = os.path.join(os.path.dirname(path), CONFIG)
        if os.path.lexists(beside) and beside not in configs:
            die(f"{beside}: untracked ignore file would be applied")
    for path in sorted(configs):
        check_config(path)
    if not locks:
        die("no lockfile left to scan")
    return locks, requirements


def scan(binary: str, path: str, requirements: bool) -> str:
    """Scan one lockfile; return why it failed, or an empty string."""
    target = os.path.abspath(path)
    if "," in target:
        return "not scanned: osv-scanner splits paths at commas"
    # The text before the first colon names the parser; empty means pick by file name.
    parser = "requirements.txt" if requirements else ""
    # Call analysis builds the code with the repo's tools and drops uncalled findings.
    command = [binary, "scan", "source", "--no-call-analysis=all"]
    run = subprocess.run(  # noqa: S603  (argv list, pinned binary)
        [*command, "-L", f"{parser}:{target}"],
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        check=False,
    )
    out = run.stdout.decode(errors="replace")
    for line in out.splitlines():
        print("  | " + clean(line))
    if run.returncode == 128 or re.search(r"found 0 packages$", out, re.MULTILINE):
        return "no packages found"
    if run.returncode not in (0, 1) or re.search(
        r"^(Error |[Ff]ailed |could not |openAndExtractFromFile"
        r"|Ignored invalid config)",
        out,
        re.MULTILINE,
    ):
        return f"scan error (status {run.returncode})"
    if not re.search(r"^Scanned .* found [1-9]\d* packages?$", out, re.MULTILINE):
        return "not scanned"
    return "vulnerabilities found" if run.returncode == 1 else ""


def main() -> None:
    locks, requirements = plan()
    if sys.argv[1] == "check":
        return
    failures = []
    for path in locks:
        print(f"scanning: {clean(path)}", flush=True)
        why = scan(sys.argv[2], path, path in requirements)
        if why:
            failures.append(f"{path}: {why}")
    for failure in failures:
        print(f"::error::osv-scanner: {clean(failure)}")
    if failures:
        sys.exit(1)
    print(f"{len(locks)} lockfile(s) scanned, no vulnerabilities")


if __name__ == "__main__":
    main()
