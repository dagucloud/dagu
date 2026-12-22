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
- `container` on `agent.run`, and isolation of the agent's process
  (RFC 039).
- Chat steps, conversations, and `ask_user`, which both actions take
  (Spec 114).
- `chat.completion`, DAGs of `type: agent`, and `a2a.send`.

## Guarantees

For a driven provider of `agent.run`, as Spec 091 states today:

- **G1.** A built-in tool that the step does not grant has no effect.
- **G2.** An attempt loads no configuration of the account other than the
  CLI's sign-in, and no setting, rule, or hook of the working directory.
- **G3.** The step gets no secret of the run (Spec 103).
- **G4.** A key or an option that Dagu cannot keep within G1 to G3 is a
  validation error.

The only change to Spec 091 is in G2: an attempt may use the CLI's own
sign-in. The sign-in decides who pays, not what the agent can do. A text
agent and an ACP agent run as Spec 091 states, with G3.

## Design

### In short

- `agent.run` is the governed agent step, and `harness.run` the unmanaged
  one.
- `agent.run` takes the CLI's own sign-in, `prompt_files`, `stdin`,
  `fallback`, and `args`, under G1 to G4.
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
| `fallback` | As in Spec 067. Each entry runs under the step's keys and guarantees, and is checked against them as the step's own provider is. |
| `args` | Options of the CLI, passed as written after the options that Dagu builds (Spec 067). Each adapter declares the options that `args` cannot hold: those that Dagu sets, and those that would grant a tool, a permission, or a configuration (G4). Dagu reads the options by name, as Spec 067 does, and refuses a short option where it cannot tell which option one names. |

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
| An option in `args` that the adapter refuses, or a short option where it refuses them | Validation error that names the option |
| A `fallback` entry whose provider lacks a capability that the step's keys need | Validation error that names the entry and the key |
| The CLI has no sign-in on the host | The attempt fails with `auth_required` and is not retried (Spec 091) |
| A final text that does not match `output_schema` after its correction | The attempt fails with `invalid_json` or `schema_mismatch` |

## Performance

- **Per attempt.** Giving the CLI its sign-in is a few file operations in
  the attempt's configuration. A `fallback` entry runs an attempt only after
  a failed one.
- **Bytes stored.** Unchanged: an `agent.run` attempt already keeps its
  event stream next to its stdout log (Spec 091).
- **Nothing periodic.** No ticker, polling, or scan. No index change and no
  migration.

## Compatibility and rollout

`agent.run` has not shipped, and `harness.run` does not change.

Phases:

1. The CLI's own sign-in for `claude`, and `prompt_files`, `stdin`,
   `fallback`, and `args` for every driven provider.
2. `output_schema` and `system` for every provider, with the typed reply
   of `harness.run`.
3. The CLI's own sign-in for each other driven CLI, as its adapter learns to
   keep G2 with it.

## Security

- On its own sign-in, the CLI holds its credential, and an agent with a tool
  that reads files outside its folder, such as `shell`, can read it. A model
  connection keeps the key out of the attempt (Spec 093). Dagu does not read
  or store the sign-in.
- The options that an adapter refuses in `args` keep G1 and G2. An adapter
  that misses an option weakens them until it follows, as with MCP options
  in Spec 067.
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
- An option in `args` that grants a tool or loads a configuration fails
  validation, and an option that the adapter allows reaches the CLI after
  Dagu's options.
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

## Consequences

- There are two agent actions, and each has a stated reason.
- Each adapter must know how to give its CLI the sign-in without the rest of
  the account's configuration, and which options `args` cannot hold. A CLI
  update that moves the sign-in or adds such an option breaks this until the
  adapter follows. Adapters pin CLI versions (Spec 093).

## Open questions

1. How each driven CLI runs on its own sign-in under G2. `codex` keeps its
   sign-in and its configuration in `CODEX_HOME` (Spec 093). One way links
   only the sign-in file into the attempt's `CODEX_HOME`, so Dagu never reads
   it. Whether the terms of a subscription allow that needs a check
   (Spec 093, Open items). In its own `CODEX_HOME`, a new `codex`
   conversation of an `agent.run` step on its own sign-in also writes the
   only rollout file, so Dagu learns its ID (Spec 114).
2. Whether `agent.run` takes `container`, which needs the tool bridge and the
   relay to reach the container, or leaves isolation to RFC 039.
