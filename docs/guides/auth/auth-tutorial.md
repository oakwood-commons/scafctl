---
title: "Authentication"
weight: 10
aliases:
  - "/docs/tutorials/auth-tutorial/"
---

# Authentication

Authenticate `scafctl` with cloud identity providers and OAuth2 servers to mint scoped tokens, bridge OCI and Git credentials, wire `kubectl`/`oc` kubeconfigs, and inject credentials into solutions without storing plaintext secrets on disk.

```mermaid
flowchart TB
  subgraph Flows ["Auth Sources"]
    direction LR
    I["<b>Interactive</b><br/>Browser + PKCE"]
    D["<b>Headless</b><br/>Device Code"]
    CI["<b>CI / Automated</b><br/>SP, WIF, PAT, App"]
  end

  subgraph Core ["scafctl Auth Engine"]
    direction LR
    H["<b>Official Plugins</b><br/>entra / github / gcp / openshift"]
    C["<b>Encrypted Cache</b><br/>AES-256-GCM Secret Store"]
    H --> C
  end

  subgraph Consumers ["Downstream Consumers"]
    direction LR
    SOL["<b>Solutions</b><br/>http authProvider / secret"]
    TOOL["<b>Dev Tools</b><br/>kube login / OCI / Git"]
  end

  Flows --> Core --> Consumers

  classDef primary fill:#0b2547,stroke:#00e9f2,stroke-width:1.5px,color:#eff7ff
  classDef accent fill:#0d2e57,stroke:#a4f6c5,stroke-width:1.5px,color:#eff7ff
  classDef subtle fill:#071e3d,stroke:#2e5a88,stroke-width:1px,color:#b0d0ec
  class I,D,CI subtle
  class H,C primary
  class SOL,TOOL accent
```

## Handler Directory

Official authentication handlers ship as signed plugin binaries auto-fetched on first login and cached locally. Custom OAuth2 endpoints can also be declared directly in configuration.

| Handler | Provider | Default Interactive Flow | Host-Aware | Guide |
| --- | --- | --- | --- | --- |
| `entra` | Microsoft Entra ID | Authorization Code + PKCE (auto device-code fallback) | No | [Microsoft Entra ID Authentication](entra-auth.md) |
| `github` | GitHub & Enterprise Server | Device code + browser auto-open | Yes (`--hostname`) | [GitHub Authentication](github-auth.md) |
| `gcp` | Google Cloud Platform | Browser OAuth + PKCE | No | [Google Cloud Authentication](gcp-auth.md) |
| `openshift` | Red Hat OpenShift | OAuth2 PKCE per cluster API URL | Yes (`--hostname`) | [OpenShift & Custom OAuth2 Authentication](openshift-and-oauth2-auth.md) |
| Custom OAuth2 | Generic OIDC / OAuth2 | Authorization Code + PKCE / Client Credentials / WIF | Optional (`--hostname`) | [OpenShift & Custom OAuth2 Authentication](openshift-and-oauth2-auth.md) |

See [Auth Profiles](auth-profiles-tutorial.md) for isolated `work` / `personal` sessions and [Auth Handler Migration](auth-migration-guide.md) if upgrading from older configurations.

---

## 1. Quick Check (Works Offline)

Verify installed handlers and active sessions without contacting any identity provider:

~~~shell
scafctl auth status
~~~

List all available and catalog-discoverable handlers:

~~~shell
scafctl get auth-handlers
~~~

To sign in interactively with any handler:

~~~shell
scafctl auth login entra
~~~

> **Remote workspaces:** If your browser runs on a laptop while `scafctl` runs in a remote container (Codespaces, DevSpaces, SSH), browser redirect to `localhost` will not reach the workspace. `scafctl` prompts you to paste the full redirect URL from the browser address bar to complete login.

---

## 2. Common `auth login` Flags

| Flag | Purpose |
| --- | --- |
| `--flow <name>` | Select handler flow (`interactive`, `device-code`, `service-principal`, `workload-identity`, `pat`, etc.) |
| `--browser <name>` | Override default browser (`chrome`, `msedge`, `firefox`, `safari`) |
| `--scope <scope>` | Request OAuth scope(s) at login (repeatable) |
| `--timeout <duration>` | Override flow timeout (default `5m`) |
| `--skip-if-authenticated` | Exit `0` without re-authenticating if already signed in (useful in scripts) |
| `--force` | Re-authenticate even if a session is already cached |
| `--profile <name>` | Store credentials in a named profile |
| `--hostname <host-or-alias>` | Target a host/cluster URL or saved alias (host-aware handlers) |
| `--save-alias <name>` | Persist a hostname alias after a successful host-aware login |
| `--callback-port <port>` | Bind local OAuth callback listener to a fixed port |

Examples:

~~~shell
# Idempotent check in setup scripts
scafctl auth login entra --skip-if-authenticated

# Open a specific browser profile/binary
scafctl auth login github --browser msedge

# Override flow and timeout for headless environments
scafctl auth login gcp --flow device-code --timeout 10m
~~~

---

## 3. Host-Aware Logins & Aliases

Host-aware handlers (`github`, `openshift`, and host-scoped `customOAuth2` handlers) partition sessions by hostname or cluster API server URL so you can stay signed in to multiple clusters or enterprise instances at once.

~~~shell
# Sign in to a cluster and save a short alias
scafctl auth login openshift --hostname https://api.prod.example.com:6443 --save-alias prod

# Subsequent logins use the saved alias
scafctl auth login openshift --hostname prod

# Manage saved aliases directly
scafctl auth alias set openshift staging https://api.staging.example.com:6443
scafctl auth alias list openshift
scafctl auth alias remove openshift staging
~~~

---

## 4. Inspecting Status & Minting Tokens

### Checking Sessions and CI Expiration Guards

~~~shell
# Detailed status table (add --all to include unauthenticated profile/registry rows)
scafctl auth status

# Structured output for scripts
scafctl auth status -o json

# CI guard: fail if unauthenticated or expiring within 15 minutes
scafctl auth status --exit-code --warn-within 15m
~~~

### Minting & Inspecting Access Tokens

~~~shell
# Mint or retrieve a scoped access token
scafctl auth token entra --scope https://graph.microsoft.com/.default

# Inspect JWT header and claims without verifying signatures
scafctl auth token entra --scope https://graph.microsoft.com/.default --decode

# Mint a per-cluster token by API server URL
scafctl auth token openshift --server https://api.prod.example.com:6443 --raw
~~~

Use `--raw` for scripting, `--clip` to copy to clipboard, `--curl` to emit a ready-to-run `curl` snippet, or `--export` to emit a shell export statement:

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
TOKEN=$(scafctl auth token entra --scope https://graph.microsoft.com/.default --raw)
curl -H "Authorization: Bearer $TOKEN" https://graph.microsoft.com/v1.0/me

# Or generate and evaluate an export statement directly
eval "$(scafctl auth token entra --scope https://graph.microsoft.com/.default --export)"
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
$TOKEN = scafctl auth token entra --scope https://graph.microsoft.com/.default --raw
Invoke-RestMethod -Headers @{ Authorization = "Bearer $TOKEN" } -Uri "https://graph.microsoft.com/v1.0/me"
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

### Managing Cached Tokens

~~~shell
# List cached access tokens across handlers
scafctl auth token list

# Remove only expired access tokens (preserves refresh tokens)
scafctl auth token list --purge-expired

# Purge expired cached access tokens for Entra (preserves valid and refresh tokens)
scafctl auth token purge entra

# Clear the active Entra session and refresh tokens
scafctl auth logout entra
~~~

---

## 5. Kubernetes & OpenShift `kubeconfig` Wiring

`scafctl kube` wires `kubectl` and `oc` directly to your `scafctl` auth handlers using a client-go `ExecCredential` block (`scafctl auth token ... --exec-credential`) so tokens refresh automatically on demand:

~~~shell
# Authenticate to a cluster and write a kubeconfig exec-credential entry
scafctl kube login prod --current --verify

# Authenticate to an arbitrary API server URL and save a cluster alias
scafctl kube login --handler openshift --server https://api.staging.example.com:6443 --save-alias staging

# List known clusters and inspect current kubeconfig status
scafctl kube list
scafctl kube status

# Remove a cluster entry (add --keep-credentials to preserve cached tokens)
scafctl kube logout prod
~~~

---

## 6. Consuming Auth in Solutions

### HTTP Provider with `authProvider`

Set `authProvider` (and optionally `scope`) on the `http` provider to acquire and inject a Bearer token automatically while preventing accidental token leaks in logs or dry-run reports:

<!-- tutorial-file: operations/auth/dryrun-token.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dryrun-token
  version: 1.0.0
  description: Preview tkn ValueRef placeholders offline with --dry-run before signing in

spec:
  resolvers:
    registry_auth_header:
      description: Authorization header formatted from a tkn ValueRef
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value:
                tkn: custom-ar
      transform:
        with:
          - provider: cel
            inputs:
              expression: '"Bearer " + __self'

  workflow:
    actions:
      check-registry:
        description: Preview an authenticated registry request without executing network calls
        provider: http
        inputs:
          url: "https://us-docker.pkg.dev/v2/"
          method: GET
          headers:
            Authorization:
              rslvr: registry_auth_header
            X-Registry-Token:
              tkn:
                handler: custom-ar
                scope: "registry:catalog:*"

  testing:
    config:
      skipBuiltins:
        - resolve-defaults
    cases:
      validate:
        description: Solution passes strict static validation offline
        command: [validate]
        args: ["--strict"]
        assertions:
          - expression: "__exitCode == 0"
      dryrun-placeholder-preview:
        description: Dry-run previews symbolic tkn placeholders without live credentials
        command: [run, solution]
        args: ["--dry-run", "-o", "json"]
        assertions:
          - expression: "__exitCode == 0"
          - contains: "tkn:custom-ar"
~~~
<!-- /tutorial-file -->

Run a solution using an authenticated `http` call against Microsoft Graph or GitHub:

<!-- tutorial-file: operations/auth/graph-example.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: graph-example
  version: 1.0.0

spec:
  resolvers:
    me:
      type: object
      resolve:
        with:
          - provider: http
            inputs:
              url: "https://graph.microsoft.com/v1.0/me"
              method: GET
              authProvider: entra
              scope: "https://graph.microsoft.com/.default"
~~~
<!-- /tutorial-file -->

GitHub repository metadata example:

<!-- tutorial-file: operations/auth/github-repos.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: github-repos
  version: 1.0.0

spec:
  resolvers:
    repos:
      type: array
      resolve:
        with:
          - provider: http
            inputs:
              url: "https://api.github.com/user/repos?per_page=10&sort=updated"
              method: GET
              authProvider: github
              autoParseJson: true
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self.body"
~~~
<!-- /tutorial-file -->

To use raw secrets or tokens (`scrt:` / `tkn:` prefixes) in `exec` or environment blocks with automatic output scrubbing, see [Credential Injection & Redaction](credentials-tutorial.md).

---

## 7. Logout, Diagnostics & Handler Lifecycle

~~~shell
# Log out of one handler or preview removing all sessions
scafctl auth logout entra
scafctl auth logout --all --dry-run

# Log out of all handlers without confirmation prompt
scafctl auth logout --all --yes

# Diagnose config, secrets store, clock skew, and cached token health
scafctl auth diagnose
scafctl auth diagnose --live-token

# Pre-install or inspect handler plugins
scafctl plugins list
scafctl plugins install entra --kind auth-handler
~~~

## Next Steps

- [Microsoft Entra ID Authentication](entra-auth.md) -- Interactive PKCE, service principal, AKS workload identity, and conditional access
- [GitHub Authentication](github-auth.md) -- Device code, PAT, GitHub App, and GitHub Enterprise Server
- [Google Cloud Authentication](gcp-auth.md) -- Browser OAuth, WIF, service account impersonation, and gcloud ADC
- [OpenShift & Custom OAuth2 Authentication](openshift-and-oauth2-auth.md) -- Cluster OAuth2, `auth.customOAuth2`, and custom plugin handlers
- [Credential Injection & Redaction](credentials-tutorial.md) -- `scrt:` and `tkn:` injection with automatic scrubbing
- [Docker Credential Helper](credential-helper-tutorial.md) and [Git HTTPS Credential Helper](git-credential-tutorial.md) -- Registry and Git integration
