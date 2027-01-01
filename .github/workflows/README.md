# GitHub Actions Workflows

This directory contains GitHub Actions workflows for automated CI/CD pipelines.
All build, lint, test, cross-compilation, and release commands are defined in
the repository root [`actions.yaml`](../../actions.yaml) and invoked identically
locally and in CI via `scafctl run action <name>`.

## Workflows

### 1. **`test.yml`** -- CI

- **Triggers**: Pull requests to `main` or `develop` (`opened`, `synchronize`,
  `reopened`, `ready_for_review`, `labeled`; ignoring docs-only edits), pushes
  to `main`, and on-demand `workflow_dispatch` (`suite`: `full`, `smoke`,
  `lint`, `unit`, `race`, `integration`, `e2e`, `cross-compile`, `sdk`)
- **On-Demand Dispatch** (GitHub UI **Actions -> CI -> Run workflow** dropdown,
  or via `gh` CLI on any branch without cancel-in-progress collisions across
  different suites):
  ~~~bash
  gh workflow run test.yml --ref <branch> -f suite=full
  gh workflow run test.yml --ref <branch> -f suite=race
  ~~~
- **Always-On Smoke Tier** (runs on every PR and push in ~60-90s, and when
  `workflow_dispatch` `suite` is `full` or `smoke`):
  - `smoke` (`Build & Smoke`): builds `./dist/scafctl`, runs
    `./dist/scafctl validate -f actions.yaml`, verifies `CGO_ENABLED=0` Linux and
    `windows/amd64` compilation across `./...`, and runs
    `./dist/scafctl run action mod-tidy`
- **Full Parallel Matrix** (runs automatically on PR/push when
  `github.repository_owner == 'oakwood-commons'` or repository variable
  `CI_FULL == 'true'`, on any pull request with `ci:full` or the suite's
  `ci:*` label, or via `workflow_dispatch` with `suite=full` or `suite=<name>`):
  - `lint` (`ci:full` or `ci:lint`): caches `.tool`, `.cache/golangci-lint`,
    and OCI plugins; runs `./dist/scafctl run action lint`, `mod-tidy`, and
    `vulncheck`
  - `test-unit` (`ci:full` or `ci:unit`): runs
    `./dist/scafctl run action test-unit` (atomic coverage) and uploads
    `.cache/cover/coverage.txt` to Codecov
  - `test-race` (`ci:full` or `ci:race`): runs
    `./dist/scafctl run action test-race` (`-race` detector across unit
    packages)
  - `test-integration-api` (`ci:full` or `ci:integration`): runs
    `./dist/scafctl run action test-integration-api`
  - `test-integration-cli` (`ci:full` or `ci:integration`): runs
    `./dist/scafctl run action test-integration-cli`
  - `test-functional` (`ci:full` or `ci:integration`): runs
    `./dist/scafctl run action test-functional`,
    `./dist/scafctl run action lint-solutions`, and workflow script tests
  - `test-e2e` (`ci:full` or `ci:e2e`): runs `./dist/scafctl run action test-e2e`
  - `cross-compile` (`ci:full` or `ci:cross-compile`): 5-target matrix
    (`windows/amd64`, `windows/arm64`, `darwin/amd64`, `darwin/arm64`,
    `linux/arm64`) running
    `./dist/scafctl run action cross-compile goos=<os> goarch=<arch>`
  - `plugin-sdk-compat` (`ci:full` or `ci:sdk`): verifies the echo plugin builds
    with SDK-only dependencies

### 2. **`release.yml`** -- Release

- **Triggers**: Version tags (`v*`)
- **Jobs**:
  - `verify` (Verify Release Pre-flight): fast pre-flight gate that validates
    `SCAFCTL_SECRET_KEY` is configured, verifies the tagged commit is an
    ancestor of `origin/main`, and verifies via the GitHub Actions API that a
    `push` run of `test.yml` on `main` succeeded with all jobs passing (no
    skipped suites) for the exact tagged commit SHA (polling up to 15 minutes
    if `main` CI is still in progress; forks and mirrors must set repository
    variable `CI_FULL=true` so all suites run on `main`)
  - `release` (Create Release, `needs: [verify]`): runs
    `scafctl run action release` (GoReleaser + keyless Cosign + Syft SBOMs) and
    `scafctl run action generate-index`, then uploads `dist/index.html` to the
    GitHub release
  - `benchmark` (`needs: [release]`): compares release benchmarks against the
    previous release tag using `benchstat`. CLI releases do not publish catalog
    solutions; catalog solutions are published independently when their files
    change via `publish-tutorials.yml`.

### 3. **`publish-tutorials.yml`** -- Publish Catalog Solutions

- **Triggers**: Pull requests to `main` or `develop` and pushes to `main`
  touching `examples/solutions/hello-world/**`, `examples/solutions/tutorials/**`,
  `examples/solutions/catalog/**`, or `.github/workflows/publish-tutorials.yml`,
  plus `workflow_dispatch` (optional `solution`, `version`, and boolean `force`
  inputs)
- **Jobs**:
  - `validate` (`pull_request`): builds `scafctl` and runs
    `plugins install --if-missing`, `validate --strict`, and `test` for every
    solution listed in `examples/solutions/catalog/catalog-manifest.txt`
  - `publish` (`push` or `workflow_dispatch` on `oakwood-commons`): inspects
    each solution's `:latest` manifest (`org.opencontainers.image.version` and
    `dev.scafctl.build.commit`) and highest published stable version in GHCR,
    skips unchanged solutions whose `:latest` digest has a valid Cosign
    signature (re-queuing unsigned digests for `sign` without repackaging, and
    exiting `0` cleanly when all solutions are up to date and signed), and for
    new or changed solutions runs `plugins install --if-missing`,
    `validate --strict`, and `test`, computes the next stable semver version
    (using `metadata.version` when higher than the published stable baseline,
    otherwise auto-incrementing the patch version without colliding with
    existing tags; `workflow_dispatch` `version` overrides push with `--force`
    and omit `--latest` for prereleases or versions below the published stable
    baseline), packages, and pushes with `--latest` plus SPDX SBOM referrer
  - `sign` (`needs: [publish]`): calls
    `oakwood-commons/scafctl/.github/workflows/sign-plugin.yml@sign-plugin/v1`
    to sign each published solution artifact and attached SBOM referrers with
    keyless Cosign OIDC

### 4. **`codeql.yml`** -- CodeQL Static Analysis

- **Triggers**: Pushes and pull requests to `main`, plus weekly schedule

### 5. **`benchmark.yml`** -- On-Demand PR Benchmarks

- **Triggers**: `/benchmark` comment on a pull request by a maintainer

### 6. **`vscode.yml`** & **`vscode-release.yml`** -- VS Code Extension

- **Triggers**: Changes under `editors/vscode/**` (`vscode.yml`) and
  `vscode/v*` tags (`vscode-release.yml`)

### 7. **`docs.yml`**, **`pages.yml`**, **`sign-plugin.yml`**, **`dco.yml`**

- `docs.yml` runs documentation drift tests and Hugo build validation on
  documentation pull requests (and pushes to `main`), complementing GitHub Pages
  deployment (`pages.yml`), reusable keyless plugin OCI signing
  (`sign-plugin.yml`), and DCO sign-off verification (`dco.yml`)

## Running CI Actions Locally

Bootstrap `dist/scafctl` once, then run any action from the repository root:

~~~bash
go build -trimpath -o dist/scafctl ./cmd/scafctl/scafctl.go

./dist/scafctl run action --list
./dist/scafctl run action lint-changed
./dist/scafctl run action mod-tidy
./dist/scafctl run action test-unit
./dist/scafctl run action test-race
./dist/scafctl run action test-integration
./dist/scafctl run action test-e2e
./dist/scafctl run action lint-solutions
~~~

## Secrets & Variables Configuration

Configure repository or organization secrets and variables under Settings ->
Secrets and variables -> Actions:

- **`CI_FULL`** (variable) -- Optional boolean string (`true`) enabling the full
  parallel CI matrix by default on contributor forks or mirrors outside
  `oakwood-commons`
- **`SCAFCTL_SECRET_KEY`** -- Required by `release.yml`
  (`Verify Release Pre-flight` and `Benchmark vs Previous Release` jobs)
- **`CODECOV_TOKEN`** -- Optional token for uploading coverage reports in
  `test.yml`
- **`HOMEBREW_TAP_TOKEN`** -- Token for updating the Homebrew cask during
  `release.yml`
- **`VSCE_PAT`** / **`OVSX_PAT`** -- Required by `vscode-release.yml` for
  Visual Studio Marketplace and Open VSX publishing

## Troubleshooting

### Build or test failures

- Verify `go.mod` and `actions.yaml` are present at the repository root
- Reproduce the exact failing CI step locally with
  `./dist/scafctl run action <name>`

### Linting failures

- Run `./dist/scafctl run action lint` (or `lint-changed`) locally to see the
  same findings using the pinned `golangci-lint` binary in `.tool/`
- Auto-fix supported findings with `./dist/scafctl run action lint-fix`
