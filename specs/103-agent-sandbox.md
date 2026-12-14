# Spec 103: Agent Sandbox and Step Secrets

## Status

Partially implemented.

Main has [Step secrets](#step-secrets), [The sandbox of an agent step](#the-sandbox-of-an-agent-step),
[Isolation](#isolation) and the [Pool of restricted users](#pool-of-restricted-users), on Linux. For
a step of a child DAG that runs in the process of its parent, the coordinator checks that the attempt
has no final status, but not the status of the step. On a worker, an agent step runs with the sandbox
of that worker. A run whose agent step sets `with.sandbox: true` goes only to a worker that has a
sandbox, which must also run `agent.run` ([Spec 092](092-agent-workers.md#agentrun-on-a-worker)).

## Overview

In short:

- An agent step with the sandbox runs its agent CLI as a separate Unix user, the restricted user.
- The restricted user cannot read Dagu's secrets, certificate or configuration, or change `.git`.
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
- An agent step, in any DAG, a `foreach` step and a step in its body get no secret.
- The DAG-level values that reach every step get no secret with step scope or with an agent step.
- On a worker, the value of a registry secret arrives only when a step that lists it starts.

### The key

A secret that a step gets is a variable of its process and a value for `${NAME}` in its fields.
Dagu masks the values of all secrets of the run in every log and record, as in Spec 069.

`dagu validate` rejects these cases. The error names the step or the field, and the secret:

- a name that the DAG does not declare, or that appears twice in one list
- `secrets` on an agent step, on a `foreach` step, or on a step in its body
  (`<step>.foreach.steps[<i>].secrets`)
- `secrets` in `defaults`. The error tells the author to set the key on each step.
- a reference `${NAME}` to a secret, or to the process variable that a secret with provider `env`
  reads, in a field that does not get the secret: a field of an agent step in any DAG, and the
  fields of [Step scope](#step-scope)

### Step scope

With step scope, these fields get no secret, because their value reaches more than one step, or
no step:

- the `env`, `foreach.items` and `foreach.key` of a `foreach` step
- the DAG-level `env`, `dotenv`, `params`, `shell`, `shell_args`, `working_dir`, `container`,
  `ssh.shell` and `preconditions`
- in a DAG of `type: agent`, `llm` and the `description` of a task, which the agent reads. Each
  action gets the secrets that its list names ([Spec 032](032-agent-dag.md#secrets)).

A DAG with an agent step and no step scope applies the same rule to the DAG-level fields except
`preconditions`, because their value reaches the agent step too. A DAG precondition runs in no
step, so there it may name a secret.

These fields get every secret, because only Dagu reads them: the SSH login (`ssh` except `shell`),
`smtp`, `mail_accounts`, `error_mail`, `info_mail`, `wait_mail`, `registry_auths`, `s3`, `otel`,
and the model key of a DAG of `type: agent`. A DAG-level default that becomes part of a step, such
as `defaults` or a definition in `harnesses`, is a field of that step.

### Resolution

Dagu resolves the provider secrets, and the registry secrets of a process without a coordinator,
when the run starts, as in Spec 069. On a worker, a registry secret (a secret with `ref`) has two
phases:

1. **Check.** When the run starts, the worker asks the coordinator to check each registry secret.
   A secret that fails stops the run before the first step. A secret of a field that only Dagu
   reads gets its value here.
2. **Fetch.** When a step that lists the secret starts, the worker asks the coordinator for its
   value, for that step.

The coordinator gives the value only when the lease of the attempt is valid, the `secrets` list of
the step names the secret, and neither the attempt nor the step has a final status; an action of a
DAG of `type: agent` has none while its attempt runs. Otherwise the step fails with
`PermissionDenied`, naming the step and the secret. When a step ends, the worker removes its
secrets from the variables of every later process.

### Values at the agent step

An agent step also gets no value of a secret of the run, however the value reached the step, such
as in the `output:` variable of an earlier step or in a param. A child run gets the secret values
of its parent run, masks them, and applies this rule with them. A run that `dag.enqueue` admits
records in its status where its params and parallel item hold a secret value of its parent run,
and no copy of the value, so each of its attempts does the same. The status that a running run
serves to other processes masks its params and parallel item. A value matches in each spelling
that masking knows.

- Each variable of the agent step whose value holds a secret value does not reach the CLI. The
  step log names the variable, never the value.
- The step fails before the CLI starts when a variable that the CLI needs holds a secret value:
  `HOME`, `TMPDIR`, `PATH`, `DAGU_OUTPUT_FILE`, or one that Dagu sets for the CLI, as the sandbox
  sets them.
- The step fails before the CLI starts when its `prompt`, `system`, model, shell patterns,
  `output_schema`, working directory, or the name, description or input schema of a tool of its
  tool bridge holds a secret value. The error names the field.

Matching has no length floor. A short or common secret value, such as `1`, also drops an unrelated
variable or fails a field with ordinary text.

## The sandbox of an agent step

In short:

- `with.sandbox: true` runs the agent CLI as the restricted user, with [Isolation](#isolation).
- `with.sandbox: false`, or no key, runs the agent CLI as the Dagu user. The YAML alone decides.
- `with.sandbox: true` on a host without a sandbox fails the step before the CLI starts.
- Only an agent step can use the sandbox.

### Default and errors

| `with.sandbox` | Host with a [sandbox](#host-configuration) | Host without a sandbox |
| --- | --- | --- |
| `true` | Sandboxed. | The step fails before the CLI starts. |
| `false`, or not set | Runs as the Dagu user. | Runs as the Dagu user. |

The value is a literal `true` or `false`. `dagu validate` rejects any other value, a reference
included, because Dagu places the run on a worker when it loads the DAG ([Spec
092](092-agent-workers.md#routing)).

The error of `with.sandbox: true` on a host without a sandbox names the step and the configuration
file that the process read, or the path where it looked for one:

```text
agent step "fix": with.sandbox: true needs a sandbox on this host: set "sandbox: {mode: user}" in "/home/dagu/.config/dagu/config.yaml" on Linux, or set with.sandbox: false
```

### What an agent step gets

| | `sandbox: true` | `sandbox: false` |
| --- | --- | --- |
| Runs as | The restricted user. | The Dagu user. |
| `HOME` and `TMPDIR` | A new private folder of the step. | Those of the Dagu user, except the `HOME` of `codex`, which is the config folder of its attempt ([Spec 091](091-agent-node.md#command-of-codex)). Temporary folders of the step lie in the temp folder of the host. |
| Files of the CLI | Its config, MCP and skills files lie in private or read-only folders. `claude` works in the working directory of the step, which [Isolation](#isolation) requires to lie in the work directory; `codex` works in a new folder in the work directory ([Spec 091](091-agent-node.md#command-of-codex)). | As Spec 091 states. |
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
with that step's secrets. A step that runs in a container, over SSH or through another executor is
the same: a DAG with an agent step gives it no other rule. Dagu does not prevent it. Put checks that run the agent's output inside
the agent step, or in a separate run.

## Host configuration

In short:

- The block `sandbox` of the configuration file gives a host its sandbox. Without it, it has none.
- The restricted users are a range of user IDs that starts at `sandbox.uid`.
- The operator reserves the range and meets the prerequisites. Dagu checks what it can at start.

```yaml
sandbox:
  mode: user
  uid: 61000   # the first user ID; 61000 by default
```

| Key | Type | Rule |
| --- | --- | --- |
| `sandbox.mode` | `user` | Required in the block. |
| `sandbox.uid` | integer | Optional, 61000 by default. The range lies from 1 to 4294967294 and holds no user ID or group ID of the process. |
| `sandbox.size` | integer | Optional, 128 by default. From 1 to 1024. See [Pool of restricted users](#pool-of-restricted-users). |

Dagu reads the block from the configuration file only, and `dagu config` prints it. Every command
that loads the configuration stops at start, with exit code 1, on a value of the wrong type or out
of range, on `sandbox.uid` or `sandbox.size` without `sandbox.mode`, on an unknown key such as
`sandbox.gid`, and when the variable `DAGU_SANDBOX` exists. That error never shows the value:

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

- **The range is reserved.** No account or group of the host, from any source, has an ID of it.
- **Processes that can reach each other share one lock directory.** Dagu processes that see each
  other's processes, or share a temp folder or a volume of work directories, share the lock
  directory and the mapping of user IDs, or use disjoint ranges. Otherwise one could kill the agent
  of another, or reach its work directory.

### The restricted user

Each sandboxed agent step runs as a restricted user of the range, which it takes from the
[pool](#pool-of-restricted-users). The group ID of a restricted user is its user ID, and it needs no
entry in `/etc/passwd`. Before a step takes a user, Dagu checks that no account of `/etc/passwd` and
no group of `/etc/group` has the ID.

### Checks of the range

On a host with a sandbox, `dagu start`, `dagu retry`, `dagu restart`, `dagu exec`, `dagu test`
(except `--init`), the embedded engine and a worker ([Spec 092](092-agent-workers.md#start)) check
at their entry, before they load a workflow or change a run, that the range holds no ID of the
process, that the process meets the [prerequisites](#prerequisites), that it can use the lock
directory `/run/dagu` and each ID, and that it can switch to a free ID. A failure stops the command
with exit code 1, and the error names the range, `sandbox.uid` and `sandbox.size`. While sandboxed
agent steps hold every ID, the switch is not tried: the check is incomplete, and the run starts.

`dagu sandbox check` and `dagu worker --check` print the range and the result, and exit with code 1
when a check fails or is incomplete, and with code 0 on a host without a sandbox.

## Isolation

In short:

- A sandboxed agent step runs alone in its run, as the restricted user.
- The restricted user owns the work directory during the step. `.git` stays read-only to it.
- When Dagu cannot clean up after the step, the run stops as Aborted.

The life of a sandboxed agent step:

1. **Wait.** The step waits until no other step of its run runs, and until a restricted user is
   free ([Pool of restricted users](#pool-of-restricted-users)). Every other step of the run, with
   its preconditions and repeat conditions, waits for it. A waiting step is `running`, and its log
   says what it waits for.
2. **Place.** The working directory must be in the work directory. The work directory lies directly
   in the private folder of the run, a folder of the Dagu user for that run and its child runs; the
   `HOME` of the step lies in a folder of the step in the temp folder of the Dagu user. During the
   step, only the Dagu user and the restricted user can pass these two folders. Dagu checks that the
   private folder has no POSIX ACL, and that each folder above either one belongs to root or to the
   Dagu user and no other user can write it, or is sticky as `/tmp` is. The restricted user passes
   the folders above the private folder as [Folders above the work
   directory](#folders-above-the-work-directory) states. Another folder that the restricted user
   cannot pass fails the step.
3. **Handoff.** Dagu makes the marker file `<work directory>.sandbox-handoff`, and gives the work
   directory to the restricted user, except `.git` and git folders.
4. **Run.** The CLI runs as the restricted user, with a new `HOME` and `TMPDIR` of mode `0700`, no
   supplementary group, no capability, no controlling terminal, and no descriptor but 0, 1 and 2.
5. **Kill.** When the step ends, or the CLI exits and leaves processes behind, Dagu kills every
   process of the restricted user and waits until none is left.
6. **Check.** Dagu removes the `HOME`, checks the work directory, gives it back to the Dagu user,
   removes the marker file, and reads the outputs of the step.

A failed action fails the step, and the error names the action and the path.

### The handoff

A git folder is a folder that git uses as a repository: one that a `.git` file or link or a
`commondir` file names, or one with `HEAD`, `objects` and `refs`.

The restricted user becomes the owner of every entry of the work directory, except:

- `.git` entries and git folders keep the Dagu user. A git folder outside the work directory fails
  the step.
- The folders on the way to them keep the Dagu user, with the mode `1777`. The restricted user can
  add and remove its own entries there, and cannot move an entry of another owner.
- Unix sockets keep their owner and mode.
- A file with more than one link keeps its owner when the restricted user cannot write it. Any
  other entry with more than one link, and any device node, fails the step.

While the marker file exists, every step of a run with an agent step fails and stops the run, in
any process, so no later step uses a work directory that a crash left. The operator removes the
work directory and the marker file.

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
| A process of the restricted user is alive 30 seconds after `SIGKILL`. | The restricted user is out of use ([When cleanup fails](#when-cleanup-fails)). |
| An entry of `.git` or of a git folder changed or is gone. | As above. |
| Dagu cannot take the private folder back from the restricted user. | As above. The folder keeps the group of the restricted user until the operator removes it. |
| Dagu cannot read or clean the work directory, or finds a tree more than 256 folders deep. | As above. The marker file stays, and stops every run on that work directory. |

## Protections for later steps

In short:

- A later step gets a private `HOME` when the restricted user could have written the Dagu user's.
- Git opens a bare repository only when the command names it.
- A file that Dagu opens for a step in the work directory, such as a redirect of stdout, cannot be
  reached through a link.

These apply to the steps of a run that start after the CLI of an agent step of the run started,
in this attempt or an earlier one, and to the steps of a child run that an agent step started, such as a
DAG tool of its tool bridge. A skipped agent step changes no other step. The private `HOME` applies
only when the agent step is sandboxed.

**Private `HOME`.** When the restricted user could write or replace the Dagu user's `HOME` or an
`XDG_` folder, through any folder, link or ACL on the way or because it lies in the work directory,
each later step gets a new `HOME` of the Dagu user with the mode `0700`, and `XDG_` variables below
it. The step then does not see the CLI's own sign-in ([Spec 093](093-model-connections.md#policy)).
Its log names the folder and the fix: keep `HOME` where only the Dagu user can write.

**Bare repositories.** Every process of such a step, and every process of an agent step, gets the
git setting `safe.bareRepository=explicit`, appended to `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_<n>` and
`GIT_CONFIG_VALUE_<n>`, and to `GIT_CONFIG_PARAMETERS` when it is set. A variable that holds a secret
stays a secret when the setting is appended to it.

## Pool of restricted users

Sandboxed agent steps of different runs run at the same time, each as its own restricted user.

In short:

- `sandbox.size` sets how many restricted users a host has. The default is 128.
- A sandboxed agent step takes a free user when it starts and gives it back when it ends.
- A run holds no user between its sandboxed agent steps.
- When Dagu cannot clean up after a step, the step fails, the run stops as Aborted, and that user
  stays out of use until the process restarts.

### The range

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
| Dagu cannot stop the processes of the user, before the step or at its end, or cannot remove the private `HOME` and `TMPDIR` of the step. | The step fails and the run stops as Aborted. The user is out of use. |
| Dagu cannot take the work directory back, or cannot undo a step that failed to start. | The step fails and the run stops as Aborted. The user is out of use. The work directory keeps its marker file ([The handoff](#the-handoff)), and no later sandboxed agent step gets access to the folder of that run. |

A user that is out of use is not given to any step until the process that marked it exits. Other
Dagu processes on the host see it as held. Dagu keeps no record of it across a restart or a crash;
the step **Clear** stops what the user left running. The other failures of [The check at the
end](#the-check-at-the-end) also take only that user out of use.

### Which steps still take turns

Sandboxed agent steps that share the private folder of a run take turns, in one process or in
several. A run and its child runs in the same process share one folder. Steps of different runs,
and steps of child runs that have a folder of their own, run at the same time, up to
`sandbox.size`.

### Folders above the work directory

Several restricted users must reach their work directories at the same time. So the folders above
the private folder of each run let every user pass through them by name, without listing them.
This replaces the entry `user:<uid>:--x` of the step **Place** of [Isolation](#isolation). The
private folder of the run stays the barrier: only the Dagu user and the user of the running step
can pass it.

- Dagu sets this on the folders it creates for work directories, and not on a folder that it
  reaches through a link at the work root or below it.
- A work root that the operator sets with `paths.dag_run_work_dir` MUST hold only Dagu's work
  directories. Dagu sets the same access on it.
- Dagu does not change a folder that also holds other files, such as the folder of a project below
  `paths.dag_run_work_dir`, which holds the record of the project. A step fails on it until the
  operator lets every user pass it.

### The lock directory and the other checks

- The pool needs `/run/dagu`, with no fallback to the data directory: a user is held only for the
  processes that share the lock directory. A process that cannot use it fails the [checks of the
  range](#checks-of-the-range).
- The duties of [Prerequisites](#prerequisites) and the [checks of the range](#checks-of-the-range)
  cover the whole range. The switch is tried on one free user.
- The private `HOME` check of [Protections for later steps](#protections-for-later-steps) covers
  every user of the range.

## Limits

- The restricted user shares the kernel with Dagu. A kernel flaw can break the isolation.
- The restricted user can read the arguments of the processes of other steps and runs when `/proc`
  lets it see them. Keep secrets out of process arguments.
- What a restricted user leaves in `/tmp`, `/var/tmp` or `/dev/shm` stays, for a later step that
  runs as the same user.
- An agent step in the child run of a tool call of a sandboxed agent step fails before it starts,
  with or without `sandbox: true`, because the agent chose its input. The error names both steps.
- Step scope follows names, not values. A step can read a secret with provider `env` from the
  environment of the Dagu process. Dagu does not check a dotenv file or a computed value.

## Conformance

Black-box tests go in the folder of Spec 103 under `conformance/`. They cover an agent step with
and without the sandbox, `with.sandbox: true` on a host without a sandbox, the errors of the block
`sandbox`, the checks of the range, `dagu sandbox check`, and the errors of `dagu validate` for the
keys `secrets` and `with.sandbox`. A test that switches to the restricted user needs Linux, user ID
0 and the no-new-privileges flag, and skips on other hosts.
