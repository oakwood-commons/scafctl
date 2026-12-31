---
title: "OpenShift & Custom OAuth2 Authentication"
weight: 18
---

# OpenShift & Custom OAuth2 Authentication

Authenticate `scafctl` to OpenShift clusters (`openshift`), wire `kubectl`/`oc` via `scafctl kube`, register zero-code custom OAuth2/OIDC endpoints (`auth.customOAuth2`), or load organization-specific plugin auth handlers.

## 1. OpenShift Clusters (`openshift`)

The `openshift` official plugin handler is **host-aware**: every cluster API server URL maintains its own isolated token cache entry and optional short hostname alias.

~~~shell
# Sign in to an OpenShift API server and save a short alias
scafctl auth login openshift --hostname https://api.prod.example.com:6443 --save-alias prod

# Re-authenticate later using the alias
scafctl auth login openshift --hostname prod

# Inspect per-cluster status or mint a cluster-scoped token
scafctl auth status openshift
scafctl auth token openshift --server https://api.prod.example.com:6443 --raw
~~~

### Wiring `oc` / `kubectl` with `scafctl kube`

Use `scafctl kube login` to write a `kubeconfig` user entry whose `exec` block runs `scafctl auth token openshift --exec-credential`:

~~~shell
scafctl kube login --handler openshift --server https://api.prod.example.com:6443 --save-alias prod --current --verify
~~~

Subsequent `oc` and `kubectl` commands automatically obtain fresh cluster tokens on demand without calling `oc login`.

---

## 2. Declarative Custom OAuth2 (`auth.customOAuth2`)

Register any standards-compliant OAuth2 / OIDC server via config or CLI without writing a Go plugin. Supported flows include Authorization Code + PKCE, Client Credentials, Device Code, Workload Identity token exchange, and static Bearer tokens.

### Managing Handlers with `scafctl auth oauth2`

~~~shell
# Add an interactive PKCE custom OAuth2 handler
scafctl auth oauth2 add internal-idp --display-name "Internal IDP" --authorize-url https://idp.example.com/oauth/authorize --token-url https://idp.example.com/oauth/token --client-id my-cli --scopes openid,profile

# List registered custom OAuth2 handlers and test login
scafctl auth oauth2 list
scafctl auth login internal-idp
~~~

Or launch the interactive form to configure a custom OAuth2 handler step by step:

~~~shell
scafctl auth oauth2 add -i
~~~

### Declarative Handler File (`--from-file`)

For GitOps or repeatable setup, store a standalone handler definition in a YAML file and import it via `scafctl auth oauth2 add --from-file custom-oauth2-handler.yaml` (or nest the same fields under `auth.customOAuth2:` in `config.yaml`):

<!-- tutorial-file: operations/auth/custom-oauth2-handler.yaml -->
~~~yaml
# Standalone custom OAuth2 handler definition for:
#   scafctl auth oauth2 add --from-file custom-oauth2-handler.yaml
#
# Unlike config.yaml, a --from-file definition is a single CustomOAuth2Config
# object (no outer 'auth.customOAuth2' wrapper).

name: custom-ar
displayName: "Custom Artifact Registry"
tokenURL: "https://idp.example.com/oauth2/token"
clientID: "ar-client"
clientSecret: "secret://ar-client-secret"
defaultFlow: client_credentials
scopes:
  - "registry:catalog:*"
registry: "us-docker.pkg.dev"
registryUsername: "oauth2accesstoken"
verifyURL: "https://idp.example.com/oauth2/userinfo"
identityFields:
  username: "preferred_username"
  email: "email"
  name: "name"
tokenExchange:
  url: "https://us-docker.pkg.dev/v2/token?service=us-docker.pkg.dev"
  method: GET
  tokenJSONPath: "token"
~~~
<!-- /tutorial-file -->

For zero-ceremony CI/CD automation, combine `defaultFlow: client_credentials` (with `${ENV_VAR}` references or encrypted secrets) or `defaultFlow: workload_identity` so solutions work identically locally and in pipelines.

---

## 3. Custom Auth Handler Plugins

For custom token protocols beyond standard OAuth2/OIDC, pin a catalog artifact under `auth.handlers.<name>.plugin` using `ref` and `version`:

~~~yaml
auth:
  handlers:
    acme-sso:
      plugin:
        ref: "scafctl-auth-acme"
        version: "^1.0.0"
~~~

See [Auth Handler Development](../extending/auth-handler-development.md) to build and package your own handler plugin.

## See Also

- [Authentication Overview](auth-tutorial.md)
- [Auth Handler Development](../extending/auth-handler-development.md)
