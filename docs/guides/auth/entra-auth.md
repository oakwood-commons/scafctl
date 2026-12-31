---
title: "Microsoft Entra ID Authentication"
weight: 12
---

# Microsoft Entra ID Authentication

Authenticate `scafctl` with Microsoft Entra ID (`entra`) across workstations, SSH sessions, CI pipelines, and Kubernetes workloads.

## Flows Supported

| Flow (`--flow`) | Environment | Requirements |
| --- | --- | --- |
| `interactive` (default) | Workstation / remote browser | Opens browser with Auth Code + PKCE; falls back automatically to device code when no browser/display exists |
| `device-code` | Headless / SSH | Prints short code for `microsoft.com/devicelogin` |
| `service-principal` | CI/CD automation | `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_CLIENT_SECRET` |
| `workload-identity` | AKS / Kubernetes pods | `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, and `AZURE_FEDERATED_TOKEN_FILE` (or `--federated-token`) |

---

## Interactive & Device Code Login

~~~shell
# Default interactive browser login (PKCE)
scafctl auth login entra

# Target a specific tenant or custom Entra application registration
scafctl auth login entra --tenant 08e70e8e-d05c-4449-a2c2-67bd0a9c4e79 --client-id 12345678-abcd-1234-abcd-123456789abc

# Force device-code flow over SSH
scafctl auth login entra --flow device-code

# Pre-request specific scopes during login
scafctl auth login entra --scope https://graph.microsoft.com/User.Read
~~~

By default, `entra` uses the Azure CLI public client ID. Pass `--client-id` (or configure `auth.handlers.entra.clientID` in config) to use your own app registration, and add `--callback-port <port>` if your app registration restricts localhost redirect ports.

---

## Service Principal (CI/CD)

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
export AZURE_CLIENT_ID="00000000-0000-0000-0000-000000000000"
export AZURE_TENANT_ID="11111111-1111-1111-1111-111111111111"
export AZURE_CLIENT_SECRET="your-client-secret"

scafctl auth login entra --flow service-principal
scafctl auth token entra --scope https://management.azure.com/.default --raw
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
$env:AZURE_CLIENT_ID = "00000000-0000-0000-0000-000000000000"
$env:AZURE_TENANT_ID = "11111111-1111-1111-1111-111111111111"
$env:AZURE_CLIENT_SECRET = "your-client-secret"

scafctl auth login entra --flow service-principal
scafctl auth token entra --scope https://management.azure.com/.default --raw
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

---

## Kubernetes Workload Identity (AKS)

On AKS with Workload Identity enabled, the kubelet injects `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, and `AZURE_FEDERATED_TOKEN_FILE` automatically:

~~~shell
scafctl auth login entra --flow workload-identity
~~~

For local testing against a pre-minted projected token:

~~~shell
scafctl auth login entra --flow workload-identity --federated-token "<jwt>"
~~~

---

## Scopes & Conditional Access

Unlike `github`, `entra` requires a `--scope` when minting tokens with `scafctl auth token entra`:

~~~shell
# Microsoft Graph
scafctl auth token entra --scope https://graph.microsoft.com/.default --decode

# Azure Resource Manager
scafctl auth token entra --scope https://management.azure.com/.default --raw
~~~

If an Entra Conditional Access policy raises a `ClaimsChallengeError` on token acquisition, `scafctl` detects the challenge automatically and prompts for interactive re-authentication with the requested claims.

## See Also

- [Authentication Overview](auth-tutorial.md)
- [Auth Profiles](auth-profiles-tutorial.md)
