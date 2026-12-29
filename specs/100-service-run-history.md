# Spec 100: Service Run History

A service DAG is a workflow that never ends: Dagu starts a new run each time the last one ends. The run
history shows how such a DAG went over the last hour, day, month or years: how often it ran, how many runs
failed, how long they took, and when it was down.

## Scope

This spec defines:

- which runs the run history counts
- what it keeps of each run, for how long, and what is lost
- the success rate and the uptime of a service DAG
- the disk space that the history needs, and which settings affect it
- the API requests that return the history, and the state of each service DAG
- how the UI shows a service DAG

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The keys `restart_policy` and `restart_wait_sec`, and how many full runs of a service DAG Dagu keeps | [Spec 080](080-restart-policy.md) |
| A step that repeats without end inside one run. It has a history of the same form. | [Spec 083](083-continuous-runs.md) |

Any other DAG has no such history. Dagu only keeps its runs themselves, for a limited time.

## Goal

This DAG checks a host. One second after a check ends, Dagu queues the next one:

```yaml
restart_policy: always
restart_wait_sec: 1
steps:
  - run: ./check.sh
```

When the check is short, a new run starts every 3 to 6 seconds. That is 14,000 to 29,000 runs a day. Dagu
cannot keep the steps and the logs of every one. By default it keeps the latest 100 runs of a service DAG,
which here are the runs of the last 5 to 10 minutes.

The run history fills this gap. It keeps a few numbers about every run instead of the whole run, so an
operator can still see, for example:

- The DAG ran 22,534 times in the last 24 hours, and 3 runs failed, all between 01:00 and 02:00.
- It was down for 20 minutes last month.
- Its runs take twice as long as a year ago.

The history stays small, and a request for it takes about as long after three years as after a day.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Service DAG**: a DAG whose `restart_policy` is `always` or `unless-stopped`.
- **Scheduler**: the part of Dagu that starts the runs of a service DAG.
- **Run record**: everything that Dagu stores about one run, such as its status, its steps and its logs.
- **Retention**: the rules that remove old run records.
- **Run history**: the long-term numbers about the runs of one service DAG. It is separate from the run
  records.
- **Bucket**: the numbers about all runs that started in the same second, minute, hour or day.
- **Outage**: a series of failed runs with no other run in between.
- **Worker**: a Dagu process that executes runs on another host.

## Which runs count

The run history counts every run of a service DAG that ends:

- It does not matter who started the run: the scheduler, a person or an API client.
- A run on a worker counts like a run on the host of the scheduler.
- A run that is retried counts once for each attempt that ends.
- A run that another DAG started as a step does not count.

The run in progress is not in the count yet. It already adds to the [uptime](#uptime).

Dagu looks at the DAG file when the run ends. So a DAG gets its run history when it becomes a service DAG, and
gets no new entries when it stops being one. The history that it has stays, and goes on when the DAG is a
service DAG again.

## What Dagu keeps

### Numbers about each run

Dagu keeps these facts about each run:

- **Start time**, in UTC. A run that never started has the time at which it ended.
- **Duration**. It is 0 for a run that never started.
- **Whether it failed**. Only a run with the status `failed` counts as failed. A run that partially succeeded,
  was stopped or was rejected does not.

While the scheduler runs, the API includes a run at most 5 seconds after its end.

### Buckets

Dagu does not keep these facts for single runs for long. It puts the runs into buckets of four sizes, and
drops the smaller buckets first:

| Bucket | Kept for |
| --- | --- |
| 1 second | 24 hours |
| 1 minute | 7 days |
| 1 hour | 30 days |
| 1 day | No limit |

A bucket has the number of runs and of failed runs, and the shortest, the longest, the median and the 95th
percentile of the durations. A bucket of a day starts at 00:00 UTC.

A run is in the bucket in which it started, even when it lasts for days.

### Events

Dagu also keeps the moments at which something changed:

| Event | When it happens | What it holds |
| --- | --- | --- |
| `failed` | A run fails and starts an outage. It repeats once an hour while the outage goes on. | The ID and the error of the run, and the number of failed runs so far |
| `recovered` | The first run that does not fail ends the outage. | The ID of the run, the number of failed runs, and the length of the outage |
| `gap` | No run started for more than `restart_wait_sec` plus 60 seconds after a run that succeeded, also partially. | The ID of the run that ends the gap, and the length of the gap |

The error is the one of the run, or else of its first failed step. Dagu keeps its first 256 bytes.

A gap can have several causes: no scheduler was running, the DAG was suspended, or the run had to wait in a
queue. A gap appears once the run that ends it has ended too.

There is no gap after a failed run, since the outage already covers that time. There is none after a run that
was stopped or rejected either.

### How long the history lives

The run history of a DAG stays in each of these cases:

- Run records are removed, by the retention, by `dagu rm --history`, by `dagu cleanup` or by a person.
- The DAG is no longer a service DAG.
- The DAG file is deleted.

The history belongs to the name of the DAG, as [its runs do](086-backfill.md#what-a-dag-does-not-keep). When
this name changes, the DAG starts a new history, and the old one stays under the old name. The API and the UI
can read a history only while a DAG has its name.

## What is lost

**The run itself.** After the retention removes a run record, its status, steps and logs are gone. The history
cannot bring them back. Only events hold the ID and the error of a run.

**Single runs after 24 hours.** From then on, the smallest bucket is a minute, which can hold several runs.

**Runs that ended while no scheduler was running.** Without a scheduler, a service DAG does not restart. Only
the run in progress and runs that a person starts can end. When a scheduler starts again, it adds those that
are among the 10 newest runs of the DAG. It does the same for a DAG that has just become a service DAG. Older
runs do not get into the history.

**Runs that Dagu could not write.** When the history cannot be written, for example because the disk is full,
the DAG goes on as usual. The scheduler logs the error, at most once in 30 seconds for each DAG. Once it can
write again, it adds the runs that are still among the 10 newest.

**Old events.** When the events of a DAG need more than 4 MiB, Dagu drops the oldest ones.

**Up to one minute of uptime**, when the scheduler crashes.

## Success rate and uptime

Dagu shows two figures for the last 24 hours, 7 days, 30 days and 365 days. They answer different questions:

- **Success rate**: how many of the runs were fine?
- **Uptime**: how much of the time was a run active?

A DAG whose runs all fail can have an uptime of 100 %, and a DAG that was down for a day can have a success
rate of 100 %.

### Success rate

The success rate is the number of runs that did not fail, divided by the number of all runs in the window.
A window with no run has no success rate.

### Uptime

The uptime is the share of the window in which the DAG was active:

| Time | Active |
| --- | --- |
| A run, from its start to its end, also when it fails | Yes |
| The run in progress, from its start until now | Yes |
| A pause of at most `restart_wait_sec` plus 10 seconds between two runs | Yes |
| A longer pause, for example while no scheduler runs or the DAG is suspended | No |
| A run that waits in the queue | No |

A short pause counts as active because the DAG works as its author wants. With `restart_wait_sec: 1`, a pause
of 11 seconds is active, but the 20 seconds in which a scheduler was stopped are not.

A failed run does not lower the uptime. But when runs keep failing quickly, the scheduler waits longer between
them, and these longer pauses are not active.

More rules:

- A window that starts before the first recorded run counts from that run.
- When Dagu knows nothing about the activity in a window, the uptime is unknown, not 0. The API then leaves the
  field out, and the UI shows a dash. An uptime of 0 means that no run was active.
- Dagu measures the uptime in whole buckets. A window can therefore be shorter than its name, by less than one
  bucket.
- A new value of `restart_wait_sec` does not change the uptime of the past.

**Long runs.** A run that lasts longer than a bucket adds active time to every bucket that it covers. But it is
counted only in the bucket in which it started. For a run from 00:30 to 03:30, the buckets of an hour are:

| Bucket | Runs | Active time |
| --- | --- | --- |
| 00:00 | 1 | 30 minutes |
| 01:00 | 0 | 60 minutes |
| 02:00 | 0 | 60 minutes |
| 03:00 | 0 | 30 minutes |

## Disk space and settings

### Space for the history

| Part of the history of one DAG | Disk space |
| --- | --- |
| Runs of the last 24 hours | At most 3 MiB for 86,400 runs, plus at most 1 KiB for each failed run |
| Each older day | A fixed amount, whatever the number of runs |
| Events | At most 4 MiB |

86,400 runs a day are one run each second. A service DAG starts at most half as many.

The memory that the scheduler and the server need does not grow with the number of runs.

### Space for the run records

The run records need far more space: about 40 KiB for each run of a short DAG. Their retention does not touch
the history, so it can be short. Dagu records a run in the history before it starts the next one. No run is
missing even when `hist_retention_runs: 1` keeps only one run record.

### Settings

The run history has no settings of its own. The times and sizes in this spec are fixed. These settings have an
effect on it, or on the run records:

| Setting | Effect |
| --- | --- |
| `restart_policy` | Makes the DAG a service DAG, which has a run history |
| `restart_wait_sec` | Decides how long a pause can be before it lowers the uptime or becomes a gap |
| `hist_retention_runs`, `hist_retention_days` and `dag_runs.retention_days` | Limit only the run records ([Spec 080](080-restart-policy.md)) |

## Reading the history through the API

Three requests return the history of one DAG:

| Request | Result |
| --- | --- |
| `GET /api/v1/dags/{fileName}/run-history/samples` | Runs, failures, durations and active time in buckets, for a chart |
| `GET /api/v1/dags/{fileName}/run-history/events` | The events, the newest first |
| `GET /api/v1/dags/{fileName}/run-history/availability` | The success rate and the uptime of the four windows |

A service DAG that has no history yet gets a normal answer with no buckets, no events and counts of 0.

| Status | Cause |
| --- | --- |
| `400` | A parameter is invalid or out of its range, `from` is after `to`, or `before` is not a valid cursor. |
| `404` | The DAG does not exist, or it is not a service DAG and has no run history. The message is then `DAG <name> has no run history`. |

### Buckets of a window

`run-history/samples` takes these parameters:

| Parameter | Default | Meaning |
| --- | --- | --- |
| `from`, `to` | The last 24 hours | The window, as RFC 3339 times. `from` alone means until now. `to` alone means the 24 hours before it. |
| `points` | `600` | The most buckets in the response, from 10 to 2000 |

Dagu chooses the size of the buckets. It takes the smallest one that it still keeps for the whole window and
that needs at most `points` buckets. When even buckets of a day are too many, the response has only the newest
days of the window.

The response has these fields:

| Field | Meaning |
| --- | --- |
| `resolutionSeconds` | The size of the buckets: `1`, `60`, `3600` or `86400` |
| `from`, `to` | The window that the response covers |
| `uptime` | The uptime of the window, from 0 to 1. It is absent when unknown. |
| `buckets` | The buckets, from the oldest to the newest |

A bucket has these fields:

| Field | Meaning |
| --- | --- |
| `time` | The start of the bucket, in UTC |
| `count`, `failures` | The runs that started in the bucket, and how many of them failed |
| `minMs`, `maxMs` | The shortest and the longest duration, in milliseconds |
| `p50Ms`, `p95Ms` | The median and the 95th percentile of the durations. Both are close estimates. |
| `upMs` | The active time in the bucket, in milliseconds. It is absent when there is none, and in buckets of a second. |

A bucket in which no run started and no run was active is not in the list. The run in progress adds to `upMs`
and `uptime`, but not to `count`.

This is a part of the response for a window of a day with `points=24`:

```json
{
  "resolutionSeconds": 3600,
  "from": "2026-11-07T00:00:00Z",
  "to": "2026-11-08T00:00:00Z",
  "uptime": 1,
  "buckets": [
    {"time": "2026-11-07T00:00:00Z", "count": 941, "failures": 0,
     "minMs": 101, "maxMs": 162, "p50Ms": 118, "p95Ms": 139, "upMs": 3600000},
    {"time": "2026-11-07T01:00:00Z", "count": 938, "failures": 3,
     "minMs": 99, "maxMs": 2410, "p50Ms": 119, "p95Ms": 141, "upMs": 3600000}
  ]
}
```

### Events of a DAG

`run-history/events` takes these parameters:

| Parameter | Default | Meaning |
| --- | --- | --- |
| `from`, `to` | No limit | The window, as RFC 3339 times. An event at the time `to` is not in it. |
| `limit` | `100` | The most events in the response, from 1 to 500 |
| `before` | None | `nextCursor` of the previous response, to get the next page of older events |

The response has `events`, and `nextCursor` while there are older events. A cursor stops being valid when Dagu
drops its event. The fields of an event depend on its `kind`:

| Field | `failed` | `recovered` | `gap` |
| --- | --- | --- | --- |
| `time` | The start of the run | The start of the run | The end of the run before the gap |
| `runId` | The failed run | The run that ended the outage | The run that ended the gap |
| Other fields | `message`, `failedCount` | `failedCount`, `outageSeconds` | `gapSeconds` |

`message` is absent when the run gave no error. `failedCount` is the number of failed runs in the outage up to
this event.

This event comes from a scheduler that was stopped for 20 minutes:

```json
{"time": "2026-11-07T03:12:04.210Z", "kind": "gap",
 "runId": "restart-1d990191e433-20261107T031204", "gapSeconds": 1200}
```

### Success rate and uptime of a DAG

The response of `run-history/availability` has these fields:

| Field | Meaning |
| --- | --- |
| `windows` | One entry for each of the windows `24h`, `7d`, `30d` and `365d` |
| `totalCount` | All runs that the history ever counted |
| `streak` | The runs since the last failure |
| `lastFailureAt` | The time of the last failure. It is absent when no run ever failed. |

For a failure more than 24 hours ago, `streak` and `lastFailureAt` are less exact
([Spec 083](083-continuous-runs.md)).

An entry of `windows` has `window`, `count`, `failures`, `availability` and `uptime`. `availability` is the
success rate, from 0 to 1. It is absent when the window has no run. `uptime` is absent when it is unknown.

## Reading the state of the service DAGs

The history tells about the past. `GET /api/v1/service-dags` tells what each service DAG does now. The topic
`servicedags` of the event stream sends the same list when it changes, at most every two seconds.

| `state` | Meaning |
| --- | --- |
| `running` | A run is active. |
| `waiting` | A run waits for a person, for example for an approval. |
| `restarting` | The next run follows, or already waits in the queue. The last run succeeded, or was stopped and the policy is `always`. |
| `failing` | The last run did not succeed, and the next run follows. Or Dagu cannot read the state, and `readError` says why. |
| `pending` | The DAG has not run yet, or a run that the scheduler did not start waits in the queue. |
| `suspended` | The DAG is suspended and gets no new run. |
| `stopped` | A person stopped the last run, and the policy is `unless-stopped`. |

Two fields tell about the next run in the states `restarting` and `failing`:

- `nextRestartAt` is the time at which the next run is due. It is absent while that run already waits in the
  queue, and while the restarts are on hold.
- `restartHold` says that the restarts are on hold, so that no run follows. It is `paused` when a person paused
  the scheduler, and `noScheduler` when none is running.

`consecutiveFailures` is the number of the newest ended runs in a row that did not succeed, up to 10. A run
that a person stopped ends the row and does not count.

A change of a DAG file outside Dagu shows within 30 seconds.

**Lists of runs.** A service DAG would fill any list of runs. With `excludeServiceDAGRuns=true`,
`GET /api/v1/dag-runs` leaves out all runs of service DAGs, whoever started them.

## Reading the activity of many DAGs

A client that shows a list of DAGs needs the recent activity of each one. Two requests give it without one
request for each DAG: the first reads the activity, and the second tells when to read it again.

### Activity of a list of DAGs

`GET /api/v1/dag-list-activity` gives the activity in a window that ends now. It covers every kind of DAG, not
only service DAGs. Both parameters are required:

| Parameter | Meaning |
| --- | --- |
| `fileName` | A DAG, by its `fileName` in `GET /api/v1/dags`. Repeat it for up to 100 DAGs. |
| `window` | The length of the window in seconds, from 60 to 604800, which is 7 days |

A missing or invalid parameter gets `400`.

The response has `dags`, with a `fileName` and an `activity` for each DAG, in the order of the request. It
leaves out a DAG that does not exist or that the caller cannot see. `errors` lists what the server could not
read, and `readAt` is the time of the read on the server.

The fields of `activity` depend on the DAG:

| Field | Service DAG | Any other DAG |
| --- | --- | --- |
| `runs` | Empty | The runs that started in the window and the runs in progress, the last started first, at most 60 |
| `truncated` | `false` | `true` when there can be more runs than `runs` lists |
| `buckets`, `resolutionSeconds`, `uptime` | As in [Buckets of a window](#buckets-of-a-window), with at most 60 buckets | Absent |

Two kinds of runs are not in `runs`: a run that never started, and a
[backfill run](086-backfill.md#backfill-runs-in-lists-of-runs). A run in progress that was created more than two
windows ago is there only while it is the latest run of the DAG.

This is the entry of a service DAG for `fileName=check_host&window=86400`:

```json
{
  "fileName": "check_host",
  "activity": {
    "runs": [],
    "truncated": false,
    "resolutionSeconds": 3600,
    "uptime": 1,
    "buckets": [
      {"time": "2026-11-07T00:00:00Z", "count": 941, "failures": 0,
       "minMs": 101, "maxMs": 162, "p50Ms": 118, "p95Ms": 139, "upMs": 3600000}
    ]
  }
}
```

### DAGs whose runs changed

`GET /api/v1/dag-run-changes` lists the DAGs whose runs changed state lately. The topic `dagrunchanges:all` of
the event stream sends the same list once a minute.

```json
{
  "since": "2026-11-07T01:58:12.041Z",
  "readAt": "2026-11-07T02:00:03.517Z",
  "changes": [{"fileName": "etl", "changedAt": "2026-11-07T01:59:47.209Z"}]
}
```

`changes` has each DAG of the [namespace](102-namespaces.md#api) once, with its latest change, the newest first.
The list is complete from `since` to `readAt`. The server keeps a change for 3 minutes, and at most 2000 DAGs.
`since` moves forward when the server drops a change, and when it starts.

A client reads the activity of a DAG again in these cases:

- `changedAt` of the DAG is at or after the `readAt` of the activity that the client has.
- The client read that activity before `since`, so it can have missed a change.
- The DAG is a service DAG, and its newest bucket ended 15 seconds ago or earlier. The run in progress adds
  active time, but is not a change.

The list needs the event store, which `event_store.enabled` turns on by default. Without it, the request gets
`501`, and the topic fails with the code `unsupported_topic`.

## User interface

In the UI, a number of runs over 999 shows in a short form, such as `34k`
([Spec 083](083-continuous-runs.md)). Its tooltip has the whole number.

### Activity panel

The Activity panel on the page of a service DAG shows its run history:

- **Figures.** The uptime and the success rate of each window, the current streak, the last failure, and the
  number of all runs.
- **Chart.** Each bar is a bucket, and its height shows how long the runs took. Failed runs are red. A click on
  a bar lists the events of its time. The chart opens with the last 24 hours. It can show from one hour to
  three years, and it can be zoomed. The choice does not change the chart of a DAG that is not a service DAG.
- **Run in progress.** A band under the bars runs from its start to now. A click on it opens the run.
- **Events.** A gap shows for how long there was no run.

The tab History lists all run records that Dagu still has, whatever window the chart shows. When the chart
starts before the oldest of them, the panel says so and gives its time.

### Workflows list

The row and the card of a service DAG look different from those of other DAGs.

**Strip.** A strip of at most 60 cells shows the last 24 hours. Beside it are the number of runs and the uptime,
or the success rate when the uptime is unknown.

| Cell | Meaning |
| --- | --- |
| Green | No run failed, and the DAG was active. This includes a time in which no run started because one was in progress. |
| Amber or red | Some runs failed. Red means that a larger share of them did. |
| Empty | No run started, and none was active. |

A pointer on the strip, a click or the keyboard opens more figures: the uptime and the success rate of 7 days,
the runs in the window, the last failure, and the longest gap. That gap is the longest series of cells in
which no run started, so a long run can cause one too.

**State.** The column Last Run shows the state of the DAG instead of a time. The states `running` and
`restarting` both read Healthy, since a restart is normal here. No other DAG reads Healthy.

**Schedule.** The column has the switch that suspends the DAG, and the word Service. While the DAG waits for its
next run, the column also says when that run starts.

**Start and Retry.** The scheduler starts the runs, so the row shows Auto in place of these two buttons while a
run is active, and in the states `restarting` and `failing`. The buttons come back when no run would follow: in
the states `pending`, `suspended` and `stopped`, while the restarts are
[on hold](#reading-the-state-of-the-service-dags), and when Dagu cannot read the state. Stop is always there.

The list follows the runs of service DAGs at most every 10 seconds. A change of any other DAG shows at once.

### Page of a service DAG

The page and its command palette follow the same rule for Start and Retry as the list. While the scheduler
starts the runs, nothing on the page starts one by hand, such as saving and running a draft.

With the policy `always`, a stopped run is followed by a new one. The tooltip of Stop says after how many
seconds, unless the DAG is suspended or its restarts are on hold.

### Runs page

The Runs page does not list the runs of service DAGs, since they would hide all others. It shows a card for each
service DAG above the list instead. DAGs that fail or wait for a person come first. A card shows:

- the name and the state of the DAG
- how long its run is up, when the next run starts, or why none starts
- how many runs failed in a row, `10+` at most, and the error of the last one
- the strip of the [Workflows list](#workflows-list)

A click on the card opens the page of the DAG. A button on it lists the latest runs of the DAG.

With a filter on the name, the run ID, the status or the labels, the page lists the matching runs of service
DAGs too, and shows no cards. A filter on the dates keeps the cards.
