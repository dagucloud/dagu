# RFC 036: Queue Admission of New Runs

- **Status:** Proposed
- **Date:** 2026-12-04
- **Affected areas:** `persis/file/dagrun` (creating a new run),
  `persis/store` (finding a run's queue items), `intake` (enqueue),
  `service/scheduler` (dispatch), and `cmd` (`dagu dequeue`)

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

The lock of run R of DAG D is a `FileLock` on
`<D>/dag-runs/.run-locks/<hh>`, where `<D>` is D's directory in the run
store (`DAGDirName`) and `<hh>` is the first byte of SHA-256(R) in hex.

- Every process using the data directory resolves `<D>` the same way, so
  they all lock the same file.
- The 256 files are created on first use and never deleted. A file per
  run ID would grow with every run and could not be deleted safely, since
  one process can hold the old file while another creates a new one. Two
  IDs that share a file only wait for each other.
- A holder that must proceed waits by retrying `TryLockFile` at a short
  interval until its context ends, as the certificate lock does. No call
  chain takes the lock twice.
- A process that holds several locks takes them in this order: a queue's
  process lock, the run-ID lock, then the run store's DAG lock.

### Enqueue

`EnqueueRun` takes R's lock, then:

1. **Duplicate check.** It reads D's history, not a cache. R in history
   is a duplicate, refused as today.
2. **Orphans.** An item of R with no run in history is left by a crash.
   Enqueue removes R's items from the target queue. The queue store finds
   them by record name, which ends in the run ID, and reads only those. It
   also removes a leftover `<D>/dag-runs/.staging/R`.
3. **Build.** It creates the attempt in `.staging/R`, writes the `queued`
   status, and closes it. Staging writes nothing outside its directory:
   no latest-attempt pointer, retry-candidate or artifact index, slot
   record, or event.
4. **Item.** It creates the queue item.
5. **Publish.** It renames `.staging/R` to R's dated directory
   (`YYYY/MM/DD/dag-run_<time>Z_R`). The run exists from this moment. It
   then updates the pointer, indexes, slot record, and event for the
   published run, as the first status write does today.
6. It releases the lock and returns the published attempt.

A failure before the rename removes the item and `.staging/R` under the
lock, and enqueue fails as today. If the rename reports an error, enqueue
looks R up in history, still under the lock: found means it succeeded,
missing means it removes the item and staging and fails. The lock makes
that check exact, since no other process can create R meanwhile.

Staging sits inside `dag-runs`, so the rename stays on one file system.
History lookups list only year directories, so they never see `.staging`
or `.run-locks`.

### Direct start

A new root run started without the queue (`CreateAttempt` in
`persis/file/dagrun/store.go`) takes R's lock around its duplicate check
and directory creation. It costs one open and lock per new run, and it
stops a direct start from creating R while an enqueue of R is between its
check and its rename. A direct start does not stage, since it has no item.

### Removing an item whose run is missing

Three paths remove an item because its run is missing:

- the dispatcher (`dispatchQueuedItem`, `service/scheduler`);
- `dagu dequeue <queue>` (`dequeueFirst`, `cmd/dequeue.go`);
- the fallback of `dagu dequeue --dag-run` when the run lookup fails.

Each takes R's lock, looks R up in history again, uncached, and removes
the item and `.staging/R` only if R is still missing. Otherwise it treats
the item as one whose run exists. The dispatcher does not wait for the
lock: on `ErrLocked` it leaves the item for its next pass.

At start, the scheduler removes each `.staging/R` whose lock it can take.
An enqueue in progress holds R's lock for as long as its staging exists.

### Crash outcomes

| Crash | Left behind | Then |
|---|---|---|
| Before the item | `.staging/R` | The next enqueue of R or the scheduler's start removes it. |
| After the item, before the rename | The item and `.staging/R` | The dispatcher takes the lock, finds no run, and removes both. |
| After the rename | A complete run and its item | It is dispatched as usual. |

Either way, a redelivery of R is correct. Before the rename it finds no
run, clears the orphans, and enqueues afresh. After the rename it finds
the run and reports a duplicate. The lock dies with its holder, so
nothing waits on a dead process.

A crash after the rename but before the pointer, indexes, slot record,
and event is the window that follows any status write on main today.
This RFC does not widen it.

### Known limits

- **Mixed versions.** An older scheduler takes no lock and can discard a
  staged run's item; stop every older Dagu process using the data
  directory before starting this version.
- **File systems without reliable kernel locks.** Two hosts can then hold
  one lock; keep the data directory on a local disk, or on a file system
  whose locks every host honors.
- **Power loss.** The item and the rename are not synced together, so a
  run can come back without its item; after power loss, dequeue and
  enqueue again any run that stays queued.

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
  the rename. Start the scheduler and redeliver the same ID. Each case
  ends with one run, dispatched once, and no item or staging left over.
- Hold an enqueue between the item and the rename while the dispatcher
  runs. The item survives and the run is dispatched after publication.
- Race an enqueue and a direct start of one ID. One succeeds and the
  other is refused as a duplicate.
- Make the rename report an error after it succeeded. Enqueue reports
  success and keeps the item.
- Run `dagu dequeue <queue>` and `dagu dequeue --dag-run` against an
  enqueue in progress. Neither removes its item.
- Kill a lock holder on Unix and on Windows. The next taker gets the lock
  at once.
