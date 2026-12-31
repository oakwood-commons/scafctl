---
title: "GitHub Authentication"
weight: 14
---

# GitHub Authentication

Authenticate `scafctl` with `github.com` or GitHub Enterprise Server (`github`), mint tokens for GitHub REST/GraphQL APIs, and bridge Git HTTPS and GHCR (`ghcr.io`) credentials.

## Flows Supported

| Flow (`--flow`) | Environment | Notes |
| --- | --- | --- |
| `interactive` (default) | Workstation | Device code with automatic browser open (matches `gh auth login`), or Auth Code + PKCE when `clientSecret` is configured |
| `device-code` | Headless / SSH | Prints one-time code and verification URL without opening a browser |
| `pat` | CI / Scripts | Reads `GITHUB_TOKEN` or `GH_TOKEN` from the environment |
| `github-app` | CI / Automation | Exchanges App ID, installation ID, and private key (`GITHUB_APP_ID`, `GITHUB_APP_INSTALLATION_ID`, `GITHUB_APP_PRIVATE_KEY` or `GITHUB_APP_PRIVATE_KEY_FILE`) |

---

## Interactive, Device Code & Enterprise Server

~~~shell
# Default login (device code + browser auto-open)
scafctl auth login github

# Request specific OAuth scopes
scafctl auth login github --scope repo --scope read:org

# Headless SSH login without opening a browser
scafctl auth login github --flow device-code

# Authenticate against GitHub Enterprise Server (isolated session per hostname)
scafctl auth login github --hostname github.example.com --save-alias ghe
~~~

To use standard Authorization Code + PKCE redirect instead of device code, configure `auth.handlers.github.clientSecret` (or `auth.github.clientSecret`) in your `scafctl` config and pass `--client-id <oauth-app-client-id>`.

---

## Personal Access Token & GitHub App (CI/CD)

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
export GITHUB_TOKEN="ghp_exampleTokenValue"
scafctl auth login github --flow pat

# Or authenticate as a GitHub App installation
export GITHUB_APP_ID="123456"
export GITHUB_APP_INSTALLATION_ID="789012"
export GITHUB_APP_PRIVATE_KEY_FILE="./app-private-key.pem"
scafctl auth login github --flow github-app
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
$env:GITHUB_TOKEN = "ghp_exampleTokenValue"
scafctl auth login github --flow pat

# Or authenticate as a GitHub App installation
$env:GITHUB_APP_ID = "123456"
$env:GITHUB_APP_INSTALLATION_ID = "789012"
$env:GITHUB_APP_PRIVATE_KEY_FILE = ".\app-private-key.pem"
scafctl auth login github --flow github-app
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

---

## Minting Tokens & Bridging Registry/Git Credentials

Once signed in, `scafctl auth token github` works with or without `--scope`, and `scafctl` automatically bridges `ghcr.io` and HTTPS `git` clones:

~~~shell
# Print token metadata or raw token
scafctl auth token github --raw

# Inspect a GitHub Enterprise token
scafctl auth token github --server github.example.com --raw
~~~

See [Git HTTPS Credential Helper](git-credential-tutorial.md) and [Docker Credential Helper](credential-helper-tutorial.md) for wiring `git` and `docker`/`podman`.

## See Also

- [Authentication Overview](auth-tutorial.md)
- [Git HTTPS Credential Helper](git-credential-tutorial.md)
