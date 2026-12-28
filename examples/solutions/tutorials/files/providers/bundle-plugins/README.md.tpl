# Bundle Plugins and Built-in Providers

This lab folder compares an unnecessary built-in declaration in `bundle.plugins` against a clean strict-mode `bundle.plugins` configuration.

## Files

- `builtin-in-bundle-plugins.yaml`: Declares built-in `cel` in `bundle.plugins` to demonstrate the `builtin-in-bundle-plugins` lint warning.
- `clean-bundle-plugins.yaml`: Uses built-in `cel` without declaring it and pins only the official `exec` plugin.

## Validate and Run

~~~{{ .shell }}
# Observe the builtin-in-bundle-plugins lint warning
{{ .bin }} validate -f builtin-in-bundle-plugins.yaml
{{ .bin }} validate rules builtin-in-bundle-plugins
{{ .bin }} run resolver -f builtin-in-bundle-plugins.yaml -o json

# Validate and run the clean strict-ready solution
{{ .bin }} validate --strict -f clean-bundle-plugins.yaml
{{ .bin }} run resolver -f clean-bundle-plugins.yaml -o json
~~~
