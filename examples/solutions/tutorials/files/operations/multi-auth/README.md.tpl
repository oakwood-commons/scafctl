# Multi-Auth & Keyless Workflows

This lab folder demonstrates combining multiple cloud identity providers (`github`, `gcp`, `entra`), OS-keyring `scrt:` secrets, and keyless OIDC `cosign` signing in portable, offline-verifiable Solutions.

## Files

- `multi-auth-release.yaml`: Multi-handler Solution combining `github`, `gcp` (`profile: prod`), `entra` (shaped via a `sensitive: true` resolver), and `scrt: webhook-hmac-secret`.
- `keyless-cosign-sign.yaml`: Companion workflow pairing `tkn: github` with daemonless keyless OIDC signing via `provider: cosign`.

## Dry-Run Preview & Validation

`--dry-run` avoids live credential acquisition, keyring access, and target API calls once plugins are cached. On a clean plugin cache, `scafctl` fetches the referenced `auth-handler` plugins (`github`, `gcp`, `entra`) during solution preparation (requiring registry access unless pre-installed with `{{ .bin }} plugins install github gcp entra --kind auth-handler`).

~~~{{ .shell }}
# Goal: validate both multi-auth solutions
{{ .bin }} validate --strict -f multi-auth-release.yaml
{{ .bin }} validate -f keyless-cosign-sign.yaml

# Goal: preview tkn and scrt placeholders without acquiring live credentials or touching keyrings
{{ .bin }} run solution -f multi-auth-release.yaml --dry-run
{{ .bin }} run solution -f multi-auth-release.yaml --dry-run -o json
{{ .bin }} run solution -f multi-auth-release.yaml --dry-run --verbose

# Goal: run functional tests verifying dry-run placeholder safety
{{ .bin }} test -f multi-auth-release.yaml
~~~

Takeaway: `--dry-run` emits deterministic `tkn:` and `scrt:` placeholders without acquiring live credentials while keeping credential-backed resolvers redacted (`<redacted:tkn:...>`).

## Live Authentication Setup

`multi-auth-release.yaml` uses the placeholder endpoint `https://api.example.com/v1/releases` and `https://graph.microsoft.com/.default` scope for dry-run previews. Before running live, replace `notify-webhook`'s `url` with your real webhook endpoint, update `entra_auth_header`'s `scope` in `multi-auth-release.yaml` to match your webhook's Entra scope (for example `api://<webhook-app-id>/.default`), and authenticate with that matching scope:

~~~{{ .shell }}
# Goal: authenticate each handler with the webhook's matching Entra scope and store the HMAC secret
{{ .bin }} auth login github
{{ .bin }} auth login gcp --profile prod --scope https://www.googleapis.com/auth/cloud-platform
{{ .bin }} auth login entra --scope api://<webhook-app-id>/.default
{{ .bin }} secrets set webhook-hmac-secret -i
{{ .bin }} run solution -f multi-auth-release.yaml
~~~

Takeaway: One Solution can draw scoped tokens from multiple handlers and encrypted secrets without custom credential glue.

For `keyless-cosign-sign.yaml`, public Fulcio (`https://fulcio.sigstore.dev`) requires an ambient Sigstore-audience OIDC token (such as GitHub Actions `id-token: write` or `SIGSTORE_ID_TOKEN`). To sign with an Entra token instead, configure `oidc_handler: entra` alongside a private `fulcio_url` that accepts your Entra issuer and token audience.
