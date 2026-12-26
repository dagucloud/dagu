# Spec: YAML Schema

## Status

Implemented.

## Scope

This spec defines workflow YAML stream shape and root fields accepted before execution.

It validates document structure and root keys. It does not define the full behavior of each field. Later specs define field behavior.

## Goal

Define the YAML file shape accepted by a Dagu data-plane runner.

The file may contain one DAG document or several DAG documents separated by `---`. The first document is the entrypoint. Later documents are local sub-DAGs available to the entrypoint.

## Input

Input is one YAML file.

Rules:

- The file must contain at least one non-empty YAML document.
- Documents may be separated with YAML `---`.
- Empty documents are invalid.
- The first document is the entrypoint DAG.
- Later documents define local sub-DAGs.

Minimal valid workflow:

```yaml
steps:
  - name: say-hello
    run: echo hello
```

## Command

Validation command:

```sh
dagu validate <DAG file, DAG name, or directory>...
```

Rules:

- The command takes one or more arguments. Each one selects files to validate.
- A file argument selects that file.
- A directory argument is read as a DAGs directory. It selects the DAG files
  that DAG discovery finds in it with the `dag_discovery` settings of the
  loaded configuration, the files the server loads as DAGs: files whose
  names end in `.yaml` or `.yml` and are not test files, only at its top
  unless `dag_discovery.recursive` is on. With `dag_discovery.recursive`,
  discovery skips directories whose names start with `.`, the directories
  that `dag_discovery.skip_directories` names, the directories `workspaces`
  and `skills` directly under it (also `Skills` where a file system that
  ignores case serves it for `skills`), and a nested namespace DAG directory or
  library. A file symbolic link is selected as `dag_discovery.symlinks`
  allows, and a link whose target is gone is judged by where its target path
  points. The base config of the namespace whose DAG directory holds a file is
  not selected. A directory argument may be a symbolic link to a directory.
  A directory or file in it that discovery cannot read is an invalid
  argument.
  These are the rules by which `dagu test` selects DAG files
  ([Spec 101](101-workflow-tests.md)), so both commands agree on which files
  under a directory are DAGs. A file argument is validated as given,
  wherever it lies.
- A directory argument also selects the child DAG files that its selected
  files call, and the ones those call, also in a directory that DAG
  discovery leaves out, by the rules of DAGs without tests in
  [Spec 101](101-workflow-tests.md). A child file that cannot be read is an
  error of the file that calls it: `step <step>: child DAG <name>: <error>`.
  A file argument does not select the child DAGs it calls, also when
  another selected file calls it, unless a directory argument also selects
  that file.
- A directory argument in which no DAG file is found is an invalid argument,
  so a mistyped path does not pass. The error names the directory:
  `workflows/ has no DAG file`.
- An argument that is not an existing path is a DAG name. It resolves in the
  DAGs directory of the loaded configuration, with `.yaml` appended unless the
  name ends in `.yaml` or `.yml`. A name that resolves to no file is selected
  and reported as an invalid file, as a missing file argument is.
- A test file is a file whose name ends in `.test.yaml` or `.test.yml`. It is
  not a DAG. A test file argument is an invalid argument, and its error names
  it as a test file: `release.test.yaml: a test file is not a DAG; run it with
  dagu test`.
- A file that more than one argument selects is validated once, also when the
  arguments reach it through a symbolic link or a name that differs only in
  case.
- Files are validated in lexicographic order of their paths, with `/` as the
  separator, and then the child DAG files in the order they are found.
- Every selected file is validated, even after one is invalid.
- A file in a namespace's DAG directory is validated with that namespace's base
  config, as it runs ([Spec 102](102-namespaces.md)).
- The command validates the YAML stream and the root fields listed in this spec.
- The command must not execute steps.
- The command does not validate behavior owned by later specs except where those specs explicitly extend validation.

Output:

```text
$ dagu validate workflows/
ERROR  workflows/cleanup.yaml: Step "backup": unknown field "depnds". Did you mean "depends"?
WARN   workflows/legacy.yaml: Step "fetch": command is deprecated. Use run.

DAGs: 4 valid, 1 invalid, 1 with warnings
```

| Condition | Exit code | Stdout | Stderr |
| --- | --- | --- | --- |
| Every selected file is valid | `0` | Empty. | Empty, or warnings, notes, and the summary. |
| A selected file is invalid | `1` | Empty. | One line for each error of each invalid file, the warnings and notes of the valid ones, and the summary. |
| The arguments are invalid | `2` | Empty. | The error. No file is validated. |

Rules:

- Each finding is a line on stderr that starts with a label in a column
  seven characters wide, then `<file>: `, then its message:
  - `ERROR  <file>: <error>` for each error of an invalid file;
  - `WARN   <file>: <warning>` for each warning of a valid file;
  - `NOTE   <file>: <note>` for each note of a valid file.
- `<file>` is the file argument as given, or the path under a directory
  argument. For a DAG name it is the name or the file the name resolved to.
  For a child DAG file below the directory of the file that calls it, it is
  the caller's directory as named joined with the child's path below it,
  such as `workflows/etl/daily.yaml`; for a child elsewhere it is its
  absolute path.
- A DAG name that finds no file in the DAGs directory is an invalid file:
  `no workflow named <name> exists in <dags_dir>. Did you mean "<near>"? Run
  "dagu ls" to list workflows`. `<near>` is an argument that finds the DAG
  whose name, or whose file's name, is closest to `<name>` by the rule for an
  unknown field below, and `, which defines <dag>` follows it when it is not
  that name. The question is left out when no DAG is that close. For the name
  of a DAG whose file has another name, the error names that file instead. A
  path that finds no file is reported as a workflow file that does not exist.
  `dagu start`, and every other command that loads the DAG it is given, fails
  with the same text.
- An error or warning whose text spans lines continues on lines indented by
  seven spaces, so they align with `<file>`, without blank lines.
- Validation failures must not print command usage text.
- A file has one warning for each deprecated construct it uses, which names
  the construct and its replacement:
  `Step "fetch": command is deprecated. Use run.` The construct is named by
  where it is: `Step "<step>"` for a step, `handler_on.<event>` for a
  handler, and `DAG` for a root field. `<step>` is the step's `id`, else its
  `name`, else its position in `steps` counted from 1. A construct in a
  later document is followed by ` of DAG "<name>"`.
- A file also warns when it is a library DAG with a schedule, which never
  starts a run, and for each value-reference notice of the defect class
  ([Spec 003](003-value-resolution.md)). A value-reference notice ends with
  its reason: `<message> (reason: <reason>).`
- A note is a value-reference notice of the runtime-only class, written with
  `--show-unresolved`, or an inferred dependency of
  [Spec 007](007-value-resolution-steps.md), written with `-v`
  (`--verbose`): `<producer> -> <consumer> is inferred from <field path>.`
- `--quiet` leaves out every warning and note.
- When more than one file is validated, a blank line and the summary end
  stderr: `DAGs: <valid> valid`, followed by `, <invalid> invalid` when a
  file is invalid and `, <warned> with warnings` when a file has a warning.
  `<valid>` counts the files without an error, those with a warning
  included. A single validated file has no summary, so a valid DAG with
  nothing to report writes nothing. `--quiet` leaves out the summary.

Unknown fields:

- Each key that a field does not define is an error of its own:
  `<location>: unknown field "<key>".`, followed by a hint when one
  applies. The error does not include the value of the field.
- `<location>` names the field the key is in: `Step "<step>"` for a step,
  `handler_on.<event>` for a handler, `DAG` for the root of the document,
  and the field path for another field, such as `smtp`, `defaults`, or
  `container`. A field below a step follows its step:
  `Step "backup" retry_policy`. `<step>` is as for warnings above.
- A key that an earlier version of the schema used gives its replacement:
  a camelCase key `Did you mean "<snake_case key>"?`, and a removed key a
  sentence that names what replaces it, such as
  `It is no longer supported; use "preconditions".`
- Otherwise the hint is `Did you mean "<field>"?` with the key of the field
  that is closest to `<key>` by Damerau-Levenshtein distance, counting the
  swap of two adjacent characters as one edit, when that distance is at
  most 2 and at most a third of the length of `<key>`. Of keys at the same
  distance, the first in lexicographic order is named. No hint follows when
  no key is that close, or `<key>` is longer than 255 bytes.
- In a file of one document, an error does not name the document.

Errors of a step:

- An error of a step or a handler starts with `<location>: `, unless its text
  names the step, as the error of an unknown `depends` does:
  `Step "fetch": field 'with': with.method is required`.
- A step in the body of a `foreach` follows the step that holds it:
  `Step "each" foreach: Step "fetch": unknown action "http.reqest"`.

Unknown names:

- An unknown name gets the hint of the closest name, by the rule for the
  closest field above. The hint follows the error after a period.
- An `action` that names no action is reported as
  `<location>: unknown action "<name>"`. The hint names a built-in or custom
  action: `Step "fetch": unknown action "http.reqest". Did you mean "http.request"?`
- A `type` that is the name of an action is reported as
  `<location>: unknown type "<name>". Use action: <name>`.
- A `provider` of `harness.run` that names no provider is reported as
  `<location> with: unknown provider "<name>"`.
- When `with` lacks a key that its action requires and has a key close to it,
  the error is the unknown field error of that key, not the missing key:
  `Step "fetch" with: unknown field "metod". Did you mean "method"?`
- An error of a step that `depends`, `rewind_to`, or a route names and that
  does not exist names the step or router with the reference. The hint names a
  step, by name or id, that the field can reference: for `depends`, neither
  the step itself nor one that depends on it.

A validation error that ends with the value at fault, as in `(value: <value>)`,
leaves out a value that is or holds a map, such as the `with` of a step, since
its entries can be secrets.

Color:

- `dagu validate` colors its output on stderr, and `dagu test` its text
  report on stdout ([Spec 101](101-workflow-tests.md)), only when that
  stream is a terminal, or when `FORCE_COLOR` or `CLICOLOR_FORCE` is set to
  a non-empty value other than `0` or `false`.
- `NO_COLOR` set to a non-empty value turns color off, also when
  `FORCE_COLOR` or `CLICOLOR_FORCE` is set.
- `TERM=dumb` turns off the color of a terminal. `FORCE_COLOR` or
  `CLICOLOR_FORCE` still turns color on under it.
- No CI variable, such as `GITHUB_ACTIONS`, turns color on. Piped and
  redirected output, CI logs included, has no escape sequences unless
  `FORCE_COLOR` or `CLICOLOR_FORCE` asks for them.
- Color changes no text: without its ANSI escape sequences, colored output
  is the plain output.
- `ERROR` is bold red and `WARN` bold yellow, and the rest of their lines
  keeps the default color. A `NOTE` line is dim.
- Each count of the summary is bold. Unless it is `0`, the valid count is
  green, the invalid count red, and the count with warnings yellow. The
  rest of the summary keeps the default color.

## Documents

Rules:

- The entrypoint document must not define `name`. Commands that run a DAG
  accept it and use it as the DAG name.
- Every later document must define `name`.
- Later document names identify local sub-DAGs inside the same YAML file.
- Later documents are not executed by `dagu start` unless an execution spec references them as sub-DAGs.
- DAG document names must be unique inside one YAML file.
- Every document must contain `steps`.
- `steps` must be a non-empty sequence.
- `dagu validate` rejects a file that breaks one of these rules. Loading
  accepts an entrypoint document that defines `name`, an empty document, and
  `steps` that are missing, empty, or a mapping, so DAGs written before these
  rules keep running.
- The REST API and the web editor save what loads. The MCP tool `dagu_change`
  rejects what `dagu validate` rejects, except a rule that the stored DAG
  breaks already ([Spec 022](022-mcp-change-tool.md)).

## Root fields

Root field rules:

- Root fields not listed in this spec are invalid.
- Duplicate root keys are invalid.
- Field names are case-sensitive.
- Field names use `snake_case`.
- This data-plane schema must not require scheduler, coordinator, API server, UI, auth, queue, or history behavior.

Accepted root fields:

| Field | Required | Meaning |
| --- | --- | --- |
| `name` | Entrypoint: forbidden. Later documents: required. | Local sub-DAG identifier. |
| `description` | No | Human-readable description. |
| `working_dir` | No | Default process working directory. |
| `params` | No | Workflow parameters. |
| `consts` | No | Immutable literal values. |
| `defaults` | No | Default step settings. |
| `steps` | Yes | Executable steps. |
| `outputs` | No | Named results mapped to step outputs; Spec 106. |
| `type` | No | Step scheduling mode: `graph`, `chain`, or `agent`. `controller` is a deprecated alias for `agent`. |
| `tasks` | Only with `type: agent` | Goals an Agent DAG run must satisfy. |
| `handler_on` | No | Lifecycle handler steps. A selected-steps run without a graph end step skips all but `init` (Spec 013). |
| `preconditions` | No | Workflow start conditions. |
| `retry_policy` | No | Workflow retry policy. |
| `timeout_sec` | No | Workflow timeout in seconds. |
| `delay_sec` | No | Seconds that a run waits after the start of each step before it starts the next one. The first step starts at once. |
| `max_active_steps` | No | Maximum concurrently running steps. |
| `max_clean_up_time_sec` | No | Cleanup timeout in seconds. |
| `max_output_size` | No | Maximum captured output size. |
| `container` | No | Default Docker container settings. |
| `ssh` | No | Default SSH settings. |
| `kubernetes` | No | Default Kubernetes settings. |
| `llm` | No | Default LLM settings. |
| `tools` | No | Required tool declarations. |

Each accepted field needs its own behavior spec before its behavior becomes part of conformance.

## Outputs

YAML validation happens before workflow execution.

Rules:

- If validation succeeds, the runner may continue to execution.
- If validation fails, no step may start.
- Validation success does not write workflow events, run logs, artifacts, or result files.

## Errors

Validation must fail when:

- The file is not valid YAML.
- The file contains no non-empty document.
- Any document is empty.
- Any document is missing `steps`.
- `steps` is empty.
- `steps` is not a sequence.
- The entrypoint document defines `name`.
- A later document omits `name`.
- Two DAG documents use the same `name`.
- A document contains an unknown root field, or a step or another field
  contains a key it does not define. See Unknown fields under
  [Command](#command).
- A document contains duplicate root keys.

Validation errors should identify the invalid field path when possible.

## Examples

Valid workflow with metadata:

```yaml
description: deploy service
params:
  - name: environment
    type: string
    enum: [staging, production]
    required: true
  - name: version
    type: string
    required: true
steps:
  - name: deploy
    run: ./deploy.sh ${params.environment} ${params.version}
```

Valid workflow with an inline sub-DAG:

```yaml
steps:
  - name: call-child
    action: dag.run
    with:
      dag: child

---
name: child
steps:
  - name: child-step
    run: echo child
```

Invalid unknown root field, reported as `DAG: unknown field "unknown".`:

```yaml
unknown: true
steps:
  - name: hello
    run: echo hello
```

Invalid entrypoint name:

```yaml
name: deploy
steps:
  - name: deploy
    run: ./deploy.sh
```
