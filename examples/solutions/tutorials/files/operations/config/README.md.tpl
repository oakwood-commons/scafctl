# Configuration Management

This lab folder contains sample `{{ .bin }}` configuration files for validating, inspecting, and configuring API server token delegation.

## Files

- `minimal-config.yaml`: Minimal user configuration with a local filesystem catalog.
- `server-delegation-config.yaml`: Server-mode Entra auth handler, token pass-through, and `__request` metadata settings.

## Validate and Inspect Configs

~~~{{ .shell }}
# Goal: Validate minimal and server-delegation configs and trace where each setting originates.
{{ .bin }} config validate minimal-config.yaml
{{ .bin }} config validate server-delegation-config.yaml

{{ .bin }} config view --config minimal-config.yaml
{{ .bin }} config get settings.defaultCatalog --config minimal-config.yaml
{{ .bin }} config view --show-origin --config minimal-config.yaml
~~~

Takeaway: `--show-origin` reveals whether every effective setting came from defaults, config files, or environment overrides.

## Preview Defaults, Schema, and Paths

~~~{{ .shell }}
# Goal: Inspect the full default template, JSON Schema, and OS-specific config file search paths.
{{ .bin }} config init --full --dry-run
{{ .bin }} config schema
{{ .bin }} config paths
~~~

Takeaway: Use `config init --full --dry-run` and `config schema` to discover valid keys without guessing.
