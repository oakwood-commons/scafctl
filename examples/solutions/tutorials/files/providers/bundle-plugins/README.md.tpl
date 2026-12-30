# Bundle Plugins and Built-in Providers

This lab folder compares an unnecessary built-in declaration in `bundle.plugins` against a clean strict-mode `bundle.plugins` configuration.

## Files

- `builtin-in-bundle-plugins.yaml`: Declares built-in `cel` in `bundle.plugins` to demonstrate the `builtin-in-bundle-plugins` lint warning.
- `clean-bundle-plugins.yaml`: Uses built-in `cel` without declaring it and pins only the official `exec` plugin.

## Validate and Run

~~~{{ .shell }}
# Goal: Compare a redundant built-in plugin entry in `bundle.plugins` against a clean `--strict` solution.
{{ .bin }} validate -f builtin-in-bundle-plugins.yaml
{{ .bin }} validate rules builtin-in-bundle-plugins
{{ .bin }} run resolver -f builtin-in-bundle-plugins.yaml -o json

# Goal: Confirm the clean solution passes `--strict` validation with only external plugins declared.
{{ .bin }} validate --strict -f clean-bundle-plugins.yaml
{{ .bin }} run resolver -f clean-bundle-plugins.yaml -o json
~~~

Takeaway: Reserve `bundle.plugins` for external plugin providers; built-in providers such as `cel` are always embedded.
