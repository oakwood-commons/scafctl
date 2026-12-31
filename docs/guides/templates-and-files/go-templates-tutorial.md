---
title: "Go Templates"
weight: 5
aliases:
  - "/docs/tutorials/go-templates-tutorial/"
  - "/docs/getting-started/go-templates-tutorial/"
---

# Go Templates

Learn how to render configuration files, Kubernetes manifests, HCL blocks, and full directory trees using `scafctl`'s `go-template` provider and inline `tmpl:` ValueRefs.

> [!TIP]
> **Full Function & Provider Catalogs:** Instead of duplicating hundreds of Sprig and helper signatures here, browse every custom and Sprig v3 function in [Go Template Functions Reference](../../reference/go-template-reference.md) and the full `go-template` provider input/output schema in [Built-In Provider Reference -- `go-template`](../../reference/builtin-providers-reference.md#go-template).

## Materialize the Lab Workspace

~~~shell
# Goal: materialize all 7 progressive Go template labs into ./scafctl-tutorials/
scafctl run solution scafctl-tutorials track=core/go-templates
cd scafctl-tutorials/core/go-templates
~~~

## 1. Interpolation, Conditionals & Whitespace (`template-basics.yaml`)

Go templates read top-level resolver values directly via `{{ .name }}` and control whitespace around `if` / `else` blocks with `{{-` and `-}}`:

<!-- tutorial-file: core/go-templates/template-basics.yaml hl="block:template: |" -->
```yaml {hl_lines=[37,38,39,40,41,42,43,44,45,46,47,48,49]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: template-basics
  version: 1.0.0
  description: Basic interpolation, conditionals, and whitespace trimming in Go templates

spec:
  resolvers:
    env:
      description: Target environment name
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: staging

    app_name:
      description: Application name
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "my-service"

    deployment_config:
      description: Render environment-specific config with trimmed whitespace
      type: string
      resolve:
        with:
          - provider: go-template
            inputs:
              name: "deployment-config"
              template: |
                # Deployment config for {{ .app_name }}
                environment: {{ .env }}
                {{- if eq .env "production" }}
                replicas: 5
                debug: false
                {{- else if eq .env "staging" }}
                replicas: 2
                debug: true
                {{- else }}
                replicas: 1
                debug: true
                {{- end }}
```
<!-- /tutorial-file -->

~~~shell
# Goal: render deployment_config for production and inspect the YAML string cleanly
scafctl run resolver deployment_config -f template-basics.yaml -r env=production -e '_.deployment_config' -o yaml
~~~

`{{-` trims the preceding newline so `if` / `else` directives leave zero blank lines in the rendered config.

## 2. Lists, Maps & Collection Helpers (`template-collections.yaml`)

Use `range` to iterate over slices or maps, and combine `scafctl`'s custom `where` and `selectField` pipe helpers to filter and project lists cleanly:

<!-- tutorial-file: core/go-templates/template-collections.yaml hl="block:template: |" -->
```yaml {hl_lines=[47,48,49,50,51,52,53,54,55]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: template-collections
  version: 1.0.0
  description: Iterating over lists and maps with range, where, and selectField

spec:
  resolvers:
    services:
      description: Service definitions
      type: array
      resolve:
        with:
          - provider: static
            inputs:
              value:
                - name: api
                  port: 8080
                  active: true
                - name: legacy
                  port: 9090
                  active: false
                - name: web
                  port: 443
                  active: true

    labels:
      description: Key-value metadata map
      type: any
      resolve:
        with:
          - provider: static
            inputs:
              value:
                team: platform
                tier: backend

    rendered_summary:
      description: Render active service rows and sorted labels
      type: string
      resolve:
        with:
          - provider: go-template
            inputs:
              name: "collections-summary"
              template: |
                Active services ({{ where "active" true .services | selectField "name" | join ", " }}):
                {{- range $idx, $svc := where "active" true .services }}
                - [{{ $idx }}] {{ $svc.name }}:{{ $svc.port }}
                {{- end }}
                Labels:
                {{- range $k, $v := .labels }}
                - {{ $k }}={{ $v }}
                {{- end }}
```
<!-- /tutorial-file -->

~~~shell
# Goal: run template-collections.yaml and inspect the rendered list/map summary
scafctl run resolver rendered_summary -f template-collections.yaml -e '_.rendered_summary'
~~~

`where "active" true` keeps active entries before `range` loops, and Go sorts map keys alphabetically when iterating `.labels`.

## 3. Extra Data, Custom Delimiters & `missingKey` (`template-options.yaml`)

Use `data` to inject template-local variables, `leftDelim` / `rightDelim` when targeting files that already use `{{ ... }}` (such as Helm charts), and `missingKey: "error"` to catch typos fail-fast:

<!-- tutorial-file: core/go-templates/template-options.yaml hl="block:              data:" hl="leftDelim:" hl="rightDelim:" hl="missingKey:" -->
```yaml {hl_lines=[27,28,39,40,53]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: template-options
  version: 1.0.0
  description: Template missingKey handling, extra data injection, and custom delimiters

spec:
  resolvers:
    app_name:
      description: Application name
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "billing-api"

    with_extra_data:
      description: Inject ad-hoc data alongside resolver context
      type: string
      resolve:
        with:
          - provider: go-template
            inputs:
              name: "extra-data"
              data:
                region: "us-east-1"
              template: "app={{ .app_name }} region={{ .region }}"

    helm_values:
      description: Render outer values using custom delimiters so Helm braces stay literal
      type: string
      resolve:
        with:
          - provider: go-template
            inputs:
              name: "custom-delims"
              leftDelim: "<%"
              rightDelim: "%>"
              template: |
                app: <% .app_name %>
                helmExpr: "{{ .Values.image.tag }}"

    strict_missing:
      description: Catch undefined template keys immediately with missingKey error
      type: string
      resolve:
        with:
          - provider: go-template
            inputs:
              name: "strict-missing"
              missingKey: "error"
              template: "app={{ .app_name }}"
```
<!-- /tutorial-file -->

~~~shell
# Goal: observe extra data, literal Helm braces via <% %>, and strict missingKey output
scafctl run resolver -f template-options.yaml
~~~

Custom delimiters let `scafctl` render outer YAML keys while passing `{{ .Values.image.tag }}` through verbatim.

## 4. Loading Templates from Files (`template-from-file.yaml`)

Read an external `.tmpl` file with `file` (`operation: read`), render it via `go-template`, and write the result under `defaultOutputDir: ./output`:

<!-- tutorial-file: core/go-templates/templates/config.yaml.tmpl -->
```yaml
# Generated Configuration
# Application: {{ .app_name }}
# Environment: {{ .environment }}

server:
  host: {{ .server.host }}
  port: {{ .server.port }}
  {{- if .server.tls_enabled }}
  tls:
    enabled: true
  {{- end }}

database:
  host: {{ .database.host }}
  port: {{ .database.port }}
  name: {{ .database.name }}
  {{- if eq .environment "production" }}
  pool_size: 20
  {{- else }}
  pool_size: 5
  {{- end }}

features:
{{- range $key, $value := .features }}
  {{ $key }}: {{ $value }}
{{- end }}
```
<!-- /tutorial-file -->

<!-- tutorial-file: core/go-templates/template-from-file.yaml hl="provider: file" hl='path: "templates/config.yaml.tmpl"' hl="provider: go-template" hl='expr: "_.template_content.content"' -->
```yaml {hl_lines=[63,66,80,84,92]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: template-from-file
  version: 1.0.0

spec:
  resolvers:
    app_name:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "my-service"

    environment:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "staging"

    server:
      type: any
      resolve:
        with:
          - provider: static
            inputs:
              value:
                host: "0.0.0.0"
                port: 8080
                tls_enabled: true

    database:
      type: any
      resolve:
        with:
          - provider: static
            inputs:
              value:
                host: "db.example.com"
                port: 5432
                name: "myservice_db"

    features:
      type: any
      resolve:
        with:
          - provider: static
            inputs:
              value:
                enable_metrics: true
                enable_tracing: true
                enable_cache: false

    # Read the template from the filesystem
    template_content:
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: "read"
              path: "templates/config.yaml.tmpl"

    # Render the template using all resolved data
    rendered_config:
      type: string
      dependsOn:
        - template_content
        - app_name
        - environment
        - server
        - database
        - features
      resolve:
        with:
          - provider: go-template
            inputs:
              name: "config-yaml"
              template:
                expr: "_.template_content.content"
              missingKey: "error"

  workflow:
    defaultOutputDir: ./output
    actions:
      write-config:
        description: Write rendered config to output directory
        provider: file
        inputs:
          operation: "write"
          path: "config.yaml"
          content:
            expr: "_.rendered_config"
          createDirs: true

      summary:
        description: Report where the rendered config was written
        provider: message
        dependsOn:
          - write-config
        inputs:
          type: success
          message:
            expr: '"Generated config.yaml in " + __outputDir'
```
<!-- /tutorial-file -->

~~~shell
# Goal: render templates/config.yaml.tmpl and write ./output/config.yaml
scafctl run solution -f template-from-file.yaml
~~~

When `template` is supplied dynamically via `expr: "_.template_content.content"`, list data dependencies in `dependsOn` (or inspect `missing-template-dependency` lint findings) so all referenced resolvers finish first.

## 5. Generating Multiple Files with `forEach` & `render-tree`

Use `forEach` on a `file` action (`template-foreach.yaml`) to fan out one template per item, or pair `directory` (`list`) + `go-template` (`render-tree`) + `file` (`write-tree`) (`render-tree-demo.yaml`) to transform an entire directory tree at once:

<!-- tutorial-file: core/go-templates/template-foreach.yaml hl="block:forEach:" hl='tmpl: "services/' -->
```yaml {hl_lines=[40,41,42,43,47]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: template-foreach
  version: 1.0.0

spec:
  resolvers:
    team:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "platform"

    services:
      type: array
      resolve:
        with:
          - provider: static
            inputs:
              value:
                - name: api
                  port: 8080
                  replicas: 3
                - name: worker
                  port: 9090
                  replicas: 2
                - name: gateway
                  port: 443
                  replicas: 4

  workflow:
    defaultOutputDir: ./output
    actions:
      generate-configs:
        description: Generate a config file per service
        provider: file
        forEach:
          in:
            expr: "_.services"
          item: svc
        inputs:
          operation: "write"
          path:
            tmpl: "services/{{ .svc.name }}.yaml"
          content:
            tmpl: |
              # Auto-generated service config
              # Team: {{ .team }}
              name: {{ .svc.name }}
              port: {{ .svc.port }}
              replicas: {{ .svc.replicas }}
          createDirs: true

      summary:
        description: Report where service configs were generated
        provider: message
        dependsOn:
          - generate-configs
        inputs:
          type: success
          message:
            expr: '"Generated service configs in " + __outputDir + "/services"'
```
<!-- /tutorial-file -->

<!-- tutorial-file: core/go-templates/render-tree/README.md.tmpl -->
```markdown
# {{ .appName }}

Configured with {{ .replicas }} replica(s).
```
<!-- /tutorial-file -->

<!-- tutorial-file: core/go-templates/render-tree/k8s/deployment.yaml.tmpl -->
```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ .appName }}
spec:
  replicas: {{ .replicas }}
```
<!-- /tutorial-file -->

<!-- tutorial-file: core/go-templates/render-tree-demo.yaml hl="operation: render-tree" hl="operation: write-tree" hl="block:outputPath:" -->
```yaml {hl_lines=[37,49,53,54]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: render-tree-demo
  version: 1.0.0

spec:
  resolvers:
    vars:
      type: any
      resolve:
        with:
          - provider: static
            inputs:
              value:
                appName: myapp
                replicas: 3

    templateFiles:
      type: any
      resolve:
        with:
          - provider: directory
            inputs:
              operation: list
              path: ./render-tree
              recursive: true
              filterGlob: "*.tmpl"
              includeContent: true

    rendered:
      type: any
      resolve:
        with:
          - provider: go-template
            inputs:
              operation: render-tree
              entries:
                expr: '_.templateFiles.entries'
              data:
                rslvr: vars

  workflow:
    defaultOutputDir: ./output
    actions:
      write-output:
        provider: file
        inputs:
          operation: write-tree
          basePath: .
          entries:
            rslvr: rendered
          outputPath: >-
            {{ if .__fileDir }}{{ .__fileDir }}/{{ end }}{{ .__fileStem }}
```
<!-- /tutorial-file -->

~~~shell
# Goal: write per-service configs under ./output/services/
scafctl run solution -f template-foreach.yaml

# Goal: batch-render the ./render-tree directory and strip .tmpl extensions
scafctl run solution -f render-tree-demo.yaml
~~~

See [Template Directory Rendering](template-directory-rendering.md) for `forEach` tree fan-out (`pathTemplate`) and `rawGlobs` passthrough options.

## 6. Custom Helpers & Author-Defined `spec.functions` (`author-functions-demo.yaml`)

`scafctl` ships custom template helpers (`toHcl`, `toHclValue`, `toYaml`, `fromYaml`, `slugify`, `where`, `selectField`, `cel`, `hostConfigDir`, and nil-safe `len`) plus solution-level `spec.functions`:

<!-- tutorial-file: core/go-templates/author-functions-demo.yaml hl="block:functions:" hl='shout "world"' hl="slugify ." hl="toHcl ." hl="toYaml ." -->
```yaml {hl_lines=[9,10,11,12,13,14,15,16,17,19,20,21,22,23,24,25,26,57,67,77,87]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: author-functions-demo
  version: 1.0.0
  description: Author-defined spec.functions combined with custom HCL, YAML, and slugify helpers

spec:
  functions:
    # CEL-bodied helper: params exposed as _.args.<name>
    greet:
      description: "Uppercase a name and add a friendly prefix"
      params:
        - name: name
          type: string
          required: true
      cel: '"HELLO " + _.args.name.upperAscii() + "!"'

    # Template-bodied helper: calls the sibling greet function
    shout:
      description: "Compose greet with an exclamation"
      params:
        - name: who
          type: string
          required: true
      template: '{{ greet .args.who }} ({{ .args.who | upper }})'

  resolvers:
    projectName:
      description: Human project title converted to DNS-safe slug
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "My Cool Project! (v2)"

    serviceConfig:
      description: Structured map rendered to HCL and YAML
      type: any
      resolve:
        with:
          - provider: static
            inputs:
              value:
                name: my-service
                port: 8080

    greeting:
      description: Greeting rendered via author-defined template functions
      type: string
      resolve:
        with:
          - provider: go-template
            inputs:
              name: greeting
              template: '{{ shout "world" }}'

    dnsLabel:
      description: RFC 1123 DNS label generated by slugify
      type: string
      resolve:
        with:
          - provider: go-template
            inputs:
              name: dns-label
              template: '{{ slugify .projectName }}'

    hclOutput:
      description: HCL configuration generated via toHcl
      type: string
      resolve:
        with:
          - provider: go-template
            inputs:
              name: hcl-gen
              template: '{{ toHcl .serviceConfig }}'

    yamlOutput:
      description: YAML configuration generated via toYaml
      type: string
      resolve:
        with:
          - provider: go-template
            inputs:
              name: yaml-gen
              template: '{{ toYaml .serviceConfig }}'
```
<!-- /tutorial-file -->

~~~shell
# Goal: run author-functions-demo.yaml to see spec.functions, slugify, toHcl, and toYaml outputs
scafctl run resolver -f author-functions-demo.yaml
~~~

~~~shell
# Goal: browse every Sprig v3 and custom scafctl template function interactively
scafctl get template functions -i
~~~

Consult [Go Template Functions Reference](../../reference/go-template-reference.md) for the complete Sprig + custom helper dictionary.

## 7. Ignored Blocks (`ignoredBlocks`)

When rendering Terraform `${...}`, GitHub Actions `${{ ... }}`, or Helm syntax, pass literal sections through unchanged using built-in zero-config markers or explicit `ignoredBlocks`:

- **Built-in fence (markers stripped):** `{{/* scafctl:ignore:start */}}` ... `{{/* scafctl:ignore:end */}}`
- **Built-in per-line (line preserved):** append `# scafctl:ignore`
- **Explicit `ignoredBlocks` modes:** `{ start, end }` (markers kept), `{ line }`, or `{ token }`

```yaml
transform:
  with:
    - provider: go-template
      inputs:
        name: workflow-config
        template: |
          app: {{ .appName }}
          {{/* scafctl:ignore:start */}}
          raw = "${not.parsed.by.go}"
          {{/* scafctl:ignore:end */}}
          token: ${{ secrets.TOKEN }}  # scafctl:ignore
```

## 8. Template Caching

`scafctl` automatically caches compiled templates in a bounded, SHA-256-keyed LRU cache (`goTemplate.cacheSize`, default `10000`):

~~~shell
# Goal: inspect your active Go template cache configuration
scafctl config get goTemplate
~~~

## Next Steps

- [Go Template Functions Reference](../../reference/go-template-reference.md) -- Complete custom & Sprig v3 function catalog
- [Built-In Provider Reference -- `go-template`](../../reference/builtin-providers-reference.md#go-template) -- Full input/output schema
- [Template Directory Rendering](template-directory-rendering.md) -- Tree fan-out with `forEach` + `pathTemplate`
- [CEL Expressions](../authoring/cel-tutorial.md) -- When to use `expr` vs `tmpl`
