# Spec: MCP Watch Tool

Status: Implemented.

## Scope

This spec defines the `dagu_watch` MCP tool-call contract: input fields,
watched resources, versions, wait behavior, successful output, and tool-level
errors.

This spec does not define the MCP endpoint, authentication, API-key surfaces,
`dagu://` URI grammar, `dagu_read` targets and their data, the Web UI's
live-update stream, storage internals, or MCP SDK internals.

Related specs: [020: MCP Server](020-mcp-server.md) defines the MCP endpoint,
authentication, and `dagu://` resource URI model used by this tool.
[021: MCP Read Tool](021-mcp-read-tool.md) defines the targets this tool
watches, their addressing, and the output and errors of their reads.

## Goal

`dagu_watch` lets an MCP client wait inside one tool call until a run, a child
run, a DAG, or a DAG's YAML changes, instead of polling `dagu_read`. A wait
reads the watched resource no more often than a Web UI page that shows it
refetches it, and reads nothing else.

## Behavior

### Tool Identity

Rules:

- The tool name is `dagu_watch`.
- The tool is read-only from the Dagu domain perspective, as `dagu_read` is.
- Audit, metrics, logging, and transport side effects are allowed.

### Input

Tool input is a JSON object. Fields outside this table fail with
`invalid_tool_input`.

| Field | Type | Required rule | Meaning |
| --- | --- | --- | --- |
| `target` | string | Required unless `uri` is given. One of `run`, `dag`, `dag_spec`. | The `dagu_read` target to watch. |
| `name` | string | Required with `target`. | DAG name. |
| `dagRunId` | string | Required for `run`. Not `latest`. | DAG-run ID of the run, or of the root run of `subRunId`. |
| `subRunId` | string | Optional for `run`. | Child run under the root run that `name` and `dagRunId` identify. |
| `uri` | string | Instead of `target` and its fields. | `dagu://` URI of a run, a child run, or a DAG spec. A DAG has no URI that `dagu_read` reads: watch it with `target: dag`. |
| `since` | string | Optional. | `version` of an earlier result. |
| `waitTimeoutSeconds` | integer | Optional. From `1` through `300`; defaults to `60`. | Maximum wait. |

Rules:

- `null` field values are treated as absent. String values are trimmed of
  leading and trailing whitespace.
- `target`, `name`, `dagRunId`, `subRunId`, and `uri` follow Spec 021, so a
  call reads what `dagu_read` reads with the same fields.
- Another `target` fails with `unsupported_read_target`. A `uri` of another
  resource fails with `unsupported_resource`.
- A `dagRunId` of `latest` fails with `invalid_tool_input`, since the run it
  names changes as new runs start.

### Versions

Rules:

- `version` is a string derived from the `data` of a result. Equal `data` has
  equal versions.
- A version is opaque. Clients compare versions only for equality and pass
  them back in `since`.

### Wait behavior

Rules:

- A call reads the target as `dagu_read` does. A failed read fails the call
  with the error of the read.
- When `since` is absent or differs from the version of the result, the call
  returns the result at once.
- Otherwise the call waits up to `waitTimeoutSeconds`. It returns as soon as a
  read gives a version that differs from `since`, and at the timeout returns
  `changed: false`.
- While it waits, the call reads the target again only when the server's live
  updates report that the target may have changed: an event of the run or of
  one of its child runs, a change of the DAG's file, or the periodic refresh
  that a Web UI page of the same resource gets. It reads no other run or DAG
  and no event history.
- The reads of one call start at least one second apart. At the timeout, a
  call whose live updates reported a possible change since its last read
  reads the target once more before it returns.
- A run's result holds the states of its own steps, not of its child runs. A
  step that calls a child run changes once the child run as a whole ends or
  waits for a person: a child run that keeps other steps running does so
  only after they end, and a step that runs child runs in parallel only once
  all of them have. A wait on a run therefore returns for a change deeper in
  its tree only once that change reaches the run's own steps; a wait on the
  child run, with `subRunId`, returns for the child run's own steps.
- A call that the client cancels ends without a result.

## Output

A successful result has a text content item that says whether the result
changed, and the resource-link content items of the `dagu_read` result.

Structured output rules:

- A changed result is the `dagu_read` output for the same fields (Spec 021)
  with `changed: true` and `version`. A call without `since` returns
  `changed: true`.
- At the timeout, output has `target`, `references`, `changed: false`,
  `version`, and `uri` and `namespace` when the `dagu_read` output has them,
  and no `data`.

## Namespaces

While `experimental_namespaces` is on ([Spec 102](102-namespaces.md)):

- `namespace` names the namespace of the target, as for `dagu_read`. A namespace the
  caller cannot see fails with `resource_not_found`, as one that does not
  exist. DAG and run URIs take `?namespace=<name>`.
- `library`, as a field or in a URI, fails with `invalid_tool_input`: live
  updates do not follow library DAGs and their runs.

While `experimental_namespaces` is off, `namespace` and `library` are unknown
fields.

## Errors

Failed tool calls return an MCP tool result with `isError=true`. The structured
output is the error object of Spec 021: `code` and `message`, and `target`,
`field`, `uri`, and `details` when they apply. Clients must branch on `code`,
not parse `message`.

| Condition | Code |
| --- | --- |
| Tool input is malformed, has an unknown field, a `dagRunId` of `latest`, `library`, or a `waitTimeoutSeconds` outside `1` through `300`. | `invalid_tool_input` |
| `target` is not `run`, `dag`, or `dag_spec`. | `unsupported_read_target` |
| `uri` is not that of a run, a child run, or a DAG spec. | `unsupported_resource` |
| A read fails. | The `dagu_read` code of the failure, such as `resource_not_found`. |
| Live updates cannot follow the target, as while the server shuts down or after its namespace became unavailable. | `resource_unavailable` |

## Examples

Read a run and the version of its result:

```json
{
  "target": "run",
  "name": "nightly-report",
  "dagRunId": "20260701T010000Z"
}
```

Wait up to five minutes for the run to change:

```json
{
  "target": "run",
  "name": "nightly-report",
  "dagRunId": "20260701T010000Z",
  "since": "9f86d081884c7d65",
  "waitTimeoutSeconds": 300
}
```

Output when nothing changed:

```json
{
  "target": "run",
  "uri": "dagu://runs/nightly-report/20260701T010000Z",
  "references": [
    "dagu://reference/authoring",
    "dagu://reference/tools",
    "dagu://reference/notifications"
  ],
  "changed": false,
  "version": "9f86d081884c7d65"
}
```
