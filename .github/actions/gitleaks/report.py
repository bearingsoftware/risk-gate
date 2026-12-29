"""Config warning and finding list for scan.sh. Never prints a matched secret."""

import json
import os
import re
import secrets
import sys
import tomllib
from pathlib import Path
from string import ascii_letters, digits
from typing import Any


def clean(value: object) -> str:
    text = "".join(c if c.isprintable() else " " for c in str(value))
    while "::" in text:
        text = text.replace("::", ": :")
    return text.replace("##[", "## [")


def lower(table: Any) -> dict[str, Any]:
    # gitleaks matches config keys without regard to case.
    return {k.lower(): v for k, v in table.items()} if isinstance(table, dict) else {}


def load(path: Path) -> dict[str, Any] | None:
    try:
        return lower(tomllib.loads(path.read_text()))
    except (OSError, tomllib.TOMLDecodeError, UnicodeDecodeError):
        return None


def tables(value: object) -> list[dict[str, Any]]:
    items = value if isinstance(value, list) else [value]
    return [lower(x) for x in items if isinstance(x, dict)]


def matches_everything(allowlist: dict[str, Any]) -> bool | None:
    """None if a pattern cannot be checked here (RE2 syntax Python lacks)."""
    anything = "".join(secrets.choice(ascii_letters + digits) for _ in range(40))
    result: bool | None = False
    for pattern in [*allowlist.get("paths", []), *allowlist.get("regexes", [])]:
        try:
            compiled = re.compile(pattern)
        except (re.error, TypeError):
            result = None
            continue
        if compiled.search("") or compiled.search(anything):
            return True
    return True if "" in allowlist.get("stopwords", []) else result


def config(root: Path) -> None:
    allowlists: list[dict[str, Any]] = []
    disabled: list[str] = []
    defaults = False
    path = root / ".gitleaks.toml"
    # gitleaks reads at most two extended files and honours [extend] in the first two.
    for depth in range(3):
        if not path.is_file() and depth == 0:
            defaults = True
            break
        data = load(path)
        if data is None:
            if depth == 0:
                sys.exit("::error::gitleaks: .gitleaks.toml is not valid TOML")
            print("::warning::gitleaks: cannot read the extended config")
            break
        allowlists += tables(data.get("allowlist", []))
        allowlists += tables(data.get("allowlists", []))
        for rule in tables(data.get("rules", [])):
            allowlists += tables(rule.get("allowlist", []))
            allowlists += tables(rule.get("allowlists", []))
        extend = lower(data.get("extend"))
        if depth == 2:
            break
        disabled += [str(x) for x in extend.get("disabledrules", [])]
        if extend.get("usedefault") is True:
            defaults = True
            break
        if not extend.get("path"):
            break
        path = root / str(extend["path"])

    ignore = root / ".gitleaksignore"
    lines = ignore.read_bytes().splitlines() if ignore.is_file() else []
    ignored = sum(1 for x in lines if x.strip() and not x.lstrip().startswith(b"#"))
    print(
        f"gitleaks: repo config has {len(allowlists)} allowlist(s), "
        f"{len(disabled)} disabled rule(s), {ignored} .gitleaksignore line(s)"
    )
    for rule_id in disabled:
        print("::warning::gitleaks: disabled rule: " + clean(rule_id))
    for number, allowlist in enumerate(allowlists, 1):
        verdict = matches_everything(allowlist)
        if verdict:
            print(f"::warning::gitleaks: allowlist {number} matches everything")
        elif verdict is None:
            print(f"::warning::gitleaks: allowlist {number} has an uncheckable pattern")
    if not defaults:
        print(
            "::warning::.gitleaks.toml does not extend the default rules "
            "([extend] useDefault = true): only its own rules run"
        )


def findings(path: Path) -> None:
    for f in json.loads(path.read_text()):
        print(
            clean(
                f"rule={f['RuleID']} file={f['File']} line={f['StartLine']} "
                f"commit={f['Commit']} fingerprint={f['Fingerprint']}"
            )
        )


def archives() -> None:
    """Fail on an unopenable archive name, read NUL-separated from stdin."""
    names = sys.stdin.buffer.read().split(b"\0")
    found = {
        os.fsdecode(n)
        for n in names
        if n.lower().endswith((b".tgz", b".tbz2", b".txz"))
    }
    wanted = os.environ.get("GITLEAKS_ACCEPT", "").splitlines()
    accepted = {line.strip() for line in wanted if line.strip()}
    for path in sorted(accepted):
        state = "accepted unscanned" if path in found else "matches no such archive"
        print(clean(f"{path}: {state}"))
    for path in sorted(found - accepted):
        print(
            "::error::gitleaks: cannot open "
            + clean(path)
            + ": check it by hand, then list this exact path in accept-unscanned"
        )
    if found - accepted or accepted - found:
        sys.exit(1)


if __name__ == "__main__":
    if sys.argv[1] == "archives":
        archives()
    else:
        {"config": config, "findings": findings}[sys.argv[1]](Path(sys.argv[2]))
