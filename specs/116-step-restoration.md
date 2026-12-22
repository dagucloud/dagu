# Spec: Step Restoration

Status: Implemented.

## Scope

This spec defines how an operator records a failed workflow step of a stopped
local DAG-run as successful, with replacement outputs, and optionally resumes
the run from that checkpoint. It covers the REST routes, the `restore` action
of `dagu_execute`, eligibility, output validation, the saved checkpoint, run
outputs, resume, and errors.

This spec does not define ordinary retries, approval gates, human tasks,
distributed execution, or the storage format.

Related specs: [012: Step Outputs](012-step-outputs.md) defines the output
contract that replacement values follow. [036: MCP Execute
Tool](036-mcp-execute-tool.md) defines the `dagu_execute` input rules.

## Goal

A command can finish its external side effect even when its step fails to
record the result, for example when the process dies. An operator who has
verified the outcome can supply the outputs that downstream steps need and
continue the run without repeating the side effect.

## Behavior

### Requests

Rules:

- `POST /api/v1/dag-runs/{name}/{dagRunId}/steps/{stepName}/restore`
  restores a step of the root run.
- `POST /api/v1/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}/restore`
  restores a step of a child run of the root run `dagRunId`.
- The body is a JSON object with `attemptId`, `rootAttemptId`, `reason`,
  `outputs`, `stdout`, and `resume`. Other fields fail with `400`.
- `attemptId` is required and equals the current attempt ID of the run that
  owns the step.
- `rootAttemptId` is required on the child route and equals the current
  attempt ID of the root run. The root route refuses it.
- `reason` is required. Leading and trailing whitespace is trimmed. It holds
  1 to 2,048 characters and no NUL.
- `outputs` maps output names to string values. `stdout` is a string.
- `resume`, default `false`, resumes the run after the restoration is saved.
- `dagRunId` may be `latest` on REST. It is resolved once, before any check.
- `dagu_execute` with `action: "restore"` takes the same fields, with `name`
  and `dagRunId` naming the root run and `subDAGRunId` naming the child run.
  `dagRunId` must be a concrete ID.

### Eligibility

A request that fails a rule below changes nothing.

Rules:

- The run that owns the step, the root, and every run between them are
  local: none ran on a worker, is bound to a worker, targets nodes, or
  dispatches to the coordinator.
- The run that owns the step has stopped: its status is terminal and it has
  a finish time. Ephemeral runs are refused.
- A root run with an automatic retry pending is refused. A child run's own
  retry policy does not block restoration.
- The process that recorded the stopped status has released the run.
- The step is a workflow step whose status is failed. Approval gates and
  human tasks are refused.
- On the child route, each ancestor call step still references the next run
  on the path to the child.
- With `resume: true`, each ancestor call step has stopped as failed,
  aborted, or partially succeeded, and the root and target runs allow
  retries. A disabled DAG and a service DAG with another active run are
  refused, as for a retry.

### Outputs

Rules:

- Each value-output declaration of the step requires a value in `outputs`.
- A step with a string-form `output` and no `output_schema` requires that
  name in `outputs` too.
- A step with `output_schema` requires `stdout`, which is validated against
  the schema and published as a successful execution publishes it. `stdout`
  is refused for any other step.
- A step with neither declared outputs nor `output_schema` takes neither
  field.
- JSON-typed values are sent as JSON text. Names that the step does not
  declare, values with NUL, and values over the DAG's output size limit are
  refused.
- Steps with path-backed outputs, executor-sourced outputs, object-form
  `output`, or `stdout.outputs` are refused.
- Replacement values are refused when they cannot be masked as the run would
  mask them: the step has masked outputs, the definition of the run or of an
  ancestor declares secrets, credential references, or connections, or the
  run used a selected profile or profile secrets.

### Saved Checkpoint

Rules:

- The step becomes succeeded with the replacement outputs and no error. Its
  `restoration` field records the reason, the time, and the authenticated
  user when there is one.
- The run keeps its terminal status. The scheduler does not retry it
  automatically.
- Run outputs from REST and MCP run reads include the restored step's
  outputs. Normal run-order precedence applies to repeated keys. A read that
  races a resume of the run fails with `409`.
- A new restoration is written to the audit log when auditing is available.

### Resume

Rules:

- A root restoration resumes the root from its checkpoint. Completed steps,
  including succeeded, partially succeeded, skipped, and waiting steps, keep
  their results. The run uses its configured queue when it has one.
- A child restoration resumes the root with a retry path to the child. The
  child continues from its restored checkpoint, and the ancestor call steps
  and their unfinished descendants run. Ancestor steps that call children in
  parallel reuse the other recorded child results.
- Calls made by repeating ancestor steps cannot be addressed.

### Permissions

Rules:

- The caller needs run permission on the root, on the target, and on every
  run between them.
- With external authorization, saving requires `runs.update` on the root
  workflow, and `resume: true` also requires `runs.retry`.

## Output

A successful request returns `dagRunId`, the run that owns the step,
`stepName`, and `resumed`. `dagu_execute` returns `stepName`, `resumed`, and
`subDAGRunId` for a child, with the usual run links.

## Errors

| Condition | REST | `dagu_execute` |
| --- | --- | --- |
| Invalid body, reason, or outputs. | `400` | `invalid_tool_input` |
| The caller lacks permission. | `403` | `unauthorized` |
| The run or step does not exist. | `404` | `resource_not_found` |
| Stale attempt, ineligible run or step, or a different restoration of the step. | `409` | `conflict` |
| Saved, but resume admission failed. | `503` | `resource_unavailable` |

Rules:

- Repeating the same reason and outputs against the same stopped checkpoint
  succeeds without another change or audit entry.
- When resume fails after the restoration is saved, the error details
  include `restorationStored: true`. `resumePending: true` means the root is
  still stopped and the same request can retry admission.
  `resumeUnconfirmed: true` means the launch or its rollback could not be
  confirmed, so the caller reads the root run before retrying.

## Examples

A child step is restored and the run resumes:

```json
{
  "attemptId": "child-attempt-id",
  "rootAttemptId": "root-attempt-id",
  "reason": "Confirmed the export in the destination and recovered its ID",
  "outputs": {"EXPORT_ID": "export-37"},
  "resume": true
}
```

The response is `{"dagRunId": "child-run-id", "stepName": "export", "resumed": true}`.
