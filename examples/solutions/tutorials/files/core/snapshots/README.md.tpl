# Execution Snapshots

This lab folder contains solutions for capturing, inspecting, redacting, and diffing execution snapshots.

## Files

- `basic-snapshot.yaml`: Multi-resolver solution for capturing and inspecting snapshots.
- `snapshot-diff.yaml`: Parameterized solution for comparing staging and production snapshots.
- `redacted-snapshot.yaml`: Solution with `sensitive: true` resolvers for `--redact` snapshots.

## Capture, Inspect, and Diff

~~~{{ .shell }}
# Goal: capture a resolver snapshot and inspect it in summary, detail, graph, and TUI views
{{ .bin }} render solution -f basic-snapshot.yaml --snapshot --snapshot-file snapshot.json
{{ .bin }} get snapshot snapshot.json
{{ .bin }} get snapshot snapshot.json --detail
{{ .bin }} get snapshot snapshot.json -o graph
{{ .bin }} get snapshot snapshot.json -i

# Goal: capture staging vs prod snapshots and compare structural differences
{{ .bin }} render solution -f snapshot-diff.yaml -r env=staging --snapshot --snapshot-file snap-staging.json
{{ .bin }} render solution -f snapshot-diff.yaml -r env=production --snapshot --snapshot-file snap-prod.json
{{ .bin }} diff snapshot snap-staging.json snap-prod.json --ignore-fields duration,providerCalls --ignore-unchanged
{{ .bin }} diff snapshot snap-staging.json snap-prod.json --ignore-fields duration,providerCalls --ignore-unchanged -i

# Goal: capture a redacted snapshot where sensitive: true values stay masked even in JSON
{{ .bin }} render solution -f redacted-snapshot.yaml --snapshot --snapshot-file redacted.json --redact
{{ .bin }} get snapshot redacted.json -o json
~~~

Takeaway: Snapshots preserve resolver outputs and timing for offline inspection, `diff snapshot` comparison, and `--redact`-safe sharing.
