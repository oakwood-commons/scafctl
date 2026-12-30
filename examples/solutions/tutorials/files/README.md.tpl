# scafctl Tutorials Workspace

Welcome to the hands-on `scafctl` tutorial workspace (rendered for `{{ .os }}/{{ .arch }}` using `{{ .shell }}` commands).

## Running Tracks (`cd` vs `-C`)

Each track folder is self-contained. Either `cd` into a track directory or stay in this workspace root and pass `-C <track>` (`--cwd <track>`):

~~~{{ .shell }}
# Goal: enter a track folder and run Lesson 01 directly
cd getting-started/01-getting-started
{{ .bin }} run solution -f hello.yaml
cd ../..

# Goal: stay in scafctl-tutorials/ and target any track with -C
{{ .bin }} -C getting-started/01-getting-started run solution -f hello.yaml
{{ .bin }} -C core/auto-discovery run solution
{{ .bin }} -C operations/config config view --config minimal-config.yaml
~~~

Takeaway: `-C <track>` isolates working-directory discovery and relative outputs to any track folder without changing your shell's working directory.

## Available Tracks
{{ range $cat := .categories }}
### {{ $cat }}
{{ range $.trackCatalog }}{{ if eq .category $cat }}
- `{{ .track }}` -- {{ .title }} (`./{{ .track }}/README.md`)
{{- end }}{{- end }}
{{ end }}
## Useful Commands

~~~{{ .shell }}
# Goal: materialize a single track into the current directory
{{ .bin }} run solution scafctl-tutorials track=getting-started/01-getting-started --output-dir .

# Goal: materialize all tracks into a custom directory
{{ if .isWindows }}{{ .bin }} run solution scafctl-tutorials --output-dir "~/labs"{{ else }}{{ .bin }} run solution scafctl-tutorials --output-dir ~/labs{{ end }}

# Goal: clean up the default workspace directory when finished
{{ .bin }} run solution scafctl-tutorials -a clean
~~~

Takeaway: Materialize one track or the full workspace anywhere on disk, and remove `./scafctl-tutorials/` anytime with `-a clean`.
