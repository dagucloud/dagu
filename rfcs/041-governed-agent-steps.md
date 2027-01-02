# RFC 041: Governed Agent Steps

- **Status:** Proposed
- **Date:** 2026-12-20
- **Builds on:** Spec 067 (`harness.run`, `with.args`, and typed replies),
  Spec 091 (`agent.run`), Spec 093 (model connections), Spec 103 (step
  secrets), and Spec 114 (agent conversations)
- **Affected areas:** `spec` (the `with` of `agent.run`), `agentcli` and
  `runtime/builtin/harness` (the sign-in, options, and result of an
  attempt), `specs`, `conformance`, and `docs`

## Summary

Dagu has two actions that run an agent CLI. They differ on one axis: who
governs the agent.

- In `agent.run`, Dagu governs it. The agent can do only what the step
  grants: no built-in tool, no configuration of the account or the working
  directory, and no secret, unless the step grants them.
- In `harness.run`, the CLI's own setup governs it: the account's
  configuration, the working directory's configuration, and the options in
  `args`.

`agent.run` also lacks features that have nothing to do with that axis: the
CLI's own sign-in, `prompt_files`, `stdin`, `fallback`, `args`, and
`output_schema` for most providers. An author who needs one of them drops
to `harness.run` and gives up the governed agent. This RFC gives `agent.run`
those features, so the axis is the only reason to pick one action over the
other.

## Problem statement

- An author who needs one of these in an agent step must use `harness.run`,
  where the agent runs under the account's setup and gets the run's secrets:
  - the CLI's own sign-in: an `agent.run` step of a CLI with a model adapter
    needs a model connection (Spec 093, Open items);
  - `prompt_files`, `stdin`, `fallback`, or `args`, which `agent.run`
    refuses.
- Eight of the twelve driven providers, and every text agent, refuse
  `output_schema` in `agent.run`, while `harness.run` asks any agent for a
  typed reply (Spec 067, Typed reply).
- The specs do not state who governs the agent in each action, so an author
  cannot tell which one to pick.

## Goals

1. The only difference between `agent.run` and `harness.run` is who governs
   the agent.
2. No feature that leaves the agent governed needs `harness.run`.
3. An `agent.run` step with a provider and a prompt runs on the CLI's own
   sign-in, with no setup in Dagu.
4. `output_schema` and `system` work for every provider of `agent.run`.

## Non-goals

- Changes to `harness.run`.
- `container` on `agent.run`. RFC 039 isolates the agent's process: a
  sandbox changes where the CLI runs, and G1 to G4 hold there as on the
  host.
- Chat steps, conversations, and `ask_user`, which both actions take
  (Spec 114).
- `chat.completion`, DAGs of `type: agent`, and `a2a.send`.

## Guarantees

For a driven provider of `agent.run`, as Spec 091 states today:

- **G1.** A built-in tool that the step does not grant has no effect.
- **G2.** An attempt loads no configuration of the account other than the
  CLI's sign-in, and no setting, rule, or hook of the working directory.
- **G3.** The step gets no secret of the run (Spec 103).
- **G4.** A key that Dagu cannot keep within G1 to G3 is a validation
  error.

`args` belong to the author. Dagu passes them as written and does not check
them, so an option in `args` can grant what the step's keys do not.

The only change to Spec 091 is in G2: an attempt may use the CLI's own
sign-in. The sign-in decides who pays, not what the agent can do. A text
agent and an ACP agent run as Spec 091 states, with G3.

## Design

### In short

- `agent.run` is the governed agent step, and `harness.run` the unmanaged
  one.
- `agent.run` takes the CLI's own sign-in, `prompt_files`, `stdin`,
  `fallback`, and `args`. Dagu does not check `args`.
- `output_schema` and `system` work for every provider of `agent.run`.
- `harness.run` does not change.

### The axis

| | `agent.run` | `harness.run` |
| --- | --- | --- |
| Who governs the agent | Dagu | The CLI's own setup |
| Built-in tools | Only those of `tools` | As the CLI's setup and `args` allow |
| The account's configuration | Only the sign-in (new), or none with a connection | Loaded, except with a connection |
| Settings, rules, and hooks of the working directory | Not loaded | Loaded as the CLI loads them |
| Folder of a step with no built-in tool | A new, empty folder | The step's working directory |
| Secrets | None | As for any step (Spec 103) |
| Pick it for | Unattended work, untrusted input, and results that a workflow acts on | A person's own setup of the CLI, and a CLI that Dagu does not drive |

Both actions take chat steps, conversations, and `ask_user` (Spec 114), MCP
servers, skills, and model connections.

### DAG syntax

```yaml
steps:
  - id: review
    action: agent.run
    output_schema:
      type: object
      additionalProperties: false
      properties:
        verdict: { type: string, enum: [accept, reject] }
      required: [verdict]
    with:
      provider: claude
      prompt_files: [prompts/review.md]
      stdin: ${DIFF}
      tools:
        builtin: { read: true, search: true }
      fallback:
        - provider: claude
          model: haiku

  - id: tidy
    action: harness.run
    with:
      provider: claude
      prompt: Apply my usual cleanups to the changed files.
```

- `review` is governed. `claude` runs on its own sign-in, reads its prompt
  from a file and the diff from stdin, may read and search and do nothing
  else, gives a typed verdict, and falls back to another model.
- `tidy` is unmanaged. The account's setup of `claude` decides what it may
  do.

### What `agent.run` gains

| Feature | Rule |
| --- | --- |
| The CLI's own sign-in | A step without `connection` runs on the sign-in of the CLI on the host, under G2. A provider that cannot give its CLI the sign-in without the rest of the account's configuration needs `connection`. A step of it without one fails validation, and the error says so. `ai.require_connections: true` still requires a connection (Spec 093). |
| `prompt_files`, `stdin` | As in Spec 067. |
| `fallback` | As in Spec 067. Each entry runs under the step's keys and guarantees, and is checked against them as the step's own provider is. After an attempt that fails with `auth_required`, `rate_limited`, or `error`, the next entry runs. A reply that does not match `output_schema` starts none, since the agent did the task, and neither does a stop or the step's timeout. |
| `args` | Options of the CLI, passed as written, after any subcommand and before the options that Dagu builds. Dagu does not check them: a list of options per CLI would go stale with each CLI release. Where the CLI keeps the last value of a repeated option, Dagu's value wins, such as the output format and the built-in tools. |

### Keys that work for every provider

Dagu provides two keys itself when the CLI has no means for them:

| Key | When the provider lacks the capability |
| --- | --- |
| `output_schema` | Dagu asks for a typed reply as `harness.run` does (Spec 067, Typed reply): the schema ends the prompt, and a final text that does not match gets one correction. A text that still does not match fails with `invalid_json` or `schema_mismatch` (Spec 091). |
| `system` | Dagu puts the text before the prompt. |

Every other key needs its capability (Spec 091, Capabilities).

## Failure behavior

| Event | Result |
| --- | --- |
| A step without `connection` on a provider that cannot use its own sign-in under G2 | Validation error that names `connection` |
| A `fallback` entry whose provider lacks a capability that the step's keys need | Validation error that names the entry and the key |
| The CLI has no sign-in on the host | The attempt fails with `auth_required` and is not retried (Spec 091) |
| A final text that does not match `output_schema` after its correction | The attempt fails with `invalid_json` or `schema_mismatch` |

## Performance

- **Per attempt.** Giving the CLI its sign-in is a few file operations in
  the attempt's configuration. A `fallback` entry runs an attempt only after
  a failed one, and a typed reply runs at most one correction.
- **Bytes stored.** Unchanged: an `agent.run` attempt already keeps its
  event stream next to its stdout log (Spec 091).
- **Nothing periodic.** No ticker, polling, or scan. No index change and no
  migration.

## Compatibility and rollout

`agent.run` has not shipped, and `harness.run` does not change.

Phases:

1. `prompt_files`, `stdin`, `fallback`, and `args`, and `output_schema`
   for every provider with the typed reply of `harness.run`.
2. `system` for every provider.
3. The CLI's own sign-in for `claude` and `codex` (Spec 093, The own sign-in
   with `agent.run`), then for each other driven CLI as its adapter learns to
   keep G2 with it.

## Security

- On its own sign-in, the CLI holds its credential, and an agent with a tool
  that reads files outside its folder, such as `shell`, can read it. A model
  connection keeps the key out of the attempt (Spec 093). Dagu does not read
  or store the sign-in.
- An option in `args` can loosen G1 and G2, such as one that skips the
  CLI's permission checks or loads the account's settings. That is the
  author's choice, and it is visible in the DAG. Dagu does not check it.
- `harness.run` runs with the account's setup and the run's secrets, as
  today. The docs present it as the step for a person's own setup, not for
  unattended work.

## Verification and acceptance criteria

- An `agent.run` step with a provider and a prompt, and no connection, runs
  on the CLI's own sign-in. No setting, hook, or MCP server of the account or
  of the working directory loads, and no built-in tool works.
- A provider that cannot use its own sign-in under G2 fails validation
  without `connection`.
- `prompt_files` and `stdin` reach the CLI as they do in `harness.run`.
- After a failed attempt, the next `fallback` entry runs, with the same
  built-in tools.
- An option in `args` reaches the CLI as written, before Dagu's options.
- A step with `output_schema` on a provider without a schema input
  publishes the typed result when the final text matches, gets one
  correction when it does not, and fails with `schema_mismatch` when the
  correction does not match either.
- A `harness.run` step behaves as before.

## Alternatives considered

- **One action, governed by the CLI's defaults.** The first draft of this
  RFC. An agent then has the CLI's default tools and loads the working
  directory's hooks. That gives up G1 and G2.
- **One action, with a key that hands the agent to the CLI's setup.** One
  key would flip a step's whole security posture. Shipped `harness.run`
  steps would lose the run's secrets, or need an exception to G3.
- **Leave `agent.run` as it is.** Authors keep dropping to `harness.run` for
  a sign-in, a prompt file, stdin, a fallback, or an option, and lose the
  governed agent for it.
- **Refuse `output_schema` without a schema input, as today.** A typed result
  then depends on the provider.
- **Check `args` against a list of options per CLI.** It would keep G1 and G2
  against the author too, but every CLI release can add an option that the
  list misses, and nobody can keep the lists current.

## Consequences

- There are two agent actions, and each has a stated reason.
- Each adapter must know how to give its CLI the sign-in without the rest of
  the account's configuration. A CLI update that moves the sign-in breaks
  this until the adapter follows. Adapters pin CLI versions (Spec 093).
- G1 and G2 hold for the keys of a step, not for its `args`.

## Open questions

1. How each driven CLI runs on its own sign-in under G2. Answered for two, each
   with a configuration folder of the attempt (Spec 093):
   - `claude` finds the sign-in of the user through the variable
     `CLAUDE_SECURESTORAGE_CONFIG_DIR`.
   - `codex` finds it through a link to the user's `auth.json` in the
     attempt's `CODEX_HOME`. In it, a new `codex` conversation also writes
     the only rollout file, so Dagu learns its ID (Spec 114).

   Dagu reads neither sign-in. The other ten CLIs still need a connection.
   Whether the terms of a subscription allow such steps still needs a check.
2. Whether `agent.run` takes `container`, which needs the tool bridge and the
   relay to reach the container. A sandbox of RFC 039 isolates it now
   (Spec 117).
