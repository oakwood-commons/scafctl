# scafctl Tutorials Workspace

Welcome to the hands-on `scafctl` tutorial workspace (rendered for `{{ .os }}/{{ .arch }}` using `{{ .shell }}` commands).

## Running Tracks (`cd` vs `-C`)

Each track folder is self-contained. Either `cd` into a track directory or stay in this workspace root and pass `-C <track>` (`--cwd <track>`):

~~~{{ .shell }}
# Option 1: enter a track folder and run commands directly
cd getting-started/01-getting-started
{{ .bin }} run solution -f hello.yaml
cd ../..

# Option 2: stay in scafctl-tutorials/ and target any track with -C
{{ .bin }} -C getting-started/01-getting-started run solution -f hello.yaml
{{ .bin }} -C core/auto-discovery run solution
{{ .bin }} -C operations/config config view --config minimal-config.yaml
~~~

## Available Tracks
{{ range $cat := .categories }}
### {{ $cat }}
{{ range $.trackCatalog }}{{ if eq .category $cat }}
- `{{ .track }}` -- {{ .title }} (`./{{ .track }}/README.md`)
{{- end }}{{- end }}
{{ end }}
## Useful Commands

~~~{{ .shell }}
# Materialize a single track into the current directory
{{ .bin }} run solution tutorials track=getting-started/01-getting-started --output-dir .

# Materialize all tracks into a custom directory
{{ if .isWindows }}{{ .bin }} run solution tutorials --output-dir "~/labs"{{ else }}{{ .bin }} run solution tutorials --output-dir ~/labs{{ end }}

# Clean up the default workspace directory when finished
{{ .bin }} run solution tutorials -a clean
~~~
