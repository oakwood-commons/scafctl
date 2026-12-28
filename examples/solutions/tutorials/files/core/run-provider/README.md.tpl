# Run Provider Tutorial

This lab folder contains the input fixtures for the file-based sections of `{{ .bin }} run provider`.

## Files

- `inputs.yaml`: Structured HTTP POST inputs loaded via `@inputs.yaml`.
- `greeting.txt`: Plain-text message loaded via `message=@greeting.txt`.
- `request.json`: JSON request body loaded via `body=@request.json`.

## Run Provider Examples

~~~{{ .shell }}
# Stateless inline examples
{{ .bin }} run provider static value=hello
{{ .bin }} run provider cel expression="1 + 2" --capability transform

# File-based input examples
{{ if .isWindows }}{{ .bin }} run provider http --input '@inputs.yaml' --dry-run
{{ .bin }} run provider message 'message=@greeting.txt'
{{ .bin }} run provider http 'url=https://api.example.com' 'body=@request.json' --dry-run{{ else }}{{ .bin }} run provider http --input @inputs.yaml --dry-run
{{ .bin }} run provider message message=@greeting.txt
{{ .bin }} run provider http url=https://api.example.com body=@request.json --dry-run{{ end }}
~~~
