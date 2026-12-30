# Parameter UI Schema

This lab folder contains a parameter-rich service provisioner solution, UI override hints, and a sample parameter payload for `{{ .bin }} get schema` and `{{ .bin }} validate schema`.

## Files

- `ui-schema.yaml`: Service provisioner solution with typed, validated, and sensitive parameters plus explicit `deploy` action.
- `ui-schema-overrides.yaml`: UI widget and ordering overrides (`ui:order`, `ui:widget`, `ui:props`).
- `params.yaml`: Sample parameter payload conforming to the generated JSON Schema.

## Generate and Validate Schemas

~~~{{ .shell }}
# Goal: inspect generated parameter schemas in human, JSON, action-scoped, and overridden views
{{ .bin }} get schema -f ui-schema.yaml
{{ .bin }} get schema -f ui-schema.yaml -o json
{{ .bin }} get schema -f ui-schema.yaml --action deploy -o json
{{ .bin }} get schema -f ui-schema.yaml --override-file ui-schema-overrides.yaml -o json

# Goal: export the JSON Schema to disk and validate params.yaml against it
{{ .bin }} get schema -f ui-schema.yaml --output-file params.schema.json
{{ .bin }} validate schema --schema params.schema.json --data params.yaml

# Goal: explore the schema and run the solution or action using interactive parameter prompts
{{ .bin }} get schema -f ui-schema.yaml -i
{{ .bin }} run solution -f ui-schema.yaml --interactive-params
{{ .bin }} run action deploy -f ui-schema.yaml --interactive-params
~~~

Takeaway: `get schema` derives JSON Schemas and interactive form definitions directly from your solution's parameter resolvers and validation rules.
