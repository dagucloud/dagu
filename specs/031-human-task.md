# Spec 031: Human Tasks

A human task is a workflow step that waits for a person. The person reads a prompt, fills in a form if
there is one, and completes the task. The run then goes on, and later steps can use what the person
entered. In YAML, it is a step with `action: human.task`.

## Scope

This spec defines:

- the keys of a `human.task` step, its form and its outputs
- how a person completes a task, or sends the work back
- what the run does while it waits, and after the answer
- the command `dagu human-task`, and the API requests for human tasks

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The statuses of a run | [Spec 013](013-step-run.md#failed-steps-and-run-status) |
| How an MCP client finds an open task | [Spec 021](021-mcp-read-tool.md#steps-that-wait-for-a-person) |
| How an MCP client answers a task | [Spec 036](036-mcp-execute-tool.md#deciding-a-waiting-step) |
| Questions that an AI agent asks a person | [Spec 114](114-agent-conversations.md), and [Spec 032](032-agent-dag.md) for a DAG with `type: agent` |
| Answers in a workflow test | [Spec 101](101-workflow-tests.md#steps-that-wait-for-a-person) |

This spec does not define roles, sign-in or the look of the web UI.

An approval gate, the step key `approval`, is something else. The gate belongs to a step that does work,
and a person approves or rejects the result of that step. A human task is a step of its own that runs
nothing, and it cannot be rejected.

## Which part to read

| You want to | Read |
| --- | --- |
| Write a workflow that asks a person | From [Asking a person](#asking-a-person) to [While a task is open](#while-a-task-is-open) |
| Answer a task | [Answering a task](#answering-a-task) |
| Know what the run does after an answer | [When the run goes on](#when-the-run-goes-on) |
| Answer from a script or a program | From [`dagu human-task`](#dagu-human-task) to [Outdated answers](#outdated-answers) |

## Example

This workflow, in the file `deploy.yaml`, asks a person where a new version goes:

```yaml
steps:
  - id: build
    run: ./build.sh

  - id: review
    depends: build
    action: human.task
    with:
      prompt: Where should version 1.4.0 go?
      form:
        type: object
        properties:
          environment:
            type: string
            enum: [staging, production]
          replicas:
            type: integer
            minimum: 1
            default: 2
        required: [environment]

  - id: deploy
    env:
      TARGET: ${steps.review.outputs.environment}
      REPLICAS: ${steps.review.outputs.replicas}
    run: ./deploy.sh "$TARGET" "$REPLICAS"
```

This command starts a run with the ID `release-1`:

```sh
dagu start --run-id release-1 deploy.yaml
```

After `build`, the run gets the status `waiting`. A person answers in the web UI, or with this command:

```sh
dagu human-task complete --run-id release-1 --step review --input environment=production deploy
```

The run goes on, and `deploy` runs `./deploy.sh production 2`. The value `2` is the default from the form.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG. The DAG name and the run ID identify it.
- **Child run**: a run that a step of another run starts. Any other run is a **root run**.
- **Open task**: a human task that waits for an answer. Its step has the status `waiting`.
- **Complete**: to answer a task, so that the run goes on.
- **Push back**: to send the work back, so that earlier steps run again. The author of the DAG has to allow
  it.
- **Iteration**: a number that tells how often the work of a task was sent back. It is `0` at first, and only
  goes up.
- **Artifact**: a file that Dagu keeps with the run.
- **Worker**: a Dagu process that runs steps on another host.

## Asking a person

The step needs an `id`. The person's answer and the references to the outputs use it, and `name` does not
replace it. `with` takes these keys:

| Key | Type | Meaning |
| --- | --- | --- |
| `prompt` | string | Required. What the person has to do or decide. |
| `form` | map | The values that the person enters. See [Form](#form). Without it, the person only confirms. |
| `artifacts` | list | Files that the person should look at. See [Files to look at](#files-to-look-at). |
| `push_back` | map | Lets the person send the work back. See [Sending the work back](#sending-the-work-back). |

Any other key in `with` is a validation error.

The smallest task only asks for a confirmation:

```yaml
steps:
  - id: maintenance_started
    action: human.task
    with:
      prompt: Confirm that the maintenance has started.
```

### Prompt

The prompt can hold value references, such as `${steps.build.outputs.version}`
([Spec 003](003-value-resolution.md)). Dagu replaces them when the task opens. From then on, the prompt is
fixed. A later change of the DAG file does not change what the person sees.

A reference without a value stays in the prompt as written
([Spec 003](003-value-resolution.md#unresolved-references)). An error while Dagu replaces the references
fails the step, and nobody is asked.

### Files to look at

`artifacts` lists files from the artifacts of the run. The person sees them next to the prompt:

```yaml
steps:
  - id: test
    run: ./run-tests.sh
    stdout:
      artifact: reports/tests.html

  - id: review
    depends: test
    action: human.task
    with:
      prompt: Are the test results good enough for a release?
      artifacts: [reports/tests.html]
```

- Each path is relative to the artifact folder of the run. An absolute path, a path that starts with `~` and
  a path with `..` are validation errors. So are an empty path and a repeated one.
- A path can hold value references, as the prompt can. When the resolved path is empty or breaks the rules
  above, the step fails and nobody is asked.
- The list does not create files, and it does not turn on artifact storage. Another step has to write the
  files ([Spec 051](051-artifact.md)).
- A missing file does not keep the person from answering.

### Other step keys

A human task can have `name`, `description`, `depends`, `working_dir`, `env`, `preconditions` and
`continue_on`. They work as on any step.

**Asking only when needed.** With [`preconditions`](023-preconditions.md), a task can open only in some
runs. When they are not met, the task is `skipped` and nobody is asked. The steps that depend on it are then
skipped too, unless the task has `continue_on: skipped`.

A human task starts no command, so these keys are validation errors, even with an empty value:

| Purpose | Keys |
| --- | --- |
| What a step runs | `run`, `exec`, `command`, `script`, `call`, `type`, `config`, `params`, `llm`, `messages`, `routes`, `value` |
| Shell | `shell`, `shell_args`, `shell_packages` |
| Where a step runs | `container`, `sandbox`, `identity`, `worker_selector` |
| Time limits, failures and repeats | `timeout_sec`, `retry_policy`, `repeat_policy`, `fail_on`, `signal_on_stop`, `wait_for`, `wait_timeout_sec`, `on_wait_timeout` |
| Loops | `foreach`, `parallel` |
| Results | `outputs`, `output`, `output_schema`, `stdout`, `stderr`, `log_output` |
| Other | `approval`, `mail_on_error` |

The `defaults` of a DAG can set some of these keys for all steps. A human task ignores them there. It takes
only `env`, `preconditions` and `continue_on` from `defaults`.

### Root DAG boundary

A human task works only in a root run. So a DAG with a human task can run on its own, also on a worker, but
not as a child run:

- A step that calls such a DAG through `dag.run`, `dag.enqueue` or `parallel` fails before the child run
  starts. Validation does not find this, because the called DAG alone is valid.
- Inside `foreach`, and as a handler of `handler_on`, a human task is a validation error.

To ask a person between the steps of several child runs, put the task into the DAG that calls them.

## Form

`form` describes the values that the person enters. It is a small part of JSON Schema: one object whose
values are text, numbers or booleans. Lists and nested objects are not possible.

| Key | Type | Meaning |
| --- | --- | --- |
| `type` | string | Required. Always `object`. |
| `title`, `description` | string | Texts that the person sees |
| `properties` | map | The values, by name. A name starts with a letter and has only letters, digits and `_`. |
| `required` | list | Names of the values that must be there |
| `additionalProperties` | boolean | `true` also accepts values that `properties` does not name. The default is `false`. |

Each entry of `properties` has a `type`, or a list of choices in `enum` or `oneOf`:

| Key | Meaning |
| --- | --- |
| `type` | `string`, `integer`, `number` or `boolean` |
| `title`, `description` | Texts that the person sees |
| `default` | The value when the person enters none |
| `enum` | The allowed values |
| `oneOf` | The allowed values with a label. Each entry has `const` for the value, and can have `title` and `description`. |
| `minimum`, `maximum` | The limits of a number |
| `minLength`, `maxLength`, `pattern` | The limits of a text, and a regular expression that it must match |

- Dagu fills in the defaults first and checks `required` after that. So a required value with a default is
  never missing.
- Any other key in a form is a validation error. So is a default that breaks the rules of its value, and
  a name in `required` that `properties` does not have.
- A form is taken as written. Dagu does not replace value references in it.
- An open task keeps the form that the DAG had when the run started.

Dagu stores the values as the person entered them and does not mask them. So a form must not ask for a
password or a key.

## What later steps get

Each value of the form becomes an output of the step. A later step reads it with
`${steps.<id>.outputs.<name>}`, and Dagu then runs it after the task, also without `depends`
([Spec 007](007-value-resolution-steps.md#inferred-dependencies)).

| Type of the value | Output |
| --- | --- |
| `string` | The text |
| `integer`, `number`, `boolean` | The value as JSON, such as `3` or `true` |

- **Values that were left out.** An optional value without a default has no output. A reference to it stays in
  the text as written. Give the value a `default` when a later step reads it. An empty text is a valid
  default.
- **Values that the form does not name.** With `additionalProperties: true`, Dagu stores them with the
  answer, but they do not become outputs.
- **Size.** The whole input must fit into the `max_output_size` of the DAG, and so must the outputs.

## When the answer is no

A human task has no answer "no" of its own, and it never gives the run the status `rejected`. The author
decides what a no means:

| After a no | How |
| --- | --- |
| Some steps should not run | [Ask for the decision](#asking-for-the-decision) in the form |
| The work should be done again | [Let the person send it back](#sending-the-work-back) |
| The run should end at once | The person [stops the run](#stopping-the-run) |

### Asking for the decision

The form asks for a decision, and the steps after the task check it:

```yaml
steps:
  - id: review
    action: human.task
    with:
      prompt: Is the report ready to publish?
      form:
        type: object
        properties:
          decision:
            type: string
            enum: [publish, discard]
        required: [decision]

  - id: publish
    preconditions:
      - condition: ${steps.review.outputs.decision}
        expected: publish
    run: ./publish.sh
```

When the person chooses `discard`, Dagu skips `publish`, and the run succeeds.

### Sending the work back

With `push_back`, the person can ask for changes in place of completing the task. The earlier steps run
again with the feedback, and then the task opens again:

```yaml
steps:
  - id: write
    run: |
      if [ -n "$DAG_PUSHBACK_ITERATION" ]; then
        ./revise.sh "$COMMENT"
      else
        ./write.sh
      fi

  - id: review
    depends: write
    action: human.task
    with:
      prompt: Is the report ready to publish?
      push_back:
        rewind_to: write
        form:
          type: object
          properties:
            COMMENT:
              type: string
              title: What should change?
          required: [COMMENT]

  - id: publish
    depends: review
    run: ./publish.sh
```

| Key | Type | Meaning |
| --- | --- | --- |
| `rewind_to` | string | Required. The ID or the name of the step that runs again first. The task must depend on it, directly or through other steps. |
| `form` | map | The feedback that the person enters. The rules of [Form](#form) apply, but `additionalProperties` cannot be `true`. |

Dagu does not replace value references in these keys. In a DAG with `type: agent`, `push_back` is a
validation error.

A person can push back a task each time it opens. Without `push_back`, a task can only be completed.

### Push-back effects

A push-back runs the step of `rewind_to` again, and every step that depends on it, directly or through other
steps. This includes the task. In a DAG with `type: build`, a step that reads an output file of one of these
steps depends on it too. All other steps keep their results.

For the steps that run again:

- **Results.** Their status and their outputs are gone. Human tasks and approvals among them open again, and
  their earlier answers no longer count.
- **Feedback.** Each step gets the feedback as environment variables, one for each value of the form. More
  variables tell the iteration and the earlier output of the step.
  [Spec 017](017-built-in-run-context.md#push-back) defines them, and how large the feedback can be. The
  prompt of the task can use them too. Feedback never becomes an output.
- **Steps with a model.** `harness.run`, `agent.run` and `chat.completion` also add the feedback to their
  request, when the step had run before. The prompt of `agent.run` has the end of its earlier output too,
  except in a conversation ([Spec 091](091-agent-node.md#prompt-of-a-step-that-runs-again)). In any other
  case, read the feedback in the prompt.
- **Child runs.** A step that calls a DAG starts new child runs, even with the same parameters. The earlier
  ones stay in the history, but nobody can act on them any more. One that still waits for a person becomes
  `aborted`. A run that `dag.enqueue` started is independent and goes on.

When the task opens again, Dagu resolves its prompt and its artifact paths again. The run keeps who sent the
work back, when, and with which feedback, for every push-back.

### Stopping the run

A person can end a waiting run without an answer, for example with `dagu stop --run-id=<run-id> <dag>`. The
run and its open tasks become `aborted`, and no later step runs. A retry of the run opens these tasks again.

## While a task is open

The steps that depend on the task wait. All other steps go on. Once only open tasks are left:

- The run gets the status `waiting`, and its process ends. It uses no worker.
- A `dagu start` in the foreground ends with the exit code `0`, or with `1` when another step has failed.

### When nobody answers

A task stays open until someone answers it or stops the run. It has no time limit, no default answer and no
reminder. The time that a run has the status `waiting` does not count toward the `timeout_sec` of the DAG.

### Telling people about a task

Dagu can tell people each time that a run starts to wait:

- The handler `handler_on.wait` runs a command, such as one that posts to a chat. Its variable
  [`DAG_WAITING_STEPS`](017-built-in-run-context.md#status-in-handlers) names all steps that wait at that
  moment, also those that were already open before.
- `mail_on` with `wait` sends a mail ([Spec 002](002-yaml-schema.md#root-fields)).

## Answering a task

### Who can answer

Everyone who can run the DAG can also answer its tasks, in the web UI, through the API and through MCP. The
DAG cannot limit a task to certain people.

The command `dagu human-task` checks no role. Whoever can use it on the files of the Dagu server can answer.

The run records who completed a task or pushed it back: the signed-in user, or the operating system user of
the command. On a server without sign-in, an answer through the API or the web UI has no name.

### Where to see open tasks

- **Web UI.** The page of the run shows each open task with its prompt, its files, its form and the earlier
  push-backs.
- **Command line.** `dagu status --run-id <run-id> <dag>` prints the step ID, the prompt, the files and the
  form of each open task. For a push-back, it prints the step that runs again first, the form for the
  feedback and the iteration.
- **API** and **MCP.** The details of the run have them. See [Reading an open task](#reading-an-open-task)
  and [Spec 021](021-mcp-read-tool.md#steps-that-wait-for-a-person).

### What a person can do

- **Complete the task.** Its step becomes `succeeded`, and later steps can use the values. Dagu checks the
  values against the form first. When they do not fit, nothing changes, and the person can correct them.
- **Push the task back**, when the author allows it. The feedback is checked in the same way.
- **Stop the run**, as in [Stopping the run](#stopping-the-run).

When two people answer at the same moment, only one answer counts. The other person gets an error, unless
both completed the task with the same values.

### Changing an answer

A completed task cannot be completed again with other values. It opens again only when an earlier step runs
again:

- **After the run has ended**, or was stopped, retry a step before the task together with its later steps
  ([Spec 013](013-step-run.md#retrying-from-a-step)). The task itself cannot be retried.
- **While the run waits at a later task**, push that later task back. Its `rewind_to` must be the completed
  task or a step before it.

When no step comes before the task, start a new run.

## When the run goes on

What an answer does depends on the status of the run:

| Status of the run | What happens |
| --- | --- |
| `waiting` | Dagu stores the answer. The run is queued when a step can start now, or when no step waits for a person any more. Otherwise, it keeps waiting. |
| `running`, because other steps still work | The run takes the answer at once and starts the next steps. |
| `queued`, because of an earlier answer | Dagu waits up to seven seconds for the run to start, and then refuses the answer. |
| Ended | The answer is refused. |

The scheduler starts a queued run, so it must be up.

**Several open tasks.** Tasks that do not depend on each other are open at the same time. An answer to one of
them can continue the run while the others stay open:

```yaml
steps:
  - id: security
    action: human.task
    with:
      prompt: Is the change safe?

  - id: schedule
    action: human.task
    with:
      prompt: Is this a good time?

  - id: notify
    depends: security
    run: ./notify.sh

  - id: deploy
    depends: [security, schedule]
    run: ./deploy.sh
```

The answer to `security` lets `notify` run. The run then waits again for `schedule`. Without `notify`, no
step could start after this answer, and the run would keep waiting.

**Steps that do not continue the run.** While another step still waits, two kinds of steps do not continue
the run, although they could start: a step with `inputs` in a DAG with `type: build`, and a step of a DAG with
`type: agent`. A step that is [on hold](118-step-hold.md) cannot start at all, and counts as a step that
waits.

### What a continued run does again

A run that goes on after a wait is still the same run, with the same ID and the DAG as it was at the start.
Later changes of the DAG file have no effect.

- Steps that ended do not run again. A failed step of another branch stays failed and counts for the final
  status. Only a retry runs it again.
- Open tasks stay open, with the same prompt and the same files.
- Dagu checks the preconditions of the DAG again, and `handler_on.init` runs again.
- When the run starts to wait again, `handler_on.wait` runs again too.

### Runs that take an answer only while they wait

These runs refuse an answer while they are `running`:

- a run of a DAG with `type: agent`
- a run on a worker, when the worker or a coordinator has an older version of Dagu that cannot take it
  earlier

A running run also refuses a push-back while a step that would run again is still running. The error names
that step. It refuses one that would run a step of a DAG with `type: build` again.

### Runs that end with an open task

A run can end although a task is still open. The task can then no longer be answered. This happens when:

- someone stops the run, or removes it from the queue
- the process of the run dies
- the run goes on after another answer, but a precondition of the DAG is not met any more, or
  `handler_on.init` fails

A retry of the run opens the task again. When the task had become `aborted`, Dagu resolves its prompt and its
artifact paths again. Values that a person entered in other tasks are kept.

### Runs on workers

A run gives up its worker when it starts to wait. After the answer, any worker that fits the
`worker_selector` of the DAG can continue it, and the values that the person entered are there. The answer
goes to the Dagu server, never to the worker.

## `dagu human-task`

```sh
dagu human-task complete  --run-id <run-id> --step <step-id> [options] <dag>
dagu human-task push-back --run-id <run-id> --step <step-id> [options] <dag>
```

| Option | Meaning |
| --- | --- |
| `--run-id`, `-r` | Required. The run ID. |
| `--step` | Required. The `id` of the step. Its `name` does not work. |
| `--input <name>=<value>` | One value of the form. Repeat it for more values. |
| `--inputs-json <object>` | All values as one JSON object. See [JSON input](#json-input). |
| `--expected-iteration <n>` | Refuse the answer when the task has another iteration. See [Outdated answers](#outdated-answers). |

- Use either `--input` or `--inputs-json`. Without both, the input is empty.
- `--input` turns the text into the type of the form, so `--input replicas=3` gives a number. A value that the
  form does not name stays a text. Everything after the first `=` belongs to the value. The same name twice is
  an error.
- The command works on the files of the Dagu server. It cannot answer through a remote CLI context.

### Output of the command

The command prints one line and exits with `0`:

```text
Completed human task <step>; <what the run does>
Pushed back human task <step> to <target>; <what the run does>
```

| What the run does | Meaning |
| --- | --- |
| `DAG-run queued for resume.` | The run goes on as soon as the scheduler starts it. |
| `the running DAG-run goes on.` | The run was still running, and has taken the answer. |
| `DAG-run remains waiting.` | The answer is stored. The run needs other answers first. |
| `DAG-run was already queued for resume.` | Another answer had queued the run at the same moment. |

When the same answer was given before, the command prints one of these lines. When the run still had to be
queued, the line ends with `; DAG-run queued for resume.`:

```text
Human task <step> was already completed.
Human task <step> was already pushed back to <target>.
```

After an error, the command prints the reason to stderr and nothing to stdout, and exits with another code.
[Refused answers](#refused-answers) lists the reasons.

## API

The paths start with `/api/v1/dag-runs/{name}/{dagRunId}`, with the name of the DAG and the run ID. An MCP
client uses `approve` and `push_back` of `dagu_execute` instead
([Spec 036](036-mcp-execute-tool.md#effect-on-a-human-task)).

### Reading an open task

`GET` on this path returns the run in `dagRunDetails`. Its list `nodes` has an entry for each step. An open
task is an entry with the status `waiting` that has `step.humanTask`:

| Field of the entry | Meaning |
| --- | --- |
| `step.id` | The ID that an answer needs |
| `step.humanTask.prompt` | The prompt |
| `step.humanTask.form` | The form, when there is one |
| `step.humanTask.artifacts` | The artifact paths, when there are any |
| `step.humanTask.pushBack` | `rewindTo` and `form`, when the task can be pushed back |
| `approvalIteration` | The iteration. It is missing before the first push-back. |
| `pushBackHistory` | Each push-back, with `iteration`, `by`, `byId`, `at` and `inputs` |

A completed task has `humanTaskCompletedBy` and `humanTaskCompletedById`. For the local command, the ID is
`os:` and the user ID of the operating system.

### Requests

| Request | Body | Effect |
| --- | --- | --- |
| `POST .../human-tasks/{stepId}/complete` | The values of the form, or `{}` | Completes the task |
| `POST .../human-tasks/{stepId}/push-back` | The feedback, or `{}` | Pushes the task back |
| `POST .../human-tasks/resume` | None | Queues a run whose answer is stored. See [Stored, but not queued](#stored-but-not-queued). |

The first two take the query parameter `expectedIteration`. See [Outdated answers](#outdated-answers).

This request completes the task of the first example:

```text
POST /api/v1/dag-runs/deploy/release-1/human-tasks/review/complete?expectedIteration=0

{"environment": "production"}
```

```json
{
  "dagName": "deploy",
  "dagRunId": "release-1",
  "stepId": "review",
  "alreadyCompleted": false,
  "queued": true,
  "resumeRequested": true,
  "remainingWaitingSteps": 0
}
```

| Field | Meaning |
| --- | --- |
| `alreadyCompleted`, `alreadyPushedBack` | `true` when the same answer was given before |
| `queued` | `true` when this request queued the run |
| `resumeRequested` | `true` when the run goes on, also when it was running or another request had queued it |
| `remainingWaitingSteps` | Only after `complete`: how many steps still wait, also those on [hold](118-step-hold.md) |
| `rewindTo`, `iteration` | Only after `push-back`: the step that runs again first, and the new iteration |

### JSON input

The body of a request, the option `--inputs-json` and `inputs` of the MCP tool follow the same rules:

- The input is one JSON object, with the values of the form directly in it. A name cannot occur twice.
- A value must have the type of the form. The text `"3"` is not an integer.
- A value that the form does not name is an error. With `additionalProperties: true`, it can be any JSON
  value.
- For a task without a form, the object must be empty.

### Refused answers

A refused answer changes nothing. In the API, `message` gives the reason.

| HTTP status | `code` | Reason |
| --- | --- | --- |
| 400 | `bad_request` | The input is not valid JSON, does not fit the form, or is too large. Or the task has no `push_back`. |
| 403 | `forbidden` | The caller cannot run the DAG. |
| 404 | `not_found` | The run does not exist, or it has no human task with this ID. |
| 409 | `conflict` | The task is not open, or the run cannot take an answer now. |
| 409 | `conflict` | The task has another iteration than the expected one. |
| 409 | `conflict` | The task already has a different answer. |
| 413 | `payload_too_large` | The body is larger than 16 MiB. |

In three cases, an error does not mean that nothing changed:

- **The run does not answer in time.** A running run takes the answer itself. When it does not react within a
  few seconds, the API answers `409`, and `message` says that the run has not answered. The run can still take
  the answer, so read it before you try again.
- **The run was stopped just after a push-back was stored.** `message` says so, also with `409`. The steps run
  again when a person retries the run.
- **The answer is stored, but the run is not queued.** See the next section.

### Stored, but not queued

Dagu can store an answer and then fail to queue the run. The API answers `503` with the code
`human_task_resume_failed`, and `details` has `completionStored` or `pushBackStored` with the value `true`.
The command fails with a message that ends with what to do.

The answer is not lost, and the person does not enter it again. Send the same answer again, or send
`resume`. Either one queues the run, and it is never queued twice. The same works when the process that took
the answer died before it could queue the run.

`resume` returns `dagName`, `dagRunId` and `queued`. It answers `409` when the run has no stored answer, or
when no step can start and others still wait for a person.

### Repeated answers

A client can send the same answer again after a lost connection:

- **`complete`** with the same values succeeds again and changes nothing. Other values are a `conflict`.
- **`push-back`** with the same feedback succeeds and changes nothing, until the task opens again. Other
  feedback is a `conflict`. After the task has opened again, the same request is a new push-back.

Dagu compares the values after it has added the defaults. The order of the values does not matter. Later steps
run only once, however often the answer arrives.

### Outdated answers

A task can open again while a person still looks at its earlier version. So a client should send the iteration
that the person saw, as `expectedIteration` or `--expected-iteration`. The first iteration is `0`. When the
task has another one, the answer is refused with a `conflict`.

This also makes a repeated push-back safe, because the second one names an iteration that is over. A repeated
`complete` of a completed task ignores the parameter.

## Dry run

`dagu dry` asks nobody. It checks the preconditions, resolves the prompt and the artifact paths, and marks the
task `succeeded`. The task has no outputs then, not even the defaults of the form.
