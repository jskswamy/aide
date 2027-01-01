# Contributing to aide

Welcome to aide. We appreciate contributions of all kinds - bug fixes, features, docs, and tests. Please read our [AI Policy](AI_POLICY.md) before contributing.

## Development Setup

### With Nix (recommended)

```sh
nix develop
```

This provides: Go (1.26), Zig (0.17.1), pkg-config, GNU Make, golangci-lint, gosec, govulncheck, gitleaks, yq-go, and pre-commit.

On shell entry, the devshell automatically:
- Exports `LIBGHOSTTY_PREFIX` and `PKG_CONFIG_PATH` pointing to the Nix-built `libghostty-vt` so build, test, lint, security, and `install-dev` Make targets skip rebuilding it (`make install` still populates `.cache/libghostty-vt/` for GoReleaser)
- Sets `GOBIN` to a project-local `.gobin/` so Go-installed tools match the devshell Go version
- Installs git hooks (pre-commit and pre-push) via pre-commit (skipped when `CI` is set)

### Without Nix

Install the following manually:

| Tool | Minimum Version |
|------|----------------|
| Go | 1.26 |
| Zig | 0.17.1 (for static `libghostty-vt` / `CGO_ENABLED=1`) |
| C compiler | `clang` (macOS Xcode SDK) or `zig cc` (Linux musl) |
| GNU Make | any |
| pkg-config | optional (Makefile falls back to `scripts/pkg-config-libghostty.sh`) |
| golangci-lint | 2.x |
| gosec | 2.x (plus `yq` for `.gosec.yaml` exclusions) |
| pre-commit | any |
| gitleaks | 8.x |

Then install git hooks:

```sh
pre-commit install
pre-commit install --hook-type pre-push
```

## Building and Testing

| Target | Command | Description |
|--------|---------|-------------|
| `all` | `make all` | Build, vet, and run all tests with `-race` (reusing `bin/aide`) |
| `libghostty-vt` | `make libghostty-vt` | Build static `libghostty-vt` archive via Zig 0.17.1 (`scripts/build-libghostty-vt.sh`) |
| `build` | `make build` | Compile binary to `bin/aide` (`CGO_ENABLED=1`) |
| `build/all` | `make build/all` | Compile all non-test Go packages with `CGO_ENV` |
| `install` | `make install` | Install via goreleaser (matches release binary exactly) |
| `install-dev` | `make install-dev` | Install quickly without goreleaser (dev iteration) |
| `test/unit` | `make test/unit` | Run all tests (including E2E) with race detector |
| `test/unit-only` | `make test/unit-only` | Run unit tests (excluding `test/e2e`) with race detector |
| `test/e2e` | `make test/e2e` | Run E2E tests reusing freshly built `bin/aide` (optional `E2E_RUN=<regex>`) |
| `test/coverage` | `make test/coverage` | Run unit tests (excluding `test/e2e`) with coverage and enforce thresholds |
| `test/sandbox` | `make test/sandbox` | Run Linux sandbox unit tests (no integration tag) |
| `test/integration` | `make test/integration` | Run integration tests (build tag `integration`) |
| `vet` | `make vet` | Run `go vet` |
| `generate` | `make generate` | Regenerate mocks and other generated code |
| `lint` | `make lint` | Run golangci-lint |
| `security/gosec` | `make security/gosec` | Run gosec (`SARIF=1` for CI output) with exclusions from `.gosec.yaml` |
| `security/vuln` | `make security/vuln` | Run govulncheck for known CVEs |
| `site/serve` | `make site/serve` | Serve the docs site locally with live reload |
| `site/build` | `make site/build` | Build the static docs site into `site/public` |
| `site/check` | `make site/check` | Build and validate docs site and internal links |
| `clean` | `make clean` | Remove build artifacts and coverage output |
| `devcontainer-build` | `make devcontainer-build` | Build the Linux devcontainer image |
| `test/linux` | `make test/linux` | Run full test suite inside the Linux devcontainer |
| `test/all` | `make test/all` | Native tests + Linux container tests |

## Project Structure

```
cmd/aide/       CLI entry point
internal/       Private packages (config, context, launcher, sandbox, capability, trust, secrets, sessionhost, sessionctl, session, osc, harness, mux, tui, provision, ui)
pkg/seatbelt/   Public Seatbelt profile library (reusable outside aide)
docs/           User-facing documentation
scripts/        Development scripts
testdata/       Test fixtures
```

See [DESIGN.md](DESIGN.md) for detailed architecture and package breakdown.

## Code Style

Standard Go conventions apply. All code must be gofmt-formatted.

golangci-lint enforces the following linters: **errcheck**, **govet**, **staticcheck**, **unused**, **misspell**, **revive**, **gocritic**, **exhaustive**, **nolintlint**.

Zero tolerance policy: `max-issues-per-linter: 0`, `max-same-issues: 0`. Fix all warnings.

### Pre-commit hooks

**On commit:**

| Hook | Source |
|------|--------|
| trailing-whitespace | pre-commit-hooks |
| end-of-file-fixer | pre-commit-hooks |
| check-yaml | pre-commit-hooks |
| check-merge-conflict | pre-commit-hooks |
| detect-private-key | pre-commit-hooks |
| actionlint | rhysd/actionlint |
| doc-slop-check | local (`scripts/check-doc-slop.sh`) |
| go-build | local (`make build/all`) |
| bd-pre-commit | local (`bd hooks run pre-commit` when `bd` is installed) |

**On push:**

| Hook | Source |
|------|--------|
| golangci-lint | local (`make lint`, required on `PATH`) |
| gosec | local (`make security/gosec`, required on `PATH`) |
| gitleaks | gitleaks/gitleaks |
| go-unit-tests | local (`make test/unit-only`) |
| bd-pre-push | local (`bd hooks run pre-push` when `bd` is installed) |

## Commit Message Convention

Follow the classic Git commit message style ([Chris Beams' 7 Rules](https://cbea.ms/git-commit/)):

1. Separate subject from body with a blank line
2. Limit subject to 50 characters
3. Capitalize the subject line
4. Do not end the subject with a period
5. Use imperative mood ("Add", "Fix", "Update" -- not "Added", "Fixes")
6. Wrap body at 72 characters
7. Use the body to explain what and why, not how

Do not use conventional-commit prefixes (`feat:`, `fix:`, `sec:`, `fix(scope):`). The 7 rules above are the whole spec.

Make atomic commits: one logical change per commit. Concretely:

- **One concern per commit.** Don't bundle a behaviour change with a doc-comment cleanup, or a security fix with an alphabetisation reorder. If the subject needs "and", split the commit.
- **Tests travel with their implementation.** Tests and the implementation they exercise belong in the same commit, regardless of which was written first. Fold them together before review.
- **No drive-by changes.** A commit on a feature branch should serve the feature. Unrelated tweaks belong in their own PR.

Keep commit messages clean. No AI co-author attributions, no task tracker IDs, no agent workflow artifacts. If someone with no knowledge of your tools would find a reference confusing, it does not belong in the commit message.

### Cleaning up before requesting review

Local TDD often produces granular ratcheting commits - introduce a function, fix a typo, adjust a test, expand the implementation. That's fine while you're working. Before opening the PR, fold the introduce-then-fix pairs into their target commits with `git commit --fixup=<hash>` and `git rebase -i --autosquash <base>`.

Heuristic: if commit B starts with "Fix", "Update", or "Correct" and shares a key noun with an earlier commit A on the same branch, B is almost certainly a fixup of A.

## Pull Requests

- `main` only moves by fast-forward, so it keeps a linear history where every commit stands on its own and keeps its author's signature. Do not use GitHub's merge buttons: "Rebase and merge" rewrites the commits and drops their signatures, and squash and merge commits are disabled.
- Branch from `main` using short-lived branches (`feat/<slug>`, `fix/<slug>`, `chore/<slug>`, `docs/<slug>`). Direct pushes to `main` are blocked by the `main` ruleset.
- Keep the branch rebased onto `main`: `git fetch origin && git rebase origin/main && git push --force-with-lease`. The "Rebased on main" check fails while the branch is behind `main` or contains merge commits. Rebase your own branch, so your own key signs it; outside contributors must sign their commits.
- To merge, a maintainer comments `/merge` on the PR. `.github/workflows/merge.yml` checks that the commenter has maintain or admin access and pushes the PR's head commit to `main`. On failure it comments with a link to the run.
- The `main` ruleset does the checking: it accepts that push only when the commit is the head of a PR that passes the required checks, has every review thread resolved and fast-forwards `main`. GitHub then marks the PR merged and deletes the branch. Without the workflow, a maintainer can push the same way by hand: `git push origin <head-sha>:main`.
- Keep PRs focused on a single concern.
- Update corresponding user and architecture documentation (`docs/*.md`, `README.md`, `DESIGN.md`) in the same PR when flags, config schema, capabilities, or design decisions change.
- Unrelated dependency bumps, formatting passes, and refactors go in separate PRs.
- No `fixup!` or `squash!` subjects in the pushed branch - autosquash before pushing.
- Describe what changed and why in the PR description.
- CI must pass before requesting review.
- Two-stage review: automated AI review via Greptile (`.greptile/` threat-model, Ponytail, refactoring, and doc-sync skills) first, then human review.

## Releases

aide follows [semantic versioning](https://semver.org/), with a bias towards small numbers:

| Bump | When |
|------|------|
| Patch (`3.7.x`) | The default for every release, including new features, capabilities and fixes. |
| Minor (`3.x.0`) | A deliberate milestone: a large redesign, or removed flags or commands that users must react to, with automatic config migration. |
| Major (`x.0.0`) | Users must hand-edit config or change scripts because aide cannot migrate it for them. |

When in doubt, choose the smaller bump. List removed or changed behaviour under "💥 Breaking changes" in the release notes whatever the bump.

To release:

1. On a branch, replace `RELEASE_NOTES.md` with only the new version, under `## vX.Y.Z (YYYY-MM-DD)`. Commit it as "Prepare release notes for vX.Y.Z" and merge the PR. goreleaser publishes this file as the top of the GitHub release.
2. Tag the merged commit and push the tag: `git tag -a vX.Y.Z -m "Release vX.Y.Z"` and `git push origin vX.Y.Z`. The `v*` tag starts `.github/workflows/release.yml`, which runs the tests and security scans, then goreleaser.

### Homebrew tap

goreleaser also writes `Casks/aide.rb` from the `homebrew_casks` section of `.goreleaser.yml` and pushes it to [jskswamy/homebrew-tap](https://github.com/jskswamy/homebrew-tap). The workflow's `GITHUB_TOKEN` cannot push to another repository, so the release job reads a separate token from the `HOMEBREW_TAP_GITHUB_TOKEN` repository secret. Without it, the GitHub release is published but the cask update fails.

To create or renew the token:

1. On GitHub, open Settings, then Developer settings, then Personal access tokens, then Fine-grained tokens, and generate a new token.
2. Set the resource owner to `jskswamy`. Under repository access, choose *Only select repositories* and pick `jskswamy/homebrew-tap`.
3. Under repository permissions, set Contents to *Read and write*. Leave everything else at *No access*.
4. Save the token as the aide secret: `gh secret set HOMEBREW_TAP_GITHUB_TOKEN -R jskswamy/aide`. It prompts for the value, which keeps the token out of shell history.

Do not use a classic token with the `repo` scope: it can write to every repository the owner has. Note the token's expiry date and renew it before then, or the next release fails at the cask step.

## Security

- gosec and gitleaks run in CI.
- Never commit plaintext secrets, `.env` files, or age private keys.
- Report security issues privately -- do not open a public issue.
