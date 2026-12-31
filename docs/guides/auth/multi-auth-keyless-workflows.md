---
title: "Multi-Auth & Keyless Workflows"
weight: 25
---

# Multi-Auth & Keyless Workflows

This tutorial walks through combining **multiple cloud identity providers, encrypted keyring secrets, and keyless OIDC artifact signing** inside one declarative Solution -- and verifying credential wiring with `--dry-run` and `scafctl test` before authenticating to any cloud account.

## Prerequisites

- `scafctl` installed and available in your `PATH`
- Pre-cached plugins or online registry access: `--dry-run` avoids live credential acquisition, keyring lookups, and remote API calls, **not** plugin downloads. On a clean plugin cache, `scafctl` fetches the referenced `auth-handler` plugins (`github`, `gcp`, `entra`) during solution preparation (and `keyless-cosign-sign.yaml` uses the `cosign` provider plugin). Pre-populate the cache ahead of time if running disconnected:
  ~~~shell
  scafctl plugins install github gcp entra --kind auth-handler
  scafctl plugins install cosign --kind provider
  ~~~
- Optional for live execution: GitHub, GCP, or Microsoft Entra ID accounts (`--dry-run` and `scafctl test` require zero cloud accounts once plugins are cached)

## 1. Materialize the Lab Workspace

~~~shell
# Goal: materialize the operations/multi-auth lab files into ./scafctl-tutorials/
scafctl run solution scafctl-tutorials track=operations/multi-auth
cd scafctl-tutorials/operations/multi-auth
~~~

## 2. Combine 4 Auth Models in One Solution (`multi-auth-release.yaml`)

`multi-auth-release.yaml` wires four distinct credential mechanisms without shell wrappers or hardcoded tokens:

1. **Microsoft Entra ID (`tkn: {handler: entra, ...}`) via `sensitive: true` resolver:** Shapes a scoped Bearer header in `spec.resolvers` while forcing `sensitive: true` redaction.
2. **GitHub (`tkn: github`):** Injects a short-lived GitHub token directly into `verify-cloud-release`'s environment map.
3. **Google Cloud Platform (`tkn: {handler: gcp, profile: prod, ...}`):** Requests a named `prod` profile token with `https://www.googleapis.com/auth/cloud-platform` scope and `minValidFor: 5m` automatic refresh threshold (supporting Workload Identity Federation, service principals, or interactive OAuth).
4. **Encrypted Keyring Secret (`scrt: webhook-hmac-secret`):** Reads a secret from `scafctl`'s AES-256-GCM keyring store directly into `notify-webhook`'s `X-Webhook-Secret` header, while `acceptableStatusCodes: ["2xx"]` ensures rejected notifications (4xx/5xx) fail the workflow.

<!-- tutorial-file: operations/multi-auth/multi-auth-release.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: multi-auth-release
  version: 1.0.0
  displayName: Multi-Auth Release Pipeline
  description: Combine GitHub, GCP Workload Identity, Microsoft Entra ID, and scrt keyring secrets in one verifiable workflow.

spec:
  resolvers:
    artifact_ref:
      description: Release artifact reference to verify and announce
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: artifact
              default: ghcr.io/my-org/app:v1.4.0

    entra_auth_header:
      description: Bearer authorization header shaped from an Entra ID token
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value:
                tkn:
                  handler: entra
                  scope: https://graph.microsoft.com/.default
      transform:
        with:
          - provider: cel
            inputs:
              expression: '"Bearer " + __self'

  workflow:
    actions:
      verify-cloud-release:
        description: Run release verification with scoped GitHub and GCP tokens
        provider: exec
        inputs:
          command: echo
          args:
            - expr: "'Verifying release artifact ' + _.artifact_ref"
          env:
            GH_TOKEN:
              tkn: github
            GCP_ACCESS_TOKEN:
              tkn:
                handler: gcp
                profile: prod
                scope: https://www.googleapis.com/auth/cloud-platform
                minValidFor: 5m

      notify-webhook:
        description: Post release status using an Entra token and keyring HMAC secret
        dependsOn:
          - verify-cloud-release
        provider: http
        inputs:
          url: https://api.example.com/v1/releases
          method: POST
          acceptableStatusCodes: ["2xx"]
          headers:
            Authorization:
              rslvr: entra_auth_header
            X-Webhook-Secret:
              scrt: webhook-hmac-secret
          body:
            expr: '{"artifact": _.artifact_ref, "status": "verified"}'

  testing:
    config:
      skipBuiltins:
        - resolve-defaults
    cases:
      validate-strict:
        description: Multi-auth solution passes strict static validation offline
        command: [validate]
        args: ["--strict"]
        assertions:
          - expression: "__exitCode == 0"

      offline-dryrun-json:
        description: Dry-run emits symbolic tkn and scrt placeholders without live credentials
        command: [run, solution]
        args: ["--dry-run", "-o", "json"]
        assertions:
          - expression: "__exitCode == 0"
          - contains: "tkn:github"
          - contains: "tkn:gcp"
          - contains: "scrt:webhook-hmac-secret"
          - notContains: "Bearer"

      offline-dryrun-verbose:
        description: Verbose dry-run emits deferred credential placeholders and keeps sensitive resolver inputs redacted
        command: [run, solution]
        args: ["--dry-run", "--verbose"]
        assertions:
          - expression: "__exitCode == 0"
          - contains: "tkn:gcp, tkn:github"
          - contains: "scrt:webhook-hmac-secret"
          - notContains: "Bearer"
```
<!-- /tutorial-file -->

## 3. Verify and Preview Offline (`--dry-run` & `scafctl test`)

Validate the schema, credential reference rules (`invalid-credential-ref`, `sensitive-resolver-required`), and dependency graph without touching keyrings or cloud endpoints:

~~~shell
# Goal: validate credential ValueRefs and workflow structure offline
scafctl validate --strict -f multi-auth-release.yaml
~~~

Preview the planned execution graph with `--dry-run` (using cached auth-handler plugins, without acquiring live credentials). Late-bound action `tkn:` and `scrt:` references are deferred and displayed as symbolic placeholders, while `entra_auth_header` (`sensitive: true`) is automatically redacted:

~~~shell
# Goal: preview multi-auth WhatIf plans without acquiring live credentials
scafctl run solution -f multi-auth-release.yaml --dry-run
~~~

```output
Phase 1
───────
  [run] verify-cloud-release: Would execute via auto shell: echo 'Verifying
    release artifact ghcr.io/my-org/app:v1.4.0'
    deferred: env = tkn:gcp, tkn:github

Phase 2
───────
  [run] notify-webhook: Would send POST request to
    https://api.example.com/v1/releases
    dependsOn: verify-cloud-release
    deferred: headers = scrt:webhook-hmac-secret

Dry run: multi-auth-release (v1.0.0) -- 2 action(s) across 2 phase(s)
```

Inspect structured JSON dry-run output or run the built-in functional test suite:

~~~shell
# Goal: inspect machine-readable deferredInputs placeholders in JSON
scafctl run solution -f multi-auth-release.yaml --dry-run -o json
~~~

~~~shell
# Goal: execute the functional test suite in an isolated sandbox
scafctl test -f multi-auth-release.yaml
~~~

```output
[ok] multi-auth-release :: builtin:lint (67ms)
[ok] multi-auth-release :: builtin:parse (0ms)
[ok] multi-auth-release :: offline-dryrun-json (62ms)
[ok] multi-auth-release :: offline-dryrun-verbose (61ms)
[ok] multi-auth-release :: validate-strict (66ms)

5 passed, 0 failed, 0 errors, 0 skipped (260ms)
```

## 4. Keyless OIDC Signing with `cosign` (`keyless-cosign-sign.yaml`)

Combine `tkn: github` with the official `cosign` plugin provider (`keyless: true`) to sign OCI artifacts by digest via Sigstore Fulcio and Rekor with zero long-lived signing keys. Public Fulcio (`https://fulcio.sigstore.dev`) requires an ambient Sigstore-audience OIDC token (such as GitHub Actions with `permissions: id-token: write` or `SIGSTORE_ID_TOKEN`) rather than a host-broker Entra API access token. If you run a private Fulcio instance configured to trust your Entra tenant and audience, add `oidc_handler: entra` alongside your private `fulcio_url`.

<!-- tutorial-file: operations/multi-auth/keyless-cosign-sign.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: keyless-cosign-sign
  version: 1.0.0
  displayName: Keyless OIDC Cosign Signing
  description: Inspect an OCI artifact digest with GitHub credentials and sign it using ambient OIDC keyless Cosign.

spec:
  resolvers:
    artifact_digest:
      description: Immutable OCI artifact digest produced by the build stage
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: digest
              default: ghcr.io/my-org/app@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef

  workflow:
    actions:
      inspect-manifest:
        description: Inspect remote OCI manifest using GitHub token authentication
        provider: exec
        inputs:
          command: echo
          args:
            - expr: "'Inspecting ' + _.artifact_digest"
          env:
            GH_TOKEN:
              tkn: github

      sign-artifact:
        description: Sign the digest using keyless OIDC via an ambient Sigstore or GitHub Actions token and Fulcio
        dependsOn:
          - inspect-manifest
        provider: cosign
        inputs:
          operation: sign
          ref:
            rslvr: artifact_digest
          keyless: true
          fulcio_url: https://fulcio.sigstore.dev
          rekor_url: https://rekor.sigstore.dev
          referrers_mode: oci-1-1
          annotations:
            workflow: multi-auth-release
```
<!-- /tutorial-file -->

Validate the signing solution locally:

~~~shell
# Goal: validate keyless-cosign-sign.yaml schema and inputs
scafctl validate -f keyless-cosign-sign.yaml
~~~

## 5. Configure Target Endpoint and Run Live

`multi-auth-release.yaml` uses placeholder targets (`https://api.example.com/v1/releases` and a Microsoft Graph default scope `https://graph.microsoft.com/.default`) for dry-run verification. Before running live:

1. Replace `notify-webhook`'s `inputs.url` in `multi-auth-release.yaml` with your real webhook endpoint.
2. Update `entra_auth_header`'s `scope` in `multi-auth-release.yaml` from `https://graph.microsoft.com/.default` to the Entra resource scope expected by your webhook (for example `api://<webhook-app-id>/.default`).
3. Log in to each handler (interactively locally, or via workload identity / service principal in CI) using that matching Entra scope, and store the keyring secret:

~~~shell
# Goal: authenticate GitHub, GCP (prod profile), and Entra handlers with the webhook's scope
scafctl auth login github
scafctl auth login gcp --profile prod --scope https://www.googleapis.com/auth/cloud-platform
scafctl auth login entra --scope api://<webhook-app-id>/.default
~~~

~~~shell
# Goal: store the HMAC secret securely via interactive masked prompt
scafctl secrets set webhook-hmac-secret -i
~~~

~~~shell
# Goal: execute the live multi-auth workflow (sensitive values stay scrubbed from output)
scafctl run solution -f multi-auth-release.yaml
~~~

## Related Guides

- [Authentication Tutorial](auth-tutorial.md) -- Interactive, device code, service principal, and workload identity flows per handler
- [Credential Injection & Redaction Tutorial](credentials-tutorial.md) -- Full `scrt:` and `tkn:` ValueRef reference and redaction guarantees
- [Auth Profiles Tutorial](auth-profiles-tutorial.md) -- Managing multiple named profiles per auth handler
- [Authoring & Publishing Catalog Solutions](../packaging/publishing-solutions-tutorial.md) -- Packaging and signing OCI bundles
