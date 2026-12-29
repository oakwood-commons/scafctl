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
{{ .bin }} get auth-handlers
{{ .bin }} auth status
{{ .bin }} auth status -o json
{{ .bin }} auth diagnose
~~~

### 2. Register, Inspect, and Remove a Custom OAuth2 Handler

~~~{{ .shell }}
{{ .bin }} auth oauth2 add --from-file custom-oauth2-handler.yaml
{{ .bin }} auth oauth2 list
{{ .bin }} auth status
{{ .bin }} auth oauth2 remove custom-ar
~~~

### 3. Validate Solutions and Preview `tkn:` Placeholders Offline

~~~{{ .shell }}
{{ .bin }} validate -f dryrun-token.yaml
{{ .bin }} validate -f graph-example.yaml
{{ .bin }} validate -f github-repos.yaml
{{ .bin }} run solution -f dryrun-token.yaml --dry-run
{{ .bin }} run solution -f dryrun-token.yaml --dry-run -o json
{{ .bin }} test -f dryrun-token.yaml
~~~

## Part 2: Live Cloud OAuth Walkthrough (Requires `{{ .bin }} auth login`)

Sign in with the corresponding official handler before running the live API resolvers:

~~~{{ .shell }}
# Microsoft Entra ID -> Microsoft Graph
{{ .bin }} auth login entra --scope https://graph.microsoft.com/.default
{{ .bin }} run resolver -f graph-example.yaml -o json

# GitHub -> Authenticated user repositories
{{ .bin }} auth login github
{{ .bin }} run resolver -f github-repos.yaml -o json
~~~
