# Agent Instructions

This project uses **bd** (beads) for issue tracking. Run `bd prime` or `bd ready` to inspect active work.

## Build, Test, and Quality Commands

```sh
make all              # Build binary, run go vet, and run all tests with -race (reusing bin/aide)
make build            # Compile binary to bin/aide
make test/unit        # Run all tests with race detector (go test -race ./...)
make test/unit-only   # Run unit tests (excluding test/e2e) with race detector
make test/e2e         # Run E2E tests reusing bin/aide (optional E2E_RUN=<regex>)
make test/coverage    # Run unit tests (excluding test/e2e) with coverage and enforce .testcoverage.yml thresholds
make lint             # Run golangci-lint (zero warnings policy)
make security/gosec   # Run gosec with exclusions from .gosec.yaml
make security/vuln    # Run govulncheck for known CVEs
```

## Branch, Pull Request, and Review Workflow

1. **Local `/gate:check` and branch hygiene**:
   - Run `/gate:check` locally before pushing to vet changes against the 5-Boundary Sandbox Threat-Model Sweep, Ponytail review, refactoring scan, and doc-sync audit (`.greptile/`).
   - Use short-lived feature branches (`feat/<slug>`, `fix/<slug>`, `chore/<slug>`, `docs/<slug>`) for larger changes; small targeted fixes may be pushed directly to `main` after local verification.
2. **Keep documentation synchronized in the same change**:
   - CLI command/flag changes in `cmd/aide/` must update `docs/cli-reference.md` (and `README.md` if top-level UX changed).
   - Config schema or profile changes in `internal/config/` must update `docs/configuration.md` or `docs/profiles.md`.
   - Capability or sandbox guard changes in `internal/capability/` or `internal/sandbox/` must update `docs/capabilities.md` or `docs/sandbox.md`.
   - Provisioning or skillshare changes in `internal/provision/` must update `docs/provisioning.md` or `docs/skillshare.md`.
   - Architecture or `DD-1..DD-43` changes must update `DESIGN.md`.
   - Any TUI changes in `internal/tui/` must follow `docs/tui-design-system.md` (use shared `internal/tui` primitives, Option B zero-background palette, `▸ ` cursor, aligned badges, bottom-pinned footers, and 3-width visual invariant tests).
3. **Pull Requests & Rebase-Only Merge**:
   - When opening a Pull Request against `main` (`gh pr create --fill`), keep commits atomic (`git rebase -i --autosquash origin/main`) and rebased onto `main`. Never merge with GitHub's merge buttons; a maintainer merges by commenting `/merge` on the PR (see CONTRIBUTING.md "Pull Requests").
