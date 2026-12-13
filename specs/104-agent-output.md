# Spec 104: References to Agent Output

## Status

Partially implemented.

`dagu validate` rejects a reference to agent output outside the two allowed forms in a field whose
text runs as a command: `run`, `script` and `command` with their arguments, `shell` and its
arguments, the `command` of a `container`, a `condition` with no `expected` in `preconditions` or
`repeat_policy`, and an `eval`. It rejects such a reference in any form in `prompt` and `system` of
an `agent.run` step, and in a fixed input of a DAG tool in its `with.dags`. When an `agent.run` step
starts, each DAG of its `with.dags` gets the check of a tool DAG of [Spec
059](059-chat-completion.md#tool-calling) instead of the rule of this spec, and its tool takes no
input that the agent sets until D03 (#4189) decides how a tool DAG reads one.

Not yet on main: the check of other fields, such as other keys of `with`, `params` or
`working_dir`, the check of each DAG of `with.dags` and of a tool call, and the scope of agent
output. On main, agent output is the output of every "untrusted" step of the model that [Spec
103](103-agent-sandbox.md#status) replaces, so in a DAG with an `agent.run` step the outputs of the
other steps that run a process count too, and the errors say "untrusted step".

## Overview

In short:

- Agent output is what an `agent.run` step produces. The agent controls it.
- A step may refer to agent output in two forms only: the whole value of an `env` entry, and
  `"$NAME"` in a `run` that `sh` or `bash` runs on the Dagu host.
- Dagu rejects every other reference when it loads the DAG.
- The outputs of every other step are ordinary outputs.
- The check reads references, not values: a program that runs a value runs agent code.

```yaml
steps:
  - id: code
    action: agent.run
    with:
      provider: claude
      prompt: Fix the failing test.
  - id: gate
    depends: [code]
    env:
      - TOOL_CALLS: ${steps.code.outputs.tool_calls}   # form 1: the whole value of an env entry
    with: { shell: bash }
    run: printf '%s' "$TOOL_CALLS" | jq -e 'index("shell") != null'   # form 2: "$NAME"
```

The rest of this spec calls agent output "agent data". Agent data is never a gate. A gate is a
check whose result Dagu decides, such as the exit code of the repository tests.

## Agent data

These values are agent data:

- each output of an `agent.run` step, published or in its `output:` variable, such as its typed
  result and its `tool_calls`
- in the child run of a tool call of the agent ([Spec 090](090-agent-tools.md)), each param that
  the agent sets: each input that the `params` of its entry of `with.dags` do not fix

These values are not agent data:

- `${<id>.exit_code}`, `${<id>.stdout}` and `${<id>.stderr}` of an `agent.run` step. Dagu records
  the exit code and the paths of the log files.
- the outputs of any other step, also of a step that reads agent data or the files that the agent
  changed

## The two allowed forms

1. **An `env` entry.** The whole value of an entry of the step `env` is
   `${steps.<id>.outputs.<name>}`. Dagu inserts the value once and expands nothing in it.
2. **A shell variable.** `"$NAME"` in the `run` of a step, where `NAME` is the variable of such an
   `env` entry or the `output:` variable of an `agent.run` step. The step sets `with.shell`, or the
   DAG sets the root `shell`, to `sh` or `bash`; the default shell depends on the host, so it does
   not qualify. Dagu starts the shell on its own host: a step that runs in a container, over SSH,
   on a node of the inventory or through another executor does not qualify. The shell reads the
   value from the environment as one word.

Every other reference to agent data is a validation error:

| Rejected | Examples |
| --- | --- |
| Any other field | `preconditions`, `repeat_policy`, `eval`, `with`, `params`, `working_dir` |
| Any other form | `$NAME`, `${NAME}`, `"${NAME}"`, `${env.NAME}`, `${params.NAME}`, `${NAME.<path>}`, `$NAME.<path>`, `${<id>.outputs}`, `${<id>.output}` with a path or a slice |
| Any form in `prompt` or `system` of an `agent.run` step, or in a fixed input of its DAG tools | `prompt: Review ${steps.code.outputs.result}` |

In these places, Dagu puts the value into a text that it builds, where a shell or a remote host can
read it as code, or a second expansion can replace a `$NAME` in it with a secret. The rule refuses
them all, so it does not depend on how each field, shell or host treats a reference.

## When Dagu checks

| What | When | A violation |
| --- | --- | --- |
| Each step of the DAG, handler steps and the `agent.run` step itself included | When Dagu loads the DAG | The DAG does not load. |
| Each DAG of `with.dags` of an `agent.run` step | When the step starts | The step fails at its start. |
| The DAG of a tool call | When the call starts its child run | The call gets an error result, and no child run starts. |

The error names the step, the field and the reference, and the DAG of a tool:

```text
step "gate": the field steps[1].run refers to ${steps.code.outputs.tool_calls}, data of the agent step "code": make it the whole value of an env entry, and read it as "$NAME" in a run that sh or bash runs on this host
```

## What the check cannot see

- **What a program does with a value.** `eval "$NAME"`, `sh -c "$NAME"` or `python3 -c "$NAME"`
  runs it, and a value that starts with `-` can be read as an option. Give the value to a program
  as data, on the standard input, as `gate` does.
- **A variable that a program reads by name.** An `output:` variable is in the environment of each
  step that depends on its step, at any depth, and of each handler step, with no reference. Some
  programs read a name as code or as a path to run, such as `BASH_ENV`, `PATH`, `LD_PRELOAD` or
  `GIT_SSH_COMMAND`. Give agent data a name that only this data uses.
- **Agent data that reaches a step with no reference.** The files of the work directory, the log
  files of the agent step, and the outputs of a step that reads them, such as
  `git diff --name-only`, which prints a file named `$(id)` as it is. These are ordinary outputs.
  The author reads them as data, and does not run them.

### Checking the changed files

The author checks the changed files in a step before a push. For example, a step refuses a change
below `.github/`. The check gives the protected paths to git as a pathspec. A check that reads the
paths of `git status --porcelain` as text misses a path that git quotes, such as a name with a
special character.

```yaml
  - id: check_paths
    depends: [code]
    working_dir: repo
    run: |
      if [ -n "$(git status --porcelain -- .github/)" ]; then
        echo "the agent changed .github/" >&2; exit 1
      fi
```

## Conformance

Black-box tests go in `conformance/spec104_agent_output/`. No test is there yet.
