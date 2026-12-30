# CEL Expressions Tutorial

This lab folder contains 4 progressive CEL expression solutions from the CEL Expressions Tutorial.

## Files

- `cel-hello.yaml`: Minimal CEL string literal resolver.
- `cel-refs.yaml`: Referencing sibling resolvers via the `_` namespace.
- `cel-hyphenated.yaml`: Accessing hyphenated resolver names with `_["api-endpoint"]`.
- `cel-common-patterns.yaml`: Conditionals, maps, list filtering, string formatting, `map.merge`, optional `.?` + `.orValue()`, and `cel.bind`.

## Run and Inspect

~~~{{ .shell }}
# Goal: evaluate a minimal CEL expression resolver
{{ .bin }} run resolver -f cel-hello.yaml

# Goal: inspect auto-inferred resolver references via _.firstName and _.lastName
{{ .bin }} run resolver -f cel-refs.yaml

# Goal: verify bracket notation access for hyphenated resolver names
{{ .bin }} run resolver -f cel-hyphenated.yaml

# Goal: run real-world CEL patterns (conditionals, map.merge, optionals, cel.bind)
{{ .bin }} run resolver -f cel-common-patterns.yaml

# Goal: explore every built-in and custom CEL function interactively
{{ .bin }} get cel functions -i
{{ .bin }} get cel functions --custom -i
~~~

Takeaway: Use `_` to reference sibling resolvers (`_["name"]` for hyphens), `.?` + `.orValue()` for optional safe navigation, and `{{ .bin }} get cel functions -i` for live signature lookups.
