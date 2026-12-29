# Contributing to risk-gate

## Set-up

Tools are pinned in `mise.toml`. With [mise](https://mise.jdx.dev) installed and activated in your shell:

```bash
mise trust
mise install
```

Some checks also need `bash`, `git`, `curl`, `python3` 3.11 or newer and `shellcheck`.

## Checks

`mise run ci` runs the Go checks except the coverage floor. CI runs all of these.

```bash
go vet ./...
go build ./...
go test -race -covermode=atomic -coverprofile=cover.out -coverpkg=./... ./...
go tool cover -func=cover.out | tail -n 1   # CI fails below 71% total
test -z "$(gofmt -l .)"
golangci-lint run
scripts/depguard.test.sh                    # the import rules still reject crossing imports
```

Scans and their tests (Linux x64 or arm64; they download pinned tools):

```bash
RUNNER_TEMP="$(mktemp -d)" bash .github/actions/gitleaks/scan.sh
RUNNER_TEMP="$(mktemp -d)" bash .github/actions/osv-scanner/scan.sh
shellcheck .github/actions/*/*.sh scripts/*.sh
bash .github/actions/gitleaks/test.sh
bash .github/actions/osv-scanner/test.sh
```

- Tests need no network: GitHub sits behind an interface, faked in `internal/ghfake`.
- Never commit a credential, even a fake one; tests build them at run time. This repo is public.
- A real leaked secret is revoked first. A false positive goes in `.gitleaksignore` by fingerprint.
- Fix a vulnerability by upgrading. An `osv-scanner.toml` entry needs a reason and an `effectiveUntil` date.
- A lint exclusion in `.golangci.yml` names its linter and path and says why. No bare `nolint`.

## Frozen during the trial

A trial of risk-tiered review compares the decisions this tool records, from shadow start on 11 November 2026.
A change that alters a decision makes results before and after it incomparable, so until the trial ends:

- do not change `weights/`, `prompts/`, `schema/`, `testdata/`, `baseline/` or `docs/contract.md`;
- do not change behaviour in `internal/score`, `internal/tiers` or `internal/decision`;
- never change a fixture or golden file to make a test pass;
- merge dependency updates by hand: Renovate's automerge is off here.

`.github/workflows/risk-gate.yml` is called by other repositories. Changing it needs the maintainer's agreement.

## Commits and pull requests

- [Conventional Commits](https://www.conventionalcommits.org) with the ticket as scope: `fix(FINCH-123): ...`.
- Branch from `main` and open a pull request. CI must pass.
- Rebase-merge. Never squash: the sequence of commits is part of the record.

## Releases

release-please keeps a release pull request open with the next version and the changelog. Merging it creates the
`vX.Y.Z` tag and the GitHub release. Callers pin the release's commit SHA and name the version in a comment.
