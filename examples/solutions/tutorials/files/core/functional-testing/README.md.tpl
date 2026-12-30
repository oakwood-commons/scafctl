# Functional Testing

This lab folder contains solutions demonstrating `{{ .bin }} test functional`, `test list`, composed test suites, `test init`, and automatic test generation with `-o test`.

## Files

- `solution.yaml`: Minimal solution with an inline functional test case (`run-basic`).
- `compose-demo/`: Solution composing resolvers and test suites across `resolvers/` and `tests/`.
- `init-demo.yaml`: Sample solution for bootstrapping tests with `{{ .bin }} test init`.
- `my-app.yaml`: Multi-action solution for generating golden snapshot tests with `-o test`.

## Run and Generate Tests

~~~{{ .shell }}
# Goal: run inline functional tests in an isolated temp sandbox
{{ .bin }} test functional -f solution.yaml

# Goal: list and execute composed test suites including built-in lint/parse checks
{{ .bin }} test list -f compose-demo/solution.yaml --include-builtins
{{ .bin }} test functional -f compose-demo/solution.yaml

# Goal: scaffold starter tests from structure or render golden -o test assertions
{{ .bin }} test init -f init-demo.yaml
{{ .bin }} render solution -f my-app.yaml -r env=prod -o test
~~~

Takeaway: `{{ .bin }} test` executes each case in an isolated sandbox and supports composed `tests/*.yaml` suites plus `test init` scaffolding.
