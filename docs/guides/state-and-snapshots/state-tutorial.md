---
title: "Persistent State & Locks"
weight: 10
aliases:
  - "/docs/tutorials/state-tutorial/"
---

# Persistent State & Locks

Persist resolver values, parameters, and action fingerprints across runs using top-level `state` configuration (`state.enabled`, `state.load`, `state.save`) and the `state` provider so repeated executions become idempotent and previously resolved values remain consistent.

> **Reference:** Full `state` provider inputs and `scafctl state` CLI flags live in [Provider Reference: `state`](../../reference/provider-reference.md#state) and [CLI Reference: `state`](../../reference/cli-reference.md#scafctl-state).

---

## 1. How Solution State Works

When top-level `state.enabled` is `true` (or omitted, since state is active by default when configured), `scafctl` tracks execution state only at explicit `state.load` and `state.save` targets -- there is no implicit `.scafctl/state.json` fallback (without `state.load`, runs start empty; without `state.save`, nothing is persisted):

- **Parameter and resolver persistence**: Saves resolved values and parameter values according to your `state.save` targets and replays saved values across runs.
- **Immutable locks (`immutable: true`)**: Locks a resolver's first stored value permanently in state and fails subsequent runs if the resolved value drifts.
- **Parameter merging**: Replays saved parameter defaults while letting explicit `-r` overrides take precedence.
- **Action fingerprinting**: Records action input hashes so unchanged work can be detected safely.

---

## 2. Stateful Solution Example

Enable top-level `state:` in a solution (`state-demo.yaml`):

<!-- tutorial-file: operations/state/state-demo.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: state-demo
  version: 1.0.0

state:
  enabled: true
  load:
    provider: file
    inputs:
      path: "state-demo.json"
  save:
    - extends: load

spec:
  resolvers:
    username:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: "username"

    region:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: "region"
              default: "us-east-1"

    team:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: "team"
              default: "default"
~~~
<!-- /tutorial-file -->

~~~shell
scafctl run resolver -f state-demo.yaml -r username=alice -r region=eu-west-1
scafctl run resolver -f state-demo.yaml
scafctl run resolver -f state-demo.yaml -r region=us-west-2
scafctl run resolver -f state-demo.yaml -r team=platform
~~~

On the second run, saved parameters are replayed automatically unless overridden with `-r`.

---

## 3. Immutable Resolvers & Drift Protection

Mark security-sensitive or provisioning-once values (region, cluster name, database engine) with `immutable: true` so accidental edits fail fast instead of silently changing infrastructure:

<!-- tutorial-file: operations/state/state-immutable.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: state-immutable
  version: 1.0.0

state:
  enabled: true
  load:
    provider: file
    inputs:
      path: "state-immutable.json"
  save:
    - extends: load

spec:
  resolvers:
    project_id:
      type: string
      immutable: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: "project_id"

    region:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: "region"
              default: "us-east-1"
~~~
<!-- /tutorial-file -->

~~~shell
scafctl run resolver -f state-immutable.yaml -r project_id=proj-abc123 -r region=eu-west-1
~~~

If a later run resolves a different `project_id`, execution fails with an immutable conflict error unless the key is explicitly cleared (`scafctl state delete --force project_id -f state-immutable.json`).

---

## 4. Dynamic State Paths

Compute state paths dynamically using templates (for per-project or per-environment state isolation):

<!-- tutorial-file: operations/state/state-dynamic.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: state-dynamic
  version: 1.0.0

state:
  enabled: true
  load:
    provider: file
    inputs:
      path:
        tmpl: "deploy/{{ .__params.project }}.json"
  save:
    - extends: load

spec:
  resolvers:
    project:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: "project"

    region:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: "region"
              default: "us-east-1"
~~~
<!-- /tutorial-file -->

~~~shell
scafctl run resolver -f state-dynamic.yaml -r project=frontend -r region=us-west-2
scafctl run resolver -f state-dynamic.yaml -r project=backend -r region=eu-west-1
~~~

---

## 5. Save Targets & `extends: load`

Configure multiple `state.save` targets (`format: full` and `format: intent`) alongside `state.load` (`extends: load`), or read a saved key inside a resolver using the read-only `state` provider (`operation: get`):

<!-- tutorial-file: operations/state/deploy-app.yaml -->
~~~yaml
apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: deploy-app
  version: 1.0.0

state:
  enabled: true
  load:
    provider: file
    inputs:
      path: ".scafctl/state.json"
  save:
    - extends: load                       # full document back to the load file
    - provider: file
      format: intent
      inputs:
        path: "intent/sandbox.json"

spec:
  resolvers:
    app_name:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: "app_name"

    cluster_id:
      type: string
      immutable: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: "cluster_id"
~~~
<!-- /tutorial-file -->

~~~shell
scafctl run resolver -f deploy-app.yaml -r app_name=my-app -r cluster_id=cls-001
scafctl run resolver -f deploy-app.yaml --state-file intent/sandbox.json --state-output replayed-state.json --allow-missing-locks
~~~

---

## 6. Managing State via CLI

Inspect, update, or reset saved state keys and fingerprints directly from the CLI (pass mandatory `-f` / `--path` pointing at your state file):

~~~shell
# Inspect stored keys, types, and immutability
scafctl state show --path state-demo.json
scafctl state get username -f state-demo.json
scafctl state list --path state-demo.json
scafctl state fingerprints --path state-demo.json

# Set or delete an individual key
scafctl state set region us-east-1 --immutable -f state-demo.json
scafctl state delete username -f state-demo.json

# Clear all state or only action fingerprints
scafctl state clear --fingerprints-only --yes -f state-demo.json
scafctl state clear --yes -f state-demo.json
~~~

---

## 7. Migrating from Legacy `state.backend`

Solutions written against older pre-release `state.backend` blocks should migrate directly to top-level `state` settings:

| Legacy Field | Current Field |
| --- | --- |
| `state.backend.type: file` | `state.load.provider: file` and `state.save[].provider: file` (or `extends: load`) |
| `state.backend.path` | `state.load.inputs.path` / `state.save[].inputs.path` |
| `state.backend.locking` | Automatic advisory file locks (handled by the `file` state provider) |

## Next Steps

- [Provider Reference: `state`](../../reference/provider-reference.md#state)
- [Execution Snapshots](snapshots-tutorial.md)
- [Solution Diff](soldiff-tutorial.md)
