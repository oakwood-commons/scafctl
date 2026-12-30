# Security Hardening

This lab folder contains a hardened production `config.yaml` baseline and a strict-mode built-in-only solution for testing provider allowlists, denylists, and `--strict` execution.

## Files

- `production-config.yaml`: Production configuration snippet enforcing `requireSecureKeyring`, SSRF protections, TLS/OIDC API server settings, and sandbox defaults.
- `solution.yaml`: Strict-clean solution using only built-in providers (`parameter`, `validation`, `cel`, `message`) with inline functional tests.

## Inspect Policy and Run Under Strict Constraints

~~~{{ .shell }}
# Goal: inspect hardened API server defaults and run offline config diagnostics
{{ .bin }} --config production-config.yaml config get apiServer
{{ .bin }} --config production-config.yaml doctor --offline --category config

# Goal: validate, test, and run solution.yaml under strict built-in-only provider constraints
{{ .bin }} validate -f solution.yaml --strict
{{ .bin }} test -f solution.yaml
{{ .bin }} --allow-providers parameter,validation,cel,message --deny-providers exec run solution -f solution.yaml --strict
~~~

Takeaway: `--allow-providers`, `--deny-providers`, and `--strict` enforce least-privilege provider policies across CLI and server deployments.
