# Package & Share (Catalog)

This lab folder contains progressive solutions and file bundles for packaging, versioning, diffing, extracting, and sharing solutions through local and remote OCI catalogs.

## Files

- `greeting.yaml` and `greeting-v2.yaml`: Parameterized greeting solutions (`1.0.0` and `2.0.0`).
- `deploy-app/`: Solution bundling `configs/**/*.yaml` and `templates/deployment.yaml`.

## Package, Run, and Inspect

~~~{{ .shell }}
# Goal: package greeting.yaml into your local OCI catalog
{{ .bin }} package solution -f greeting.yaml

# Goal: inspect consumer usage and run the packaged solution by catalog name
{{ .bin }} get solution greeting --usage
{{ .bin }} run resolver -s greeting -r name=Alice

# Goal: package v2.0.0 and verify both versions exist locally
{{ .bin }} package solution -f greeting-v2.yaml
{{ .bin }} catalog list --name greeting
{{ .bin }} catalog inspect greeting
~~~

Takeaway: `package solution` stores an immutable versioned OCI artifact in your local catalog so callers can inspect usage and run by name (`-s greeting@1.0.0`).

## Diff, Bundle, and Archive

~~~{{ .shell }}
# Goal: compare solution versions side by side interactively
{{ .bin }} diff bundle greeting@1.0.0 greeting@2.0.0 -i

# Goal: preview bundled files and package deploy-app
{{ .bin }} package solution -f deploy-app/solution.yaml --dry-run
{{ .bin }} package solution -f deploy-app/solution.yaml

# Goal: list bundle contents without extracting to disk
{{ .bin }} extract bundle deploy-app@1.0.0 --list-only

# Goal: export greeting@1.0.0 as a portable tar archive for air-gapped transfer
{{ .bin }} catalog save greeting@1.0.0 --output-file greeting-v1.tar
~~~

Takeaway: `bundle.include` packages static and template files alongside your solution, while `diff bundle` and `catalog save` let you review changes and transfer artifacts offline.
