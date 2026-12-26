# Spec 080: DAG Restart Policy

With a restart policy, Dagu keeps a workflow running: each time a run ends, Dagu starts the next one. Use it for a
program that should never stop, such as a server or a queue worker.

## Scope

This spec defines:

- the keys `restart_policy` and `restart_wait_sec`
- when Dagu starts the next run, and when it does not
- how a person stops such a workflow, and starts it again
- what a change of the DAG file, a restart of Dagu and a crash of the computer do
- how many old runs Dagu keeps

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The uptime, the success rate and the long-term history of a service DAG, and how the UI shows it | [Spec 100](100-service-run-history.md) |
| A step that repeats without end inside one run | [Spec 083](083-continuous-runs.md) |
| `repeat_policy` of a step | [Spec 075](075-repeat-policy.md) |
| `retry_policy` of a step, and the statuses of a run | [Spec 013](013-step-run.md) |
| `schedule`, also the schedule that restarts a run at fixed times | [Spec 063](063-schedule.md) |
| All keys at the root of a DAG file | [Spec 002](002-yaml-schema.md#root-fields) |
| Several schedulers, of which one takes over when another fails | [Spec 085](085-scheduler-ha.md) |

The block `container` has a key `restart_policy` too. It is an option of Docker for one container, and nothing in this
spec applies to it.

## Keeping a program running

This DAG keeps a queue worker running:

```yaml
restart_policy: always
restart_wait_sec: 5
steps:
  - run: python3 worker.py
```

Save the file in the DAG directory, and Dagu starts the first run by itself. It needs no `schedule`.

When `worker.py` ends, the run ends too. Dagu waits 5 seconds and starts a new run:

| How the program ends | Status of the run | Next run |
| --- | --- | --- |
| With exit code 0 | `succeeded` | After 5 seconds |
| With an error | `failed` | After 5 seconds. When it keeps failing soon after its start, the wait [gets longer](#longer-waits-after-quick-failures). |

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG.
- **Service DAG**: a DAG whose `restart_policy` is `always` or `unless-stopped`.
- **Scheduler**: the part of Dagu that starts the runs of service DAGs, and the runs of a `schedule`.
- **Wait**: the pause between the end of a run and the start of the next one.
- **Active run**: a run that is running, waits in a queue, or waits for a person, for example for an approval.
- **Suspended DAG**: a DAG for which a person switched off the automatic starts.
- **Base configuration**: a file with keys that all DAGs inherit.
- **Worker**: a Dagu process that executes runs on another host.

## The two keys

`restart_policy` decides whether Dagu starts a new run after the last one:

| Value | After a run that ended by itself | After a run that a person stopped |
| --- | --- | --- |
| `no`, the default | No new run | No new run |
| `always` | A new run | A new run |
| `unless-stopped` | A new run | No new run |

So `always` and `unless-stopped` differ only after a stop by a person. Choose `unless-stopped` when a stop should mean
"off", and `always` when it should mean "start afresh".

Upper and lower case make no difference in the value. Docker's value `on-failure` does not exist here.

`restart_wait_sec` is the wait in whole seconds, at least 1. A service DAG needs it, and it has no default. The DAG
can inherit it from the base configuration.

### Other keys of a service DAG

A service DAG cannot have a `schedule` or a `retry_policy` at the root of its file, because they start runs too. When
the base configuration has one of them, a service DAG ignores it.

All other keys work as in any DAG, and a step can have its own `retry_policy`. Handlers and notifications work for
each run. A program that fails every 5 minutes therefore also sends an alert every 5 minutes.

The base configuration cannot turn on a restart policy, because that would make every DAG a service DAG.

## Restart policy, schedule or repeat

| You want | Use |
| --- | --- |
| A program that never ends | `restart_policy` |
| A short task again and again, such as a check every second | A step that repeats without end. Spec 083 [compares it](083-continuous-runs.md#keeping-a-program-running) with a service DAG. |
| A task that repeats until something is done | `repeat_policy` of the step ([Spec 075](075-repeat-policy.md)) |
| A task at fixed times | `schedule` ([Spec 063](063-schedule.md)) |
| A task that Dagu tries again after a failure, but only a few times | `retry_policy` |

## When the next run starts

A new run follows every run that ends, whatever its status, unless something [holds it back](#when-dagu-gives-up). It
never starts before the wait is over. It usually starts a few seconds later, because it goes through a queue.

A run that Dagu starts this way:

- uses the DAG file as it is now, with its default parameters. Parameters that a person gave to an earlier run do not
  carry over.
- has the trigger type `restart` ([Spec 017](017-built-in-run-context.md#trigger)).

### Longer waits after quick failures

Dagu slows down for a program that cannot start. A run is a **quick failure** when it ends within 10 seconds of its
start and does not succeed. The first quick failure changes nothing. Each further one in a row doubles the wait, up to
5 minutes.

With `restart_wait_sec: 5`, the waits are:

| Quick failures in a row | 1 | 2 | 3 | 4 | 5 | 6 | 7 or more |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Wait | 5 s | 10 s | 20 s | 40 s | 80 s | 160 s | 300 s |

- A run that succeeds, or that lasts 10 seconds or more, sets the wait back to `restart_wait_sec`. The status
  `partially_succeeded` counts as a success.
- A `restart_wait_sec` of more than 5 minutes never doubles.
- After you fix the program, you do not have to wait. [Start a run by hand](#runs-started-by-hand).

**A DAG with `preconditions`.** When its conditions are not met, the run is `aborted` before any step starts
([Spec 023](023-preconditions.md#conditions-of-the-whole-dag)). This is a quick failure too. Dagu checks the
conditions again with each next run, so it can take 5 minutes until Dagu sees that they are met.

### One run at a time

Dagu starts no new run while the DAG has an active run. This also holds for a run that waits for a person.

A DAG has a queue of its own, unless its key `queue` names a shared one. The run of a service DAG keeps its place in
the queue for as long as it is running. So give a shared queue more places than it has service DAGs. Otherwise, the
other DAGs in it can wait forever.

## When Dagu gives up

Dagu never gives up because of failures. The number of restarts has no limit. Apart from an active run, only these
things hold back the next run:

| Cause | The next run comes |
| --- | --- |
| A person stopped the last run, and the policy is `unless-stopped`. | After somebody starts a run by hand |
| The DAG is suspended. | After somebody resumes the DAG |
| An admin paused the scheduler. | After an admin resumes the scheduler |
| No scheduler is running. | After a scheduler starts |
| The DAG file has an error. | After the file is valid again |
| The DAG has `disabled: true`. | After the key is gone. Until then, Dagu refuses a start by hand too. |
| The server configuration has `queues.enabled: false`. | After queues are on again. Until then, the scheduler logs an error. |

## Stopping a service DAG

What happens after a stop depends on the policy:

| What a person does | `always` | `unless-stopped` |
| --- | --- | --- |
| Stops the active run | The next run starts after the wait. | The DAG stays stopped. |
| Removes a restart from the queue | The next run starts after the wait. | The DAG stays stopped. |

**What counts as a stop.** A person can stop a run in the UI, with `dagu stop`, or through the API or an MCP tool. The
status with which the run then ends does not matter. When the program ends by itself, when somebody kills its process,
or when the computer restarts, nobody stopped the run. The next run follows, also with `unless-stopped`.

**How long it stays stopped.** An `unless-stopped` DAG stays stopped after a restart of Dagu or of the computer. When
somebody starts a run by hand, and that run ends by itself, Dagu starts new runs again.

Dagu reads from the last run whether a person stopped the DAG. When you delete all its runs, for example with
`dagu rm --history`, Dagu treats it as a new DAG and starts a first run.

### Keeping it stopped

Suspend the DAG first, and then stop the active run. This works for both policies, and also during the wait.

- The UI has a switch that suspends a DAG. In the API, it is `POST /api/v1/dags/{fileName}/suspend`.
- Suspending a DAG does not end its run. A restart or a retry that still waits in the queue is dropped, also a retry
  that a person asked for.
- A person can still start a run by hand. No run follows it.

After you resume the DAG, Dagu starts a run by itself. The exception is an `unless-stopped` DAG whose last run was
stopped: it stays stopped until somebody starts it.

`dagu stop <dag>` alone changes nothing during the wait, because there is no run to stop. The next run starts as
planned.

## Runs started by hand

When a service DAG has no active run, you can start one yourself at any time. This brings a stopped DAG back, and it
skips a long wait. After your run, Dagu goes on with the next one.

Next to an active run, Dagu refuses the start and changes nothing:

| Way to start | Result |
| --- | --- |
| `dagu start`, `dagu enqueue`, `dagu retry` | An error, and an exit code other than 0 |
| API request, webhook | Status `409` |
| MCP tool | Error code `conflict` |

The error names the active run:

```text
a DAG with a restart_policy has one run at a time: run 01JC3 of DAG worker is running
```

- A run that still waits for a worker also blocks other starts, but for 5 minutes at most.
- The current DAG file decides whether the DAG is a service DAG. So Dagu also refuses a retry of a run from the time
  before the policy.
- `dagu start --name <other name>` starts a run of another DAG, so Dagu does not refuse it.
- When two people start a run at the same moment, both starts can be accepted. The run that comes second then ends as
  `failed`.

### `dagu restart`

`dagu restart` always fails for a service DAG. It stops nothing and starts nothing:

```text
DAG worker sets restart_policy "always", so the scheduler starts its runs: stop the running run instead (with unless-stopped, start the DAG again after the stop)
```

It also fails when the DAG has no run, or got its policy after the last run started.

## Changing the DAG file

Dagu notices a change of the file by itself. An active run keeps the definition with which it started, and the next run
uses the new one. To apply a change now:

- **With `always`**, stop the active run. The next one starts after the wait.
- **With `unless-stopped`**, stop the active run, and then start a run by hand.

Some changes have an effect of their own:

| Change | Effect |
| --- | --- |
| A new `restart_wait_sec` | It applies at once, also to a wait in progress. |
| A restart policy for a DAG that had none | Dagu starts a run, unless one is active. |
| The restart policy or the whole file is gone | The active run goes on. No run follows it. |
| The file has an error | The active run goes on. No run follows it until the file is valid. |

A fix of the file does not shorten a wait after quick failures.

## After a restart or a crash

Dagu can keep a program running only while Dagu itself runs. Let the operating system start Dagu when the computer
starts.

| What happens | What Dagu does |
| --- | --- |
| The scheduler restarts. | The active run goes on, and Dagu starts no second one. When the run ended in the meantime, the next one starts once the scheduler is back. The count of quick failures starts again. |
| Only the web server restarts. | Nothing changes for service DAGs. |
| The process of the run is killed. | After about 2 minutes, Dagu notices it and marks the run as `failed`. The next run starts after the wait. |
| The computer crashes. | Once the scheduler is back, the same happens as after a killed process. |
| A worker is lost with the active run. | Dagu marks the run as `failed`. The next run can go to another worker. |
| A crash loses a run that waited in the queue. | After 5 minutes, Dagu marks the run as `failed`. The next run starts after the wait. |

Some service managers, such as systemd with its default settings, end the active runs together with Dagu. The
configuration key `signal_handling.enable_propagation` has the same effect. Nobody stopped such a run, so the next one
starts when Dagu is back.

## Old runs

A service DAG can have thousands of runs a day. So Dagu limits their number, and not their age: without a setting, it
keeps the latest 100 runs. For any other DAG, it keeps the runs of 30 days.

| Setting | Place | Effect on a service DAG |
| --- | --- | --- |
| `hist_retention_runs` | DAG file or base configuration | Dagu keeps this number of runs. |
| `hist_retention_days` | DAG file | Dagu keeps the runs of this number of days. With `0`, it keeps the latest 100 runs, also when the base configuration has `hist_retention_runs`. |
| `hist_retention_days` | Base configuration | None |
| `dag_runs.retention_days` | Server configuration | None, unless the DAG file has `hist_retention_days`. Then the longer of the two applies. |

A DAG file can have only one of the two `hist_retention` keys. It wins over the base configuration.

Each time a run of the DAG starts, Dagu removes the older runs over the limit, with their logs. It never removes an
active run. It does not remove the runs that a worker executed. To remove these, use
`dagu cleanup --retention-days <days> <dag>`. The [run history](100-service-run-history.md#how-long-the-history-lives)
stays after the runs are gone.

### Removal by the server setting

With a `dag_runs.retention_days` of 1 or more, the scheduler also removes old runs by itself: 5 minutes after it
starts, and then once a day. This also reaches a DAG that starts no more runs.

For a service DAG with `hist_retention_days` in its file, this removal:

- takes only runs that are older than the longer of the two settings. The shortest setting is one day, so a run of the
  last 24 hours always stays.
- leaves the 10 latest runs, however old they are. They tell Dagu whether a person stopped the DAG.

It takes no run of a service DAG that keeps a number of runs.

## Validation errors

These errors make a DAG file invalid:

| Case | Key in the error | Message |
| --- | --- | --- |
| An unknown value | `restart_policy` | `invalid restart_policy "on-failure": must be "no", "always", or "unless-stopped"` |
| No wait, or a wait below 1 | `restart_wait_sec` | `restart_wait_sec must be at least 1 when restart_policy is "always"` |
| A `schedule` in the same file | `restart_policy` | `restart_policy cannot be combined with schedule` |
| A `retry_policy` at the root of the same file | `restart_policy` | `restart_policy cannot be combined with retry_policy` |
| Both `hist_retention` keys in the same file | `hist_retention_runs` | `hist_retention_days and hist_retention_runs cannot both be specified` |
| `always` or `unless-stopped` in the base configuration, which makes every DAG that uses it invalid | `restart_policy` | `restart_policy cannot be set in the base configuration: set it in the DAG that needs it` |

An empty `schedule` is no schedule, so it is valid.
