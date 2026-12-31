---
title: "scafctl"
description: "Declaratively discover data, shape configuration, and run portable workflows for humans and AI agents."
type: docs
---

<div class="bp-hero" role="region" aria-labelledby="bp-hero-heading">
  <div class="bp-hero-header">
    <img class="bp-lockup" src="images/scafctl-logo.svg" alt="scafctl Configuration Flow" width="180" height="56">
    <span class="bp-edition">OAKWOOD COMMONS // WORKFLOW ENGINE</span>
  </div>
  <div class="bp-hero-body">
    <div>
      <div class="bp-eyebrow"><span class="bp-dot" aria-hidden="true"></span><span>CONFIGURATION FLOW // DECLARATIVE BY DESIGN</span></div>
      <h1 class="bp-hero-title" id="bp-hero-heading">Replace brittle setup and ops scripts<br>with testable, portable Solutions.</h1>
      <p class="bp-hero-desc"><code>scafctl</code> turns both Day-0 project scaffolding and Day-2 operational automation into deterministic, human-reviewable YAML <strong>Solutions</strong> for humans and AI agents. Gather live data from APIs, files, Git, and environments, shape and validate configuration with <a href="https://cel.dev/">CEL</a>, execute parallel workflows on Linux, macOS, and Windows with built-in POSIX shell and multi-cloud auth, and share versioned bundles via OCI catalogs.</p>
      <div class="bp-cta-row">
        <a class="bp-btn-primary" href="docs/getting-started/getting-started/">Get Started -&gt;</a>
        <a class="bp-btn-secondary" href="docs/getting-started/connect-ai-agent/">Connect Your AI Agent</a>
        <a class="bp-btn-secondary" href="docs/examples/">Explore Examples</a>
      </div>
      <div class="bp-hero-badges">
        <a href="docs/concepts/stability/"><img src="https://img.shields.io/badge/Status-Beta-00b4d8" alt="Status: Beta"></a>
        <a href="https://github.com/oakwood-commons/scafctl/blob/main/LICENSE"><img src="https://img.shields.io/badge/License-Apache_2.0-blue.svg" alt="License"></a>
        <a href="https://github.com/oakwood-commons/scafctl/releases"><img src="https://img.shields.io/github/v/release/oakwood-commons/scafctl" alt="Release"></a>
      </div>
    </div>
  </div>
  <div class="bp-hero-footer">
    <span>DECLARATIVE BY DESIGN.</span>
    <span class="bp-state">LINUX / MACOS / WINDOWS // 24 PROVIDERS // MCP READY</span>
  </div>
</div>

<div class="bp-pipeline-strip" aria-label="scafctl execution pipeline">
  <div class="bp-pipeline-step">
    <svg viewBox="0 0 24 24" fill="none" stroke="#00e9f2" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M14 2H6a2 2 0 00-2 2v16a2 2 0 002 2h12a2 2 0 002-2V8z"/><polyline points="14 2 14 8 20 8"/></svg>
    <span><strong>Solution YAML</strong><br>Inputs &amp; schema</span>
  </div>
  <span class="bp-pipeline-arrow" aria-hidden="true">-&gt;</span>
  <div class="bp-pipeline-step">
    <svg viewBox="0 0 24 24" fill="none" stroke="#00e9f2" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><ellipse cx="12" cy="5" rx="9" ry="3"/><path d="M21 12c0 1.66-4 3-9 3s-9-1.34-9-3"/><path d="M3 5v14c0 1.66 4 3 9 3s9-1.34 9-3V5"/></svg>
    <span><strong>1. Resolvers</strong><br>Read-only DAG</span>
  </div>
  <span class="bp-pipeline-arrow" aria-hidden="true">-&gt;</span>
  <div class="bp-pipeline-step">
    <svg viewBox="0 0 24 24" fill="none" stroke="#00e9f2" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="7 7 12 12 7 17"/><polyline points="13 7 18 12 13 17"/></svg>
    <span><strong>2. Transform &amp; Validate</strong><br>Shape &amp; gate</span>
  </div>
  <span class="bp-pipeline-arrow" aria-hidden="true">-&gt;</span>
  <div class="bp-pipeline-step">
    <svg viewBox="0 0 24 24" fill="#00e9f2" aria-hidden="true"><polygon points="6 4 20 12 6 20 6 4"/></svg>
    <span><strong>3. Actions</strong><br>Parallel workflow</span>
  </div>
</div>

## Choose Your On-Ramp

<div class="bp-pillars">
  <div class="bp-card">
    <div class="bp-card-head">
      <svg viewBox="0 0 24 24" fill="none" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="4 17 10 11 4 5"/><line x1="12" y1="19" x2="20" y2="19"/></svg>
      <h3>Start from the CLI</h3>
    </div>
    <p>Install <code>scafctl</code>, run <code>scafctl run solution hello-world</code> with zero copy-pasting, and follow the 6-lesson <a href="docs/getting-started/getting-started/">Core Track</a> to author resolvers, actions, tests, and OCI bundles.</p>
  </div>
  <div class="bp-card">
    <div class="bp-card-head">
      <svg viewBox="0 0 24 24" fill="none" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="4" y="4" width="16" height="16" rx="2"/><rect x="9" y="9" width="6" height="6"/><line x1="9" y1="1" x2="9" y2="4"/><line x1="15" y1="1" x2="15" y2="4"/><line x1="9" y1="20" x2="9" y2="23"/><line x1="15" y1="20" x2="15" y2="23"/><line x1="20" y1="9" x2="23" y2="9"/><line x1="20" y1="14" x2="23" y2="14"/><line x1="1" y1="9" x2="4" y2="9"/><line x1="1" y1="14" x2="4" y2="14"/></svg>
      <h3>Start with AI</h3>
    </div>
    <p>Run <code>scafctl mcp init</code> to connect VS Code, Claude, Cursor, or OpenCode in one minute so your assistant authors validated, dry-runnable YAML against live schemas (<a href="docs/getting-started/connect-ai-agent/">Connect Your AI Agent</a>).</p>
  </div>
</div>

## 30-Second Walkthrough

{{% steps %}}
1. **Install `scafctl`**

   Install on macOS, Linux, or Windows (`x86_64` and `arm64` archives on [GitHub Releases](https://github.com/oakwood-commons/scafctl/releases/latest)):

   {{< install-tabs "walkthrough" >}}

2. **Run `hello-world` from Any Directory**

   Inspect parameters with `--usage` and run the official catalog `hello-world` solution with zero copy-pasting or plugin fetches:

   ```shell
   scafctl get solution hello-world --usage
   ```

   ```shell
   scafctl run solution hello-world
   ```

   ```output
   [ok] displayGreeting (0ms)
   Hello, World!
   ```

   Override its parameter inline from the CLI:

   ```shell
   scafctl run solution hello-world -r greeting="Hello, team!"
   ```

   ```output
   [ok] displayGreeting (0ms)
   Hello, team!
   ```

3. **Peek Inside `hello-world` YAML**

   Every Solution pairs typed `spec.resolvers` with `spec.workflow.actions` -- plain literals and `rslvr:` references with zero magic:

   ```yaml
   apiVersion: scafctl.io/v1
   kind: Solution
   metadata:
     name: hello-world
     version: 0.1.0
   spec:
     resolvers:
       greeting:
         type: string
         resolve:
           with:
             - provider: parameter
               inputs:
                 key: greeting
                 default: Hello, World!
     workflow:
       actions:
         displayGreeting:
           provider: message
           inputs:
             type: success
             message:
               rslvr: greeting
   ```
{{% /steps %}}

---

## Before & After: Scripts vs. Solutions

| Dimension | Ad-Hoc Scripts (`setup.sh` + `setup.ps1`) | Declarative `solution.yaml` |
| --- | --- | --- |
| **Cross-OS portability** | Two divergent scripts (`bash` + PowerShell) | One YAML file using an embedded POSIX shell |
| **Discoverability** | Read source code or hope comments match flags | `scafctl get solution <name> --usage` and `--interactive-params` |
| **Safe previews** | Re-implement `--dry-run` by hand per step | Resolvers gather read-only state; actions print `WhatIf` plans |
| **Input & rule checks** | Late runtime crashes after partial writes | Aggregated `validate` barriers fail before any action runs |
| **Testing** | Fragile shell mocks or manual smoke runs | Sandboxed `scafctl test` assertions against `__output` and `__files` |

---

## Six Pillars of Portable Automation

<div class="bp-pillars">
  <div class="bp-card">
    <div class="bp-card-head">
      <svg viewBox="0 0 24 24" fill="none" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="6" cy="6" r="3"/><circle cx="6" cy="18" r="3"/><circle cx="18" cy="12" r="3"/><line x1="8.59" y1="7.51" x2="15.42" y2="10.49"/><line x1="15.41" y1="13.51" x2="8.59" y2="16.49"/></svg>
      <h3>Determinism</h3>
    </div>
    <p>Separate read-only <code>spec.resolvers</code> from side-effecting <code>spec.workflow.actions</code>, infer parallel DAG waves automatically, and verify plans with <code>--dry-run</code> and diffable snapshots.</p>
  </div>
  <div class="bp-card">
    <div class="bp-card-head">
      <svg viewBox="0 0 24 24" fill="none" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M22 11.08V12a10 10 0 11-5.93-9.14"/><polyline points="22 4 12 14.01 9 11.01"/></svg>
      <h3>Testing</h3>
    </div>
    <p>Validate schemas and CEL expressions with <code>scafctl validate --strict</code>, auto-fix lint findings with <code>--fix</code>, and run sandboxed assertions with <code>scafctl test</code>.</p>
  </div>
  <div class="bp-card">
    <div class="bp-card-head">
      <svg viewBox="0 0 24 24" fill="none" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="11" width="18" height="11" rx="2" ry="2"/><path d="M7 11V7a5 5 0 0110 0v4"/></svg>
      <h3>Authentication</h3>
    </div>
    <p>Authenticate Entra ID, GitHub, GCP, and OpenShift (PKCE, device code, workload identity, service principals) plus OS-keyring AES-256-GCM secrets with automatic <code>scrt:</code>/<code>tkn:</code> redaction.</p>
  </div>
  <div class="bp-card">
    <div class="bp-card-head">
      <svg viewBox="0 0 24 24" fill="none" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 16V8a2 2 0 00-1-1.73l-7-4a2 2 0 00-2 0l-7 4A2 2 0 003 8v8a2 2 0 001 1.73l7 4a2 2 0 002 0l7-4A2 2 0 0021 16z"/><polyline points="3.27 6.96 12 12.01 20.73 6.96"/><line x1="12" y1="22.08" x2="12" y2="12"/></svg>
      <h3>Extensibility</h3>
    </div>
    <p>Extend workflows with typed gRPC provider and auth plugins auto-fetched from signed OCI catalogs, or embed the engine inside custom Go CLIs via <code>RootOptions</code>.</p>
  </div>
  <div class="bp-card">
    <div class="bp-card-head">
      <svg viewBox="0 0 24 24" fill="none" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="4 17 10 11 4 5"/><line x1="12" y1="19" x2="20" y2="19"/></svg>
      <h3>Multi-Platform</h3>
    </div>
    <p>Execute shell actions identically on Linux, macOS, and Windows using an embedded POSIX shell with zero WSL, Git Bash, or Python runtime dependencies.</p>
  </div>
  <div class="bp-card">
    <div class="bp-card-head">
      <svg viewBox="0 0 24 24" fill="none" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="4" y="4" width="16" height="16" rx="2"/><rect x="9" y="9" width="6" height="6"/><line x1="9" y1="1" x2="9" y2="4"/><line x1="15" y1="1" x2="15" y2="4"/><line x1="9" y1="20" x2="9" y2="23"/><line x1="15" y1="20" x2="15" y2="23"/><line x1="20" y1="9" x2="23" y2="9"/><line x1="20" y1="14" x2="23" y2="14"/><line x1="1" y1="9" x2="4" y2="9"/><line x1="1" y1="14" x2="4" y2="14"/></svg>
      <h3>AI</h3>
    </div>
    <p>Make any coding agent an instant <code>scafctl</code> expert in one minute with <code>scafctl mcp init</code>, producing clean, human-reviewable YAML verified by <code>validate</code>, <code>test</code>, and <code>--dry-run</code>.</p>
  </div>
</div>

---

## Core Concepts

<div class="bp-pillars">
  <div class="bp-card">
    <div class="bp-card-head">
      <svg viewBox="0 0 24 24" fill="none" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M14 2H6a2 2 0 00-2 2v16a2 2 0 002 2h12a2 2 0 002-2V8z"/><polyline points="14 2 14 8 20 8"/><line x1="9" y1="13" x2="15" y2="13"/><line x1="9" y1="17" x2="13" y2="17"/></svg>
      <h3>Solution</h3>
    </div>
    <p>A declarative YAML file stating what data to gather and what work to perform -- versionable, composable, testable, and shareable via OCI registries.</p>
  </div>
  <div class="bp-card">
    <div class="bp-card-head">
      <svg viewBox="0 0 24 24" fill="none" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><ellipse cx="12" cy="5" rx="9" ry="3"/><path d="M21 12c0 1.66-4 3-9 3s-9-1.34-9-3"/><path d="M3 5v14c0 1.66 4 3 9 3s9-1.34 9-3V5"/></svg>
      <h3>Resolver</h3>
    </div>
    <p>A named pipeline unit that fetches, transforms, and validates a value across fallback sources while executing independent branches in parallel.</p>
  </div>
  <div class="bp-card">
    <div class="bp-card-head">
      <svg viewBox="0 0 24 24" fill="none" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polygon points="5 3 19 12 5 21 5 3"/></svg>
      <h3>Action</h3>
    </div>
    <p>A side-effect operation (run a command, call an API, render a file tree) arranged in a dependency graph with retries, conditions, <code>forEach</code>, and <code>finally</code>.</p>
  </div>
  <div class="bp-card">
    <div class="bp-card-head">
      <svg viewBox="0 0 24 24" fill="none" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="3" y="3" width="7" height="7" rx="1"/><rect x="14" y="3" width="7" height="7" rx="1"/><rect x="14" y="14" width="7" height="7" rx="1"/><rect x="3" y="14" width="7" height="7" rx="1"/></svg>
      <h3>Provider</h3>
    </div>
    <p>A stateless execution primitive that powers resolvers and actions. Ships with 20 built-in providers and 4 official plugin providers auto-fetched from OCI catalogs.</p>
  </div>
</div>

---

## Providers

`scafctl` ships with 20 built-in providers and 4 official plugin providers (24 total, auto-resolved on first use):

`cel` | `cosign` | `debug` | `directory` | `env` | `exec` | `file` | `git` | `github` | `go-template` | `hcl` | `http` | `identity` | `kubeconfig` | `message` | `metadata` | `oci` | `parameter` | `secret` | `sleep` | `solution` | `state` | `static` | `validation`

```shell
# List all providers
scafctl get provider
```

```shell
# Inspect a specific provider's schema and examples
scafctl get provider http
```

---

## Documentation

### Get Started
- [Getting Started](docs/getting-started/getting-started/): Install and run your first solution
- [Resolvers](docs/getting-started/resolver-tutorial/): Gather and transform data
- [Actions](docs/getting-started/actions-tutorial/): Execute operations
- [Connect Your AI Agent](docs/getting-started/connect-ai-agent/): Register `scafctl mcp serve` with `scafctl mcp init`
- [Examples & Catalog Solutions](docs/examples/): Embedded starter examples and curated catalog solutions
- [Mental Model & Execution Lifecycle](docs/concepts/mental-model-and-lifecycle/): Resolver stages, DAG phases, and `--dry-run`
- [Stability & Versioning](docs/concepts/stability/): Pre-1.0 Beta guarantees and deprecation policy

### Go Deeper
- [Multi-Auth & Keyless Workflows](docs/guides/auth/multi-auth-keyless-workflows/): Combine GitHub, GCP, Entra, `scrt:` secrets, and keyless Cosign signing
- [Catalog](docs/getting-started/catalog-tutorial/): Share solutions via OCI
- [Publishing Catalog Solutions](docs/guides/packaging/publishing-solutions-tutorial/): Design, sign, and publish reusable solutions
- [MCP Server](docs/guides/api-and-ops/mcp-server-tutorial/): Connect AI coding agents (`scafctl mcp serve`)
- [Provider Reference](docs/reference/provider-reference/): All 24 providers

---

## Example: CI/CD Pipeline

```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: pipeline
spec:
  resolvers:
    servers:
      type: array
      resolve:
        with:
          - provider: static
            inputs:
              value: ["prod-1", "prod-2"]

  workflow:
    actions:
      build:
        provider: exec
        inputs:
          command: "echo Building..."

      test:
        provider: exec
        dependsOn: [build]
        inputs:
          command: "echo Testing..."

      deploy:
        provider: exec
        dependsOn: [test]
        forEach:
          in:
            expr: "_.servers"
          concurrency: 2
        inputs:
          command:
            expr: "'echo Deploying ' + __item"

    finally:
      notify:
        provider: message
        inputs:
          type: success
          message: "Pipeline complete"
```

Render the completed workflow DAG directly in your terminal with `-o graph` (or append `-i` in an interactive terminal to drill into phases and inputs):

```shell
scafctl run solution -f pipeline.yaml -o graph
```

```output
Action Phase 1
╭────────────────────────────────────────────╮
│ ✓ build                                    │
│ succeeded · 236µs                          │
╰────────────────────────────────────────────╯
                      │
                      ▼
Action Phase 2
╭────────────────────────────────────────────╮
│ ✓ test                                     │
│ succeeded · 122µs                          │
│ [<- build]                                 │
╰────────────────────────────────────────────╯
                      │
                      ▼
Action Phase 3
╭────────────────────────────────────────────╮
│ ✓ deploy[0]                                │
│ succeeded · 149µs                          │
│ [<- test]                                  │
╰────────────────────────────────────────────╯
╭────────────────────────────────────────────╮
│ ✓ deploy[1]                                │
│ succeeded · 96µs                           │
│ [<- test]                                  │
╰────────────────────────────────────────────╯
                      │
                      ▼
Finally
╭────────────────────────────────────────────╮
│ ✓ notify                                   │
│ succeeded · finally · 88µs                 │
╰────────────────────────────────────────────╯
```

---

## Links

- [GitHub Repository](https://github.com/oakwood-commons/scafctl)
- [Releases](https://github.com/oakwood-commons/scafctl/releases)
- [Discussions](https://github.com/oakwood-commons/scafctl/discussions)
- [Contributing](https://github.com/oakwood-commons/scafctl/blob/main/CONTRIBUTING.md)
