# RFC 036: Queue Admission of New Runs

- **Status:** Proposed
- **Date:** 2026-12-04
- **Affected areas:** `persis/file/dagrun` (creating a new run, guarded
  status changes), `intake` (enqueue, seeded runs), `persis/store` (queue
  items and their index), `queue` (abort), `service/scheduler`
  (dispatch), `service/coordinator` (queued dispatch), `cmd` (`dagu
  retry` for a queue dispatch, `dagu dequeue`), `persis/file/migration`
  (project migration), and `docs`

## Summary

An enqueue writes two records: a run and its queue item. Today it writes
the run first, so a process that stops in between leaves a run that stays
queued forever (#4580). This RFC builds every new run where no reader
looks and announces it under its run ID and a generation. It then creates
the item, and only after that publishes the run by one rename. Publication
and cancellation rename the same directory, so whichever rename succeeds
is the decision. The generation then travels with the item to every
operation that launches the run, aborts it, or removes the item. The run
store changes a queued run only while it is queued under that generation.
The queue index becomes a cache that the scheduler reconciles with the
items it lists.

## Problem statement

On `main`:

1. **A run can stay queued without an item (#4580).** `intake.EnqueueRun`
   creates the run's attempt and writes its queued status, then creates
   the item. A process that stops in between leaves a queued run that no
   dispatcher sees. An enqueue that repeats the run ID is refused as a
   duplicate.
2. **An item on disk can be invisible.** The scheduler and `dagu dequeue
   <queue>` page through each queue's `.queue-index`. A writer creates the
   item and then updates the index. If it stops in between, or the index
   write fails, the index stays valid without the item. Nothing rebuilds
   it, because an index is rebuilt only when an entry has no item.
3. **An item does not name one admission.** Its file name holds the run ID
   and a timestamp, and a queued retry reuses the run's latest attempt, so
   the attempt ID does not tell admissions apart either. Then:
   - the dispatcher checks the run's status, but the `dagu retry` process
     it launches looks the latest attempt up again;
   - `dagu dequeue <queue>` aborts whatever attempt of the head's run is
     queued;
   - a named dequeue removes every item of the run;
   - an abort hides the attempt, and may remove the run, after its status
     change.

   An item left behind, for example when its removal fails after a launch,
   can therefore launch or abort a later queued retry.
4. **One broken file blocks migration (P2).** Project migration reads every
   `.json` under the queue root. A dangling symlink or an unreadable file
   in an unrelated queue aborts the whole plan.
5. **Migration repeats file system work (P2).** For each DAG it moves,
   migration sorts every queued DAG name and stats each one's run
   directory, to match names that differ only in case. 3,000 moving DAGs
   and 3,000 queued names make some 9 million stats.

Two earlier designs failed review:

- **PR #4586** recorded an admission before the run became visible, and a
  repair loop published or forgot it. Repair judged from a lock lease
  whether a creation was still running. A paused creator could bypass it,
  and repair could create an item again after it was removed.
- **This RFC's first draft** created the item first and decided each
  admission by creating a `commit` file or an `abort` directory. It
  reported success at `commit`, before the run was visible, so an older
  scheduler could discard the item of an accepted run. Its `abort`
  markers settled every open admission of the DAG, not only those of one
  run ID.

## Goals

1. A new run sent to a queue is reported accepted only once it is visible
   and its item exists. This covers an enqueue and a seeded run sent to a
   queue. A visible queued run keeps its item until an operation acting on
   its admission removes it.
2. An item whose run is not visible is removed only once the run can never
   become visible.
3. The dispatcher and `dagu dequeue <queue>` find every item on disk.
4. An item acts only on its own admission. This covers the launch, the
   abort, and a failure before startup, and the cleanup after each.
5. Of concurrent creations of one run ID, enqueues and direct starts
   alike, at most one creates a run. This does not rely on a lock lease.
6. Migration reads each item once, skips what it cannot read, and moves a
   run's items from whichever queue holds them.

The guarantees hold when a process exits at any point, by a crash or a
kill. They do not cover power loss or an operating system crash.

## Non-goals

- **Seeded runs launched without a queue.** The API and the CLI write
  such a run as queued and launch it at once. Its creation uses the same
  run ID arbitration, but it has no item. A process that stops before
  the launch leaves it queued, as today.
- **Retries queued without a resume admission.** They still write their
  queued status before their item. They do gain a generation, so their
  items obey Goal 4.
- **Lock-free status changes.** The run store's compare-and-swap keeps its
  DAG lock.
- **Repairing runs that released versions already stranded.**
- **Mixed versions against one store.** See Known limits.

## Design

### Generations

A generation G names one admission of a run to a queue:

- a random UUID for a new run, and for a retry queued without a resume
  admission;
- the resume admission's ID for a checkpoint retry.

The queued status records G as `queueGeneration`. The item records it in
its payload and ends its ID with it: `item_<priority>_<time>_<G>`. A
checkpoint retry's item ends with the hash of its admission ID, as today.
Every admission draws a new G, so no two items share an ID, and an
attempt that left the queue under G never returns to it.

### Invariants

- **I1 Built, then announced.** A new run is built and closed in a private
  scratch directory and read back. One rename then announces it as
  `.staging/<run ID>.<G>`. Nothing writes into an announced run, and
  nothing recreates it.
- **I2 One rename decides.** An announced run leaves `.staging` by exactly
  one rename. Its creator alone may rename it into the history. Any
  process may cancel it by renaming it into `.staging/.discard`. Both
  rename the same source, so the first wins and the other fails.
  Nothing under `.staging` is deleted except inside `.discard`, which
  entries reach only by rename.
- **I3 Item, then publication.** An enqueue creates its item after it
  announces and before it publishes. A creation reports success only
  once its rename into the history has succeeded.
- **I4 Announce, then arbitrate.** After announcing, a creation of run ID
  R cancels every other announced run of R. It then looks R up in the
  history, and a visible R refuses it.
- **I5 Generation-bound transitions.** A queued attempt leaves the queue
  only through the run store, which is given G. There are three such
  transitions: a launch's claim, an abort, and a failure before startup.
  The store applies one only while the run's latest attempt is queued
  under G. The cleanup that follows acts only on G's attempt and G's
  item.
- **I6 A derived index.** A queue's index is a cache of its item IDs. The
  enumeration that discovers queues also reconciles it.

### Layout

```
<DAG>/dag-runs/
  .staging/
    .scratch/<G>/                  written by its creator only
    <run ID>.<G>/                  announced: complete, never written
    .discard/                      cancelled, removed at leisure
  2026/12/04/dag-run_<time>_<run ID>/    published
```

History lookups list only the dated directories, so nothing under
`.staging` is visible. A run ID holds only letters, digits, `-`, and `_`.
So no announced name can be `.scratch` or `.discard`, and the last `.`
separates R from G. A cancelled entry keeps its name inside `.discard`.

### Creating a new run

The run store's creation of a run (`CreateAttempt` without `Retry`)
creates every new root run: enqueues, seeded runs, and direct starts.
What each caller passes:

- an enqueue: the queued status and a callback that creates the item
  for G;
- a seeded run: its queued status;
- a direct start: neither.

The steps:

1. Draw G, and record it in the queued status when one is given. Build
   the run in `.staging/.scratch/<G>`: the run directory, its attempt, and,
   when given, the DAG snapshot and the queued status. Close every file.
   Writes here do not move the DAG's latest-attempt pointer.
2. Read the snapshot and the status back. If either is missing or
   differs from what was written, the creation fails here. A failed close
   of the status file is accepted when the read-back matches.
3. Take the DAG lock.
4. Announce: rename the scratch directory to `.staging/<R>.<G>`.
5. Cancel every other announced run of R. Look R up in the history,
   uncached. A visible R refuses the creation as a duplicate, and a failed
   lookup fails it.
6. Enqueue only: create the item with an exclusive create, then add it to
   the index.
7. Publish: rename `.staging/<R>.<G>` into its dated directory with an
   exclusive rename. Point the DAG's latest-attempt pointer at it, as the
   first status write does today.
8. Release the lock, and return the attempt at its published path.

Any failure before step 7 succeeds cancels the creation's own announced
run, removes its item by exact ID, and returns the error. Step 7 can fail
three ways:

- **Its source is gone.** Another process cancelled it, so the run can
  never become visible.
- **Its destination exists.** Another run holds that directory (see Known
  limits). The creation cancels its own run.
- **Any other error.** The rename is retried. If it still fails, the
  creation cancels its own run. If that cancel finds no source, the
  rename did happen. The creation then succeeds if the published run
  holds its attempt ID, and fails otherwise.

The lock serves liveness only. A live creation holds it from announcing to
publishing. So another creation of R, or a resolver, waits for it instead
of cancelling it. A creation that pauses past the lock lease can be
cancelled. Its publication then fails, and it reports an error, having
made nothing visible.

The exclusive rename is the one the wiki store already uses, moved to
`cmn/fileutil`:

- Linux: `renameat2` with `RENAME_NOREPLACE`;
- macOS: `renamex_np` with `RENAME_EXCL`;
- Windows: `MoveFileEx` without `MOVEFILE_REPLACE_EXISTING`.

A file system that refuses the flag gets a check followed by a rename (see
Known limits).

### Why one ID gets at most one run

Take two creations A and B of R, neither refused by a visible run. Each
announces, then lists `.staging`, then publishes.

- If B lists after A announced, B either cancels A or finds A gone. A
  is gone only once cancelled or visible, and a visible A makes B's
  history lookup refuse B.
- So both can publish only if each listed before the other announced.
- Each announces before it lists, so that cannot happen.

Two creations that overlap past the lock lease can cancel each other. Both
then fail, and neither run exists. Creations of other run IDs never touch
each other.

### Resolving an item whose run is not visible

When an item's run is not found, the dispatcher and both forms of `dagu
dequeue` call the run store's resolution with R and G. It takes the DAG
lock; if it cannot, the item stays for the next pass. It then renames
`.staging/<R>.<G>` into `.discard`:

- **The rename succeeds.** The run can never become visible, so the item
  is stale.
- **The source is gone.** It looks R up in the history, uncached:
  - a visible R goes on to the generation check (I5);
  - an R not found was cancelled, so the item is stale;
  - a failed lookup decides nothing.

Only a successful cancel or a definite absence removes an item. An item
without a generation, written by a released version, is discarded when
its run is not found, as today.

### Generation-bound transitions

One predicate in the run store, `queuedUnder(status, G)`, holds when the
latest attempt is queued and its `queueGeneration` is G. Two kinds of
item carry no `queueGeneration` and keep their released behavior:

- a resume item written by a released version is matched by its
  admission ID;
- an item without a generation matches any queued latest attempt.

The predicate guards two operations, each under the DAG lock:

- the store's status compare-and-swap, through a new expected-generation
  condition;
- the store's creation of a retry's attempt.

Every transition out of the queue goes through one of them:

- **Local launch.** The dispatcher launches `dagu retry` with G in its
  environment, beside `DAGU_QUEUE_DISPATCH_RETRY`. The retry process
  claims the run with G:
  - a new run's queued attempt leaves Queued through the guarded
    compare-and-swap, into the status a launch writes first today;
  - a queued retry gets its new attempt from the guarded creation.

  Without a match the process exits and runs nothing. The API's launch of
  a seeded run passes G the same way.
- **Distributed launch.** The task already carries the queued status, so
  it carries G. Today the coordinator compares attempt IDs. It now admits
  the task only while the latest attempt is queued under G, and records
  the worker's claim through the guarded compare-and-swap.
- **Startup.** The dispatcher counts the run as started once its latest
  attempt is no longer queued under G. It fails the run before startup,
  or drops a suspended run, only through the guarded compare-and-swap.
  So a retry queued meanwhile is neither taken for the start nor failed.
- **Abort.** `queue.AbortQueuedDAGRun(run, G)` aborts through the guarded
  compare-and-swap. In the same lock hold it hides G's attempt, and it
  removes the run when no visible attempt is left. The forms pass G
  as follows:
  - `dagu dequeue <queue>` passes the head item's G;
  - a named dequeue, and the API's dequeue and abort of a run, pass the G
    of the run's queued attempt.
- **Item removal.** The dispatcher removes an item it launched, or found
  stale, by exact ID. A named dequeue removes the run's items of G, and
  its items without a generation, as today. Nothing removes items by run
  alone.

A stale item stays stale, so removing it needs no lock. `dagu dequeue
<queue>` removes a stale head, aborts nothing, and takes the next head.

### Discovery

Each pass, the scheduler lists the queues by enumerating every item ID
(`QueueList`). From that enumeration, the queue store compares each
queue's IDs with its index and rebuilds an index that differs. `dagu
dequeue <queue>` reconciles its queue the same way before it takes the
head. An index stays a cache. A failed index write leaves the item to the
next reconciliation, and no index hides an item for longer than one pass.

### Where each rule lives

| Rule | Its one place |
| --- | --- |
| I1 to I4 | The run store's creation of a root run (`persis/file/dagrun`). An enqueue passes a callback that creates the item, so the run store does not depend on the queue store. |
| Resolving an item | The run store's resolution, called by the dispatcher and by both dequeue forms |
| I5 | `queuedUnder`, inside the run store's compare-and-swap and its creation of a retry's attempt |
| Carrying G | The item, the retry process's environment, and the distributed task's queued status |
| I6 | The queue store's reconciliation, run by `QueueList` and by `dagu dequeue <queue>` |
| Migration's view of the queues | One index of item records per plan (`persis/file`) |

Removed:

- from the PR:
  - the `QueuedStatus` option;
  - admission records (`RecordAdmission`, `Admissions`,
    `ForgetAdmission`, `EnsureAdmissionItem`);
  - publication and repair (`PublishAdmission`, `RepairAdmissions`, the
    scheduler's repair loop);
  - `CreatedRunVisible` and `abandonStagedRuns`;
- from `main`: `ProceedOnStatusCloseErr`;
- from the first draft:
  - the decision path with its `commit` and `abort` states;
  - the `runAdmission` identity and `queue.ItemOwns`;
  - the settling of every open admission of a DAG.

### Migration

- Records come from the queue store's own enumeration of record IDs. Only
  item records are read, and other files under the queue root are never
  opened. An item that cannot be read stays in place, and the plan names
  it in its attention list and goes on.
- Each item is read once and indexed by its run reference.
- Each distinct DAG name among the items is resolved once to the identity
  of its run directory: device and inode, or volume and file index on
  Windows. The same identity matches both a whole moving DAG and a single
  moving run. On a file system that ignores case, this takes in names
  that differ only in case.
- A moving run takes the items of its run reference, in whichever queue
  they are.
- Migration writes no index. The next discovery pass reconciles the
  indexes of the source and destination queues.
- `.staging` holds no accepted run. Migration moves it along with a whole
  DAG and otherwise leaves it in place.

3,000 moving DAGs with 10,000 items cost 10,000 reads and at most 3,000
stats.

## Security

G is a server-made UUID, and a run ID is validated before it names a
path, so no request chooses a path. Every path the design adds is inside
the run store's or the queue store's directory.

## Failure behavior

- **The process stops before step 4.** Its scratch directory is left.
  Nothing is visible, and nothing was reported.
- **It stops between steps 4 and 6.** The announced run has no item. The
  next creation of R cancels it.
- **It stops between steps 6 and 7.** The dispatcher, or `dagu dequeue`,
  resolves the item: it cancels the run and removes the item. A later
  creation of R succeeds.
- **It stops after step 7.** The run and its item exist, and the run is
  dispatched. The caller may still see an error; a repeat is refused as a
  duplicate of a run that will run.
- **Its lock lease expires.** Another creation of R, or a resolver, may
  cancel it. Its publication then fails, so it removes its item and
  reports an error.
- **The index write fails.** The item is found at the next discovery
  pass.
- **A launch stops before its claim.** The run is still queued under G
  with its item, so a later pass launches it again.
- **An abort stops after its status change.** The attempt is aborted but
  still visible. Its item is stale and is removed.

Run history retention renames `.scratch` entries and announced runs older
than its cutoff into `.discard`, and empties `.discard`. A cancel is
always safe, because nothing announced is accepted. A creator whose
scratch directory was moved fails its read-back or its announce.

## Performance

- A creation adds two renames, a read-back of two small files, and one
  listing of `.staging`. That directory holds only creations in flight
  and the leftovers of stopped ones.
- The DAG lock is held from announcing to publishing, a few file
  operations.
- Reconciliation reuses the IDs the scheduler already enumerates, and
  writes an index only when one differs.
- The PR's 30-second repair loop and its scans go.
- Migration costs are stated above.

## Compatibility

- **`dagu dequeue <queue>`.** A stale head is removed, nothing is aborted,
  and the next head is tried. Items without a generation behave as today.
- **`dagu dequeue --dag-run=<name>:<id>`, and the API's dequeue and
  abort.** These remove the items of the aborted admission and the run's
  items without a generation, rather than every item of the run.
- **Queue items.** A new item's ID ends with G rather than the run ID, and
  its payload gains `queueGeneration`. Released versions read the run
  from the payload and ignore the field.
- **Run status.** Gains `queueGeneration`.
- **Run history.** A DAG's run directory may hold `.staging`, where
  released versions do not look.
- **Direct starts.** A start that races a creation of the same run ID can
  now fail where both used to succeed.
- **Enqueue errors.** A failed close of the queued status is accepted for
  every caller when the status reads back intact, and fails the enqueue
  otherwise.
- **Listings.** An item can be listed for the milliseconds before its run
  is visible. Listings already skip an item whose run they cannot read.

## Migration of existing on-disk state

- **Items without a generation** keep today's behavior until dispatched
  or dequeued. Nothing is rewritten.
- **Records of the PR's earlier heads** exist only on installs that ran
  an unmerged head: `admission_*` records, and `.staging` and
  `.abandoned` directories. Listings ignore them, and they can be
  deleted.
- **Runs that released versions stranded** stay queued without an item.
  They can be aborted or retried as today.

## Known limits

Each limit is a rare case or a mixed-version window. None is designed
around.

- **Mixed versions, and rollback while a newer process runs.** An older
  scheduler discards an item whose run is still announced, and an older
  start does not arbitrate run IDs. While a newer process creates runs, a
  run can become visible without its item, and one ID can get two runs.
  **Rule:** stop every process of the newer version before starting an
  older one. After that no announced run can be published, so an older
  scheduler's discards are correct, and it dispatches published items as
  its own.
- **Case-only run IDs on a case-insensitive volume.** `Build` and `build`
  created in the same second need one directory, so the second creation
  fails as a conflict. **Rule:** do not use run IDs that differ only in
  case.
- **Rename atomicity off Linux and macOS.** On Windows the design rests on
  `MoveFileEx` of a directory within one volume, which Windows does not
  document as atomic. Where a file system refuses the exclusive flag,
  another process can claim the destination between the check and the
  rename. **Rule:** keep the data directory on a local volume.
- **Enabling projects while runs are being created.** A creation in
  flight in a process with projects off can fail. It can also leave an
  item in a queue that no project reads. No accepted run is lost.
  **Rule:** enable projects with every Dagu process stopped.
- **Power loss and operating system crashes.** The guarantees cover a
  process that exits. Dagu does not flush directories between steps, so a
  power loss can lose a rename or an item.
- **A compare-and-swap that stalls past the lock lease.** Its write can
  overwrite a newer status, as today.
- **Linked or unreadable queue directories in migration.** A queue
  directory that cannot be listed stops the plan, which names it. An item
  that cannot be read is named and left in place. **Rule:** fix or remove
  what the plan names, then run it again.

## Verification and acceptance criteria

Three terms are kept apart:

- **Accepted:** the creation returned success.
- **Visible:** an uncached history lookup finds the run.
- **Handed off:** the item exists, and the scheduler's next discovery
  pass finds it.

For a process killed at any point, the following must hold:

- accepted implies visible and handed off, at the moment of return;
- a visible run queued under G has G's item handed off, until a
  transition under G removes it;
- an item whose run never became visible is removed by resolution, and
  nothing else changes;
- a failed creation leaves no visible run.

Tests:

- Kill a creation after each of: the scratch build, the announce, the
  item create, the index update, the publication, and the pointer update.
  Before each, the scheduler holds a warm, valid index. Check the terms
  above after a restart.
- Inject failures at each boundary:
  - the item create;
  - the index write;
  - a publication whose destination is taken;
  - a transient rename error, then success;
  - a rename that succeeds but reports an error;
  - a failed history lookup during resolution, after which the item
    stays.
- Arbitration, with paused processes and expired leases, in each order:
  - enqueue against enqueue of one ID;
  - enqueue against direct start of one ID;
  - creations of different IDs.

  The end state is at most one visible run per ID. A creation reports
  success exactly when its run is visible, and different IDs never
  interfere.
- Generations:
  - Pause the dispatcher after its check, queue a retry, and resume it.
    The retry process exits without running, and the retry stays queued
    with its item.
  - Pause an abort after its compare-and-swap and before its cleanup,
    with an expired lease. Then queue a retry, reuse the run ID, and force
    equal item timestamps. No replacement is launched, hidden, or loses
    its item.
  - A retry queued during the startup wait is neither taken for the start
    nor failed.
  - The coordinator refuses a task whose G is no longer queued.
  - A named dequeue removes only G's items and items without a
    generation.
- The status close fails:
  - with a complete status, the enqueue is accepted;
  - with a truncated status, it is refused before announcing.
- Seeded runs sent to a queue meet the criteria above, as enqueues do.
- With every newer process stopped, an older scheduler dispatches the
  published items and discards the unpublished ones. No run is left
  queued without an item.
- Migration:
  - a dangling `.json` symlink and an unreadable item in an unrelated
    queue leave the plan complete, with the item named for attention;
  - items in a custom queue move with their run;
  - a case-only rename on a file system that ignores case moves the
    items, matched the same way for a whole DAG and a single run;
  - each item is read once, and each distinct name stat'ed once;
  - both queues' indexes match their items after the next pass.

## Alternatives considered

- **Admission records with a repair loop** (the PR's earlier head).
  Repair had to judge whether a creation was still running, and it
  published from state it read earlier.
- **A decision path, with `commit` as a file and `abort` as a directory**
  (this RFC's first draft). It reported success before the run was
  visible, and needed every resolver to complete a rename it had not
  started. Older schedulers disagree with it about when an item is stale,
  and its `abort` markers spanned the DAG. Renaming one immutable
  directory decides the same race without a third state. No defect was
  found in that design for a store that only upgraded binaries use, and
  it is adopted here.
- **The run's status records a pending publication, as checkpoint retries
  do (`ResumeAdmission`).** Finding unpublished new runs then needs a scan
  of queued runs or an index, and each publication needs a
  compare-and-swap on the status.
- **One item record with a pending state.** Released versions list every
  `item_` record and would dispatch or discard a pending one.
- **Ownership by attempt ID.** A queued retry reuses its attempt, so one
  attempt ID can name several admissions.
- **Relying on the DAG lock.** It is correct only while no holder pauses
  longer than its 30-second lease.

## Future enhancements

- A report of queued runs that have no item, for runs that released
  versions stranded.
- The resume admission protocol for every queued retry, and an item for
  seeded runs launched without a queue.
- A lease-free compare-and-swap for status changes.

## References

- Issue #4580 and PR #4586
- RFC 035: Run IDs for Enqueued Runs (`rfcs/035-enqueue-run-ids.md`), whose
  guarantee that concurrent enqueues of one ID create one run Goal 5
  makes independent of the lock lease
- Checkpoint retry admissions: `internal/queue/resume_admission.go`
- The wiki store's exclusive rename:
  `internal/persis/file/wiki/rename_noreplace_*.go`
