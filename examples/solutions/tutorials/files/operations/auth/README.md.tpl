# Authentication

This lab folder starts with a 100% offline-runnable verification and token-preview walkthrough (no cloud accounts required), followed by live authenticated HTTP resolver examples.

## Files

- `dryrun-token.yaml`: Safe offline `--dry-run` preview of `tkn:` ValueRef placeholders before signing in.
- `custom-oauth2-handler.yaml`: Single `CustomOAuth2Config` definition for `{{ .bin }} auth oauth2 add --from-file`.
- `graph-example.yaml`: Live Microsoft Graph resolver using `authProvider: entra`.
- `github-repos.yaml`: Live GitHub API resolver using `authProvider: github`.

## Part 1: Offline Walkthrough (No Cloud Credentials Required)

Every command in this section runs locally and exits `0` without cloud accounts or prior `auth login`:

### 1. Inspect Handlers, Status, and Local Diagnostics

~~~{{ .shell }}
# Goal: Inspect registered auth handlers, token status, and local environment diagnostics offline.
{{ .bin }} get auth-handlers
{{ .bin }} auth status
{{ .bin }} auth status -o json
{{ .bin }} auth diagnose
~~~

Takeaway: `auth status` and `auth diagnose` verify credential stores and handler health before any live login.

### 2. Register, Inspect, and Remove a Custom OAuth2 Handler

~~~{{ .shell }}
# Goal: Register a custom OAuth2 handler from YAML, confirm it appears in status, then remove it cleanly.
{{ .bin }} auth oauth2 add --from-file custom-oauth2-handler.yaml
{{ .bin }} auth oauth2 list
{{ .bin }} auth status
{{ .bin }} auth oauth2 remove custom-ar
~~~

Takeaway: Custom OAuth2 providers integrate identically to built-in handlers without touching solution code.

### 3. Validate Solutions and Preview `tkn:` Placeholders Offline

~~~{{ .shell }}
# Goal: Validate auth solutions and inspect dry-run `tkn:` placeholders locally with zero cloud calls.
{{ .bin }} validate -f dryrun-token.yaml
{{ .bin }} validate -f graph-example.yaml
{{ .bin }} validate -f github-repos.yaml
{{ .bin }} run solution -f dryrun-token.yaml --dry-run
{{ .bin }} run solution -f dryrun-token.yaml --dry-run -o json
{{ .bin }} test -f dryrun-token.yaml
~~~

Takeaway: `--dry-run` substitutes deterministic `tkn:` placeholders so token wiring can be validated and tested offline.

## Part 2: Live Cloud OAuth Walkthrough (Requires `{{ .bin }} auth login`)

Sign in with the corresponding official handler before running the live API resolvers:

~~~{{ .shell }}
# Goal: Authenticate with Microsoft Entra ID and query Microsoft Graph via `authProvider: entra`.
{{ .bin }} auth login entra --scope https://graph.microsoft.com/.default
{{ .bin }} run resolver -f graph-example.yaml -o json

# Goal: Authenticate with GitHub and list repositories via `authProvider: github`.
{{ .bin }} auth login github
{{ .bin }} run resolver -f github-repos.yaml -o json
~~~

Takeaway: Once authenticated, resolvers receive scoped bearer tokens automatically from the declared `authProvider`.
