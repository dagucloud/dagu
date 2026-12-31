# Spec 118: Step Holds

A hold keeps one step of a run from starting until a person releases it. It is for a run that is already under way,
when somebody wants to stop it before a certain step and keep the work so far. The workflow file does not change.

## Scope

This spec defines:

- which steps a person can hold, and who can do it
- what the step, the other steps and the run do while a step is held
- what happens to a hold when the run ends or is retried
- the commands `dagu hold` and `dagu release`, and the API requests

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The statuses of a run, and retries of an ended run | [Spec 013](013-step-run.md#failed-steps-and-run-status) |
| What a run does again when it goes on after a wait | [Spec 031](031-human-task.md#what-a-continued-run-does-again) |
| How an MCP client reads a hold | [Spec 021](021-mcp-read-tool.md#steps-of-a-run) |
| How an MCP client holds and releases a step | [Spec 036](036-mcp-execute-tool.md#holding-a-step) |
| Steps that wait for the internet, a service or a file, which `dagu release` starts too | [Spec 119](119-wait-for.md#starting-without-the-conditions) |
| Roles | [Spec 112](112-api-keys-and-service-accounts.md#roles) |

## Example

This workflow, in the file `shop.yaml`, builds a new version of a shop and deploys it:

```yaml
steps:
  - id: build
    run: ./build.sh
  - id: deploy
    depends: build
    run: ./deploy.sh
  - id: notify
    depends: deploy
    run: ./notify.sh
```

The run `shop-42` is still in `build` when an alert reports a problem in production. Nobody should deploy now, so
somebody holds the step `deploy`:

```sh
dagu hold --run-id shop-42 --step deploy shop.yaml
```

`build` finishes as usual. `deploy` does not start, and the run gets the status `waiting`. An hour later the problem is
solved, and somebody releases the step:

```sh
dagu release --run-id shop-42 --step deploy shop.yaml
```

Now `deploy` runs, and then `notify`. `build` does not run again.

The web UI can do the same: on the page of the run, select the step and click **Hold** or **Release**.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG.
- **Child run**: a run that a step of another run starts. That step is its **calling step**. The run at the top, which
  no step started, is the **root run**.
- **Held step**: a step with a hold.
- **On hold**: the status `on_hold` of a held step that would start now without the hold.
- **Worker**: a Dagu process that runs steps on another host. It gets its runs from a **coordinator**, another Dagu
  process.

## Hold, approval or human task

A person decides on a hold during a run. The other ways to involve a person are written in the DAG, for every run:

- An **approval gate**, the step key `approval`, comes after the work of its step, so that a person judges the result. A
  hold comes before the step has done anything.
- A **[human task](031-human-task.md)** is a step of its own that asks a person for input. A hold asks for nothing, and
  gives no value to later steps.

To end the run instead, together with the steps that work now, stop it with `dagu stop`.

## Which steps can be held

A step can be held until it starts, in a run with the status `running` or `waiting`. This includes a step that only
waits for a free slot under `max_active_steps`.

These cannot be held:

- a step that has started, also when it waits for its next retry. A hold never stops or pauses work.
- a step that cannot start any more, because of how a step before it ended
- a handler of `handler_on`
- a step of a DAG with `type: agent`

A run that is queued, has ended or is being stopped takes neither a hold nor a release. [Child runs](#child-runs) and
[runs on workers](#runs-on-workers) have more cases.

## While a step is held

The held step does not start, and the steps after it wait too. All other steps go on.

| Moment | Status of the step | `dagu status` shows |
| --- | --- | --- |
| The steps before it have not ended | `not_started` | `[hold set by alice]` |
| Only the hold keeps it from starting | `on_hold` | `[on_hold by alice]` |

The web UI also shows who holds the step. The [API](#reading-a-hold) has the time of the hold too.

### The run

When nothing else is left to do, the run gets the status `waiting`, and its process ends. It then uses no worker and no
slot of a queue. A `dagu start` in the foreground ends with the exit code `0`, or with `1` when another step has failed.

- **Messages.** `handler_on.wait` runs, and `mail_on` with `wait` sends a mail, as for
  [any run that waits](031-human-task.md#telling-people-about-a-task). `DAG_WAITING_STEPS` also names the steps on hold.
- **Other runs.** A waiting run does not keep the schedule from starting a new run of the same DAG.

### Time limits

- **`timeout_sec` of the held step** starts to count after the release, when the step starts.
- **`timeout_sec` of the DAG** counts while the run is `running`, also when a step is on hold. It does not count while
  the run is `waiting`, and it starts again from zero when the run goes on.
- **When this limit passes,** Dagu ends the steps that work. A step that is on hold stays so, and the run waits for its
  release. The steps that were ended stay `aborted`, and so the run ends `aborted` too.

## After the release

| The run | What happens |
| --- | --- |
| Still works on the steps before the released one | It does not stop at the step, and shows no trace of the hold. |
| `running`, and the step was on hold | The step starts as soon as the limits of the run allow it. |
| `waiting` | The run goes on when a step can start now, also while other steps still wait. Otherwise it keeps waiting. |

- Dagu checks the [preconditions](023-preconditions.md#when-dagu-checks-them) of the step only now.
- A release never runs a failed or aborted step again. Only a retry does.
- In a build workflow, a step with `inputs` does not continue the run while another step still waits, as after
  [an answer to a human task](031-human-task.md#when-the-run-goes-on).

### Who continues a waiting run

| Release | Who continues the run | When the scheduler does it instead |
| --- | --- | --- |
| In the web UI, through the API or through MCP | The Dagu server | The queue of the run is configured, or no suitable worker is up. |
| With `dagu release` | The command, in the foreground, until the run waits again or ends | The queue of the run is configured, or the run goes to a worker. |

When the scheduler is needed and none runs, the release is refused, and the step stays on hold.

## When the run ends or is retried

Only a person removes a hold, with a release or with a retry of the held step.

**The run ends.** This can happen although a step is on hold, for example when somebody stops the run or its process
dies. The step becomes `aborted` and keeps the hold. A held step that cannot start any more, because of how a step before
it ended, becomes `aborted` or `skipped` as usual. It keeps the hold too.

**The run is retried,** or runs a step again in another way:

| Action | The hold |
| --- | --- |
| A retry of the held step itself | Ends, even when a failed step before it still blocks the step |
| A retry of the whole run, also by a `retry_policy`, or of an earlier step with `--downstream` | Stays. The run stops at the step again. |
| A retry of only an earlier step | Stays. When the run had ended, the held step can stay `aborted`, and the run then ends `aborted` again. |
| A [push-back](031-human-task.md#push-back-effects) that runs the step again | Stays |
| A new run of the DAG | A new run has no holds. |

A hold cannot be released in an ended run. [Retry the held step](013-step-run.md#retrying-from-a-step), or retry the
whole run and release the step then.

**Dagu restarts.** A waiting run has no process, so a restart does not affect it, and the step stays on hold. When Dagu
dies right after it stored a release, the scheduler continues the run, as after a
[message to a chat step](114-agent-conversations.md#interrupted-resume).

## Child runs

To hold a step of a child run, name the child run and its root run. `dagu status` of the root run shows the IDs of its
child runs.

- **While the step is on hold,** the calling step waits, and so do the steps after it. When nothing else is left to do,
  the root run is `waiting` too.
- **While the root run works on another step,** a waiting child run takes a hold or a release at once. A release that
  lets a step start continues the child run and the steps that called it, and nothing else.
- **A retry of the run** continues its child runs, and their steps stay held. A child run that starts anew has no holds.
  This happens when its calling step repeats, or calls it with other parameters.

While the root run is `running`, a waiting child run refuses a hold and a release in these cases. Try again when the root
run is `waiting`:

- A calling step above the child run repeats or has `nodes`.
- An agent or a handler started the child run.
- A later step has already used the result of the call.

## Runs on workers

A run on a worker can be held in the same way. It gives up its worker when it starts to wait. After the release, any
suitable worker can continue it.

Holds need a version of Dagu that knows them:

- **While the run is running,** a hold and a release are refused when its worker, or the coordinator of that worker, is
  too old. On any host, the same is true for a run that an older version of Dagu started.
- **While the run is waiting,** a hold needs a coordinator that can be reached and knows holds. Otherwise it is refused.
- **To continue,** a run with a held step needs a worker that knows holds. It stays `queued` until one is up, and
  `conditions` in the run details tell why. When only one certain worker can take the run, and that worker is too old, the
  run fails.
- **When only a step of a child run is on hold,** a worker that is too old can still take the run. The run then fails, and
  the hold stays. Retry the run on a newer worker.

## Who can hold a step

Everyone who can run the DAG can hold and release its steps, also when somebody else has held them. This needs the role
`operator` or a higher one. For a step of a child run, it also needs the right to run the DAG of the root run.

A local command checks no role. Whoever can use it on the files of the Dagu server can hold a step.

When audit logging is on, the audit log records each hold and each release.

## What a hold cannot do

- It cannot hold a whole run, only single steps.
- It has no end time, and nobody is reminded of it.
- It cannot be written in a DAG file. When every run should stop for a person, use an approval gate or a human task.

A step on hold has not started. So nobody can approve it, push it back, complete its human task or send a message to its
chat. Its status cannot be [set by hand](013-step-run.md#setting-the-status-of-a-failed-step) to `on_hold` either.

## `dagu hold` and `dagu release`

```sh
dagu hold    --run-id <run-id> [--sub-run-id <run-id>] --step <step> <dag>
dagu release --run-id <run-id> [--sub-run-id <run-id>] --step <step> <dag>
```

| Argument | Meaning |
| --- | --- |
| `--run-id`, `-r` | Required. The ID of the root run. |
| `--sub-run-id`, `-s` | The ID of the child run that has the step |
| `--step` | Required. The `name` of the step, or its `id` when it has no name |
| `<dag>` | The name or the file of the DAG of the root run |

- **Repeated commands.** Holding a held step, or releasing a step that is not held, succeeds and changes nothing. The
  hold keeps its first person and time.
- **Several people.** The last accepted command decides.
- **Waiting steps.** `dagu release` also starts a step or a handler that waits for the conditions of its `wait_for`
  ([Spec 119](119-wait-for.md#starting-without-the-conditions)). So does a `false` in the [API](#api).
- **Remote context.** Both commands work with it. The server then continues the run, as for the API.
- **Exit code.** A refused command prints the reason to stderr, exits with a code other than 0, and changes nothing. A
  release that continues the run in the foreground also fails when the run fails.

## API

| Request | Step |
| --- | --- |
| `PUT /api/v1/dag-runs/{name}/{dagRunId}/steps/{stepName}/hold` | In a root run |
| `PUT /api/v1/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}/hold` | In a child run |

`name` and `dagRunId` are those of the root run, and `stepName` is the same as `--step`. In the body, `hold` is `true` to
hold the step and `false` to release it:

```text
PUT /api/v1/dag-runs/shop/shop-42/steps/deploy/hold

{"hold": true}
```

The answer is `200` without a body. After a release, it does not mean that the step has started. A repeated request
succeeds and changes nothing.

### Errors

| HTTP status | `code` | Cause |
| --- | --- | --- |
| 400 | `bad_request` | The body has no `hold`. |
| 403 | `forbidden` | The caller cannot run the DAG. |
| 404 | `not_found` | The run or the step does not exist. |
| 409 | `conflict` | The step cannot be held or released now. `message` gives the reason in one sentence. |
| 503 | `internal_error` | The release needs the scheduler, and none runs. |
| 504 | `timeout` | A running run has not answered within seven seconds. |

After a `504`, the run can still apply the request, so read the run before you try again. The commands fail in the same
case and say so. All other errors of this table mean that nothing has changed.

### Reading a hold

`GET /api/v1/dag-runs/{name}/{dagRunId}` returns the run in `dagRunDetails`. Its list `nodes` has an entry for each step,
with these fields:

| Field | Meaning |
| --- | --- |
| `hold.at` | When the step was held, as an RFC 3339 time |
| `hold.by` | The signed-in user, the name of the API key, or the operating system user of a local command. Absent when unknown. |
| `status`, `statusLabel` | `10` and `on_hold` for a step on hold |

`hold` is absent for a step that is not held.
