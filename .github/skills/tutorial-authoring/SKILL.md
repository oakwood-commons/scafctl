---
name: tutorial-authoring
description: "Author and update hands-on scafctl tutorials using the scafctl-tutorials catalog solution (examples/solutions/tutorials/) and deterministic doc-sync markers across docs/."
---

# Tutorial Authoring Workflow

Every hands-on, file-backed tutorial lives in `examples/solutions/tutorials/files/<category>/<slug>/` and stays byte-for-byte synchronized with user-facing pages under `docs/` (`docs/getting-started/`, `docs/guides/`, `docs/concepts/`) via `<!-- tutorial-file: <path> -->` markers.

## When to Add a Lab Folder vs. Inline Commands

- **Create a lab folder** (`files/<category>/<slug>/`) when a tutorial instructs readers to create, validate, test, diff, or run YAML, JSON, HCL, or Go-template files.
- **Keep inline CLI/REPL commands** when a tutorial exercises stateless commands that take no input files (for example `scafctl eval cel`, `scafctl config`, `scafctl cache`, or `scafctl doctor`). Never invent artificial dummy files for stateless commands.

## Track Layout and Zero-Edit Discovery

Place tracks under:

- `examples/solutions/tutorials/files/getting-started/<slug>/`
- `examples/solutions/tutorials/files/core/<slug>/`
- `examples/solutions/tutorials/files/operations/<slug>/`
- `examples/solutions/tutorials/files/providers/<slug>/`

`examples/solutions/tutorials/solution.yaml` discovers all `<category>/<slug>` tracks dynamically via `directory` `list` and reads the H1 `# Title` from each track's `README.md.tpl` for the root `README.md`. Adding a new track folder requires zero edits to `solution.yaml` or root `files/README.md.tpl`.

## `README.md.tpl` and Output Capture Conventions

- Write concise, offline-ready lab sheets (`README.md.tpl`) that render cleanly for both Unix (`bash`) and Windows (`powershell`) using template data injected by `solution.yaml`:
  - `{{ .bin }}` -- effective CLI binary name (`scafctl` or embedder name)
  - `{{ .shell }}` -- `"bash"` on Linux/macOS, `"powershell"` on Windows
  - `{{ .os }}`, `{{ .arch }}`, `{{ .isWindows }}`
- Use tilde fences (`~~~{{ .shell }}`) when code blocks contain backticks, and keep all Markdown prose strictly ASCII-only (`--` instead of em dashes, straight quotes).
- Captured terminal output blocks (tagged ```` ```output ```` or unlabeled CLI captures) may retain authentic Unicode box-drawing characters (`╭─╮│╰╯─`) emitted by interactive TTY `kvx`/TUI views, while keeping piped non-TTY output captures in ASCII dashes as emitted.
- Non-`.md.tpl` fixtures (`.yaml`, `.yml`, `.json`, `.tmpl`, `.hcl`, `.tf`, `.tfvars`, `.toml`, `.txt`, `.sh`, `.ps1`, `.raw`) are copied verbatim via `rawGlobs` so `{{ ... }}` Go template fixtures and `${{ ... }}` workflows are never double-rendered.

## Authoring Loop

1. **Add or update payload files** in `examples/solutions/tutorials/files/<category>/<slug>/` (`README.md.tpl` plus runnable fixtures).
2. **Validate and test the catalog solution**:

   ~~~shell
   scafctl validate --strict -f examples/solutions/tutorials/solution.yaml
   scafctl test -f examples/solutions/tutorials/solution.yaml
   ~~~

3. **Materialize into `temp/` and capture real CLI output**:

   ~~~shell
   scafctl run solution -f examples/solutions/tutorials/solution.yaml track=<category>/<slug> --output-dir temp/tut-check
   ~~~

   Execute the tutorial's commands against the materialized files inside `temp/tut-check/` so every example output in `README.md.tpl` and the corresponding page under `docs/` reflects live behavior. Clean up `temp/tut-check` when done.

4. **Link the canonical files in the matching `docs/` page**:
   - Add a short callout showing how to materialize the track (`scafctl run solution scafctl-tutorials track=<category>/<slug>`).
   - Wrap standalone payload code blocks with markers matching the path relative to `examples/solutions/tutorials/files/`:

   ~~~markdown
   <!-- tutorial-file: <category>/<slug>/example.yaml -->
   ```yaml
   ```
   <!-- /tutorial-file -->
   ~~~

   - For indented blocks inside Hugo `{{% steps %}}` numbered items, indent both markers to match the step body (for example, 3 spaces).

5. **Sync markdown blocks and verify zero drift**:

   ~~~shell
   scafctl run action sync-tutorials
   go test ./pkg/docsync/... ./tests/integration -run TestTutorialsDrift
   ~~~

6. **Verify Hugo site build and solution lint**:

   ~~~shell
   scafctl run action lint-solutions
   hugo -s site --gc --minify --printPathWarnings
   ~~~
