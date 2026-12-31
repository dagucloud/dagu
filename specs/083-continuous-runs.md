# Spec 083: Continuous Runs

A continuous step is a step that repeats with no limit inside one run, such as a check that runs every second for
years. Dagu keeps a long-term history of such a step. It shows how the check went over the last hour, day, month
or years, while the disk space and the pages of the run stay small.

## Scope

This spec defines:

- which steps are continuous, and what ends them
- what Dagu keeps of each execution, for how long, and what is lost
- how often Dagu writes the status of such a run, and how large its logs get
- the API requests that return the history of a step
- how the UI shows a continuous step, and when a run reads Healthy
- the short form in which the UI shows large counts

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| `repeat_policy`, and when a step repeats | [Spec 075](075-repeat-policy.md) |
| Service DAGs: DAGs that get a new run each time the last one ends | [Spec 080](080-restart-policy.md) |
| The history of the runs of a service DAG, with its uptime and success rate | [Spec 100](100-service-run-history.md) |
| How a failed or stopped step decides the status of the run | [Spec 013](013-step-run.md#failed-steps-and-run-status) |
| A step without a limit in a workflow test | [Spec 101](101-workflow-tests.md#steps-that-repeat-without-a-limit) |

## Goal

This DAG checks a website. One second after a check ends, the next one starts:

```yaml
steps:
  - id: probe
    run: curl -fsS --max-time 5 https://example.com/health
    repeat_policy:
      repeat: while
      condition: "true"
      interval_sec: 1
```

The condition is always met, so the step also repeats after a failed check. Without `condition`, the first failed
check would end the step.

One run of this DAG can check the website almost 30 million times in a year. Dagu cannot keep the status and the
output of every check. It keeps a few numbers about each one instead, so an operator can still see, for example:

- 99.98 % of the checks of the last 30 days succeeded.
- The website was down for 4 minutes last night, and what `curl` said about it.
- A check takes twice as long as a year ago.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG.
- **Service DAG**: a DAG whose `restart_policy` is `always` or `unless-stopped`.
- **Execution**: one time that a step does its work: the first try, a retry or a repetition. The API calls it a
  **sample**.
- **Failed execution**: an execution whose exit code is not 0.
- **Outage**: a series of failed executions with no successful one in between.
- **History**: the long-term numbers about the executions of one continuous step.
- **Bucket**: the numbers about all executions that started in the same second, minute, hour or day.
- **Child run**: a run that a step of another run starts. The run at the top is the **root run**.
- **Worker**: a Dagu process that runs steps on another host.

## Keeping a program running

There are two ways to keep something running with Dagu:

| | Continuous step | Service DAG |
| --- | --- | --- |
| What repeats | One step, inside one run | The whole DAG, with a new run each time |
| Key | `repeat_policy` with no `limit` | `restart_policy` |
| Shortest pause | None | Some seconds |
| After a crash of the host | The run has ended, and the step with it. | A new run starts. |
| History | Each execution of the step, as long as Dagu keeps the run | Each run, also after Dagu removes the run |

Use a service DAG for a program that should never end, such as a server. Use a continuous step for a short task that
runs often, such as a check.

A continuous step in a service DAG has both advantages. With these two keys, the DAG of the example also starts again
after a crash:

```yaml
restart_policy: always
restart_wait_sec: 15
```

[Spec 080](080-restart-policy.md) defines what happens after a stop of a service DAG, and how to start it again by
hand.

## Continuous steps

### Which steps are continuous

A step is continuous when its `repeat_policy` repeats it and has no `limit`. A `limit` of 0 is no limit either. For
a step with a limit, Dagu keeps no history, and it keeps the output of every execution.

A run can have several continuous steps. Each one has its own history.

The rules of this spec also apply when the step runs on a worker, and when each execution starts a child run. In the
second case, the [status of the run](#status-of-the-run) is an exception.

### What ends a continuous step

- **The repeat policy.** After each execution, it decides whether the step repeats. A failed execution ends the step
  only when the policy says so ([Spec 075](075-repeat-policy.md)).
- **The `timeout_sec` of the step.** It limits a single execution. An execution that reaches it fails the step, and
  the step does not repeat. To go on after a slow execution, let the program limit itself, like `--max-time` in the
  example.
- **The `timeout_sec` of the DAG.** It ends the run, with all its steps.
- **A stop of the run.** The execution in progress has `max_clean_up_time_sec` of the DAG to finish, 5 seconds by
  default. Then Dagu ends it. When it succeeds in time, the step is `succeeded`, so the stopped run can end as
  `succeeded` too. In any other case, also after a stop in the pause between two executions, the step is `aborted`.
- **A crash** of the host, or of the process that executes the run.

After that, only a new run or a retry of the run starts the step again.

A failed execution that does not end the step sends no alert and starts no handler, such as `handler_on.failure`.

A run keeps the definition with which it started. A change of the DAG file reaches a continuous step only with the
next run.

## What Dagu keeps

### Numbers about each execution

Dagu keeps these facts about each execution:

- **Start time**, in UTC.
- **Duration**. Neither the pause before the next execution nor a [wait](#a-wait-before-an-execution) counts.
- **Exit code**. It is `-1` when the step could not start.
- **Message**, only for a failed execution: the last line that it wrote to its standard error. When there is none, it
  is the error that Dagu reports. Dagu keeps the first 256 bytes.

Each try of a `retry_policy` is an execution of its own. An execution that is in progress when the run is stopped does
not get into the history.

The history shows an execution with a delay: after the first execution of a later minute, or when the step ends.
[Events](#events) show at once.

### A wait before an execution

A step with `wait_for` waits before each execution until its conditions are met ([Spec 119](119-wait-for.md)). The
wait is not part of an execution:

- **A wait that ends with the conditions met** does not show in the history. The execution starts at its end, so the
  history, the availability and the chart have nothing of the time of the wait.
- **A wait that reaches its longest time** is a failed execution that could not start. Its start time is the end of the
  wait, its duration is close to 0, its exit code is `-1`, and its message is the text of the wait. It can start an
  outage, with a `failed` event. With `on_wait_timeout: skip`, it does not get into the history, and the step ends as
  [Spec 119](119-wait-for.md#longest-wait) says.
- **A wait that a stop or the `timeout_sec` of the DAG ends** does not get into the history.

### Buckets

Dagu does not keep these facts for single executions for long. It puts the executions into buckets of four sizes, and
drops the smaller buckets first:

| Bucket | Kept for |
| --- | --- |
| 1 second | 24 hours |
| 1 minute | 7 days |
| 1 hour | 30 days |
| 1 day | No limit |

A bucket has the number of executions and of failed ones, and the shortest, the longest, the median and the 95th
percentile of the durations. A bucket of a day starts at 00:00 UTC.

### Events

Dagu also keeps the moments at which something changed:

| Event | When it happens | What it holds |
| --- | --- | --- |
| `started` | The step starts. | Only the time |
| `stopped` | The step ends. | Only the time |
| `failed` | An execution fails and starts an outage. It repeats once an hour while the outage goes on. | The exit code and the message of the execution, and the number of failed executions so far |
| `recovered` | An execution succeeds and ends the outage. | The number of failed executions, and the length of the outage |

Dagu never drops an event of a run that it keeps.

### How long the history lives

The history of a step belongs to its run:

- When Dagu removes the run, the history goes with it.
- A new run of the DAG starts with an empty history.
- A retry of the run starts with an empty history too. The API and the UI then show only the executions since the
  retry.

So the history of a step does not show how a service DAG went across its runs.
[Spec 100](100-service-run-history.md) defines a history that does.

### What is lost

- **After a crash**, the executions of at most one minute are missing.
- **When Dagu cannot write the history**, for example because the disk is full, the step goes on. The executions of
  that time can be missing. When Dagu cannot write already at the first execution, it keeps no history until the step
  starts again. The log of the run has a warning in both cases.

## Availability

The availability is the number of executions that succeeded, divided by the number of all executions in a window. The
windows are the last 24 hours, 7 days, 30 days and 365 days. A window with no execution has no availability.

It counts executions, not time. A time in which the step did not run does not lower it. A continuous step has no
uptime.

### Streak and last failure

The streak is the number of executions since the last failed one.

Dagu drops the exact time of an execution after 24 hours. For an older failure, it only knows the minute, the hour or
the day in which it happened. Then:

- The time of the last failure is the start of that minute, hour or day.
- The streak leaves out the executions that succeeded in the rest of it. The real streak can be longer.

## Status, logs and disk space

### Status of the run

While a continuous step repeats, Dagu writes the status of the run at most once a minute. So the number of executions
on the page of the run, and `doneCount` in the API, can be a minute old.

Dagu writes the status at once when something changes: an outage starts or ends, an execution is retried, or the step
ends.

**A step that starts a child run** is different. Dagu writes the status at each execution, and the status keeps an
entry for each child run. So it grows with the number of executions. Give such a step a
[`limit`](075-repeat-policy.md).

### Step log

Dagu does not keep the output of every execution. The two logs of the step, for the standard output and the standard
error, hold only:

- the output of the last execution
- the output of failed executions
- the lines of the waits before executions

Each log has at most 8 MiB. When it is full, Dagu drops the oldest output, 2 MiB at a time. One execution can write
more than that, since Dagu checks the size after each execution.

### Log of the run

The log of the run, also called the scheduler log, has a line when the step starts or ends, and when an outage starts
or ends. Once an hour, a line gives the number of executions and of failed ones. Single executions have a line only at
the log level `debug`.

### Disk space

| Part of one continuous step | Disk space |
| --- | --- |
| Executions of the last 24 hours | At most 3 MiB for 86,400 executions, plus at most 1 KiB for each failed one |
| Each older day | At most a fixed amount, whatever the number of executions |
| Events | No limit. A check that often fails and recovers adds an event each time. |
| Step log | At most 8 MiB each for the standard output and the standard error |

The status of the run needs less than 2 MiB, however often the step repeats, unless each execution [starts a child
run](#status-of-the-run). 86,400 executions a day are one each second.

The memory that the run and the server need does not grow with the number of executions.

## Reading the history through the API

Three requests return the history of one step. Their paths start with `/api/v1/dag-runs/{name}/{dagRunId}`:

| Request | Result |
| --- | --- |
| `GET .../steps/{stepName}/samples` | Executions, failures and durations in buckets, for a chart |
| `GET .../steps/{stepName}/events` | The events, the newest first |
| `GET .../steps/{stepName}/availability` | The availability of the four windows, the streak and the last failure |

`{dagRunId}` can be `latest`, and `{stepName}` is the name or the ID of the step. In the details of a run, each
continuous step has `continuous: true`.

The requests read only steps of a root run. The steps of a child run have no such requests.

A continuous step that has no execution yet gets a normal answer with no buckets, no events and counts of 0. A request
takes about as long for a run of three years as for a run of a day.

| Status | Cause |
| --- | --- |
| `400` | A parameter is invalid or out of its range, `from` is after `to`, or `before` is not a valid cursor. |
| `404` | The run or the step does not exist, or the step is not continuous. The message is then `step <name> is not a continuous step`. |

### Buckets of a window

`samples` takes these parameters:

| Parameter | Default | Meaning |
| --- | --- | --- |
| `from`, `to` | The last 24 hours | The window, as RFC 3339 times. `from` alone means until now. `to` alone means the 24 hours before it. |
| `points` | `600` | The most buckets in the response, from 10 to 2000 |

Dagu chooses the size of the buckets. It takes the smallest one that it still keeps for the whole window and that needs
at most `points` buckets. When even buckets of a day are too many, the response has only the newest days of the window.

The response has these fields:

| Field | Meaning |
| --- | --- |
| `resolutionSeconds` | The size of the buckets: `1`, `60`, `3600` or `86400` |
| `from`, `to` | The window that the response covers |
| `buckets` | The buckets, from the oldest to the newest. A bucket with no execution is not in the list. |

A bucket has these fields:

| Field | Meaning |
| --- | --- |
| `time` | The start of the bucket, in UTC |
| `count`, `failures` | The executions that started in the bucket, and how many of them failed |
| `minMs`, `maxMs` | The shortest and the longest duration, in milliseconds |
| `p50Ms`, `p95Ms` | The median and the 95th percentile of the durations. Both are close estimates. |

This is a part of the response for a window of a day with `points=24`:

```json
{
  "resolutionSeconds": 3600,
  "from": "2026-11-07T00:00:00Z",
  "to": "2026-11-08T00:00:00Z",
  "buckets": [
    {"time": "2026-11-07T00:00:00Z", "count": 3214, "failures": 0,
     "minMs": 87, "maxMs": 402, "p50Ms": 118, "p95Ms": 164},
    {"time": "2026-11-07T01:00:00Z", "count": 3035, "failures": 41,
     "minMs": 88, "maxMs": 5012, "p50Ms": 119, "p95Ms": 171}
  ]
}
```

### Events of a step

`events` takes these parameters:

| Parameter | Default | Meaning |
| --- | --- | --- |
| `from`, `to` | No limit | The window, as RFC 3339 times. An event at the time `to` is not in it. |
| `limit` | `100` | The most events in the response, from 1 to 500 |
| `before` | None | `nextCursor` of the previous response, to get the next page of older events |

The response has `events`, and `nextCursor` while there are older events. Each event has a `time` and a `kind`, which
is `started`, `stopped`, `failed` or `recovered`. Two kinds have more fields:

| Kind | Other fields |
| --- | --- |
| `failed` | `exitCode`, `message`, `failedCount` |
| `recovered` | `failedCount`, `outageSeconds` |

`failedCount` is the number of failed executions in the outage up to this event. `message` is absent when there is
none.

This response shows an outage of 4 minutes:

```json
{
  "events": [
    {"time": "2026-11-07T01:14:08.994Z", "kind": "recovered", "failedCount": 41, "outageSeconds": 246},
    {"time": "2026-11-07T01:10:02.871Z", "kind": "failed", "exitCode": 28, "failedCount": 1,
     "message": "curl: (28) Operation timed out after 5002 milliseconds"}
  ]
}
```

### Availability of a step

The response of `availability` has these fields:

| Field | Meaning |
| --- | --- |
| `windows` | One entry for each of the windows `24h`, `7d`, `30d` and `365d` |
| `totalCount` | All executions in the history |
| `streak` | The executions since the last failure |
| `lastFailureAt` | The time of the last failure. It is absent when no execution failed. |

An entry of `windows` has `window`, `count`, `failures` and `availability`, a number from 0 to 1. `availability` is
absent when `count` is 0.

## User interface

### Continuous tab

The page of a run with a continuous step has the tab Continuous. It shows the selected step, or the first continuous
step of the run:

- **Figures.** The availability of each window, the current streak, the last failure, and the number of executions.
- **Chart.** Each bar is a bucket, and its height shows how long the executions took. Failed executions are red. A
  click on a bar lists the events of its time. The chart opens with the last 24 hours. It can show from one hour to
  years, and it can be zoomed.
- **Events.** The newest events, with a button that loads older ones.

The step log can be read for the time that the chart shows.

### When a run reads Healthy

A run of a service DAG is meant to run forever, so its page can say Healthy instead of Running. It does so when all of
these are true:

- The status of the run is `running`.
- No step has failed or been rejected.
- When the run has continuous steps, at least one of them runs or waits for its next execution.

Any other run shows its normal status. This includes a running run with a continuous step when the DAG is not a service
DAG.

Healthy does not mean that the last check succeeded. A failed execution does not fail the step while the step repeats,
so a run can read Healthy during an outage. The Continuous tab shows the outage.

### Compact count

A count of executions can reach millions. Where the UI shows one in the graph, in the header, in the list of steps or
in the details of a run, it shortens a count over 999:

| Count | Form | Examples |
| --- | --- | --- |
| 0 to 999 | The number | `742` |
| 1,000 to 9,999 | Thousands with at most one decimal | `1k`, `1.2k` |
| 10,000 to 999,999 | Whole thousands | `34k`, `345k` |
| 1,000,000 to 999,999,999 | The same with `M` | `1.2M`, `31M` |
| 1,000,000,000 and more | The same with `G`, at most `999G+` | `1.2G` |

The short form rounds down, so it never shows more than the real count. The decimal separator is a point in every
language. The tooltip and the text for screen readers have the whole number.
