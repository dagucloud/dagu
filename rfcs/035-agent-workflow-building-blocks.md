# RFC 035: Building Blocks for Agent Workflows

- **Status:** Proposed
- **Date:** 2026-12-02
- **Affected areas:** `spec` and `ir` (`with.dag_tools` on `harness.run`,
  precondition `message`, step `otherwise`, `run_id` and `if_exists` on
  `dag.run` and `dag.enqueue`), `runtime` (precondition outcome, `otherwise`
  scheduling), `runtime/builtin` (`harness`, `dag`), the RFC 026 MCP
  gateway (DAG tools), `service/frontend` and `ui` (run page), `specs`,
  `conformance`, and `docs`

## Summary

An unattended agent workflow, such as one that reviews and merges pull
requests, needs four things from its orchestrator: actions the agent may
take only through checked paths, a result the workflow can trust, checks
before it acts on that result, and one run per object it works on. Dagu
offers a part of each, and authors write the rest as shell scripts that the
run page cannot show. This RFC adds the missing parts:

1. A harness step offers DAGs to its agent as tools, as `chat.completion`
   does with `with.tools`, under the key `with.dag_tools`. Each call is a
   child run under the step.
2. A harness step's `output_schema` is passed to the provider as its
   structured-output schema, so the author writes it once.
3. A precondition entry carries a message, and a step names the steps that
   run when its preconditions skip it. Those steps read the unmet messages.
4. `dag.run` and `dag.enqueue` accept a run ID chosen by the author, with a
   rule for an ID that already exists.

```text
 today                                 with this RFC
 -----                                 -------------
 dispatcher + review in one DAG        dispatcher --dag.enqueue run_id=pr-N-sha-->
   file.write: 395-line helper           review DAG
   harness.run + deny patterns            harness.run dag_tools: [wait-ci, issue]
     agent runs `bash helper wait ci`       each call: a child run on the page
   decide: 7 checks in shell              merge: 7 preconditions with messages
     hold: labels + reasons in shell        otherwise: [hold] reads the unmet list
   review state in commit statuses        review state: the run with that ID
```

## Problem statement

A maintainer's `contributor-pr-review` DAG shows the problem. It reviews
contributor pull requests with Claude Code, every 15 minutes, one at a
time. Its graph shows six steps. Its YAML has 531 lines, 395 of which are a
bash helper that a `file.write` step writes at the start of each run. The
helper exists because of these gaps:

- **A harness agent cannot call a DAG.** The agent must wait for CI, wait
  for bot reviews, and file follow-up issues only after a check that the
  code exists on `main`. `chat.completion` can offer DAGs as tools (Spec
  059, `with.tools`), and agent DAGs offer their steps (Spec 032). A harness
  step can only pass the provider's own permission flags, such as
  `allowed-tools`, as process arguments (Spec 067). So the DAG lists 25
  deny patterns, from `Bash(git push *+*)` to `Bash(gh api *)`, and routes
  each privileged action through `bash ../pr.sh <command>`. On the run page
  each call is a line inside the agent's log. RFC 026 gives harness steps
  the MCP tools of connections, not DAGs.
- **The structured result is easy to miss and is written twice.** Claude
  Code accepts `--json-schema` and then prints only the matching JSON, even
  when the prompt asks for prose first. `with.json-schema` reaches it today,
  and object-form `output` reads the fields. But a step that also wants
  Dagu's `output_schema` check repeats the schema, once as a JSON string
  for the flag and once as YAML. The first version of this DAG did neither
  and parsed a decision file with `grep`.
- **Checks before an action live in shell.** Before it merges, the DAG
  checks seven things: the agent decided to merge, `auto_merge` is on, the
  risk is low, there are no security findings, the head is the reviewed
  commit, CI passed on it, and the branch merges cleanly. When any fails, it
  holds the PR and posts the reasons. Preconditions already evaluate every
  entry and record `expected "green", got "red"` for each (Spec 023). Three
  pieces are missing: an entry has no message a person reads, no step runs
  because another was skipped by its preconditions, and the unmet entries
  are not data a later step can post.
- **A run has no business identity.** The workflow reviews each PR head
  once, retries a review that was cut off, and gives up after two tries.
  Dag-run IDs are unique per DAG and `dagu start --run-id` accepts one, but
  `dag.run` and `dag.enqueue` always generate the child's ID. So "was this
  head reviewed, is a review running, did the last one fail" is kept outside
  Dagu, here in GitHub commit statuses and a count of them. For the same
  reason the dispatcher and the review share one DAG, and a review of up to
  four hours blocks the 15-minute dispatch that labels other PRs.

## Goals

1. A harness agent calls DAGs as tools under the `chat.completion` tool
   contract, and each call appears as a child run under the step.
2. A harness step declares its result schema once, in `output_schema`.
3. An author names each check before an action, and a step that runs when
   the action is skipped reads which checks failed.
4. A step starts or enqueues a child run under an ID it chooses, and says
   what an existing run with that ID means.
5. DAGs that use none of these fields behave as before.

## Non-goals

- **Replacing provider permission flags.** `allowed-tools` and similar
  options keep working. DAG tools reduce how many an author needs.
- **A new state store.** `state.get` and `state.set` (Spec 068) remain the
  place for values that are not runs.
- **Resuming a harness session in a later step.** [Future
  enhancements](#future-enhancements) describes it.

## Guarantees

- A harness agent starts only the DAGs its step lists, with only the
  parameters the step leaves open.
- A parameter the step supplies cannot be overridden by the agent.
- A step listed in `otherwise` never runs when its owner ran, failed, or
  failed to evaluate a precondition.
- With `if_exists: skip` or `retry_failed`, two steps that choose the same
  run ID never start two runs under it.

## Design

### DAGs as harness tools

```yaml
- id: review
  action: harness.run
  with:
    provider: claude
    prompt: Review pull request ${params.pr} and fix what must be fixed.
    dag_tools:
      - pr-wait-ci
      - pr-wait-bots
      - dag: pr-file-issue
        params:
          repo: ${params.repo}
          pr: ${params.pr}
```

- The key is `dag_tools`, not `tools`. A harness step passes every `with`
  key it does not reserve to the CLI as a flag (`configToFlags`,
  `internal/runtime/builtin/harness/harness.go`), so `with.tools` already
  reaches Claude Code as `--tools`, its choice of built-in tools.
- The contract is Spec 059's `with.tools`. A DAG's declared parameters
  become the tool's JSON Schema, the DAG's name becomes the tool name, the
  arguments reach the child run as one JSON object of strings, and the
  child's declared outputs return as the tool result. A child run that
  fails returns an error result and does not fail the step.
- An object entry fixes parameters, as Spec 032 does for agent DAG steps.
  A fixed parameter does not appear in the schema, and an argument that
  names it is discarded. In the example the agent can file an issue only
  for the PR under review.
- The tools are served by RFC 026's per-step MCP gateway as a server named
  `dagu`, next to the servers of `mcp_servers`. RFC 026's adapters point
  the agent at the gateway and pre-approve its tools, so an author's
  `allowed-tools` covers only the agent's own tools.
- Each call runs as a sub-DAG run of the harness step, as a `chat.completion`
  tool call does. The run page lists the calls under the step with their
  arguments, status, and logs.
- A call returns when its child run ends. The harness step's timeout bounds
  every call, and when the step ends its active child runs are aborted.
- `with.max_dag_tool_calls` limits the calls in one step. It defaults to
  100.
  A call past the limit returns an error result that names the limit.
- RFC 026's approval rule for write tools does not apply. A DAG tool is the
  author's own code, and listing it is the decision to let the agent run
  it. A check belongs inside the tool DAG, as `pr-file-issue` checks that
  each code excerpt exists on `main` before it files anything.
- Providers and placements that RFC 026 refuses for `mcp_servers`, such as
  a harness step in a container, refuse `with.dag_tools` for the same reason.

### Output schema for harness steps

```yaml
- id: review
  action: harness.run
  with:
    provider: claude
    prompt: ...
  output_schema:
    type: object
    required: [decision, head, report]
    properties:
      decision: {type: string, enum: [merge, hold]}
      head: {type: string, pattern: "^[0-9a-f]{40}$"}
      report: {type: string}
```

- When a harness step sets `output_schema` and its provider has a
  structured-output option, Dagu passes the schema to it as compact JSON.
  For Claude Code this is `--json-schema`.
- Dagu still validates stdout and publishes each property as an output,
  as for any step with `output_schema` (Spec 012).
- A provider without such an option runs as today: its stdout must be the
  JSON value.
- A step that sets both `output_schema` and the provider option in `with`,
  such as `with.json-schema`, is refused, since the two could differ.

### Precondition messages and `otherwise`

```yaml
- id: merge
  preconditions:
    - condition: ${steps.review.outputs.decision}
      expected: merge
      message: The review decided to hold.
    - condition: ${params.auto_merge}
      expected: "true"
      message: Automatic merging is off for this run.
    - condition: ./pr.sh ci-passed ${steps.review.outputs.head}
      message: CI has not passed on the reviewed head.
  otherwise: [hold]
  run: ./pr.sh merge ${steps.review.outputs.head}

- id: hold
  env:
    - REASONS: ${steps.merge.unmet}
  run: ./pr.sh hold
```

- A precondition entry takes an optional `message`. When the entry is not
  met, the run page shows the message, and the log keeps the evaluated
  detail, such as `expected "merge", got "hold"`.
- A step skipped by its preconditions exposes `${steps.<id>.unmet}`: a JSON
  array with one string per entry that was not met, in source order. An
  entry without `message` contributes the evaluated detail. This is a step
  property, as `exit_code` is, not a step output, so Spec 023's rule that a
  skipped step publishes no outputs still holds. It resolves to `[]` for a
  step that was not skipped by preconditions.
- `otherwise` lists steps that run only when its owner is skipped by its
  preconditions. Each listed step depends on the owner implicitly and is
  skipped when the owner succeeds, fails, or fails to evaluate a
  precondition. A precondition that cannot be evaluated is an error, not a
  decision, so it does not take the `otherwise` branch.
- A listed step may have its own `depends` and preconditions. It must not
  be listed in more than one `otherwise`, and `otherwise` is refused in
  `type: agent` DAGs, which reject `depends` and router steps for the same
  reason.

### Run IDs for `dag.run` and `dag.enqueue`

```yaml
- id: start_review
  action: dag.enqueue
  with:
    dag: contributor-pr-review
    params:
      pr: ${steps.pick.outputs.pr}
    run_id: pr-${steps.pick.outputs.pr}-${steps.pick.outputs.head}
    if_exists: retry_failed
    max_attempts: 2
```

- `run_id` follows the rules for dag-run IDs: letters, digits, dashes, and
  underscores, within the length limit. An invalid value fails the step
  before anything starts.
- When no run of the target DAG has the ID, the step starts or enqueues one
  under it.
- When one exists, `if_exists` decides:
  - `fail`, the default, fails the step, as `dagu start --run-id` does.
  - `skip` starts nothing. The step succeeds and publishes the existing
    run's ID and status.
  - `retry_failed` retries a failed or aborted run as a new attempt, and
    skips a run that is queued, running, waiting, or succeeded. With
    `max_attempts`, a run that already has that many attempts is skipped.
- The run store already refuses a second run under an existing ID
  (`internal/persis/file/dagrun/store.go`), and backfill relies on that to
  enqueue each slot once. `if_exists` acts on that refusal, so two steps
  that choose the same ID start one run.
- With `parallel`, `run_id` may use `${ITEM}`. Duplicate IDs in one
  expansion fail the step before any run starts.

### The example after this RFC

The dispatcher and the review become two DAGs. The dispatcher lists PRs,
labels those that need no review, and enqueues the oldest ready one under
`pr-<number>-<head>`. The run with that ID is the record that the head was
reviewed, is being reviewed, or failed. The review DAG reads:

```yaml
steps:
  - id: review
    action: harness.run
    with:
      provider: claude
      prompt: ...
      dag_tools:
        - pr-wait-ci
        - pr-wait-bots
        - {dag: pr-file-issue, params: {pr: "${params.pr}"}}
    output_schema: {...}
  - id: merge
    preconditions: [...]   # seven entries, each with a message
    otherwise: [hold]
    run: ./pr.sh merge ${steps.review.outputs.head}
  - id: hold
    env: [{REASONS: "${steps.merge.unmet}"}]
    run: ./pr.sh hold
```

What remains in shell is the GitHub calls each step makes, a few lines each.

## Security

- An agent reads untrusted text, such as pull request bodies, and chooses
  tool arguments. It can start only the listed DAGs, and fixed parameters
  keep it on the object the step names. Checks that must not depend on the
  agent's judgment belong in the tool DAG.
- A tool's child run runs as any child run of the step does, with the same
  user, environment rules, and worker selection.
- The gateway token follows RFC 026: it lasts as long as the step and never
  appears in process arguments.
- `run_id` accepts only the dag-run ID character set, so a key built from
  PR numbers and commit hashes cannot reach a path outside the run store.
- `unmet` carries author-written messages or evaluated values. A value can
  hold text the agent wrote, so it is passed through `env`, as Spec 067
  advises for model output.

## Failure behavior

- **A tool's child run fails or times out.** The agent receives an error
  result and decides what to do. The harness step does not fail.
- **The harness step ends while a tool call runs.** The child run is
  aborted.
- **The `if_exists` lookup cannot read the run store.** The step fails and
  starts nothing, so a read error never causes a duplicate run.
- **A precondition errors.** The owner fails, and its `otherwise` steps are
  skipped.

## Performance

- **DAG tools.** Each call writes one child run: an attempt directory, a
  status file, and logs, a few KB. A call is made by an agent, not on a
  tick, and stops when the step ends. In the example a review makes about
  20 wait calls, so the 10 reviews of a busy day add about 200 small runs.
  An agent that loops on a tool multiplies stored runs by its calls, which
  `max_dag_tool_calls` bounds at 100 per step. Child runs follow the parent's
  history retention, so the count does not grow without bound.
- **Output schema.** No cost. The schema is passed once per step.
- **Precondition messages and `otherwise`.** No I/O. `unmet` adds one short
  array to the skipped step's node status.
- **Run IDs.** One lookup of the given ID per start, the same check the
  run store makes when it creates a run. No history walk, and the cost does
  not grow with stored runs.
- No new ticker, file watcher, polling, or SSE change.

## Compatibility and rollout

- Every field is new and optional. A DAG that uses none behaves as before.
- `dag_tools` and `max_dag_tool_calls` become reserved harness keys. Today
  they would reach the CLI as `--dag-tools` and `--max-dag-tool-calls`;
  no built-in provider has either flag. `with.tools` keeps reaching Claude
  Code as `--tools`.
- An older binary refuses a DAG that uses the new fields, as for any new
  field.
- `unmet` is a new field in node status. An older binary ignores it, so a
  downgrade keeps the run readable.
- A harness step on a worker reaches its tool DAGs through the coordinator,
  as `chat.completion` tool calls do. A worker older than its coordinator
  refuses `with.dag_tools`, naming the field.
- Rollout order, smallest first: the output schema, precondition messages
  and `otherwise`, run IDs, then DAG tools, which follow RFC 026's harness
  milestone.

## Verification and acceptance criteria

- A harness step with `with.dag_tools` offers each listed DAG with a schema
  derived from its parameters, minus the fixed ones. A call runs a child
  run whose outputs return to the agent. An argument for a fixed parameter
  is discarded.
- The run page lists each tool call under the harness step with its
  status and logs.
- A call past `max_dag_tool_calls` returns an error result.
- A Claude harness step with `output_schema` receives `--json-schema`, and
  its outputs are published. Setting both `output_schema` and
  `with.json-schema` is refused at validation.
- A step skipped by preconditions shows each message, exposes `unmet` in
  source order, and runs its `otherwise` steps. A step that succeeds,
  fails, or errors in a precondition skips them.
- `dag.enqueue` with `run_id` and each `if_exists` value behaves as
  described, including two concurrent enqueues of one ID starting one run.
- Conformance tests cover `otherwise`, `unmet`, and `if_exists` at the
  binary level.

## Alternatives considered

- **A shell helper with permission patterns, as today.** It works, and the
  example DAG runs this way. But the checks, waits, and state are invisible
  on the run page, and the deny list grows with every command an agent
  might misuse.
- **An agent DAG (`type: agent`) instead of a harness step.** Its steps are
  already tools. But its loop is Dagu's own model loop over a chat API, not
  a coding agent that edits files and runs tests in a checkout.
- **Shipping helper scripts with a DAG.** A script directory next to the
  YAML would put the helper under version control. It would still be one
  opaque step on the run page.
- **`state.set` with `expected_version` for review identity.** It can keep
  a counter per PR head safely. But the dispatcher still decides in shell,
  and nothing ties the state entry to the run that owns it.
- **A router for the merge checks.** A router branches on one value, so
  seven checks need a step that computes that value first, which is the
  shell helper again.

## Future enhancements

- **Continuing a harness session in a later step.** Claude Code resumes a
  session by ID. A later harness step could continue the session of an
  earlier one, so waiting for CI runs as a Dagu step between agent turns,
  with no process held, instead of a tool call inside one long session.
- **Finding runs by ID prefix.** The run list could filter by a prefix
  such as `pr-4445-`, to show every review of one PR.

## References

- RFC 026: MCP Tools for AI Steps (`rfcs/026-mcp-tools-for-ai-steps.md`)
- Spec 012: Step Outputs (`specs/012-step-outputs.md`)
- Spec 018: Parallel and Foreach (`specs/018-parallel-and-foreach.md`)
- Spec 023: Preconditions (`specs/023-preconditions.md`)
- Spec 032: Agent DAGs (`specs/032-agent-dag.md`)
- Spec 040: Router Route (`specs/040-router-route.md`)
- Spec 059: Chat Completion (`specs/059-chat-completion.md`)
- Spec 067: Harness (`specs/067-harness.md`)
- Spec 068: State (`specs/068-state.md`)
