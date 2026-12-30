# Solution Diff

This lab folder contains two versions of a solution file (`solution-v1.yaml` and `solution-v2.yaml`) for comparing structural differences with `{{ .bin }} diff solution`.

## Files

- `solution-v1.yaml`: Baseline version (`1.0.0`) with 3 resolvers and 1 action.
- `solution-v2.yaml`: Updated version (`2.0.0`) scaling replicas, adding `health_check_url`, and adding `verify`.

## Compare Solutions

~~~{{ .shell }}
# Goal: compare solution-v1.yaml and solution-v2.yaml in static, interactive, JSON, and YAML views
{{ .bin }} diff solution -f solution-v1.yaml -f solution-v2.yaml
{{ .bin }} diff solution -f solution-v1.yaml -f solution-v2.yaml -i
{{ .bin }} diff solution -f solution-v1.yaml -f solution-v2.yaml -o json
{{ .bin }} diff solution -f solution-v1.yaml -f solution-v2.yaml -o yaml
~~~

Takeaway: `diff solution` highlights added, removed, and modified resolvers and actions structurally rather than as raw text lines.
