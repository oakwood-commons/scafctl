# scafctl Tutorials Workspace

Welcome to the hands-on `scafctl` tutorial workspace (rendered for `{{ .os }}/{{ .arch }}` using `{{ .shell }}` commands).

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
