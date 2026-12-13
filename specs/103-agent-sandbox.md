# Spec 103: Agent Sandbox and Step Secrets

## Status

Partially implemented. A section marked "(planned)" is not on main.

Main has [Step secrets](#step-secrets) and [Isolation](#isolation), on Linux with one restricted
user for each process, except where the list below says otherwise. For a step of a child DAG that runs in the process of its parent,
the coordinator checks that the attempt has no final status, but not the status of the step.

Main picks the isolated steps by another model, which this spec replaces:

- Every `agent.run` step is "untrusted". In a DAG with an `agent.run` step, every other step that
  runs a process is untrusted too, unless it sets the step key `untrusted: false`.
- An untrusted step runs isolated with `sandbox.mode: user`, and as the Dagu user with
  `sandbox.mode: off`. Without a mode, it fails with the reason `sandbox_required`.
- A DAG with an `agent.run` step has step scope: every step gets only the secrets that it lists.
- In a DAG with an `agent.run` step, `dagu validate` rejects a step that runs its process in a
  container or on another host.
- The log lines and errors of isolation say "untrusted step", and the marker file is
  `<work directory>.untrusted-handoff`.

## Overview

In short:

- An agent step with the sandbox runs its agent CLI as a separate Unix user, the restricted user.
- The restricted user cannot read the secrets, the client certificate or the configuration of
  Dagu, and cannot change `.git`.
- Every other step runs as the Dagu user.
- An agent step gets no secret. Other steps get secrets as in a DAG without an agent step.
- A later step that runs a file that the agent changed runs agent code as the Dagu user.

```yaml
secrets:
  - name: GIT_TOKEN
    ref: git-token
steps:
  - id: fix
    action: agent.run
    with:
      provider: claude
      prompt: Fix the failing test.
      sandbox: true          # run the agent as the restricted user
  - id: push
    secrets: [GIT_TOKEN]     # only this step gets the token
    run: git push origin HEAD
```

**The Dagu user** is the user of the Dagu process that runs the step. **An agent step** is a step
with the action `agent.run`. **The work directory** is the directory that `DAG_RUN_WORK_DIR` names.

## Step secrets

In short:

- A DAG with a step that has the key `secrets` has step scope.
- With step scope, a step gets only the secrets that it lists. Otherwise it gets every secret.
- An agent step gets no secret, in any DAG.
- A `foreach` step and a step in its body get no secret.
- On a worker, the value of a registry secret arrives only when a step that lists it starts.

### The key

A secret that a step gets is a variable of the step process and a value for `${NAME}` in its
fields. A secret that it does not get is absent from both. Dagu masks the values of all secrets of
the run in every log and every record, as in Spec 069.

`dagu validate` rejects these cases. The error names the step or the field, and the secret:

- a name that the DAG does not declare, or that appears twice in one list
- `secrets` on an agent step, on a `foreach` step, or on a step in its body
  (`<step>.foreach.steps[<i>].secrets`)
- `secrets` in `defaults`. The error tells the author to set the key on each step.
- a reference `${NAME}` to a secret, or to the process variable that a secret with provider `env`
  reads, in a field that does not get the secret: a field of an agent step in any DAG, and the
  fields of [Step scope](#step-scope) in a DAG with step scope

### Step scope

With step scope, these fields get no secret, because their value reaches more than one step, or
no step:

- the `env`, `foreach.items` and `foreach.key` of a `foreach` step
- the DAG-level `env`, `dotenv`, `params`, `shell`, `shell_args`, `working_dir`, `container`,
  `ssh.shell` and `preconditions`
- in a DAG of `type: agent`, `llm` and the `description` of a task, which the agent reads. Each
  action gets the secrets that its list names ([Spec 032](032-agent-dag.md#secrets)).

These fields get every secret, because only Dagu reads them: the SSH login (`ssh` except `shell`),
`smtp`, `mail_accounts`, `error_mail`, `info_mail`, `wait_mail`, `registry_auths`, `s3`, `otel`,
and the model key of a DAG of `type: agent`. A DAG-level default that becomes part of a step, such
as `defaults` or a definition in `harnesses`, is a field of that step.

### Resolution

Dagu resolves the provider secrets, and the registry secrets of a process without a coordinator,
when the run starts, as in Spec 069. A secret that fails stops the run before the first step.

On a worker, a registry secret (a secret with `ref`) has two phases:

1. **Check.** When the run starts, the worker asks the coordinator to check each registry secret.
   A secret that fails stops the run before the first step. A secret of a field that only Dagu
   reads gets its value here.
2. **Fetch.** When a step that lists the secret starts, the worker asks the coordinator for its
   value, for that step.

The coordinator gives the value only when the lease of the attempt is valid, the `secrets` list of
the step names the secret, and neither the attempt nor the step has a final status. An action of a
DAG of `type: agent` can run again, so it has no final status while its attempt runs. Otherwise the
step fails with `PermissionDenied`, and the error names the step and the secret.

When a step ends, the worker removes its secrets from the variables of every later process. It
keeps the values in memory until the run ends, only to mask them.

## The sandbox of an agent step (planned)

In short:

- `with.sandbox: true` runs the agent CLI as the restricted user, with [Isolation](#isolation).
- `with.sandbox: false` runs the agent CLI as the Dagu user.
- Without the key, the agent CLI runs as the Dagu user. The YAML alone decides, never the host.
- `with.sandbox: true` on a host without a sandbox fails the step before the CLI starts.
- Only an agent step can use the sandbox.

### Default and errors

A host has a sandbox when the configuration of the Dagu process that runs the step has the block
`sandbox` ([Host configuration](#host-configuration)).

| `with.sandbox` | Host with a sandbox | Host without a sandbox |
| --- | --- | --- |
| `true` | Sandboxed. | The step fails before the CLI starts. |
| `false`, or not set | Runs as the Dagu user. | Runs as the Dagu user. |

The value is a literal `true` or `false`. `dagu validate` rejects any other value, a reference
included, because Dagu places the run on a worker when it loads the DAG ([Spec
092](092-agent-workers.md#routing-planned)).

The error of `with.sandbox: true` on a host without a sandbox names the step and the configuration
file that the process read, or the path where it looked for one:

```text
agent step "fix": with.sandbox: true needs a sandbox on this host: set "sandbox: {mode: user}" in "/home/dagu/.config/dagu/config.yaml" on Linux, or set with.sandbox: false
```

### What an agent step gets

| | `sandbox: true` | `sandbox: false` |
| --- | --- | --- |
| Runs as | The restricted user. | The Dagu user. |
| `HOME` and `TMPDIR` | A new private folder of the step. | Those of the Dagu user. Temporary folders of the step lie in the temp folder of the host. |
| Files of the CLI | Its config, MCP and skills files lie in private or read-only folders. The CLI works in a new folder in the work directory. | As Spec 091 states. |
| `DAGU_OUTPUT_FILE` | A copy that the restricted user can write, copied back when the step ends. | The output file of the step. |
| `WEBHOOK_PAYLOAD_FILE` | A read-only copy. | The payload file of the run. |
| Other steps of its run | Wait until it ends. | Run as the DAG schedules them. |
| Later steps | Get the [protections](#protections-for-later-steps), a private `HOME` included. | Get the protections, except the private `HOME`. |
| Step log | | The line `sandbox: off (this step runs as the Dagu user)`. |

In both modes, the step needs a model connection ([Spec 093](093-model-connections.md)), gets the
variables of the model relay and a config folder of its own, gets no secret of the run, and gets
no `DAGU_` variable except `DAGU_OUTPUT_FILE`. Its preconditions, its handlers and the command
substitutions `$(...)` that Dagu evaluates in its fields run as the Dagu user.

### The author's responsibility

The sandbox protects the Dagu user only while the agent runs. A later step that runs a file that
the agent changed, such as `npm test` after the agent step, runs the agent's code as the Dagu user,
with that step's secrets. Dagu does not prevent it. Put checks that run the agent's output inside
the agent step, or in a separate run.

## Host configuration

In short:

- The block `sandbox` in the configuration file gives a host its sandbox. Without it, the host has
  none.
- The restricted users are a range of user IDs that starts at `sandbox.uid`.
- The operator reserves the range and meets the prerequisites.
- A command that runs steps checks the range when it starts.

```yaml
sandbox:
  mode: user
  uid: 61000   # the first user ID; 61000 by default
```

| Key | Type | Rule |
| --- | --- | --- |
| `sandbox.mode` | `user` | Required in the block. |
| `sandbox.uid` | integer | Optional, 61000 by default. The range lies from 1 to 4294967294 and holds no user ID or group ID of the process. |
| `sandbox.size` | integer | See [Pool of restricted users](#pool-of-restricted-users-planned). |

Dagu reads the block from the configuration file only, and `dagu config` prints it. Every command
that loads the configuration stops at start, with exit code 1, on a value of the wrong type or out
of range, on `sandbox.uid` without `sandbox.mode`, on an unknown key such as `sandbox.gid`, and
when the variable `DAGU_SANDBOX` exists. That error never shows the value:

```text
config: the environment variable DAGU_SANDBOX is not read: set the block sandbox in the configuration file
```

### Prerequisites

The operator runs Dagu:

- on Linux, as user ID 0 with `CAP_SETUID`, `CAP_SETGID`, `CAP_CHOWN`, `CAP_FOWNER`,
  `CAP_DAC_OVERRIDE` and `CAP_KILL`, and with the flag no-new-privileges
- on a host with `fs.protected_hardlinks` set to 1 and `kernel.yama.ptrace_scope` set to 1 or more
- with a `/proc` whose `hidepid` option hides no process of the restricted user from Dagu

The operator also ensures what Dagu cannot check:

- **The range is reserved.** No account and no group of the host, from any source such as a
  directory service, has an ID of the range.
- **Processes that can reach each other share one lock directory.** Dagu processes that see each
  other's processes, or share a temp folder or a volume of work directories, share the lock
  directory and the mapping of user IDs, or use ranges that map to disjoint user IDs of the host.
  Otherwise one process could kill the agent of another, or reach its work directory.

### The restricted user

On main, each process has one restricted user, the first ID of the range. The range holds one ID
for a local run and `worker.max_active_runs` IDs for a worker. The group ID of a restricted user is
its user ID, and it needs no entry in `/etc/passwd`. Sandboxed agent steps that use the same
restricted user run one at a time, across the processes that share a lock directory: `/run/dagu`,
or a folder in the data directory when the process cannot use `/run/dagu`. Before each step, Dagu
checks that no account of `/etc/passwd` and no group of `/etc/group` has the ID.

### Checks of the range

With a sandbox, a command that can run steps in its own process checks at its entry, before it
loads a workflow, opens state or changes a run, that the range lies from 1 to 4294967294 and holds
no ID of the process, that the process meets the [prerequisites](#prerequisites), and that it can
use each ID as a user ID and a group ID and switch to the first. Dagu tries the switch only while
no sandboxed agent step holds the ID. Otherwise the check is incomplete, and the step tries the
switch when it starts.

`dagu start`, `dagu retry`, `dagu restart`, `dagu exec`, `dagu test` (except `--init`), the
embedded engine and a worker before it enrolls ([Spec 092](092-agent-workers.md#start)) check, also
when the run then goes to a coordinator or a queue. A failure stops the command with exit code 1,
and the error names the range, `sandbox.uid` and, for a worker, `worker.max_active_runs`. A command
that never runs steps in its own process, such as `dagu validate` or `dagu dry`, does not check.

`dagu sandbox check` runs the checks and prints the range and the result. It exits with code 1 when
a check fails or is incomplete, and with code 0 on a host without a sandbox. `dagu worker --check`
runs the checks of a worker.

## Isolation

In short:

- A sandboxed agent step runs alone in its run, as the restricted user.
- The restricted user owns the work directory during the step. `.git` stays read-only to it.
- When the step ends, Dagu kills every process of the restricted user and checks the work
  directory.
- When Dagu cannot clean up, the run stops.

The life of a sandboxed agent step:

1. **Wait.** The step waits until no other step of its run runs, and until its restricted user is
   free. Every other step of the run, with its preconditions and repeat conditions, waits for it.
   A waiting step is `running`, and its log says what it waits for.
2. **Place.** The working directory must be in the work directory, and reachable.
3. **Handoff.** Dagu makes the marker file `<work directory>.sandbox-handoff`, and gives the work
   directory to the restricted user, except `.git` and git folders.
4. **Run.** The CLI runs as the restricted user, with a new `HOME` and `TMPDIR` of mode `0700`, no
   supplementary group, no capability, no controlling terminal, and no descriptor but 0, 1 and 2.
5. **Kill.** When the step ends, or the CLI exits and leaves processes behind, Dagu kills every
   process of the restricted user and waits until none is left.
6. **Check.** Dagu removes the `HOME`, checks the work directory, gives it back to the Dagu user,
   removes the marker file, and reads the outputs of the step.

A failed action fails the step, and the error names the action and the path.

### Reaching the work directory

The work directory lies directly in the private folder of the run, a folder of the Dagu user for
that run and its child runs. The `HOME` of the step lies in a folder of the step, in the temp
folder of the Dagu user. During the step, only the Dagu user and the restricted user can pass these
two folders; between steps, only the Dagu user. A file outside them follows its Unix permissions.

Before the step, Dagu checks that the private folder belongs to the Dagu user and has no POSIX ACL,
and that no user but root and the Dagu user can rename or replace either folder: each folder above
belongs to root or to the Dagu user and no other user can write it, or it is sticky as `/tmp` is.
Dagu makes the folders below `paths.dag_run_work_dir` with the mode `0750`, and lets the restricted
user pass them with the ACL entry `user:<uid>:--x` until the step ends. A file system without POSIX
ACLs, or another folder that the restricted user cannot pass, fails the step.

### The handoff

A git folder is a folder that git uses as repository storage: the folder that a `.git` file or
link names, the folder that its `commondir` names, and any folder with `HEAD`, `objects` and `refs`.

```text
$DAG_RUN_WORK_DIR/           Dagu user, mode 1777   (on the way to .git)
|-- fix_1.log                restricted user
`-- repo/                    Dagu user, mode 1777   (on the way to .git)
    |-- .git/                Dagu user: readable, not writable
    `-- src/                 restricted user
```

The restricted user becomes the owner of every entry of the work directory, except:

- `.git` entries and git folders keep the Dagu user. A git folder outside the work directory fails
  the step.
- The folders on the way to them keep the Dagu user, with the mode `1777`. The restricted user can
  add and remove its own entries there, and cannot move an entry of another owner.
- Unix sockets keep their owner and mode.
- A file with more than one link keeps its owner when the restricted user cannot write it. Any
  other entry with more than one link, and any device node, fails the step.

The restricted user can read and cannot change the MCP config of a `claude` attempt, which holds
the secret of the tool bridge, the skills folder of the step ([Spec 091](091-agent-node.md)), and a
copy of the webhook payload that `WEBHOOK_PAYLOAD_FILE` names. It can write the file of
`DAGU_OUTPUT_FILE`.

While the marker file exists, every step of a run with an agent step fails and stops the run, in
any process. So a crash during a sandboxed agent step leaves no work directory that a later step
uses. The operator removes the work directory and the marker file.

### The check at the end

Dagu fails the step and removes each of these entries of the restricted user:

- a new `.git` entry, a new entry in a git folder, or a new folder that git opens as a repository
- a link that leads outside the work directory or into a git folder, by its text or through other
  links. A target that does not exist counts as a folder.
- an entry other than a folder with more than one link

A link that the handoff gave and that keeps its path and target stays, such as a link of a Python
virtual environment to the interpreter of the host. A file of the restricted user loses its
set-user-ID and set-group-ID bits and its POSIX ACLs.

These failures stop the run:

| What fails | Result |
| --- | --- |
| A process of the restricted user is alive 30 seconds after `SIGKILL`. | Every later step of a run with a sandboxed agent step fails in the same process. |
| An entry of `.git` or of a git folder changed or is gone. | As above. |
| Dagu cannot take the private folder back from the restricted user. | As above. The folder keeps the group of the restricted user until the operator removes it. |
| Dagu cannot read or clean the work directory, or finds a tree more than 256 folders deep. | The marker file stays, and stops every run on that work directory. |

## Protections for later steps

In short:

- The agent cannot write `.git`, so it cannot plant a git hook.
- A later step gets a private `HOME` when the restricted user could have written the `HOME` of the
  Dagu user.
- Git opens a bare repository only when the command names it.
- A file that Dagu opens for a step in the work directory cannot be reached through a link.

These apply to the other steps of a run with an agent step, and to the steps of a child run that
an agent step started, such as a DAG tool of its tool bridge. The private `HOME` applies only when
the agent step is sandboxed.

**Private `HOME`.** When the restricted user could write or replace the `HOME` of the Dagu user or
an `XDG_` folder, through any folder, link or access ACL on the way, or because it lies in the work
directory, each later step gets a new private `HOME` of the Dagu user with the mode `0700`, and
`XDG_` variables below it. The step then does not see the CLI's own sign-in ([Spec
093](093-model-connections.md#policy)). Its log names the folder and the fix: keep `HOME` and its
`XDG_` folders where only the Dagu user can write.

**Bare repositories.** Every process of the run gets the git setting `safe.bareRepository=explicit`,
appended to `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_<n>` and `GIT_CONFIG_VALUE_<n>`, and to
`GIT_CONFIG_PARAMETERS` when it is set.

**Step files.** A file that Dagu opens for a step in the work directory, such as a redirect of
stdout, cannot pass a link.

## Pool of restricted users (planned)

Not implemented. On main a process has one restricted user, so its sandboxed agent steps run one
at a time. With the pool, sandboxed agent steps of different runs run at the same time.

In short:

- `sandbox.size` sets how many restricted users a host has. The default is 128.
- A sandboxed agent step takes a free user when it starts and gives it back when it ends.
- A run holds no user between its sandboxed agent steps.
- When Dagu cannot clean up after a step, the run fails, and that user stays out of use until the
  process restarts.

### Configuration

```yaml
sandbox:
  mode: user
  uid: 61000   # the first user ID; 61000 by default
  size: 128    # the number of user IDs; 128 by default
```

| Key | Type | Rule |
| --- | --- | --- |
| `sandbox.size` | integer | Optional. From 1 to 1024, 128 by default. Read from the configuration file only. |

The restricted users are the IDs from `sandbox.uid` to `sandbox.uid + sandbox.size - 1`: 61000 to
61127 by default. Every process uses this range, a worker too, whatever its
`worker.max_active_runs`. The group ID of each restricted user is its user ID.

A value of `sandbox.size` out of range or of the wrong type, or `sandbox.size` without a mode, stops
Dagu at start, as for `sandbox.uid`. An error about the range names the range, `sandbox.uid` and
`sandbox.size`.

### A user during one step

1. **Take.** The step takes a free user of the range. A user is free when no sandboxed agent step
   of any Dagu process on the host holds it.
2. **Check.** The process can switch to the user, and the ID is neither an account nor a group of
   the host. A user that fails this check is skipped.
3. **Clear.** Dagu stops every process that still runs as the user.
4. **Run.** The step runs as the user, with [Isolation](#isolation). It keeps the user while a tool
   call of its agent runs a child DAG ([Spec 091](091-agent-node.md)).
5. **Clean up.** Dagu stops the processes of the user, removes the private `HOME` and `TMPDIR` of
   the step, takes the work directory back, and removes the user's access to the folder of the run.
6. **Give back.** The user is free again.

When no user is free, the step waits for one. The timeout of the step and the timeout of the DAG
bound the wait. When no user can ever become free, because every user failed the check or is out
of use, the step fails at once, and the error names those IDs, `sandbox.uid` and `sandbox.size`.

### What a run can rely on

- Two sandboxed agent steps of one run may run as different users.
- Files pass from one sandboxed agent step to a later one through the work directory only. What a
  step leaves elsewhere, such as a file in `/tmp`, may not be readable by a later step.
- A run holds no user while it waits for a file, a URL, a child run or a person. So a waiting run
  never keeps another run from starting.

### When cleanup fails

| What fails | Result |
| --- | --- |
| Dagu cannot stop the processes of the user, before the step or at its end. | The run fails. The user is out of use. |
| Dagu cannot take the work directory back, or cannot undo a step that failed to start. | The run fails. The user is out of use. The work directory keeps its marker file ([The handoff](#the-handoff)), and no later sandboxed agent step gets access to the folder of that run. |

A user that is out of use is not given to any step until the process that marked it exits. Other
Dagu processes on the host see it as held. Dagu keeps no record of it across a restart. The other
failures of [The check at the end](#the-check-at-the-end) also take only that user out of use,
instead of every later step of the process.

### Which steps still take turns

Sandboxed agent steps that share the private folder of a run take turns, in one process or in
several. A run and its child runs in the same process share one folder. Steps of different runs,
and steps of child runs that have a folder of their own, run at the same time, up to
`sandbox.size`.

### Folders above the work directory

Several restricted users must reach their work directories at the same time. So the folders above
the private folder of each run let every user pass through them by name, without listing them.
This replaces the entry `user:<uid>:--x` of [Reaching the work
directory](#reaching-the-work-directory). The private folder of the run stays the barrier: only the
Dagu user and the user of the running step can pass it.

- Dagu sets this on the folders it creates for work directories.
- A work root that the operator sets with `paths.dag_run_work_dir` MUST hold only Dagu's work
  directories. Dagu sets the same access on it.

### The lock directory and the other checks

- The pool needs `/run/dagu`. A process that cannot use it fails the [checks of the
  range](#checks-of-the-range). The fallback to a folder in the data directory does not apply: a
  user that one process holds is held only for the processes that use the same lock directory.
- The duties of the operator in [Prerequisites](#prerequisites) apply to the whole range: the range
  is reserved, and processes that can reach each other share `/run/dagu` and the mapping of user
  IDs.
- The private `HOME` check of [Protections for later steps](#protections-for-later-steps) covers
  every user of the range, since any of them may run a sandboxed agent step of the run.
- A command that can run steps checks the whole range, and tries the switch on one free user. When
  every user is held, the check is incomplete, as on main.

### What the pool does not do

- **No record across a restart.** After a crash of the process or of the host, nothing remembers
  that a user was left unclean. The clearing of step 3 stops its processes; files that it left in
  shared temp folders stay.
- **No cleanup of shared temp folders.** A restricted user can leave files in `/tmp`, `/var/tmp`
  and `/dev/shm`. A later step that gets the same user can read them.
- **No recovery across containers.** Dagu processes in different containers that share user IDs of
  the host rely on the operator's duties above.

## Limits

- The restricted user shares the kernel with Dagu. A kernel flaw can break the isolation.
- A step of another run can run at the same time as a sandboxed agent step. The restricted user can
  read the arguments of other processes when `/proc` lets it see them. Keep secrets out of process
  arguments.
- What a restricted user leaves in `/tmp`, `/var/tmp` or `/dev/shm` stays, for a later step that
  runs as the same user.
- A sandboxed agent step in a child run that a tool call of a sandboxed agent step started, such as
  a DAG tool whose DAG has its own `agent.run` with `sandbox: true`, fails before it starts. The
  parent holds the restricted user until it ends. The error names both steps.
- Step scope follows names, not values. A step that reads the environment of the Dagu process can
  see a secret with provider `env`. Dagu does not check a dotenv file, or a value computed at run
  time.

## Conformance

Black-box tests go in the folder of Spec 103 under `conformance/`. They cover an agent step with
and without the sandbox, `with.sandbox: true` on a host without a sandbox, the errors of the block
`sandbox`, the checks of the range, `dagu sandbox check`, and the errors of `dagu validate` for the
keys `secrets` and `with.sandbox`. A test that switches to the restricted user needs Linux, user ID
0 and the no-new-privileges flag, and skips on other hosts.
