# Go Templates Tutorial

This lab folder contains 7 progressive Go template solutions, file templates, and `render-tree` fixtures.

## Files

- `template-basics.yaml`: Interpolation, `if`/`else` conditionals, and whitespace trimming.
- `template-collections.yaml`: `range` over lists and maps combined with `where` and `selectField`.
- `template-options.yaml`: Extra `data` injection, custom delimiters (`<%` / `%>`), and `missingKey: "error"`.
- `template-from-file.yaml` + `templates/config.yaml.tmpl`: Reading a template file and writing `./output/config.yaml`.
- `template-foreach.yaml`: Generating per-service files under `./output/services/` with `forEach`.
- `render-tree-demo.yaml` + `render-tree/`: Batch directory rendering with `render-tree` and `write-tree`.
- `author-functions-demo.yaml`: Author-defined `spec.functions` alongside custom `slugify`, `toHcl`, and `toYaml` helpers.

## Run and Inspect

~~~{{ .shell }}
# Goal: render conditionals and trimmed whitespace with default -o auto output
{{ .bin }} run resolver -f template-basics.yaml -r env=production

# Goal: iterate over lists and maps with where and selectField
{{ .bin }} run resolver rendered_summary -f template-collections.yaml -o yaml

# Goal: inspect custom delimiters, extra data, and strict missingKey behavior
{{ .bin }} run resolver -f template-options.yaml

# Goal: render a template loaded from disk and write ./output/config.yaml
{{ .bin }} run solution -f template-from-file.yaml

# Goal: generate one output file per item with action forEach
{{ .bin }} run solution -f template-foreach.yaml

# Goal: batch-render a directory tree of templates with render-tree and write-tree
{{ .bin }} run solution -f render-tree-demo.yaml

# Goal: evaluate author-defined spec.functions, slugify, toHcl, and toYaml
{{ .bin }} run resolver -f author-functions-demo.yaml
~~~

Takeaway: Use `go-template` resolvers for single-string or `render-tree` batch rendering, and pass `{{ .bin }} get template functions -i` to browse all custom and Sprig v3 helpers.

## Discover Template Functions Interactively

~~~{{ .shell }}
# Goal: browse all Go template functions (Sprig + custom) in the interactive TUI
{{ .bin }} get template functions -i

# Goal: filter to custom scafctl helpers (toHcl, toYaml, slugify, where, cel)
{{ .bin }} get template functions --custom -i
~~~

Takeaway: Live CLI discovery keeps every Sprig and custom helper signature one command away.
