# Catalog Operations

This lab folder contains the solutions and multi-file bundles used in the Catalog Tutorial to package, inspect, export/import, bundle, and diff catalog artifacts.

## Files

- `greeting.yaml` and `greeting-v2.yaml`: Simple parameterized greeting solutions (`1.0.0` and `2.0.0`).
- `deploy-app/`: Solution bundling dynamic `configs/*.yaml` files and `templates/deployment.yaml`.
- `nested-demo/`: Parent solution referencing a child sub-solution (`sub/child.yaml`) with nested file dependencies.

## Package, Run, and Inspect

~~~{{ .shell }}
{{ .bin }} package solution -f greeting.yaml
{{ .bin }} run resolver -s greeting -o yaml -r name=Alice
{{ .bin }} catalog list --name greeting -o yaml
{{ .bin }} catalog inspect greeting -o yaml
{{ .bin }} package solution -f greeting-v2.yaml
{{ .bin }} run resolver -s greeting@1.0.0 -o yaml -r name=Alice
~~~

## Export, Bundle, and Diff

~~~{{ .shell }}
{{ .bin }} catalog save greeting@1.0.0 --output-file greeting-v1.tar
{{ .bin }} package solution -f deploy-app/solution.yaml --dry-run
{{ .bin }} package solution -f deploy-app/solution.yaml
{{ .bin }} run resolver -s deploy-app -o yaml -e '_.renderedDeployment' -r environment=prod
{{ .bin }} extract bundle deploy-app@1.0.0 --list-only
{{ .bin }} diff solution -f greeting.yaml -f greeting-v2.yaml -i
{{ .bin }} diff bundle greeting@1.0.0 greeting@2.0.0 -i
{{ .bin }} package solution -f nested-demo/parent.yaml --dry-run
~~~
