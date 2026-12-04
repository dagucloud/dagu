# RFC 036: Queue Admission of New Runs

- **Status:** Proposed
- **Date:** 2026-12-04
- **Affected areas:** `intake` (enqueue), `persis` and `persis/file/dagrun`
  (creating a queued run), `persis/store` (queue items), `queue` (item
  ownership, abort), `service/scheduler` (dispatch), `cmd` (`dagu
  dequeue`), `persis/file` and `persis/file/migration` (project
  migration), and `docs`

## Summary

An enqueue writes two records: a run and its queue item. Today it writes
the run first, so a process that stops in between leaves a run that stays
queued forever (#4580). This RFC writes the item first, assembles the run
where no reader looks, and makes it visible only after a decision that is
taken once per enqueue, by whichever process takes it first. Every
operation that acts on a run through an item checks that the item names
the run's queued attempt. Correctness rests on exclusive create and atomic
rename. The DAG lock only spares work.

## Problem statement

`intake.EnqueueRun` creates the run's attempt, writes its queued status,
and then creates the queue item. A process that stops between the two
leaves a run that is queued and has no item. No dispatcher sees it, and an
enqueue that repeats the run ID is refused as a duplicate (#4580).

PR #4586 recorded an admission before the run became visible, and a
30-second repair published the item of a visible run and forgot the
admission of an absent one. Review found faults that patching cannot
close:

1. **The staging fence can be bypassed (P1).** The creator records the
   admission and then creates its staging directory. If its lock lease
   expires in between, repair finds no run and forgets the admission. The
   creator resumes, stages the run, and renames it into the history. The
   run is queued with neither an item nor an admission. Moving staging
   earlier does not help: `Attempt.Open` creates missing directories, so it
   can recreate a staging path that repair moved away.
2. **A replayed item can abort the current retry (P1).** Repair can hold an
   admission in memory while the creator publishes the item, a dispatcher
   runs and deletes it, and a retry queues the run again. Repair then
   creates the old item again, at the head of the queue. The dispatcher
   checks the item's attempt and discards it, but `dagu dequeue <queue>`
   takes the head's run ID and aborts whatever attempt is queued: the
   retry.
3. **One broken file blocks migration (P2).** Project migration reads every
   `.json` under the queue root. A dangling symlink or an unreadable file
   in an unrelated queue aborts the whole plan.
4. **Migration repeats file system work (P2).** For each DAG it moves,
   migration sorts every queued DAG name and stats each one's run
   directory, to match names that differ only in case. 3,000 moving DAGs
   and 3,000 queued names make some 9 million stats.

Both P1s have one cause. The item is created after the run, by a component
that judges from a lease whether the creation is still running, from state
it may have read long before.

## Goals

1. A new run that becomes visible as queued has an item on its queue, and
   keeps it until an operation that acts on the run removes it.
2. An item whose run is not visible is removed only once the run can never
   become visible.
3. A removed item is never created again.
4. An item acts only on the attempt it was created for.
5. Of concurrent enqueues of one run ID, at most one creates a run, without
   relying on a lock lease.
6. Migration moves a run's items from whichever queue holds them, reads
   each item once, and skips what it cannot read.

## Non-goals

- **Runs created without a queue** (`dagu start`, scheduled starts,
  retries). Their creation is unchanged, and their run ID uniqueness still
  relies on the DAG lock.
- **The checkpoint retry protocol** (resume admissions,
  `internal/queue/resume_admission.go`). It keeps its identity and its
  acknowledgement. Its items only go through the ownership rule below.
- **Repairing runs that released versions already stranded.**
- **Lock-free status updates.** Aborting a queued run still uses the run
  store's compare-and-swap.

## Design

### Invariants

- **I1 Item first.** An enqueue creates its run's item before the run can
  become visible.
- **I2 One decision.** Each enqueue's admission is decided once, by the
  first process to create its decision path: `commit` by the enqueue once
  its run is completely written, or `abort` by any other process. A
  decision never changes, and an `abort` stays until the enqueue it stops
  has failed.
- **I3 Visible only after `commit`.** A run becomes visible by one rename of
  its staged directory into the history. Any process may perform that
  rename, and only after it reads `commit`.
- **I4 Decide before removing.** An operation that finds no run for an item
  decides the item's admission before it treats the run as absent.
- **I5 One owner.** An item owns only the queued attempt it names. One
  predicate decides it, and every operation that acts on a run through an
  item applies it.
- **I6 Announce, then check.** An enqueue creates its staging directory and
  decides every other open admission of the DAG before it checks the run
  ID for duplicates.

### Admission

An enqueue draws an admission ID, a random UUID. Its staging directory is
`<DAG runs>/.staging/<admission ID>`, with the run assembled in `run/`.
History lookups read only the dated directories, so nothing under
`.staging` is visible.

The decision is the path `decision` in the staging directory. `commit`
creates it as an empty file, with an exclusive create; `abort` creates it as
a directory, with `mkdir`. Each fails when the path exists in either form,
so the first wins, and the type it was created with is the decision. No
content is written, so no reader sees a decision half made. `abort` never
creates the staging directory itself: when that is gone, its `mkdir`
fails.

A staging directory is removed in three cases only: by its enqueue when the
run ID is a duplicate, by its enqueue when it fails before `commit`, and by
any process once its run is in place. A staging directory that is gone
therefore means that the run is in place or that it never committed, and a
stat of the run's directory tells which.

The item's identity is the admission ID, the attempt ID, the attempt key,
the queued-at time, and the run's creation time. The run ID and the
creation time name the run's directory in the history, so a run can be
found without a search.

### Enqueue

Under the DAG lock:

1. Create the staging directory with an exclusive `mkdir`.
2. Decide every other admission in `.staging` that has no decision, as
   `abort` (I6). An admission decided `commit` whose run is still staged
   has its rename completed. The `run/` of an admission decided `abort` is
   deleted.
3. Look the run ID up among visible runs. A visible run refuses the
   enqueue as a duplicate; the staging directory is removed.
4. Create the item with an exclusive create. It is named as on `main`,
   `item_<priority>_<time>_<run ID>.json`, and carries the identity.
5. Write the run into `run/`: the attempt, the DAG snapshot, and the queued
   status, with every file closed.
6. Decide `commit`. If `decision` exists, it is `abort`: the enqueue fails.
7. Rename `run/` into the history, and point the DAG's latest attempt at
   it. If another process completed the rename first, the run is in place,
   and the enqueue goes on.
8. Once the run is in place, remove the staging directory.

A failure before `commit`, including an `abort` found at step 6, removes
the item and the staging directory and returns the error, and nothing is
created. Once `commit` is written, the enqueue has succeeded: a failed
rename at step 7 is logged and leaves the run staged under `commit`, and
the next resolver or enqueue of the DAG completes it. If the process stops
instead, the item stays, and I4 resolves it. The lock is released after
step 8.

### Resolving an item

When an item's run is not found, `queue.ResolveItem` takes the DAG lock
and decides the item's admission:

- deciding `abort` succeeds: the run can never become visible, so the item
  is stale;
- `decision` is `commit`: the rename is completed if the run is still
  staged, and the run is visible;
- the staging directory is gone: the run is in place, or it never
  committed.

A stat of the run's directory then gives the outcome.

If the lock cannot be taken, nothing is decided and the item stays for the
next pass. The lock only serves liveness: a live enqueue holds it until its
commit, so a resolver waits for the commit instead of aborting an enqueue
about to succeed.

### One ownership rule

`queue.ItemOwns(item, status)`:

- an item with a run identity owns the run's latest attempt when that
  attempt is queued and has the identity's attempt ID, attempt key, and
  queued-at time;
- an item with a resume identity owns it under the rules of
  `MatchesRetryAdmission`, unchanged;
- an item without an identity, written by a released version, owns the
  latest attempt whenever it is queued, as today.

Every operation that acts on a run through an item resolves the item and
applies the rule:

- the dispatcher, before it launches the run;
- `dagu dequeue <queue>`, inside the compare-and-swap that aborts the
  attempt, so a retry queued after the check is never aborted;
- any API operation that dequeues by item.

A stale item is removed and nothing else changes. `dagu dequeue <queue>`
then takes the next head.

Operations that name a run rather than an item (`dagu dequeue
--dag-run`, the API's dequeue and abort of a run) abort the run's queued
attempt and remove the run's items, as today. When the run is not found,
each of its items is resolved before it is removed (I4).

### Why a removed item cannot return

Only an enqueue creates a new run's item, once, before the run can be
visible. No component creates an item from state it read earlier, so a
removed item stays removed.

### Why a visible run always has its item

The item exists before `commit` (steps 4 and 6). A run is visible only
after `commit` (I3). The item leaves in three ways only: through an
operation that owns the attempt and acts on it; through its enqueue's own
failure before `commit`; and as stale through I4, which needs a run that
can never become visible. A `commit` whose rename did not happen is
completed by the next resolver or enqueue of the DAG, and the item is still
there to lead a resolver to it.

### Where each rule lives

| Rule | Its one place |
| --- | --- |
| Steps 1 to 8, I1, I3 for the creator | The run store's creation of a queued run (`persis/file/dagrun`). Between steps 3 and 5 it calls back into `intake`, which creates the item, so the run store does not depend on the queue store. |
| I2 for others, I3 completion, I4 | The run store's decision of an admission, called only by step 2 and by `queue.ResolveItem`. |
| I5 | `queue.ItemOwns`, applied by the dispatcher and by `queue.AbortItem`. |
| Abort through an item | `queue.AbortItem`: `AbortQueuedDAGRun`'s compare-and-swap, with `ItemOwns` inside it. `dagu dequeue <queue>` and the API use it. |
| Migration's view of the queues | One index of item records per plan, in `persis/file`. |

The PR's `QueuedStatus` option, admission records (`RecordAdmission`,
`Admissions`, `ForgetAdmission`, `EnsureAdmissionItem`), publication and
repair (`PublishAdmission`, `RepairAdmissions`, the scheduler's repair
loop), `CreatedRunVisible`, and `abandonStagedRuns` are removed.

### Migration

- Records come from the queue store's own enumeration of record IDs. Only
  item records are read; other files under the queue root are never
  opened. An item that cannot be read stays in place and is named in the
  plan's attention list; the plan goes on.
- Each item is read once and indexed by its run reference.
- Each distinct DAG name among the items is resolved once to the identity
  of its run directory: device and inode, or volume and file index on
  Windows. A moving DAG resolves its own directory once and takes the items
  whose names resolve to the same directory. On a file system that ignores
  case, that includes names that differ only in case.
- A moving run takes the items of its run reference, in whichever queue
  they are.

3,000 moving DAGs with 10,000 items cost 10,000 reads and at most 3,000
stats.

## Security

The admission ID is a server-made UUID, so no staging path derives from a
request. Every path the design adds is inside the run store's or the queue
store's directory.

## Failure behavior

- **The process stops before step 4.** No item exists. The DAG's next
  enqueue decides the staging directory `abort`.
- **It stops between steps 4 and 6.** The item is listed. The dispatcher or
  `dagu dequeue` resolves it as `abort` and removes it. An enqueue that
  repeats the run ID succeeds.
- **It stops between steps 6 and 7.** The next resolver or enqueue of the
  DAG completes the rename, and the run is dispatched.
- **It stops after step 7.** The run and its item exist, and the run is
  dispatched. The caller may see an error; a repeated enqueue is refused as
  a duplicate of a run that will run.
- **Its lock lease expires.** Another enqueue or a resolver may decide its
  admission `abort`. Step 6 then fails, and the enqueue cleans up and
  reports an error, having created nothing.
- **The rename fails, as on a transient Windows sharing error.** The
  enqueue still succeeds. The run stays staged under `commit`, and the
  next resolver or enqueue of the DAG completes it.

## Performance

- An enqueue adds one `mkdir`, one `readdir` of `.staging`, one file
  create, and one directory removal. `.staging` holds the open admissions
  and the decisions of enqueues that stopped before finishing, one small
  directory each.
- The PR's 30-second repair loop, and its scan of admission records, go.
- A dispatcher resolves an item only when its run is not found: one lock,
  one file create, and one stat.
- Migration costs are stated above.

## Compatibility

- **`dagu dequeue <queue>`.** It aborts the attempt that the head item
  owns. A head item whose attempt is no longer queued is removed, nothing
  is aborted, and the next head is tried. Today such an item aborts
  whatever attempt of the run is queued. Items of released versions behave
  as today.
- **`dagu dequeue <queue> --dag-run=<name>:<id>` and the API.** Unchanged.
- **Queue item format.** File names are as on `main`. A new run's item
  gains `runAdmission`: `{id, attemptId, attemptKey, queuedAt,
  createdAt}`. Older binaries ignore it and treat the item as one of
  theirs. The field is not `admission`, which released versions read as a
  checkpoint retry's identity and would discard.
- **Run history layout.** A DAG's run directory may hold `.staging`.
  Lookups of released versions read only the dated directories too.
- **Enqueue errors.** An enqueue that cannot write its queued status fails
  and creates nothing. The CLI used to keep such a run after a failed close
  (`ProceedOnStatusCloseErr`); that option goes.
- **Listings.** An item can be listed for the few milliseconds before its
  run is visible. Listings already skip an item whose run they cannot read,
  and the dispatcher waits on the lock for the commit.

## Migration of existing on-disk state

- **Items of released versions** carry no identity and keep today's
  behavior until dispatched or dequeued. Nothing is rewritten.
- **Records of the PR's earlier heads** (`admission_*` records, `.staging`
  and `.abandoned` directories) exist only on installs that ran an
  unmerged head. Listings ignore `admission_*` records, and they can be
  deleted.
- **Runs that released versions stranded** stay queued without an item.
  They can be aborted or retried as today. Finding them takes a scan of
  every queued run, which this RFC does not add.
- **Downgrade.** An older binary dispatches new items as its own. It
  discards an item whose run is absent without deciding the admission,
  which is safe once no newer enqueue is running. The operating rule that
  every host runs one version, apart from the upgrade window, covers this.

## Verification and acceptance criteria

Each race test pauses one process at a named point, lets another take the
expired lock, and resumes the first:

- An enqueue paused after step 1, after step 3, after step 4, after step 5,
  and after step 6, against a competing enqueue of the same run ID and a
  dispatcher resolving the item, in each order: the end state is one
  visible run with one item that owns its attempt, or no run and no item.
  The paused enqueue reports success exactly when its run is visible.
- An enqueue deciding `commit` and a resolver deciding `abort`, started
  together many times: exactly one wins each time, and no reader sees
  another outcome.
- After an `abort`, the enqueue's step 6 fails whatever its writes did
  under `run/`, including directories that `Attempt.Open` recreated.
- An enqueue that stopped between steps 4 and 6 is resolved and its item
  removed, by the dispatcher and by `dagu dequeue <queue>`. A later enqueue
  of the run ID succeeds.
- An enqueue that stopped between steps 6 and 7 is completed by the
  dispatcher and by the DAG's next enqueue, and its run is dispatched.
- A stale run item and a stale resume item at the head: the dispatcher
  discards each; `dagu dequeue <queue>` removes each, aborts nothing, and
  aborts the next head that owns its attempt. A retry queued between the
  check and the abort is not aborted.
- A released-format item is dispatched and dequeued as today. An older
  binary dispatches a new item.
- Migration: a dangling `.json` symlink and an unreadable item in an
  unrelated queue leave the plan complete, with the item named for
  attention. Items in a custom queue move with their run. A case-only
  rename on a file system that ignores case moves the items. The plan reads
  each item once and stats each distinct name once.

## Alternatives considered

- **Admission records with a repair loop** (the PR's current head). Repair
  must judge whether a creation is still running, and it publishes from
  state it read earlier. A correct version needs a fence and a durable
  consumed state on top of the records and the loop. Writing the item first
  needs one decision path and no loop.
- **Committing the status and the queue intent together, bound to a lease
  generation whose staging path cannot be recreated, with a durable
  consumed state** (the review's proposal). Adopted in substance: the run
  and its item are bound by the admission ID, and its commit can be
  forbidden for good. The binding is to an admission rather than a lease
  generation, so no lease decides anything. A decision path replaces the
  unrecreatable staging path: a creator that recreates directories under
  `run/` still cannot commit, because only `decision` decides. A consumed
  state is not needed, because nothing recreates an item.
- **A fence that moves the staging directory away and leaves a file at its
  path.** Between the move and the file, a creator's `MkdirAll` can
  recreate the path and stage a partial run that its rename then makes
  visible.
- **The run's status records its pending publication, as checkpoint
  retries do (`ResumeAdmission`).** Finding unpublished new runs then needs
  a scan of queued runs or an index, and each publication needs a
  compare-and-swap on the status.
- **One item record with a pending state.** Released versions list every
  `item_` record and would dispatch or discard a pending one. The queue
  collection has no multi-record transaction to turn a separate pending
  record into an item.
- **Relying on the DAG lock.** It is correct only while no holder pauses
  longer than its 30-second lease.

## Future enhancements

- Lease-free run ID uniqueness for runs created without a queue, through
  the same staging and decision.
- A report of queued runs that have no item, for runs that released
  versions stranded.

## References

- Issue #4580 and PR #4586
- RFC 035: Run IDs for Enqueued Runs (`rfcs/035-enqueue-run-ids.md`), whose
  guarantee that concurrent enqueues of one ID create one run Goal 5
  makes independent of the lock lease
- Checkpoint retry admissions: `internal/queue/resume_admission.go`
