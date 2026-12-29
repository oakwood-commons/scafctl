# Contributing to scafctl

Thank you for your interest in contributing to scafctl! This document provides guidelines and best practices for contributing.

## How to Contribute

There are two ways to contribute: open an issue, or send a pull request for
an issue that has been accepted. The best first step is usually the issue.

### Issues Are the Preferred Contribution

A clear, well-described issue is the most valuable thing you can send. It
lets maintainers validate the problem, check how the change fits the
architecture, and agree on the approach before anyone spends effort on an
implementation. Maintainers may implement a good report directly. If we
implement your report, you get the credit: we will mention you on the
resulting PR and, where you agree, add a `Co-authored-by` trailer to the
commit.

### Issue-First Pull Requests

Maintainers work issue-first: validate the change on an issue, agree on the
approach, then implement. Pull requests from outside the maintainers team
follow the same flow, because reconstructing a change's intent from a
finished diff alone is the most expensive part of reviewing it.

If you are not on the maintainers team and want to submit a PR:

1. Open an issue describing the bug or the feature, using the issue
   templates.
2. Wait for a maintainer to accept the issue. The `accepted` label means
   "maintainers agree this should be done; outside PRs welcome."
3. Open the PR and link the accepted issue in the PR template.

An unsolicited PR that changes code or behavior without a linked accepted
issue may be closed by a maintainer with a pointer back to this section.
That is not a judgment about your code -- it is how we keep reviewing
sustainable. Open the issue, get it accepted, and the PR is welcome. Two
kinds of PR are exempt and do not need an accepted issue:

- PRs submitted by members of the maintainers team, and
- typo and docs-only fixes.

For large or architectural changes the approach must be agreed on the issue
before work starts. A maintainer may ask for a design sketch on the issue
first; spending that time up front is better than having a finished PR
reworked afterwards.

Maintainers apply this policy manually during triage. Nothing here is
automated: no bot enforces this policy -- a maintainer reads the PR and
applies it.

### AI-Assisted Contributions

PRs written with the help of AI tools are welcome under the same standards
as any other contribution, with one expectation: disclosure. Every PR author
-- whatever tooling they used -- must have reviewed the diff and be able to
explain every change. If AI tools helped produce the PR, tick the
AI-assistance checkbox on the PR template too.

Copilot reviews every PR regardless of how it was written, but that does
not replace your own understanding: a PR whose author cannot answer
questions about its own diff puts the review cost back on the maintainers.
Disclosed AI assistance from an author who understands the change is
unremarkable; an undisclosed surprise diff is not.

## Code of Conduct

See our [Code of Conduct](CODE_OF_CONDUCT.md).

## Getting Started

### Developer Certificate of Origin (DCO) & Commit Signing

All commits must be:

1. **GPG/SSH signed** (`-S`) — verifies commit author identity
2. **DCO signed-off** (`-s`) — certifies you have the right to submit the contribution under the project's license per the [Developer Certificate of Origin](https://developercertificate.org/)

Sign commits with both `-s` and `-S`:

```bash
git commit -s -S -m "feat(provider): add new provider"
```

If you forget, amend the last commit:

```bash
git commit --amend -s -S --no-edit
```

> **Tip**: To sign all commits automatically, configure Git once:
>
> ```bash
> git config --global commit.gpgSign true
> git config --global user.signingkey <YOUR_KEY_ID>
> ```

### Getting Help and Support Expectations

scafctl is maintained on a best-effort, community-driven basis. We aim to:

- **Triage new issues** within 1-2 weeks
- **Review pull requests** within 2 weeks
- **Respond to security reports** within 48 hours (see [SECURITY.md](.github/SECURITY.md))

For questions and discussions, use
[GitHub Discussions](https://github.com/oakwood-commons/scafctl/discussions)
or open an issue.

We appreciate your patience and contributions!

### Prerequisites

- Go 1.26.0+
- Git
- (Go linters and formatters are installed automatically into `.tool/` via `actions.yaml`)

### Setup

~~~bash
# Clone the repository
git clone https://github.com/oakwood-commons/scafctl.git
cd scafctl

# Bootstrap the CLI binary
go build -trimpath -o dist/scafctl ./cmd/scafctl/scafctl.go

# Build with version metadata, run unit tests, and run the pinned linter
./dist/scafctl run action build
./dist/scafctl run action test
./dist/scafctl run action lint-changed
~~~

## Development Workflow

The steps below assume the change already has an accepted issue (see
[How to Contribute](#how-to-contribute)); typo and docs-only fixes excepted.

### 1. Create a Branch

```bash
git checkout -b feat/my-feature
# or
git checkout -b fix/my-bugfix
```

### 2. Make Changes

Follow the coding standards below.

### 3. Test Your Changes

~~~bash
# Fast unit and package tests
./dist/scafctl run action test

# Unit tests with atomic coverage profile (.cache/cover/coverage.txt)
./dist/scafctl run action test-unit

# Unit tests with race detector
./dist/scafctl run action test-race

# Run specific package tests directly during iteration
go test ./pkg/provider/...

# API, CLI, and functional solution integration tests
./dist/scafctl run action test-integration

# End-to-end Ginkgo test suites
./dist/scafctl run action test-e2e
~~~

### 3b. Run Benchmarks

~~~bash
# Run all benchmarks (quick, single iteration)
scafctl run action bench

# Run benchmarks for a specific package
scafctl run action bench benchPkg=./pkg/resolver/...

# Run benchmarks with higher count for comparison
scafctl run action bench benchCount=6

# Run benchmarks matching a pattern
scafctl run action bench benchPattern=BenchmarkRedact

# CI-style run (5 iterations) for statistical comparison
scafctl run action bench benchCount=5

# Compare benchmarks between branches (manual)
git stash && go test -bench=. -benchmem -count=6 ./... > base.txt && git stash pop
go test -bench=. -benchmem -count=6 ./... > pr.txt
benchstat base.txt pr.txt
~~~

All new features and providers should include benchmark tests in `*_test.go` files.
Use `b.Loop()` (not `for i := 0; i < b.N; i++`) for benchmark loops.
Always call `b.ReportAllocs()` before `b.ResetTimer()` in every benchmark function.
Benchmark-only files should use the `*_benchmark_test.go` naming convention.

Benchmarks do **not** run automatically on every PR (comparative Go benchmarks
on shared CI runners are too noisy to gate merges on, and this repo's PR
benchmark job is not a required check). Instead:

- **On demand per PR**: comment `/benchmark` on a pull request (maintainers
  only) to trigger `.github/workflows/benchmark.yml`. Only a maintainer can
  invoke it, but the PR's own code is still untrusted once checked out, so the
  workflow splits into three jobs to keep secrets and write access away from
  it: a `gate` job authorizes the command, an unprivileged `benchmark` job
  checks out and runs the PR's changed benchmark packages against the base
  branch with `benchstat` (no repo secrets, no write permissions), and a
  `report` job -- which never checks out PR code -- downloads the results and
  posts/updates the PR comment.
- **On every release**: pushing a `v*` tag triggers a `benchmark` job in
  `.github/workflows/release.yml` that runs the full benchmark suite on the
  new tag, compares it against the previous release tag with `benchstat`, and
  uploads `benchmark-comparison.txt` as a release asset.

### 4. Lint Your Code

~~~bash
# Lint only changes introduced by your branch (pinned golangci-lint in .tool/)
./dist/scafctl run action lint-changed

# Full repository lint (root + e2e)
./dist/scafctl run action lint

# Auto-fix supported lint and formatting findings
./dist/scafctl run action lint-fix
./dist/scafctl run action format
~~~

### 5. Commit with Conventional Commits

```bash
# Format: <type>(<scope>): <description>

git commit -m "feat(provider): add rate-limit provider"
git commit -m "fix(resolver): handle nil pointer in graph builder"
git commit -m "docs(tutorial): add provider development guide"
git commit -m "test(action): add retry backoff tests"
git commit -m "refactor(cli): simplify output formatting"
```

**Types:**

- `feat`: New feature
- `fix`: Bug fix
- `docs`: Documentation
- `test`: Tests
- `refactor`: Code refactoring
- `perf`: Performance improvement
- `chore`: Maintenance tasks

### 6. Push and Create PR

```bash
git push origin feat/my-feature
```

Then create a Pull Request on GitHub.

### Contributing from a Fork

External contributors are welcome to fork the repository and submit pull
requests -- for an accepted issue, following
[Issue-First Pull Requests](#issue-first-pull-requests) above. CI runs
automatically on code-affecting PRs (including those from forks) with the
following security model. Note that docs-only changes may not trigger all workflows
due to path filters:

- **Lint, Test, and Plugin SDK Compatibility** run automatically on fork PRs in
  an unprivileged sandbox (read-only token, no access to repository secrets).
- **Benchmarks** are not part of automatic fork PR CI (see above -- they are
  triggered on demand via `/benchmark`). When triggered, the job that checks
  out and executes the PR's own code runs unprivileged (read-only, no
  secrets); a separate job downloads its results and posts the comparison
  comment.
- **First-time contributors** may require a maintainer to approve the workflow run
  via the GitHub repository setting "Require approval for first-time contributors."

This means your PR will get full CI feedback without needing maintainer
intervention (after your first contribution is approved). No secrets are ever
exposed to fork code.

## Coding Standards

### Error Handling

```go
// Good: Wrap errors with context
if err != nil {
    return fmt.Errorf("failed to load config: %w", err)
}

// Good: Use sentinel errors
var ErrNotFound = errors.New("resource not found")

// Bad: Panic in library code
if config == nil {
    panic("config is nil") // Don't do this
}
```

### Logging

Use `logr/zapr` for logging:

```go
lgr := logger.FromContext(ctx)
lgr.V(1).Info("processing request", "url", url)  // Debug level
lgr.V(0).Info("request complete", "status", 200) // Info level
lgr.Error(err, "request failed", "url", url)     // Error level
```

### CLI Output

Use the `Writer` package for terminal output:

```go
w := writer.FromContext(ctx)
w.WriteMessage(output.MessageTypeInfo, "Processing...")
w.WriteMessage(output.MessageTypeSuccess, "Done!")
w.WriteMessage(output.MessageTypeError, "Failed!")
```

### Struct Tags

Always include JSON/YAML tags and Huma validation:

```go
type Config struct {
    Name        string `json:"name" yaml:"name" doc:"Resource name" maxLength:"100" example:"my-resource"`
    Port        int    `json:"port" yaml:"port" doc:"Listen port" minimum:"1" maximum:"65535" example:"8080"`
    Enabled     bool   `json:"enabled" yaml:"enabled" doc:"Enable feature"`
    Tags        []string `json:"tags,omitempty" yaml:"tags,omitempty" doc:"Resource tags" maxItems:"20"`
}
```

### Testing

Use testify for assertions:

```go
func TestMyFunction(t *testing.T) {
    // Arrange
    input := "test"
    
    // Act
    result, err := MyFunction(input)
    
    // Assert
    require.NoError(t, err)
    assert.Equal(t, "expected", result)
    assert.NotEmpty(t, result)
    assert.Contains(t, result, "test")
}

// Table-driven tests
func TestMyFunction_Cases(t *testing.T) {
    tests := []struct {
        name     string
        input    string
        expected string
        wantErr  bool
    }{
        {"empty input", "", "", true},
        {"valid input", "test", "result", false},
    }
    
    for _, tt := range tests {
        t.Run(tt.name, func(t *testing.T) {
            result, err := MyFunction(tt.input)
            if tt.wantErr {
                assert.Error(t, err)
                return
            }
            require.NoError(t, err)
            assert.Equal(t, tt.expected, result)
        })
    }
}
```

### Integration Tests and External Services

Integration tests in [tests/integration/](tests/integration/) and
package-level integration tests are designed to run locally without
external registry access. If registry-backed tests are added in the future,
we will document required credentials and how to provide them.

### Mocks

Place mocks in `mock.go` files:

```go
// mock.go
type MockProvider struct {
    ExecuteFunc func(ctx context.Context, input any) (*Output, error)
}

func (m *MockProvider) Execute(ctx context.Context, input any) (*Output, error) {
    if m.ExecuteFunc != nil {
        return m.ExecuteFunc(ctx, input)
    }
    return &Output{Data: map[string]any{}}, nil
}
```

## Project Structure

```
scafctl/
├── cmd/scafctl/          # Main entry point
├── docs/                  # Documentation
│   ├── getting-started/  # Onboarding tutorials
│   ├── concepts/         # Architecture, glossary, and stability
│   ├── guides/           # Task-oriented how-to guides
│   ├── cookbooks/        # End-to-end recipes
│   ├── reference/        # Provider, CLI, and API references
│   └── contributing/     # Design documents and contributor docs
├── examples/             # Example solutions and configs
├── pkg/                  # Library code
│   ├── action/           # Action execution
│   ├── celexp/           # CEL expression handling
│   ├── cmd/              # CLI commands
│   ├── config/           # Configuration management
│   ├── provider/         # Provider framework
│   │   └── builtin/      # Built-in providers
│   ├── plugin/           # Plugin system
│   ├── resolver/         # Resolver execution
│   ├── settings/         # Runtime settings
│   ├── solution/         # Solution loading
│   └── terminal/         # Terminal I/O
└── tests/
    └── integration/      # Integration tests
```

## Adding a New Provider

1. Create directory: `pkg/provider/builtin/myprovider/`
2. Implement `provider.Provider` interface
3. Register in `pkg/provider/builtin/builtin.go`
4. Add tests: `my_provider_test.go`
5. Add examples to `Descriptor.Examples`
6. Update provider reference docs if public

See [Provider Development Guide](docs/guides/extending/provider-development.md).

## Adding a New CLI Command

1. Create package: `pkg/cmd/scafctl/mycommand/`
2. Implement command factory function
3. Register in parent command (e.g., `root.go`)
4. Add integration tests in `tests/integration/cli_test.go`
5. Update docs/contributing/design/cli.md

Pattern:

```go
package mycommand

import (
    "github.com/spf13/cobra"
    "github.com/oakwood-commons/scafctl/pkg/settings"
    "github.com/oakwood-commons/scafctl/pkg/terminal"
)

func CommandMyCommand(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
    cmd := &cobra.Command{
        Use:   "mycommand",
        Short: "Brief description",
        Long:  "Detailed description...",
        RunE: func(cmd *cobra.Command, args []string) error {
            // Implementation
            return nil
        },
    }
    
    cmd.Flags().StringVarP(&flag, "flag", "f", "", "Flag description")
    
    return cmd
}
```

## Documentation

- Keep README.md up to date
- Add guides or tutorials for new features under `docs/guides/` (or `docs/getting-started/` for core onboarding)
- Update TODO.md when completing items
- Include examples in provider descriptors

## Breaking Changes

`scafctl` is in pre-1.0 Beta (`v0.x`). See [Stability & Versioning](docs/concepts/stability.md) for the full surface tier contract:

- **Patch releases (`0.x.PATCH`)**: Zero breaking changes -- backward-compatible bug fixes and security patches only.
- **Stable-track surfaces** (public `apiVersion: scafctl.io/v1` Solution YAML fields, core CLI commands/flags and reserved shorthands, `-o json` / `-o yaml` output, `solution.lock`, OCI bundle layout, and supported Beta state file formats): Keep deprecated behavior functional **and** emit a deprecation warning through at least one `0.MINOR` release and all its `0.N.x` patches before removal (`deprecated:"true"` / `deprecated-field` plus continued parse/translate support for spec fields; a hidden forwarding alias or deprecated flag that still works while writing a deprecation notice to `stderr` for CLI changes; and continued read support with a deprecation warning plus a documented migration path before retiring a supported Beta artifact/state format).
- **gRPC plugin wire & handshake protocol**: Governed by the [Plugin Protocol Contract](docs/contributing/design/plugin-protocol-contract.md) -- keep protobuf wire changes additive, handle `Unimplemented` for new RPCs on both host and plugin, and require a warning release followed by a major release before raising the minimum supported protocol version or changing a handshake version.
- **Flexible pre-1.0 surfaces** (`pkg/...` Go packages and Go-side `scafctl-plugin-sdk` helpers, MCP tool and `serve` REST schemas, `scafctl lsp`, `beta: true` providers/solutions, and human TTY/TUI layout): May evolve in `0.MINOR.0` releases without compatibility shims once superseded.

When introducing a breaking change in `0.MINOR.0` (including removing a Stable-track surface after its deprecation window):

1. Mark the commit and PR title with `!` (`feat!: remove deprecated ...`) and include a `BREAKING CHANGE:` note describing the migration path
2. Update affected documentation, examples, and release/migration notes
3. Ensure unit and integration tests are updated

## Release Process

Releases are automated via GitHub Actions on tag push:

```bash
git tag v0.2.0
git push origin v0.2.0
```

## Getting Help

- Open an issue for bugs or feature requests
- Check existing issues and discussions
- Review design docs in `docs/contributing/design/`
- For security reports, see [SECURITY.md](.github/SECURITY.md)

## Recognition

Contributors are recognized in release notes and the GitHub contributors page.

Thank you for contributing! 🎉
