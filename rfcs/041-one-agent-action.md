# RFC 041: One Agent Action

- **Status:** Proposed
- **Date:** 2026-12-20
- **Builds on:** Spec 067 (`harness.run` and `with.args`), Spec 091
  (`agent.run`), Spec 093 (model connections), and Spec 103 (step secrets)
- **Used by:** [RFC 040](040-agent-conversations.md) (agent conversations)
- **Affected areas:** `spec` (the action and its `with`), `agentcli` and
  `runtime/builtin/harness` (the configuration and the result of an
  attempt), `service/coordinator` (worker check), `ui` (agent card),
  `specs`, `conformance`, and `docs`

## Summary

Dagu has two actions that run an agent CLI. `harness.run` runs the CLI as
the host's account set it up and gives its stdout. `agent.run` runs it under
one contract for every provider and gives a typed result. `agent.run`
already runs as `harness.run`: the two differ only in their keys and their
defaults.

Make them one action, `agent.run`, and make `harness.run` another name for
it. A step starts with a provider and a prompt and grows by adding keys. No
key needs another action.

By default an attempt runs on the CLI's own sign-in and loads none of the
account's configuration of the CLI. A step then needs no setup in Dagu, and
behaves the same on a laptop, a server, and a worker.

## Problem statement

- A step that starts as `harness.run` and later needs a tool limit, DAG
  tools, or a typed result from the CLI must be rewritten as `agent.run`.
  The rewrite loses:
  - the subscription sign-in: an `agent.run` step of a CLI with a model
    adapter needs a model connection (Spec 093, Open items);
  - `prompt_files`, `stdin`, `fallback`, `args`, and `container`, which
    `agent.run` refuses.
- `agent.run` refuses a key whose capability the provider lacks, even where
  Dagu could provide it. Eight of the twelve driven providers, and every text
  agent, refuse `output_schema`, which any other step takes.
- `harness.run` loads the account's configuration of the CLI: its settings,
  instructions, hooks, plugins, MCP servers, and skills. One DAG behaves
  differently on each host, and an unattended run fires the hooks of a
  person's own setup.
- Two actions mean two contracts, two editor cards, and a choice that the
  author must make before knowing what the step needs.

## Goals

1. One action runs every agent provider. Adding a key never needs another
   action.
2. A step's behavior comes from its YAML and its working directory. Only the
   sign-in comes from the host.
3. A step with a provider and a prompt runs on the CLI's own sign-in, with
   no setup in Dagu.
4. A key means the same for every provider, and works for every provider
   where Dagu can provide it.

## Non-goals

- New features of an agent step, such as conversations (RFC 040), isolation
  (RFC 039), or a tool through which the agent asks a person for help.
- `chat.completion`, DAGs of `type: agent`, and `a2a.send`.
- Changes to `with.args` (Spec 067).

## Guarantees

- **G1.** An attempt of a built-in CLI loads none of the account's
  configuration of the CLI, unless the step sets `user_config: true`.
- **G2.** An agent step gets no secret of the run (Spec 103).
- **G3.** A key that Dagu cannot provide for the step's provider is a
  validation error. Dagu never ignores a key.

## Design

### In short

- `agent.run` is the only agent action. `harness.run` is another name for
  it.
- Its `with` takes the keys of Spec 091 and of Spec 067. `args` holds the
  options of the CLI.
- By default, an attempt runs on the CLI's own sign-in, with none of the
  account's configuration of the CLI, in the step's working directory.
- Every step writes the agent's final text, or its typed result, to stdout.
- `output_schema` and `system` work for every provider.

### What changes

| | `harness.run` today | `agent.run` today | This RFC |
| --- | --- | --- | --- |
| Keys | Spec 067; without `args`, other keys pass as flags | Spec 091 | Both, and `user_config` |
| Sign-in | The CLI's own, or a connection | A connection, for a CLI with an adapter | The CLI's own, or a connection |
| The account's configuration | Loaded, except with a connection | Not loaded | Not loaded, unless `user_config: true` |
| Working directory | The step's | An empty folder, unless a built-in tool is on | The step's |
| Built-in tools | As the account's settings allow | Only those of `tools` | The CLI's default, or those of `tools` |
| Secrets | The run's | None | None |
| stdout | The CLI's stdout | The final text, or the typed result | The final text, or the typed result |
| `output_schema` | stdout must be the JSON value, as on any step | Only for a provider with a schema input | Every provider |

### DAG syntax

```yaml
steps:
  - id: review
    action: agent.run
    with:
      provider: claude
      prompt: List the real defects in the diff of HEAD.
    output: REVIEW

  - id: fix
    action: agent.run
    depends: [review]
    output_schema:
      type: object
      additionalProperties: false
      properties:
        verdict: { type: string, enum: [fixed, gave_up] }
      required: [verdict]
    with:
      provider: claude
      connection: anthropic-team
      model: sonnet
      prompt: "Fix these defects: ${REVIEW}"
      tools:
        builtin:
          read: true
          edit: true
          shell:
            allow: ["make test"]
    repeat_policy:
      repeat: until
      condition: make test
      limit: 5
      on_limit: fail
```

- `review` runs `claude` on its own sign-in, with the tools that the CLI
  allows by default when it runs without a terminal. Its final text is
  `REVIEW`.
- `fix` is the same action with more keys: a model connection, built-in
  tools, and a typed result.

### Keys

The `with` of `agent.run` takes:

- the keys of Spec 091: `prompt`, `system`, `provider`, `connection`,
  `model`, `effort`, `dags`, `tools`, `mcp_servers`, `skills`,
  `max_tool_iterations`, and `max_tool_calls`;
- the keys of Spec 067: `prompt_files`, `stdin`, `fallback`, `args`,
  `managed`, `acp_permission`, `session`, and `session_config`;
- `user_config`, a boolean (see
  [Configuration of an attempt](#configuration-of-an-attempt)).

Each key keeps the meaning of its spec. An unknown key is a validation
error.

- A step may have `container`, with the limits of Spec 067. A key that Dagu
  cannot provide in a container, such as `mcp_servers` today, is refused
  beside it (G3).
- Each `fallback` entry is checked against the keys of the step, as the
  step's own provider is.
- `args` cannot set an option that Dagu sets for the attempt, such as the
  CLI's output format, its configuration directory, or its tools when the
  step has `tools`. Spec 067 refuses such options for model connections,
  MCP servers, and skills today. The same rule covers every option that
  Dagu sets.

### Configuration of an attempt

| The CLI's | Default | Changed by |
| --- | --- | --- |
| Sign-in | Its own sign-in on the host | `connection` |
| Account configuration: settings, instructions, hooks, plugins, MCP servers, and skills | Not loaded | `user_config: true` |
| Working directory | The step's, with the instruction and configuration files in it | `working_dir`, `container` |
| Built-in tools | Its default for a run without a terminal | `tools`, or an option in `args` |
| Secrets | None (Spec 103) | None |

- The working directory's files load as the CLI loads them, such as the
  repository's `AGENTS.md` or `CLAUDE.md` and its project settings. The DAG
  names the working directory, so they keep a step the same on every host.
- `user_config: true` with `connection` is a validation error, since the
  connection's adapter gives the attempt a configuration of its own
  (Spec 093).
- A provider that cannot run on its own sign-in without the account's
  configuration needs `connection` or `user_config: true`. A step with
  neither fails validation, and the error names both.
- An entry of `harnesses` runs with whatever configuration its CLI loads,
  since Dagu does not know where that configuration lives. G1 does not
  cover it.
- `ai.require_connections: true` still requires a connection on every step
  (Spec 093).

### Result

1. stdout is the agent's final text, for every provider, and `output:`
   captures it. For a driven provider, Dagu reads the CLI's event stream and
   keeps it next to the stdout log (Spec 091).
2. With `output_schema`, stdout is the typed result, and each property is an
   output (Spec 091).
3. `tool_calls`, the token counts, and the failure kinds follow Spec 091,
   for each provider that reports them.

### Keys that work for every provider

Dagu provides two keys itself when the CLI has no means for them:

| Key | When the provider lacks the capability |
| --- | --- |
| `output_schema` | Dagu adds the schema to the prompt. The whole final text must be the JSON value, as on any step; Dagu never searches the text for JSON. A text that is not JSON fails with `invalid_json`, and one that does not match fails with `schema_mismatch` (Spec 091). |
| `system` | Dagu puts the text before the prompt. |

Every other key needs its capability (Spec 091, Capabilities). A provider
that lacks it refuses the key (G3).

### `harness.run`

When the loader reads a step with `action: harness.run`:

1. In a config without `args`, each key that Spec 067 passes as a flag
   moves into `args`, in the order in which Spec 067 builds the flags.
2. The step becomes an `agent.run` step.
3. `dagu validate` warns that `harness.run` is now `agent.run`.

The DAG-level `harness:` defaults and the `harnesses:` entries apply to
every agent step.

### Editor and workers

- The editor has one agent card. A field that the provider cannot take is
  disabled, with the reason.
- The coordinator sends a DAG-run with an agent step only to a worker that
  runs `agent.run`, as it does for `agent.run` today.

## Failure behavior

| Event | Result |
| --- | --- |
| An unknown key in `with` | Validation error |
| A key that Dagu cannot provide for the provider, or in a container | Validation error that names the key and the provider |
| `user_config: true` with `connection` | Validation error |
| A provider that needs `connection` or `user_config: true`, with neither | Validation error that names both |
| An option in `args` that Dagu sets for the attempt | Validation error that names the option, as in Spec 067 |
| The CLI has no sign-in on the host | The attempt fails with `auth_required` and is not retried (Spec 091) |
| A final text that is not the JSON value of `output_schema` | The attempt fails with `invalid_json` or `schema_mismatch` |

## Performance

- **Per attempt.** The work of an `agent.run` attempt today: the
  configuration of the attempt, and a read of the CLI's event stream.
- **Bytes stored.** A step that was `harness.run` now keeps the event stream
  of each attempt of a driven provider next to its stdout log, removed with
  the run's logs. It is the size of the agent's transcript: tens of
  kilobytes for a short task, megabytes for a long coding session. Only
  runs with agent steps store it.
- **Nothing periodic.** No ticker, polling, or scan. No index change and no
  migration.

## Compatibility and rollout

`agent.run` has not shipped. `harness.run` has. In the major release that
makes it `agent.run`, a `harness.run` step changes:

| Change | To keep the old behavior |
| --- | --- |
| It loads none of the account's configuration of the CLI. | `user_config: true` |
| It gets no secret. | Move the work that needs the secret to a step of its own (Spec 103). |
| Its stdout is the agent's final text, for a driven provider. | None |
| `args` cannot set an option that Dagu sets, such as the output format. | None |

- `dagu validate` warns on each `harness.run` step that it is now
  `agent.run`, and names these changes.
- A DAG that uses `agent.run` or `user_config` does not load in an earlier
  release.
- A coordinator of this release sends a run with an agent step only to
  workers that run `agent.run`. A run whose matching workers are older waits
  with the existing message that asks to upgrade them.

Phases:

1. One action: the name, the keys, the configuration of an attempt, and the
   result, for each built-in CLI that can run on its own sign-in without the
   account's configuration. Specs 067 and 091 become one spec.
2. `output_schema` and `system` for every provider.
3. One agent card in the editor.

## Security

- An unattended run no longer fires the hooks, or uses the permission
  settings, of the account's configuration of the CLI.
- The working directory's configuration still loads, hooks included. A step
  on code that nobody reviewed runs that code's hooks. Run such a step in a
  container, or in a sandbox of RFC 039.
- A `harness.run` step no longer gets the run's secrets.
- Dagu does not read or store the CLI's own sign-in.

## Verification and acceptance criteria

- A `harness.run` step and the same step written as `agent.run` run the same
  command and give the same result.
- A step with only a provider and a prompt runs on the CLI's own sign-in, and
  a hook in the account's settings does not run. With `user_config: true`,
  it runs.
- A step with `output_schema` on a provider without a schema input publishes
  the typed result when the final text matches, and fails with
  `schema_mismatch` when it does not.
- A key of a `harness.run` step that Spec 067 passes as a flag reaches the
  CLI where it did before.
- An unknown key, `user_config: true` with `connection`, and an option in
  `args` that Dagu sets each fail validation.
- A `harness.run` step gets no secret.

## Alternatives considered

- **Keep two actions.** Two contracts over one runtime. A step that needs one
  more key is rewritten, and loses keys it had.
- **A `mode` key on one action.** The same two contracts under one name.
- **Keep the name `harness.run`.** It has shipped, but `agent.run` says what
  the step does, and the alias keeps every shipped DAG working.
- **Load the account's configuration by default.** A step then behaves as in
  the person's own terminal, but differently on each host, and an unattended
  run fires personal hooks.
- **Load nothing from the working directory either.** It protects a run on
  code that nobody reviewed, but the agent loses the repository's
  instructions, which coding agents need. A container isolates such a run
  better.
- **Refuse `output_schema` without a schema input, as today.** A typed result
  then depends on the provider.

## Consequences

- An author learns one action, and a step grows by keys.
- Dagu must know, for each built-in CLI, how to keep its sign-in without the
  account's configuration. A CLI update that moves either breaks this until
  the adapter follows. Adapters pin CLI versions (Spec 093).
- Shipped `harness.run` steps change behavior in a major release.

## Open questions

1. How each built-in CLI runs on its own sign-in without the account's
   configuration. `codex` keeps both in `CODEX_HOME` (Spec 093). One way
   gives each attempt its own configuration directory with only the sign-in
   file linked in, so Dagu never reads it. Whether the terms of a
   subscription allow that needs a check (Spec 093, Open items).
2. Whether the DAG-level `harness:` defaults and `harnesses:` take names that
   match `agent.run`.
3. Whether an entry of `harnesses` can declare where its configuration lives,
   so that G1 covers it.
