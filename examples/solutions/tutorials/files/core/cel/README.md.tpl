# CEL Expressions Tutorial

This lab folder contains runnable CEL expression solutions from the CEL Expressions Tutorial.

## Files

- `cel-hello.yaml`: Minimal CEL string literal resolver.
- `cel-refs.yaml`: Referencing sibling resolvers via the `_` namespace.
- `cel-hyphenated.yaml`: Accessing hyphenated resolver names with `_["api-endpoint"]`.
- `cel-basics.yaml`: Literals, resolver references, operators, string ops, and list ops.
- `cel-builtins.yaml`: Standard library math, base64, sets, optionals, and `cel.bind`.
- `cel-common-patterns.yaml`: Conditionals, maps, filtering, interpolation, and merging.
- `cel-extensions.yaml`: Custom scafctl CEL extension functions.
- `cel-transforms.yaml`: Multi-step filtering, projection, aggregation, and serialization.

## Run and Inspect

~~~{{ .shell }}
{{ .bin }} run resolver -f cel-hello.yaml -o json
{{ .bin }} run resolver -f cel-refs.yaml -o json
{{ .bin }} run resolver -f cel-hyphenated.yaml -o json
{{ .bin }} run resolver -f cel-basics.yaml -o json
{{ .bin }} run resolver -f cel-builtins.yaml -o json
{{ .bin }} run resolver -f cel-common-patterns.yaml -o json
{{ .bin }} run resolver -f cel-extensions.yaml -o json
{{ .bin }} run resolver -f cel-transforms.yaml -o json
{{ .bin }} get cel functions -i
{{ .bin }} get cel functions --custom -i
~~~
