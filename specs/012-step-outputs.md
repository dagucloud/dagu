# Spec 012: Step Outputs

## Scope

This spec defines the step-level top-level `outputs` field, `DAGU_OUTPUT_FILE`, and output publication.

The field shape is:

```yaml
steps:
  - id: build
    outputs:
      - name: image_tag
```

It does not define the existing singular `output` field, `stdout.outputs`, `outputs.write`, or the `outputs` schema in `dagu-action.yaml`.

Object-form `output`, `stdout.outputs`, `outputs.write`, and the `outputs` schema in `dagu-action.yaml` publish named outputs of their own, and Spec 007 defines how references read them. String-form `output: VAR` captures a variable rather than a named step output, so Spec 007 does not read it, and the rules below about failed attempts do not govern it: the variable is set from the attempt's stdout even when the step fails, which Spec 018 relies on for the aggregate of a `foreach` whose items partly failed.

The root-level `outputs` field, which maps named DAG results to outputs of steps, is defined by [Spec 106: DAG Outputs](106-dag-outputs.md). It does not change the behavior in this spec.

Value-resolution references to published outputs are defined by [Spec 007](007-value-resolution-steps.md).

## Goal

Define a file-based way for a step to publish named values for later steps.

The producing step writes records, or one JSON object, to `DAGU_OUTPUT_FILE`. Dagu parses that file after the step succeeds. Later steps read the values through value resolution.

## Input

Input is a workflow YAML file accepted by the YAML schema spec.

Step output validation extends:

```sh
dagu validate <path/to/dag_file>
```

Workflow execution uses:

```sh
dagu start <path/to/dag_file>
```

Rules:

- Validation checks output declarations.
- Validation must not execute steps.

Example:

```yaml
steps:
  - id: build
    run: |
      printf 'image_tag=v1.2.3\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image_tag
```

## Output declarations

`outputs` is an optional step field. It lists the outputs that the step publishes, and Dagu checks the output file against it. A step without `outputs` publishes every name that it writes.

Rules:

- When present, `outputs` must be a non-empty sequence.
- A step with `outputs` must define `id`.
- Output names must be unique inside one step.
- Unknown output item fields are invalid.

Output item fields:

| Field | Required | Rules |
| --- | --- | --- |
| `name` | Yes | Must match `^[A-Za-z][A-Za-z0-9_]*$`. |
| `type` | No | Must be `string` or `json` when present. Defaults to `string`. |
| `display` | No | Must be `link` when present, and is only valid for string value outputs. |
| `schema` | No | An inline JSON Schema object the value must match. Not valid with `path`. |

`schema` checks the decoded value of a `json` output and the text of a `string` output. The schema of a `string` output must allow a string. Values set through any channel are checked, including outputs supplied by hand and outputs of a mocked step. `output_schema` is separate and still checks stdout.

`display: link` is an explicit presentation hint, not a new output type. It does not change publication or value resolution. The value must be the full URL supplied by the step. The run inspector uses the executed declaration and offers a link only for complete, unmasked absolute HTTP(S) URLs without credentials; all other values stay text. Copying continues to copy the value. No output is linked automatically.

## Output reference inputs

Value-resolution references to step outputs use the published output names from this spec.

Rules:

- Output names are scoped to the producing step.
- Step outputs are scoped to one DAG document.
- Inline sub-DAG documents have independent output scopes.
- Reference syntax, escaping, dependency requirements, passive notices, and runtime lookup behavior are defined by [Spec 007](007-value-resolution-steps.md).
- Unsupported `${...}` text outside Dagu-owned reference forms is preserved silently by [Spec 003: Value Resolution and Field Evaluation](003-value-resolution.md).

## Output file lifecycle

For each step attempt, Dagu creates an empty output file before the executor starts.

Rules:

- Dagu exposes the output file path to the executor as `DAGU_OUTPUT_FILE`.
- Executor specs define how each executor receives `DAGU_OUTPUT_FILE`.
- A program that cannot open this file, such as one in a container, in a Pod, or on another host, gets a file of its own where it runs; over SSH, only in a step that declares `outputs` ([Spec 042](042-ssh-run.md#output-file)). `DAGU_OUTPUT_FILE` names that file to the program. After the program succeeds, Dagu copies it to the output file.
- When Dagu cannot create or read the file where the program runs, a step that declares `outputs` fails with the reason. Any other step goes on, with a warning in the log of the run.
- Dagu must not read stdout, stderr, or logs as step outputs.
- Dagu parses the output file only after the executor exits successfully.
- If the executor fails, aborts, or times out, Dagu does not publish outputs from that attempt.
- If output parsing fails, the attempt fails.
- Normal retry behavior may retry the failed attempt.
- Failed attempts publish no outputs.
- Only the attempt that makes the step successful publishes outputs.
- Each retry attempt receives a new empty output file.

## Output file format

Dagu parses the output file as UTF-8 text. Invalid UTF-8 fails output parsing.

A file that starts with `{` holds one JSON object. Any other file holds records.

### JSON object

Rules:

- The file holds one JSON object ([RFC 8259](https://www.rfc-editor.org/rfc/rfc8259)). Whitespace may follow it.
- Each member is an output. Its name is the output name.
- A name must appear only once. A duplicate name fails output parsing.
- Text that is not one valid JSON object fails output parsing.

Example:

```json
{"version": "v1.2.3", "replicas": 3, "tags": ["v1", "latest"]}
```

### Records

Line endings are normalized to `\n` before parsing.

Record formats:

| Format | Syntax | Value |
| --- | --- | --- |
| Single-line | `name=value` | Text after the first `=`. The line ending is not part of the value. Empty values are valid. |
| Multi-line | `name<<DELIMITER`, value lines, then a closing `DELIMITER` line. | Text between the line ending after the opening record and the line ending before the delimiter line. |

Single-line rules:

- The output name is the text before the first `=`.
- The output value is the text after the first `=`.
- The line ending is not part of the value.
- Empty values are valid.

Multi-line rules:

- The delimiter must match `[A-Za-z_][A-Za-z0-9_]*`.
- The delimiter line must match the delimiter exactly.
- The delimiter line ending is not part of the value.
- An unclosed multi-line record fails output parsing.

Record validation rules:

- An empty line outside a multi-line value is invalid.

### Output names

Rules for both formats:

- A step with `outputs` must emit each declared output exactly once.
- A step with `outputs` must not emit any other name. An undeclared emitted output fails output parsing.
- A step without `outputs` publishes each name that it emits.
- A duplicate emitted output fails output parsing.

## Output values

Type behavior:

| Type | Behavior |
| --- | --- |
| `string` | Stored as emitted text after line ending normalization. |
| `json` | Must parse as JSON. Any JSON value is valid: object, array, string, number, boolean, or null. |

A declared output from a JSON object gets text:

| Type | Text |
| --- | --- |
| `string` | The content of a JSON string. Any other value gives its JSON text. `3` gives `3`. |
| `json` | The JSON text of the value, without whitespace between its tokens. `"api"` keeps its quotes. |

An output of a step without `outputs` has no type:

- A record publishes its text.
- A member of a JSON object publishes its JSON value. A number stays a number, and an object stays an object.

Rules:

- Invalid JSON fails output parsing.
- A value that does not match the output's `schema` fails output parsing. The error names the output and does not include its value.
- A JSON output reference inserts the emitted JSON text after line ending normalization.
- If `max_output_size` is specified, output file content larger than that many bytes fails output parsing.

## Outputs

After successful parsing, Dagu publishes the step outputs for later value resolution.
If the output file and a capture of stdout, such as `stdout.outputs`, publish the same name, the value from the output file wins.

Published reference form:

```text
${steps.step_id.outputs.output_name}
```

The published reference form must be unescaped to resolve.
Escaped `\${steps.step_id.outputs.output_name}` is literal string content under Spec 003 and Spec 007.

Step outputs are not stdout, stderr, logs, artifacts, or durable result storage. This spec does not define how the published values are stored on disk.

## Errors

Validation must fail when:

- `outputs` has an invalid shape.
- An output item omits `name`.
- An output `name` has invalid syntax.
- One step declares the same output name more than once.
- An output item contains an unknown field.
- An output item uses an invalid `type`.
- A step declares `outputs` but has no `id`.
- An output `schema` is not an inline JSON Schema object, or is not a valid schema.
- An output declares both `schema` and `path`.
- The `schema` of a `string` output does not allow a string.

Runtime output parsing must fail when:

- The output file is not valid UTF-8.
- The output file syntax is invalid.
- The output file starts with `{` but is not one valid JSON object.
- A declared output is missing.
- A step with `outputs` emits an undeclared output.
- The output file emits the same output more than once.
- A `json` output emits invalid JSON.
- An output value does not match its `schema`.

An error never shows the value of an output.

## Examples

Valid string output:

```yaml
steps:
  - id: build
    run: |
      printf 'image_tag=v1.2.3\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image_tag

  - id: deploy
    depends: build
    env:
      IMAGE_TAG: ${steps.build.outputs.image_tag}
    run: ./deploy.sh "$IMAGE_TAG"
```

Valid JSON output:

```yaml
steps:
  - id: inspect
    run: |
      cat >> "$DAGU_OUTPUT_FILE" <<'EOF'
      metadata<<JSON
      {"image":"api","tag":"v1.2.3"}
      JSON
      EOF
    outputs:
      - name: metadata
        type: json

  - id: print
    env:
      - METADATA: ${steps.inspect.outputs.metadata}
    run: printf '%s\n' "$METADATA"
```

Valid JSON object from a step without `outputs`:

```yaml
steps:
  - id: build
    run: ./build --json > "$DAGU_OUTPUT_FILE"

  - id: deploy
    run: ./deploy.sh "${steps.build.outputs.version}"
```

`build` can log anything. `deploy` waits for `build` and gets the value of `version`.
Only a run knows the names of `build`, so `dagu validate` does not warn about the reference. When `build` does not
write `version`, `deploy` fails before it starts ([Spec 007](007-value-resolution-steps.md#outputs-without-a-value)).

Runtime failure because stdout is not a step output:

```yaml
steps:
  - id: build
    run: echo image_tag=v1.2.3
    outputs:
      - name: image_tag
```

Undeclared output reference:

`dagu validate` warns about the reference.
In a run, `build` succeeds without the output, so `deploy` fails before it starts
([Spec 007](007-value-resolution-steps.md#outputs-without-a-value)).

```yaml
steps:
  - id: build
    run: printf 'image=v1.2.3\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image
  - id: deploy
    depends: build
    run: ./deploy.sh '${steps.build.outputs.image_tag}'
```

Inferred dependency without `depends`:

```yaml
steps:
  - id: build
    run: |
      printf 'image_tag=v1.2.3\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image_tag
  - id: deploy
    env:
      - IMAGE_TAG: ${steps.build.outputs.image_tag}
    run: ./deploy.sh "$IMAGE_TAG"
```
