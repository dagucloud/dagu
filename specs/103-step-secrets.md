# Spec 103: Step Secrets

## Status

Partially implemented.

Main has every rule of this spec, except one: for a step of a child DAG that runs in the process of
its parent, the coordinator checks that the attempt has no final status, but not the status of the
step.

## Overview

In short:

- A DAG with a step that has the key `secrets` has step scope.
- With step scope, a step gets only the secrets that it lists. Otherwise it gets every secret.
- An agent step, in any DAG, a `foreach` step and a step in its body get no secret.
- The DAG-level values that reach every step get no secret with step scope or with an agent step.
- On a worker, the value of a registry secret arrives only when a step that lists it starts.
- Dagu filters the secret values of the run from the inputs that it gives an agent step.

```yaml
secrets:
  - name: GIT_TOKEN
    ref: git-token
steps:
  - id: fix
    action: agent.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Fix the failing test.
  - id: push
    secrets: [GIT_TOKEN]     # only this step gets the token
    run: git push origin HEAD
```

**The Dagu user** is the user of the Dagu process that runs the step. **An agent step** is a step
with the action `agent.run`.

## The key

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

## Step scope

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

A credential that only Dagu reads need not be in `secrets` at all. The `password` and the `auth` of
an entry of `registry_auths` are a string or `{ secret: <ref> }`, with the rules for `<ref>` of
[Spec 042](042-ssh-run.md#credentials). The value resolves when the run starts and is masked, and it
is no variable of any step.

## Resolution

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
DAG of `type: agent` has none while its attempt runs, and neither does a step that ended and is
about to run again in it. Otherwise the step fails with
`PermissionDenied`, naming the step and the secret. When a step ends, the worker removes its
secrets from the variables of every later process.

## Values at the agent step

Dagu checks the inputs that it gives an agent step for the secret values of the run, however a value
reached them, such as through the `output:` variable of an earlier step or a param. The rules below
say what it does with each input. A child run gets the secret values of its parent run, masks them,
and applies these rules with them. The status that a running run serves to other processes masks
each secret value of the run in every field. A value matches in each spelling that masking knows.

- The process of the agent step gets no variable whose name starts with `DAGU_`, except
  `DAGU_OUTPUT_FILE`.
- Each variable of the agent step whose value holds a secret value does not reach the CLI. The
  step log names the variable, never the value.
- The step fails before the CLI starts when a variable that the CLI needs holds a secret value:
  `HOME`, `TMPDIR`, `PATH`, `DAGU_OUTPUT_FILE`, or one that Dagu sets for the CLI.
- The step fails before the CLI starts when its `prompt`, the text of its `prompt_files`, its
  `stdin`, `system`, `args`, the model of an attempt, shell patterns, `output_schema`, working
  directory, or the name, description or input schema of a tool of its tool bridge holds a secret
  value. The error names the field.
- The step fails before the CLI starts when an argument of the CLI, or a file that Dagu writes for
  the CLI of the attempt, holds a secret value, however Dagu encoded the value there. The error names
  the file, never the value.

Matching has no length floor. A short or common secret value, such as `1`, also drops an unrelated
variable or fails a field with ordinary text.

## Limits

- Step scope follows names, not values. A step can read a secret with provider `env` from the
  environment of the Dagu process. Dagu does not check a dotenv file or a computed value.
- An agent step runs as the Dagu user. Its CLI can read what the operating system lets that user
  read: files such as a dotenv file or the data directory ([Spec
  093](093-model-connections.md#policy)), and, where the system allows it, the environment of
  another process of that user, such as a step that runs at the same time with its secrets.
- A later step that runs a file that the agent changed, such as `npm test` after the agent step,
  runs the agent's code with that step's secrets. Put checks that run the agent's output inside the
  agent step, or in a separate run.
- The operating system can let other local users read the arguments of a process. Keep secrets out
  of process arguments.

## Conformance

`conformance/spec091_agent_node` runs an agent step with a fake CLI. In a run, it checks that the
CLI gets no `DAGU_` variable but `DAGU_OUTPUT_FILE`, and that a variable that holds a secret value
does not reach the CLI. In a child run, it checks that a param that carries a secret of the parent
does not reach the CLI. Unit tests of the agent step check the fields and the variables that fail
the step before the CLI starts. Unit tests also cover the errors of `dagu validate` for the key
`secrets`, step scope, and the two phases of [Resolution](#resolution) on a worker. Black-box tests
of those rules go in `conformance/spec103_step_secrets/`, which has none yet.
