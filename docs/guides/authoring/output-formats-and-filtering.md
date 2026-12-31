---
title: "CLI Output Formats & Filtering"
weight: 25
---

# CLI Output Formats & Filtering

Every data-returning `scafctl` command shares one output pipeline powered by `kvx`. By default (`-o auto`), `scafctl` picks the clearest human-readable view for the shape of the returned data -- switching automatically between flat `KEY / VALUE` tables, structured trees, and multi-row tables -- while giving scripts and pipelines deterministic JSON, YAML, CSV, TOML, or CEL-projected output.

## Choosing `-o` Formats Intentionally

| Format | Flag | Best For |
|--------|------|----------|
| Shape-aware default | `-o auto` (default) | Everyday interactive runs: flat maps -> `KEY / VALUE` table; nested objects -> tree; lists of objects -> multi-column table |
| Multi-column table | `-o table` | Forcing tabular rows and columns |
| Hierarchical tree | `-o tree` | Nested configuration maps and resolver outputs |
| Card / detail view | `-o card` / `-o list` | Record-per-card inspection of rich items |
| Phased DAG graph | `-o graph` / `-o mermaid` | Visualizing resolver or action execution phases (`-o graph` in terminal, `-o mermaid` for docs) |
| Machine-readable data | `-o json` / `-o yaml` | Exact JSON types, scripting (`jq`), or config exports (also reveals `sensitive: true` values unless redacted) |
| Spreadsheet / config | `-o csv` / `-o toml` | Tabular export (`csv`) or TOML config payloads |
| Silent exit-code check | `-o quiet` | CI checks where only exit status (and stderr warnings/errors) matter |

### Seeing `-o auto` Adapt to Data Shape

Materialize the `core` lab tracks and compare flat vs. nested output without passing `-o`:

~~~shell
# Goal: materialize core lab files into ./scafctl-tutorials/
scafctl run solution scafctl-tutorials track=core
cd scafctl-tutorials/core/resolvers

# Goal: observe -o auto choose a KEY/VALUE table for a flat scalar map
scafctl run resolver -f hello.yaml
~~~

```output
╭─ scafctl run resolver ─╮
│KEY       VALUE         │
│─────────────────────── │
│greeting  Hello, World! │
╰ _ ─────────── map: 1/1 ╯
```

Now run `config.yaml`, which produces a nested `config` object:

~~~shell
# Goal: observe -o auto switch to a tree view for nested objects
scafctl run resolver -f config.yaml
~~~

```output
.
├── base_url: http://localhost:8080
├── config
│   ├── baseUrl: http://localhost:8080
│   ├── debug: true
│   ├── environment: development
│   └── port: 8080
├── environment: development
└── port: 8080
```

You get readable tables for simple values and expandable trees for nested structures with zero extra flags. Reach for `-o json` or `-o yaml` only when a downstream script needs exact types or YAML export.

## Filtering & Projecting with `-e` and `-w`

All `kvx`-enabled commands support two built-in CEL filtering flags so you rarely need external `jq` pipelines:

- **`-e` / `--expression`**: Evaluates a CEL expression against the **entire result** (`_`). Great for extracting one nested field, reshaping objects, or aggregating counts.
- **`-w` / `--where`**: Filters **list items** with a per-item CEL boolean predicate (`_` is each item). Great for narrowing `get provider`, `validate rules`, `catalog list`, or `mcp list` results.

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
# Goal: extract only the nested config object from config.yaml as YAML
scafctl run resolver -f config.yaml -e '_.config' -o yaml

# Goal: list only error-level validation rules whose names mention resolver
scafctl validate rules -w '_.severity == "error" && _.rule.contains("resolver")'

# Goal: list providers supporting the transform capability using CEL projection
scafctl get provider -w '"transform" in _.capabilities' -e '_.map(p, p.name)' -o json
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# Goal: extract only the nested config object from config.yaml as YAML
scafctl run resolver -f config.yaml -e '_.config' -o yaml

# Goal: list only error-level validation rules whose names mention resolver
scafctl validate rules -w '_.severity == "error" && _.rule.contains("resolver")'

# Goal: list providers supporting the transform capability using CEL projection
scafctl get provider -w '"transform" in _.capabilities' -e '_.map(p, p.name)' -o json
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

> **PowerShell note:** Single-quoted inner double quotes target PowerShell 7.3+ (`Standard` mode); on PowerShell 5.1 or `Legacy` mode, escape inner quotes as `\"`.

`-w` narrows collections before rendering, while `-e` reshapes or extracts fields from the final output.

## Interactive TUI Exploration (`-i`)

Pass `-i` / `--interactive` in a terminal to explore results without re-running commands:

~~~shell
# Browse all validation rules, search with /, and press Right/l for examples
scafctl validate rules -i
~~~

~~~shell
# Watch workflow execution as a live phased DAG and inspect node output
scafctl run solution -f ../actions/parallel-pipeline.yaml -o graph -i
~~~

~~~shell
# Compare two solution files side by side in a Before / After TUI
scafctl diff solution -f ../soldiff/solution-v1.yaml -f ../soldiff/solution-v2.yaml -i
~~~

When piping stdout to a file or running in CI without a TTY, omit `-i` and pass `-o json` or `-o yaml`.

## Related Guides

- [Run Resolver](run-resolver-tutorial.md) -- Debugging resolver phases, `--show-execution`, and `--show-sensitive`
- [Expression Evaluation](eval-tutorial.md) -- Testing `-e` and `-w` CEL filters interactively
- [CLI Command Reference](../../reference/cli-reference.md) -- Full flag reference across every command
