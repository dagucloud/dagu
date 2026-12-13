# Spec 103: Untrusted Steps and Step Secrets

## Status

Partially implemented.

Dagu has the step key `secrets` and step scope, with the checks of `dagu validate` for the key, and
the two phases of [Resolution](#resolution) on a worker. A registry secret that a DAG-level field
that only Dagu reads refers to, such as the SSH login or `smtp`, resolves when the run starts, also
on a worker, and so does the model key of a DAG of `type: agent`. For a step of a child DAG that
runs in the process of its parent, the coordinator checks that the attempt has no final status, but
not the status of the step.

Dagu has the step key `untrusted`, the configuration block `sandbox`, and the runtime path of an
untrusted step: its isolation as the restricted user on Linux and the handoff of the work directory
to that user. On another system, an untrusted step runs only with `sandbox.mode: off`. On main,
the block `sandbox` has the keys and the range of [The restricted user](#the-restricted-user), and a
command that can run steps in its own process checks its range at its entry, as [Checks of the
range](#checks-of-the-range) states. The process uses the first ID of the range as its one restricted
user for its isolated steps and runs those steps one at a time. Before each isolated step, it
checks that the ID of that user is neither a user account nor a group of the host. During an
isolated step, only the worker user and that restricted user can pass the private folder of the
run, which holds its work directory, and the folder of the step, which holds the private files of
the step ([rule 3](#isolation)). With `sandbox.mode: off`, untrusted steps run without this gate. A pool of restricted users
is planned: see [Pool of restricted users](#pool-of-restricted-users-planned).

Dagu applies the [default of the key](#default-of-the-key) in a DAG with an agent node, in
`dagu validate` and in a run. Dagu runs an `agent.run` step of the providers `claude` and `codex` ([Spec
091](091-agent-node.md#status)), so such a run has steps that are untrusted by default. A child run
of a tool call of its tool bridge is trusted and runs in a work directory of its own, and its trusted
steps get the protections of [Protections for later trusted steps](#protections-for-later-trusted-steps).
Until Dagu decides whether a step that runs its process in a container or on another host is
trusted, `dagu validate` rejects such a step in a DAG with an agent node: a step with `container` or
`nodes`, a step that the DAG `container` or the DAG `ssh` runs, a step with `docker.run`,
`container.run`, `kubernetes.run` or `ssh.run`, and a `harness.run` step whose harness connects
to a remote agent. For now, `dagu validate` also rejects `untrusted: true` on a step of a
DAG of `type: agent`, naming the step.

## Scope

This spec defines:

- the step key `secrets`, step scope, and how a worker resolves a registry secret for one step
- the step key `untrusted` and its default
- the rules for an untrusted step, and its isolation as the restricted user
- the configuration block `sandbox`
- the protections that keep an untrusted step from reaching a later trusted step through `HOME`,
  `XDG_` folders or git

This spec does not define:

- the references that a step may make to agent output. See [Spec 104](104-agent-output.md).
- the `secrets:` block of a DAG and the secret providers. See
  [Spec 069](069-secrets-providers.md).
- the routing of a run with an untrusted step to a worker, and the checks of a worker at start.
  See [Spec 092](092-agent-workers.md).
- the action `agent.run`. See Spec 091.

## Goal

A run can mix code that the author trusts with code that an agent controls. In such a run, each
step gets only the secrets that it names. A step that runs agent-controlled code runs as a separate
Unix user, alone in its run. It cannot read the secrets, the client certificate or the configuration
of the worker, and it cannot change `.git`.

```text
                     worker process: the worker user
                     holds the secrets, the client certificate, the configuration
                                        |
              +-------------------------+--------------------------+
              |                                                    |
        trusted step                                        untrusted step
        - runs as the worker user                           - runs as the restricted user
        - gets the secrets it lists                         - gets no secret
        - keeps its DAGU_ variables                         - gets no DAGU_ variable except
                                                              DAGU_OUTPUT_FILE
        - runs next to other steps                          - runs alone in its run, as the
                                                              restricted user of the step
```

## Terms

**Step that runs a process.** A step with `run`, `command` or `script`, or with the action
`harness.run`.

**Untrusted step.** A step that runs code that an agent wrote or controls. Dagu decides which steps
are untrusted by the key `untrusted` and its [default](#default-of-the-key).

**Trusted step.** Any other step of the run.

**DAG with an agent node.** A DAG that has an `agent.run` step, an agent node of Spec 091. Dagu
counts the steps of the DAG, the handler steps and the steps in the body of each `foreach` step. A
step of a sub-DAG does not count for the parent. A DAG of `type: agent` (Spec 032) is another
feature.

**Restricted user.** The Unix user and group that run an untrusted step, with
`sandbox.mode: user`. See [The restricted user](#the-restricted-user).

**Worker user.** The user of the Dagu process that runs the step.

**Work directory.** The directory that `DAG_RUN_WORK_DIR` names.

**Registry secret.** A secret of the `secrets:` block with `ref`. A provider secret has `provider`
and `key`. See Spec 069.

**Step scope.** A DAG has step scope when it has an untrusted step or a step with the key
`secrets`. See [Step scope](#step-scope).

**Git folder.** A folder that git uses as repository storage:

- the folder that a `.git` file or a `.git` link names (`gitdir:`)
- the folder that the file `commondir` of that folder names
- a folder that git opens as a repository, with `HEAD`, `objects` and `refs`, also when `objects`
  or `refs` is a link, and also when it is the work directory

## Step secrets

### The key

A step can have the key `secrets`: a list of names from the `secrets:` block of the DAG.

```yaml
secrets:
  - name: GIT_TOKEN
    ref: git-token
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: git push origin HEAD
```

`dagu validate` rejects these cases:

- a name that the DAG does not declare. The error names the step and the name.
- a name that appears twice in one list
- `secrets` on an untrusted step, including a step with `untrusted: true`. The error names the
  step.
- `secrets` on a step that runs a process and has no key `untrusted`, in a DAG with an agent node.
  The step is untrusted by default, and the author must write `untrusted: false`. See [Default of
  the key](#default-of-the-key).
- `secrets` in `defaults`. The error names the path `defaults.secrets` and tells the author to set
  the key on each step.
- `secrets` on a step in the body of a `foreach` step. The error has the path
  `<step>.foreach.steps[<i>].secrets`.
- `secrets` on a `foreach` step. The error names the step.
- in a DAG with step scope, a reference `${NAME}` to a secret, or to the process variable that a
  secret with provider `env` reads, in a field of a step that does not list the secret. The error
  names the step, the field and the secret.
- in a DAG with step scope, such a reference in `env`, `foreach.items` or `foreach.key` of a
  `foreach` step. The error names the step, the field and the secret.
- in a DAG with step scope, a reference `${NAME}` to a secret, or to the process variable that a
  secret with provider `env` reads, in a DAG-level field that reaches every step. See [Step
  scope](#step-scope). The error names the field and the secret.
- in a DAG of `type: agent` with step scope, such a reference in `llm` or in the `description` of a
  task. See [Spec 032](032-agent-dag.md#secrets). The error names the field and the secret.

### Step scope

| DAG | A step gets |
| --- | --- |
| Without step scope: no untrusted step and no step with `secrets` | Every secret of the DAG, as in Spec 069. |
| With step scope | Only the secrets that its list names. A step with no list gets no secret. |

A DAG with an agent node always has step scope, because its agent node is untrusted.

A secret that a step gets is a variable of the step process and a value for `${NAME}` in the fields
of the step. A secret that the step does not get is absent from both. In a DAG with step scope, a
`foreach` step gets no secret, so what it hands to the steps of its body, its `env`, its items and
its key, is resolved without secrets. Dagu masks the values of all secrets of the run in every log
and every record, as in Spec 069.

A DAG-level field reaches every step, unless only Dagu reads it and never hands its value to a
process. In a DAG with step scope, a reference in such a field to a secret, or to the process
variable that a secret with provider `env` reads, is a validation error, and the field gives no
step a secret through such a reference. These DAG-level fields reach every step:

- `env`, `dotenv`, `params` with their defaults and evals, `shell`, `shell_args` and `working_dir`
- `container`, the container in which steps run
- `ssh.shell`, the remote shell that runs the command of each step
- `preconditions`, which gate every step and run outside any step, so they get no secret

Only Dagu reads these DAG-level fields, and they resolve with every secret of the DAG, as in Spec
069, also in a DAG with step scope:

- the SSH login: `ssh` except `shell`
- `smtp`, `mail_accounts`, `error_mail`, `info_mail` and `wait_mail`, also when a mail step signs
  in with them
- `registry_auths`, `s3` and `otel`

In a DAG of `type: agent`, the agent that picks the actions gets no secret in a DAG with step
scope. Only the code of Dagu that calls the model reads the model key, so a secret that holds it
resolves when the run starts, as a secret that the fields above refer to. Each action gets the
secrets that its list names. See [Spec 032](032-agent-dag.md#secrets).

A DAG-level default that becomes part of a step, such as `defaults`, the `redis`, `harness` and
`kubernetes` defaults of a step of that type, or the definition in `harnesses` that a harness step
uses, is a field of that step.

Step scope follows the name of a secret and where a value comes from. These stay outside it:

- A secret with provider `env` is a variable of the Dagu process. Step scope does not hide it from a
  step that reads the environment of that process by other means.
- Dagu does not check a dotenv file for secret values.
- Dagu does not check a value computed at run time, such as a command substitution or an eval that
  reads a file.

### Resolution

Dagu resolves the provider secrets when the run starts, as in Spec 069. A secret that fails stops
the run before the first step.

On a worker, a registry secret has two phases:

1. When the run starts, the worker asks the coordinator to check each registry secret, with no
   value. A secret that fails stops the run before the first step.
2. When a step that lists the secret starts, the worker asks the coordinator for the value. The
   request names the step.

```text
  worker                                       coordinator
    |                                               |
    |  run starts: check each registry secret       |
    |---------------------------------------------->|  returns no value
    |<------------------------------- ok or fail ---|  fail: the run stops before the first step
    |                                               |
    |  step "push" starts:                          |
    |  value of GIT_TOKEN for step "push"           |
    |---------------------------------------------->|  checks the three conditions below
    |<------------------------------------ value ---|  or PermissionDenied: the step fails
    |                                               |
    |  step "push" ends: GIT_TOKEN leaves the variables of every later process.
    |  The value stays in memory until the run ends, only for masking.
```

When a step ends, the worker removes its secrets from the variables of every later process. The
worker keeps the values in memory until the run ends, only to mask them.

The coordinator gives the value only when all these conditions are true:

- the lease of the attempt is valid, as for any secret
- the step is a step of the DAG of the attempt, and its `secrets` list names the secret
- the attempt has no final status, and the step has no final status in the reports of the worker.
  The agent of a DAG of `type: agent` can run an action, a step of `steps`, again, so an action
  has no final status while its attempt runs. A handler of such a DAG runs once, so its status
  counts

Otherwise the request fails with `PermissionDenied`, and the step fails. The error names the step
and the secret, and holds no value.

A process with no coordinator resolves a registry secret when the run starts.

## Untrusted steps

### The key

`untrusted: true` marks a step as untrusted, and `untrusted: false` marks it as trusted. The key is
valid only on a step that runs a process on the Dagu host.

An `agent.run` step with a CLI provider is always untrusted. The key `untrusted` is redundant on
it, and `untrusted: false` on it is a validation error.

`dagu validate` also rejects `untrusted`:

- on a step with another action
- on a step whose process runs in a container or on another host: a step with `container` or
  `nodes`, a step that the DAG `container` or the DAG `ssh` runs, and a `harness.run` step whose
  harness connects to a remote agent
- in `defaults`. The error names the path `defaults.untrusted` and tells the author to set the key
  on each step.
- on a step in the body of a `foreach` step. The error has the path
  `<step>.foreach.steps[<i>].untrusted`.

### Default of the key

```text
  agent.run step with a CLI provider? -- yes --> untrusted
    | no
    v
  step that runs a process? ----------- no ---> not untrusted; the key is invalid on it
    | yes
    v
  step sets untrusted? ---------------- yes --> the value of the key
    | no
    v
  DAG with an agent node? ------------- yes --> untrusted
    | no
    v
  trusted
```

In a DAG with an agent node, the agent can change the repository files, and a step that runs a
process runs them. With this default, a step that the author forgot to mark runs as the restricted
user and gets no secret, instead of running agent code with the secrets and the rights of the
worker. A DAG that has no agent node does not change: a step is untrusted only with
`untrusted: true`.

The author makes a step trusted with `untrusted: false`. The step then runs as the worker user and
keeps its `DAGU_` variables. Spec 092 gives the open trusted-step policy for a worker with
`sandbox.mode: user`.

The key `secrets` does not change the default:

| Agent node in the DAG | `untrusted` | `secrets` | Result |
| --- | --- | --- | --- |
| Yes | absent | absent | Untrusted. Runs as the restricted user. |
| Yes | absent | listed | Validation error, shown below. |
| Yes | `false` | listed or absent | Trusted. Gets the listed secrets. |
| Yes or no | `true` | listed | Validation error: an untrusted step cannot have secrets. |
| Yes or no | `true` | absent | Untrusted. |
| No | absent or `false` | listed or absent | Trusted. Gets the secrets that [step scope](#step-scope) gives it. |

Dagu gives this error on the path `secrets` of the step:

```text
step lists secrets but is untrusted by default in a DAG that has an agent.run step; add untrusted: false to run it as the process user, or remove the secrets
```

The author fixes it in one of two ways: add `untrusted: false`, and the step runs as the worker
user with its secrets; or remove `secrets`, and the step runs as the restricted user.

A trusted step of a DAG with an agent node checks or publishes, such as the check of the changed
files or the push. It does not run a file of the repository. See [Spec 104](104-agent-output.md).

The default does not apply to a step with another action, such as `git.checkout`, `http.request` or
`chat.completion`. These steps run no process of the work directory. A step that runs a process in
the body of a `foreach` step cannot have the key, so in a DAG with an agent node it is untrusted by
default.

With isolation, an untrusted step runs alone in its own run, and between its untrusted steps the
trusted steps of the run can run at the same time as each other. With `sandbox.mode: off`, the
ordinary scheduling of the DAG applies.

Dagu computes the effective value once, when it loads the DAG. The runtime, the validation of
output references and the editor read this value. The editor shows it in the Security section of
the step.

### Rules in every process

These rules apply to every untrusted step, in every process:

- The step gets no secret.
- The step process gets no variable whose name starts with `DAGU_`, except `DAGU_OUTPUT_FILE`.

The preconditions, the command substitutions (`$(...)`) that Dagu evaluates in its own fields, the
capture of `output` and the handlers of the step are trusted. Dagu runs them as the worker user, so
the author does not run a file of the work directory in them. The shell of the step evaluates a
substitution in `run` under the identity of the step.

### Isolation

A process whose configuration sets `sandbox.mode: user` runs every untrusted step with isolation.
A process without `sandbox.mode` fails every untrusted step. See [Without
isolation](#without-isolation).

The life of an untrusted step with isolation:

```text
  wait until no other untrusted step runs as the same restricted user
  wait until no other step of the run runs
        |
  check that the working directory is inside the work directory
        |
  give the work directory to the restricted user
  (except .git, git folders, and the folders on the way to them)
        |
  make a private HOME and TMPDIR (mode 0700)
        |
  run the process as the restricted user
  (no supplementary group, no capability, new session)
        |
  the step ends: success, failure, timeout or stop
        |
  SIGKILL every process of the restricted user; wait until none is left
        |
  check the work directory; remove what is not allowed
        |
  give the work directory back to the worker user; restore git folder modes
        |
  read the outputs of the step
```

The rules, in order:

1. **One at a time.** Untrusted steps that run as the same restricted user run one at a time. On
   main, a process has one restricted user, so it runs one isolated step at a time; the [pool of
   restricted users](#pool-of-restricted-users-planned) changes this. A step that waits for the
   end of another untrusted step has the status `running` and the log line
   `untrusted: waiting for the restricted user`.
   An untrusted step of a child run that
   a running untrusted step of an ancestor started, such as a step of a tool of the tool bridge
   (Spec 091), fails before it waits:

   ```text
   untrusted step "verify" cannot run inside the untrusted step "code"
   ```

   While an untrusted step runs, no
   other step of the same run runs:
   - The untrusted step waits for the running steps of its run to end. Its log has the line
     `untrusted: waiting for the end of the other steps of the run`.
   - Another step of the run waits for the untrusted step to end. This includes the preconditions
     and the repeat conditions of a step. Its log has the line
     `untrusted: waiting for the end of the untrusted step`.

2. **Place.** The working directory of the step MUST be inside the work directory of the run.
   Otherwise the step fails:

   ```text
   untrusted step "verify": the working directory /srv is not in the work directory of the run
   ```

   The restricted user MUST be able to pass each folder above the work directory, by its mode and
   its access ACL, as the kernel checks them. The private folder of the run (rule 3) lets it pass
   by its group. On main, another folder of the worker user at `paths.dag_run_work_dir` or below it
   that it cannot pass gets, until the step ends, a grant of the entry `user:<uid>:--x`, so only the
   restricted user gains access. Dagu adds an
   access ACL only to a folder that has none, keeping the permissions of the owner, the group and
   others, and when the step ends it restores only the folders it changed: their mode, then no ACL.
   Dagu makes these folders
   with the mode `0750`, which the restricted user cannot pass. A file system without POSIX ACLs
   fails the step when a folder needs the entry.

   The [pool of restricted users](#folders-above-the-work-directory) replaces this entry.

   Any other folder that the restricted user cannot pass fails the step:

   ```text
   untrusted step "verify": reach the work directory /data/run: the folder /data has the mode 0700: the restricted user cannot pass it
   ```

3. **Files.** Before the process starts, Dagu makes the restricted user the owner of every file and
   folder of the work directory, with these exceptions:
   - Each entry named `.git`, and everything in it, keeps the worker user as owner. The restricted
     user can read it and cannot write it.
   - Each git folder follows the same rule. A git folder outside the work directory fails the step.
   - The work directory, and each folder on the way to a git folder or to a `.git` entry, keeps the
     worker user as owner and gets the mode `1777`. The restricted user can create and remove its
     own entries there, and cannot rename or remove an entry of another owner.
   - Each Unix socket keeps its owner and its mode. A connect needs only write permission on the
     socket, which its owner can set, so the restricted user could drive the program that listens,
     such as a daemon that runs as root.

   A link that replaces a path while Dagu changes an owner or a mode cannot redirect the change. A
   change of owner would also give away the other paths of an entry with more than one link. So a
   file with more than one link, such as one that a package manager links from its cache, keeps its
   owner when its group is not the group of the restricted user, others cannot write it, it has no
   POSIX ACL, and it has no set-user-ID or set-group-ID bit. The restricted user cannot write it or
   link it. Any other file, link or FIFO with more than one link fails the step. In a git folder,
   such an entry fails the step only when Dagu must change its owner or its mode, or when it has a
   POSIX ACL. A device node fails the step, because the restricted user could open the device.

   Before it changes the first owner, Dagu makes the file `<work directory>.untrusted-handoff` next
   to the work directory. The restore of rule 8 removes it once the work directory is safe again.
   While the file exists, the next untrusted step fails before it gets the work directory, and every
   step, precondition and repeat condition of a run with an untrusted step fails and stops the run,
   in any process. So a process that stops during an untrusted step, or a restore that stops the
   run, leaves no work directory that a later step uses. The operator removes the work directory
   and the file.

   During the step, a work directory looks like this:

   ```text
   $DAG_RUN_WORK_DIR/           worker user, mode 1777   (on the way to .git)
   |-- verify_1.log             restricted user
   `-- repo/                    worker user, mode 1777   (on the way to .git)
       |-- .git/                worker user: readable, not writable
       |-- scripts/test.sh      restricted user
       `-- src/                 restricted user
   ```

   The work directory of a run is directly in the private folder of the run: a folder of the worker
   user that holds files of that run and its child runs only. The private files of a step (rules 4
   and 6) are in a separate folder of the step, in the temp folder of the worker, which Dagu removes
   when the step ends normally; after a failed kill of rule 7 it stays. During an untrusted step, only the worker user and the restricted user of
   the step can pass either folder, whatever the modes of the folders and files inside. Dagu gives
   the private folder the group of the restricted user for the step and takes it back when the step
   ends. Between steps, only the worker user can pass the private folder, and the members of its
   group too while a local run has had no isolated step: Dagu makes the folder of a local run with
   the mode `0750` below `paths.dag_run_work_dir`, and leaves it with the mode `0700` after each
   isolated step. So a mode of this section, such as `1777` for the work directory, opens a path to
   that restricted user only. A file outside these private paths follows its Unix permissions.

   No user but root and the worker user may be able to rename or replace either folder: each
   folder above it is a folder of root or of the worker user that no other user can write, or a
   sticky folder, as `/tmp` is. Dagu checks the folders from the root down. Before an untrusted
   step, it acts in this order:

   1. that the ID of the restricted user is free ([The restricted user](#the-restricted-user));
   2. the private folder and each folder above it, and that the private folder belongs to the
      worker user and has no POSIX ACL. A work directory that is not directly in a private folder
      of the run, such as one of a run that an earlier release started, fails here;
   3. Dagu makes the marker of this rule, gives the private folder its group and the folders above
      it the grant of rule 2;
   4. the temp folder of the worker and each folder above it, before Dagu makes the folder of the
      step there. With `sandbox.mode: user`, a worker also checks the temp folder before it makes
      the private folder of a run in it.

   A failed check fails the step. A failure in step 1 or 2 changes nothing; a failure in step 4
   comes after step 3, which Dagu undoes.

   ```text
   untrusted step "verify": the work directory /data/run is not in a private folder of the run
   ```

   When Dagu cannot take back the access to the private folder, the run stops. After a stop of the
   process during an untrusted step, the private folder keeps the group of that restricted user
   until the operator removes the work directory and the file of this rule ([Limits](#limits)).

4. **Home.** Dagu creates a new folder for the step, owned by the restricted user, with the mode
   `0700`. `HOME` and `TMPDIR` name it. Dagu removes it when the step ends.

5. **Process.** The step process runs with the user ID and the group ID of the restricted user. It
   has no supplementary group and no capability. It runs in a new session, with no controlling
   terminal. It gets no descriptor of the worker but 0, 1 and 2, also none that the worker
   inherited from the process that started it.

6. **Files of the attempt.** The MCP config of a `claude` attempt (Spec 091) holds the secret of
   the tool bridge. It is in a folder of the worker user. The worker user owns it, and it gets the
   group of the restricted user with the mode `0550`, as the script does, so the restricted user can
   read it and cannot change or replace it. The restricted user can read and
   cannot write the skills folder (Spec 091) and the script of the step, and can run the script.
   The script keeps the worker user as owner and gets the group of the restricted user with the
   mode `0550`, so only the worker user and the members of that group can read it. The restricted
   user can write the file of `DAGU_OUTPUT_FILE`. In a webhook run, `WEBHOOK_PAYLOAD_FILE` names a
   copy of the payload file, which Dagu shares as it shares the MCP config and removes when the
   step ends. A `WEBHOOK_PAYLOAD_FILE` that the workflow sets names no copy.

7. **End.** The step ends after a success, a failure, a timeout or a stop. Dagu then sends
   `SIGKILL` to every process of the restricted user: every thread group that has a live task of
   that user, including a group whose leader is a zombie. Dagu waits until no live task of that
   user is left. Then it makes the worker user the owner of every file and folder of the work
   directory again, restores the mode of each entry of a git folder, and reads the outputs of the
   step. The host MUST set `kernel.yama.ptrace_scope` to 1 or more, so that no process of the
   restricted user can trace the process that sends this `SIGKILL`. Otherwise an untrusted step
   with isolation fails before it starts.

   Before the end, when a root process of the step ends while no other root process of the step
   runs or starts, Dagu also sends `SIGKILL` to every process of the restricted user, as at the
   end, and waits until no live task of that user is left. So a process that the root process left
   cannot keep the output of the step open, and the step ends. This happens before the next root
   process of the step starts, as between the commands of a step with several commands. A root
   process of the step starts only when Dagu can watch it, and, when no other root process of the
   step runs or starts, only once no process of the restricted user is left. Otherwise its start
   fails.

8. **Checks at the end.** Dagu checks the work directory before it gives it back. It fails the step
   and removes the entry for each of these entries of the restricted user:
   - a new `.git` entry, or a new entry in a git folder
   - a new folder that git opens as a repository, the work directory included. Dagu removes its
     files `HEAD`, `commondir` and `gitdir`.
   - a link to a path outside the work directory or into a git folder, judged both by the text of
     its target and by the path it reaches through other links. An entry that does not exist yet
     counts as a folder.
   - an entry other than a folder with more than one link, such as a link with a second path in a
     folder of mode `1777` of root, where root would follow it once it belongs to the worker user

   Dagu removes the HOME of the step before these checks, so a file that the step linked from its
   HOME, such as one of a package cache, has one link left and stays.

   A link that the handoff gave and that keeps its path and its target is a link of the worker
   user and stays, such as a link of a Python virtual environment to the interpreter of the host.
   The restricted user can move such a link, and at its new path the link counts as its own.

   A file of the restricted user loses its set-user-ID and set-group-ID bits. An entry of the
   restricted user loses its POSIX ACLs, so that a default ACL does not pass to a `.git` that a
   later trusted step makes.

A failure of any action of this list fails the step. The error names the action and the path.

These failures also stop the run, because Dagu cannot give a safe work directory to a later step:

- A task of the restricted user is still alive 30 seconds after `SIGKILL`.
- An entry of a git folder, or a `.git` entry, changed or is gone. Another path of a file with
  more than one link changes its link count and its times, as another clone of the repository
  does, so these do not count for such a file.
- Dagu cannot take back the access of the restricted user to the private folder of the run.
- Dagu cannot read a part of the work directory, cannot remove an entry of rule 8, or finds a tree
  more than 256 folders deep.

After a failure of the first three kinds, every later step of a run with an untrusted step fails in
the same process; with the [pool](#when-cleanup-fails), only that restricted user goes out of use.
The restricted user can cause a failure of the last kind by itself, so it stops
only the runs on that work directory, through the file of rule 3.

### The restricted user

The configuration block `sandbox` sets how an untrusted step runs. The key `sandbox.mode` names
the sandbox.

```yaml
sandbox:
  mode: user
```

| Key | Type | Rule |
| --- | --- | --- |
| `sandbox.mode` | `user` or `off` | No default. With `user`, an untrusted step runs as a restricted user. With `off`, it runs without isolation. Without a mode, an untrusted step fails. |
| `sandbox.uid` | integer | Optional, and set only with `mode: user`. The first user ID of the range, 61000 by default. The range lies from 1 to 4294967294 and holds no user ID or group ID of the process. |

This section describes main. [Pool of restricted users](#pool-of-restricted-users-planned) describes
what is planned.

- **One user for each process.** The range of user IDs starts at `sandbox.uid` and holds one ID for
  a local run and `worker.max_active_runs` IDs for a worker. The process uses the first ID of the
  range as its one restricted user. The group ID of the restricted user is its user ID.
- **One isolated step at a time.** Isolated steps that use the same restricted user take turns
  ([rule 1](#isolation)). Processes take turns with each other when they use the same lock
  directory: `/run/dagu`, or a folder in the data directory when the process cannot use
  `/run/dagu`. A process that falls back takes turns only with the processes of the same data
  directory.
- **A check before each isolated step.** No account of `/etc/passwd` has the ID as its user ID or
  its primary group ID, and no group of `/etc/group` has it. Otherwise the step fails, and the
  error names the ID and `sandbox.uid`.

A restricted user needs no entry in `/etc/passwd`. Only untrusted steps use these user IDs.

The operator ensures two things that Dagu cannot check:

- **The range is reserved.** No account and no group of the host, from any source of accounts, has
  an ID of the range as its user ID, primary group ID or group ID. Dagu checks the account files of
  the host and cannot check other sources, such as a directory service.
- **Processes that can reach each other share one lock directory.** Two Dagu processes that use
  the same user ID of the host at the same time, without taking turns, could kill each other's
  untrusted step at its end, and an untrusted step of one could reach the work directory of the
  other. So Dagu processes that see each other's processes, or share a temp folder or a volume
  that holds work directories, MUST share the lock directory and the mapping of user IDs.
  Otherwise their ranges MUST map to disjoint user IDs of the host. The same ID inside two user
  namespaces may be used at once when it maps to different user IDs of the host.

A value of `sandbox.uid` out of range or of the wrong type, or `sandbox.uid` with `mode: off` or
without a mode, stops every Dagu command that loads the configuration, at start. The error names
the key and the expected range. A range that leaves 1 to 4294967294, holds an ID of the process,
or holds an ID that the process cannot use as both a user ID and a group ID (such as an ID above
65535 in a container with its own user namespace) fails the [checks of the
range](#checks-of-the-range). That error names the range, `sandbox.uid` and, for a worker,
`worker.max_active_runs`.

`sandbox.gid` is no longer a key: like any unknown key of the closed block, it stops Dagu at start,
with an error that names it and says that the group ID of a restricted user is its user ID.

The block `sandbox` is read from the configuration file only. If the variable `DAGU_SANDBOX`
exists in the environment, Dagu stops at start. The error names the variable and the key, and never
shows the value:

```text
config: the environment variable DAGU_SANDBOX is not read: set the block sandbox in the configuration file
```

`dagu config` prints the values of the block.

### Pool of restricted users (planned)

Not implemented. On main a process has one restricted user, so its isolated steps run one at a
time. With the pool, isolated steps of different runs run at the same time.

In short:

- `sandbox.size` sets how many restricted users a host has. The default is 128.
- An isolated step takes a free user when it starts and gives it back when it ends.
- A run holds no user between its isolated steps.
- When Dagu cannot clean up after a step, the run fails, and that user stays out of use until the
  process restarts.

#### Configuration

```yaml
sandbox:
  mode: user
  uid: 61000   # the first user ID; 61000 by default
  size: 128    # the number of user IDs; 128 by default
```

| Key | Type | Rule |
| --- | --- | --- |
| `sandbox.size` | integer | Optional, and set only with `mode: user`. From 1 to 1024, 128 by default. Read from the configuration file only. |

The restricted users are the IDs from `sandbox.uid` to `sandbox.uid + sandbox.size - 1`: 61000 to
61127 by default. Every process uses this range, a worker too: the range no longer depends on
`worker.max_active_runs`. The group ID of each restricted user is its user ID.

A value of `sandbox.size` out of range or of the wrong type, or `sandbox.size` with `mode: off` or
without a mode, stops Dagu at start, as for `sandbox.uid`. An error about the range names the
range, `sandbox.uid` and `sandbox.size`.

#### A user during one step

1. **Take.** The step takes a free user of the range. A user is free when no isolated step of any
   Dagu process on the host holds it.
2. **Check.** The process can switch to the user, and the ID is neither an account nor a group of
   the host. A user that fails this check is skipped.
3. **Clear.** Dagu stops every process that still runs as the user.
4. **Run.** The step runs as the user, with the isolation of [Isolation](#isolation). It keeps the
   user while a tool call of its agent runs a child DAG ([Spec 091](091-agent-node.md)).
5. **Clean up.** Dagu stops the processes of the user, removes the private `HOME` and `TMPDIR` of
   the step, takes the work directory back, and removes the user's access to the folder of the run.
6. **Give back.** The user is free again.

When no user is free, the step waits for one. The timeout of the step and the timeout of the DAG
bound the wait. When no user can ever become free, because every user failed the check or is out
of use, the step fails at once, and the error names those IDs, `sandbox.uid` and `sandbox.size`.

#### What a run can rely on

- Two isolated steps of one run may run as different users.
- Files pass from one isolated step to a later one through the work directory only. What a step
  leaves elsewhere, such as a file in `/tmp`, may not be readable by a later step.
- A run holds no user while it waits for a file, a URL, a child run or a person. So a waiting run
  never keeps another run from starting.

#### When cleanup fails

| What fails | Result |
| --- | --- |
| Dagu cannot stop the processes of the user, before the step or at its end. | The run fails. The user is out of use. |
| Dagu cannot take the work directory back, or cannot undo a step that failed to start. | The run fails. The user is out of use. The work directory keeps its mark ([rule 3](#isolation)), and no later isolated step gets access to the folder of that run. |

A user that is out of use is not given to any step until the process that marked it exits. Other
Dagu processes on the host see it as held. Dagu keeps no record of it across a restart.

#### Which steps still take turns

Isolated steps that share the private folder of a run take turns, in one process or in several.
A run and its child runs in the same process share one folder. Steps of different runs, and steps
of child runs that have a folder of their own, run at the same time, up to `sandbox.size`.

#### Folders above the work directory

Several restricted users must reach their work directories at the same time. So the folders above
the private folder of each run let every user pass through them by name, without listing them.
The private folder of the run stays the barrier: only the worker user and the user of the running
step can pass it ([rule 3](#isolation)).

- Dagu sets this on the folders it creates for work directories.
- A work root that the operator sets with `paths.dag_run_work_dir` MUST hold only Dagu's work
  directories. Dagu sets the same access on it.

#### The lock directory

The pool needs `/run/dagu`. A process that cannot use it fails the [checks of the
range](#checks-of-the-range). The fallback of main, a folder in the data directory, does not apply:
a user that one process holds is held only for the processes that use the same lock directory.

The duties of the operator in [The restricted user](#the-restricted-user) apply to the whole
range: the range is reserved, and processes that can reach each other share `/run/dagu` and the
mapping of user IDs.

#### Protections for trusted steps

The checks of [Protections for later trusted steps](#protections-for-later-trusted-steps) cover
every user of the range, since any of them may run an isolated step of the run.

#### Checks at start

A command that can run steps checks the whole range ([Checks of the range](#checks-of-the-range)).
It tries the switch on one free user. When every user is held, the check is incomplete, as on main.

#### What the pool does not do

- **No record across a restart.** After a crash of the process or of the host, nothing remembers
  that a user was left unclean. The clearing of step 3 stops its processes; files that it left in
  shared temp folders stay.
- **No cleanup of shared temp folders.** A restricted user can leave files in `/tmp`, `/var/tmp`
  and `/dev/shm`. A later step that gets the same user can read them.
- **No recovery across containers.** Dagu processes in different containers that share user IDs of
  the host rely on the operator's duties above.

### Checks of the range

With `sandbox.mode: user`, a command that can run steps in its own process checks its range of
restricted users at its entry, and not when it loads the configuration. The checks: the range lies
from 1 to 4294967294 and holds no user ID or group ID of the process, the process meets the
prerequisites of [isolation](#isolation), and it can use each ID of the range as a user ID and a
group ID and switch to the first ID. The switch is tried only while no isolated step of a Dagu
process of the host holds that ID, so a check neither waits for another run nor is stopped by the
end of its step. A run starts after such a check without the switch, and its isolated step tries
the switch when it starts.

On main, these check before they load a workflow, open or migrate state, or change a run. A failure
stops a CLI command or a worker with exit code 1, and the embedded API returns it as an error to the
caller:

- `dagu start` in every form, `dagu retry`, `dagu restart`, `dagu exec`, and `dagu test` except
  `--init`. They check also when the run then goes to a coordinator or to a queue, as a retry of a
  run on a global queue does.
- the embedded engine, before it loads the DAG of a run. A dry run is not checked when it stays in
  the process; a dry run that goes to a coordinator, by its mode or by the default mode of the
  engine, is checked.
- a worker, before it enrolls or polls ([Spec 092](092-agent-workers.md#start)).

A command that never runs steps in its own process, such as `dagu config`, `dagu validate`, `dagu
status`, `dagu dry`, or a command that only reads state or talks to a server, does not check the
range. The scheduler, the server and `dagu start-all` start each local run as a process of its own,
which checks itself. A process without `sandbox.mode: user` has nothing to check.

`dagu sandbox check` reads only the configuration, runs the checks of a process that is not a
worker, and prints the range and the result. It opens no state and changes no run; on Linux it may
create the lock file of the restricted user that isolated steps share. It exits with code 1 when a
check fails, and when another Dagu process holds the restricted user so that the switch was not
tried: it then reports the check as incomplete. Without `sandbox.mode`, or with `off`, it has
nothing to check, says what an untrusted step does, and exits with code 0. `dagu worker --check`
runs the checks of a worker and reports them the same way.

### Without isolation

Isolation fails closed. Without `sandbox.mode`, Dagu does not run an untrusted step as the worker
user, because the agent controls the code of the step. The step fails before it starts, with the
reason `sandbox_required`. The message names the setting and the configuration file that the
process read, the legacy `admin.yaml` when it read only that one, or the path where it looked for one
when it read none, as quoted text:

```text
untrusted step "verify": sandbox_required: this step needs a sandbox. To run it as the Dagu user, set "sandbox: {mode: off}" in "/home/dagu/.config/dagu/config.yaml"; to isolate it as a restricted user, run Dagu in a container with mode: user instead.
```

This failure is an error of the step, not a failure kind of an attempt. It applies to every
untrusted step, including a step that is untrusted by default and an `agent.run` step.

With `off`, the step runs as the user that runs Dagu. Run the worker in a container with
`mode: user` when a step has to be isolated. The [rules in every process](#rules-in-every-process)
still apply. At start, the process logs a warning that names the key `sandbox.mode`. The step log
has the line:

```text
sandbox: off (this step runs as the Dagu user)
```

### Protections for later trusted steps

An untrusted step can leave files behind that a later trusted step reads. Dagu closes these paths:

- **`.git`.** The restricted user cannot write, rename or replace `.git` or a git folder. See rule 3
  of [Isolation](#isolation).
- **`HOME` and `XDG_` folders.** With isolation, a restricted user may be able to write the `HOME`
  of the worker or an `XDG_` folder, its default below `HOME` included, or replace one through a
  folder or a link on the way. A folder with an access ACL counts as one it can write. So does a
  folder in the work directory of the run, or one that a link in it leads to: the restricted user
  owns it during an untrusted step, and the restore keeps what it wrote there. A relative path
  counts from the working directory of the step. Dagu checks for the restricted user of the
  process. For a relative `XDG_` value, Dagu checks that
  path and also the default below `HOME`, which a program that follows the XDG Base Directory
  Specification reads instead. Then each trusted step of the run gets a new private `HOME`, with
  the mode `0700`, owned by the worker user, and `XDG_` variables that name folders below it. Dagu
  does not make these folders; a command makes them as it needs them. Dagu removes the private
  `HOME` when the step ends. A temp folder of the worker that would let the restricted user replace
  the private `HOME` fails the step. The steps of a child run that an untrusted step started get
  them too, and the git setting below. The agent cannot plant a file that a later trusted step
  reads, such as `.gitconfig`.

  A step with a private `HOME` does not see the files of the `HOME` of the worker, so a trusted
  step with no model connection does not find the CLI's own sign-in there ([Spec
  093](093-model-connections.md#policy)). The check stays: such a sign-in is a file that the
  restricted user could have changed. The step log names the private `HOME`, the folder and the
  reason:

  ```text
  untrusted: this trusted step runs with the private HOME /tmp/dagu-home-1234, without the files of the HOME of the worker, such as the CLI's own sign-in: the restricted user can write or replace /tmp, or a folder or a link on the way to it. To keep the HOME of the worker, put it and its XDG_ folders outside the work directory of the run, where only the worker user can write.
  ```

  A `HOME` and `XDG_` folders that pass the check stay, with the sign-in in them. A run without
  isolation, or without an untrusted step, keeps the `HOME` of every step.
- **Bare repositories.** In a run with an untrusted step, every process gets the git setting
  `safe.bareRepository=explicit`. Dagu adds it through `GIT_CONFIG_COUNT`, `GIT_CONFIG_KEY_<n>` and
  `GIT_CONFIG_VALUE_<n>`, after the entries these variables already have. Git reads
  `GIT_CONFIG_PARAMETERS` after them, so when that variable is set, Dagu also adds the setting at its
  end. So git opens a bare repository only when the command names it.

## Errors

`dagu validate` rejects these cases with a nonzero exit code:

- a name in a step `secrets` list that the DAG does not declare, or that appears twice
- `secrets` on an untrusted step, including `untrusted: true` with `secrets`
- `secrets` on a step that runs a process and has no key `untrusted`, in a DAG with an agent node
- a reference `${NAME}` to a secret that the step does not get, in a DAG with step scope
- a reference to a secret in `llm` or in a task `description` of a DAG of `type: agent` with step
  scope
- `untrusted` on a step that does not run a process on the Dagu host, or in `defaults`
- `secrets` in `defaults`
- `untrusted` or `secrets` on a step in the body of a `foreach` step, and `secrets` on a `foreach`
  step
- `untrusted: false` on an `agent.run` step with a CLI provider

These cases stop a process that loads the configuration at start with exit code 1:

- an invalid `sandbox.mode` or `sandbox.uid`, an unknown key such as `sandbox.gid`, or
  `sandbox.uid` with `sandbox.mode: off` or without a mode
- the variable `DAGU_SANDBOX` in the environment

These cases stop a CLI command that can run steps in its own process, as [Checks of the
range](#checks-of-the-range) states, with exit code 1; the embedded API returns them as an error:

- a range of restricted users that leaves 1 to 4294967294 or holds an ID of the process
- a range of restricted users that the process cannot use

These cases fail a step or a run:

| Case | Result |
| --- | --- |
| A request for a registry secret from a step that does not list it, or after the step ends | `PermissionDenied`. The step fails. |
| An untrusted step whose working directory is outside the work directory | The step fails. |
| A failed action of [Isolation](#isolation), such as a change of owner | The step fails. The error names the action and the path. |
| An untrusted step in a process without `sandbox.mode` | The step fails with the reason `sandbox_required`. |
| A task of the restricted user alive 30 seconds after `SIGKILL`, a changed or missing git entry, or an access to the private folder of the run that Dagu cannot take back | The step fails and the run stops. Every later step of a run with an untrusted step fails in the same process. |
| A step of a run with an untrusted step whose work directory has the file `<work directory>.untrusted-handoff` | The step fails and the run stops, in any process. |

## Limits

- An untrusted step shares the kernel with the worker. A kernel flaw can break the isolation.
- A trusted step that runs a file of the work directory runs agent code.
- While an isolated step runs, no other step of its run runs. Between its isolated steps, the
  trusted steps of the run can run at the same time as each other. A trusted step of another run,
  such as a parent step that waits for a child run in its process, can run at the same time as an
  isolated step. A restricted user can read the arguments of other processes, those of such steps and of
  other runs included, when `/proc` lets it see them. Keep secrets out of process arguments.
- Dagu keeps no record of a restricted user across a restart of the process or of the host.
- What a restricted user leaves in `/tmp`, `/var/tmp` or `/dev/shm` stays. A later isolated step
  that runs as the same user, of any run, can read it.

## Open items

Each item has a default. The default applies until the owner decides.

| Item | Default |
| --- | --- |
| The name of the key `untrusted`. | As in this spec. |

## Conformance

Black-box tests go in `conformance/spec103_untrusted_steps/`. They cover an untrusted step without
a sandbox and with `sandbox.mode: off`, the errors of the block `sandbox`, the checks of the range
at the start of a run and not at the load of the configuration, `dagu sandbox check`, and the errors
of `dagu validate` for the key `untrusted`.

A test that switches to the restricted user needs Linux, user ID 0 and the no-new-privileges flag.
It skips on other hosts. Run these tests in a root container with the no-new-privileges flag.
