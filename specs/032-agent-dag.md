# Spec 032: Agent DAGs

In a DAG with `type: agent`, an AI model directs the workflow. The author lists the steps and the goals. The model
chooses which step runs next, reads the result, and goes on until every goal is settled.

## Scope

This spec defines:

- the keys of a DAG with `type: agent`
- which steps the agent can run, and which values it can give them
- how the agent decides, and what it learns from each step
- how the agent asks a person, and how the run waits for the answer
- the status of the run at its end
- the limits on turns, on runs of a step and on text
- what Dagu records of each decision
- which secrets the agent and the steps get

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| `agent.run`, a step that gives a task to a coding agent | [Spec 091](091-agent-node.md) |
| `chat.completion`, a step that asks a model | [Spec 059](059-chat-completion.md) |
| Model providers, API keys and options of a model | [Spec 059](059-chat-completion.md#model) |
| Tools of a `chat.completion` or `agent.run` step | [Spec 090](090-agent-tools.md) |
| `human.task` steps, and how a person completes one | [Spec 031](031-human-task.md) |
| Steps in which an agent talks with a person | [Spec 114](114-agent-conversations.md) |
| How failed steps decide the status of a run in other DAGs | [Spec 013](013-step-run.md#failed-steps-and-run-status) |
| The step key `secrets` | [Spec 103](103-step-secrets.md) |

The exact text of the instructions that Dagu adds for the model is not part of this spec.

## Goal

Sometimes nobody can write down the order of the steps in advance, because it depends on what the steps find. This
workflow publishes a monthly report, but first fills the gaps in its data:

```yaml
type: agent

secrets:
  - name: ANTHROPIC_API_KEY
    provider: env
    key: ANTHROPIC_API_KEY

llm:
  provider: anthropic
  model: claude-sonnet-4-6

steps:
  - id: check
    description: List the days of the month that have no orders in the database.
    run: ./check-orders.sh

  - id: load
    description: Load the orders of one day again.
    action: dag.run
    with:
      dag: load-orders
      params:
        TARGET: production

  - id: publish
    description: Publish the monthly report.
    run: ./publish-report.sh

tasks:
  - name: no-gaps
    description: Finished when no day is without orders, or a person accepted the gaps.
  - name: published
    description: Finished when the report was published, after the task no-gaps.
---
name: load-orders
params:
  - name: TARGET
    type: string
  - name: DAY
    type: string
    description: The day to load, such as 2026-12-03
steps:
  - run: ./load-orders.sh "$TARGET" "$DAY"
```

A run of this DAG can go like this:

| Turn | What the agent does | What happens |
| --- | --- | --- |
| 1 | It runs `check`. | 3 and 9 December have no orders. |
| 2 | It runs `load` with `DAY=2026-12-03`. | The step succeeds. |
| 3 | It runs `load` with `DAY=2026-12-09`. | The step fails, because there is no file for this day. |
| 4 | It asks a person whether the report can have this gap. | The run waits. The person says yes. |
| 5 | It sets the task `no-gaps` to `completed`. | One task is still open. |
| 6 | It runs `publish`. | The step succeeds. |
| 7 | It sets the task `published` to `completed`. | No task is open, so the run ends. |

The run ends as `partially_succeeded`, because the last run of `load` failed. See [Terminal status](#terminal-status).

The author and the agent share the decisions:

| The author decides | The agent decides |
| --- | --- |
| Which steps exist, and what each one does | Which step runs next, and how often |
| The params that a `dag.run` step sets | The other params of the DAG that it calls |
| The goals, and when each one is finished | Whether a goal is finished |

Dagu does not check whether the agent judges a goal correctly. So the description of a goal should be a clear test,
such as "Finished when the report was published".

An author who knows the order in advance does not need an agent. A DAG with `depends` runs the same way every time,
and costs no tokens for the choice of the next step.

## Terms

- **DAG**: a workflow, written in YAML. One file can hold several DAGs.
- **Run**: one execution of a DAG.
- **Child run**: a run of a DAG that a step of another run starts.
- **Agent**: in this spec, the model that directs the run.
- **Tool**: a function that the model can call.
- **Action**: a step of the DAG, which the agent can run as a tool.
- **Task**: a goal of the run. A task is **open** until the agent **settles** it, which means that the agent decides
  how it ended.
- **Turn**: one reply of the model, and what Dagu does because of it.
- **Conversation**: the replies of the model and the results that it got, in order.
- **Error result**: the answer to a tool call that Dagu refused. The model reads the error, and the run goes on.
- **Validation error**: a mistake in a DAG that `dagu validate` reports. A DAG with such a mistake does not run.

## Difference from `agent.run`

Dagu has another way to use an agent: a step with [`agent.run`](091-agent-node.md).

| | A DAG with `type: agent` | A step with `agent.run` |
| --- | --- | --- |
| What the agent directs | The whole run | The work of one step |
| What the agent is | A model that Dagu calls itself | A coding agent program, such as Claude Code |
| What the agent can use | The steps of the DAG, and questions to a person | Its own tools, and the DAGs and MCP servers that the step names |
| Who orders the steps | The agent | The author, with `depends` |
| When the work is done | When the agent has settled every task | When the agent gives its answer |

An `agent.run` step is not valid in a DAG with `type: agent`. To combine them, put the `agent.run` step in a DAG of its
own, and call that DAG with `dag.run`.

## Keys

| Root key | Meaning |
| --- | --- |
| `type` | `agent`. The old name `controller` means the same, but is deprecated: loading the DAG gives a warning. |
| `tasks` | Required. The goals of the run. See [Tasks](#tasks). |
| `llm` | Required. The model of the agent, and its limits. See [The llm block](#the-llm-block). It can come from the base config, whose settings all DAGs inherit. |
| `steps` | Required. The actions, at least one. See [The action catalog](#the-action-catalog). |

The other root keys work as in any DAG ([Spec 002](002-yaml-schema.md#root-fields)).

### Tasks

`tasks` is a list. Each task needs two keys:

- `name` is unique in the DAG.
- `description` tells when the task is finished. The agent judges the task by this text.

A description can hold value references, such as `${params.MONTH}` ([Spec 003](003-value-resolution.md)). The agent and
the record of the run have the text with the values in it.

`tasks` in a DAG of another type is a validation error.

### The `llm` block

The agent uses these keys:

| Key | Meaning |
| --- | --- |
| `provider`, `model`, `base_url`, `api_key_name`, `provider_order` | The model of the agent, and its API key. See [Spec 059](059-chat-completion.md#model). |
| `temperature`, `top_p`, `max_tokens` | Options of the model. See [Spec 059](059-chat-completion.md#options-of-a-model). |
| `system` | Instructions of the author. They come before the instructions of Dagu, and do not replace them. The text can hold value references. |
| `max_tool_iterations` | The most turns in one run. See [Cost and limits](#cost-and-limits). |
| `observation_max_bytes`, `max_context_tokens`, `observation_keep_recent` | How much of the earlier results the model gets. See [Cost and limits](#cost-and-limits). |

The other keys of the block, such as `connection`, `dags` and `thinking`, do not affect the agent. They are defaults for
the `chat.completion` steps of the DAG ([Spec 059](059-chat-completion.md#defaults-for-a-dag)).

### List of models

`model` can be a [list of models](059-chat-completion.md#list-of-models). The agent starts with the first one. When a
model [fails](059-chat-completion.md#when-a-model-fails), the agent goes on with the next one in the list:

- The next model gets the same conversation, also the parts that came from another model.
- The agent then stays with this model. Only a run that goes on [after a wait](#after-the-wait) starts with the first
  model again.
- A failed request is not a turn, and does not become part of the conversation.
- When every model fails, the run fails. The error names each model and what went wrong with it.

### Steps that are not valid

These are validation errors in a DAG with `type: agent`:

- `depends` on a step, even as an empty list, because the agent chooses the order
- a `router.route` step
- an `agent.run` step
- `push_back` in a `human.task` step

`__agent__` and `ask_user` are reserved, because Dagu adds two steps with these names. No step can have one of them as
its `name` or `id`. In a DAG of another type, no step can have one of them as its `name`.

## The action catalog

Every step in `steps` is an action. It can be a step of any kind that is [valid here](#steps-that-are-not-valid), such as
a command, a call of another DAG or a `human.task`. Keys such as `preconditions` and `retry_policy` apply each time the
agent runs the step.

### Name and description

The agent sees a name and a description of each action. It does not see the command.

- The name is the `id` of the step, or its `name` when it has no `id`. Each group of characters other than ASCII
  letters, digits, `_` and `-` becomes one `_`. None stays at the start or the end. Dagu cuts the name at 64 characters.
  When two actions would have the same name, the later one gets a number, such as `check_2`.
- The description is the `description` of the step. Without one, it is the prompt of the `human.task` step or the
  `description` of the DAG that the step calls. An action with none of these only gets a sentence with its name.

The description is the main thing that the agent knows about an action before it runs. So each step should have one.

### Inputs of an action

Most actions have no input. The agent decides when such a step runs, but cannot change what it does.

A step that calls a DAG has inputs: the params of that DAG that the step does not set. In the
[example](#goal), the agent chooses `DAY`. It never sees `TARGET`, because the step sets it. So an author should set
every param that the agent must not choose.

These rules apply to inputs:

- Dagu ignores a value for a param that the step sets. The child run gets the value of the step.
- An input that the child DAG does not have gives an error result, and no child run starts.
- The child run gets each value as plain text. Dagu resolves no reference in it, so a value `${API_KEY}` stays as it is.
  A value also cannot set another param.
- In a command, the child DAG should read the value from a variable in quotes, as `"$DAY"` in the example. With
  `${params.DAY}` in `run`, the value becomes a part of the command, so the model could run code with it
  ([Spec 003](003-value-resolution.md#shell-commands)).
- The step must set its params by name, as in `TARGET: production`. With a value that has no name, the run fails
  before its first turn.

### Outputs of earlier actions

An action can use the [outputs](012-step-outputs.md) of every action that finished in an earlier turn, such as
`${steps.check.outputs.days}`.

## How the agent works

In each turn:

1. Dagu sends the model the instructions of the author, the tasks with their status, all actions, and the conversation
   so far.
2. The model replies with a call of one or more tools.
3. Dagu does what the calls ask. The results become part of the conversation.

The agent has these tools:

| Tool | What it does |
| --- | --- |
| An action | Runs the step. The agent then gets the [result](#result-of-an-action). |
| `set_task_status` | Changes the [status of a task](#task-status). |
| `ask_user` | Asks a person a [question](#questions-of-the-agent). |

### Several actions in one turn

The agent can run several different actions in one turn, when none of them needs the result of another:

- They run at the same time, up to the limit `max_active_steps` of the DAG.
- They cannot use the outputs of each other.
- When one fails, the others go on.
- The agent gets all results together, after every action has ended.

`set_task_status` and `ask_user` must be the only call of their turn. When calls do not go together, or one of several
calls is wrong, Dagu refuses all calls of the turn. No action runs then.

### Result of an action

The agent gets a short report of each action:

| Part of the report | When the agent gets it |
| --- | --- |
| The status of the step | Always |
| The error | When the step failed |
| What the person entered, and the name of the person | When a person completed a `human.task` step or answered a question |
| The outputs of the step | When the step has any |
| The status of the child run, and the name and the error of each step that failed in it | When the step called a DAG |
| The output variables of the steps in the child run, each cut at 2,000 bytes | When the step called a DAG that published no [outputs](050-outputs.md) |
| The last 40 lines of stdout and of stderr | When the step did not call a DAG |

### Failed and repeated actions

A failed action does not end the run. The agent reads the error. It can then run the step again, choose another one, or
settle a task as `failed`. So a step needs no `continue_on`, and `mark_success` in it has no effect.

The agent can run an action again, also after a success. A step that calls a DAG then starts a new child run. One action
can run 5 times in a run. Retries by the `retry_policy` of the step do not count.

### Refused calls

Dagu refuses a call that it cannot carry out. The agent gets an error result and can choose something else. The run does
not fail. Reasons are:

- The tool or the task does not exist.
- The arguments are not valid, such as an unknown input or an unknown task status.
- The task already has the status.
- The action has already run 5 times.
- The agent [cannot ask](#questions-of-the-agent) a person, or has already asked 5 questions.
- The calls of the turn [do not go together](#several-actions-in-one-turn).

### Replies without a call

A model can reply with text only, although a task is open. Dagu then reminds it once of the open tasks. When the next
reply has no call either, the run fails. A turn with a call in between starts the count again.

## Task status

Every task starts as `open`. The agent changes its status with `set_task_status` and gives a reason:

| Status | Meaning | Effect on the run |
| --- | --- | --- |
| `completed` | The task is finished, as its description says. | None |
| `skipped` | The task turned out to be unnecessary. | None. The run can still succeed. |
| `failed` | The task cannot be finished. | The run fails, once no task is open. |
| `open` | Later work undid an earlier decision. | The agent goes on with the task. |

## Waiting for a person

### Questions of the agent

With `ask_user`, the agent asks a person something that no step of the DAG asks. The run then waits, as at a
`human.task` step. The person answers in the web UI or with a command. The step has the name `ask_user`, and the answer
is its input `answer`:

```sh
dagu human-task complete --run-id=<run-id> --step=ask_user --input=answer=yes <dag>
```

- The agent sees all earlier answers in every turn.
- When the agent asks exactly the same question again, it gets the earlier answer, and nobody is asked.
- The agent can ask 5 questions in one run.
- When a question holds the value of a secret, the person sees it masked. Dagu does not use the answer again, so the
  same question goes to a person each time.

In a child run, the agent cannot ask. It gets an error result, and has to decide alone. A DAG with `type: agent` can
therefore run as a child run, unless it has a `human.task` step
([Spec 031](031-human-task.md#root-dag-boundary)).

### Actions that wait

An action waits for a person when it is a `human.task` step, when it has the key `approval`, or when it called a DAG
whose run waits.

The other actions of the turn finish first. The run then gets the status `waiting`, and `handler_on.wait` runs. Only from
then on can a person answer. The process of the run ends, so a waiting run does not occupy a worker.

### After the wait

An action can have more work to do after a person acted: it got a push-back or a message to its chat, or the run that
it called goes on. Dagu continues the action before the agent goes on, with the inputs that the agent gave. This does
not count as another run of the action. When the action waits again, the run waits again.

When a person has answered every waiting action, the run goes on:

- The agent gets the results of the turn and continues.
- It still has the conversation, the status of the tasks, the earlier answers, and the number of turns and of runs of
  each action.
- What else happens when a run goes on, such as another check of the preconditions of the DAG, is in
  [Spec 031](031-human-task.md#what-a-continued-run-does-again).

When a person rejects an `approval`, the run does not go on. It ends as `rejected`.

## Terminal status

The run ends when no task is open, or when the agent cannot go on. It then has one of these statuses:

| At the end of the run | Status |
| --- | --- |
| No task is open or `failed`. No action ended as `failed` or `partially_succeeded`. | `succeeded` |
| No task is open or `failed`. An action ended as `failed` or `partially_succeeded`. | `partially_succeeded` |
| No task is open, and at least one is `failed`. | `failed`. The error names these tasks and the reasons. |
| The agent reached the limit of turns with a task still open. | `failed`. The error names the open tasks. |
| The model replied without a call two times in a row, with a task still open. | `failed`. The error names the open tasks. |
| Every model failed, or another error stopped the agent. | `failed` |

- Only the last run of an action counts. An action that failed and later succeeded does not change the status.
- A `skipped` task does not change the status. Neither does an action that ended as `skipped` or `aborted`.
- A step that the agent never ran ends as `skipped`. When a person stopped the run, it stays `not_started`.
- A run that a person stops, or that reaches the timeout of the DAG, follows the
  [rules for any run](013-step-run.md#failed-steps-and-run-status).

## Cost and limits

Each turn is one request to the model of the agent. The request holds the whole conversation, so later turns cost more
than earlier ones. An action that calls a model itself, such as a `chat.completion` step, adds its own cost.
[The run shows](#what-the-run-shows) how many tokens each reply used.

The request of a turn begins as the request of the turn before: the actions, the instructions, the tasks, and the
conversation so far. The status of each task and the answers that the agent has come at its end. A provider can then
read the start from its prompt cache, which costs less than new input. The cache of `anthropic` is opt-in, and each turn
asks for it, also on a server that `base_url` names. The part that a turn adds to the cache costs more than new input,
and the next turn reads it for much less. The cache keeps a part for five minutes after its last use. When Dagu
[shortens old results](#long-conversations), the start changes, and the next turn writes the cache again.

Dagu has no limit on all tokens of a run or on money. These limits keep a run small:

| What | Limit | What happens at the limit |
| --- | --- | --- |
| Turns in one run | `llm.max_tool_iterations`. The default is 50. | The run fails when a task is still open. |
| Runs of one action | 5 | Dagu refuses the call. |
| Questions to a person | 5 | Dagu refuses the call. |
| Size of one result, or one answer of a person | `llm.observation_max_bytes`. The default is 524288, which is 512 KiB. | The model gets the start of the text and a note that it was cut. |
| Tokens of one request | `llm.max_context_tokens`. The default is 200000. | Dagu [shortens old results](#long-conversations). |

A turn also counts when Dagu refused its calls. The turns before a wait count too.

Cut and shortened text only concerns what the model gets. The logs, the outputs and the input of a person stay complete.

### Long conversations

Once a request had `max_context_tokens` tokens or more, Dagu shortens old results for the rest of the run:

- The newest results stay complete. `observation_keep_recent` tells how many. The default is 20.
- Each older result becomes one line, such as:

```text
turn 1: check → succeeded
```

Dagu does not know how much text a model can read. When a model can read less than the default, set
`max_context_tokens` below its limit, with room for the reply.

A provider can still refuse a request as too long. Dagu then shortens all results, also the newest ones, and sends the
request once more. When that does not help, or there is nothing to shorten, the model has failed, and the next one in
the [list of models](#list-of-models) follows.

The value `0` turns a limit off:

| Key | With the value `0` |
| --- | --- |
| `observation_max_bytes` | The model gets each new result in full. |
| `max_context_tokens` | Dagu shortens results only after a provider refused a request as too long. |
| `observation_keep_recent` | Dagu never shortens old results, also not after a provider refused a request as too long. |

A value below 0 is a validation error, and so is one of these three keys outside the `llm` block of a DAG with
`type: agent`.

## What the run shows

The DAG does not tell in which order the steps ran. So the run records what the agent decided:

- **Tasks**: each task with its status and the reason that the agent gave.
- **Timeline**: each decision, in order.
- **Conversation**: every reply and every result, with the model that wrote a reply and the tokens it used. They belong
  to the step `__agent__`, which Dagu adds to the run. The step also lists the tools that the agent had.

The page of the run in the web UI shows all three. `dagu start` in a terminal prints the timeline while the agent works.
In the REST API, the details of a run have the tasks in `agentTasks` and the timeline in `agentEvents`.

Each entry of the timeline has the number of the turn and one of these kinds:

| Kind | Meaning |
| --- | --- |
| `action` | The agent ran a step. The entry has the status of the step, how many times it has run, when it started and ended, and its child run. |
| `task_status` | The agent changed the status of a task. The entry has the reason. |
| `ask_user` | The agent asked a person. The entry has the question. |
| `rejected` | Dagu refused a call because the tool, its input or the set of calls was not valid. The entry has the reason. Other refusals, such as a sixth run of an action, are only in the conversation. |
| `stalled` | The model replied without a call, although a task was open. |

## Secrets

When a step of the DAG has the key `secrets`, each secret goes only where it is needed
([step scope](103-step-secrets.md#step-scope)):

- **An action** gets only the secrets that its list names.
- **The agent** gets no secret. Its instructions, the descriptions of the tasks and its questions cannot use one.
- **The API key of the model** goes only to the part of Dagu that calls the model. No step has to list it. An action
  gets it only when its own list names it.

A reference to a secret in `llm` or in the `description` of a task is then a validation error. The error names the field
and the secret:

```text
field 'llm.system': the model reads this text, so in an agent DAG with step scope it cannot refer to the secret "GIT_TOKEN"; refer to the secret in an action that lists it
```

When no step has the key, the agent and each action get every secret of the run.

In both cases, Dagu masks the values of all secrets of the run ([Spec 069](069-secrets-providers.md#masking)), also in
the text that it sends to the model.
