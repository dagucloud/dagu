# Spec: Step Run

## Status

Partially implemented. This spec defines the shared contract for the step
`run` field. Command-form and script-form details are defined by the linked
`run` specs.

## Scope

This spec defines behavior common to every step `run` form.

The `run` field has two string forms:

- Command form: a single-line string. Defined by [Spec 014: Step Run Command](014-step-run-command.md).
- Script form: a multi-line string. Defined by [Spec 015: Step Run Script](015-step-run-script.md).

This spec also defines the accepted array form, where each array item is a
command-form `run` entry.

It also defines selected-step runs: a start request that runs only some steps,
with explicit input values and, optionally, no trace in the history.

It also defines how failed steps decide the status of the DAG-run.

This spec does not define:

- The `action: exec` direct argv execution contract.
- Non-`run` execution field syntax.
- Action-specific `with` inputs.
- Executor-specific container or remote process models.

Executor-specific behavior, such as Docker command wrapping or SSH remote script
construction, must be defined by the owning executor spec when those executors
reuse `run` command text.

## Goal

Workflow authors can use `run` for local shell work with a predictable boundary
between Dagu value resolution and shell evaluation.

## Motivation

The `run` field contains shell-owned text. Dagu must be explicit about which
syntax it owns and which syntax remains owned by the shell or script
interpreter.

This prevents ambiguity between:

- Dagu-owned references, such as `${consts.name}`, `${params.name}`, `${env.NAME}`, and `${steps.build.outputs.image}`.
- Shell syntax, such as `$NAME`, `${NAME}`, `$()`, backticks, pipes, redirects, and command chaining.
- Direct argv execution, which belongs to an exec action spec, not the `run` field.

## Related Specs

- YAML schema: [Spec 002: YAML Schema](002-yaml-schema.md)
- Value resolution: [Spec 003: Value Resolution and Field Evaluation](003-value-resolution.md)
- Dynamic evaluation: [Spec 011: Dynamic Evaluation](011-dynamic-evaluation.md)
- Step outputs: [Spec 012: Step Outputs](012-step-outputs.md)
- Step run command form: [Spec 014: Step Run Command](014-step-run-command.md)
- Step run script form: [Spec 015: Step Run Script](015-step-run-script.md)

## Behavior

### Field Shape

- `run` is optional.

- When `run` is a string, the decoded string must contain at least one non-whitespace character.

- Dagu selects command form or script form from the decoded string before trimming leading or trailing whitespace.

- A string `run` without line breaks is command form.

- A string `run` with one or more line breaks is script form.

- Line breaks in script form are preserved.

- Array form is accepted.

- Array-form `run` entries are command-form entries.

- Array-form `run` accepts string items.

- Array-form `run` accepts primitive scalar items and converts them to strings.

- Array-form `run` accepts single-key mapping items whose values are primitive scalars and converts them to command strings in `key: value` form.

- Empty or whitespace-only string entries are ignored in array form.

- Array-form `run` entries must not contain line breaks after scalar conversion.

- Multi-key mapping items, nested mapping items, and nested array items must fail validation.

### Form Selection

`run` form is selected from the YAML value shape:

| YAML shape | Form | Owning spec |
| --- | --- | --- |
| Single-line string | Command form | [Spec 014](014-step-run-command.md) |
| Multi-line string | Script form | [Spec 015](015-step-run-script.md) |
| Array | Ordered command forms | [Spec 014](014-step-run-command.md) |

Rules:

- Dagu must not expose `run` as a user-authored argv list.

- Direct process execution without shell parsing is outside this spec and belongs to an exec action spec.

- Array-form entries run in order.

- Array-form execution stops at the first failed entry.

- If all array-form entries are empty, validation must fail.

### Value Resolution

- Dagu resolves Dagu-owned references in `run` before the command or script starts.

- Value resolution for `run` follows the value resolution and field evaluation spec.

- Unresolved supported references in `run` remain literal before the command or script starts.
- Explicit inspection surfaces report a passive notice for each preserved reference.

- Dagu does not shell-escape resolved values or preserved references in `run`.

- A resolved value may contain text that is meaningful to the selected shell or script interpreter.

- Workflow authors must quote or escape values according to the selected shell or script interpreter when interpolating them directly into `run`.

- Arbitrary data is safer to pass through step `env`, files, or a direct-argv execution field when such a field is available.

- `dagu validate` warns when a model step's output is written into a shell command; see Spec 067.

- The selected shell or script interpreter receives the preserved text.

- The selected shell or script interpreter may interpret or reject the preserved text.

- Dagu must not resolve shell-style `$NAME` or `${NAME}` environment variable syntax in `run`.

- Dagu-owned environment references in `run` must use the namespaced `${env.NAME}` form.

- Shell variable syntax remains in the text handed to the shell or script interpreter.

- Shell command-substitution syntax remains in the text handed to the shell or script interpreter.

- Escaped Dagu-looking text such as `\${steps.build.outputs.image}` follows Spec 003 escape behavior.

### Command Substitution

- Dagu must not execute `$()` command substitution while evaluating `run`.

- Dagu must not execute backtick command substitution while evaluating `run`.

- Dagu must leave `$()` text unchanged in `run`.

- Dagu must leave backtick text unchanged in `run`.

- The selected shell or script interpreter owns `$()` and backtick execution after Dagu starts the command or script.

- Dagu dynamic evaluation is available only where the dynamic evaluation spec explicitly allows it, such as `params[].eval`.

### Shell Operators

- Dagu must preserve shell operator text in `run` except where Dagu-owned value references are replaced.

- Dagu must not parse, split, normalize, validate, or execute shell operators in `run`.

- Shell operator text includes pipes (`|`), redirects (`>`, `>>`, `<`, `2>`), command chaining (`&&`, `||`, `;`), background execution (`&`), grouping syntax, and shell-specific control syntax.

- This spec defines no cross-platform shell operator grammar.

- The selected shell or script interpreter defines which shell operators are valid and what they do.

- If the selected shell or script interpreter rejects shell operator syntax, the step fails according to the runtime error and exit-code rules.

### Shell Selection

#### Selection Order

Shell selection order is:

1. Step `with.shell`.
2. Root `shell`.
3. Runtime default shell configuration, including `DAGU_DEFAULT_SHELL`.
4. Platform discovery fallback.

#### Run Shell Inputs

- `with.shell` selects a different shell for a `run` step.

- `with.shell_args` selects shell arguments for the step shell selected by `with.shell`.

- `with.shell_args` must not be specified unless `with.shell` is specified.

- `with.shell_packages` selects shell packages for a `run` step when the selected shell supports packages.

- Accepted `with` keys for `run` are `shell`, `shell_args`, and `shell_packages`.

- A `run` step must not use any other `with` key.

- The shell value `direct` is not valid for `run`; direct process execution belongs to `action: exec`.

- An authored root or step shell value of `direct` is invalid for any `run` step.

- If the runtime default shell resolves to `direct`, Dagu must fail before the command or script starts.

#### Platform Fallback

- On Unix-like platforms, platform discovery uses `$SHELL` when set and falls back to `sh` when available.

- On Windows, platform discovery prefers PowerShell Core, then Windows PowerShell, then `cmd`.

### Working Directory

#### Precedence

- Step-level `working_dir` has highest precedence for the step process working directory.

- Explicit root `working_dir` changes the default step process working directory.

#### Fallbacks

- If neither step-level `working_dir` nor explicit root `working_dir` is set, the per-run work directory exposed as `DAG_RUN_WORK_DIR` is used when available.

- If `DAG_RUN_WORK_DIR` is unavailable, Dagu falls back to the resolved non-explicit DAG working directory.

- If no DAG working directory can be resolved, Dagu falls back to the process working directory, then to the user home directory.

- Relative root working directories are resolved against the workflow file directory when the workflow is loaded.

#### Value Resolution

- The working directory path is value-resolved before the command or script starts.

### Standard Input

#### Source

- Step-level `stdin` names a file whose contents are piped to the step process standard input.

- If `stdin` is not set, the step process receives empty standard input.

- Every entry of an array-form `run` receives the file from its start.

#### Path Resolution

- A leading `~` expands to the user home directory.

- A relative `stdin` path is resolved against the step process working directory.

#### Action Support

- An action that cannot consume standard input must reject `stdin`.

- The `ssh` action does not support `stdin`, because the remote shell reads its script from the session standard input channel.

#### Value Resolution

- The `stdin` path is value-resolved before the command or script starts.

- Unlike `run`, an unresolved supported reference in `stdin` must fail the step rather than remain literal.

### Environment

#### Runtime Environment

- The command or script inherits the runtime environment assembled for the step.

- Dagu-defined environment variables override inherited variables with the same name.

- Shell variables are expanded by the selected shell or script interpreter, not by Dagu value resolution.

#### Step Outputs

- Step output declaration and `DAGU_OUTPUT_FILE` behavior are defined by [Spec 012: Step Outputs](012-step-outputs.md).

#### Stream Files

- Dagu exposes step stream file paths through `DAG_RUN_STEP_STDOUT_FILE` and `DAG_RUN_STEP_STDERR_FILE`.

### Runtime Results

#### Captured Streams

- Dagu captures stdout and stderr.

- Captured stdout and stderr are runtime streams.

#### Step Outputs

- Step outputs are published through the step outputs spec.

- Captured stdout and stderr are not step outputs unless published through the step outputs spec.

### Selected Step Runs

`POST /api/v1/dags/{fileName}/start` and `POST /api/v1/dag-runs` accept these body fields to run only some steps of a DAG.

- `steps` lists the steps to run, by step name or ID. It must name at least one step. Every other step is recorded as skipped by retry and does not run.

- `outputsFromRunId` names a finished run of the same DAG. Its step outputs and work directory are carried into the skipped steps that a selected step depends on. It requires `steps`.

- `outputsFromRuns` names, for single skipped steps, the run that the step carries its outputs from. It is an object that maps a step name or ID to a run ID. It requires `steps`.

- A step in `outputsFromRuns` takes its outputs from its own run, not from `outputsFromRunId`. The server seeds the step from the node of that run in the same way as for `outputsFromRunId`. The work directory still comes only from `outputsFromRunId`.

- The server MUST reject an entry of `outputsFromRuns` with HTTP 400 and the message `step X cannot be reused from run Y: <reason>` when one of these is true. The run does not exist for the DAG (it was removed, or it belongs to another DAG). The run is not finished. The run has no node for the step. The step did not succeed in the run and carried no outputs into it, neither from another run nor from `outputs`. A normal run and an ephemeral run that still exists can both be the source.

- The server MUST also refuse a carried step, with the same message, when it changed since its run, as [Changed Steps](#changed-steps) defines. A carried step is a skipped step that takes its outputs from a run: from its entry of `outputsFromRuns`, or from `outputsFromRunId` when a selected step depends on it. A step after the selected steps carries nothing and is not checked, and neither is a step of `outputs`.

- The server checks every entry and every carried step before it answers. The message names each refusal, joined by `; `: first the entries whose run cannot give the step, then the changed steps, each group in the order of the steps as the request names them.

- The response of a refusal has `details.refusedSteps`, one item per refused step in the order of the message. An item has `step` (the step name), `runId`, `status` (`unavailable` or `changed`), `changes` (the names of [Changed Steps](#changed-steps), empty for `unavailable`), `changedParams` (the parameters that the reason names, absent when it names none), `unavailable` (for `unavailable`: `gone` when the run does not exist for the DAG, `unfinished`, `noStep`, or `failed` when the step neither succeeded there nor carried outputs), and `message` (that step's part of the message).

- `allowChangedSteps` names, by step name or ID, carried steps that the run reuses although they changed since their run. The server does not refuse such a step for its changes, and records them in [Reused Inputs](#reused-inputs). A name of a step that did not change has no effect. An unknown step is rejected with HTTP 400, and so is an empty name. It requires `steps`. A run that cannot give a step is refused whatever `allowChangedSteps` says.

- A step selected to run MUST NOT be a key of `outputsFromRuns`. An unknown step, a run ID that is not valid, or two keys that address one step is rejected with HTTP 400.

- `outputs` supplies values for the outputs of skipped steps, keyed by step name or ID and then by output name. It is for clients that are not the web UI: the web UI sends no values. It requires `steps` and works with or without `outputsFromRunId`. A supplied value takes precedence over the carried value of the same output.

- `outputsSources` names the run that each step of `outputs` was captured from. It is an object keyed by step name or ID. Each value has `runId` and an optional `capturedAt`. It requires `steps`.

- `outputsSources` is optional. A step in `outputs` with no entry is accepted and has no entry in `ReusedInputs`. An entry for a step that is not in `outputs` is rejected with HTTP 400.

- `runId` MUST be a valid run ID, as for `outputsFromRunId`. The run does not need to exist, because the values can come from a run that was removed. `capturedAt` is an RFC 3339 timestamp. An invalid `runId` or `capturedAt` is rejected with HTTP 400.

- A supplied output reaches `${steps.<id>.outputs.<name>}` in the selected steps. The name of a step's string-form `output: VAR` sets that variable and the step's captured output, which `${<id>.output}` reads. When the step also stores a legacy outputs payload and masking changed its captured output, `${<id>.output}` still fails as a masked read, as Spec 069 defines.

- A request that supplies an output the step does not declare, an output of a selected step, or an output that is not valid for its declared type is rejected with HTTP 400.

- A reference to an output that nobody supplied is not an error of the request. The reference stays literal text, as Spec 007 defines, and the selected step runs with that text.

#### Checking a Selection

`POST /api/v1/dags/{fileName}/start-preview` and `POST /api/v1/dag-runs/preview` plan a run of selected steps as the matching start endpoint would, and start nothing. The body takes `steps` (required), `outputsFromRunId`, `outputsFromRuns`, `params`, and `profile`, as the start does; `POST /api/v1/dag-runs/preview` also takes `spec` (required) and `name`.

- The response has `carried`, `missing`, and `profile`, the runtime profile the run would use, resolved as the start resolves it; it is empty for none. `carried` lists, in the order of the DAG, each skipped step that would carry outputs from a run, and each entry of `outputsFromRuns` whose run cannot give the step. An item has the fields of an item of `details.refusedSteps`, with `status` `unchanged`, `changed`, or `unavailable`, and `startedAt` and `finishedAt`, the times of the step in that run when it has them. `message` is absent for `unchanged`.
- `missing` lists, in the order of the DAG, the steps that a selected step depends on and that take outputs from nowhere.
- A request that the start would reject for another reason, such as an unknown step or a selected step named in `outputsFromRuns`, is rejected the same way. A run named by `outputsFromRunId` that does not exist is rejected with HTTP 404.
- The preview resolves the parameters as the start does, with the [Computed Parameters](#computed-parameters) of the runs it names, and needs the permission of the start.

#### Changed Steps

A step changed since a run when one of these differs between that run and the new run. Each change has a name and a noun for the reason.

| Change | What differs | Noun |
|---|---|---|
| `step` | the step's own definition, as loaded | the step |
| `dependency` | a step it depends on (by `depends`, an inferred dependency, or a router), or a step that one depends on | a step it depends on |
| `params` | the resolved parameters | the parameters |
| `profile` | the runtime profile | the runtime profile |
| `baseConfig` | the base config, by its values | the base config |
| `settings` | the DAG's definition other than its steps, with the local sub-DAGs that follow it in the file | the top-level settings |

- The base config counts by its values: comments, spacing, and SMTP do not count.
- `settings` leaves out `params`, which count as resolved. Of the handlers, only `handler_on.init` counts, since it runs before the steps; the other handlers run after them.
- `settings` also leaves out the keys that describe, schedule, notify, retain, or limit runs, which cannot change what a step that succeeded gave: `group`, `description`, `labels`, `tags`, `disabled`, `schedule`, `skip_if_successful`, `catchup_window`, `overlap_policy`, `webhook`, `watch`, `smtp`, `mail_accounts`, `mail_on`, `error_mail`, `info_mail`, `wait_mail`, `hist_retention_days`, `hist_retention_runs`, `slot_retention_days`, `log_dir`, `otel`, `queue`, `max_active_runs`, `max_active_steps`, `timeout_sec`, `delay_sec`, `restart_wait_sec`, `restart_policy`, `retry_policy`, and `max_clean_up_time_sec`.
- The base config counts the same way: its handlers other than init and the keys above do not count.
- The reason names every change in the order of the table, joined as a sentence and followed by `changed since that run`, such as `the step and the parameters (MAX) changed since that run`. The noun of `params` names, in parentheses, the parameters whose values changed: in the order of the new run, then the ones that only that run had, then the ones that the new run has yet to compute, with a positional parameter named `$1`, `$2`, and so on. It names none when that run kept no list of its parameters.
- A step gives the change `carried` when, in that run, it or a step it depends on took outputs of a changed step with consent, as `changes` of [Reused Inputs](#reused-inputs) records. Its outputs there came from what the step did before, although the definitions now match. The reason is `in that run it or a step it depends on took outputs of a changed step`.
- A run that keeps no definition that can be compared gives the change `unknown`, with the reason `what that run ran cannot be compared`.

#### Computed Parameters

A run that carries steps takes the value of a parameter with `eval` (Spec 003) from the runs that it names, when the caller gives none, all of those runs recorded the same value, and since then neither the definition of the parameter nor the value of a parameter before it changed.

- An `eval` that references the `dates` or `context` namespace is for its own run. Its value is never taken.
- A parameter that takes no value has none until the run starts and computes it, so it counts as changed, and the reason names it.
- A run that carries nothing computes every parameter anew.

#### Reusing Unchanged Steps

`reuseFrom` names a finished run of the same DAG, a normal run or an ephemeral run that still exists. The run chooses its steps itself and reuses the steps that did not change since that run.

- A step is reused when it did not change since that run, as [Changed Steps](#changed-steps) defines, and its node there succeeded or carried outputs, from another run or from `outputs`. A reused step is recorded as skipped and carries its outputs from that run, as a step of `outputsFromRuns` does. The run takes that run's work directory, as with `outputsFromRunId`.

- Every other step runs, and so does every step after a step that runs, so it reads what that step does now. Every step that gives the same `browser.share` as a step that runs runs too, since each starts on the page the step before it left.

- When no step can be reused, or no step changed, every step runs and nothing is carried. If parameters changed since that run, `dagu start` prints `reusing no step from run Y: the parameters (MAX) changed since that run` on standard error, with their names, and the server logs the reason.

- `reuseFrom` cannot be sent with `steps`, `outputsFromRunId`, `outputsFromRuns`, `outputs`, or `outputsSources`; the server rejects such a request with HTTP 400. A run that does not exist for the DAG is rejected with HTTP 404, and a run that is not finished with HTTP 400.

- `dagu start --reuse-from <run-id>` is the command line form. It cannot be combined with `--only`, `--outputs-from`, `--output-from`, `--output`, `--allow-changed`, or `--from-run-id`, nor with `--parent`, `--root`, or `--worker-id`; an empty value is an error.

#### Command Line

`dagu start --only <step>` runs only the named steps, as the `steps` field does. Repeat `--only` to select more than one step.

- `--outputs-from <run-id>` is the command line form of `outputsFromRunId`. It carries the work directory, and the outputs of the skipped steps that the selected steps depend on, from one finished run.

- `--output-from <step>=<run-id>` is the command line form of `outputsFromRuns`. It names the run that gives the outputs of one skipped step. Repeat the flag for more than one step. The step is a step name or ID. It requires `--only`.

- The command applies the same rules and gives the same errors as the server does for `outputsFromRunId` and `outputsFromRuns`, with the message `step X cannot be reused from run Y: <reason>`. The command reads the runs and plans the run with the same code as the server. It stops before it starts a run when one carried step is refused.

- `--allow-changed` is the command line form of `allowChangedSteps` for every carried step: the run reuses each changed step, and the command prints `reusing step X from run Y although <reason>` for it on standard error. It requires `--only`. Without the flag, a refusal that names a changed step ends with `; pass --allow-changed to reuse the changed steps anyway`.

- Against a remote node, the command sends the start without consent. With `--allow-changed`, a refusal that names only changed steps is sent again once, with those steps in `allowChangedSteps`.

- A step selected by `--only` MUST NOT be named in `--output-from`. Two entries for one step are an error.

- A step named in `--output-from` takes its outputs from its own run, not from `--outputs-from`. The run records `ReusedInputs` with `via` set to `run`, as for the server.

- `--output <step>.<name>=<value>` is the command line form of `outputs`. It is deprecated in favor of `--output-from`, and it still works: it requires `--only`, can be repeated, and takes precedence over `--outputs-from` and `--output-from` for that output. The command has no form of `outputsSources`, so a step set by `--output` has no entry in `ReusedInputs`.

#### Handlers of a Selected-Steps Run

A graph end step is a step that no other step depends on. A dependency is an entry of `depends`, an inferred dependency from a `${steps.<id>...}` reference, or the dependency that a router adds to each of its target steps. Dagu uses the dependency data of the DAG definition that the planner uses.

- A selected-steps run calls the handlers that run after the steps only when the selection has at least one graph end step. These handlers are `handler_on.success`, `failure`, `abort`, `wait` and `exit`.

- When the selection has no graph end step, the run does not call these handlers. This includes `exit`. The skipped handlers do not run, and the run status has no node for them.

- `handler_on.init` runs before the steps. A selected-steps run calls it as any other run does.

- The run status is computed from the selected steps in the same way as for any run. A skipped handler does not change it.

- The rule is the same for a normal run and an ephemeral run, and for every way to start the run: the API, the web UI and `dagu start --only`.

- The run status records the rule in `skipHandlers`. A retry of the run keeps the same rule. A request without `steps` does not set it, and the run calls its handlers as before.

#### Reused Inputs

A selected-steps run records where the carried outputs of its skipped steps come from. The record is `ReusedInputs` in the run status.

- `ReusedInputs` has one entry for each skipped step that carried outputs, except a step in `outputs` with no entry in `outputsSources`. The order of the entries is the order of the steps in the DAG.

- Only a skipped step that a selected step depends on, directly or through other steps, carries outputs. This includes a step that `outputs` or `outputsFromRuns` names. A skipped step that no selected step depends on, such as a step after the selected steps, carries no outputs, no log and no times. It is recorded as skipped, has no entry, and shows no mark of reuse.

- An entry has `step` (the step name), `runId`, `capturedAt`, `startedAt`, `finishedAt`, `via`, and `changes`. `capturedAt` is absent when it is unknown.

- `changes` lists, by the names of [Changed Steps](#changed-steps), what had changed for a step of `via` `run` that the request consented to reuse anyway. It is absent when nothing changed.

- `via` is `run` for a step whose outputs come from `outputsFromRunId`, or from `outputsFromRuns` for that step. Then `runId` is the run that gave the outputs. `startedAt` and `finishedAt` are the times that the step had in that run, with the precision that the source run stored (millisecond for a new run), and `capturedAt` is the finish time of the step in that run. A time is absent when the node of that run has none.

- A step in `outputsFromRuns` has the entry of its own run, not the entry of `outputsFromRunId`.

- `via` is `cache` for a step whose outputs come from `outputs`. Then `runId` and `capturedAt` come from `outputsSources`, and the entry has no `startedAt` and no `finishedAt`. The web UI does not use this form.

- A step that has a run and supplied outputs has the `cache` entry, because the values in `outputs` take precedence. Without an entry in `outputsSources`, it has no entry.

- A step that carried no outputs has no entry.

- The record stays on the run for all its attempts.

- The run details response gives the record as `reusedInputs`. It is absent when the list is empty.

#### Ephemeral Runs

`ephemeral` is an optional boolean, `false` by default. A request with `ephemeral: true` runs the selected steps in a run that leaves no trace.

- `ephemeral` is allowed only together with `steps`. A request for the whole DAG with `ephemeral: true` is rejected with HTTP 400.

- An ephemeral run executes like any run, with the same runner, logs, status, and outputs. Its run ID is a normal run ID, and the start endpoints answer as they do for any run.

- While it exists, the run is readable by its ID through the run details, step log, step outputs, spec, and SSE endpoints.

- The run is listed nowhere by default: not in the run lists, the DAG history (unless the request sets `includeEphemeral`), the latest run of a DAG, the queues, the dashboard and system counters, the artifact listing, or the events feed. It does not count in history retention.

- The run produces no event, so notification rules and incident policies do not see it. Being ephemeral does not change which `handler_on` handlers run: they belong to the definition and follow the rule for the handlers of a selected-steps run.

- The run cannot be retried, rescheduled, or edited. These requests answer HTTP 409.

- The server removes the run 10 minutes after it ends, and removes every ended ephemeral run when it starts. A run that has not ended is never removed.

- The audit log records the start request as for any run, marked `ephemeral`.

- The run details response and the run summary items have `ephemeral: true` for an ephemeral run. The field is absent for other runs.

- `GET /api/v1/dags/{fileName}/dag-runs` accepts the optional query parameter `includeEphemeral`, `false` by default. When it is `true`, the response also has the ephemeral runs of that DAG. They are merged by start time with the other runs, under the same limit and order, and each has `ephemeral: true`. No other list accepts this parameter.

An ephemeral run can be the `outputsFromRunId` source of another request while it exists.

### Exit, Abort, And Timeout

- Exit code `0` means the step succeeded.

- A non-zero exit code means the step failed.

- Termination by signal or platform termination request means the step failed.

- If output parsing fails after the command or script exits successfully, the step attempt fails as defined by the step outputs spec.

- If the workflow run is aborted while the command or script is running, Dagu must terminate it.

- If runtime timeout behavior stops the step while the command or script is running, Dagu must terminate it.

- A step must not reach a terminal state while its command or script process is still running.

- Outputs from an aborted or timed-out command or script attempt must not be published.

### Failed Steps And Run Status

These rules hold for a step of any kind.

- A run that ends with a failed step is never `succeeded`.

- The run is `partially_succeeded` when `continue_on` covers each failed step and at least one step succeeded. Otherwise the run is `failed`.

- A failed step that `continue_on.mark_success` turns into `succeeded` does not count as failed. Some failures, such as a timeout, are never turned: the step stays `failed`, and when it is the only failed step, the run is `failed`.

- A resume or a retry can run some steps and keep the others, as `dagu retry --step` does, and as an action on a sub DAG-run does in its root. A kept step that failed counts as if it had failed in the new attempt. It is not run again.

- When a step calls its sub DAG-run again, as its `retry_policy` makes it do, the sub DAG-run gets a new attempt that goes on from its failed steps. The status and the logs of the attempt before stay as they are. This holds on the server's host and on a worker.

- Whether `continue_on` covers a failure is decided when the step fails and is stored with the step. A kept step does not decide it again, so its dependents and the run status do not depend on its log.

- A run that waits, or that was rejected or aborted, has that status instead.

- An `aborted` step has not done its work. When such a step is left and the run would otherwise be `succeeded` or `partially_succeeded`, the run is `aborted`, or `failed` when the timeout of the DAG cut the step off. A DAG-level `retry_policy` does not retry the `aborted` run.

- That run is incomplete when neither a stop nor a timeout ended it, but a retry kept the `aborted` step. Its error names the steps left `aborted`, and says that a retry of the run, or a step retry with `--downstream`, runs them. A CLI command that waits for the run exits with a non-zero code. A later retry that leaves no `aborted` step ends the run by the other rules.

- The step that called an incomplete sub DAG-run is `aborted` too, not `failed`, so the retry policies of the step and of the root DAG-run start nothing. When the step has several sub DAG-runs, one that failed still fails the step, and one that waits keeps the step waiting. A sub DAG-run that a stop or a timeout ended is not incomplete, and ends the step as it does without a retry.

- The run of an agent DAG does not follow the rule for `aborted` steps. Its agent decides whether the work is done (Spec 032).

- The status selects the handler: `handler_on.failure` runs for `failed`, `handler_on.success` for `succeeded` and `partially_succeeded`, and `handler_on.abort` for `aborted`.

- While a DAG-level `retry_policy` will still retry a failed root DAG-run, `handler_on.failure` waits. It runs once no automatic retry follows: after the last attempt fails, when a failure is unsettled (Spec 074), or when a person rejected a sub DAG-run.

- No `retry_policy` or `repeat_policy` runs a sub DAG-run again that a person rejected, neither that of the step that called it, nor of a step further up, nor of the root DAG-run. A step with several sub DAG-runs, one of which was rejected, is not retried for the others either. A person can still retry it.

### Setting The Status Of A Failed Step While Its Run Is Running

`PATCH /api/v1/dag-runs/{name}/{dagRunId}/steps/{stepName}/status`, and the same path of a sub DAG-run, set the status of a step by hand. These rules hold while the run is running:

- Only a failed step can be set. A step in any other state is refused.

- The step can be set to `succeeded`, `partially_succeeded`, or `skipped`. Every other status is refused.

- The steps that the failure blocked then go on in the same run, as if the step had ended with that status. The run status and its handler follow from it too.

- `outputs` are accepted only with `succeeded`, and are published as outputs of the step. An output that they do not name keeps its stored value.

- `GET` on `settable-outputs` beside `status` lists the outputs that `outputs` can name: the output variable of the step, its declared outputs, or, when it declares none, the names that other steps, lifecycle handlers, and the workflow `outputs` read from it. Each has its stored value and the names of the steps that read it. A stored value with a masked secret is not returned. The list is there after the run ends too.

- A request must name the failure in `failureId`. A failure that is not the latest result of the step is refused, so a repeated or an outdated request changes nothing.

- The request is refused with the name of the later step when one has already used the result of the failed step. A step that `continue_on` lets the run go past has been used once a step after it starts.

- A human task, a build step, a failed `router.route` step, a step of an agent DAG, and a lifecycle handler cannot be set. Nor can a step that already waits to run again.

- The step can be in the root run or in a sub DAG-run of any depth that is running, also when a worker runs it. A step of a sub DAG-run that waits or has ended, or that is below a step that repeats, is refused until the root run ends.

- A run, a worker, or a coordinator of a version that does not know this request refuses it.

- A refused request changes nothing. It fails with status 409, or 400 for a human task or for `outputs` that the step cannot publish, and `message` tells why.

- When the run does not answer in time, the request fails with status 502. The run can still set the status, so read the run before trying again.

### Validation Errors

Validation must fail when:

- `run` is neither a string nor an accepted array form.

- string `run` is empty or whitespace only.

- array-form `run` has no non-empty command entries.

- A `run` step contains a `with` key that is not accepted for `run`.

- A `run` step specifies `with.shell_args` without `with.shell`.

- A `run` step selects `direct` through step `with.shell` or root `shell`.

- An array-form `run` entry contains a line break.

- `stdin` is set on an action that does not support standard input.

Validation must not:

- Execute `run`.

- Execute `$()` or backtick command substitution in `run`.

- Check whether the command path exists.

- Check whether the `stdin` file exists.

### Runtime Errors

Runtime must fail when:

- The selected `working_dir` value cannot be used as a process working directory.

- The `stdin` path resolves to an empty value, or still carries a supported reference.

- The `stdin` file cannot be opened for reading.

- The selected shell or script interpreter cannot be started.

- The command or script cannot be started.

- The selected shell or script interpreter cannot find the command path.

- The command or script exits with a non-zero code.

- The command or script is terminated by abort or timeout.

- The command or script emits invalid declared outputs.

## Examples

Command form:

```yaml
steps:
  - id: hello
    run: echo hello
```

Script form:

```yaml
steps:
  - id: build
    run: |
      set -eu
      ./scripts/build.sh
      ./scripts/test.sh
```

Array form:

```yaml
steps:
  - id: checks
    run:
      - go test ./internal/spec/...
      - go test ./internal/runtime/...
```

A file piped to standard input:

```yaml
steps:
  - id: fetch
    run: echo payload
  - id: summarize
    stdin: ${fetch.stdout}
    run: cat
    depends: fetch
```

Dagu references are resolved before the shell or script interpreter runs:

```yaml
params:
  - name: version
    type: string
    required: true
steps:
  - id: build
    run: ./scripts/build.sh ${params.version}
```

Use environment variables to avoid direct shell parsing of inserted data:

```yaml
params:
  - name: version
    type: string
    required: true
steps:
  - id: build
    env:
      VERSION: ${params.version}
    run: ./scripts/build.sh "$VERSION"
```

Shell variables are expanded by the shell, not by Dagu:

```yaml
steps:
  - id: home
    run: echo "$HOME"
```

Backticks are preserved for the shell:

```yaml
steps:
  - id: today
    run: echo "Today is `date +%Y-%m-%d`"
```

Escaped Dagu-looking text is preserved as language-owned code text:

```yaml
steps:
  - id: script
    run: |
      python3 - <<'PY'
      print('\${steps.build.outputs.image}')
      PY
```

In this example the author wrote `\${steps.build.outputs.image}` in the workflow.
Dagu removes its escape marker, does not resolve the reference, and gives `${steps.build.outputs.image}` to the Python script.

Use `params[].eval` when Dagu should compute a value before `run`:

```yaml
params:
  - name: today
    type: string
    eval: `date +%Y-%m-%d`
  - name: branch
    type: string
    eval: $(git branch --show-current)
steps:
  - id: print
    run: echo ${params.today} ${params.branch}
```

The `$()` form in `params[].eval` is defined by the dynamic evaluation spec.

Use `action: exec` for direct argv execution:

```yaml
steps:
  - id: process
    action: exec
    with:
      command: /usr/bin/python3
      args:
        - -u
        - app.py
```

Invalid empty command:

```yaml
steps:
  - id: bad
    run: ""
```

Invalid unsupported command shape:

```yaml
steps:
  - id: bad
    run:
      command: echo hello
```
