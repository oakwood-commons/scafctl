---
title: "Google Cloud Authentication"
weight: 16
---

# Google Cloud Authentication

Authenticate `scafctl` with Google Cloud Platform (`gcp`) across workstations, GCE/GKE/Cloud Run workloads, Workload Identity Federation (WIF), service account keys, and service account impersonation.

## Flows Supported

| Flow (`--flow`) | Environment | Requirements |
| --- | --- | --- |
| `interactive` (default) | Workstation | Opens browser OAuth with PKCE (uses built-in or custom OAuth client) |
| `device-code` | Headless / SSH | Out-of-band device code flow when browser redirect cannot be used |
| `service-principal` | CI / Service Account | `GOOGLE_APPLICATION_CREDENTIALS` pointing to JSON key file |
| `workload-identity` | External WIF | `GOOGLE_EXTERNAL_ACCOUNT` external-account JSON or OIDC token source |
| `metadata` | GCE / GKE / Cloud Run | Automatic GCE metadata server lookup (`169.254.169.254`) |
| `gcloud-adc` | Existing CLI setup | Reuses `$XDG_CONFIG_HOME/gcloud/application_default_credentials.json` |

---

## Interactive, Device Code & Impersonation

~~~shell
# Interactive browser login
scafctl auth login gcp

# Headless SSH login
scafctl auth login gcp --flow device-code

# Request specific Google OAuth scopes
scafctl auth login gcp --scope https://www.googleapis.com/auth/cloud-platform

# Impersonate a Google service account
scafctl auth login gcp --impersonate-service-account deployer@my-project.iam.gserviceaccount.com
~~~

If your organization requires an internal or restricted OAuth client ID instead of the default client, see [GCP Custom OAuth Client Setup](gcp-custom-oauth-tutorial.md).

---

## Service Account, WIF & Metadata (CI/CD)

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
# Service account JSON key
export GOOGLE_APPLICATION_CREDENTIALS="./sa-key.json"
scafctl auth login gcp --flow service-principal

# Workload Identity Federation
export GOOGLE_EXTERNAL_ACCOUNT="./wif-config.json"
scafctl auth login gcp --flow workload-identity
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# Service account JSON key
$env:GOOGLE_APPLICATION_CREDENTIALS = ".\sa-key.json"
scafctl auth login gcp --flow service-principal

# Workload Identity Federation
$env:GOOGLE_EXTERNAL_ACCOUNT = ".\wif-config.json"
scafctl auth login gcp --flow workload-identity
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

On GCE, GKE, or Cloud Run, authenticate directly from the metadata server or reuse an existing `gcloud` ADC session:

~~~shell
scafctl auth login gcp --flow metadata
scafctl auth login gcp --flow gcloud-adc
~~~

Mint an access token for Google Cloud APIs or Artifact Registry:

~~~shell
scafctl auth token gcp --scope https://www.googleapis.com/auth/cloud-platform --raw
~~~

## See Also

- [Authentication Overview](auth-tutorial.md)
- [GCP Custom OAuth Client Setup](gcp-custom-oauth-tutorial.md)
