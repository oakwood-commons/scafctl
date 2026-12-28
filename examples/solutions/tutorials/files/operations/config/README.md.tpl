# Configuration Management

This lab folder contains sample `{{ .bin }}` configuration files for validating, inspecting, and configuring API server token delegation.

## Files

- `minimal-config.yaml`: Minimal user configuration with a local filesystem catalog.
- `server-delegation-config.yaml`: Server-mode Entra auth handler, token pass-through, and `__request` metadata settings.

## Validate and Inspect Configs

~~~{{ .shell }}
{{ .bin }} config validate minimal-config.yaml
{{ .bin }} config validate server-delegation-config.yaml

{{ .bin }} config view --config minimal-config.yaml
{{ .bin }} config get settings.defaultCatalog --config minimal-config.yaml
{{ .bin }} config view --show-origin --config minimal-config.yaml
~~~

## Preview Defaults, Schema, and Paths

~~~{{ .shell }}
{{ .bin }} config init --full --dry-run
{{ .bin }} config schema
{{ .bin }} config paths
~~~
