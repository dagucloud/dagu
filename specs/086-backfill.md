# Spec 086: Backfill

A backfill runs a scheduled DAG for past times of its schedule. Dagu starts one run for each time that still
needs one, from the oldest to the newest.

## Scope

This spec defines:

- which times a backfill runs, and what happens to times that already ran
- how a backfill is started, followed, cancelled and resumed
- how the runs of a backfill share the queue with the normal schedule
- the notice about times that passed while a DAG could not run
- what a DAG keeps when it is renamed, such as its settings and its suspension

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The scheduled time and the window of a run, and how steps read them | [Spec 017](017-built-in-run-context.md#schedule) |
| The backfill actions for AI clients | [Spec 036](036-mcp-execute-tool.md#backfills) |
| Params that an entry of `schedule` sets for its runs | [Spec 063](063-schedule.md#parameter-overrides) |
| Runtime profiles | [Spec 070](070-runtime-profiles.md) |
| Business calendars, which leave out holidays | [Spec 084](084-business-calendars.md#fire-times) |
| What a scheduler runs after an outage | [Spec 085](085-scheduler-ha.md#missed-slots) |
| Steps that wait for the internet, a service or a file | [Spec 119](119-wait-for.md) |
| The key `dates`, which gives a run the dates of its data | [Spec 097](097-derived-dates.md) |

## Goal

A new DAG needs the data of last month, a bug spoiled three days, or no scheduler ran for a night. In each
case, an operator wants to run the past times that need it, without working out by hand which ones those are.
The normal schedule should go on meanwhile.

This DAG runs each night at 02:00 and loads the data of the day before:

```yaml
schedule: "0 2 * * *"
dates:
  target_day: -1d
steps:
  - id: load
    run: ./load.sh --date "${dates.target_day}"
```

This command loads all of October. It first shows a plan and asks before it starts anything:

```sh
dagu backfill start etl --by target_day --from 2026-10-01 --to 2026-10-31
```

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG.
- **Slot**: one time at which the recurring start schedule of a DAG fires, such as 2026-10-05 02:00.
- **Window**: the time from the previous slot to this slot.
- **Run of a slot**: a run that has the slot as its scheduled time.
- **Backfill run**: a run that a backfill started. A retry of it is still a backfill run.
- **Live run**: any other run, such as a run of the normal schedule.
- **Open backfill**: a backfill that has not ended.
- **Catch-up**: the runs that the scheduler starts later for slots that it missed. The DAG key
  `catchup_window` turns it on and limits how far back it goes.
- **Queue**: the line in which runs wait. It has a limit for how many of them execute at once.
- **Suspended DAG**: a DAG whose schedule a person has switched off for a while.
- **Paused scheduler**: a scheduler that a person has told to start no run of any DAG for a while.
- **Namespace**: a part of a Dagu server with its own DAGs, for example those of one team
  ([Spec 102](102-namespaces.md)).

## Which slots a backfill runs

A backfill gets either a range or a list of slots.

The slots come from the recurring start schedules that are active for the runtime profile of the backfill.
Business calendars apply, so a schedule for business days has no slot on a holiday.

### A range of slots

`--from` and `--to` give the first and the last slot. Both ends are included.

| Value | Meaning |
| --- | --- |
| A date, such as `2026-10-02` | The start of the day for `--from`, and the end of the day for `--to` |
| A time without an offset, such as `2026-10-02T02:00` | This time in the time zone of the schedule |
| An RFC 3339 time, such as `2026-10-02T02:00:00+09:00` | Exactly this time |

- When the schedules of a DAG use different time zones, a value needs an offset.
- Without `--to`, the range ends now. A later `--to` is cut to now, and the plan says so.
- A slot in the current minute belongs to the normal schedule, so the range ends before it.

### A range of dates

Often the date of the data matters, not the time at which the run started. `--by` names an entry of the key
`dates`. `--from` and `--to` are then dates of this entry.

- The backfill runs each slot whose entry has a date in the range. When the entry is a list, one date in the
  range is enough.
- Both ends have the form `YYYY-MM-DD`, whatever format the entry has. They are dates in the time zone of the
  entry.
- When `--to` is today or later, the range runs to now.

In the example above, the data of October 31 is loaded on November 1 at 02:00. With `--by target_day`, the
operator does not need to know this.

### Single slots

`--slot` names one slot, and can be repeated. It takes the same values as `--scheduled-at` of `dagu start`
([Spec 017](017-built-in-run-context.md#choosing-the-scheduled-time)). A value that is not a slot is refused, and the
error names the nearest slots.

```sh
dagu backfill start etl --slot 2026-10-05T02:00 --slot 2026-10-12T02:00
```

## Slots that already ran

### What `--rerun` decides

Before a backfill starts, Dagu looks up the state of each slot:

| State | Meaning |
| --- | --- |
| missing | The slot has no run that counts. |
| succeeded | Its latest run succeeded, or succeeded in part. |
| failed | Its latest run ended in any other way. |
| active | A run of the slot is queued, running or waiting, or the slot belongs to an open backfill of the DAG. |

`--rerun` then decides which slots run. The default is `none`.

| State | `--rerun none` | `--rerun failed` | `--rerun all` | Named with `--slot` |
| --- | --- | --- | --- | --- |
| missing | runs | runs | runs | runs |
| succeeded | skipped | skipped | runs | runs |
| failed | skipped | runs | runs | runs |
| active | skipped | skipped | skipped | skipped |

An active slot is always skipped, so two backfills never run the same slot at the same time.

### Which runs count

These runs count for a slot:

- a run of the normal schedule, of catch-up or of a backfill
- a run that a person started for this slot, for example with `dagu start --scheduled-at`

A retry belongs to the run that it retries.

These runs do not count:

- a run that was cancelled while it was still queued, so it never started
- a run that a person deleted, in the web UI, through the API, or with `dagu cleanup` or `dagu rm --history`
- a run that a step of another run started
- an ephemeral run, which leaves no trace in the history

A slot that the scheduler left out because of `skip_if_successful` counts as succeeded.

### Runs that the history no longer has

The settings `hist_retention_days` and `hist_retention_runs` of a DAG delete old runs. A slot still remembers
how its runs ended, so a later backfill does not run it again.

Dagu remembers each slot for at least `slot_retention_days`, counted from the time of the slot:

```yaml
schedule: "0 2 * * *"
hist_retention_days: 30
slot_retention_days: 730
steps:
  - run: ./load.sh
```

Here, the run of 2026-10-01 succeeds and is deleted in November. The slot counts as succeeded until at least
2028-09-30.

### After the schedule changes

Suppose a nightly DAG moves from 02:00 to 01:00. Its old runs at 02:00 did the work of the new slots at 01:00,
so they should not run again.

Dagu lets an old run count for the nearest new slot when all of this is true:

- Both schedules fire on the same days.
- Both fire once a day, or both fire once an hour. They differ only in the time.
- The scheduler, catch-up or a backfill started the old run. A run that a person started counts only for its
  own slot.

When an old run lies exactly between two new slots, it counts for the later one.

After any other change, the old runs count for no new slot. When an hourly DAG becomes a daily one, for example,
its old run at 02:00 does not count for the daily slot at 02:00. The plan says how many slots run for this
reason.

## Starting a backfill

### The command

```text
dagu backfill start <DAG> --from <time> [--to <time>] [--by <entry>] [options]
dagu backfill start <DAG> --slot <time> [--slot <time>]... [options]
```

| Option | Meaning | Default |
| --- | --- | --- |
| `--from`, `--to` | The first and the last slot of the range | `--to` is now |
| `--by` | The entry of `dates` that the range is about | none |
| `--slot` | One slot to run. It excludes `--from`, `--to`, `--by` and `--rerun`. | none |
| `--rerun` | Which slots run again: `none`, `failed` or `all` | `none` |
| `--max-concurrency` | The most runs of the backfill at once | `1` |
| `--on-failure` | What happens after a slot fails: `stop` or `continue` | `stop` |
| `--params` | Params for every run | what a scheduled run of the slot gets |
| `--profile` | The runtime profile for every run | the default profile of the DAG |
| `--dry-run` | Print the plan and start nothing | off |
| `--format` | The format of the plan: `text` or `json` | `text` |
| `--yes` | Start without a question | off |

### The plan

The command prints a plan before it starts anything:

```text
Backfill etl, Asia/Tokyo, --rerun none

Fires       2026-10-02 02:00 to 2026-11-01 02:00
Windows     2026-10-01 02:00 to 2026-11-01 02:00
Loads       2026-10-01 to 2026-10-31 (target_day)

31 slots: run 28, skip succeeded 2, skip active 1
Concurrency 1 (queue limit 1), on failure stop
Estimate 56m from recent runs

SLOT              WINDOW START      TARGET_DAY  ACTION
2026-10-02 02:00  2026-10-01 02:00  2026-10-01  run
2026-10-03 02:00  2026-10-02 02:00  2026-10-02  skip: succeeded
2026-10-04 02:00  2026-10-03 02:00  2026-10-03  skip: succeeded
...
2026-10-30 02:00  2026-10-29 02:00  2026-10-29  run
2026-10-31 02:00  2026-10-30 02:00  2026-10-30  run
2026-11-01 02:00  2026-10-31 02:00  2026-10-31  run

Warning: Live runs may wait behind an executing backfill run, which typically takes 2m.

Start 28 runs? [y/N]
```

- **Slots.** The text shows the first three and the last three slots. `--format json` has all of them, and the
  number of slots that each value of `--rerun` would run.
- **Dates.** For a DAG with `dates`, the plan shows the dates that the runs get, so a range that is off by one
  day is easy to see. It shows the entry of `--by`, or else the first entry of the DAG.
- **Concurrency.** This is the lower of `--max-concurrency` and the limit of the queue of the DAG.
- **Estimate.** It comes from the usual duration of recent successful runs. It is missing when there are none.

### Warnings in the plan

A warning does not stop the backfill. The plan warns when:

- no scheduler is running, so the backfill waits until one does
- the DAG is suspended, since its backfill runs start anyway
- the DAG does not [read its slot](#dags-that-read-their-slot), so every run does the same work
- the limit of the queue is lower than `--max-concurrency`
- the backfill can fill the queue, so a live run may have to wait for one of its runs
- steps in `handler_on` will run once for each slot
- slots have to run because the schedule [changed](#after-the-schedule-changes)
- `--params` sets a param that otherwise takes a date from each slot, since every slot then gets the same value

### Confirming the plan

After the plan, the command asks whether to start. With `--format json`, or without a terminal, it cannot ask.
It then fails unless `--yes` is given.

A started backfill gets an ID of 8 characters, which the command prints. In two cases, nothing starts:

- No slot needs a run. No backfill is created.
- An open backfill of the DAG has the same range and options. The command prints the ID of that backfill.

## How the runs go

The scheduler starts the runs of a backfill, so a scheduler must be running. The runs always go through the
queue of the DAG, so queues must be enabled.

### Order and number of runs

The oldest slot runs first. The scheduler queues the next slot while fewer than `--max-concurrency` runs of the
backfill are queued, running or waiting for a person. With the default of 1, a slot starts only after the slot
before it has ended.

Each run also counts against the limit of the queue.

When the turn of a slot comes, Dagu looks at the slot once more. It skips the slot when a run of it is active,
or when it has a new run that `--rerun` would skip.

### What each run gets

A run gets the scheduled time, the window and the dates of its slot, as a scheduled run of this slot would.

- **Definition.** All runs use the DAG as it was when the backfill started. A later edit does not change them.
- **Params.** Without `--params`, a run gets the params that the matching entry of `schedule` sets, and the
  defaults of the DAG. A param with an `eval` that reads `${dates.*}` gets the dates of its own slot.
- **Profile.** All runs use the profile of the backfill.
- **Trigger.** `context.trigger.type` is `backfill`. A step or a handler can use it to act differently in a
  backfill.

### Pause, suspension and other interruptions

| What happens | Effect on an open backfill |
| --- | --- |
| No scheduler runs | It waits, and goes on when a scheduler starts. No slot runs twice. |
| The scheduler is paused | No run starts, and queued runs stay queued. All go on after the pause. |
| The DAG is suspended | Its backfill runs start anyway. |
| The DAG is disabled with `disabled: true` | Its queued runs are aborted, and the backfill ends as `cancelled`. After the DAG is enabled again, a [resume](#resuming-a-backfill) runs the rest. |
| The DAG file is renamed or deleted, or the DAG gets another `name` | The backfill ends as `cancelled`. The slots that were not queued do not run. |

## When a slot fails

A failed run is first retried as the retry policy of the DAG says, within `scheduler.retry_failure_window`.
The slot stays active until a retry succeeds or no retry is left. After that, `--on-failure` decides:

- **`stop`**: no further slot is queued. Runs that are already active finish. The slots after them end as
  `not run`.
- **`continue`**: the backfill goes on with the next slot.

The backfill ends as `succeeded` when every slot succeeded or was skipped. Otherwise, it ends as `failed`.

A later retry of one of its runs opens a `succeeded` or `failed` backfill again until the retry ends. The slots
that were `not run` stay so. A cancelled backfill stays cancelled.

## Live runs come first

A backfill can take hours. Meanwhile, the normal schedule goes on, and the DAG looks as if there were no
backfill.

### Queue and schedule

- Backfill runs wait behind every live run in the queue. A live run waits at most for backfill runs that
  already execute, which are never stopped for it.
- The scheduler can skip a slot because an earlier run of the DAG is still queued or running. A backfill run
  never causes this: the live run is queued instead.
- A backfill run does not count for `skip_if_successful`.
- Catch-up skips a slot whose latest backfill run is active or succeeded. It does not skip a slot because a
  person started a run for it.

### Latest run and run history

- The latest run of a DAG is its newest live run. The list of DAGs, the page of the DAG, `dagu status` and the
  scheduler all use it. A failed slot of last month therefore does not make a healthy DAG look broken.
- The run history of a DAG leaves out backfill runs, unless the reader asks for them.
- A DAG that has only backfill runs shows them in both places.

### Notifications and incidents

- `mail_on`, `mail_on_error` and notification routes stay silent for backfill runs. The one exception is a run
  that waits for a person.
- A backfill run neither opens nor resolves an incident.
- Steps in `handler_on` still run for each run.

### The summary at the end

A backfill that ends as `succeeded` or `failed` sends one summary. A cancelled backfill sends none.

The summary goes to the targets that a run with the same result notifies: those in the notification settings of
the DAG, or else the routes of its namespace. Slack, Teams, Telegram, email and webhook targets get it. Command
targets and the `mail_on` of the DAG do not.

It has:

- the number of slots by result, and the time from start to end
- up to 10 groups of failed slots with the same step and error, each with a link to its first run
- a link to the backfill

A webhook gets a JSON object with `type`, which is `backfill.ended`, `backfill` and `message`.

## Following a backfill

```text
dagu backfill ls [<DAG>]
dagu backfill status <backfill ID> [--watch] [--format text|json]
```

`ls` lists the backfills of all DAGs, or of one DAG, from the oldest to the newest.

### Status of a backfill and its slots

| Status of a backfill | Meaning |
| --- | --- |
| `running` | It is open. |
| `waiting for scheduler` | It is open, but no scheduler runs. |
| `succeeded` | Every slot succeeded or was skipped. |
| `failed` | At least one slot did not. |
| `cancelled` | A person cancelled it, or its DAG was renamed, deleted or disabled. |

| State of a slot | Meaning |
| --- | --- |
| `pending` | Its turn has not come. |
| `queued`, `running` | Its run is queued or running. |
| `waiting` | Its run waits for a person. |
| `succeeded`, `failed` | Its run ended this way. |
| `skipped` | It had another run when its turn came. |
| `not run` | The backfill stopped after a failure before this slot. |
| `cancelled` | The backfill was cancelled before the slot ran. |

`dagu backfill status` also shows:

- **The time left**, such as `About 1h 40m left, at the pace of its runs so far`.
- **The failures**, grouped by step and error, with the largest group first:
  `Failed: 2 slots at step load: connection refused (first <slot>, run <run ID>)`.
- **Old definitions.** `running (older definition)` marks a run that uses the DAG as it was before a
  [resume](#resuming-a-backfill).

### Why a backfill makes no progress

`dagu backfill status` gives one of these reasons:

| Text | What the backfill waits for |
| --- | --- |
| `Blocked: the run of slot <slot> is waiting for a person` | A person has to act on this run. |
| `Waiting: queue at limit, <n> runs ahead` | The queue is full, and other runs start first. |
| `Waiting: queue at limit` | The queue is full, and the backfill is next. |
| `Waiting: <n> runs ahead in the queue` | Other runs start first. |
| `Waiting: next in the queue` | Its run starts next. |

### Waiting for the end in a script

`dagu backfill status --watch` prints a line whenever the progress changes, and the full status at the end. It
exits with 0 only when the backfill succeeded.

With `--format json`, only the final status goes to standard output. The lines before it go to standard error.

### Backfills on the page of a DAG

The list of DAGs and the page of a DAG mention one backfill of the DAG. `dagu status <DAG>` does so too, when
it shows the latest run of a DAG on the local server. This backfill is:

- its newest open backfill
- without one, its newest `failed` backfill, as long as one of the failed slots has not succeeded since

A user can dismiss a failed backfill. It then disappears from these places for everyone, but keeps its status
in the list of backfills. An older failed backfill can take its place. When a resume or a retry opens the
dismissed backfill again, it is mentioned again.

## Cancelling a backfill

```text
dagu backfill cancel <backfill ID> [--stop-running]
```

The backfill ends as `cancelled`:

- Queued runs are taken out of the queue. The next backfill sees their slots as missing again.
- Slots that were not queued do not run.
- Runs that are running, or that wait for a person, finish. With `--stop-running`, they are stopped.

A backfill that has already ended cannot be cancelled.

## Resuming a backfill

```text
dagu backfill resume <backfill ID> [--max-concurrency <n>] [--on-failure stop|continue]
    [--dry-run] [--format text|json] [--yes]
```

A resume runs the slots of a backfill that have neither succeeded nor been skipped. It is the usual step after
the cause of a failure is fixed.

- The new runs use the current definition of the DAG, so a fix takes effect. The plan warns when the definition
  changed.
- A slot that got a successful run in the meantime is skipped.
- The backfill keeps its ID, its params and its profile. `--max-concurrency` and `--on-failure` replace its
  former values.
- The command shows a plan and asks first, as [`start`](#confirming-the-plan) does.

An open backfill can be resumed too, for example to raise its concurrency or to use a fixed DAG. Its queued runs
are withdrawn and planned again. Its running and waiting runs go on with the old definition. They count against
the concurrency, and a failure among them counts as a failure of the backfill.

## Missed slots

When a DAG could not run for a while, Dagu tells which slots passed and offers to backfill them.

### Which slots count as missed

A slot is missed when it falls in a period of one of these kinds:

| Reason | Period |
| --- | --- |
| `suspended` | The DAG was suspended. |
| `paused` | A person paused the scheduler. |
| `down` | No scheduler ran. |
| `waiting` | A live run of the DAG [waited](119-wait-for.md#what-a-person-sees) for the internet, a service or a file. |

- A period counts after it has ended, so a DAG that is still suspended shows no notice for this suspension.
- Dagu keeps a period for 30 days after its end, and at most the newest 100 of each kind.
- The wait of a child run does not count for the DAG of its parent.
- Slots older than `slot_retention_days` do not count.
- Slots that catch-up queues after an outage do not count.
- A pause or an outage from before the scheduler first saw the DAG does not count for it.
- At most the newest 10,000 slots count.

A slot stays in the count when a run fills it later. The plan of the backfill then decides which slots still
need a run.

### Slots that a wait held back

A slot counts as `waiting` when the scheduler skips it because a live run of the DAG is active, and the latest run
of the DAG waits: each of its steps that works waits for a condition of its `wait_for`.

- The latest run is the one that `dagu status` shows, a run with a live process here first. With several active
  runs, it decides for all of them. A backfill run holds no slot back.
- Its status when the scheduler skips the slot decides. So a slot in the very second that a wait ends counts while
  the run does not yet report that the wait is over.
- A slot skipped while a step of the run works does not count, nor one skipped for a queued run.
- The slot that started the run does not count.
- After an outage, catch-up decides about the slots that it queues. With `overlap_policy: skip`, each slot that it
  drops while the run waits counts, also one that came due before the wait began. With `all` and `latest`, the
  slots run after the wait as the policy says, so none counts.
- A slot counts once, also when the scheduler starts again or another scheduler takes over during the wait.
- Slots held back one after the other form one stretch, also across two waits. While the latest run waits, a
  stretch that ends after its wait began does not count yet. An earlier stretch does.
- A dismissal hides the stretches that ended before it, as for the other reasons. So a dismissal in the middle of
  a wait can hide the slots before it. When the wait holds back a later slot, the whole stretch shows again.

### DAGs that read their slot

Only a DAG that reads its slot has missed slots. All runs of any other DAG do the same work, so there is nothing
to make up for. A DAG reads its slot when at least one of these is true:

- It has the key `dates`.
- It uses `${dates.*}`, or one of `scheduled_at`, `interval_start`, `interval_end` and `next_scheduled_at` of
  `${context.run.*}`. The base configuration counts too.
- It calls another DAG, since that DAG gets the slot too.

### The notice on the page of a DAG

The page of the DAG shows the number of slots, the first and the last one, and the reason:

```text
12 slots passed from 2026-11-01 09:00 to 2026-11-01 20:00 while this DAG was suspended
```

**Backfill** opens the form for a new backfill with this range filled in. The user can change the range, for
example when it has more slots than one backfill can run.

**Dismiss** hides the notice for every user. A backfill started from the notice hides it too. A backfill
started in another way does not. The notice comes back when a period that ends later adds missed slots, and it
then counts only the periods that ended after the dismissal.

### Missed slots in the list of DAGs

The list of DAGs marks each DAG that missed slots. One action there backfills several of these DAGs:

1. It plans each DAG that the user may run, from its first to its last missed slot, with the default options.
2. It shows how many slots each DAG would run, with the warnings of its plan. The user can leave out DAGs.
3. It starts one backfill for each remaining DAG.

Nothing starts for a DAG that needs no run, or whose plan changed after it was shown. A failure for one DAG does
not affect the others. A started backfill dismisses the notice of its DAG. So does a backfill with the same
options that was already open.

## Renamed DAGs

Dagu keeps some things about a DAG outside its file, under the name of the file. A DAG file can be renamed in
Dagu itself, by a move in git sync, or by a pull that brings a renamed file.

### What a DAG keeps

After each kind of rename, the DAG keeps these things, unless [the new name is
taken](#when-the-new-name-is-taken):

- its suspension, with the time at which it began
- its settings, notification settings and incident policy
- its pin in the list of DAGs
- its periods of [missed slots](#missed-slots)

Its webhook follows only in some cases:

| Rename | Webhook |
| --- | --- |
| In Dagu | It follows the DAG. |
| By a move in git sync | It follows the DAG, unless the new name already has one. |
| Found by a pull | It stays under the old name. The [result of the pull](115-mcp-sync-tool.md#output) says so. |

A pull can only guess that a new file is a renamed one. If the guess were wrong, the callers of the webhook
would start another DAG than they mean to. The old webhook stays in the list of webhooks and can be deleted
there. If a deleted DAG left a webhook under the new name, that webhook now starts the renamed DAG.

### What a DAG does not keep

- **Backfills.** An open backfill ends as `cancelled`.
- **Slots.** Runs and slots belong to the name of the DAG. This is its key `name`, or else the name of its file.
  When the name changes, a new backfill sees the earlier slots as missing.
- **Runs in progress.** Dagu itself refuses to rename a DAG while its latest run is running. In other cases, a
  queued or running run keeps the old name. Its alerts can then follow the settings of the namespace instead of
  those of the DAG.

The old name of a suspended DAG stays suspended too. This holds back runs that are still queued or retried under
that name.

### When the new name is taken

**In Dagu**, a rename to the name of another DAG fails with `409`, and nothing changes. This includes DAGs in
other folders, in a search path and in the library.

A deleted DAG can have left settings under the new name. They are removed. If it left a webhook, the rename
fails with `409`, since the callers of this webhook would start the renamed DAG. Delete the webhook first.

**In git sync**, the rename goes through. The other DAG keeps its settings, and those of the renamed DAG stay
under the old name. The suspension depends on where the other DAG is:

| The other DAG is | Suspension |
| --- | --- |
| in the DAG directory | Both DAGs share the suspension of the new name. When the other DAG is not suspended, the renamed DAG is not either, and its schedule runs. The result of the pull or the move says so. |
| only in a search path or in the library | The renamed DAG stays suspended and hides the other one. Queued runs and retries of the other DAG are held back too. |

### When a pull sees a rename

A pull treats a new file as renamed when it has the content that a file which is now gone had at the last sync.

- A file that only moves to another folder is not renamed. It keeps everything.
- When several files with the same content are gone or new, Dagu cannot tell which one became which. A new DAG
  is suspended when one of the old ones was. Everything else stays under the old names.
- When a pull keeps the old file because it has local edits, both DAGs exist afterwards. The webhook and the pin
  stay with the old one, and both have the rest.

## API

| Endpoint | Purpose |
| --- | --- |
| `POST /api/v1/dags/{fileName}/backfills` | Start a backfill. `dryRun` returns only the plan. |
| `GET /api/v1/backfills` | List backfills, from the oldest to the newest. `dag` limits the list to one DAG. |
| `GET /api/v1/backfills/{id}` | Get the status of a backfill and the number of slots in each state |
| `GET /api/v1/backfills/{id}/slots` | List the slots of a backfill. `state` selects a state. `limit`, 100 by default and at most 1000, and `offset` select a page. |
| `POST /api/v1/backfills/{id}/cancel` | Cancel a backfill. `stopRunning` also stops its running and waiting runs. |
| `POST /api/v1/backfills/{id}/resume` | Resume a backfill. `dryRun` returns only the plan. |
| `POST /api/v1/backfills/{id}/dismissal` | Dismiss a failed backfill |
| `GET /api/v1/dags/{fileName}/slots` | List the slots of a DAG from `from` to `to`, each with its state, window and dates. A slot that an open backfill has not queued yet is `missing` here. |
| `GET /api/v1/dags/{fileName}/missed-slots` | Get the missed slots of a DAG |
| `GET /api/v1/dag-list-missed-slots` | Get the missed slots of up to 100 DAGs. Each `fileName` names one. |
| `POST /api/v1/dags/{fileName}/missed-slots/dismissal` | Dismiss the notice about missed slots |

### Starting and resuming through the API

A request to start has the options of the command as `from`, `to`, `by`, `slots`, `rerun`, `maxConcurrency`,
`onFailure`, `params` and `profile`. A request to resume takes `maxConcurrency` and `onFailure`.

A plan has a `revision`. A client that sends this `revision` starts exactly the plan that it showed. When the
plan has changed since, nothing starts, and the answer is `409` with the new plan.

`existing: true` in the answer means that a backfill with the same options was already open.

### Fields about a backfill

| Field | Where | Meaning |
| --- | --- | --- |
| `waiting`, `waitingRunId` | One backfill | Why it makes no progress, and the run that waits for a person |
| `secondsLeft` | A backfill | About how long the rest takes |
| `failures` | A backfill | The groups of failed slots |
| `otherDefinition` | A slot of a backfill | `true` when its run used another definition than the backfill now does |
| `latestBackfill` | The details of a DAG | The backfill that the page of the DAG mentions |
| `backfill` | A DAG in the list | The same backfill, with `slots`, `done` and `failed` as numbers |
| `backfillId` | A run | The backfill that started the run. A retry keeps it. |
| `backfillSlot` | The details of a run | The place of its slot in the backfill, from 1, and the number of slots |

### Fields about missed slots

`missedSlots` has the number of `slots`, the `first` and the `last` one, the `reasons`, and `until`, the end of
the newest period that counts. It is absent when the DAG missed none. A client shows a reason that it does not
know, such as one that a newer server adds, as a reason it cannot name.

`dag-list-missed-slots` returns `dags`, one entry for each DAG with its `fileName`, and `errors`. A DAG that the
caller cannot see is left out.

### Backfill runs in lists of runs

| Request | Result |
| --- | --- |
| `GET /api/v1/dags/{fileName}/dag-runs?includeBackfill=true` | The run history of a DAG with its backfill runs |
| `GET /api/v1/dag-runs?backfillId={id}` | The runs of one backfill |
| `GET /api/v1/dag-runs?backfill=exclude` | All runs but backfill runs. `only` gives only them. |
| `GET /api/v1/queues/{name}/items?backfill=exclude` | The same choice for the queued runs of a queue |

A saved view of the run list keeps the choice.

### Live updates

The topic `backfill` of the event stream, with the ID of a backfill, sends what `GET /api/v1/backfills/{id}`
returns. A change to a run of the backfill arrives within seconds, and any other change within 30 seconds.

### Rights

To plan, start, cancel, resume or dismiss, a user needs the role `operator` or higher in the namespace of the
DAG, and the server must have the permission `run_dags`. The slots of a DAG can be listed only with this role
too. Only an administrator can choose a protected profile. A user who can see the DAG but lacks these rights
sees the notices without their actions.

The audit log records each start, cancel, resume and dismissal.

### Status codes

| Code | Cause |
| --- | --- |
| `400` | An option or a time is wrong, or the DAG [cannot be backfilled](#errors). |
| `403` | The user lacks the right. |
| `404` | The DAG or the backfill does not exist, or the user cannot see it. |
| `409` | The plan has changed, the backfill to cancel has ended, or the backfill to dismiss is still open. |

## Configuration

| Key | Where | Default | Meaning |
| --- | --- | --- | --- |
| `slot_retention_days` | DAG | `730` | How many days Dagu remembers a slot, and lists a backfill that has ended. It must be a positive integer, or validation fails. |
| `scheduler.backfill_max_slots` | Server | `10000` | The most slots in one backfill |

An ended backfill that is older than `slot_retention_days` is deleted when the DAG gets its next backfill.

## Errors

`dagu backfill start` exits with status 1 and starts nothing in these cases. The API answers `400`.

**The slots are wrong:**

- Neither `--from` nor `--slot` is given, or `--slot` is combined with an option that it excludes.
- `--from`, or a `--slot`, is later than now.
- `--to` is before `--from`.
- A `--slot` is not a slot of the DAG.
- `--by` names no entry of `dates`, or its range has something other than dates.
- The range has more slots than `scheduler.backfill_max_slots`.

**The DAG cannot be backfilled:**

- It has no recurring start schedule for the profile.
- It has `disabled: true`. This also stops a dry run and a resume.
- It is a DAG of the shared library, whose runs are never queued
  ([Spec 102](102-namespaces.md#runs-of-library-dags)).
- Queues are disabled. The error names `queues.enabled`. A dry run still works.
