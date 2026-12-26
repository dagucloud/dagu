# Spec: Harness Executor

## Status

Partially implemented. [MCP servers](#mcp-servers) is implemented for
`claude`, in a local run and on a worker. `dagu validate` refuses
`mcp_servers` on a step with an attempt of another provider, as Spec 095
[Status](095-mcp-servers.md#status) states.

## Scope

Unlike specs 060-066, `harness` is a built-in Go executor, not a remote
action: it ships in the `dagu` binary and never reaches the network to
resolve itself. Its purpose is to run a third-party AI coding agent CLI
(for example `claude`, `codex`, `aider`, `cursor`, or a custom CLI) as a
subprocess, feeding it a prompt and capturing its output like an ordinary
command step.

This spec covers:

- the `action: harness.run` step shape: exactly one of `with.prompt`
  (inline command/prompt text) or `with.prompt_files` (an ordered array of
  external prompt files), `with.stdin` (optional, piped to the
  process's stdin), `with.provider` (required, selects a built-in CLI
  provider or a custom `harnesses:` entry), and `with.fallback` (an
  ordered list of alternative provider configs tried after the primary
  fails)
- `with.skills`: Agent Skills that Dagu installs into the step's working
  directory before each attempt of a supported built-in CLI provider
- any other `with:` key becomes a CLI flag passed to the provider's
  binary: a boolean `true` becomes a bare flag, a string or number becomes
  `--key value`, and an array repeats `--key` once per element; the
  exception is `mcp_servers`, the MCP servers of the step
- the top-level `harnesses:` block, which defines a named, reusable custom
  provider (`binary`, `prefix_args`, `prompt_mode`, `prompt_flag`,
  `prompt_position`, `flag_style`, `option_flags`) that a step selects via
  `with.provider`, for a CLI the built-in provider catalog does not name
- capturing stdout through a declared `output: NAME` and reading it in a
  downstream step ([Spec 012: Step Outputs](012-step-outputs.md))
- that, unlike the remote actions in specs 060-066, `dagu validate` fully
  resolves and checks a harness step's provider configuration and any
  `harnesses:` definitions it references, since both are local to the DAG
  file and this binary -- the one thing it cannot check is whether the
  configured binary actually exists, since that is a real filesystem/PATH
  lookup deferred to run time
- fallback behavior: when the primary provider's process exits non-zero,
  the step retries with the next entry in `with.fallback`, in order, until
  one succeeds or the list is exhausted; a message naming both providers is
  written to the step's stderr before each retry

This spec also covers the configuration and dispatch failures of
containerized harness execution (a step-level `container:` block on a
`harness.run` step) that are reachable without a working container daemon
or a pulled image -- neither guaranteed in every environment this suite
runs in, so a step's *successful* containerized execution is not itself
covered here.

This spec does not define:

- the behavior of any specific built-in CLI provider (`claude`, `codex`,
  `aider`, and so on) -- none is installed in this conformance
  environment, so this spec exercises only custom `harnesses:` providers,
  which share the same invocation-building and fallback code paths
- a containerized harness step's successful execution (the actual agent CLI
  running inside a real container and producing output), the managed
  OpenCode execution path's successful session, or `type: agent` DAGs' own
  use of a harness step as one of several actions in a decision loop
  ([Spec 032: Agent DAGs](032-agent-dag.md))
- prompt engineering, model behavior, or the semantics of any particular
  agent CLI's own flags
- a successful skill installation, which needs npm registry and GitHub
  access
- the failed check output that a harness step repeating `until` its condition
  is met gets, which [Spec 075: Repeat Policy](075-repeat-policy.md#failed-check-output)
  defines

## Goal

Workflow authors give an AI coding agent CLI a task and capture its output
as an ordinary Dagu step, whether that CLI is one of the built-in provider
names or an arbitrary custom CLI wired in through `harnesses:`.

## Behavior

### Step shape and invocation building

A harness step is written `action: harness.run` with exactly one of
`with.prompt` or `with.prompt_files`. The resulting prompt becomes the step's
command text (equivalent to a `run:` step's command), and `with.stdin`, when set, is piped to the
process's stdin as a separate script body. A built-in CLI provider that does not read stdin
beside its prompt gets `with.stdin` after the prompt and a blank line instead. `with.provider` selects either
a built-in CLI provider name or a name defined under the DAG's top-level
`harnesses:` block; an unknown name fails with `unknown provider`.
`with.chat: true` makes the step a chat step of
[Spec 114](114-agent-conversations.md); it passes to the CLI as no flag, and
a turn that answers a message gets neither the prompt nor `with.stdin` of
the step. `with.conversation` names a conversation of the root DAG-run that
the step continues ([Spec 114](114-agent-conversations.md#conversations-across-steps));
it passes to the CLI as no flag either.

The file form accepts one or more literal paths relative to the authored DAG
directory (not the agent's working directory). Files are read as UTF-8 text
and concatenated in declaration order with exactly two newline characters
between their original contents. The combined text follows normal command
value substitution, without shell command substitution. Empty arrays,
non-string entries, path traversal, absolute paths, and glob patterns are
invalid. A missing, unreadable, non-regular or blank file fails setup before
any provider is invoked. The combined raw file text, including separators,
is limited to 4 MiB; this does not change provider-specific argument limits.
Because files are loaded at runtime, their step-output references do not
infer graph edges. Declare `depends` on referenced producers (or ensure they
are already upstream); a reference to an unavailable predecessor fails setup.
Attempt-only outputs of reusable build steps are rejected, just as for inline
prompts. File reads are confined to the authored directory or materialized
workspace; symlinks cannot redirect a read outside that root.
Local runs always use the authored DAG directory, even when dependencies
are packed from a different working directory. Legacy dotted references
retain their normal JSON environment fallback when no step value is available.
For distributed runs, declare the files under
step-level `dependencies`; the dependency workspace must contain the authored DAG
directory. The worker resolves paths inside the materialized workspace.

For a custom (`harnesses:`-defined) provider, the invocation is built as:

1. `prefix_args`, if any.
2. The prompt and the flags built from the step's other `with:` keys,
   followed by `with.args` ([Arguments](#arguments)), in
   the order `prompt_position` says (`before_flags`, the default, or
   `after_flags`), with the prompt delivered according to `prompt_mode`:
   - `arg`: the prompt is a bare positional argument.
   - `flag`: the prompt follows `prompt_flag` (required only for this
     mode; setting it for any other mode is itself an error).
   - `stdin`: no prompt argument at all; the prompt and `with.stdin` are
     joined with a blank line (either half omitted if empty) and both
     piped to the process's stdin instead.
3. `with.stdin`, when set and `prompt_mode` is not `stdin`, is still piped
   to the process's stdin as a separate stream from the argument-delivered
   prompt.

The input keys `prompt`, `prompt_files` and `stdin`, and executor options `provider`,
`fallback`, `skills`, `managed`, and `args`, do not become CLI flags. Neither does
`mcp_servers`, which [MCP servers](#mcp-servers) describes. Only that
spelling is reserved; `mcp-servers` stays a CLI flag. In a config without
`args`, every other key becomes a flag, a form that
[Arguments](#arguments) deprecates. Such keys are sorted
by key for deterministic ordering. Each key becomes `--key` (or `-key`
when the definition's `flag_style` is `single_dash`) unless
`option_flags` maps that key to a different literal flag token. A boolean
`true` value produces the bare flag with no value (`false` is omitted
entirely); a string, integer, or float value produces `flag value`; an
array value repeats `flag value` once per element.

### Arguments

`with.args` is a list of strings. The CLI gets each string as one argument,
as written: a value reference in it resolves, and nothing splits it or
converts it. The arguments follow the flags that Dagu builds from the other
keys, so they take the place of those flags in the invocation:

```yaml
steps:
  - action: harness.run
    with:
      provider: claude
      model: sonnet
      prompt: Summarize the open issues.
      args: ["--max-turns", "5", "--verbose"]
```

runs `claude -p --model sonnet --max-turns 5 --verbose`, after the arguments
of [Live progress](#live-progress), with
`Summarize the open issues.` on stdin. `claude` reads its prompt from stdin,
then `with.stdin` after a blank line, so a prompt is never read as an
option or a subcommand. With `--input-format` other than `text`, as a key
or in `args`, claude reads `with.stdin` as messages and ignores the
prompt; the prompt then follows `-p`, and `with.stdin` alone is the stdin. `deepseek` reads its launcher options, such as `--patch`, only
before its other options, so for it the arguments come right after the
flags of its launcher options, before the other flags.

A config with `args`, which is the step's `with`, a `fallback` entry, or
the DAG-level `harness:` defaults, holds no option of the CLI beside it.
Its other keys are keys of `harness.run`: `prompt_files`, `provider`,
`fallback`, `skills`, `mcp_servers`, `managed`, `acp_permission`,
`connection`, `model`, `effort`, `session`, `session_config`, `chat`, and
`conversation`,
and in the step's `with` its inputs `prompt` and `stdin`. In a `fallback` entry or
the defaults, `prompt` and `stdin` pass to the CLI as flags, so a config
with `args` there cannot hold them. The rule applies to each config as
written: a step without `args` of its own that takes `args` from the
defaults may still hold keys that pass as flags, which come before the
`args`.

Each of these keys has one meaning in an attempt that has `args`, its own or
one that it takes from the defaults:

- `connection` names a model connection
  ([Spec 093](093-model-connections.md#keys)). An entry of `harnesses` has
  no model adapter, so it cannot take it.
- `session` and `session_config` are options of an ACP agent. Another
  provider cannot take them.
- `model` and `effort` pass to a built-in CLI as `--model` and `--effort`,
  or through its adapter beside `connection`. An entry of `harnesses`
  passes them only through its `option_flags`, so an entry that maps no
  flag for one cannot take it.

A step's own `args` replaces the `args` of the defaults, and its other keys
merge with the defaults one by one, as before. A built-in CLI still gets
the options that Dagu passes it by default, such as `--skip-git-repo-check`
of `codex`, which `args` cannot turn off. An `opencode` attempt with `args`
that are not empty runs the CLI, not the managed server, as with any other
option that only the CLI takes. A remote ACP agent takes no `args`.

Without `args`, every key that is not a key of `harness.run` passes to the
CLI as a flag, as [Step shape and invocation
building](#step-shape-and-invocation-building) states, and so does each
key of `harness.run` above that the provider cannot take beside `args`.
That form is deprecated, and a later major version removes it. `dagu
validate` warns about each such key, in a step, a `fallback` entry, and the
defaults, judged by the provider of the attempt: its own, or that of the
defaults for a step that names none. A key that an attempt holds beside
`args` of the defaults fails the load instead. For a built-in CLI, the
warning names the flag to pass in `args`:
`Step "review": with.max_turns is deprecated. Pass "--max-turns" in args.`
For `model` or `effort` on an entry of `harnesses`, it names
`option_flags` as well. A key whose value is `false` passes no option, so
the warning says to leave it out of `args`, or that `args` cannot turn it
off when it turns off an option that the CLI gets by default. A key that
the managed server of `opencode` takes, such as `agent`, gets no warning in
an attempt whose `managed` is not `false`, since `args` has no form for it.
No warning prints a value.

### Typed reply

A `harness.run` step with `output_schema` asks for its reply in that shape:

- The prompt of each attempt ends with a `## Reply Format` section, which
  holds the schema as one line of JSON.
- A reply that is one JSON value, with nothing around it but one code fence or
  a `</think>` block before it, and that matches the schema is the reply of
  the step. Its stdout then holds the JSON alone.
- Any other reply gets one correction: Dagu runs the CLI of the attempt once
  more, with the same options. The prompt holds the rejected reply, the
  reason, and the schema. It does not hold the prompt or `with.stdin` of the
  step, so the agent does not repeat the task, and the run has no
  `mcp_servers`. In a step with `conversation`, the correction is a turn of
  that conversation. A line in the step's stderr says why the reply was
  rejected.
- When the correction fails or gives no match, the step's stdout holds the
  first reply, and the step fails as it does for any stdout that does not
  match `output_schema`. This starts no `fallback` attempt, since the agent
  did the task.
- A reply above 1 MiB is not read, and one above 64 KiB gets no correction.
  The check of `output_schema` alone decides on them.

An attempt whose CLI writes JSON of its own form to stdout gets neither the
section nor a correction, and its stdout must match the schema as it is. That
is an attempt with an option named `json`, `json-schema`, or `output-schema`,
or with an option whose value is `json`, `jsonl`, or `stream-json`, such as
`--output-format json`. The `prefix_args` of a `harnesses:` entry count too.

### Model output in shell commands

Dagu does not escape values inserted into a shell command (Spec 003), and a
model's reply can carry whatever text the model read. So a command step whose
shell-parsed text inserts the output of a `harness.run`, `chat.completion`, or
agent step produces a non-fatal validation warning naming its DAG, step, and
reference.

A reference that reads a step's exit code or log path does not warn, and neither
does an escaped reference. A field that the step's `output_schema` declares with
`enum`, or as `boolean`, `integer`, or `number`, does not warn, because validation
limits its values. The warning is reported the same way as a working-directory
warning.

The fix is to pass the value through step `env` and read it from the environment.
How to read it safely depends on what runs the command: Dagu leaves `"$NAME"` to a
POSIX or Nix shell on the local host, but writes it into the text in other cases
(Spec 003), such as a container with a shell, where `"$(printenv NAME)"` reads it
safely.

### Working-directory warnings

A harness step without an explicitly configured working directory produces a
non-fatal validation warning identifying its DAG and step. This includes steps
inside `foreach` bodies, lifecycle handlers, and local DAG documents.

- For host execution, a step `working_dir`, a root `working_dir` (including an
  inherited base configuration), or an explicitly configured default satisfies
  the check. Automatically selected manifest or run directories do not.
- For container execution, the effective container configuration must declare
  `working_dir` to suppress the warning. A step container takes precedence over
  the root container. A host working directory does not set the agent's directory
  inside the container; the check also applies to `container.exec`.
- Relative paths and runtime expressions count as configuration. Validation does
  not check directory existence or change directory resolution or creation.

`dagu validate` prints the warning and exits successfully when there are no
errors. The spec API returns warnings separately from errors, and the DAG
editor displays them without blocking saves or execution. Warnings are transient
and do not change retry behavior.

For example, configure the workspace once for host harness steps:

```yaml
working_dir: ./repo
steps:
  - id: review
    action: harness.run
    with:
      provider: claude
      prompt: Review this repository.
```

For a containerized step, set `container.working_dir: /repo` and mount the intended
repository there using the existing container volume configuration.

### Containerized execution

A step-level `container:` block runs the resolved provider's binary inside
an image-created container, using that binary as its entrypoint. The
process in a container reads the same standard input as on the host, which
ends after its last byte.
`dagu validate` checks the general harness configuration. The following
container-specific restrictions are checked at runtime:

- `container.name` is rejected for image-mode harness steps. Running inside
  an existing container uses `container.exec`.
- `provider: opencode` with `managed: true` fails with `harness: managed
  OpenCode is not supported inside containers`.

### Fallback

`with.fallback` is an array of provider configs (each shaped like the
step's own `provider` plus flags), tried in order after the primary
config's process exits non-zero. Before each retry, the step's stderr
receives a line naming both the failed and the next provider (`harness:
attempt <n>/<total> with <name> failed; trying fallback <n+1>/<total> with
<name>`). The step succeeds as a whole the moment any config succeeds, and
that config's stdout becomes the step's stdout; each earlier attempt's own
stderr remains part of the step's stderr. If every config fails, the step
fails with the last config's own error.

### Skills

`with.skills` is an array. An item is either a skill name, which names a skill
of the skills directory ([Spec 096](096-skills.md)), or a `{source, name}`
entry, which names a skill from GitHub. `source` is a GitHub `owner/repo`,
optionally followed by `@<tag>` or `@<full 40-character commit SHA>`. `name`
is a lowercase skill name of at most 64 characters. A name is unique within
the step, whichever kind its item is. Skills are declared on the step only,
not on a `with.fallback` entry or in DAG-level `harness:` defaults. An
explicit empty list clears skills that a handler would otherwise inherit. A
handler that a DAG writes with its own list replaces the inherited list,
names included.

`with.skills` may instead be a variable reference such as
`skills: ${params.skills}` whose value is a JSON-encoded array of the same
items, so one reusable DAG can take its skills from its caller. The value is
validated when the step runs, before the provider is invoked, and `[]` means
no skills. Its items must be `{source, name}` objects; a skill of the skills
directory is named only in a literal list, and a name string in a variable's
value is refused. At load, such a step is assumed to need skills from GitHub: Dagu
infers Node.js for the DAG and applies the host-local check; the duplicate
and one-source-per-name checks run against the resolved value of the step
only.

A variable value moves the choice of GitHub skill sources to whoever supplies
the parameter, so a DAG that forwards an untrusted parameter into
`with.skills` lets that caller choose which skill content the agent loads.
Forward only trusted parameters. Concurrent runs, and steps of one DAG
that share a working directory, naming one skill from different sources are
not detected, as for literal sources of different DAGs, and a
publication interrupted before its ownership record is written needs a manual
cleanup of the skill directory.

Within a DAG, a skill name has one source, checked at load for literal lists
only: a skill of the skills directory and
a skill from GitHub, or two different GitHub sources, cannot share a name.

`dagu validate` reads each named skill of the skills directory as `chat.completion`
does ([Spec 090](090-agent-tools.md#skill-errors)): a skill that does not
exist or breaks the format of Spec 096 is refused, and so are skills above the
limits of a step. The run records the name, description and hash of each,
and a step on a worker gets their files as
[Spec 091](091-agent-node.md#the-contract) states.

Every provider a step with skills may run, fallbacks included, must run on the
host or in a sandbox: not in a container, not on a node target, not as a remote
ACP agent, and not as managed OpenCode. An `opencode` step that does not set
`managed: true` runs the local CLI. A skill of the skills directory works with
any such provider, an entry of `harnesses` included. A skill from GitHub also
needs one of the built-in CLI providers `amp`, `claude`, `cline`, `codex`,
`copilot`, `cursor`, `droid`, `gemini`, `goose`, `kilo`, `kiro`, `opencode`,
`pi` or `qwen`. When skills are declared, `with.cd` (codex), `with.workspace`
(cursor) and `with.cwd` (omp) must name the step's working directory, and
`args` cannot hold `--cd`, `--workspace` or `--cwd` of those CLIs, or a short
option, such as `-C`, since Dagu cannot tell which option a short option names.

Before each provider attempt, Dagu puts every skill in the step's working
directory, under the skills folder of a project folder: the folder where the
skills installer puts skills for the attempt's CLI (for example
`.claude/skills/<name>`), or `.agents/skills/<name>` for a provider that has
none. Dagu reads a skill of the skills directory as it is at that moment and
copies its whole folder. A file with an execute bit keeps it in the copy, so
the agent can run a script of the skill directly. Dagu installs a skill from
GitHub with the skills installer. A lockfile in the `dagu` binary pins the
installer and every package it loads; npm installs them once per tools
directory and checks each against its integrity hash. Dagu then publishes the
complete skill directory. A tag is fetched as `refs/tags/<tag>`, never as a
branch of the same name, and a commit must match the fetched commit exactly. A
source without a revision uses the repository's default branch.

An existing skill directory with identical contents is reused. The comparison
ignores directories named `__pycache__` or `__pypackages__`, which running a
skill can create. For a skill from GitHub, it also ignores the other entries
that the installer never copies: files named `metadata.json` and directories
named `.git`. A directory that Dagu published earlier, and that has not
changed since, is replaced with the new contents. Any other existing directory
is left in place and the step fails. A directory Dagu published from the same
full commit SHA with the same installer, unchanged since, is reused without
installing again, so it needs no network. The prompt of each attempt ends with
a line that asks the agent to load the skills, and names each skill with the
absolute path of the `SKILL.md` of its copy, so an agent without its own skill
discovery can read it.

npm and the installer receive only the host, proxy, certificate and npm
settings of the step's environment, not workflow variables or secrets. Unless
the DAG declares `nodejs/node` among its `tools`, Dagu adds Node.js for the
installer and puts it on the `PATH` of the steps that declare skills from
GitHub only.

A step in a sandbox gets its skills in a folder of the attempt, not in the
working directory, as [Spec 117](117-sandbox.md#agents) defines.

### MCP servers

`with.mcp_servers` names MCP servers, as
[Spec 095](095-mcp-servers.md#one-key) states. Dagu points the CLI of each
attempt at the MCP gateway of that attempt through the CLI's adapter
([Spec 095](095-mcp-servers.md#clis)). The arguments of a `claude`
attempt start with `--strict-mcp-config`, `--mcp-config` with the file of
the attempt, and `--allowedTools` with the rule
`mcp__dagu_gateway__<tool>` of each tool that the gateway offers, as for
`agent.run` ([Spec 091](091-agent-node.md#flags-of-the-claude-provider)).

Only the step itself takes `mcp_servers`. `dagu validate` refuses it in a
`fallback` entry, and in DAG-level `harness:` defaults or a base config
that a harness step or handler of the DAG inherits. Defaults that no such
step runs are not refused.

The step fails before its first attempt starts when:

- an attempt of the step, `fallback` entries included, runs a provider
  without an MCP adapter, or a remote ACP agent
- an ACP agent of the step does not advertise HTTP MCP support
  (`mcpCapabilities.http`) when its session starts, or ends its turn
  without a request to the gateway with the secret of the attempt
- the step runs in a container
- an option of an attempt names a setting of the CLI's MCP servers or tool
  permissions. Dagu reads the options of the step, of each `fallback`
  entry, and of DAG-level `harness:` defaults, each as the flag that
  `option_flags` maps it to. It drops leading dashes and any `=` with what
  follows, and compares the rest without case, `-`, or `_`. For `claude`,
  the refused names are `mcpconfig`, `strictmcpconfig`, `allowedtools`,
  `disallowedtools`, and `permissionprompttool`. A bare `--` is refused
  too, since it ends the options of the CLI. Dagu reads each long option
  in `args` by its name the same way, and refuses each short option, such
  as `-c`, of a CLI that refuses any name, since it cannot tell which
  setting a short option names. The error asks for the long form.
- a string value of an option of an attempt other than `args`, or a string
  in its list, starts with `-`, or the prompt does for a CLI that takes it
  as an argument, since the CLI can read it as an option of its own

`dagu validate` checks the option values as written, and the step checks
them again, with the prompt, after references resolve.

In this version the adapters of `claude` and of a local ACP agent are
implemented; `codex` comes later, as Spec 095
[Status](095-mcp-servers.md#status) states. `dagu validate` makes these checks for each attempt whose provider
is not a reference.

An attempt whose CLI exits with 0 before the gateway accepted a request
with the attempt's secret fails the step with
`gateway_unavailable`, and no `fallback` entry runs, since the attempt may
already have had effects. A CLI that exits non-zero falls back as
[Fallback](#fallback) states. A coordinator that does not serve the
gateway fails a step whose `mcp_servers` names a connection once, before
any attempt, with no fallback. A step whose entries are all inline does
not need the coordinator, as Spec 095
[Inline Entries](095-mcp-servers.md#inline-entries) states.
A `Retry-After` hold of a connection lasts across the step's `fallback`
attempts, as Spec 095 [Limits](095-mcp-servers.md#limits) states.

### Live progress

While `claude` runs, the step's stderr tells what its agent says and does, as
it happens:

```text
I look at the tests first.
[Bash] npm test
[Bash] failed: Exit code 1 3 tests failed
Model request failed (429 rate_limit): retry 1 of 10 in 2.4s
[Edit] src/parser.ts
[github/create_issue] {"title":"Flaky parser test"}
```

- Each message of the agent is there as written, except the reply, with which
  the agent ends and which goes to stdout alone.
- Each call of a tool is one line: the name of the tool in brackets, then what
  the call does, such as its command or its file, or else its input. A file
  below the working directory has its path from there. A tool of an MCP server
  is `server/tool`. A failed call has a second line with the reason. A line
  longer than 300 characters after the name is cut.
- What a subagent says and does is indented.
- A model request that the CLI sends again is one line, with the reason.
- Secrets are hidden as in every log of a step.

The step's stdout holds what it holds without the progress: the text of the
reply. So `output`, `output_schema`, the next step, and a conversation get the
same text, and it arrives when the agent ends. When the agent ends without a
reply, as at `--max-turns`, the text is the reason that `claude` gives.

A `fail_on.output` pattern also matches the progress, since it matches the
step's stderr. To match the reply alone, set `output-format: text`, which turns
the progress off.

For this, Dagu passes `claude` `--output-format stream-json --verbose` before
its other arguments and turns the events back into the text. An attempt with an
`output-format` of its own, as a key or in `args`, keeps it: its stdout is what
the CLI writes, and its stderr has no progress. The same holds for an attempt
with a one-letter option in `args`, which Dagu cannot read. A CLI that writes no
events, such as a wrapper that prints a text of its own, keeps its stdout as it
is.

Other providers and a step in a container have no such lines: their stderr is
that of the CLI. `codex` writes its own progress there.

The web UI shows the stderr of a step as long as its stdout is empty, so a
person who opens the log or the chat of a running agent sees the progress, and
then the reply. A stream that the person picks stays.

### Result

A harness step captures the provider process's stdout and stderr, with the
exception of [Live progress](#live-progress). A declared
`output: NAME` makes stdout available to downstream steps, following
[Spec 012: Step Outputs](012-step-outputs.md).

## Errors

### Validation

`dagu validate` resolves a harness step's provider configuration and any
`harnesses:` definitions fully -- both are local to the DAG file and this
binary, unlike a remote action's schema. It checks:

- Neither `with.prompt` nor `with.prompt_files` supplied:
  `with.prompt is required when with.prompt_files is not supplied`.
  Supplying both sources, or an invalid or empty file list, is also a validation error.
- `with.provider` missing, or naming neither a built-in provider nor a
  defined `harnesses:` entry: `config.provider is required` or `unknown
  provider "<name>"`. The error names the step, and the provider that a
  mistyped name may mean ([Spec 002](002-yaml-schema.md#command)).
- `with.binary` or `with.prompt_args` present: both are rejected outright
  (`config.binary is not supported...` / `config.prompt_args is not
  supported...`) -- a custom CLI must be defined under `harnesses:` and
  selected via `with.provider`, not configured inline on the step.
- A `harnesses:` entry missing `binary`: `binary is required`.
- A `harnesses:` entry's `prompt_mode` not one of `arg`, `flag`, `stdin`:
  `prompt_mode must be one of: arg, flag, stdin`.
- A `harnesses:` entry's `prompt_flag` set when `prompt_mode` is not
  `flag`, or unset when it is: `prompt_flag is only valid when prompt_mode
  is flag` / `prompt_flag is required when prompt_mode is flag`.
- `with.skills` not an array of skill names and `{source, name}` objects
  (`dagu validate`), or, for a variable reference, not a JSON-encoded array of
  `{source, name}` objects once the step runs, with an invalid
  source (an abbreviated commit included) or name, or with a duplicate name:
  for example `skills[0].source must be GitHub owner/repo, optionally
  followed by @<tag> or @<full commit SHA>`.
- One skill name declared from two sources in a DAG: `use one source per
  skill name in a DAG`. Steps that share a working directory share the skill
  directory, so one step would replace the copy another is running with.
- Skills on a fallback entry: `declare skills on the step`. Skills in
  DAG-level `harness:` defaults: `declare skills on each harness.run step
  with with.skills`.
- `session_config` in DAG-level `harness:` defaults: `declare session_config
  on each harness.run step with with.session_config`.
- `args` that is not a list of strings: `args must be a list of strings`,
  or `args[<i>] must be a string; quote it` for an item.
- A key that passes to the CLI as a flag beside `args`, in the step, a
  `fallback` entry, or the defaults:
  `field 'with.<key>': beside args, pass each option of the CLI in args`.
- An attempt with `args` and a key whose meaning its provider cannot take
  ([Arguments](#arguments)), when the provider is not a reference: for
  example `harness: the harnesses entry "my_agent" maps no flag for model;
  add model to its option_flags, or pass the option in args`. A step whose
  provider is a reference fails the same way when it starts.
- `with.mcp_servers` that breaks a rule of
  [MCP servers](#mcp-servers), on a provider without an MCP adapter for
  example: `harness provider "amp" cannot use mcp_servers: Dagu has no MCP
  adapter for amp; remove mcp_servers, or use claude`.
- Skills with an unsupported provider: `harness skills are not supported
  for provider "<name>"`; with managed OpenCode: `harness skills do not
  support managed OpenCode`; on a containerized step: `skills require
  host-local harness execution`.

`dagu validate` does not check whether the configured binary actually
exists on disk or in `PATH` -- that is deferred to run time.

### Runtime

- The configured binary cannot be resolved (it does not exist, or is not
  on `PATH`): the step fails with `harness: failed to resolve binary
  "<name>": ...` before any process starts.
- The provider's process exits non-zero, with no `with.fallback`
  configured (or every fallback also fails): the step fails with that
  process's own real exit code, and its own stdout/stderr are captured as
  usual -- this is a real process failure, not a wrapper-level validation
  error.
- A containerized step (`container:` set) whose `container.name` is set
  (image mode), or whose `provider: opencode` step sets `managed: true`:
  each fails as described above in Containerized execution, before any
  container daemon is contacted.
- A step with skills that runs in a container or on a node target fails
  with `harness: skills require trusted host-local execution`. A skill that cannot be installed or published fails
  the step with `harness: provision skill "<name>": ...` before that
  provider attempt starts.
- A containerized step whose configured container daemon cannot be reached
  (wrong socket, daemon not running): the step fails with `harness: failed
  to initialize container client: ...`.
- A step with `with.mcp_servers` fails as [MCP servers](#mcp-servers)
  states, or with an error of [Spec 095](095-mcp-servers.md#errors).

## Related Specs

- Step outputs and reference syntax, for the standard `output: NAME`
  mechanism this executor uses instead of a JSON outputs contract: [Spec
  012: Step Outputs](012-step-outputs.md)
- Agent DAGs, which can use a harness step as one action among several in
  an LLM-driven decision loop: [Spec 032: Agent DAGs](032-agent-dag.md)
- Chat steps and conversations, which continue an agent's session across
  turns and steps of a run: [Spec 114: Agent
  Conversations](114-agent-conversations.md)

## Examples

Define a custom CLI provider and pass it options. The entry maps `model`
to its flag, and `args` holds the rest:

```yaml
harnesses:
  my_agent:
    binary: /usr/local/bin/my-agent
    prompt_mode: flag
    prompt_flag: --task
    option_flags:
      model: --llm

steps:
  - id: review
    action: harness.run
    with:
      provider: my_agent
      model: small
      prompt: Review this patch for correctness.
      stdin: |
        diff --git a/main.go b/main.go
        ...
      args: ["--turns", "3"]
    output: REVIEW_RESULT

  - id: print
    depends: review
    run: echo "${REVIEW_RESULT}"
```

Fall back to a second provider if the first fails:

```yaml
steps:
  - id: fix
    action: harness.run
    with:
      provider: claude
      prompt: Fix the failing test.
      fallback:
        - provider: codex
```

## ACP harness providers

### Local stdio

Custom harness definitions select ACP with `protocol: acp`. Omitting `transport`
defaults to stdio. Omitting `protocol`, or setting it to `cli`, retains CLI behavior.
Install and authenticate the adapter before running the workflow.

```yaml
harnesses:
  coding-agent:
    protocol: acp
    binary: codex-acp
steps:
  - action: harness.run
    with:
      provider: coding-agent
      prompt: Review the project without modifying files.
    output: REVIEW
```

`binary`, `prefix_args`, `flag_style`, and `option_flags` configure local startup.
Other `with` options become adapter CLI flags. ACP definitions reject CLI prompt
placement options (`prompt_mode`, `prompt_flag`, `prompt_position`); `with.stdin`
is appended to the prompt after a blank line instead of sent to the protocol pipe.

### Remote WSS and Streamable HTTP

Remote definitions require `url` and an absolute `cwd` on the **agent host**.
They do not accept local startup settings (`binary`, `prefix_args`, `flag_style`,
`option_flags`). URL, cwd, and header values support workflow variables.

```yaml
harnesses:
  remote-agent:
    protocol: acp
    transport: http                 # websocket for ws:// or wss:// endpoints
    url: https://acp.example.com/acp # wss://acp.example.com/acp for secure WebSocket
    cwd: /srv/project
    # ca_file: /path/to/private-ca.pem
    headers:
      Authorization: Bearer ${ACP_TOKEN}
steps:
  - action: harness.run
    timeout_sec: 120
    with:
      provider: remote-agent
      prompt: Review the project without modifying files.
    output: REVIEW
```

Supply tokens through workflow environment/secrets settings. Remote steps accept
`provider`, `fallback`, `acp_permission`, `session`, and `session_config`, not adapter CLI flags. Of the
DAG-level `harness:` options, remote steps inherit only `acp_permission`, also
when a variable selects the provider; options set on the step are still rejected.
`url` and `cwd` values that reference variables are validated after resolution.
Headers sent over `ws://` or `http://` to a non-loopback host produce a warning
in the step log.
The harness definition's `ca_file` adds PEM roots alongside system certificates for this connection only;
relative paths resolve from the local step working directory. Certificate and
hostname verification remain enabled. Dagu never creates or translates remote cwd.

- **WebSocket:** accepts `ws://` and `wss://`, advertises `acp.v1`, and sends headers
  in the upgrade request. By default, bearer credentials appear only in the Authorization header.
  Set `bearer_subprotocol: true` on a WebSocket definition only when the bridge
  requires `bearer.<token>`; the token must satisfy HTTP subprotocol token syntax.
  Tokens containing `/` or `=` cannot use that option. Text frames may contain individual or newline-
  batched messages; outbound NDJSON delimiters are preserved for stdio bridges.
  Binary frames are rejected. WebSocket control Ping frames keep idle connections alive.
- **HTTP:** accepts `http://` and `https://`, following the ACP SDK's experimental
  Streamable HTTP profile. Initialize returns JSON and `Acp-Connection-Id`.
  Subsequent POSTs return 202; responses, notifications, and permission requests
  arrive on connection/session SSE GETs. `Acp-Session-Id` routes session traffic,
  including callback responses. Cookies preserve affinity; DELETE releases the
  connection. This is ACP HTTP, not MCP's POST response-stream transport.

Remote requests reject redirects and omit credentials/response bodies from network
errors. Connection setup and POSTs have bounded deadlines. Use `timeout_sec` for
an overall turn deadline. Disconnects do not automatically reconnect or replay work.

### Shared behavior

All three transports use the same Go ACP SDK, protocol negotiation, session setup,
prompt handling, permissions, output capture, cancellation, and provider fallback.
Each execution creates a fresh session unless `with.session` names one to continue
(see [Session continuation](#session-continuation)). Local processes inherit step environment,
working directory, and resource limits; remote agent processes remain server-owned.

Assistant text chunks become step stdout and can feed downstream output variables.
Protocol JSON, thoughts, and tool events are excluded. Only `end_turn` succeeds.
Failed attempts do not contribute text to successful fallback output.

`with.acp_permission` defaults to `deny`. `allow` selects only an offered `allow_once`
option; it never grants persistent permission. A DAG-level `harness.acp_permission`
applies only to steps whose provider uses ACP; CLI steps never receive it as a flag. This policy governs ACP callbacks,
not a sandbox around the agent's own tools. A denial selects an offered reject
option and fails the attempt.

### Session continuation

`with.session` is an ACP control option, like `acp_permission`: it is never forwarded as an
adapter CLI flag, and CLI (non-ACP) providers treat it as before, as a flag, in an attempt
without `args`, and cannot take it in one with `args` ([Arguments](#arguments)). It accepts a string; surrounding
whitespace is trimmed. A DAG-level `harness.session` is not inherited by steps of ACP providers, local or remote,
since it would make every such step load the same session.

- Absent, empty, or whitespace-only: the execution creates a new session with `session/new`.
- Non-empty: Dagu calls `session/load` with that ID and the step working directory (the
  configured `cwd` for remote agents), only when the agent advertised the `loadSession`
  capability in `initialize`. Otherwise the attempt fails with `agent does not support loading
  sessions`. Dagu never falls back to `session/new`.
- A failed `session/load`, including an unknown ID, fails the step with the agent's error. Such a
  failure never starts a fallback provider, so a conversation is not replaced or moved to
  another agent. The same holds for a failed `session_config` (see below). Cancellation and Stop behave as for a new session.
- The history that the agent replays during `session/load` is discarded; only text of the
  new prompt reaches stdout.
- The loaded session ID is published as the step output `session_id` when the step declares
  it (`outputs: [{name: session_id}]`) and the attempt succeeds. Dagu appends
  `session_id=<id>` to `DAGU_OUTPUT_FILE`, so the output is read as any file-declared output
  (`${steps.<id>.outputs.session_id}`). A new session publishes the ID that the agent returned.
  A failed attempt publishes nothing. An ID that cannot be published fails the step without
  starting a fallback provider, since the turn has already run.
- Permissions, `acp_permission`, and output capture apply unchanged. Session persistence
  across connections is up to the agent.

```yaml
steps:
  - id: reply
    action: harness.run
    with:
      provider: agent
      session: "${params.SESSION_ID}"
      prompt: "${params.PROMPT}"
    outputs:
      - name: session_id
    stdout:
      outputs: answer
```

### Session configuration

`with.session_config` sets ACP session configuration options (`session/set_config_option`)
before the prompt. It is a list of single-key maps, each from an option ID that the agent
advertises in `configOptions` to one of its values; both are strings, so only select options
are supported:

```yaml
session_config:
  - model: ${MODEL}
  - thought_level: high
```

The list, not a map, fixes the order, since a value can change which options exist. Dagu sets
the options in list order after it creates the session, or after `session/load` returns for a
loaded one (the replayed history is still discarded), and before the prompt. It checks each option against the
`configOptions` that the agent returned last (the `session/new` or `session/load` response, then each
`session/set_config_option` response that carries `configOptions`; a response without them keeps the previous list). An option the agent does not advertise, a value it does
not offer, or a boolean option fails the attempt with an error that names the option, before the
prompt is sent, and never starts a fallback provider. A step without `session_config` sends no `session/set_config_option`. The key is
an ACP control option like `acp_permission`: it is never an adapter CLI flag of an ACP provider. It is not reserved for CLI providers, which still receive it as
the option `--session-config` as before in an attempt without `args`, and cannot take it in one with `args`; `agent.run` rejects it for them. A DAG-level `harness.session_config` is an error, since
option IDs belong to one agent: declare it on each step.
Dagu offers no model registry and no legacy `session/set_model` or `session/set_mode`.

A graceful Stop sends `session/cancel` and waits for the agent to end the turn.
A forced Stop, issued once `max_clean_up_time_sec` elapses, and a timeout send
`session/cancel` and then interrupt the transport. Local process trees are
terminated; remote connections are closed and HTTP connections are deleted.
Remote agents must honor cancellation. ACP cancellation skips fallback, including
a Stop that arrives before the agent starts. Explicit Stop reports the signal exit
code (143 for graceful termination, 137 for forced termination); timeouts report
124. A local adapter that exits on its own after a failed turn keeps its exit code.
Session updates report progress at most once per second during long turns.

Client filesystem/terminal callbacks, local ACP adapters in containers, `session/resume`, and interactive authentication are not included. MCP injection is limited to the gateway of `mcp_servers` ([MCP servers for a local ACP agent](#mcp-servers-for-a-local-acp-agent)). Remote
steps ignore a DAG-level `container:`. Adapters authenticate beforehand.

### Session close

After a session is opened, ACP executions send `session/close` before the
transport is torn down when the agent advertises `sessionCapabilities.close`.
The request is best effort and bounded to two seconds, including a blocked write;
a request still pending then is ended by transport teardown. It is skipped when
the step context is already done (Stop, timeout or cancellation) and abandoned if
the context ends while it is pending; a turn that finished keeps its result either
way, and no permission is granted once the turn has ended. A failure is reported
as a warning in the step log and never changes the step result or output; an
unknown session counts as already closed. Agents without the capability see no
change. Closing releases active resources only, so a closed session can still
be loaded where the agent supports `session/load`.

### A2A tool progress

For an A2A run (one with a stored A2A contextId, which survives a resume), the ACP session update handler also records the status of tool calls in the step's node status ([Spec 111](111-a2a-agents.md#tool-progress-stream_progress)): up to 8 snapshots of an opaque ID, a known ACP kind, and a known ACP status, taken only from `tool_call` and `tool_call_update` notifications of the active session. They are persisted with the existing throttled progress notification, add no writes or timers, and are cleared when the step ends. Other runs record nothing. Replayed history and notifications after the turn, such as those of `session/close`, are ignored.

### MCP servers for a local ACP agent

A `harness.run` or `agent.run` step with `mcp_servers` on a local ACP agent
(stdio transport, outside a container, in a local run) gives the agent the
MCP gateway of the attempt ([Spec 095](095-mcp-servers.md#mcp-gateway)).
The step takes the same `with.mcp_servers` as for `claude`; nothing else is
configured.

- Each attempt starts a gateway with a secret of its own before the agent
  starts, and the agent process gets `NO_PROXY` entries for the loopback
  addresses. The gateway ends with the attempt.
- `session/new` and `session/load` both carry one HTTP MCP server named
  `dagu_gateway`, with the secret in an `Authorization: Bearer` header. A
  step with no `mcp_servers` sends an empty list on both; the adapter must
  honor it for a loaded session to lose access that the step no longer
  names, which Dagu cannot enforce. The gateway
  enforces the tool restrictions and approvals of the current step.
- The agent must advertise `mcpCapabilities.http` in its `initialize`
  response; otherwise the step fails with `gateway_unavailable`, with no
  fallback attempt and no new or loaded session.
- A permission request for a tool of the gateway is accepted, with its
  `allow_once` option, whatever `acp_permission` says. The metadata is
  reported by the agent and Dagu cannot verify it: the trust is limited to
  `allow_once` for the single server `dagu_gateway`, whose tools the
  gateway still restricts. A request counts
  only when the structured metadata of the tool call,
  `toolCall._meta.claudeCode.mcpServer`, which `claude-agent-acp` sends,
  has the name `dagu_gateway` and the source `dynamic` of a server of the
  session request. A server of the agent's own configuration has another
  source, such as `user` or `project`, so one with the same name does not
  count. Titles and tool names decide nothing. Every other request keeps
  `acp_permission`.
- A turn that ends without a request to the gateway with the secret of the
  attempt, as when the agent ignored the server, fails the step with
  `gateway_unavailable` and no fallback attempt. So does an agent that
  connects lazily and calls no gateway tool, as for the CLI providers.
- A remote ACP agent and a step in a container are refused, as for `claude`.
  A step on a worker fails before the agent starts with
  `gateway_unavailable` ("ACP agents on a worker are not supported yet").

### Verification

Package tests cover stdio, WSS certificate verification, HTTP cookies and scoped
SSE/callback routing, permission decisions, disconnects, cancellation, and cleanup.
Binary conformance tests exercise all three transports and downstream output use.
Interoperability acceptance also runs the real Dagu binary against Codex via stdio,
WSS, and the official TypeScript SDK's Streamable HTTP server profile.
