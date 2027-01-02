# Spec 101: Workflow Tests

`dagu test` checks how a workflow behaves without doing its real work. A test runs the workflow, gives a scripted
result to the steps that would touch a real system, and compares what happened with what the author expects.

## Scope

This spec defines:

- where the test of a workflow is, and which keys it has
- which steps run for real in a test, and how a mock takes the place of the others
- what a test can check
- how a test stays away from real systems and from other runs
- the command `dagu test`, its reports and its exit status
- how `dagu test` writes a test, and updates what a test expects

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| `dagu validate`, which checks DAG files without running them | [Spec 002](002-yaml-schema.md) |
| References such as `${steps.build.outputs.image_tag}` | [Spec 003](003-value-resolution.md), [Spec 007](007-value-resolution-steps.md) |
| The `name` and the `id` of a step | [Spec 009](009-step-reference.md) |
| The named outputs of a step | [Spec 012](012-step-outputs.md) |
| The values that a step can read about its run, such as the trigger and the schedule time | [Spec 017](017-built-in-run-context.md) |
| `parallel` and `foreach` | [Spec 018](018-parallel-and-foreach.md) |
| Preconditions | [Spec 023](023-preconditions.md) |
| Steps that ask a person for input | [Spec 031](031-human-task.md) |
| `repeat_policy` | [Spec 075](075-repeat-policy.md) |
| Which files `dagu test` finds in a namespace | [Spec 102](102-namespaces.md) |

A test cannot:

- test a DAG with `type: build` ([Spec 033](033-build-workflows.md))
- mock a single step in the body of a `foreach` step, or a single item of `foreach` or `parallel`
- send a waiting step back for another try
- set start values for `state` ([Spec 068](068-state.md))
- check the samples and events of a step that repeats without a limit ([Spec 083](083-continuous-runs.md))
- replace an HTTP server or another service, or measure speed

Tests run only from the command line. There is no REST API, web UI or MCP tool for them. This spec does not define
how a test treats a DAG with `type: agent` ([Spec 032](032-agent-dag.md)).

## Goal

A workflow makes many decisions besides running its commands. It skips a step, tries another one again, chooses a
branch from an output, or sends a mail after a failure. An author wants to check these decisions without a real
deploy, and without changing the workflow for the test.

A forgotten mock must never reach a real system. So a test must say for each step with side effects what happens
to it. If it does not, nothing runs.

This workflow builds an image and deploys it:

```yaml
# workflows/release.yaml
steps:
  - id: build
    run: ./build.sh
    outputs:
      - name: image_tag
  - id: deploy
    depends: build
    run: ./deploy.sh "${steps.build.outputs.image_tag}"
```

Its test has two cases:

```yaml
# workflows/release.test.yaml
mocks:
  build:
    outputs:
      image_tag: v1.2.3
  deploy: {}
cases:
  - name: deploys the built image
    expect:
      status: succeeded
      steps:
        deploy:
          called_with:
            run: ./deploy.sh "v1.2.3"
  - name: a failed build stops the deploy
    mocks:
      build:
        exit_code: 1
    expect:
      status: failed
      steps:
        build: failed
        deploy: aborted
```

The mocks take the place of both commands, so no script runs. The first case checks the command that `deploy`
would have run. In the second case, the build fails.

`dagu test workflows/` prints:

```text
PASS   workflows/release.test.yaml: deploys the built image  0.21s
PASS   workflows/release.test.yaml: a failed build stops the deploy  0.17s

Cases: 2 passed
```

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Test file**: a YAML file whose name ends in `.test.yaml` or `.test.yml`.
- **Tested DAG**: the DAG that a test file tests.
- **Case**: one entry of `cases` in a test file. Each case is one run of the tested DAG.
- **Action**: the work of a step, such as its command.
- **Mock**: a part of a test file that says what a step returns instead of running its action.
- **Real step**: a step that a case lists under `real`. Its action runs.
- **Execution**: one run of an action: the first try, a retry or a repetition.
- **Handler**: a step under `handler_on`, which runs at an event such as a failure. What this spec says about a
  step is also true for a handler, unless it says otherwise.
- **Child run**: a run of a DAG that a step of another run starts. Its DAG is a **child DAG**.
- **Base config**: a file with settings that all DAGs of a namespace share.

## Test files

### Where test files live

A test file is in the same folder as the DAG that it tests, and has the same name:

```text
workflows/
  release.yaml
  release.test.yaml
  etl/
    daily.yaml
    daily.test.yaml
```

- `release.test.yaml` and `release.test.yml` both test `release.yaml`. When there is no `release.yaml`, they test
  `release.yml`.
- The key `dag` names another DAG file. A relative path starts at the folder of the test file.
- The convention is one test file for each DAG. Its scenarios are its `cases`.

The tested DAG loads as it does for `dagu start`, with the base config, `defaults` and dotenv files.

### Test files are not DAGs

Dagu never runs a test file as a DAG. The list of DAGs does not show it, and no schedule starts it. `dagu start`
with the name of a test file fails, and the error points to `dagu test`.

A real DAG can have such a name by accident, for example `smoke.test.yaml`. It does not run either:

- `dagu server`, `dagu scheduler` and `dagu start-all` log a warning when they start. They do this for each file
  with such a name that has `steps` and no `cases`.
- `dagu test` reports the file as invalid.

Both messages suggest another name, such as `smoke-test.yaml`.

### Keys of a test file

`cases` holds the cases. Every other key applies to all of them:

| Key | Type | Meaning |
| --- | --- | --- |
| `cases` | list | Required. At least one [case](#keys-of-a-case). |
| `dag` | string | The path of the tested DAG file. The default is the DAG [beside the test file](#where-test-files-live). |
| `params`, `env` | map | [Params and environment variables](#params-and-environment-variables) of the run. |
| `secrets` | map | Test values for [secrets](#secrets). Only a case with a real step needs them. |
| `mocks` | map | A [mock](#mocks) for each step that it names. |
| `default_mock` | map | A mock for the other steps that need one. See [Default mock](#default-mock). |
| `real` | list | The steps whose action runs. See [Real steps](#real-steps). |

An unknown key at any level makes the whole file invalid.

### Keys of a case

| Key | Type | Meaning |
| --- | --- | --- |
| `name` | string | Required. A name that no other case of the file has. |
| `expect` | map | Required. What the case checks. See [Assertions](#assertions). |
| `params`, `env` | map | Added to those of the file. For the same name, the value of the case wins. |
| `mocks` | map | Added to those of the file. For the same step, the mock of the case replaces the whole mock of the file. |
| `default_mock` | map | Replaces the one of the file. |
| `real` | list | Added to the list of the file. |
| `precondition` | string | `met` or `not_met`. Decides the [preconditions](#preconditions) of the DAG that run a command. |
| `trigger`, `scheduled_at` | string | What the run sees as its [trigger and schedule time](#trigger-and-schedule-time). |
| `children` | map | [Mocks for the steps of a child DAG](#mocks-for-the-steps-of-a-child-dag). |

### Step keys

`mocks`, `real` and `expect.steps` name a step by its `name` or its `id`.

They name a handler as `handler_on.<event>`, such as `handler_on.failure`. The events are `init`, `success`,
`failure`, `abort`, `exit` and `wait`. This includes a handler that comes from the base config.

These mistakes make the case invalid:

- a key that no step or handler has. The steps in the body of a `foreach` step and the steps of a child DAG have
  no key here.
- two keys in one map or list that mean the same step, one by `name` and one by `id`

### Params and environment variables

- **`params`** gives values to the params of the DAG, as `dagu start -- name=value` does. A value that
  `dagu start` refuses makes the case invalid. Dagu does not run the `eval` of a param that has a value here.
- **`env`** sets entries of the `env` of the DAG. An entry replaces the one with the same name, or is added at
  the end. Dagu uses the value as written, and replaces no reference in it.

A case also reads the environment of the host, as `dagu start` does. So a DAG with the entry
`TOKEN: ${HOST_TOKEN}` can give another result on another host. To avoid this, set `TOKEN` under `env`.

When the DAG builds a second entry from the first one, such as `AUTH: Bearer ${TOKEN}`, set both. `AUTH` keeps the
value that it got when the DAG loaded.

### Trigger and schedule time

`trigger` sets the value of `context.trigger.type`. It is one of `manual`, `scheduler`, `webhook`, `retry`,
`catchup`, `restart`, `backfill`, `file` and `a2a`. The default is `manual`.

It changes nothing else. A case with `trigger: webhook` has no payload, for example, and one with `trigger: retry`
retries no run. After a wait for a person, the value is `retry`, as in a [real run](017-built-in-run-context.md).

This test is for a DAG with a step that runs only after a restart ([Spec 080](080-restart-policy.md)):

```yaml
# workflows/service.test.yaml
mocks:
  recover: {}
cases:
  - name: a restarted run recovers
    trigger: restart
    expect:
      steps:
        recover: succeeded
  - name: a manual run skips recovery
    expect:
      steps:
        recover: skipped
```

`scheduled_at` gives the run a schedule time, in the same forms as `dagu dry --scheduled-at`. The time can be in
the future. The run then has the schedule time and the window that a run started by hand for this time has.

### Secrets

A test never reads a secret from its provider. So a test file needs no real secret, and the result does not depend
on the secrets of the host.

- **Without a real step**, a case needs no values. A secret without a value gets the placeholder `<secret:NAME>`,
  where `NAME` is its name.
- **With a real step**, a case needs a value under `secrets` for every secret of the DAG, because Dagu cannot
  know which of them the step reads.

The keys of `secrets` are the names of the secrets. A credential that is written as `{ secret: <ref> }` needs a value
too, and its key is its reference, such as `ssh/deploy-key`. SSH connections ([Spec 042](042-ssh-run.md#credentials))
and `registry_auths` ([Spec 103](103-step-secrets.md#credentials-that-no-step-gets)) can have such credentials. Any
other key makes the case invalid.

Dagu masks the test values and the placeholders in logs and reports, as it masks real secrets.

### JSON Schema for editors

`dagu schema test` prints the JSON Schema of test files, so an editor can check and complete them.
`dagu schema test <path>` prints one part of it, such as `cases.expect`.

The schema knows the keys and their types, but not the tested DAG. A file that it accepts can still have an
invalid case, for example with a mock for a step that the DAG does not have.

## What runs in a case

A case uses the same runner as `dagu start`. Dependencies, preconditions, retries, `continue_on`, handlers and the
status of the run work as in a real run. The difference is in the actions of the steps. The first row that fits a
step applies:

| Step | Its action |
| --- | --- |
| Is listed under `real` | Runs. |
| Has a [side-effect-free action](#side-effect-free-actions) | Runs, unless a mock gives it a result. |
| Has a [mock](#mocks), or the case has a [default mock](#default-mock) | Does not run. The step gets the result of the mock. |
| Any other step | The case is invalid, and nothing runs. |

### Side-effect-free actions

These actions only use values of the run, so they run in a test that does not name them:

- `router.route`, also when the step is written with the keys `value` and `routes`
- `outputs.write`
- `log.write`
- `noop`

This way, a test checks the branches and the outputs that the DAG really defines. Every other action counts as one
with side effects, also `wait.duration`, and `decision.evaluate`, which calls a model.

In this DAG, the router chooses a branch from an output:

```yaml
# workflows/change.yaml
steps:
  - id: plan
    run: agent plan
    outputs:
      - name: risk
  - id: route
    depends: plan
    action: router.route
    with:
      value: ${steps.plan.outputs.risk}
      routes:
        high: [review]
        low: [merge]
  - id: review
    run: agent review
  - id: merge
    run: gh pr merge --auto
```

The test sets the output, and the real router does the rest:

```yaml
# workflows/change.test.yaml
default_mock: {}
cases:
  - name: low risk merges without review
    mocks:
      plan:
        outputs:
          risk: low
    expect:
      steps:
        merge: succeeded
        review: skipped
  - name: high risk goes to review
    mocks:
      plan:
        outputs:
          risk: high
    expect:
      steps:
        merge: skipped
        review: succeeded
```

### The fail-closed rule

A case must decide about everything in the DAG that could touch a real system, need a person or never end. When
something is missing, the case is invalid, and no step, handler, precondition or `eval` runs.

| In the DAG | What the case needs |
| --- | --- |
| A step whose action has side effects | A mock, or the step under `real` |
| A step precondition that runs a command | `precondition` in the mock, or the step under `real` |
| A `repeat_policy.condition` that runs a command | `condition` in every result of the mock, or the step under `real` |
| A step with a side-effect-free action that reads an output from a file, with `from: file` | A mock with a result, or the step under `real` |
| A step with a side-effect-free action that repeats without a limit | A mock with a result, or the step under `real` |
| A step in the body of `foreach` with anything from this table | A mock of the `foreach` step |
| A step that waits for values from a person | `review` in the mock, also for a real step |
| A param whose `eval` runs a command | A value under `params` |
| A precondition of the DAG that runs a command | `precondition` in the case |
| A secret, when the case has a real step | A value under [`secrets`](#secrets) |
| Anything from this table in the child DAG of a real step | A mock of the step that calls the child, or [`children`](#mocks-for-the-steps-of-a-child-dag) |

An `eval` runs a command when it has a command substitution, `$(...)` or backticks. A `condition` runs a command when
it has no `expected` beside it. One that only compares values needs nothing from the test.

The rule covers every step, also one that the case would not reach. So it does not matter which branch a case
takes. The report lists everything that is missing at once.

### The fix for an invalid case

An invalid case ends with the YAML that it lacks, ready to paste:

```text
ERROR  workflows/ship.test.yaml: ships
       Param "build_date" is computed by a command.
       Step "deploy" runs ssh.run but has no mock.
       Step "handler_on.failure" runs mail.send but has no mock.
       Add this to the case:
         params:
           build_date: ""
         mocks:
           deploy: {}
           handler_on.failure: {}
```

Missing secrets follow under `Add this to the test file:`, since a case has no key for them.

The values are placeholders that let the case run. Replace them when the case depends on them:

| Missing | Value in the fix |
| --- | --- |
| A mock | `{}`. Each output of the step that Dagu knows before the run is empty: `""`, or `null` for JSON. |
| `precondition` | `met` |
| `condition` | The value that ends the repetition |
| `review` | `approve`, with the first allowed value of each required field, or an empty one. A required input of `approval` gets `TODO`. |
| A param | Its default, or its first `enum` value, or `""` |
| A secret | `""` |

- When the step already has a mock, the fix repeats it with the missing keys.
- A field of a form can need a value that Dagu cannot guess. The fix marks it with
  `# replace with a value the form accepts`, and the case stays invalid until then.
- An output of a mock whose declared `schema` rejects its placeholder is marked with
  `# replace with a value the schema accepts`, and the case stays invalid until then.
- A problem in a child DAG has no fix.

### Real steps

The action of a real step runs as in a real run, and so do its preconditions and its repeat condition. Use this to
test the logic of a step, such as a script that checks a value.

- A mock of a real step can only have `precondition` and `review`. Any other key makes the case invalid.
- `foreach` steps cannot be real.
- A real step that uses a connection ([Spec 107](107-connections.md)) fails, because a test reads no connections.

## Mocks

A mock can have two kinds of keys. **Result keys** say what one execution of the action returns:

| Key | Type | Meaning |
| --- | --- | --- |
| `exit_code` | integer | The exit code. The default is 0. Any other value fails the execution. |
| `stdout`, `stderr` | string | The text that the step writes. The default is no text. |
| `outputs` | map | The [named outputs](#outputs-of-a-mock) of the step. |
| `condition` | string | `met` or `not_met`. Decides the [repeat condition](#repeat-conditions) after this execution. |

Two more keys say what happens around the action, once for the whole step:

| Key | Type | Meaning |
| --- | --- | --- |
| `precondition` | string | `met` or `not_met`. Decides the [preconditions](#preconditions) of the step that run a command. |
| `review` | map | The answer of a person. See [Steps that wait for a person](#steps-that-wait-for-a-person). |

A key that has nothing to decide makes the case invalid, such as `review` on a step that waits for nobody.

### The mock `{}`

A mock with no result key, such as `{}`, still replaces an action with side effects. The step then succeeds and
writes nothing. A step that declares outputs cannot have such a mock, because the mock must
[give them](#outputs-of-a-mock).

On a step with a side-effect-free action, such a mock replaces nothing, and the action runs. To replace it, set a
result key, for example `exit_code: 0`.

A `human.task` step has no action, so its mock cannot have a result key.

### Several executions

A step can run several times, because of `retry_policy` or `repeat_policy`. The key `results` gives one result for
each execution:

```yaml
# workflows/implement.test.yaml
cases:
  - name: a flaky step passes on the third try
    mocks:
      implement:
        results:
          - exit_code: 1
          - exit_code: 1
          - exit_code: 0
    expect:
      status: succeeded
      steps:
        implement:
          status: succeeded
          attempts: 3
```

- The first try takes the first result. Each retry and each repetition takes the next one.
- After the last result, every further execution takes the last one again. A
  [step that repeats without a limit](#steps-that-repeat-without-a-limit) stops instead.
- A mock has either `results` or result keys of its own. `precondition` and `review` stand beside `results`, not
  in it.

### What a mocked step still does

Only the action is replaced. The step starts no process or container, opens no connection and reads no file.
Everything else works as in a real run:

- Retries, `continue_on` and the status of the run react to the exit code.
- The log of the step has `stdout` and `stderr` exactly as written, with no added line break. `output: VAR` takes
  its value from `stdout`.
- Dagu replaces the references in `env`, `with` and `run`. A test can [check the result](#called-with).

### Outputs of a mock

`outputs` gives the named outputs of the step directly. Dagu does not read them from `stdout` or from a file, and
does not check them against an `output_schema`.

Which names a successful result sets depends on the step:

| Step | Names under `outputs` |
| --- | --- |
| Declares its outputs, for example with `outputs`, or with `output_schema` on a `chat.completion` step | Every declared name, and no other |
| Has outputs that are known only in the run: a step that starts child runs, an action from a manifest, or a step that runs a program and has no `outputs` | Any name of letters, digits and `_` that starts with a letter |
| Has no outputs, or no `id` | None |

Anything else makes the case invalid. An execution that fails publishes no outputs.

The kind of the output decides which values it takes:

| Output | Value |
| --- | --- |
| Declared under `outputs` with `type: string`, the default | A YAML string. Write `"3"`, not `3`. |
| Declared under `outputs` with `type: json` | Any YAML value. It becomes JSON. |
| Any other | Any YAML value. A string stays as it is, and another value becomes JSON. |

A declared output that sets `schema` must match its schema ([Spec 012](012-step-outputs.md)). A value that does
not match makes the case invalid.

### Default mock

`default_mock` is a mock for every step that the [fail-closed rule](#the-fail-closed-rule) asks about and that
`mocks` and `real` do not name. With `default_mock: {}`, a step that is added to the DAG later needs no change in
the test.

- It never runs anything real. With `-v`, the report lists the steps that it replaced.
- It cannot set `outputs`. Each output that Dagu knows before the run is empty: `""`, or `null` for `type: json`.
  A step whose run can publish more names gets only these. A result with a nonzero `exit_code` gets none.
  If an output's `schema` rejects its empty value, the case is invalid; mock the step under `mocks` with a value
  the schema accepts. The [fix](#the-fix-for-an-invalid-case) writes that output marked for replacement.
- It answers for steps only. It does not decide about params, secrets, preconditions of the DAG or child DAGs.
- `{}` does not decide about preconditions and repeat conditions that run a command, or about waits that need
  values. For these, give `default_mock` the keys `precondition`, `condition` or `review`, or mock the step.
- A key applies only to the steps that need it. On the others, it is not an error.
- Each step counts its own executions through `results`.

A side-effect-free action keeps running under a default mock, even one with result keys. The exception is a step
that the fail-closed rule asks about because it repeats or reads an output from a file.

## Conditions, repetitions and waits

### Preconditions

A precondition that only compares values works as in a real run. It sees the outputs of the mocks and the params
and `env` of the case.

A precondition that runs a command does not run it. The test decides the outcome:

- `precondition` in a mock decides every such precondition of the step. With `not_met`, the step is skipped.
- `precondition` in a case decides every such precondition of the DAG. With `not_met`, the run is aborted and no
  step starts.

The value is the final outcome, after `negate`. The other preconditions still count: a step with
`precondition: met` is skipped when one that compares values fails. When no precondition runs a command, the key has
nothing to decide, and the case is invalid.

```yaml
# workflows/migrate.test.yaml
default_mock: {}
cases:
  - name: nothing pending skips the migration
    precondition: met
    mocks:
      migrate:
        precondition: not_met
    expect:
      status: succeeded
      steps:
        migrate: skipped
  - name: a release lock aborts the run
    precondition: not_met
    mocks:
      migrate:
        precondition: met
    expect:
      status: aborted
      steps:
        migrate: not_started
```

For a real step, the commands of its preconditions run, unless its mock has `precondition`.

### Repeat conditions

A `repeat_policy.condition` that only compares values works as in a real run.

One that runs a command takes its outcome from `condition` in the result of the last execution. As in a real run,
`while` repeats after `met`, and `until` repeats after `not_met`. This step repeats with `while`:

```yaml
# workflows/poll.test.yaml
cases:
  - name: polls until nothing is pending
    mocks:
      poll:
        results:
          - condition: met
          - condition: met
          - condition: not_met
    expect:
      steps:
        poll:
          attempts: 3
```

A mock with `condition` always replaces the action.

### Steps that repeat without a limit

A step with `repeat_policy` and no `limit` can go on forever in a real run. In a test:

- **A mocked step** runs once for each result and then ends, unless its condition ends it earlier.
- **A step with a side-effect-free action** needs a mock with a result.
- **A real step** goes on until its condition, its `timeout_sec` or the `--timeout` of the test ends it.

A `limit` can also come from a reference, such as `${params.n}`, and turn out to be 0 in the run. Then the same
rules apply. A side-effect-free step without a result now fails the case:

```text
Step "tick": repeat limit 0 leaves the step continuous; mock it with results.
```

### Steps that wait for a person

A `human.task` step and a step with `approval` make the run wait. A test reaches this point as a real run does: the
run gets the status `waiting`, and `handler_on.wait` runs. Then the test answers at once, and the run goes on.

A wait that needs no values is approved automatically. The report shows this with `-v`. A wait needs values when the
form of the `human.task` has a required field without a default, or the `approval` has `required` inputs. Then the
mock needs `review`:

```yaml
# workflows/gate.test.yaml
default_mock: {}
cases:
  - name: an approved release is announced
    mocks:
      announce:
        review:
          decision: approve
          values:
            channel: releases
    expect:
      status: succeeded
  - name: a rejected announcement rejects the run
    mocks:
      announce:
        review:
          decision: reject
    expect:
      status: rejected
      steps:
        announce: rejected
```

| Key | Type | Meaning |
| --- | --- | --- |
| `decision` | string | Required. `approve` or `reject`. |
| `values` | map | The fields of the form, or the inputs that `approval.input` declares. |

- **`human.task`**: only `approve` is possible. The form must accept the `values`. The outputs of the step come
  from them.
- **`approval`**: the action of the step comes first, real or mocked. `reject` ends the step and the run with the
  status `rejected`. Each value is text, and a blank one counts as missing.
- When a step waits several times, each wait gets the same answer.
- `review` in a `default_mock` applies only to waits that need values. The others are still approved
  automatically.

### Pauses between executions

A test does not wait for the intervals of retries and repetitions, or for `delay_sec`. The order and the number of
executions stay the same. No step waits for the conditions of its `wait_for` ([Spec 119](119-wait-for.md)), also a
real one.

A real step keeps its intervals, because they protect the system that it calls. `timeout_sec` works as in a real
run.

### Retries of the whole run

A DAG can have a `retry_policy` of its own, with which the scheduler retries a failed run. In a test, `dagu test`
does this at once, without the interval:

- The trigger of a retry is `retry`, whatever the case has under `trigger`. This also holds for `backfill`, unlike
  in a real backfill.
- The mocks go on with their next result. They do not start again.
- The status, the outputs and the logs that a case checks are those of the last attempt. `attempts` and the
  notifications count every attempt.
- `--timeout` is the limit for all attempts together.

`restart_policy` has no effect. A case ends when its run ends.

## Steps that start other work

### Mocking such a step

| Step | What the mock replaces |
| --- | --- |
| `dag.run`, `dag.enqueue` | The child run |
| A step with `parallel` | All child runs |
| A step with `nodes` ([Spec 089](089-node-targeting.md)) | The runs on all nodes |
| A step with `foreach` | The whole loop: its items, its body and its collected result |

The mock gives the result of the step, not of a single child run or item. `results` also counts the executions of
the step. No child run starts, is queued or is recorded.

On a step with `nodes`, `retry_policy` retries the work of a single node. A mock replaces all nodes at once, so it
gives one result for each start of the step.

A `foreach` step needs no mock when its body has only side-effect-free actions and needs no decision. The loop then
runs over the items of the run, for example from the output of a mocked step.

### Real child runs

A real `dag.run` step, or a real step with `parallel`, starts its child runs in the case. The
[fail-closed rule](#the-fail-closed-rule) applies to the child DAG too. The child gets nothing from the case: no
mocks, no `real`, no `default_mock`, no params that `dag.run` does not pass, and no secrets.

So without `children`, only a child DAG that needs no decision can run. Two more things make the case invalid:

- The name of the child DAG is a reference, or Dagu cannot find the DAG.
- A step of the child DAG waits for a person, with or without values.

A real `dag.enqueue` step puts its child runs in a queue of the case, where nothing runs them.

### Mocks for the steps of a child DAG

With `children`, a case mocks steps of a child DAG and runs the rest. In this file, the first DAG calls the second:

```yaml
# workflows/weekly.yaml
steps:
  - id: call
    action: dag.run
    with:
      dag: child
---
name: child
steps:
  - id: build
    run: ./build-report.sh
    outputs:
      - name: summary
  - id: publish
    depends: build
    action: outputs.write
    with:
      values:
        summary: ${steps.build.outputs.summary}
```

The test replaces only the command in the child DAG:

```yaml
# workflows/weekly.test.yaml
cases:
  - name: the summary of the child reaches the parent
    real: [call]
    children:
      call:
        mocks:
          build:
            outputs:
              summary: v1
    expect:
      status: succeeded
      steps:
        call:
          outputs:
            summary: v1
```

- The key is the `name` or the `id` of the step that calls the child DAG, not the name of the child DAG. The step
  must be a real `dag.run` step.
- An entry has only `mocks` and `real`. They work as in a case, with the steps and handlers of the child DAG.
- Each step with side effects needs an entry in one of them, since a child has no default mock.
- The mocks keep counting their results for the whole case, also when the calling step is retried. Two steps that
  call the same child DAG have separate entries.
- `expect` cannot check a step of a child DAG.

Some child DAGs cannot run this way, and the case is invalid. Mock the calling step instead when:

- the calling step has `parallel` or `nodes`, or is a handler
- the name of the child DAG is a reference
- the child DAG starts child runs itself
- a step of the child DAG waits for a person
- the child DAG has a secret, or a precondition or param of its own that runs a command

## What a case leaves alone

Each case runs in a new temporary folder, the case directory. Dagu removes it when the case ends, unless `--keep` is
set.

A case runs in the `dagu test` process, also when the DAG sets `queue`, `worker_selector` or `disabled`. It does not
see the other runs of the DAG, and they do not see it. So a service can be tested while it runs. The history of the
DAG does not show the test.

| Part of a run | In a test |
| --- | --- |
| History, logs, artifacts, queues, and `state` ([Spec 068](068-state.md)) | In the case directory, also when the DAG sets `log_dir` or `artifacts.dir`. `state` starts empty. |
| Files that `stdout` and `stderr` of a step name | In the case directory. A real step writes them to their usual place, but a real handler does not. |
| Mails of `mail_on` and `mail_on_error` | Not sent. A test can [check them](#notifications). |
| Traces of `otel` | Not sent. |
| Secrets and connections | Not read. See [Secrets](#secrets) and [Real steps](#real-steps). |
| `container` and `ssh` of the DAG, `tools`, `resources`, and a missing `working_dir` | Set up only when the case has a real step. |

So a case without a real step writes nothing to the folder of the DAG, and needs no container runtime or tools on
the host.

A test still reads the DAG file, the base config, dotenv files and file dependencies
([Spec 035](035-file-dependencies.md)) from their usual places.

## Assertions

`expect` says what the case checks. This test is for a DAG that counts the changed files, logs a summary, checks the
files, and sends a mail when it fails:

```yaml
# workflows/report.test.yaml
default_mock: {}
cases:
  - name: a failed check sends one mail
    mocks:
      count:
        outputs:
          files: "3"
      check:
        exit_code: 1
        stderr: 2 files are broken
    expect:
      status: failed
      steps:
        summary:
          stdout:
            contains: 3 files changed
        check:
          status: failed
          stderr:
            matches: '^\d+ files are broken'
        handler_on.exit: succeeded
      notifications:
        - kind: mail_on.failure
          to: [oncall@example.com]
```

| Key | What it checks |
| --- | --- |
| `status` | The status of the run |
| `attempts` | The number of attempts of the run. It is more than 1 only with a `retry_policy` of the DAG. |
| `steps` | Steps, by their [step key](#step-keys) |
| `notifications` | The [mails](#notifications) that the run would have sent |

An entry of `steps` is a status, such as `deploy: aborted`, or a map with one or more of these keys:

| Key | What it checks |
| --- | --- |
| `status` | The status of the step |
| `attempts` | The number of executions of its action |
| `outputs` | Its [named outputs](#outputs) |
| `stdout`, `stderr` | Its [log](#logs) |
| `called_with` | The command, the inputs and the variables that it got. See [Called with](#called-with). |

- A case passes when all assertions hold and the run ends. The report lists every assertion that fails.
- `expect` has at least one assertion. What it does not name is not checked.
- A failed step or run is not an error of the test. It is a result, and a case can expect it.

### Status and attempts

A run ends with `succeeded`, `failed`, `aborted`, `partially_succeeded` or `rejected`. A step can also be `skipped`,
or `not_started` when it never started.

`attempts` of a step is 0 when its action did not run, for example because the step was skipped. It is always 0 for
a `human.task` step.

### Outputs

The type of the expected value decides how it is compared:

| Expected value | Matches when |
| --- | --- |
| A string | The output is exactly this text. |
| An object | The output is a JSON object, and each listed key has a matching value. Other keys are ignored, at every level. |
| A list, a number, a boolean or `null` | The output is JSON with an equal value. Numbers compare by value. |

For an output that is declared with `type: json`, a string also compares as JSON.

An output that the step did not publish does not match. When a step declares its outputs, an assertion on another
name makes the case invalid.

On a mocked step, an output assertion only checks what the test itself wrote. It is useful for real steps and for
side-effect-free actions.

### Logs

`stdout` and `stderr` check the log of the last execution, with secrets masked:

- `contains` is a text that must be somewhere in it.
- `matches` is a regular expression, in RE2 syntax, that must match somewhere in it.

With both keys, both must hold. A step whose action never ran fails the assertion.

### Called with

`called_with` checks what a step got from the workflow, in its last execution. Dagu fills in the params, the outputs
of other steps, the variables and the secrets before it runs the action or uses the mock. So a test can check the
data that flows into a step that never runs.

```yaml
expect:
  steps:
    deploy:
      called_with:
        run: ./deploy.sh "v1.2.3"
        env:
          IMAGE_TAG: v1.2.3
    notify:
      called_with:
        with:
          channel: "#releases"
```

| Key | What it checks | Steps |
| --- | --- | --- |
| `run` | The command or script. A string must be equal. A map has `contains`, `matches` or both, as for [logs](#logs). | Written with `run` |
| `with` | The listed inputs, compared as [outputs](#outputs) are | Written with `action` |
| `env` | The listed environment variables, as exact text | Any |

- **References in `run`.** Dagu replaces its own references, such as `${steps.build.outputs.image_tag}` and
  `${env.NAME}`. `$NAME` and `${NAME}` mostly stay, since the shell replaces them
  ([Spec 006](006-value-resolution-env.md)).
- **A list under `run`** compares as one command on each line.
- **Custom actions.** `with` has the inputs that the step passes, not the keys inside the action.
- **Variables.** `env` can check the variables of the DAG and of the step, the secrets, and the variables that Dagu
  passes from the host.
- **Secrets.** A secret is its test value, or its placeholder when it has none, such as `<secret:API_TOKEN>`. The
  report masks it.
- **No execution.** The assertion fails when the action never ran.

An input or a variable that the step does not have does not match.

`called_with` makes the case invalid on a `human.task` step, a `foreach` step and a step with `nodes`. So does a key
that does not fit the step, such as `run` on a step written with `action`.

### Notifications

`notifications` lists the mails that the run would have sent. An entry has these keys:

| Key | Meaning |
| --- | --- |
| `kind` | Required. `mail_on.failure`, `mail_on.success`, `mail_on.wait` or `mail_on_error`. |
| `step` | The step that failed. Only for `mail_on_error`. |
| `to` | The list of recipients. |

The run must send exactly as many mails as the list has, and each must fit one entry. The order of the mails and of
the recipients does not matter. `notifications: []` checks that the run sends no mail.

## Running tests

```sh
dagu test [options] [<argument>...]
```

| Argument | What runs |
| --- | --- |
| A test file | This file |
| A DAG file, such as `workflows/release.yaml` | The test files beside it, `release.test.yaml` and `release.test.yml` |
| A DAG name, such as `release` | The test files beside the DAG of this name in the DAGs directory |
| A directory | Every test file in it, at any depth. Dagu also [checks its other DAGs](#dags-without-tests). |
| None | The same for the DAGs directory of the configuration |

A name of an existing file or directory is never read as a DAG name.

| Option | Meaning |
| --- | --- |
| `--run <regexp>` | Runs only the cases whose name matches. The expression has RE2 syntax and can match any part of the name. |
| `--timeout <duration>` | The longest time for one case, such as `30s`. The default is `5m`. |
| `--format <format>`, `-f` | The format of the [report](#report): `text`, which is the default, `json` or `junit`. |
| `--keep` | Keeps each case directory and reports its path. |
| `--verbose`, `-v` | Shows more in the text report. |
| `--init` | [Writes a test file](#new-test-file-with---init). |
| `--update` | [Updates what the cases expect](#updating-a-test-with---update). |

- Test files run one after the other, in the order of their paths. Their cases run in the order of the file.
- An invalid file or case does not stop the others.
- A file that several arguments select runs once.
- In a directory, Dagu skips folders whose names start with `.`, and the folders `skills` and `workspaces` at the
  top. It does not follow symbolic links inside the directory.

### DAGs without tests

With a directory, or with no argument, `dagu test` also looks for DAGs that have no test. It loads each of them as
`dagu start` does, but runs nothing. A DAG that does not load is an error. So one command in CI finds broken DAGs,
even those that nobody wrote a test for.

**Which files count as DAGs.** They are the ones that the server would load from the directory:

- YAML files at the top of the directory. With `dag_discovery.recursive`, also those in its folders.
- `dag_discovery.skip_directories` and `dag_discovery.symlinks` apply as for the server.
- A base config is not a DAG, and the folders of another namespace do not count.

Other YAML files in a folder, such as Kubernetes manifests, therefore cause no error by default.

**Child DAGs.** Dagu also loads the child DAGs that these DAGs call, wherever their files are, also when the calling
DAG has a test. It skips a child DAG whose name is a reference, or that has no file. The child DAGs of a tested DAG
in a folder count only when the server would load that DAG.

`--run` and `--update` do not change this check.

### Exit status

| Status | Meaning |
| --- | --- |
| 0 | Every case passed, or none was selected, and every DAG without a test loads. |
| 1 | A case failed. |
| 2 | A case, a test file or a DAG without a test is invalid, or the arguments are wrong. |

When several apply, the highest one counts.

### Wrong arguments

With wrong arguments, no case runs, and the error goes to stderr. Besides an unknown option or a value that an option
does not accept, these are wrong:

- a path that does not exist and is not the name of a DAG either
- a file that is neither a test file nor a DAG file
- a DAG that has no test file. The error gives the `dagu test --init` command that writes one.
- a directory with neither a test file nor a DAG, so that a typing mistake does not pass as a success
- a directory with a file or a folder that Dagu cannot read

### Time limit and interruption

A case that reaches `--timeout` is stopped, as `dagu stop` stops a run. It fails, and its assertions are not
checked.

When `dagu test` is interrupted, it stops the running case, starts no other one, and exits with a status other
than 0.

## Report

The report goes to stdout. It names a file by its path from the current directory, or by its absolute path when the
file is somewhere else. The separator is `/` on every system.

### Text report

```text
ERROR  workflows/migrate.test.yaml: runs pending migrations
       Step "migrate" runs a command but has no mock.
       Step "migrate" has a precondition that runs a command.
       Add this to the case:
         mocks:
           migrate:
             precondition: met
PASS   workflows/release.test.yaml: deploys the built image  0.21s
FAIL   workflows/release.test.yaml: a failed build stops the deploy  0.17s
       Step "deploy": expected status skipped, got aborted.
ERROR  workflows/cleanup.yaml: DAG does not load
       Step "backup": unknown field "depnds". Did you mean "depends"?
COVER  workflows/release.yaml: 1 reached but unasserted

Cases: 1 passed, 1 failed, 1 error
DAGs: 1 does not load, 2 have no tests
```

| Label | Meaning |
| --- | --- |
| `PASS` | The case passed. |
| `FAIL` | The case ran, and the lines below it say what is wrong. |
| `ERROR` | A case or a test file is invalid, or a DAG without a test does not load. |
| `COVER` | The cases leave a part of the DAG unchecked. See [Coverage](#coverage). |

The last lines count the cases, the invalid test files and the DAGs without tests.

With `-v`, a case also shows:

- the steps that the default mock replaced
- the waits that were approved automatically
- the mails that the run would have sent

The text is for people. A program should read the JSON or the JUnit report.

The colors follow the rules of [Spec 002](002-yaml-schema.md#command). A report that goes to a file or a pipe has
none, unless `FORCE_COLOR` or `CLICOLOR_FORCE` asks for them.

### Coverage

After the cases, the report shows the gaps of each tested DAG:

- **Not reached**: no case started the step.
- **Reached but unasserted**: a case started the step, but no case that started it checks it. `deploy: aborted`
  does not count for a step that never started.

`-v` adds the names of the steps:

```text
COVER  workflows/release.yaml: 1 not reached, 1 reached but unasserted
       Not reached: handler_on.failure.
       Reached but unasserted: publish.
```

Gaps are only information, and do not change the exit status. Cases that are invalid or did not finish do not count.
With `--run` and `--update`, the report shows no gaps.

### JSON report

`--format json` writes one JSON object to stdout when all cases have ended:

```json
{
  "cases": [
    {
      "file": "workflows/release.test.yaml",
      "name": "a failed build stops the deploy",
      "result": "fail",
      "duration_ms": 61,
      "failures": [
        { "step": "deploy", "field": "status", "expected": "skipped", "actual": "aborted" }
      ]
    }
  ]
}
```

A field is left out when it has nothing to say.

| Field | Meaning |
| --- | --- |
| `cases` | Every case that ran or is invalid, in order. Always there. |
| `invalid_files` | The test files that are invalid, then the DAGs without a test that do not load. Each has `file` and `errors`. |
| `untested_dags` | The paths of the DAGs without a test that load. |
| `coverage` | The DAGs with a gap. Each has the path `dag`, and the lists `not_reached` and `unasserted`. |

**A case** has `file`, `name` and `result`, and these fields when they apply:

| Field | Meaning |
| --- | --- |
| `result` | `pass`, `fail` or `invalid` |
| `duration_ms` | The time that the case took, in milliseconds. Not for an invalid case. |
| `failures` | What is wrong with a case that failed |
| `errors` | What is wrong with an invalid case |
| `fix`, `file_fix` | The [fix](#the-fix-for-an-invalid-case) for the case and for the test file, as YAML text |
| `default_mocked` | The steps that the default mock applies to |
| `auto_approved` | The steps whose wait was approved automatically |
| `notifications` | The mails that the run would have sent, each with `kind`, `step` and `to` |
| `case_dir` | With `--keep`, the absolute path of the case directory |
| `update`, `update_kept` | With `--update`, [what happened to `expect`](#updating-a-test-with---update) |

A step appears by its `id`, or by its `name` when it has no `id`, and a handler as `handler_on.<event>`.

**A failure** has `field`, and `step` when it is about a step. The step has the name that the case uses for it. The
other two fields depend on `field`:

| `field` | `expected` | `actual` |
| --- | --- | --- |
| `status`, `attempts` | The expected status or number | The actual one |
| `outputs.<name>` | The expected value | The output, when the step published it |
| `stdout.contains`, `stdout.matches`, `stderr.contains`, `stderr.matches` | The text or the expression | Not there |
| `called_with.run`, `called_with.run.contains`, `called_with.run.matches` | The text or the expression | The command or script |
| `called_with.with.<name>`, `called_with.env.<name>` | The expected value | The value, when the step has it |
| `called_with` | Not there | Not there. The action never ran. |
| `notifications` | The expected list | The actual list |
| `timeout` | The time limit, in milliseconds | Not there |
| `limit` | Not there | The limit of a [step that repeats without one](#steps-that-repeat-without-a-limit), as text |
| `error` | Not there | Why the run could not end |

**An error** has `message`, which is its line in the text report, and mostly `source`, which says where the problem
is:

| Problem | `source` |
| --- | --- |
| A key of the test | The path of the key, such as `mocks.build.outputs` or `real[0]` |
| A step | `step <step>` |
| A handler | `handler_on.<event>` |
| A step in the body of `foreach` | `step <step>, body step <body step>` |
| A child DAG | `step <step>, child <DAG name>, ` and then the `source` in the child DAG |
| A precondition of the DAG | `precondition` |
| A param | `param <name>` |
| A secret, or a credential written as `{ secret: <ref> }` | `secret <name>`, or `secret <ref>` |

### JUnit report

`--format junit` writes one JUnit XML document to stdout when all cases have ended. CI systems such as GitHub Actions
and GitLab can show each case from it.

- Each test file is a `testsuite`, and each case a `testcase`.
- A failed case has a `failure`, and an invalid case an `error`. Its `message` is the first line about the problem,
  and its text has all lines of the text report with `-v`. For a case that passed, these lines are in `system-out`.
- An invalid test file, and a DAG without a test that does not load, is a suite with one `testcase` that has an
  `error`.
- Times are in seconds.

DAGs without a test that load, and coverage gaps, are not in this report.

## Writing a test from a run

### New test file with `--init`

`dagu test --init <DAG file>` writes the first test file of a DAG beside it, and prints its path. For the DAG of the
[first example](#goal), it writes:

```yaml
default_mock: {}
cases:
  - name: initial
    expect:
      status: succeeded
      steps:
        build: succeeded
        deploy: succeeded
```

`--init` does not use an earlier run of the DAG. It makes a new one, in which nothing real happens, and writes down
what happened: the status of the run and of every step, the numbers of attempts above 1, and the mails.

- When the default mock is not enough, the file also has the missing entries, with the values of the
  [fix](#the-fix-for-an-invalid-case). A required param without a default gets its first `enum` value, or `""`.
- When a test file for the DAG already exists, the command writes nothing and exits with 2.
- A case can still be invalid, for example because of a value that only the author knows. The command then writes
  the file with `status: succeeded` as the only assertion, reports the problem and exits with 2.
- When the run does not finish, it does the same and exits with 1.

`--init` takes exactly one DAG file. Of the other options, only `--timeout`, `-v` and `--format text` work with it.

### Updating a test with `--update`

After a change to a DAG, `dagu test --update` runs the selected cases and rewrites their `expect` to what happened.
The author then sees the change of behavior as a diff of the test file. The arguments and the other options work as
without `--update`.

It never removes an assertion, and it changes nothing that still holds:

| Assertion | What happens to it |
| --- | --- |
| Status, attempts and notifications | Take the values of the run |
| `outputs`, and `run`, `with` and `env` of `called_with` | Take the values of the run. In an object, only the listed keys change. |
| `contains` and `matches` | Stay as written |
| An output, an input or a variable that the step no longer has | Stays as written |
| A value that holds a [value from the host](#values-from-the-host) | Stays as written |

A step with no assertion gets one, with its status, and with its attempts when there are more than 1.

An assertion that stays as written can still fail. The report and the exit status show the cases with their new
`expect`.

**Changes to the file.** Dagu writes a test file when all its selected cases have run, and only when something
changed. Comments and all other parts of the file stay. Lists and maps in the short form, such as `{ a: 1 }`, can
change to the long form.

A test file that somebody edits meanwhile is not written. Dagu reports this on stderr and exits with at least 1.

**What the report says.** The last line of each case says what happened to its `expect`:

| Text report | `update` in the JSON report | Meaning |
| --- | --- | --- |
| `Expect updated.` | `updated` | The text of `expect` changed. |
| `Expect unchanged.` | `unchanged` | The run changed nothing. |
| `Expect kept because <reason>.` | `kept` | Dagu could not update this case. |

Dagu keeps the `expect` of a case when:

- the case is invalid, or its run did not finish
- the case is written in the short form, or uses a YAML anchor, alias or merge key
- it cannot write the new values without changing another part of the file

### Values from the host

A test file usually goes into a repository. So `--update` does not write a value into it that comes from the
environment of the host, since it can be a password. The assertion stays as written, and the report says what to do:

```text
Step "deploy" variable "TOKEN" kept as written because it holds the value of host variable HOST_TOKEN; set TOKEN under env.
```

Once the case sets `TOKEN` under `env`, the value comes from the test, and `--update` writes it.

In the JSON report, `update_kept` lists these assertions. Each entry has `step`, `field` as in a failure, the host
variables in `variables`, and in `env` the variables that the case can set.

**Which values count.** Dagu looks for the values of these host variables:

- those that the DAG reads, such as `HOST_TOKEN` in `TOKEN: ${HOST_TOKEN}`
- those that the configuration passes to steps with `env_passthrough` or `env_passthrough_prefixes`

For a value that is JSON, each text and number in it counts too. A value with fewer than four characters counts only
when it is the whole value, not when it is a part of a longer one. Variables that Dagu gives to every step, such as
`PATH`, do not count, except `HTTP_PROXY`, `HTTPS_PROXY` and `ALL_PROXY`, in any case, because the URL of a proxy can
include a password. `--update` never writes a variable of the host that Dagu gives to every step into `env` of
`called_with`.

**Masks.** The report masks these values in a failed `outputs` or `called_with` assertion. It does not mask the
recipients of a mail.

**Limits.** Dagu compares the values only. It does not find a value that the workflow changed first, for example by
encoding it. To keep a credential out of a test, declare it under `secrets` in the DAG.

## Invalid test files and cases

An invalid test file runs none of its cases. An invalid case runs none of its steps. The other files and cases still
run, and the exit status is 2.

A **test file** is invalid when:

- it is not YAML with one document that is a map
- a key is unknown, appears twice, or has a value of the wrong type
- `cases` is missing or empty
- a case has no `name` or no `expect`, or two cases have the same name
- the DAG file does not exist, `dag` names a test file, or the DAG does not load
- the DAG has `type: build`

A **case** is invalid when it breaks a rule that the sections above give for its keys, or when a value is not one of
those that its key takes. An example is an unknown status, a negative number of attempts, or a wrong regular
expression. The report names the key by its path, such as `expect.steps.deploy.status`, and lists all errors of the
case.
