---
title: "Auth & Credentials"
weight: 20
bookCollapseSection: true
---

# Auth & Credentials

Guides for authenticating `scafctl` against cloud identity providers, injecting secrets and tokens into solutions, and acting as a Docker or Git credential helper.

- [Authentication](auth-tutorial.md) -- Overview, status checks, token minting, `kube` wiring, and solution auth injection
- [Microsoft Entra ID Authentication](entra-auth.md) -- Interactive PKCE, device code, service principal, and AKS workload identity
- [GitHub Authentication](github-auth.md) -- Device code, PAT, GitHub App, and GitHub Enterprise Server
- [Google Cloud Authentication](gcp-auth.md) -- Browser OAuth, WIF, service account impersonation, and gcloud ADC
- [OpenShift & Custom OAuth2 Authentication](openshift-and-oauth2-auth.md) -- OpenShift cluster auth, `scafctl kube`, and declarative `auth.customOAuth2`
- [Credential Injection & Redaction](credentials-tutorial.md) -- Inject `scrt:` secrets and `tkn:` tokens with automatic scrubbing
- [Auth Profiles](auth-profiles-tutorial.md) -- Manage multiple named authentication profiles
- [GCP Custom OAuth Client Setup](gcp-custom-oauth-tutorial.md) -- Configure a custom OAuth client for GCP authentication
- [Docker Credential Helper](credential-helper-tutorial.md) -- Use `scafctl` as a Docker/Podman credential helper
- [Git HTTPS Credential Helper](git-credential-tutorial.md) -- Authenticate `git` over HTTPS with `scafctl`
- [Auth Handler Migration Guide](auth-migration-guide.md) -- Plugin-based authentication architecture and config migration
