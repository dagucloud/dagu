# Restore a failed step

Restore a step when you have verified its successful outcome outside Dagu and
can supply the outputs that its downstream steps need. The run must have
stopped. A run still waiting for an approval, an active run, and a failed run
with an automatic retry pending cannot be restored. Automatic retry at the
DAG level applies to eligible root runs. A child run's retry policy does not
block restoration of its stopped attempt.

## REST

Read the current run details to get its `attemptId`. REST resolves `latest`
once and checks the supplied attempt IDs against that run. For a step in a child run,
read both the child and root run details. Send a POST request to one of these
paths.

- `/api/v1/dag-runs/{name}/{dagRunId}/steps/{stepName}/restore`
- `/api/v1/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}/restore`

```json
{
  "attemptId": "child-attempt-id",
  "rootAttemptId": "root-attempt-id",
  "reason": "Confirmed the export in the destination and recovered its ID",
  "outputs": {"EXPORT_ID": "export-37"},
  "resume": true
}
```

Use `rootAttemptId` only on the child route. The caller needs run permission
for the root, target, and any intervening runs. With external authorization,
saving requires `runs.update`; `resume: true` also requires `runs.retry` on the
root and open run admission. The reason is required, with a
maximum of 2,048 characters. It is recorded with the actor and time in the step's
`restoration` field and in the audit log when auditing is available.

Supply each independent value-output declaration in `outputs`. Send strings
as written and JSON-typed outputs as JSON text. Include a string-form `output`
there too, unless the step declares `output_schema`. With `output_schema`,
supply the replacement JSON text in `stdout` only; do not repeat the scalar
`output` in `outputs`. Dagu validates `stdout` against the schema and publishes
it through the usual stdout channels. Only steps with neither `output_schema`
nor declared outputs can omit both fields.
The DAG's output size limit applies. Path-backed outputs, executor-sourced
outputs, object-form `output`, and `stdout.outputs` require normal execution.
Dagu rejects replacement values when the checkpoint has masked outputs or its
definition or an ancestor uses secret or connection references. Profile secret
entries also block replacements. A selected profile can shadow a default secret
that is still masked at runtime, so Dagu rejects replacements from checkpoints
that used a selected profile. The original masking values are unavailable when
restoring a stopped run.
This operation addresses workflow steps. Approval gates and human tasks use
their own APIs, and lifecycle handlers run as part of execution.

A successful request returns `dagRunId`, `stepName`, and `resumed`. Until
execution resumes, the run keeps its terminal status and the restored step
shows as successful. REST run outputs and MCP run reads show the restored
checkpoint's run-level outputs, including when the request only saves it.
Normal run-order precedence still applies to repeated output keys.
If a coordinator stops before publishing a worker's outputs, REST and MCP
recover them from the masked nodes of the same committed execution. If neither
source is available, the REST outputs route returns `503` and MCP run reads
report `outputsError`.
MCP `wait: true` keeps waiting for those outputs within the requested timeout.
Set `resume: true` to continue from the checkpoint,
preserving completed steps. A child resume continues the ancestor call steps
and their unfinished downstream steps in the original root run. Ancestor
steps that call children in parallel reuse the other recorded child results.
Calls made by repeating ancestor steps cannot be addressed individually.
Child restoration admits the root with a targeted retry path. The child
checkpoint remains stopped until its ancestor call reaches it. A root-only
resume uses the run's configured queue when applicable. Distributed resumes
require workers and coordinators that support restoration. The coordinator
verifies that each status report for a restored distributed attempt belongs to
the claim that resumed it. A later retry of the same attempt gets a fresh claim.
When a worker fails before building its plan, the saved steps, their masking
rules, and any pending restorations remain available.

Repeating the same reason and outputs against the same stopped checkpoint is
idempotent. A repeat can confirm a root resume once its configured queue has a
published admission. A direct resume in progress can return `409` with
`resumeUnconfirmed: true` before launch can be confirmed. A stale attempt,
consumed checkpoint, different restoration for the same step, or ineligible
state also returns `409`. Saving another step at a later stop does not reopen
restorations consumed at an earlier stop of the same attempt. If an older
restoration record lacks a checkpoint identifier after a worker claimed the
attempt, the API cannot confirm a replay. The recorded step still appears in
the run history.

If admission fails after saving the restoration, REST returns `503` with
`restorationStored: true`. When `resumePending: true` is present, the root
remains stopped and the same payload can retry admission. This includes a
failed coordinator health check before any dispatch RPC or a coordinator
refusal for lack of workers before accepting the dispatch. If an earlier RPC
may have been accepted, a later refusal leaves the outcome unconfirmed.
If the handoff or rollback could not be confirmed, the response contains
`resumeUnconfirmed: true`. Check the root run's state before retrying.
If the frontend stops during a direct coordinator handoff, repeat the same
request after the in-flight dispatch expires. Dagu reuses the saved route
and queue timestamp so the coordinator can recognize an accepted dispatch.

## MCP

Use `dagu_execute` with `action: "restore"`, the root DAG's `name` and
concrete `dagRunId`, the `stepName`, and the same request fields as REST. For a child,
also pass `subDAGRunId`. Read the current attempt IDs with `dagu_read` before
restoring. The tool returns `resumed` when it accepts the action and includes
the restoration and admission flags in error details when available. Set
`wait: true` to include the root run's result after it stops.
