# Message Provider

This lab folder contains runnable examples for styled terminal messaging, labels, Go templates, CEL expressions, stderr routing, newline control, and multi-step action workflows.

## Files

- `message-basics.yaml`: Display a basic `info` message.
- `message-types.yaml`: Sequential `success`, `warning`, `error`, `info`, `debug`, and `plain` messages.
- `message-style.yaml`: Custom colors, bold text, and icon overrides.
- `message-labels.yaml`: Contextual `[label]` prefixes.
- `message-template.yaml`: Dynamic interpolation with `tmpl:`.
- `message-cel.yaml`: Dynamic message formatting with `expr:`.
- `message-stderr.yaml`: Routing error output to `stderr`.
- `message-newline.yaml`: Inline continuation using `newline: false`.
- `workflow-messages.yaml`: Complete workflow solution with parameters and chained message actions.

## Run the Labs

~~~{{ .shell }}
# Goal: Exercise `message` severity styles, templates, CEL formatting, stderr routing, and chained workflow actions.
{{ .bin }} run resolver -f message-basics.yaml
{{ .bin }} run resolver -f message-basics.yaml --quiet
{{ .bin }} run provider message --input message="Hello from the message provider!" --input type=info --dry-run -o json
{{ .bin }} run resolver -f message-types.yaml
{{ .bin }} run resolver -f message-style.yaml
{{ .bin }} run resolver -f message-labels.yaml
{{ .bin }} run resolver -f message-template.yaml
{{ .bin }} run resolver -f message-cel.yaml
{{ .bin }} run resolver -f message-stderr.yaml
{{ .bin }} run resolver -f message-newline.yaml
{{ .bin }} run solution -f workflow-messages.yaml --dry-run -o json
{{ .bin }} run solution -f workflow-messages.yaml -r environment=production
~~~

Takeaway: Use `message` for intentional user-facing status lines that respect `--quiet` while cleanly separating stdout and stderr.
