# RFC 027: Retry Child Steps While the Root Runs

- **Status:** Proposed
- **Date:** 2026-11-25
- **Issue:** https://github.com/dagucloud/dagu/issues/4111
- **Affected areas:** `runtime` (runner, `dag.run` executors, agent),
  `persis`, `service/coordinator`, `service/worker`, `proto`,
  `service/frontend` (API, UI), `specs`, `conformance`, and `docs`

## Summary

Let a user retry a failed step in a finished child DAG-run while its root
DAG-run is still running. The retry runs now, inside the running hierarchy,
and the root's final status reflects it.

Only the child's running parallel `dag.run` step can add a retry to its
existing queue. The request reaches the owner through the DAG-run store
for local runs, and through the coordinator heartbeat for runs on workers.

## Problem statement

A root DAG-run fans out to child runs with `dag.run`. When a step in one
child fails early on a transient error, it cannot be retried until every
other branch of the root has finished:

- The UI disables **Retry step** with "Retry unavailable while the root DAG
  run is running."
- `POST /dag-runs/{name}/{dagRunId}/retry` with `subDAGRunId` returns 409:
  "is active and cannot be retried".

The step needs minutes; the wait is often longer. In the issue, an
end-to-end test runs five modes in parallel, each fanning out to up to ten
facility runs. One facility failing in the first minutes leaves the whole
run failed until the longest branch ends, 15 to 25 minutes later.

The workarounds fall short:

| Option | Problem |
| --- | --- |
| `retry_policy` on the step | Covers known transient errors, not every failure |
| Wait for the root, then retry the step | Works, and delays the result by the longest branch |
| **Run step** from the DAG editor | Starts a separate run; the original run keeps its failure |
| Stop the root and retry it | Kills the branches that are still running |

GitLab CI retries a failed job while the rest of its pipeline runs. Airflow
clears a failed task in a running DAG run, and its scheduler runs the task
again.

## Goals

1. Retry a step in a finished child run while the root runs, from the UI and
   from the retry API with `subDAGRunId`.
2. Only that child runs again. The other children keep their results.
3. The root's final status, handlers, and notifications reflect the retry.
   Handlers run once, when the root ends.
4. Single-host, split-pod, and distributed deployments behave the same.
5. No step that already used a result runs on a stale one.
6. Retry after the root has finished is unchanged.

## Non-goals

- Retrying a step of the running root itself, or of any run that is not a
  child. See open question 1.
- Re-running steps that already used the old result. See open question 2.
- Retrying a step in a child run that is still running, waiting, or queued.
- Children of repeating steps. They cannot be retried individually today
  (`ErrRepeatingStepTarget`).
- Steps with `nodes` (RFC 013) and DAGs run by an agent step, in the first
  releases.

## Design

### Overview

```text
root (running) ── modes ──▶ M (running) ── facilities ──▶ F (failed) ──▶ P: step x failed
                                │
                                └─ owner: nearest running ancestor of F

API ──▶ request inbox ──▶ host that runs M ──▶ M's runner
        (DAG-run store)     local: root process, on its 5 s stop check
                            worker: coordinator heartbeat

M's running parallel executor ──▶ queue one retry for F
finished invoking step        ──▶ HTTP 409, retry after the root finishes
```

### Choosing the owner

The API resolves the path and checks permissions as for ordinary child
retries. All ancestors and their invoking steps must still be running.
The immediate parent must be running a parallel `dag.run`. The child must
have finished as `failed` or `partially_succeeded` and the selected step
must be failed or aborted. A finished invocation returns 409 by name even
if none of its dependents has started. Requests never move to an outer
owner or silently become retries of a newly finished root.

### What the owner does

The agent routes the request directly to the active parallel executor.
If a terminal child status precedes its worker result, the executor waits
for that result and gives pending `retry_policy` work priority. It reserves
only the selected child while authorizing, outside the scheduling loop.
Neither wait blocks sibling launches, independent graph branches or stop
handling. A stop cancels the request; authorization still checks the run
and carrier leases and cancellation markers at publication.

The executor queues a `SubDAGExecutor.Retry` with the target step, using
its usual concurrency budget and result aggregation. The target's optional
downstream selection and precondition options apply within that child.
Unselected failures remain in its outcome. The latest result and error per
child replace the previous result and error, leaving siblings untouched.

### Delivering the request

The API, the scheduler, and the workers can run on different hosts. In the
Helm chart, the UI, scheduler, coordinator, and workers are separate pods.
Each run serves `/status` and `/stop` on an abstract Unix socket
(`@dagu_...`), which is reachable only from the same network namespace, so
the socket cannot carry the request. The request takes the path a stop
request takes.

**The inbox.** The API writes a request record to a small collection in the
DAG-run store, the store that holds the abort flag a stop writes.

At most eight requests can be pending per root, and only one per child
run and step. Concurrent submissions beyond either limit receive HTTP
409 before they enter the inbox. The limit is shared by frontends and
does not depend on the owner or retry options. A terminal decision frees
capacity, including for a replacement owner. Disconnecting does not
withdraw an outstanding request. An abandoned reservation expires at
the end of the confirmation window.

| Field | Meaning |
| --- | --- |
| `id` | Request ID |
| `root`, `owner` | Root and owner DAG-run references |
| `owner_worker` | Worker ID from the owner's status; empty for a local owner |
| `step` | The owner's step on the path |
| `path` | The hops below the owner and the target step |
| `include_downstream` | As in today's retry |
| `actor` | Who asked |
| `created_at` | When the API prepared the record |
| `pickup_deadline` | Latest time to claim the request |
| `decision_deadline` | Latest time to authorize the request |
| `carrier_attempt_key` | Worker lease bound at claim time, empty for a local owner |
| `state`, `reason` | See below |

Each change of state is a compare-and-swap:

```text
pending ──▶ claimed ──▶ authorized ──▶ accepted
   │           └──────▶ rejected   (owner conflict or decision timeout)
   └──────────────────▶ rejected   (pickup timeout or older worker)
```

The host claims the record before asking the owner's runner. Claim and
authorization check the deadlines in the record at publication, even when no
API is waiting. The API can reject a pending request at its pickup deadline or a
claimed request at its decision deadline. Authorization and rejection race
on the same record. A successful rejection prevents the owner from
scheduling that request.

The owner records a unique authorization revision while the request is
still claimed and publishes `authorized` only after that guarded write
succeeds durably. A failed revision remains rejectable. Retrying it must
check the cancellation markers and leases again. The owner inserts the
retry into its execution queue and confirms it. The same task lease can
replay the authorization and confirmation if a reply is lost. The executor
submits the work once.

**Local owners.** A local root process runs its children in its own
process, except those dispatched to workers. On the 5-second tick that
already checks for a stop request, a root whose DAG has a `dag.run` step
lists the inbox for records with its root and no `owner_worker`. It claims
each one and hands it to the agent that runs the owner: its own agent or one
of its children in process. This works from any pod that shares the store,
as stop does.

**Owners on workers.** The coordinator lists the inbox at most once a
second, and all heartbeats share that listing. In the heartbeat response to
the worker named by `owner_worker`, it adds that worker's records next to
`cancelled_runs`. The worker claims each record through a new coordinator
RPC through the lease of the task hosting the registered owner. The task
can host the owner as its own agent or as an in-process child. Checking
that lease prevents a stopped sibling task on the same worker from
affecting the decision. Publication holds the cancellation locks of the root,
owner, and carrier and the root and carrier worker lease locks where applicable.
Authorization rechecks stop markers and lease ownership under those locks.

A coordinator rejects requests for owners that lack live retry support
through the target step. Before offering a retry of a distributed child,
the API checks for a compatible worker matching its recorded routing.
The dispatcher requires the same capability for the target retry,
even if the available workers change after admission.

**The answer.** The API reads the record every 250 ms. Deadlines are measured from submission.

- `accepted`: 200 after the owner queues the retry for its current attempt.
  If the owner exits before launching it, inspect the child's attempts and
  retry from the root's final status.
- `rejected`: 409 with the reason.
- Still `pending` at 10 seconds: the API rejects the record and returns 409:
  `the DAG-run did not pick up the retry; it may run an older version`.
- `claimed` with no decision 5 seconds later: 409: `the DAG-run stopped
  before it answered`.
- `authorized` without confirmation 5 seconds after the decision
  deadline: 504. The caller should inspect the child run before sending
  another retry because the first request might have been scheduled.
- If the owner exits before deciding, the request fails with 409.

While the root is running, the API returns 409 if the target child attempt
is still starting, running, or finishing, even if the attempt has no step
records yet. An unknown child or a missing step in a finished child returns
404.

The API deletes terminal local requests after it observes their outcome.
Worker decisions stay available for transport retries for ten minutes.
The frontend removes expired records across all roots at startup and on its
existing minute maintenance tick, including when there is no coordinator.
It sweeps both the project's own run store and its Library run store when
projects are enabled. A lost process cannot recover the execution queue of
an ended owner attempt.

### After the owner accepts

- The target child gets a new attempt, recorded with the actor who asked.
  The owner and the root keep their attempts.
- The owner's step remains running, and the root stays `running`.
- When the root ends, its final status, its `success`, `failure`, and `exit`
  handlers, and its notifications come from the final step states, once. If
  the retry succeeds and nothing else failed, the root's `failure` handler
  does not run.
- The audit log records `dag_retry` with `live: true`, the owner, and the
  outcome.

## API and UI

- **API.** Same endpoint and body: `POST /dag-runs/{name}/{dagRunId}/retry`
  with `subDAGRunId` and `stepName`. Where it returned 409 because the root
  was active, it now reports the outcome of the live retry. The retry
  endpoint adds a 504 response for an unconfirmed authorization. Step
  status responses expose the optional `liveRetryUnsupported` field for
  clients that check support.
- **UI.** In a failed or partially successful child run, **Retry step** is enabled for supported
  failed or aborted steps while the root runs. Its tooltip says the retry runs inside the running root. A 409 shows
  its reason. In a child run that is running, waiting, or queued, the button
  stays disabled, as today.

## Performance

- **UI.** A nested eligible child view subscribes to its immediate parent
  using the existing detail stream and two-second polling fallback. Direct
  children use the root view. No per-row requests.

- **Local runs.** One listing of the inbox every 5 seconds per running root
  whose DAG has a `dag.run` step, on the existing stop-check tick. No new
  ticker. Other runs read nothing new. The check stops when the run ends.
- **Coordinator.** At most one listing of pending offers per namespace per
  second, shared by worker heartbeats. Each offer adds one timestamp file
  (about 32 bytes of data) and one request read per scan while deliverable.
  Claiming or rejecting removes the offer. Retained decisions are not
  scanned. A heartbeat response grows only while a request for that worker
  is pending. For an outstanding offer, the coordinator verifies the
  owner's path to the reporting task before delivery; this reads at most
  one status per ancestor. Heartbeats carry the existing lease claim token
  (about 38 bytes on the wire per running worker task) outside worker stats.
- **API.** Per click, reads the statuses on the path. Admission and release
  each read and conditionally update one shared record per root (under
  2 KiB). On contention, admission checks at most eight request IDs per
  attempt, with at most eight attempts and no directory listing. Each
  admitted request reads an inbox record at most four times per second for
  about 20 seconds. A request through a
  finished distributed child also reads live worker presence once and the
  stored definition of each such child.
- **Growth.** Worker decisions and abandoned requests expire after ten
  minutes and the next sweep. Each frontend scans each run store's inbox
  at startup and once per minute on its
  existing ephemeral run cleanup tick. On the file backend, a sweep lists
  the inbox once and conditionally deletes each expired record,
  including abandoned offer pointers after the pickup window.
  The work grows with inbox entries and stops with the frontend. A record
  grows with the length of its retry path. Cleanup does not scan run history.
- **Upgrade.** No migration, index, or change to persisted run status.

## Security

The API checks execute permission on the root's workspace and on each
child on the retry path. The record carries the actor. Owners trust the
store as they trust the abort flag. Worker RPCs require the carrier lease's
certificate or claim token for offers and decisions. A shared peer
credential or attempt key alone does not authorize either operation.

## Compatibility and rollout

This release covers only a running parallel invocation. A finished step
stays finished, including during a rolling upgrade. Do not mix preview
builds that advertise the same worker capability but allow reopening a
finished step: drain those owners before enabling live retry.

- An older root process never lists the inbox. Its requests are rejected
  after 10 seconds.
- An older worker with a matching certificate rejects the offer at once.
  Without a certificate or claim token the offer expires. An older
  coordinator never relays requests, so they time out.
- Worker polling and heartbeat requests advertise live retry support
  through the target step. The internal selector and inbox namespace
  distinguish this protocol from preview builds.
- Before downgrading the coordinator, stop submitting live retries and
  drain the affected root runs, including queued child retries, with the
  current coordinator and compatible workers. Older coordinators omit
  the worker selector needed to claim these tasks. Inbox expiry does not
  remove or convert tasks already in the dispatch queue. If a downgrade
  strands a task, restore the compatible coordinator and workers to drain it.
- Retry after the root has finished is unchanged.

## Verification and acceptance criteria

1. Nested fan-out: a root `parallel` step over modes, each mode a `parallel`
   step over facilities. A facility child fails while its siblings run.
   Retrying its step is accepted. The facility runs again inside the mode's
   running step, the mode and the root get no new attempt, and the root ends
   `succeeded` when the retry succeeds.
2. The same with every run on workers (`default_execution_mode:
   distributed`), answered within 10 seconds.
3. The same with the root started by the scheduler in another pod than the
   API.
4. Retries for two different children of one running `parallel` step are
   both accepted. A second retry of the same child while it runs is
   rejected.
5. A `parallel` step whose retried child succeeds ends `succeeded`.
6. When `fan_out` has finished and `long_branch` is running, retry returns
   409 naming `fan_out`, regardless of whether `report` has started.
7. A successful retry before `fan_out` finishes lets `report` run normally.
8. A pending automatic retry takes priority over a manual request.
9. A retry that makes the root succeed runs its `success` handler and not
   its `failure` handler.
10. A root or worker from an older binary is rejected within 10 seconds.
11. A retry in a child run that is still running is rejected, as today.
12. After the root finishes, retry behaves as today.
13. The audit log and the child's new attempt record the actor.

## Alternatives considered

- **The owner's Unix socket.** Each run already serves `/status` and `/stop`
  on one. Abstract sockets reach only the same network namespace: not
  workers, and not the scheduler pod from the API pod in the Helm chart.
- **Each running agent checks its own request file.** Runs with no `dag.run`
  step pay for a check they can never use, and agents on workers do not
  read the shared store.
- **Retry the child on its own now and update the root later.** The step
  runs twice, the root runs its `failure` handler before the fix lands, and
  the root needs a way to notice the new result.
- **Stop the root and retry it with the path.** Kills the branches that are
  still running.
- **Hold `dag.run` steps open until the root's other branches end.** Delays
  every dependent, including those under `continue_on`.
- **Reopen any finished step and re-run the steps after it,** as Airflow's
  clear with downstream does. Re-runs steps that already used the old
  result, and resets much more runner state.

## Consequences

- A running DAG-run takes a second kind of request from outside, after stop.
- A child's attempt count can grow while its root has one attempt.
- Pickup adds latency: up to 5 seconds for a local owner, and 1 to 2 seconds
  for an owner on a worker.

## Open questions

1. Should a later release allow reopening a finished invocation before any
   dependent has consumed its result?
2. Should a retry be allowed to re-run dependents that already used the
   result, after a confirmation?
3. Steps with `nodes` (RFC 013) track nodes as well as child runs. Should a
   later release cover them?
4. Should local pickup be faster than the 5-second stop check?
