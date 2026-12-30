---
title: "Package & Share"
weight: 50
aliases:
  - "/docs/tutorials/catalog-tutorial/"
---

# Package & Share

- **Estimated time:** 15 minutes
- **What you will build / learn:** Package solutions into your local OCI catalog (`scafctl package solution`), run and pin versions, compare bundle versions with `scafctl diff bundle -i`, bundle external config/template files (`bundle.include`), and push, pull, or archive artifacts.

## 1. Materialize the Catalog Lab

~~~shell
# Goal: drop greeting.yaml, greeting-v2.yaml, and deploy-app/ into ./scafctl-tutorials/
scafctl run solution scafctl-tutorials track=core/catalog
cd scafctl-tutorials/core/catalog
~~~

## 2. Package and Run from the Local Catalog

Inspect `greeting.yaml` (`version: 1.0.0`):

<!-- tutorial-file: core/catalog/greeting.yaml -->
```yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: greeting
  version: 1.0.0
  description: A simple greeting solution
spec:
  resolvers:
    name:
      description: Name to include in the greeting
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: name
              default: World
    message:
      description: Formatted greeting message
      type: string
      dependsOn:
        - name
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: "'Hello, ' + _.name + '!'"
```
<!-- /tutorial-file -->

Package it into your local OCI catalog and inspect/run it by name:

~~~shell
# Goal: build and store greeting@1.0.0 in the local catalog
scafctl package solution -f greeting.yaml

# Goal: inspect consumer-facing usage and parameters
scafctl get solution greeting --usage

# Goal: execute the cataloged solution by name without -f
scafctl run resolver -s greeting -r name=Alice
~~~

```output
╭─ scafctl run resolver ─╮
│KEY      VALUE          │
│────────────────────────│
│message  Hello, Alice!  │
│name     Alice          │
╰ _ ─────────── map: 1/2 ╯
```

Once packaged, consumers no longer need your YAML file path -- `greeting` runs directly from the catalog by name.

## 3. Version, List, Inspect, and Diff Bundles

Now examine `greeting-v2.yaml`, which bumps `metadata.version` to `2.0.0` and adds a `timestamp` resolver:

<!-- tutorial-file: core/catalog/greeting-v2.yaml -->
```yaml {hl_lines=[5,18,19,20,21,22,23,24,25]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: greeting
  version: 2.0.0
  description: An improved greeting solution with timestamps
spec:
  resolvers:
    name:
      description: Name to include in the greeting
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: name
              default: World
    timestamp:
      description: Current UTC timestamp
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: "string(time.now())"
    message:
      description: Formatted greeting message with timestamp
      type: string
      dependsOn:
        - name
        - timestamp
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: "'Hello, ' + _.name + '! The time is ' + _.timestamp"
```
<!-- /tutorial-file -->

Package `v2.0.0`, list/inspect versions, and compare the two bundles side by side:

~~~shell
# Goal: package greeting@2.0.0 alongside 1.0.0
scafctl package solution -f greeting-v2.yaml

# Goal: list all versions of greeting in the local catalog
scafctl catalog list --name greeting

# Goal: inspect manifest and provenance metadata for the latest version
scafctl catalog inspect greeting

# Goal: run the older 1.0.0 release explicitly by pinning @version
scafctl run resolver -s greeting@1.0.0 -r name=Alice

# Goal: compare 1.0.0 vs 2.0.0 side by side interactively (requires a terminal)
scafctl diff bundle greeting@1.0.0 greeting@2.0.0 -i
~~~

![Interactive side-by-side solution diff viewer](/images/tutorials/soldiff-side-by-side.svg)

Omitting `@version` resolves the highest semver (`2.0.0`), while `@1.0.0` pins deterministically to the older build; `diff bundle -i` highlights structural and file changes before promotion.

## 4. Bundle File Dependencies (`deploy-app/`)

Solutions that read external config or template files declare `bundle.include` globs so `package solution` embeds those assets inside the OCI artifact (`deploy-app/solution.yaml`):

<!-- tutorial-file: core/catalog/deploy-app/configs/dev.yaml -->
```yaml
name: my-app
namespace: dev
replicas: 1
image: my-app:latest
port: 8080
```
<!-- /tutorial-file -->

<!-- tutorial-file: core/catalog/deploy-app/configs/prod.yaml -->
```yaml
name: my-app
namespace: production
replicas: 3
image: my-app:1.2.0
port: 8080
```
<!-- /tutorial-file -->

<!-- tutorial-file: core/catalog/deploy-app/templates/deployment.yaml -->
```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ .name }}
  namespace: {{ .namespace }}
spec:
  replicas: {{ .replicas }}
  selector:
    matchLabels:
      app: {{ .name }}
  template:
    metadata:
      labels:
        app: {{ .name }}
    spec:
      containers:
        - name: {{ .name }}
          image: {{ .image }}
          ports:
            - containerPort: {{ .port }}
```
<!-- /tutorial-file -->

<!-- tutorial-file: core/catalog/deploy-app/solution.yaml -->
```yaml {hl_lines=[8,9,10]}
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: deploy-app
  version: 1.0.0
  description: Renders a Kubernetes deployment for a given environment

bundle:
  include:
    - "configs/**/*.yaml"

spec:
  resolvers:
    environment:
      type: string
      description: "Target environment (dev or prod)"
      resolve:
        with:
          - provider: parameter
            inputs:
              key: environment
              default: dev

    config:
      type: any
      description: "Environment-specific configuration"
      dependsOn:
        - environment
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path:
                expr: "'configs/' + _.environment + '.yaml'"
              parse: yaml
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self.object"

    deploymentTemplate:
      type: string
      description: "Kubernetes deployment template"
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: "templates/deployment.yaml"
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self.content"

    renderedDeployment:
      type: string
      description: "Rendered deployment manifest"
      dependsOn:
        - deploymentTemplate
        - config
      resolve:
        with:
          - provider: go-template
            inputs:
              name: deployment
              template:
                rslvr: deploymentTemplate
              data:
                rslvr: config
```
<!-- /tutorial-file -->

Note that `templates/deployment.yaml` is also discovered automatically from the literal `path:` in `deploymentTemplate`, while dynamic paths (`'configs/' + _.environment + '.yaml'`) require `bundle.include`.

~~~shell
# Goal: preview every file that will be bundled without writing to the catalog
scafctl package solution -f deploy-app/solution.yaml --dry-run

# Goal: package deploy-app@1.0.0 and inspect its embedded bundle contents
scafctl package solution -f deploy-app/solution.yaml
scafctl extract bundle deploy-app@1.0.0 --list-only

# Goal: render the bundled prod manifest directly from the catalog
scafctl run resolver -s deploy-app -r environment=prod -e '_.renderedDeployment' -o yaml
~~~

`extract bundle --list-only` lets you audit every embedded file before pushing to a shared registry.

## 5. Remote OCI Registries, Tar Archives, and Cleanup

Once tested locally, share artifacts through any OCI registry (`ghcr.io`, GAR, ACR) or portable tar archives:

~~~shell
# Goal: authenticate with GitHub and bridge credentials to ghcr.io (no Docker CLI required)
scafctl auth login github
scafctl catalog login ghcr.io

# Goal: push and pull a packaged solution via a remote OCI reference
scafctl catalog push ghcr.io/my-org/solutions/greeting:2.0.0
scafctl catalog pull ghcr.io/my-org/solutions/greeting:2.0.0

# Goal: export and import a portable tar archive for air-gapped environments
scafctl catalog save greeting@1.0.0 --output-file greeting-v1.tar
scafctl catalog load --input greeting-v1.tar

# Goal: remove stale local versions and prune orphaned OCI blobs
scafctl catalog delete greeting@1.0.0
scafctl catalog prune
~~~

For multi-solution production publishing, Cosign signing, `solution.lock` pinning, and plugin bundling, see [Authoring & Publishing Catalog Solutions](../guides/packaging/publishing-solutions-tutorial.md) and [Plugin Lock Modes](../guides/packaging/lock-modes-tutorial.md).

## Next Step

- **STEP 06 OF 06:** [Connect Your AI Agent](connect-ai-agent.md) -- Register `scafctl mcp serve` with `scafctl mcp init` so editors and coding agents author against live schemas.
