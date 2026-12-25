# Spec: MCP Change Tool

Status: Implemented.

## Scope

This spec defines the `dagu_change` MCP tool-call contract: input fields,
preview behavior, apply behavior, successful output, resource links, mutation
effects, and tool-level errors.

This spec does not define the MCP endpoint, authentication, API-key surfaces,
`dagu://` URI grammar, DAG YAML language semantics, `dagu_read`,
`dagu_execute`, prompts, subscriptions, Web UI behavior, storage internals,
or MCP SDK internals.

Related specs:

- [020: MCP Server](020-mcp-server.md) defines the MCP endpoint,
  authentication, and `dagu://` resource URI model used by this tool.
- [021: MCP Read Tool](021-mcp-read-tool.md) defines how clients read the DAG
  spec resource linked from this tool.

## Goal

`dagu_change` gives MCP clients one safe way to validate a DAG YAML change
before writing it. Preview is the default behavior. Apply is explicit and
writes only after the same validation succeeds.

## Behavior

### Tool Identity

Rules:

- The tool name is `dagu_change`.
- This spec defines DAG YAML upsert and the changes of
  [Skill Changes](#skill-changes).
- A preview call must not create, update, delete, start, enqueue, retry, or
  stop any DAG or DAG run.
- An apply call may create or update one stored DAG, or change one skill,
  only when validation succeeds.
- Audit, metrics, logging, and transport side effects are allowed.

### Input

Tool input is a JSON object. Fields that neither this table nor
[Namespaces](#namespaces) names fail with `invalid_tool_input`.

| Field | Type | Required rule | Meaning |
| --- | --- | --- | --- |
| `mode` | string | Optional. Defaults to `preview`. | Change execution mode. Supported values are `preview` and `apply`. |
| `type` | string | Optional. Defaults to `upsert_dag`. | Change type: `upsert_dag`, or a type of [Skill Changes](#skill-changes). |
| `name` | string | Required. | Target DAG name, or the skill name of a skill change. |
| `spec` | string | Required for `upsert_dag`. | DAG YAML document to validate and optionally store. |
| `path` | string | As [Skill Changes](#skill-changes) states. | Path of a file of the skill. |
| `content` | string | As [Skill Changes](#skill-changes) states. | Whole text of the file the change writes. |

Rules:

- Supported fields, when present and not `null`, must be strings.
- `null` is treated as absent.
- `mode`, `type`, and `name` are trimmed of leading and trailing whitespace
  before validation.
- `spec` is not trimmed or normalized. It fails only when it is empty or all
  whitespace.
- Supported values are case-sensitive.
- A missing or empty `name` fails with `invalid_tool_input`.
- A missing or all-whitespace `spec` fails with `invalid_tool_input`.
- An unsupported `mode` fails with `unsupported_change_mode`.
- An unsupported `type` fails with `unsupported_change_type`.

### Change Type

`upsert_dag` validates a DAG YAML document for the supplied DAG name.

Rules:

- Validation gives the errors of `dagu validate`
  ([Spec 002](002-yaml-schema.md)) for the same YAML on the server's
  configuration, also those that the REST API and the web editor do not
  refuse: an entrypoint document that defines `name`, an empty document,
  `steps` that are missing or no sequence, and, with
  `ai.require_connections`, a model step with no model connection
  ([Spec 093](093-model-connections.md)).
- A stored DAG that breaks a rule of
  [Spec 002](002-yaml-schema.md) "Documents" may be running, so an edit that
  leaves the breach in place is valid and gets a warning. A breach that the
  stored DAG does not have is an error.
- The `name` of an entrypoint document is such a breach when the edit keeps
  its value. A `name` on a new DAG, a `name` added to a stored DAG, and a
  changed value are errors. When the stored file is not valid YAML, its `name`
  is unknown, and any `name` gets the warning.
- An edit that drops a stored `name` that differs from the DAG's file name is
  valid and gets a warning: it changes the DAG's name, and the run history,
  the DAG-scoped state ([Spec 068](068-state.md)), and the default queue stay
  under the old one.
- One error of `dagu validate` is not given: a `dag.run` target that is the
  path of another namespace's DAG file ([Spec 102](102-namespaces.md)), since
  it would tell the caller which files another namespace has.
- A validation failure is not a tool-level error.
- When validation fails, the tool returns a successful MCP tool result with
  `valid=false`, `applied=false`, and validation errors in the structured
  output.
- This spec defines the MCP tool contract. The DAG YAML fields and validation
  rules are owned by the DAG YAML specs.

### Preview Mode

Rules:

- `mode=preview` validates the supplied DAG YAML and returns the validation
  result.
- `mode=preview` must not write the DAG even when validation succeeds.
- `mode=preview` must not write the DAG when validation fails.
- `applied` is `false` in preview output.
- `created` and `updated` are omitted in preview output.

### Apply Mode

Rules:

- `mode=apply` validates the supplied DAG YAML before writing.
- If validation fails, the call must not write the DAG and returns
  `valid=false` with `applied=false`.
- If validation succeeds and no stored DAG exists for `name`, the call creates
  the DAG and returns `created=true`, `updated=false`, and `applied=true`.
- If validation succeeds and a stored DAG exists for `name`, the call updates
  that DAG and returns `created=false`, `updated=true`, and `applied=true`.
- A successful apply affects only the DAG identified by `name`.
- A successful apply must not start, enqueue, retry, or stop a DAG run.

### Skill Changes

A skill change changes a skill of the skills directory of
[Spec 096](096-skills.md) through its HTTP API, with the same role and the
same rules. An apply of a valid change by a caller below the developer
role fails with `unauthorized`; a change whose content fails a check gives
`valid=false` first, as below.

| Type | Required fields | Apply |
| --- | --- | --- |
| `upsert_skill` | `name`, `content` | Writes `content` as the `SKILL.md` of the skill, which creates a missing skill. |
| `upsert_skill_file` | `name`, `path`, `content` | Writes `content` as the file `path` of an existing skill, under `references/`, `assets/`, or `scripts/`. |
| `delete_skill_file` | `name`, `path` | Deletes the file `path` of a skill, or an entry at `path` that breaks the layout. `SKILL.md` is not deleted alone. |
| `delete_skill` | `name` | Deletes the skill with every file. |

Rules:

- A skill change takes `mode`, `type`, and the fields of its row. Another
  field fails with `invalid_tool_input`. `content` is not trimmed, and empty
  `content` is allowed.
- `name` is the name of a skill folder: no path separator, no leading dot,
  and 255 bytes at most. A `path` outside the layout of Spec 096, and
  `SKILL.md` as the `path` of `upsert_skill_file` or `delete_skill_file`,
  fail with `invalid_tool_input`.
- An upsert checks `content` as a write of the HTTP API does: its size, its
  encoding, for `SKILL.md` the Agent Skills format, and the number and the
  total size of the files of the skill after the write. A failed check is
  not a tool-level error: the result has `valid=false` and `applied=false`,
  and nothing is written.
- Preview reads the skill and writes nothing. A change of a skill that does
  not exist, other than `upsert_skill`, fails with `resource_not_found`,
  and so does a `delete_skill_file` of an entry the skill lacks. A
  `delete_skill_file` of a folder of the layout fails with
  `invalid_tool_input`. Preview and apply give these answers alike.
- Apply writes only while the skill has the version the call read. A
  change of the skill in between fails with `conflict`.

Structured output has `mode`, `type`, `skillName`, `valid`, `applied`, and
`references`, as for `upsert_dag`, and these fields:

| Field | Present when | Shape |
| --- | --- | --- |
| `path` | The change names a file. | The file path. |
| `created`, `updated` | An upsert. | Booleans: the file did not exist, or did. |
| `errors`, `warnings` | An upsert. | Arrays of the issues of `content`. An issue has `severity`, `rule`, and `message` strings, and `file` when one file has it. `errors` is empty when `valid=true`. |
| `skill` | An apply that writes or deletes a file. | The skill after the change: `hash` string, `valid` boolean, and `errors` and `warnings` arrays of issues. A step refuses a skill that is not valid. |

A skill change returns no resource link, and its error object carries
`skillName` in place of `dagName` and `dagUri`.

### Output

A successful MCP tool result has one text content item and structured output.

Text content is mode and validation dependent:

| Condition | Text |
| --- | --- |
| Validation failed. | `DAG spec is not valid; no changes were applied.` |
| Preview validation succeeded. | `DAG spec is valid. Re-run with mode=apply to write it.` |
| Apply validation succeeded and the DAG was written. | `DAG change applied.` |

When the output has `warnings`, the text goes on with a blank line, the line
`Warnings:`, and one line `- <message>` for each warning, since some clients
show only the text.

Structured output has this top-level envelope:

```json
{
  "mode": "preview",
  "type": "upsert_dag",
  "dagName": "nightly-report",
  "valid": true,
  "errors": [],
  "applied": false,
  "dag": {},
  "dagUri": "dagu://dags/nightly-report/spec",
  "references": [
    "dagu://reference/authoring",
    "dagu://reference/tools",
    "dagu://reference/notifications"
  ]
}
```

Required fields:

| Field | Required shape |
| --- | --- |
| `mode` | Effective mode: `preview` or `apply`. |
| `type` | Effective type: `upsert_dag`. |
| `dagName` | Effective DAG name. |
| `valid` | Boolean validation result. |
| `errors` | Array of validation errors. Empty when `valid=true`. |
| `applied` | Boolean. `true` only when the DAG was written. |
| `dagUri` | Canonical `dagu://dags/{name}/spec` URI for the target DAG. |
| `references` | Exactly `dagu://reference/authoring`, `dagu://reference/tools`, and `dagu://reference/notifications`; order is not normative. |

Conditional fields:

| Field | Required when |
| --- | --- |
| `dag` | Validation succeeds and Dagu can return a normalized DAG model. |
| `created` | `applied=true`. |
| `updated` | `applied=true`. |
| `warnings` | `valid=true` and the DAG has a warning, in preview and apply alike. |

`warnings` is an array of objects, each with a `code` and a `message` string.
A warning neither makes the DAG invalid nor stops an apply. A `message` is
reported once.

| `code` | Warning |
| --- | --- |
| `deprecated_syntax` | Deprecated syntax, as `dagu validate` reports it ([Spec 002](002-yaml-schema.md)). |
| The reason of the notice, such as `unknown_step_id` | A value reference of the defect class ([Spec 003](003-value-resolution.md)). A runtime-only reference is not a warning. |
| `warning` | Another warning that loading the DAG gives, a schedule on a library DAG ([Spec 102](102-namespaces.md)), a breach that the stored DAG has already, or a dropped `name`, as [Change Type](#change-type) states. |
| `host`, `connection` | A problem that depends on the server, such as a command its host lacks or a connection that does not exist. |
| `profile_scoped_schedule_requires_default` | Schedules that run only under a matching default profile. `profiles` is the sorted array of their profile names. |

Implementations may add fields inside the structured output. Conformance tests
must not require absence of additional fields.

The successful result includes a resource-link content item for `dagUri` when
`dagUri` is present.

Resource-link content item rules:

- MCP content type is `resource_link`.
- `uri` is the canonical `dagu://dags/{name}/spec` URI.
- `name` is `dag_spec`.
- `mimeType` is `application/yaml`.

URI path segments in returned URIs follow Spec 020 escaping.

### Git Items

While git sync is on for the DAGs, Wiki, or skills a change addresses, and
the caller can read git sync, the structured output of a successful apply of
a DAG, Wiki, or skill change has `git`:

| Field | Meaning |
| --- | --- |
| `git.items` | Array of the git sync items the change wrote or removed that are not synced. Each has `id`, `revision`, and `status` strings, as `dagu_read` target `sync_item` reports them ([Spec 021](021-mcp-read-tool.md)). |
| `git.error` | String, in place of `git.items`, when the items could not be read, also when another git sync operation, such as a pull, kept them from being read for 5 seconds. The change itself was applied. |

Rules:

- A rename lists the item it removed, with `status` `missing` and `revision`
  `deleted` when git sync tracked it, and the item it wrote. A rename or
  deletion of a Wiki directory, and a deletion of a skill, list every item
  under it. A rename or deletion of a Wiki page or directory also lists the
  attachments under it.
- A rename or deletion of a folder leaves out the items under it whose
  files were already missing before the change, deletions in conflict
  included, so it does not publish another writer's deletion. When those items cannot be read before the change,
  the output has `git.error` instead of `git.items`.
- An item that matches the branch after the change is left out.
- `git.items` is read right after the apply. A save of the same item by
  another writer in between is in it, and the `dagu_sync` preview shows the
  content each revision publishes.
- Passing `git.items` to `dagu_sync` `action: publish` commits the change
  ([Spec 115](115-mcp-sync-tool.md)).
- Previews, profile changes, and applies while git sync is off have no
  `git` field. An apply does not commit, push, or pull.

### Namespaces

DAGs, DAG settings, and Wiki pages belong to a namespace
([Spec 102](102-namespaces.md)), and changes address them as the API does:

- Every change type takes the optional string field `namespace`, a namespace
  name matched without regard to case, defaulting to `default`. The change
  reads and writes that namespace's DAGs, DAG settings, Wiki, or skills, with
  the caller's role in it. A namespace the caller cannot see fails with
  `resource_not_found`, as one that does not exist.
- Wiki changes take no `workspace`: `upsert_wiki_page` requires `path` and
  `content`, `rename_wiki_page` requires `path` and `newPath`, and
  `delete_wiki_page` requires `path`. A Wiki change with `workspace` fails
  with `invalid_tool_input`, and the message says to name the namespace
  instead. Wiki output carries `namespace` in place of `workspace`, and its
  URIs are `dagu://wiki/{namespace}/{path}`.
- A change of a DAG the namespace lacks fails with `resource_not_found`, and
  the message names the namespaces the caller can see that have a DAG of that
  name.
- `dagUri`, `newDagUri`, and the resource links carry `?namespace=<name>` when
  the change names a namespace.

## Errors

Failed tool calls return an MCP tool result with `isError=true`. When the
transport supports structured output, the structured output is the error object.
Text content may include the error message as a fallback.

The error object has this shape:

```json
{
  "code": "invalid_tool_input",
  "message": "The spec field is required.",
  "mode": "preview",
  "type": "upsert_dag",
  "dagName": "nightly-report",
  "field": "spec",
  "dagUri": "dagu://dags/nightly-report/spec",
  "details": {}
}
```

`code` and `message` are required. Clients must branch on `code`, not parse
`message`.

Optional field rules:

| Field | Required when |
| --- | --- |
| `mode` | A valid mode has been resolved, or an unsupported mode value was supplied. |
| `type` | A valid type has been resolved, or an unsupported type value was supplied. |
| `dagName` | A non-empty DAG name has been resolved. |
| `field` | Exactly one input field caused the failure. For an unknown field, this is the unknown field name. |
| `dagUri` | A non-empty DAG name has been resolved. |
| `skillName` | A skill change names a skill. |
| `details` | More than one field caused the failure, or the server needs to expose structured error details. |

Common conditions map to codes as follows:

| Condition | Code |
| --- | --- |
| Authentication is required and the request is not authenticated. | `unauthenticated` |
| The accepted credential is not authorized for the requested change. | `unauthorized` |
| Tool input is not a JSON object. | `invalid_tool_input` |
| Tool input contains an unknown field. | `invalid_tool_input` |
| A supported field has a non-string, non-null value. | `invalid_tool_input` |
| `name` is absent or empty after trimming. | `invalid_tool_input` |
| `spec` is absent, empty, or all whitespace. | `invalid_tool_input` |
| `mode` is present but is not `preview` or `apply`. | `unsupported_change_mode` |
| `type` is present but is not a supported change type. | `unsupported_change_type` |
| DAG validation fails. | No tool error. Return `valid=false`. |
| The target DAG cannot currently be read or written during apply. | `resource_unavailable` |
| The server fails unexpectedly while handling the change. | `internal_error` |

## Examples

Preview a valid DAG:

```json
{
  "mode": "preview",
  "type": "upsert_dag",
  "name": "nightly-report",
  "spec": "steps:\n  - name: hello\n    run: echo hello\n"
}
```

Expected structured output subset:

```json
{
  "mode": "preview",
  "type": "upsert_dag",
  "dagName": "nightly-report",
  "valid": true,
  "applied": false,
  "dagUri": "dagu://dags/nightly-report/spec"
}
```

Apply a valid DAG:

```json
{
  "mode": "apply",
  "type": "upsert_dag",
  "name": "nightly-report",
  "spec": "steps:\n  - name: hello\n    run: echo hello\n"
}
```

Expected structured output subset:

```json
{
  "mode": "apply",
  "type": "upsert_dag",
  "dagName": "nightly-report",
  "valid": true,
  "applied": true,
  "created": true,
  "updated": false,
  "dagUri": "dagu://dags/nightly-report/spec"
}
```

Preview an invalid DAG:

```json
{
  "name": "broken",
  "spec": "steps:\n  - name: [\n"
}
```

Expected structured output subset:

```json
{
  "mode": "preview",
  "type": "upsert_dag",
  "dagName": "broken",
  "valid": false,
  "applied": false
}
```

Unsupported mode:

```json
{
  "mode": "write",
  "name": "nightly-report",
  "spec": "steps:\n  - name: hello\n    run: echo hello\n"
}
```

Expected error code:

```json
{
  "code": "unsupported_change_mode"
}
```
