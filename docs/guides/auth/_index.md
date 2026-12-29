---
title: "Auth & Credentials"
weight: 20
bookCollapseSection: true
---

# Auth & Credentials

Guides for authenticating `scafctl` against cloud identity providers, injecting secrets and tokens into solutions, and acting as a Docker or Git credential helper.

- [Authentication Tutorial](auth-tutorial.md) -- Microsoft Entra ID, GitHub, Google Cloud, and OpenShift authentication
- [Credential Injection & Redaction Tutorial](credentials-tutorial.md) -- Inject `scrt:` secrets and `tkn:` tokens with automatic scrubbing
- [Auth Profiles Tutorial](auth-profiles-tutorial.md) -- Manage multiple named authentication profiles
- [GCP Custom OAuth Client Setup](gcp-custom-oauth-tutorial.md) -- Configure a custom OAuth client for GCP authentication
- [Docker Credential Helper Tutorial](credential-helper-tutorial.md) -- Use `scafctl` as a Docker/Podman credential helper
- [Git HTTPS Credential Helper Tutorial](git-credential-tutorial.md) -- Authenticate `git` over HTTPS with `scafctl`
- [Auth Handler Migration Guide](auth-migration-guide.md) -- Migrate from built-in auth handlers to plugin-based ones
