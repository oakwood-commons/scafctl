# State Persistence

This lab folder contains runnable solutions for parameter replay, immutable locking, dynamic state paths, and dual full/intent save targets.

## Files

- `state-demo.yaml`: Parameter persistence and merging across runs (`state-demo.json`).
- `state-immutable.yaml`: Locking an `immutable: true` resolver value (`state-immutable.json`).
- `state-dynamic.yaml`: Per-project state paths using Go templates (`deploy/<project>.json`).
- `deploy-app.yaml`: Dual save targets writing full local state (`.scafctl/state.json`) and a lean intent file (`intent/sandbox.json`).

## Parameter Replay and Merging

~~~{{ .shell }}
# Goal: Persist parameters on first run, replay without `-r`, and merge selective overrides incrementally.
{{ .bin }} run resolver -f state-demo.yaml -r username=alice -r region=eu-west-1
{{ .bin }} run resolver -f state-demo.yaml
{{ .bin }} run resolver -f state-demo.yaml -r region=us-west-2
{{ .bin }} run resolver -f state-demo.yaml -r team=platform
~~~

Takeaway: Saved state remembers prior parameters across runs while allowing targeted flag overrides.

## Inspect and Manage State Files

~~~{{ .shell }}
# Goal: List, inspect, read, update, and clear individual keys in a persisted state file.
{{ .bin }} state list --path state-demo.json
{{ .bin }} state show --path state-demo.json
{{ .bin }} state get username -f state-demo.json
{{ .bin }} state set username bob -f state-demo.json
{{ .bin }} state clear --path state-demo.json --yes
~~~

Takeaway: The `state` command group lets you audit and surgically repair persisted inputs without editing JSON by hand.

## Immutable Resolvers and Dynamic Paths

~~~{{ .shell }}
# Goal: Enforce `immutable: true` locks across runs and isolate state per project via template paths.
{{ .bin }} run resolver -f state-immutable.yaml -r project_id=proj-abc123 -r region=eu-west-1
{{ .bin }} state delete --force project_id -f state-immutable.json

{{ .bin }} run resolver -f state-dynamic.yaml -r project=frontend -r region=us-west-2
{{ .bin }} run resolver -f state-dynamic.yaml -r project=backend -r region=eu-west-1
~~~

Takeaway: Immutable locks protect fixed identifiers until explicitly deleted, while dynamic paths isolate independent environments.

## Multiple Save Targets and Intent Replay

~~~{{ .shell }}
# Goal: Write both full local state and a lean intent manifest, then replay deployment from the intent file.
{{ .bin }} run resolver -f deploy-app.yaml -r app_name=my-app -r cluster_id=cls-001
{{ .bin }} run resolver -f deploy-app.yaml --state-file intent/sandbox.json --state-output replayed-state.json --allow-missing-locks
~~~

Takeaway: Dual save targets let you commit concise intent files to Git while keeping full runtime state local.
