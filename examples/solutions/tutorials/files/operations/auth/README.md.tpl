# Authentication

This lab folder contains authenticated HTTP resolver examples and a standalone custom OAuth2 handler definition.

## Files

- `graph-example.yaml`: Microsoft Graph resolver using `authProvider: entra`.
- `github-repos.yaml`: GitHub API resolver using `authProvider: github`.
- `custom-oauth2-handler.yaml`: Single `CustomOAuth2Config` definition for `{{ .bin }} auth oauth2 add --from-file`.

## Inspect Auth Handlers and Diagnostics

~~~{{ .shell }}
{{ .bin }} get auth-handlers
{{ .bin }} auth status
{{ .bin }} auth diagnose
~~~

## Validate and Run Authenticated HTTP Solutions

~~~{{ .shell }}
{{ .bin }} validate -f graph-example.yaml
{{ .bin }} validate -f github-repos.yaml

# Run after authenticating with the corresponding handler
{{ .bin }} run resolver -f graph-example.yaml -o json
{{ .bin }} run resolver -f github-repos.yaml -o json
~~~

## Register a Custom OAuth2 Handler

~~~{{ .shell }}
{{ .bin }} auth oauth2 add --from-file custom-oauth2-handler.yaml
{{ .bin }} auth oauth2 list
{{ .bin }} auth oauth2 remove custom-ar
~~~
