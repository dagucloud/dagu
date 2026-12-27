# RFC 047: Placing Sandboxed Runs

- **Status:** Proposed
- **Date:** 2026-12-26
- **Builds on:** [RFC 039](039-sandboxed-steps.md) (sandboxed steps),
  [Spec 117](../specs/117-sandbox.md) (workers), and
  [Spec 108](../specs/108-peer-transport.md) (invites, **Add worker**)
- **Affected areas:** `dispatch`, `service/coordinator`, `service/worker`,
  `sandbox/storage`, `service/scheduler`, `service/frontend`, `service/mcp`,
  `cmd`, `proto`, `api/v1`, `ui`, `scripts/installer.sh`, `specs` (108, 117),
  `conformance`, and `docs`

## Summary

An author writes `sandbox`. Dagu finds a host that can run it and has room. To
add such a host, a person pastes one command.

Three changes, each of which ships alone:

1. **Placement.** A server that can never run a sandbox sends a sandboxed DAG to
   a worker that can.
2. **Room.** A worker gets no more sandboxed runs than its host can start. The
   others wait where any worker can take them, and say why.
3. **Joining.** The command of **Add worker** installs Dagu, checks the host for
   sandboxes, and leaves a worker that survives a restart.

The YAML does not change.

## Problem

Sandboxed steps run on workers today, but the author and the operator have to
know how.

| What a person does | What happens today |
| --- | --- |
| Adds `sandbox` to a DAG on a server in Docker, Kubernetes, or on Windows | The step fails, also while a worker that can run it is connected. The author must know `worker_selector` |
| Starts 20 sandboxed runs with two workers | One worker can take all 20. It accepts 100 runs (`worker.max_active_runs`), and its host starts only the sandboxes that fit in `sandbox.max_memory`. The other steps wait there while the second worker is idle |
| Asks why a run does not go on | Only the log of the step says that it waits for a sandbox |
| Selects **Add worker** | Gets `dagu worker ...`, which runs in the foreground. Installing Dagu, the AppArmor profile of Ubuntu, and the service are left to them. The dialog does not mention sandboxes |

Lowering `max_active_runs` to 4 is no way out. It also limits runs without a
sandbox. And a run that waits for a child run keeps its slot, so four parents can
hold every slot while no child can start.

## Goals

1. A DAG with `sandbox` runs on every server that has a capable worker, without
   another key.
2. No run waits for a sandbox on one worker while another has room.
3. A run that waits says what it waits for.
4. A new Linux machine or Mac runs sandboxed steps after one pasted command and
   at most one question.

## Non-goals

- **Sandboxes in containers.** RFC 039 leaves them to a design of its own.
- **Making and removing machines.** An autoscaling group uses a reusable invite.
- **Moving work off a busy server.** A server that can run sandboxes runs its
  DAGs itself, and their steps wait there as today. The `working_dir` of such a
  DAG is on the server.
- **Following a named sandbox.** A name belongs to one host. `setup` makes
  another host ready, and `worker_selector` keeps a DAG on one.

## Design

### Placement

The first rule that matches decides. Rule 5 is new.

| | Condition | Runs |
| --- | --- | --- |
| 1 | `worker_selector: local` | On the server |
| 2 | No coordinator | On the server |
| 3 | `worker_selector` has labels | On a matching worker |
| 4 | `default_execution_mode: distributed` | On any worker |
| **5** | **A step of the DAG is sandboxed, and this host can never run a sandbox** | **On any worker that can** |
| 6 | Otherwise | On the server |

- **Never** means a host where Dagu starts no sandbox, whatever a person adds
  (Spec 117, Hosts): Dagu in a container, Windows, or a Mac with Intel. It does
  not change while Dagu runs.
- **A host that a person can repair keeps its runs.** On Ubuntu without the
  AppArmor profile, the step fails and names the fix, as today. If such a host
  sent its runs away, the repair would silently move them back.
- **Each DAG decides for itself.** Its own steps, handlers, and `foreach` bodies
  count. A child DAG follows the same rules where its parent runs, so a parent on
  the server, or on a worker in a container, can have a sandboxed child.
- **`type: build` stays on the server,** since it cannot run on a worker.
- **Without a capable worker,** the run waits as for a missing label: a run from a
  queue until there is one, and any other for `coordinator.worker_wait_timeout`,
  2 minutes by default, after which it fails. The reason says that this server
  cannot run sandboxes, and points to **Add worker**.

### Room

```text
 worker                              coordinator
 free = max_memory, max_cpus         gives this worker a run that
        - in use                     - shares a sandbox of names, or
        - arriving                   - needs no more than
 names = the named ones among            free - given
         in use and arriving
        |                                 ^
        '---- heartbeat, each second -----'
```

**Room is memory and CPUs, not a number of sandboxes.** The host bounds what its
sandboxes have together (Spec 117, Configuration), so the coordinator counts the
same. `max_cpus` counts only where a person set it.

**What a run needs** is the `memory` and `cpus` of its largest sandbox. Many runs
can work in one named sandbox at the same time, so a run needs nothing for a
sandbox that has a name and is in use on that worker. A size that the DAG leaves
out is the default of that worker, which its heartbeat reports. A name that is
known only when the step starts counts as a sandbox of its own.

The worker counts, because only its host knows:

- **In use:** the sandboxes that a step or a shell uses or waits for. An idle
  sandbox counts as free, since Dagu stops it for a step that needs its share.
- **Arriving:** what each run needs that the worker accepted and that has not
  opened a sandbox yet, for at most 30 seconds. Runs that use the same named
  sandbox count once.

The coordinator subtracts **given**, which counts in the same way the runs that it
gave the worker and that the worker's last heartbeat does not list. The heartbeat
that first lists a run also counts it as arriving, so none is missed in between.

With two workers whose `max_memory` is 16GiB, and sandboxes of 4GiB:

| Runs | Result |
| --- | --- |
| 20 without a name, or each with its own | 4 on each worker. 12 wait, and the oldest goes to the first worker with room |
| 20 that share `sandbox: dev` | All start, in one `dev` on each worker |
| 1 that uses `dev`, while all memory is in use and `dev` is one of the sandboxes | Starts at once |
| 1 with `memory: 32GiB` | Fails, and names the largest `max_memory` of the connected workers |

- **Runs in one sandbox share its `cpus` and `memory`.** Dagu does not limit how
  many there are, as today. The queue of a DAG does, with `max_concurrency`.
- **The oldest run that a worker can take goes first.** While it does not fit, that
  worker gets no later run that needs room, so that small runs do not keep a large
  one waiting for good.
- **A parent that waits for a child holds no room** after its first 30 seconds,
  so parents cannot keep their children from starting.
- **Other runs are not affected.** A full worker still takes them.
- **The count is a guide. The host decides.** Several coordinators, two workers
  on one host, or a run whose sandboxed step comes late can exceed the count. The
  step then waits for its turn on its host, as today. So an error in the count
  costs time and never correctness.

#### A run that waits for room

- It is `queued`, with the reason that every worker that can run it has its
  sandboxes in use.
- It has no time limit. Room becomes free when work ends, while a missing worker
  may never come.
- It starts within a few seconds of room becoming free. The heartbeat that
  reports room wakes the polls that wait at that coordinator.
- A stop ends it at the coordinator, as for a run that waits for a worker.

**System Status** shows `12 of 16 GiB` in use by sandboxes for each worker that can
run them, and the CPUs where they are limited.

### Joining

For a machine, **Add worker** gives this command instead of `dagu worker`:

```bash
curl -fsSL https://raw.githubusercontent.com/dagucloud/dagu/main/scripts/installer.sh | bash -s -- \
  --version v2.32.0 \
  --worker dagu.internal:50055 \
  --worker-labels pool=agents \
  --worker-invite dagu1...
```

The installer can already make a service for the server. `--worker` makes one for
a worker:

1. **Install** the version of the server, with the sandbox programs.
2. **Check** the host with `dagu sandbox check`. If commands can add what it
   lacks, the installer shows them and asks before it runs them. Without a
   terminal, it only prints them.
3. **Make the service** `dagu-worker`, with a `DAGU_HOME` of its own, so that a
   server on the same machine is not touched. The invite is in a file that only
   the service's user can read.
4. **Start it,** and say whether the worker joined.

- **No option for sandboxes.** The check runs each time. A person who declines
  the fix, or whose machine cannot run sandboxes, gets a worker for other runs.
- **The check comes before the start.** AppArmor applies a profile when a program
  starts. For the same reason, the fix that Dagu shows on a running host must end
  with a restart of Dagu, which it does not say today.
- **The dialog shows the result:** that the worker joined and gives its sandboxes
  16 GiB, or what its host lacks with the commands, as the page Sandboxes
  does. It asks the worker once, through the request that this page uses.
- **One tab for Linux and macOS.** Docker and Kubernetes keep theirs, with one
  line that a worker there runs no sandboxes.
- `dagu worker invite` and the MCP action `add_worker` give the same command. A
  development build has no release to install, and gives `dagu worker` as today.

## Failure behavior

| Event | Result |
| --- | --- |
| No capable worker is connected | A run from a queue stays queued. Any other fails after `worker_wait_timeout`. Both point to **Add worker** |
| Every capable worker is full | The run waits, and says so |
| A worker stops after it was given a run | As today: the run goes back to the queue, or fails when it had started |
| The worker cannot read its count | It reports no count, and gets runs without a limit, as an older worker does |
| The installer cannot reach the coordinator | It leaves the service, which tries again, and prints the address and the usual causes |
| The person declines the fix | The worker joins and takes runs without sandboxed steps |

## Security

- **More DAGs reach workers.** Rule 5 sends the definition and the secrets of a
  DAG to any capable worker. A worker that joined is trusted as the server is
  (Spec 108). `worker_selector` limits a DAG to some of them, and
  `worker_selector: local` keeps it on the server.
- **The installer changes the system only after a yes.** The AppArmor profile
  gives `dagu` and the programs that it starts what Ubuntu restricted, as the
  security page of the docs says.
- **The invite is in the command,** as today. It is single use and ends after 24
  hours unless the admin chooses otherwise.

## Performance

- **Placement.** One look at the steps of a DAG that is already loaded. Whether
  the host can run sandboxes is read once for each process.
- **Worker.** While it has a sandboxed run, it reads two folders and the state of
  the sandboxes that run each second, on its own disk. `max_memory` bounds how many
  there are. A worker without one reads nothing.
- **Heartbeat.** The free memory and CPUs, the default sizes, and the names of the
  sandboxes in use. No new message.
- **Coordinator.** It reads the stored heartbeat of a worker only while a
  sandboxed run waits, at most once a second for each worker. A full worker is
  matched as one without sandboxes, so the cache of polls that match nothing still
  answers.
- **Waiting runs.** One status write when a wait starts, at the dispatch or in the
  pass that already ends waits every 45 seconds. Nothing scans run history, and
  nothing grows with stored runs.
- **UI.** No new polling. The dialog makes one request after a worker joined.
- **Upgrade.** No index change and no migration.

## Compatibility

- **DAGs.** Rule 5 changes only DAGs with a sandboxed step on a server where that
  step always fails. One case ran before: a DAG whose sandboxed step was skipped,
  or was a handler that was not needed. It now goes to a worker as a whole.
  `worker_selector: local` keeps it on the server.
- **An older worker** reports no count, and gets runs as today.
- **An older coordinator** ignores the count, and gives runs as today.
- **A downgrade** is safe. A run that waits is an ordinary queued run.
- **The present command** `dagu worker` with an invite keeps working.

## Delivery

1. **Placement.** The rule in `internal/dispatch` and its twin for child DAGs,
   the reason, the text in the editor, and Spec 117. The smallest change, and it
   removes the failure that new users meet first.
2. **Room.** The count, its use at the coordinator, the reason of a waiting run,
   and System Status.
3. **Joining.** The worker mode of the installer, the dialog, the CLI, the MCP
   action, and Spec 108. The page "Sandboxes on Workers" of the docs then starts
   with this command.

## Acceptance criteria

- With the server in Docker and one Linux worker, a DAG that has only `sandbox`
  and `run` succeeds. With `worker_selector: local`, its step fails as today.
- With no worker, the same run stays in its queue, or fails after the wait when it
  was started directly. Both name **Add worker**.
- On an Ubuntu server without the AppArmor profile, the step fails on the server,
  also while a capable worker is connected.
- With two workers of 8GiB, 6 runs that each hold a sandbox of 4GiB start as 2 and
  2. The other 2 are `queued` with the reason, and start when there is room.
- A run that needs 8GiB starts in its turn, also while runs that need 1GiB keep
  coming.
- With one worker that has room for one sandbox, two parents that each call a
  sandboxed child on that worker both succeed.
- Six runs that share one named sandbox run at the same time on a worker with room
  for two, also while another sandbox uses the rest.
- While a worker has no room, a run without a sandboxed step starts
  on it.
- On a new Ubuntu 24.04 machine, the pasted command and one yes give a worker that
  runs a sandboxed step, also after a restart of the machine.

## Alternatives considered

- **A full worker does not ask for sandboxed runs.** Workers ask for work, so
  this needs no count at the coordinator. But what a poll asks for is fixed when
  it starts, and a poll waits until it gets a run. Each change would cancel polls,
  and a run that is given to a poll at that moment waits 90 seconds until its
  claim ends.
- **Limit runs with a sandboxed step for each worker.** Simple, but a parent that
  waits for its child would hold room, which can stop both for good. And runs
  that share a sandbox would count more than once.
- **Send each sandboxed DAG to workers.** One rule for every server. But a DAG on
  a laptop that runs sandboxes well would need a worker, and its `working_dir` is
  on the laptop.
- **Send a run away when the server is not ready or is full.** The place of a run
  would then depend on the moment. The files in its `working_dir` do not move with
  it.
- **A label `sandbox=true` that each capable worker sets.** Authors would still
  need `worker_selector`, and a label tells nothing about room.
- **A separate script for workers.** It would repeat the download, the checks,
  and the services of the installer.

## Risks

- **Hosts that differ but share a data directory,** such as a server in a
  container and a CLI on its host, can place the same DAG differently. A stop from
  the other host then takes effect when a worker claims the run, and not at once.
- **A named sandbox in steady use** keeps its share, so runs that need room can wait
  long, as they do on one host today.
- **A run whose sandboxed step comes late** stops counting after 30 seconds. With
  many such runs, some steps wait on their host, as today.

## Open questions

1. **Prefer a worker that already has the named sandbox?** It would save one
   `setup` for each worker and name. Proposed: not in this RFC.
