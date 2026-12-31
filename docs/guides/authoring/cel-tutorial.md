---
title: "CEL Expressions"
weight: 18
aliases:
  - "/docs/tutorials/cel-tutorial/"
  - "/docs/getting-started/cel-tutorial/"
---

# CEL Expressions

Common Expression Language (CEL) powers dynamic data shaping, conditions (`when`), transforms, and validations across `scafctl` solutions.

> [!TIP]
> **Full Function & Context Variable Catalog:** Instead of duplicating every signature inline, consult [CEL Functions & Context Variables Reference](../../reference/cel-reference.md) for the complete phase availability matrix (`_`, `__self`, `__actions`, `__execution`, `__cwd`, `__outputDir`, `__error`, etc.) and every custom + `cel-go` function signature.

## Materialize the Lab Workspace

~~~shell
# Goal: drop the 4 progressive CEL lab files into ./scafctl-tutorials/
scafctl run solution scafctl-tutorials track=core/cel
cd scafctl-tutorials/core/cel
~~~

## 1. Quick Start (`cel-hello.yaml`, `cel-refs.yaml`, `cel-hyphenated.yaml`)

Evaluate a literal expression with the `cel` provider (`cel-hello.yaml`):

<!-- tutorial-file: core/cel/cel-hello.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cel-basics
  version: 1.0.0

spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'Hello, World!'"
```
<!-- /tutorial-file -->

Reference sibling resolvers through `_` (`cel-refs.yaml`), or use bracket notation `_["..."]` when a resolver name contains hyphens (`cel-hyphenated.yaml`):

<!-- tutorial-file: core/cel/cel-refs.yaml hl="expression:" -->
```yaml {hl_lines=[32]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cel-refs
  version: 1.0.0

spec:
  resolvers:
    firstName:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "Alice"

    lastName:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "Smith"

    fullName:
      type: string
      dependsOn: [firstName, lastName]
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "_.firstName + ' ' + _.lastName"
```
<!-- /tutorial-file -->

<!-- tutorial-file: core/cel/cel-hyphenated.yaml hl="expression:" -->
```yaml {hl_lines=[27]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cel-hyphenated
  version: 1.0.0

spec:
  resolvers:
    # scafctl-lint-ignore: hyphenated-name
    api-endpoint:
      description: Hyphenated resolver name requiring bracket access in CEL
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "https://api.example.com"

    url:
      description: Endpoint URL constructed using bracket notation
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              # Bracket notation required for hyphenated names
              expression: '_["api-endpoint"] + "/v1/users"'
```
<!-- /tutorial-file -->

{{< shell-toggle >}}
{{< shell-pane "bash" >}}
~~~bash
# Goal: run the three quickstart labs and test an ad-hoc expression with eval cel
scafctl run resolver -f cel-hello.yaml
scafctl run resolver -f cel-refs.yaml
scafctl run resolver -f cel-hyphenated.yaml
scafctl eval cel --expression '"hello".upperAscii()'
~~~
{{< /shell-pane >}}
{{< shell-pane "powershell" >}}
~~~powershell
# Goal: run the three quickstart labs and test an ad-hoc expression with eval cel
scafctl run resolver -f cel-hello.yaml
scafctl run resolver -f cel-refs.yaml
scafctl run resolver -f cel-hyphenated.yaml
scafctl eval cel --expression '"hello".upperAscii()'
~~~
{{< /shell-pane >}}
{{< /shell-toggle >}}

Any `expr:` ValueRef inside a resolver or action input evaluates CEL with the same `_` and `__*` context variables.

## 2. Language Essentials, Optionals & `cel.bind`

- **Collection pipelines:** `.filter(x, pred)`, `.map(x, expr)`, `.all(x, pred)`, `.exists(x, pred)`, `.sort()`, `.sortBy(x, key)`, `.distinct()`, `size(list)`.
- **Optional safe navigation (`.?` + `.orValue()`):** `_.defaults.?database.?host.orValue("localhost")` safely traverses potentially absent keys without runtime errors (note: `.orValue()` requires an optional receiver produced by `.?` or `[?...]`; `orvalue-on-non-optional` flags concrete receivers at lint time).
- **Local bindings (`cel.bind`):** `cel.bind(name, expr, body)` binds repeated subexpressions once without extra resolvers.
- **Custom `scafctl` namespaces:** `arrays.strings.*`, `map.{add,addIfMissing,select,omit,merge,recurse}`, `strings.{clean,title,slugify}`, `regex.{match,replace,findAll,split}`, `filepath.{dir,normalize,exists,join}`, `json.{marshal,unmarshal,unmarshalJSONC}`, `yaml.{marshal,unmarshal}`, `frontmatter.{parse,format}`, `time.{now,nowFmt}`, `guid.new()`, `host.configDir()`, and `debug.{out,throw}`. See [CEL Functions & Context Variables Reference](../../reference/cel-reference.md) for every signature and example.

## 3. Common Patterns (`cel-common-patterns.yaml`)

`cel-common-patterns.yaml` combines conditionals, dynamic map building, list filtering, `.format([...])`, `map.merge`, resource generation, optionals, and `cel.bind` in one runnable file:

<!-- tutorial-file: core/cel/cel-common-patterns.yaml -->
```yaml
# Run: scafctl run resolver -f cel-common-patterns.yaml -o json
# Run: scafctl run resolver -f cel-common-patterns.yaml -o yaml

apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cel-common-patterns
  displayName: CEL Common Patterns
  category: resolvers
  tags:
    - cel
    - resolver-example
  description: |
    Common CEL patterns for real-world use cases. Covers conditionals,
    string interpolation, map building, default merging, list transforms,
    and resource generation.

spec:
  resolvers:
    # ---------------------------------------------
    # Source data
    # ---------------------------------------------

    environment:
      description: "Current environment (change to test conditionals)"
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "production"

    appName:
      description: "Application name"
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "my-service"

    version:
      description: "Application version"
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "2.1.0"

    dbHost:
      description: "Database host"
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "db.example.com"

    dbPort:
      description: "Database port"
      type: integer
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "5432"

    dbName:
      description: "Database name"
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "myapp"

    defaults:
      description: "Default configuration"
      type: any
      resolve:
        with:
          - provider: cel
            inputs:
              expression: >
                {
                  "log_level": "info",
                  "timeout": 30,
                  "retries": 3,
                  "tls": false,
                  "port": 8080
                }

    userConfig:
      description: "User-supplied overrides"
      type: any
      resolve:
        with:
          - provider: cel
            inputs:
              expression: >
                {
                  "log_level": "debug",
                  "tls": true,
                  "custom_header": "X-Request-Id"
                }

    services:
      description: "List of services"
      type: any
      resolve:
        with:
          - provider: cel
            inputs:
              expression: >
                [
                  {"name": "api-gateway",  "image": "api",  "version": "1.2.0", "enabled": true,  "prodReplicas": 3},
                  {"name": "auth-service", "image": "auth", "version": "0.9.1", "enabled": true,  "prodReplicas": 2},
                  {"name": "web-frontend", "image": "web",  "version": "3.0.0", "enabled": false, "prodReplicas": 2},
                  {"name": "worker",       "image": "work", "version": "1.0.0", "enabled": true,  "prodReplicas": 1}
                ]

    # ---------------------------------------------
    # Pattern: Conditional Configuration
    # ---------------------------------------------

    replicas:
      description: "Choose replicas based on environment"
      type: integer
      dependsOn: [environment]
      resolve:
        with:
          - provider: cel
            inputs:
              expression: >
                _.environment == "production" ? 5 :
                _.environment == "staging" ? 2 : 1

    # ---------------------------------------------
    # Pattern: Build a Map Dynamically
    # ---------------------------------------------

    labels:
      description: "Construct a labels map from resolver values"
      type: any
      dependsOn: [appName, version, environment]
      resolve:
        with:
          - provider: cel
            inputs:
              expression: >
                {
                  "app": _.appName,
                  "version": _.version,
                  "env": _.environment,
                  "managed-by": "scafctl"
                }

    # ---------------------------------------------
    # Pattern: Filter and Transform Lists
    # ---------------------------------------------

    enabledServices:
      description: "Filter enabled services, extract and sort names"
      type: array
      dependsOn: [services]
      resolve:
        with:
          - provider: cel
            inputs:
              expression: >
                _.services
                  .filter(s, s.enabled)
                  .map(s, s.name)
                  .sort()

    # ---------------------------------------------
    # Pattern: String Interpolation with format
    # ---------------------------------------------

    connectionString:
      description: "Build a connection string with format"
      type: string
      dependsOn: [dbHost, dbPort, dbName]
      resolve:
        with:
          - provider: cel
            inputs:
              expression: >
                "postgres://%s:%d/%s".format([_.dbHost, _.dbPort, _.dbName])

    # ---------------------------------------------
    # Pattern: Merge Defaults with Overrides
    # ---------------------------------------------

    finalConfig:
      description: "Merge defaults with user overrides and add a timestamp"
      type: any
      dependsOn: [defaults, userConfig]
      resolve:
        with:
          - provider: cel
            inputs:
              expression: >
                map.merge(
                  map.merge(_.defaults, _.userConfig),
                  {"generatedAt": time.nowFmt("2006-01-02T15:04:05Z")}
                )

    # ---------------------------------------------
    # Pattern: Generate a List of Resources
    # ---------------------------------------------

    deployments:
      description: "Generate deployment objects from service list"
      type: array
      dependsOn: [services, environment]
      resolve:
        with:
          - provider: cel
            inputs:
              expression: >
                _.services.map(svc, {
                  "name": svc.name,
                  "image": svc.image + ":" + svc.version,
                  "replicas": _.environment == "production" ? svc.prodReplicas : 1,
                  "id": guid.new()
                })

    # ---------------------------------------------
    # Pattern: Optional Types (safe navigation)
    # ---------------------------------------------

    safeDbHost:
      description: "Safe field access with orValue default"
      type: string
      dependsOn: [defaults]
      resolve:
        with:
          - provider: cel
            inputs:
              expression: '_.defaults.?database.?host.orValue("localhost")'

    # ---------------------------------------------
    # Pattern: Bindings (local variables)
    # ---------------------------------------------

    apiUrl:
      description: "Use cel.bind to build a URL without repeating subexpressions"
      type: string
      dependsOn: [dbHost, dbPort]
      resolve:
        with:
          - provider: cel
            inputs:
              expression: >
                cel.bind(base, _.dbHost + ":" + string(_.dbPort),
                  cel.bind(url, "https://" + base,
                    url + "/api/v1"
                  )
                )
```
<!-- /tutorial-file -->

~~~shell
# Goal: run all real-world CEL patterns and observe -o auto tree output
scafctl run resolver -f cel-common-patterns.yaml
~~~

~~~shell
# Goal: launch the interactive CEL function explorer
scafctl get cel functions -i
~~~

## Next Steps

- [CEL Functions & Context Variables Reference](../../reference/cel-reference.md) -- Full phase matrix and function signatures
- [Expression Evaluation](eval-tutorial.md) -- Iterate rapidly on CEL expressions with `scafctl eval cel`
- [Go Templates](../templates-and-files/go-templates-tutorial.md) -- When to use `tmpl` vs `expr`
- [Reference-Data Lookups](reference-data-lookups.md) -- Query taxonomy datasets with `json.unmarshal` and `cel.bind`
