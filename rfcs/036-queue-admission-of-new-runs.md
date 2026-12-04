# RFC 036: Queue Admission of New Runs

- **Status:** Proposed
- **Date:** 2026-12-04
- **Affected areas:** `persis` (the run-ID lock, creating a new root run),
  `persis/file/dagrun` (staging), `persis/store` (item bindings, finding a
  run's items), `queue` (the item check), `intake` (enqueue),
  `service/scheduler` (dispatch), `service/frontend` (dequeue), and `cmd`
  (`dagu dequeue`)

## Problem

[#4580](https://github.com/dagucloud/dagu/issues/4580): `intake.EnqueueRun`
(`internal/intake/queue.go`) creates the run in history, writes its
`queued` status, and then writes its queue item. A crash between the two
leaves the run `queued` forever, since no item will dispatch it. A later
enqueue of the same ID is refused as a duplicate, so a caller that
redelivers by ID, such as a public webhook relay, cannot repair it.

## Design

### The run-ID lock

`internal/cmn/fileutil/filelock.go` provides `FileLock`, an exclusive lock
on an open file. `TryLockFile(ctx, path, perm)` opens or creates the file
and locks it without waiting, returning `ErrLocked` while another holder
has it. `Unlock` releases it and closes the file.

- On Unix it is `flock(LOCK_EX|LOCK_NB)`. The lock belongs to the open
  file, so two opens conflict even within one process.
- On Windows it is `LockFileEx` with `LOCKFILE_EXCLUSIVE_LOCK` and
  `LOCKFILE_FAIL_IMMEDIATELY` on the file's first byte.
- The kernel keeps it while the process lives, paused or not, and drops
  it when the process exits. It is not a lease and never judges staleness
  by time, so it qualifies. `service/worker/certificate_lock.go` uses it
  today.

`DAGRunRepository` owns the lock of run R of DAG D. It is a `FileLock` on
`<D>/dag-runs/.run-locks/<hh>` in the history store, where `<D>` is D's
directory there (`DAGDirName`) and `<hh>` is the first byte of SHA-256(R)
in hex.

- Every process using the data directory resolves the same path, so they
  all lock the same file, whichever store the run goes to.
- The 256 files are created on first use and never deleted. A file per
  run ID would grow with every run and could not be deleted safely, since
  one process can hold the old file while another creates a new one. Two
  IDs that share a file only wait for each other.
- A holder that must proceed waits by retrying `TryLockFile` at a short
  interval until its context ends, as the certificate lock does. No call
  chain takes the lock twice.
- A process that holds several locks takes them in this order: a queue's
  process lock, the run-ID lock, then the run store's DAG lock.

### Creating a new root run

The repository takes R's lock for every new root run, in the history
store and in the ephemeral store alike, around the existing cross-store
duplicate check (`createStore`) and the creation. A direct start holds
it for that much. Enqueue holds it from its duplicate check to the end of
publication. Staging therefore opens no window wider than main's for a
run ID in both stores. This does not fix
[#4616](https://github.com/dagucloud/dagu/issues/4616), which stays
linked below.

### Enqueue

`EnqueueRun` takes R's lock, then:

1. **Duplicate check.** It looks R up in both stores, not in a cache. R
   in either is a duplicate, refused as today.
2. **Garbage.** It removes R's orphan items from the target queue through
   the item check below, and removes a leftover staging directory for R.
   Correctness does not depend on this step.
3. **Build.** It creates the attempt in R's staging directory, writes the
   `queued` status, and closes it. Staging writes nothing outside its
   directory: no latest-attempt pointer, retry-candidate or artifact
   index, slot record, or event. The CLI and REST enqueue publish today
   even when closing the status file fails (`ProceedOnStatusCloseErr`).
   Staging keeps that: on a close error, enqueue reads the staged status
   back, and publishes it when it reads back complete.
4. **Item.** It creates the queue item, bound to the staged attempt (its
   ID and queued time) and to the item's queue.
5. **Publish.** It renames the staging directory to R's dated directory
   (`YYYY/MM/DD/dag-run_<time>Z_R`). The run exists from this moment.
6. **Finish.** It points the latest-attempt pointer at the run, updates
   the retry-candidate and artifact indexes, records the slot, and emits
   the queued event, as the first status write does today. These follow
   the rename because they name the published path or announce a run
   that must exist.
7. It releases the lock and returns the published attempt.

A failure before the rename removes the item and staging, and enqueue
fails as today. If the rename reports an error, enqueue looks for the
staged attempt at the exact destination, under the lock and ignoring
cancellation. Found means the rename happened, and enqueue goes on to
step 6. Missing means it removes the item and staging and fails. If the
lookup itself fails, the outcome is unknown: enqueue keeps both and
returns an error, and the item check settles the item later.

R's staging directory is `<D>/dag-runs/.staging/<SHA-256(R) in hex>`. The
name holds the exact ID, is valid on every file system, including for IDs
that Windows reserves, such as `NUL` and `CON`, and differs for IDs that
differ only in case. Its first two characters name R's lock file.
Staging sits inside `dag-runs`, so the rename stays on one file system.
History lookups list only year directories, so they never see `.staging`
or `.run-locks`.

### The item check

A new item carries an optional binding: the attempt ID, its queued time,
and the queue it was written to. Items without one, such as retries,
resumes, and items written by older versions, keep today's behavior.

One function in `queue` checks an item, with R's lock held, and returns
one verdict:

- **Gone:** the item's record no longer exists, as when the caller holds
  a stale snapshot. Nothing is done.
- **Orphan:** R is in neither store. The item and R's staging are
  removed.
- **Stale:** R exists, and the binding names another attempt, another
  queued time, or a queue other than the item's own. The item is
  removed, and R is left alone.
- **Current:** the caller may act.

A crash that leaves an item in queue A, followed by a redelivery to queue
B, cannot run R from A: A's item names the crashed attempt, so it is
stale.

### One rule

A process acts on a queued run, through an item or by its ID, only while
it holds R's lock. Enqueue keeps the lock until the last write of
publication, so no process acts between the rename and step 6.

- **Dispatch** (`dispatchQueuedItem`, `service/scheduler`) tries the
  lock and, when it is held, leaves the item for its next pass. It holds
  the lock from the item check through the hand-off to the run's process
  or the coordinator, not while it waits for the run to start. The
  process it launches runs R as a retry of the queued run, never as a new
  root run, so it never takes R's lock.
- **`dagu dequeue <queue>`** (`dequeueFirst`, `cmd/dequeue.go`) runs the
  item check on the head before it aborts the run.
- **Dequeue by ID** (`dagu dequeue --dag-run` with its fallback, the
  REST dequeue, and backfill withdrawal) takes the lock around today's
  abort and item removal. Its fallback for a missing run removes items
  through the item check.
- **Orphan removal** goes through the item check, wherever it runs.

At start, the scheduler removes each staging directory whose lock it can
take. An enqueue in progress holds the lock for as long as its staging
exists.

### Crash outcomes

| Crash | Left behind | Then |
|---|---|---|
| Before the item | R's staging | The next enqueue of R or the scheduler's start removes it. |
| After the item, before the rename | The item and R's staging | The item check finds no run, and both are removed. |
| After the rename | A complete run and its item | It is dispatched as usual. |

Either way, a redelivery of R is correct. Before the rename it finds no
run and enqueues afresh. An old item left in any queue is then stale.
After the rename the redelivery finds the run and reports a duplicate.
The lock dies with its holder, so nothing waits on a dead process.

A crash during step 6 is the window that follows any status write on
main today. This RFC does not widen it.

## Release requirement

Upgrading needs a coordinated stop: every process that shares the data
directory is stopped before the new version starts. An older process
takes no lock and knows neither staging nor bindings, so it can discard
a staged run's item or create a run beside it. Rolling upgrades are not
supported. Older versions can still read the queue and history: the
binding is an optional field, and staging lives in hidden directories.

## Known limits

- **File systems without reliable kernel locks.** Two hosts can then hold
  one lock; keep the data directory on a local disk, or on a file system
  whose locks every host honors.
- **Power loss.** The item and the rename are not synced together, so a
  run can come back without its item; after power loss, dequeue and
  enqueue again any run that stays queued.
- **Case-only IDs.** On a case-insensitive file system, two IDs that
  differ only in case and publish in the same second collide at the
  dated path; the second rename fails and its enqueue fails. Use IDs
  that differ in more than case.
- **Scans at scale.** Each enqueue lists the DAG's history and the
  target queue's item names, as main's duplicate check and queue listing
  do; the cost grows with retained runs and queued items.
- **Orphans and backpressure.** Until the item check removes it, an
  orphan item counts toward queue lengths, including the 100 runs that
  hold back public webhook deliveries (`publicwebhook.maxQueued`).
- **Downgrade.** An older version ignores bindings and staging: queued
  runs still dispatch, stale items act as they do today, and staging left
  by a crash stays on disk. Stop every process before downgrading too.

## Out of scope

Each of these is a separate defect on main:

- Retry generations: dequeuing a queued retry can leave an older attempt
  showing as queued,
  [#4615](https://github.com/dagucloud/dagu/issues/4615).
- Distributed hand-off: races in durable dispatch admission,
  [#4609](https://github.com/dagucloud/dagu/issues/4609).
- History versus ephemeral run IDs: one ID can be created in both stores,
  [#4616](https://github.com/dagucloud/dagu/issues/4616).
- Index discovery: an item left out of its queue index is never
  dispatched, [#4617](https://github.com/dagucloud/dagu/issues/4617).
- Migration: workspace migration strands queued runs of a shared queue,
  [#4618](https://github.com/dagucloud/dagu/issues/4618). Runs that #4580
  stranded before this fix stay stranded; dequeue them.
- Seeded runs: the same window in `launchSeededDAGRun`,
  [#4619](https://github.com/dagucloud/dagu/issues/4619).

## Verification

- Kill `EnqueueRun` after the staging close, after the item, and after
  the rename. Before the rename, R is absent and its item is removed
  before any redelivery. After it, R is dispatched without one.
- Crash with the item in queue A, redeliver to queue B while B is full,
  then free A. A's item is removed as stale and never runs R. Hold a
  stale scheduler or CLI snapshot across a redelivery to the same queue.
  Only the current item dispatches or aborts R.
- Pause enqueue just after the rename. Dispatch skips R until the lock
  is released. A fast-failing run with automatic retry keeps its retry
  candidate, and its events stay in order.
- Race an enqueue against a direct start and an ephemeral start of one
  ID. Exactly one succeeds.
- Make the rename report an error after it succeeded: enqueue succeeds
  and keeps the item. Make the lookup that follows fail: enqueue keeps
  the item and staging and returns an error, and the next pass settles
  the item.
- Enqueue through the CLI with a close error after a complete write. The
  run is published.
- Enqueue the IDs `NUL` and `CON` on Windows, and two IDs that differ
  only in case.
- Items written before this change, without a binding, dispatch and
  dequeue as today.
- Kill a lock holder on Unix and on Windows. The next taker gets the lock
  at once.
