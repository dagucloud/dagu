# RFC 046: Run Control

- **Status:** Implemented
- **Date:** 2026-12-24
- **Amends:** [RFC 027](027-retry-child-steps-while-root-runs.md) (how a
  request reaches the owner, retry of a finished step)
- **Issues:** #70, #2839, #4111
- **Affected areas:** `runtime`, `dagrun`, `persis`, `humantask`, `chatstep`,
  `queue`, `service/coordinator`, `service/worker`, `service/frontend`,
  `proto`, `api/v1`, `ui`, `specs` (031, 036, 113), `conformance`

## Summary

Give a run one way to be changed from outside, whatever its state and wherever
it runs. Four commands replace every special case: `set`, `rerun`, `settle`,
and `deliver`.

Two features come first:

- **Hold a step.** A user marks a step that has not started. When the run
  reaches it, the step waits until a user releases it.
- **Retry a step while its run is running.** Other branches are not touched.

Five rules carry the design:

1. **One owner.** At any moment at most one process may change a run.
2. **One door.** Every outside change is a command to the owner, applied by one
   function.
3. **One write.** A command's effect and its answer are the same write.
4. **Executions are never overwritten.** A step is a slot in the graph. Each run
   of it is a numbered execution that records which executions it used.
5. **What can be computed is not stored.** "Blocked by upstream", the run's
   status, and which commands are possible are functions of the executions.

## Problem

Retrying a step, approving a step, and holding a step look like three features.
They are one missing concept: Dagu has no definition of who may change a run,
and how.

**A run has two worlds that cannot do each other's work.**

| | Live run | Parked run (waiting or finished) |
| --- | --- | --- |
| Holder of the state | The process, in memory | The status file |
| How it changes | `/stop`, `/retry` on a socket | 22 call sites in 15 files rewrite the file, then start a process |
| Approve, reject, complete a task, chat, set a status | Refused | Works |
| On a worker | Stop only | Through the queue |

Every operation is written once per world, and the missing cells become issues:

- A step waits for approval while another branch runs. Approving it returns
  `400: dag-run is not waiting for approval (status: running)`. Spec 031
  documents the same limit for human tasks.
- #2839: approving one branch does not resume it while another branch waits.
- #4111: a failed child cannot be retried while its root runs. #5446 added one
  cell of the table. #5590 adds one more with 4,051 lines.
- #70: pause and resume, closed without a design.

**A retry has to undo history.** A node holds one state, so a second execution
overwrites the first. The code must then clear the node, save the old state in
case the start fails, subtract from counters, forget an error, and reset the
steps that the failure blocked. `isReady` stores "aborted" on a step that never
ran, and a retry must find and erase it. Whether a later step used a result is
guessed by walking the graph.

More verbs on this base multiply. Three locations, two worlds, and a dozen
operations do not converge by adding cases.

## Design

### Ownership

```text
             start / release
   parked ------------------------> live
     ^                               |
     |     nothing left to do        |
     +-------------------------------+
        locked: re-check, then park
```

- A **live** run is owned by its process.
- A **parked** run (waiting, on hold, or finished) is owned by whoever holds the
  run's lock, for one command.

Both apply commands with the same function:

```text
Apply(state, command) -> (state', answer)     no I/O, no clock, no locks
Next(state)           -> what to start or stop
View(state)           -> run status, blocked steps, possible commands
```

The runner's loop becomes: take an event, `Apply`, write, do what `Next` says. A
finished step and a user's command are both events. After a parked run changes,
it is queued if `Next` has work.

### The door

```text
submit(cmd)                          park()
  if live:                             lock(run)
     append cmd to the control log     apply the unanswered commands
     ring the owner                    if that gives work:
     wait until no park goes on           unlock, go back to work
  if parked:                           write the parked state
     write Apply(state, cmd)           unlock
     queue if there is work
```

- **No lost command.** The owner checks again under the lock before it parks,
  and the sender looks at the run again after that. It is the rule that
  `futex(2)` uses against lost wake-ups: compare under the lock, then sleep.
- **The bell is a hint.** The socket only makes the owner look sooner. If it is
  lost, the owner reads the log on the 5-second check that it already makes for
  a stop. A lost message costs time, never correctness.
- **No double effect.** The status record that holds the effect also holds the
  answer. An owner that takes over after a crash reads both or neither.
- **Save before acting.** The owner writes an accepted command before it starts
  anything for it. On a worker, this is one report to the coordinator. A stop is
  acted on at once, as its command file is on disk before the bell. Its answer
  follows in the write that parks the run.
- **Every command has an answer, even if everyone crashed.** It is the one in
  the status if there is one, else `refused: ended` if the run ended, else
  `pending`. If a run is parked with an unanswered command, whoever takes its
  lock next applies that command first. A request for the answer does so too.
- **Parking is the last write.** The five-second wait for a process to settle,
  which approvals make today, is not needed.
- **A stuck lock does not hold a run.** Only who parks a run holds its lock, and
  the coordinator while it changes a waiting child for an owner on a worker, so that
  the owner cannot park or end meanwhile. The bell rings before anyone waits for it.
  Both sides wait for two seconds at most. A repair then leaves the run to the next
  one, as it could undo another. The worst case is a command left on a parked run,
  which the next change of that run applies first.
- **A command about a step is not applied at a park.** The process could not
  follow it up anymore. The run refuses it as `waiting` or `ended` in the write
  that parks it, and the sender, which still waits, then changes the parked run
  itself.

RFC 027 gave each request four states, a claim, and three timeouts, so that a
retry never runs after the API said no. Here the API never says no on behalf of
an owner. It answers `202 pending`, and the command stays valid because it names
the exact execution it is about.

### Executions

Each step has an `epoch`, the number of its current execution, or 0 before the
first. An execution records its **basis**: the epochs of the executions whose
results it used. Automatic retries stay inside one execution.

```text
fetch@1  ok
load@1   failed        basis {fetch: 1}
report   blocked       computed from load@1, not stored

rerun load@1  ->  load@2 running,  report: pending  (nothing to reset)
```

- **Used by a later step** is a lookup: does a current execution have
  `load@1` in its basis?
- **A late or repeated message is harmless.** Commands and completions name an
  epoch. One that is not current changes nothing.
- **A retry that cannot start changes nothing.** The epoch advances when the
  execution starts, so there is no old state to restore.
- **An accepted retry that waits for a slot is `queued`.** The steps that the
  failure blocked stay blocked, but it blocks no other step until the retry
  starts or is refused. A refused retry leaves the failure as it was.
- An execution whose basis is out of date is not a result. It is stopped if it
  still runs, and its step does not start again until it has ended.

### Commands

| Command | Target | Meaning |
| --- | --- | --- |
| `set` | Run or step | What it should be: `run`, `hold`, or `stop` |
| `rerun` | `step@epoch` | Start the next execution |
| `settle` | `step@epoch` | Give it an outcome and outputs without running it |
| `deliver` | `step@epoch` | Give a running or waiting execution a message |

`set` is a level, not an event: sending it twice, or missing one in between,
gives the same result. The other three name an epoch, so a repeat is refused as
`stale`, or gets the first answer when it has the same command ID.

Every operation of today is one of them:

| Today | Command |
| --- | --- |
| Stop, dequeue | `set stop` |
| Retry a step, live or finished | `rerun` |
| Approve, complete a task, set a status, end a chat | `settle` |
| Reject | `settle` as rejected |
| Push back | `settle` as pushed back, which runs the rewind target and later steps again |
| Chat message, answer to an agent | `deliver` |
| Restart the agent session of a waiting step | `settle` as restarted, which runs the step again from its start |
| **New:** hold and release a step | `set hold`, `set run` on the step |
| **Later:** hold and release a run | `set hold`, `set run` |
| **Later:** stop one step | `set stop` on the step |
| **New:** skip a step | `settle` as skipped |

A command, here a retry inside a child run:

```json
{
  "id": "01K8X...",
  "op": "rerun",
  "target": {
    "path": [{"step": "fanout", "runId": "eth-run"}],
    "step": "transform",
    "epoch": 1
  },
  "consumed": "refuse",
  "actor": "alice",
  "at": "2026-12-24T14:00:00Z"
}
```

`path` names the calls from the run that gets the command down to the ended child
run that holds the step. It is empty for a step of that run itself.
The server sets `actor` and `at`. The others differ only in their own fields:

```json
{"op": "set", "target": {"step": "deploy"}, "desired": "hold"}
{"op": "settle", "target": {"step": "gate", "epoch": 1}, "outcome": "succeeded", "outputs": {"ticket": "OPS-12"}}
{"op": "deliver", "target": {"step": "chat", "epoch": 1}, "message": "Use staging"}
```

A person's decision is one `settle` command for all four outcomes: approved,
rejected, completed, and pushed back. Its target names the waiting execution as
`<attempt>.<epoch>`, like a failure, so no field is added.

The answer is `applied`, `refused`, or `pending`:

```json
{"id": "01K8X...", "verdict": "applied", "epoch": 2}
{"id": "01K8X...", "verdict": "refused", "reason": "consumed", "blocker": "report"}
```

### Rerun and child runs

One rule covers every depth, and both parallel and single calls:

> A rerun starts a new execution of its target, and of each finished call above
> it. The new execution of a call keeps the results of its other children.

The command goes to the innermost run on the path that has not ended. If that
run ended meanwhile, it answers `ended` and the sender looks once more. When
every run on the path has ended, the root opens a new attempt, as today.

A rerun checks the preconditions and routes of the call, unless the command says
to bypass them. The run does that before it answers, so a command whose call does
not meet them is refused with the name of the call, and nothing changes. What is
met then counts for the rerun, also when it waits for a slot. A run cannot check
the preconditions of a call inside a child run, so it refuses a command that
needs such a check.

The steps that the failure blocked follow in every run on the path.

**When a later step already used the result,** the default is to refuse and name
that step. With `consumed: rerun`, the later steps run again too. This is a
choice about side effects, not about safety: the basis keeps results consistent
either way. A UI can ask, and send the second form.

Child runs that have ended come first, since no later step in them has to stop.
There, `includeDownstream` of a retry is that choice, for every ended run on the
path, and `consumed` is not needed. In a running run, a used result is refused.

### Hold

```text
build ok --> test running --> deploy (on hold)
                         \--> report
```

- A hold applies to a step that has not started. Holding a step that runs is
  refused: it can only be stopped.
- The steps before it and on other branches run as usual. The steps after it
  wait.
- When the run reaches the step, the status of the step is `on_hold`. Until then
  it is `not_started`, with a mark. When nothing else is left to do, the run
  parks as `waiting` and its process exits, so a hold can last for a month and
  use no slot, process, or worker.
- A release before the run reaches the step removes the mark, and the run never
  stops. A later release starts the step.
- `stop` works on a run with a step on hold.
- Only a person removes a hold: with a release, or with a retry of that very
  step. Every other retry, automatic or manual, keeps it, so the run stops at the
  step again. A new run has none.
- The DAG timeout starts again after a park, as it does for a waiting run today.

The UI shows **On hold** in yellow and who set it, apart from **Waiting**, which
means an approval or a task. A step has a status of its own for it, since a
`waiting` step with a mark reads as an approval wherever nobody looks at the mark.
The run needs none: it waits for a person either way. The words are "hold" and
"release", since "suspend" already means turning off the schedule of a DAG, and a
step on hold never started, so it has nothing to resume.

Holding a whole run is the same field on the run, and comes later if users need
it. Work in progress then finishes, as in Temporal, Conductor, and Argo. Pausing
a program in the middle of its work is not part of this RFC. A remote call, an
SSH session, or a lease cannot be frozen.

### Workers

Commands and answers need no new RPC. A child run that waits needs one,
`ChangeChildRun`: the coordinator stores the child, and a report of its owner can
only save the status of the owner.

- The sender saves a command in the control log of the run, as for a local run.
  Its bell is a status request to the coordinators that names the operation of
  the command. The reply tells whether the worker of the run takes it.
- Commands travel in the heartbeat response, where `cancelled_runs` is today. The
  coordinator reads the log of a run only after a bell, and at the first
  heartbeat that it sees of the run, since a bell can reach another coordinator
  or one that restarts. It sends a command with each heartbeat until the saved
  status has the answer. Heartbeats come each second, so an answer takes about
  one second, well within the seven that a sender waits.
- A child run in the process of its caller has no heartbeats of its own. Its
  commands travel with those of the task that runs the process, and each names the
  attempt that takes it. The coordinator reads the log of a child run only after a
  bell. One that restarts gets the next bell of the sender.
- Answers travel in `ReportStatus`, since they are part of the status. When a
  report fails, the worker cannot tell whether it was saved. It repeats the report
  before it acts on the answer.
- For a child run that waits, the owner sends the coordinator the ID of the command
  alone. The coordinator checks that the caller holds the claim of the owner, and
  takes the command and the path to the child from its own store. It then does what
  a local owner does: one write saves the effect, the answer, and the checkpoint of
  the next attempt. The same request again changes nothing. When the owner parks
  without the response, a scheduler continues the child, as after a process that
  died. When the coordinator is too old for the RPC, the command is refused with a
  reason.
- For the retry of a step in a child run that has ended, the same RPC only tells
  whether the child can take it. The child gets its new attempt when the call runs
  it again. The task for that says that a person asked during the run, so that the
  steps that the failure blocked follow. A worker that is too old for this gets no
  such task.
- The coordinator holds the lock when a worker's run parks. If a command is
  unanswered, it saves nothing and returns the command. The worker refuses it, as
  a local run does then, and reports again.
- With each heartbeat of its runs, a worker names the operations that it takes. A
  worker that does not announce support gets `stop` only. Other commands are
  refused at once with a reason.
- An older worker would start a held step. A run with one continues only on a
  worker that announces `hold`.
- An answer to an agent names its session. The run that gets the command looks for
  the session on its own host, and refuses the answer when it is gone. This needs no
  request from the server to the worker, and is the same check for a local run.

### What the API and the UI show

Each step lists the commands that are possible now, with the reason for each one
that is not. The owner computes the list with the same checks as `Apply`. The UI
draws it and decides nothing, so `failureId`, `childRetryAvailable`, and the
rules in `stepStatusGate.ts` go away.

`POST /dag-runs/{name}/{dagRunId}/commands` takes a command. The endpoints of
today stay and call it. Each command keeps its current permission and audit
entry. The CLI gets `dagu hold` and `dagu release`, both
with `--step`.

## Evidence

Two throwaway models checked every reachable state of the design. They are not in
the repository. The laws of the second are the test of the core in delivery
step 1.

**The door**, with crashes on both sides and late bells:

| Protocol | Commands lost | Applied twice |
| --- | --- | --- |
| Check whether the run is live, then send, without a lock | 5 states | 0 |
| Lock, but write the answer separately | 0 | 33 states |
| **Lock, one write** | **0** | **0** |

**The core**, on all 64 graphs of four steps with every choice of failing and
`continue_on` steps (16,384 cases, up to 6.9 million states):

| Core | Runs that end with a stale result |
| --- | --- |
| Executions do not record their basis | 103,256 of 245,444 |
| **Basis, later steps run again** | **0** |
| **Basis, used results are refused** | **0** |

The second model also checks a law that replaces most scenario tests:

> **A run whose failed steps were retried ends like a run that never failed.**

It held in all 101,992 end states where every failed step was retried. A hold of
the whole run never let a step start, and a repeated command never applied twice.

The models do not cover a hold of one step, child runs, workers, network file
systems, or a step that fails twice. Tests of the implementation must.

## Performance

- **Idle.** The 5-second check for a stop reads the control log instead. The
  number of file operations does not change, except for one more file check
  while the stop flag of older versions is still read.
- **Lock.** It belongs to one run. The lock of today is shared by every run of a
  DAG and retried every 50 ms, so taking it at each park would make the runs of
  a busy DAG wait for each other.
- **Per run.** One uncontended lock when it parks or ends, about one per second
  at 100,000 runs a day.
- **Per command.** One command file and one status append. Commands that wait
  together share one append. An answered command's file is deleted. Nothing scans
  run history.
- **Limit.** A run accepts a bounded number of unanswered commands.
- **Stored.** Epochs and bases are written only for a run with a rerun; without
  them, each execution is the first. A run keeps its latest 32 answers.
- **Status requests.** The list of possible commands reads the basis. It
  replaces a graph walk per finished group and one more in the browser.

On NFS, a cached directory can hide a new log file for a while. The stop flag has
this limit today. The affected command is then answered as one left on a parked
or ended run.

## Compatibility

- Added status fields are ignored by older binaries. A step on hold has a new
  status value, `on_hold`, stored as 10. Older binaries show it as `unknown`.
- During an upgrade, an owner older than this RFC still gets `stop` through the
  present flag. Other commands to it are refused.
- Older binaries change a parked run under the lock of its DAG. While they are
  supported, a command to a parked run takes that lock, and never together with
  the lock of the run. Only the coordinator takes both, the lock of the run first:
  to save a worker's run that waits, and to change a waiting child of a worker's
  run that is running. For the latter it takes the lock of the worker's run, and
  that of the DAG of the root run.
- Before a downgrade, release held steps. An older binary cannot release them. It
  loses no data, but takes the step for one that has ended: when it continues the
  run, as after an approval on another branch, the run can end without the step,
  as `succeeded` if no step comes after it.

## Delivery

Each step ships alone and removes the code that it replaces.

1. **Core.** What can start, what is blocked, and the run's status, decided
   without I/O in private files of `internal/runtime`, since only the runner
   uses them. The test checks the laws of the second model. `Apply` as one
   function, epochs, and the basis come with their first caller, in steps 2 and
   3. No new commands.
2. **Door.** The control log, the locked park, and `stop` moved onto it. A stop
   needs only `id`, `op`, `desired`, and `at`, and the bell is the present
   `/stop` request, which older owners understand. `target`, `actor`, `desired`
   in the state, and a request for the answer come with the first command that
   needs them.
3. **Retry during a run.** Any failed step of a running run, at the root or in a
   child run, including one in a finished call. The scenarios of #5590 become
   acceptance tests, with credit to their author. It ships in three parts:
   - **Running runs.** Every run, child runs included, has a control log, and
     `POST /commands` on its socket is the bell. A target names the failure as
     `<attempt>.<epoch>`, since a new attempt counts epochs from the start. The
     API shows that name as `failureId`, and the reason why a failed step
     cannot be retried as `retryRefusal`. The present `/retry` endpoint sends
     the command and waits up to seven seconds for the answer. In a running run,
     a used result is always refused, so no execution can have a basis that is
     out of date, and the basis is not stored yet: a later step used a result if
     it started.
   - **Finished calls.** A call that has ended runs again for the one child, in
     its next execution. A call that still runs, such as a parallel step, takes
     the child up at once instead, so that its other children go on. Both
     follow the same rules. A step of an ended child run that is an agent step,
     a human task, or has `nodes`, and a call that repeats or has `nodes`, wait
     for the end of the root run.
   - **Used results in ended child runs.** A retry with `includeDownstream` runs
     the later steps again too, in every ended run on the path. Without it, the
     retry is refused with the name of the later step, and the API shows as
     `retryNeedsDownstream` that this choice is left.
4. **Hold a step.** The test of this design: it should need one field, one
   condition in `Next`, and a button. If it needs more, the core is wrong. It
   refuses what is hard:
   - The field is `hold` on a step, with who set it and when. A running run saves
     it with the answer. It outlives the run, so that a retry stops there again.
   - It needed one thing more, the status `on_hold`. With the field alone, each
     place that handles a waiting step had to tell an approval from a hold.
   - A release of a parked run takes the path of the end of a chat: the lock of
     the DAG, a resume, and the undo of a resume that fails.
   - Holds and releases in a waiting child run whose root runs another step came
     with step 5.
   - [Spec 118](../specs/118-step-hold.md) defines the behavior.
5. **Settle and deliver.** Approvals, tasks, chats, and agent answers. Fixes
   approval during a running branch, and #2839. Removes the outside writers. It
   ships in five parts:
   - **Decisions in a root run, and in a child run that runs or whose root is
     parked.** One function decides a step, for the owner of a running run and
     for whoever holds the lock of a parked one.
     - A resume never runs a failed, aborted, or rejected step again, whatever
       caused it. A decision continues only what it allows. Only a retry runs a
       failed step again.
     - A push back is refused, with the name of the step, while a step that it
       would run again has not ended. It does not stop that step. During a run it
       is also refused for a build step.
     - A push back that resets a call starts its child runs over, as new runs,
       since a child run that continued would not see the feedback. The earlier
       ones stay as history. The path to them no longer resolves, so they take no
       command, and those that wait are aborted as cleanup. A run that
       `dag.enqueue` started is independent and goes on. A rerun of the call
       continues its child runs, as above.
     - A decision about a queued run waits for the run for up to seven seconds,
       and is then refused. It is never stored where a new attempt could miss it.
     - A rejection ends a parked run at once and runs no handler, as before. In a
       running run, the other branches finish, and then `on_failure` and
       `on_exit` run.
     - Agent DAGs take decisions only when they wait, and so do runs on a worker
       until step 6.
   - **Child runs that wait while their root runs.** Decisions, holds, and
     releases.
     - The innermost running run above the child owns the change. It gets the
       command with the path to the child, as for a retry in a finished call.
     - One write to the child saves the effect, the answer, and the checkpoint
       of its next attempt. The owner then saves its own answer and runs the call
       again for that child. If it cannot save its answer, the sender finds the
       one in the child.
     - A rejection ends the child, and the call takes the result. No
       `retry_policy` follows it, at any level: only a person runs the child
       again. A change that lets no step start leaves the child waiting, and
       nothing runs.
     - A stop before the call has its slot keeps the change. A retry of the root
       run goes on from it.
     - A call that repeats or has `nodes`, a child of an agent or a handler, and,
       until step 6, an owner on a worker are refused until the root waits too.
   - **Chats.** Messages, and the end of a chat.
     - A message is a `deliver`, and the end of a chat a `settle`. Both take the
       path of a decision and name the turn that waits. One that comes after
       another turn has run is refused.
     - The command file holds the text of a message until the answer is saved. The
       status and the conversation then keep it as before. No answer, log line, or
       audit entry holds it.
     - A root no longer runs one turn at a time for all of its child runs. Turns
       of a conversation that several runs share still cannot overlap, so a turn
       waits until the active one ends.
     - A message that the API has taken stays stored when the retry that resumes
       the run exits early, like a decision. The scheduler tries again.
   - **Agent sessions.** Answers to an agent, and the restart of a session.
     - An answer is a `deliver` that also names the question. It takes the path of
       a message. A second answer to the same question is refused.
     - The run that gets the command checks whether the browser, desktop, or
       OpenCode session is still there, once per command. The step still handles one
       that goes away later. The server also checks what is on its own host before it
       sends the command, since the run may wait by then. A lost session is marked only
       while no running run owns the status.
     - Only the OpenCode server that asked knows the question, while the session is
       on disk. So the command also names that server, and an answer is refused once
       another one runs.
     - A process keeps the connection to the OpenCode server that it was started
       with. When that server was replaced, its run takes a restart only once it
       waits, since it gets the new connection when it resumes.
     - The restart of a step that has ended is a retry of its run, not a command. It
       needs a run that does not run.
     - A child run whose root has ended takes both and resumes alone, as before.
   - **A status set by hand.** While the run runs, only a failed step can get
     another status. Later work can already build on any other result.
     - The command is a `settle` that takes the path of a retry. It names the
       failure, and it is refused with the name of the later step when one has used
       the result.
     - The step can succeed, with outputs, succeed partially, or be skipped. The
       steps that the failure blocked then go on from that result. Any other status
       would let nothing go on, so it is refused.
     - A router that failed is refused, since the steps that it lists would read its
       value again.
     - It reaches a root run and a child run that run, also on a worker. A step of a
       child run that waits or has ended is refused until the root run ends.
     - The status and the outputs have a field of their own in the command. An owner
       of an older version does not know it, and refuses the command.
6. **Workers.** Until a part ships, its commands to a run on a worker are refused
   with a reason. It ships in six parts:
   - **The transport, with holds and releases** of steps of a root run on a worker.
   - **Retries, decisions, and messages** to a root run on a worker.
     - A step can then run twice in one attempt, so the worker continues its log
       on the coordinator.
     - When a worker dies, whoever ends its run also answers and removes the
       commands left in the control log. Their senders may be gone, and they can
       hold the text of a message.
   - **Child runs that run on a worker,** in the process of their caller or with a
     task of their own.
   - **Child runs that wait,** when one of them or of the runs above them is on a
     worker.
   - **Retries in child runs that have ended,** when one of them or of the runs
     above them is on a worker.
   - **Answers to an agent** whose browser, desktop, or OpenCode server is on the
     worker, and restarts of its session.
     - The run that continues a waiting child run can be on another host than the
       session of the child, and nothing of the child runs on the host of the session.
       It refuses the answer until the root waits too, since nobody can tell whether
       the session is still there. It takes the restart, which needs no old session.
     - To take that answer as well, the server would have to ask the worker of the
       session, which needs a request to a worker that no run is tied to.

Holding a whole run is not planned until users ask for it.

## Alternatives considered

- **Add each operation where it is needed,** as #5446 and #5590 do. Each one is
  smaller than this RFC. All of them together are not, and each adds rules that
  the next one must respect.
- **Replay a full event history,** as Temporal does. It needs deterministic
  workflows and unbounded history to recover a process in the middle of a run.
  Dagu ends a run whose process died, so it would pay for nothing.
- **Only desired state,** as Kubernetes does. It fits `hold` and `stop`, which
  is why `set` works that way. An approval is a fact that happens once.
- **Keep every run's process alive** and always use the socket. A
  waiting run would keep a slot for days, and a socket does not reach other
  hosts.
- **Let the coordinator own all runs.** A local run would need a server.

## Risks

- Step 1 changes the runner's graph loop, the most sensitive code in Dagu. It
  must land without a change in any conformance result.
- An agent DAG has its own loop. It must take commands through the same door, or
  the two worlds come back.
- `foreach`, steps with `nodes`, and build steps keep state below the step. In
  the first version, `rerun` refuses a part of such a step.

## Open questions

1. When a later step used the result, should the UI offer to run it again, or
   only explain the refusal? Decided for child runs that have ended: offer it as
   an explicit choice. Open for running runs.
2. Should a hold have an optional end time? Not in step 4.
