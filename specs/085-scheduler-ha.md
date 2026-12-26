# Spec 085: Scheduler High Availability

Several schedulers can work for the same Dagu data. One of them starts the runs, and the others wait. When the one that
works fails, another takes over by itself, so the schedules go on without an operator.

## Scope

This spec defines:

- how one of several schedulers becomes the active one, and how another takes over
- what the hosts of these schedulers need in common
- how long no scheduler is active after a failure or a stop
- what happens to the runs that were due or in progress at that time
- how an operator sees which scheduler is active

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The key `schedule` | [Spec 063](063-schedule.md) |
| The keys `catchup_window` and `overlap_policy` | [Spec 002](002-yaml-schema.md#root-fields) |
| The record of missed slots, and how to run them later | [Spec 086](086-backfill.md#missed-slots) |
| DAGs that Dagu keeps running, after a restart or a crash | [Spec 080](080-restart-policy.md#after-a-restart-or-a-crash) |
| Schedules of several namespaces | [Spec 102](102-namespaces.md#scheduling) |
| Workers that go offline | [Spec 088](088-node-inventory.md#offline-workers) |
| API keys when several web servers share the data | [Spec 112](112-api-keys-and-service-accounts.md#several-servers-with-one-data-directory) |

## Example: the host of the active scheduler fails

Hosts A and B both reach a shared folder at `/srv/dagu`. Each of them runs a scheduler with this folder:

```sh
DAGU_HOME=/srv/dagu dagu scheduler
```

The scheduler of host A started first, so it is active. The one of host B waits:

```text
$ curl http://host-a:8090/health
{"status":"healthy","role":"active"}

$ curl http://host-b:8090/health
{"status":"healthy","role":"standby"}
```

The shared folder has a DAG that runs every hour:

```yaml
schedule: "0 * * * *"
steps:
  - run: ./report.sh
```

Then host A loses its power:

| Time | What happens |
| --- | --- |
| 09:59:45 | Host A fails. No scheduler is active. |
| 10:00:00 | A run of the DAG is due, but nothing starts it. |
| 10:00:25 at the latest | Host B takes over. After its startup, it starts the run of 10:00. |
| 11:00:00 | Host B starts the next run on time. |
| 11:20:00 | Host A is back, and its scheduler starts. It waits, because host B is active. |

The run of 10:00 started a little late, but it started, and only once.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG.
- **Queue**: the line in which runs wait.
- **Scheduler**: the part of Dagu that starts the runs of schedules and queues. `dagu scheduler` runs only this part.
  `dagu start-all` runs it together with the web UI.
- **Active scheduler**: the one scheduler that starts runs.
- **Standby**: a scheduler that waits to become active.
- **Data directory**: the folder in which Dagu keeps its runs and its state, set by `paths.data_dir`. By default, it is
  `data` in the folder that `DAGU_HOME` names.
- **Lock**: a mark in the data directory that only one scheduler can hold. The active scheduler renews it every few
  seconds, to show that it still works.
- **Slot**: one time at which the recurring start schedule of a DAG fires, such as 10:00 today.
- **Catch-up**: the runs that a scheduler starts later for slots that it missed.

## Running a second scheduler

Start `dagu scheduler` or `dagu start-all` on another host, with the same data directory. No setting is needed.

All schedulers with the same data directory compete for its lock. The one that holds it is active, and all others are
standbys:

- Only the active scheduler starts the runs of schedules, and takes runs from the queues.
- A standby never takes over from a scheduler that still renews the lock.
- No host has priority. A scheduler that comes back after a failure stays a standby while another one is active.

Let a service manager, such as systemd, restart the scheduler on each host. A scheduler that [loses the
lock](#when-the-active-scheduler-cannot-renew-the-lock) ends, and is a standby again only after a restart.

A scheduler that cannot use the data directory when it starts ends with an error, so a wrong path does not stay unnoticed.
Once it is a standby, it waits through errors of the storage.

## What both hosts need

| Both hosts need | Reason |
| --- | --- |
| The same data directory and DAG directory, on storage that both reach. The same `DAGU_HOME` gives both. | The lock, the runs, the queues and the DAG files are there. |
| The same path of the data directory | The path is part of the [run ID of each slot](#no-slot-runs-twice). With different paths, a slot can run twice after a takeover. |
| The same configuration, also the time zone in `tz` | The active scheduler uses the configuration of its own host. With another time zone, schedules fire at other times after a takeover. |
| The same `scheduler.lock_stale_threshold` | A standby with a shorter value can take over while the other scheduler is still active. |
| Clocks that agree | The active scheduler reads the time of the schedules from its own clock. Dagu also compares clocks to find runs that died. |
| The programs and files that the steps use | A run executes on the host whose scheduler starts it, unless the DAG sends it to a worker. |

The takeover itself does not depend on the clocks. A standby measures on its own clock how long nobody renewed the lock.

## How long no scheduler is active

| What happens to the active scheduler | A standby takes over within | Setting |
| --- | --- | --- |
| It stops cleanly, for example for an upgrade. | 5 seconds | `scheduler.lock_retry_interval` |
| It is killed, or its host fails. | 40 seconds | `scheduler.lock_stale_threshold` plus twice `scheduler.lock_retry_interval` |
| It can no longer reach the storage, but the standby can. | 40 seconds | The same |

The times are those of the default [settings](#settings). Add the time that the new scheduler needs to start. It first
reads all DAG files, so this time grows with their number.

**Without a standby**, a scheduler that crashed finds its own old lock when it starts again. It becomes active only after
`scheduler.lock_stale_threshold`, 30 seconds by default, even when the lock is very old.

## When the active scheduler cannot renew the lock

An active scheduler renews the lock every 7 seconds, or every quarter of `scheduler.lock_stale_threshold` when that is
shorter. After a failure it goes on and tries again, so a short problem of the storage does no harm.

It stops being active in two cases:

- **It had no successful renewal for 23 seconds.** This is `scheduler.lock_stale_threshold` minus the time between two
  renewals. A renewal that hangs is not successful.
- **It finds that the lock is no longer its own.**

From this moment, it starts no run. Then the whole process ends:

- The exit code is not 0, so a service manager can restart it.
- `dagu start-all` ends too. Otherwise, its web UI would run on without a scheduler.
- A process that cannot stop cleanly within 10 seconds ends anyway.

A standby that gets the lock renews it once before it becomes active. When that does not succeed in the same 23 seconds,
or the lock is no longer its own, it ends in the same way.

## No slot runs twice

The active scheduler starts at most one run for each slot, also around a takeover. Two rules ensure this:

- **The old scheduler stops first.** Without a renewal, it gives up after 23 seconds. A standby waits for 30.
- **Each slot has one run ID.** Dagu refuses a second run with the same ID. A run on time and a catch-up run of the same
  slot have the same ID, so only one of them can start.

While Dagu cannot read the existing runs, it cannot tell whether a slot already ran, so it starts no run for the slot.

A person can still run a slot again, for example with a [backfill](086-backfill.md#slots-that-already-ran).

### The run ID of a slot

The ID has the form `sched-<hash>-<time>`, with the time of the slot in UTC. The hash comes from the name of the DAG and
a **slot seed**:

| Namespaces | Slot seed |
| --- | --- |
| Off | The path of the data directory |
| On | The slot seed of the namespace, as in [Spec 102](102-namespaces.md#scheduling) |

So two Dagu installations with different data directories never use the same ID.

## Missed slots

A slot is missed when it comes due while no scheduler is active. The next active scheduler makes up for some of these
slots:

| How the last active scheduler ended | Slots that the next one makes up for |
| --- | --- |
| By a failure, so it did not release the lock | The slots of the last 2 minutes. For a DAG with a longer `catchup_window`, the slots in this window. |
| By a clean stop | Only the slots in the `catchup_window` of the DAG |

The 2 minutes are the setting `scheduler.failover_recovery_window`. With the default settings, a takeover is faster than
that, so a DAG needs no `catchup_window` for it.

- **The default window.** The base config that Dagu creates on its first start sets `catchup_window: "6h"`. It holds for
  every DAG that does not set the key itself. `catchup_window: ""` turns it off for one DAG.
- **The first start.** The first scheduler of a new data directory also makes up for the slots in the `catchup_window`,
  although no scheduler ran before.
- **The current minute.** The new scheduler also starts the runs that are due in the minute in which it becomes active,
  except for a DAG with [missed slots](#how-the-missed-slots-run).
- **Planned runs.** After a failure, the new scheduler also starts the runs of the last 2 minutes that the failed one had
  planned, but not started.
- **A slow startup.** When slots come due while the new scheduler is still starting, it makes up for them only for a DAG
  with a `catchup_window`.
- **No queues.** With `queues.enabled: false`, Dagu makes up for no slot, because catch-up runs go through the queue.

Slots that Dagu does not make up for [count as missed](086-backfill.md#which-slots-count-as-missed), because no scheduler
ran. An operator can run them with a backfill.

### How the missed slots run

- The oldest slot runs first. The scheduler queues at most one missed slot of a DAG each minute, and at most the newest
  1,000 in total.
- **New slots can get lost.** In a minute in which the scheduler queues a missed slot, it starts no other run of this DAG.
  A slot that comes due in this minute never runs, and does not count as missed. This matters for a DAG that runs every
  few minutes. After an outage of 30 minutes, a DAG that runs every minute makes up for 30 slots, and loses
  about as many new ones.
- The trigger type of these runs is `catchup`.
- While another run of the DAG is active, `overlap_policy` decides. With the default, `skip`, the missed slot is dropped.
- When a scheduler stops in the middle of a catch-up, the next one goes on with the slots that are left, within the same
  window. It drops them when the start schedules of the DAG changed while no scheduler ran.

### Other times of a schedule

- **A start at a single date and time** never gets too old. It runs as soon as a scheduler is active, if a scheduler had
  read the DAG file before that time.
- **Times at which a schedule stops or restarts a run** are not made up for.

## Runs in progress when a scheduler stops

| What happens | Runs in progress |
| --- | --- |
| The scheduler stops, crashes or loses the lock, and its host works. | They go on to their end, whether they came from a schedule or a queue. |
| The host fails. | They end. The new active scheduler marks them as `failed`, by default within about 4 minutes of the failure. |
| Either of these, and the run is on a worker on another host. | It goes on. The coordinator follows this run, not the scheduler. |

Runs that wait in a queue stay there. The new active scheduler starts them.

**Runs that stop with the scheduler.** Two things can end the runs together with their scheduler:

- `signal_handling.enable_propagation: true` in the server configuration. A scheduler that gets SIGINT or SIGTERM then
  sends this signal to the runs that it started. The default is `false`.
- A service manager or a container that ends all processes of the scheduler together, as systemd does by default.

**The same DAG after a host failure.** For up to 90 seconds, Dagu takes the lost run for a run in progress. A slot of the
same DAG that comes due in this time is skipped, as during any run.

## Which scheduler is active

### The health endpoint

`dagu scheduler` answers `GET /health` on `scheduler.port`, also as a standby. The answer has the `role` of the scheduler,
as in the [example](#example-the-host-of-the-active-scheduler-fails).

| Request | Active scheduler | Standby |
| --- | --- | --- |
| `GET /health` | `200` | `200` |
| `GET /health?role=active` | `200` | `503` |

A load balancer or a probe can use the second request to find the active scheduler.

`dagu start-all` does not have this endpoint. Its web UI and API show the role instead.

### The web UI, the API and the metrics

Each web server with the same data directory shows the schedulers of all hosts:

| Place | What it shows |
| --- | --- |
| The page **System Status** | Each scheduler with its host. A standby has the mark **Standby**. |
| `GET /api/v1/services/scheduler` | Each scheduler with `host` and `status`. The status is `active`, or `inactive` for a standby. |
| `GET /api/v1/metrics` | `dagu_scheduler_instances{status}`, the number of schedulers with the status `active` or `standby` |

A scheduler that died still counts for about 30 seconds in these places.

When two schedulers both stay active, they do not use the same data directory. Each of them then runs all its schedules.

## Settings

These keys belong to the server configuration. A duration has a unit, as in `30s` or `2m`.

| Key | Default | Meaning |
| --- | --- | --- |
| `scheduler.lock_stale_threshold` | `30s` | How long the lock must go without a renewal before a standby takes it |
| `scheduler.lock_retry_interval` | `5s` | How often a standby tries to get the lock |
| `scheduler.failover_recovery_window` | `2m` | How far back a scheduler makes up for missed slots after a failure. `0s` turns this off. |
| `scheduler.port` | `8090` | The port of the health endpoint. Two schedulers on one host need different ports. `0` turns the endpoint off. |

- **A shorter `lock_stale_threshold`** shortens the gap after a failure. But a shorter problem of the storage is then
  enough to end the active scheduler.
- **A longer `lock_stale_threshold`** can need a longer `failover_recovery_window`, so that the window still covers the
  gap.

## What this spec does not cover

| Not covered | What to do instead |
| --- | --- |
| **A failure of the shared storage.** While no host reaches it, no scheduler is active, and no schedule fires. | Use storage that has its own protection. When it is back, a standby takes over by itself. |
| **Moving a run to another host.** A run of a failed host ends as `failed`. No step goes on where it was. | Give the DAG a [`retry_policy`](002-yaml-schema.md#root-fields). The scheduler then retries the failed run. |
| **Steps that take effect exactly once.** A retry starts an interrupted step from the beginning. | Write the step so that a repetition does no harm. |
| **One address for the web UI and the API.** | Run a web server on both hosts with the same data directory, behind a load balancer. |
