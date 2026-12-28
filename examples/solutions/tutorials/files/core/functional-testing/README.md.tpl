# Functional Testing

This lab folder contains solutions demonstrating `{{ .bin }} test functional`, `test list`, composed test suites, `test init`, and automatic test generation with `-o test`.

## Files

- `solution.yaml`: Minimal solution with an inline functional test case (`run-basic`).
- `compose-demo/`: Solution composing resolvers and test suites across `resolvers/` and `tests/`.
- `init-demo.yaml`: Sample solution for bootstrapping tests with `{{ .bin }} test init`.
- `my-app.yaml`: Multi-action solution for generating golden snapshot tests with `-o test`.

## Run and Generate Tests

~~~{{ .shell }}
{{ .bin }} test functional -f solution.yaml
{{ .bin }} test list -f compose-demo/solution.yaml --include-builtins
{{ .bin }} test functional -f compose-demo/solution.yaml
{{ .bin }} test init -f init-demo.yaml
{{ .bin }} render solution -f my-app.yaml -r env=prod -o test
~~~
