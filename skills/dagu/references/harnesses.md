# External Harnesses

Use `action: harness.run` to invoke external coding agents from DAG steps. Dagu selects the configured provider; its executable must be installed on the host or available in the selected container.

## Supported Providers

| Provider | Binary | Invocation | Supplementary input |
|----------|--------|------------|---------------------|
| `aider` | `aider` | `aider --message "<prompt>" [flags]` | Folded into the prompt |
| `amp` | `amp` | `amp -x "<prompt>" [flags]` | Piped to stdin |
| `antigravity` | `agy` | `agy -p "<prompt>" [flags]` | Folded into the prompt |
| `claude` | `claude` | `claude -p [flags]`, with the prompt on stdin | Folded into the prompt |
| `cline` | `cline` | `cline " " [flags]`, with the prompt on stdin | Folded into the prompt |
| `codex` | `codex` | `codex exec "<prompt>" [flags]` | Piped to stdin |
| `copilot` | `copilot` | `copilot -p "<prompt>" [flags]` | Piped to stdin |
| `cursor` | `cursor-agent` | `cursor-agent -p "<prompt>" [flags]` | Folded into the prompt |
| `deepseek` | `dsh` | `dsh --profile headless [flags] -- "<prompt>"` | Folded into the prompt |
| `droid` | `droid` | `droid exec "<prompt>" [flags]` | Folded into the prompt |
| `gemini` | `gemini` | `gemini -p "<prompt>" [flags]` | Piped to stdin |
| `goose` | `goose` | `goose run --text "<prompt>" [flags]` | Folded into the prompt |
| `grok` | `grok` | `grok --single="<prompt>" [flags]` | Folded into the prompt |
| `kilo` | `kilo` | `kilo run --auto [flags] -- "<prompt>"` | Piped to stdin |
| `kiro` | `kiro-cli` | `kiro-cli chat --no-interactive "<prompt>" [flags]` | Folded into the prompt |
| `omp` | `omp` | `omp -p [flags]`, with the prompt on stdin | Folded into the prompt |
| `opencode` | `opencode` | Managed session or `opencode run "<prompt>" [flags]` | Piped to stdin on the CLI path |
| `pi` | `pi` | `pi -p [flags] -- "<prompt>"` | Folded into the prompt |
| `qwen` | `qwen` | `qwen [flags]`, with the prompt on stdin | Folded into the prompt |

Codex defaults to `skip_git_repo_check: true`, so its default invocation includes `--skip-git-repo-check`. Set `skip_git_repo_check: false` or `skip-git-repo-check: false` to omit it.

Goose defaults to `quiet: true`. An explicit value in `with` overrides this default.

Kilo defaults to `auto: true`, so `provider: kilo` runs unattended. Set `auto: false` to disable automatic approval explicitly.

pi attaches the file that a prompt starting with `@` names and runs the command that a prompt starting with `/` names, so Dagu gives such a prompt one leading space, which pi passes to the model.

The `deepseek` adapter targets the official DeepSeek Harness `dsh` CLI and its headless profile. It does not select DeepSeek as the model backend for another harness.

With the default `--input-format text`, Claude reads the prompt to the end of stdin, so a prompt that starts with `-` or names a subcommand is never read as one. With `--input-format` other than `text`, Claude reads stdin as messages and ignores the prompt: Dagu passes the prompt after `-p` and `with.stdin` alone on stdin, so the instructions must be in the messages of `with.stdin`.

Claude's `bare` flag skips keychain reads among other things, so a subscription login is invisible to the step and the run fails with `Not logged in`. Set it only when the credential comes from `ANTHROPIC_API_KEY` in the step environment.

For host subprocess runs, built-in provider adapters resolve binaries through `PATH`. Host custom harnesses can use a binary name or an explicit path; relative paths with a path separator are resolved from the step working directory. For containerized runs, the binary is executed inside the selected container and must be valid there.

## Feature Reference

- Set exactly one of `with.prompt` (inline text) or `with.prompt_files` (a non-empty array of literal paths). Multiline prompt text is preserved. Prompt files are relative to the authored DAG's directory, independent of the step working directory. Local runs keep using that authored directory even when file dependencies use a different working directory. Dagu joins their contents in order with two newlines, then applies the same value substitution as an inline prompt. Missing, unreadable, or empty files fail the step before the provider starts. Combined raw prompt text is limited to 4 MiB including separators. References to step outputs in files require an existing upstream dependency (use `depends`); they do not infer graph edges and fail setup if the producer is unavailable. Legacy dotted references keep their usual JSON environment fallback. Attempt-only outputs of reusable build steps are not allowed; use their declared path outputs instead. Prompt reads cannot escape the authored directory or materialized workspace through symlinks. For distributed execution, declare every file under step-level `dependencies`; the authored DAG directory must be inside the dependency workspace. Absolute paths, traversal, glob patterns, and variable references in paths are not supported.
- `with.stdin` is optional supplementary input. Each built-in adapter either pipes it to stdin or folds it into the prompt as shown above, on the host and in a container alike.
- Built-in provider adapters are those of the table above. Non-reserved `with` keys become CLI flags.
- Custom providers must be declared under top-level `harnesses:`. A non-null custom definition shadows a built-in provider with the same name; deleting the custom definition exposes the built-in again.
- `fallback` is an ordered list of provider configs. Dagu tries the next config only when the previous attempt fails and the run context is still active. Fallback configs cannot contain another `fallback`. A step with `mcp_servers` runs no fallback after a `gateway_unavailable` failure, such as an ACP agent without HTTP MCP support or one that makes no gateway request.
- `provider` may use value references only if they resolve to a concrete provider string before executor creation. If `${...}` remains unresolved at runtime, the harness fails with an unresolved provider template error.
- `provider`, `fallback`, `skills`, `mcp_servers`, `chat`, `ask_user`, and `conversation` are harness control keys, and so is `connection` on a CLI with a model adapter, one with protocols in the table of the built-in agent CLIs in `references/steptypes.md`. They are not passed as CLI flags.

### Managed OpenCode Sessions

Built-in `provider: opencode` steps use a managed OpenCode server session by default when they run from a standalone Dagu server, from `dagu start-all`, or on a distributed worker. The run page shows the agent timeline and lets an operator answer permission requests and questions. Each managed step has its own conversation by default; runs with multiple managed steps provide a step selector in the Agent tab. A waiting answer suspends the step durably; Dagu resumes the same OpenCode session on the host that owns it. The final assistant text becomes step stdout.

An interaction response, and a clean-session restart of a waiting step, take effect at once while other steps of the run still run, also on a worker, except in an agent DAG, which takes them once it waits. A response to a session that is gone is refused, and the step keeps waiting; restart the session. The questions and permission requests of an OpenCode server are gone when Dagu has started another one since, as after a restart of Dagu or the worker; when the run waits on a worker, the response is taken then and the step fails. A run on the server's host that runs at that moment takes the clean-session restart only once it waits; a run on a worker takes it at once. A clean-session restart of a step that has ended needs a run that is not running. A waiting run resumes directly unless the run belongs to an enabled global queue. Standalone API servers resume unqueued local sessions on their own OpenCode host. Enabled global queues require a running scheduler; use `dagu start-all` for queued local managed sessions so the scheduler shares the server's OpenCode host. Distributed sessions retain their owning worker.

Managed mode starts one process-local OpenCode server under the Dagu service identity. Install a compatible `opencode` executable for that service and authenticate it with `opencode auth login` (normally stored in `~/.local/share/opencode/auth.json`) or pass selected provider credentials through the service configuration:

```yaml
opencode:
  executable: opencode
  env_passthrough:
    - OPENAI_API_KEY
```

The equivalent environment variables are `DAGU_OPENCODE_EXECUTABLE` and `DAGU_OPENCODE_ENV_PASSTHROUGH`. A DAG-level `tools:` or `secrets:` declaration affects step subprocesses and supplies only the CLI integration, not the long-lived managed server.

Managed mode forces OpenCode sharing off and does not support `share`; explicit sharing uses the CLI integration and may publish the conversation at a public URL.

Managed options are `agent`, `model`, `variant`, `session`, `fork`, `title`, `file`, `command`, and `format: default`. Set `managed: false` to force the one-shot CLI. Options outside that set, `share`, non-default formats, containers, standalone scheduler launches, embedded-engine runs, and direct Dagu CLI execution use the CLI integration. Set `managed: true` to require managed mode and fail clearly when the current execution topology or provider capabilities cannot support it. Automatic mode may fall back only before a managed session is created.

“Allow for this Dagu session” applies only provider-proposed wildcard patterns to the current Dagu session generation; Dagu never grants OpenCode's process-wide `always` permission. Dagu-created and forked sessions are retained until the DAG run is cleaned up, which also removes their provider resources. Sessions supplied with `session:` remain externally owned and are retained.

If the owning worker or OpenCode server disappears, the step remains waiting and the run page offers a clean-session restart. A clean restart discards the conversation and pending interaction, then submits the original prompt to a new session. A retry after a terminal session error also submits the original prompt in a new session generation. Previous Dagu-owned sessions remain available until DAG-run cleanup, and files already changed in the shared workspace are not reverted.

OpenCode persists managed conversations in the Dagu service user's OpenCode data directory; run `opencode debug paths` as that user to locate it. Dagu stores the session reference and UI timeline with the DAG run. If OpenCode's session data is lost, Dagu remains running and marks the affected step unavailable. Use **Start clean session** to create a new conversation and submit the original prompt again.

The managed server is a shared service-identity boundary for trusted workflows. Use separate Dagu workers or containerized CLI execution when workflows require isolation from one another. Managed compatibility is capability-checked at startup; OpenCode v1.18.11 and v2.1.4 are tested releases. Install v2 with `npm install -g @opencode/cli@2.1.4`; the v1 package is `opencode-ai`. Dagu selects the managed HTTP protocol from the server version. V2 message history is paginated, and pending permissions and question forms are reconciled while a step runs. For v2, specify `model` when using the separate `variant` option, or use `model: provider/model#variant`. CLI-only options must match the installed OpenCode version; v2 no longer accepts the v1 `--variant` and `--command` flags. Use managed mode for Dagu’s `variant` and `command` options. A managed v2 command must submit a prompt to the current session, as configured template commands do; callbacks that only change settings or launch a separate subagent do not produce a harness result. The existing question interface handles OpenCode’s built-in question forms.

### Chat Steps

`with.chat: true`, `with.ask_user: true`, and `with.conversation` work on `provider: claude` only in `harness.run` (`codex` holds a conversation only in `agent.run`). Dagu keeps the session with the root run and passes `--session-id` on the first turn and `--resume` on later ones. A chat, ask_user, or conversation step refuses `session`, `fallback`, a container, a session option such as `--resume`, `--continue`, `--session-id`, `--fork-session`, `--no-session-persistence`, or `--worktree`, a short option in `args`, an option value that starts with `-`, and `--input-format` other than `text`. See the chat steps section of `references/steptypes.md`.

## How `with` Works

Harness supports built-in provider adapters and named custom harness definitions:

- `with.provider` selects a built-in provider adapter or a custom `harnesses:` entry
- top-level `harnesses.<name>` defines a custom CLI or ACP connection

For CLI provider adapters and local ACP startup, non-reserved `with` keys are passed directly as CLI flags:

- `key: "value"` → `--key value`
- `key: true` → `--key`
- `key: false` → omitted
- `key: 123` → `--key 123`
- Arrays repeat the flag once per item
- Built-in provider adapters also normalize `snake_case` keys to kebab-case flags, so `max_turns` becomes `--max-turns`

Reserved keys are `prompt`, `stdin`, `provider`, `fallback`, `managed`, `skills`, `mcp_servers`, `chat`, `ask_user`, and `conversation`, and `connection` for a provider with a model adapter (one with protocols in the table of the built-in agent CLIs in `references/steptypes.md`).

## Custom Harness Registry

Define reusable custom harness adapters once at the DAG level:

```yaml
harnesses:
  gemini-custom:
    binary: gemini
    prompt_mode: flag
    prompt_flag: --prompt
    option_flags:
      model: --model

steps:
  - id: review
    action: harness.run
    with:
      prompt: "Review the current branch"
      provider: gemini-custom
      model: gemini-2.5-pro
```

Custom harness definition fields:

- `protocol` — `cli` (default) or `acp`
- `transport` — ACP `stdio` (default), `websocket`, or `http`
- `url` — remote ACP endpoint; `ws://`/`wss://` or `http://`/`https://`
- `headers` — remote request headers; values support workflow variables
- `cwd` — absolute working directory on the remote agent host
- `ca_file` — optional local PEM roots for a remote connection, alongside system roots
- `bearer_subprotocol` — WebSocket-only opt-in for bridges requiring `bearer.<token>`; defaults to false

- `binary` — CLI binary or path
- `prefix_args` — args that always appear before prompt placement and runtime flags
- `prompt_mode` — `arg`, `flag`, or `stdin`
- `prompt_flag` — required when `prompt_mode: flag`
- `prompt_position` — `before_flags` or `after_flags`
- `flag_style` — `gnu_long` or `single_dash`
- `option_flags` — per-option override from `with` key to exact flag token

## ACP Agents

Install and authenticate an ACP adapter, then select `protocol: acp`:

```yaml
harnesses:
  agent:
    protocol: acp
    binary: codex-acp
steps:
  - action: harness.run
    with:
      provider: agent
      prompt: Review this project.
      acp_permission: deny
      session_config:           # optional, applied in order before the prompt
        - model: ${MODEL}
        - thought_level: high
    output: REVIEW
```

Remote connections use the same step with a remote definition:

```yaml
harnesses:
  agent:
    protocol: acp
    transport: websocket            # or http for Streamable HTTP
    url: wss://acp.example.com/acp   # https://acp.example.com/acp for HTTP
    cwd: /srv/project
    headers:
      Authorization: Bearer ${ACP_TOKEN}
    # ca_file: /path/to/private-ca.pem
```

Remote definitions reject local startup fields and adapter CLI flags, and remote
steps inherit only `acp_permission` from DAG-level `harness:` defaults, also when
a variable selects the provider. URL, cwd,
CA path, and header values support workflow variables. Dagu warns when headers
go over `ws://` or `http://` to a non-loopback host. Relative CA paths resolve
from the local step working directory; remote cwd belongs to the agent host.
TLS certificate and hostname verification stay enabled. WebSocket uses control
Ping frames and offers `acp.v1`. Bearer tokens stay in the Authorization header
unless `bearer_subprotocol: true` is explicitly enabled for a compatible bridge;
that option rejects tokens containing characters such as `/` or `=`.
HTTP uses the ACP SDK's experimental Streamable HTTP profile, with connection and
session SSE streams; endpoints must implement that profile.

All transports capture assistant text as stdout and support ordered fallback.
`with.session` continues an ACP session: a non-empty ID is loaded with `session/load`
only when the agent advertises `loadSession`; otherwise, or when the load fails, the step
fails without starting a new session or a fallback provider. History replayed by the load is
not part of stdout. Declare `outputs: [{name: session_id}]` to read the session ID of a
successful turn (also for a new session); the same applies to `action: agent.run` with an
ACP provider. Remote steps accept `session` and `session_config`.
`with.stdin` is appended to the prompt after a blank line. `with.acp_permission`
defaults to `deny`; `allow` selects only an offered `allow_once` permission and
never grants persistent approval. With `mcp_servers`, a request whose tool-call metadata attributes it to the session's gateway server `dagu_gateway`, as `claude-agent-acp` reports it, gets `allow_once` even when `acp_permission` is `deny`; the gateway still applies the tool restrictions. `with.session_config` (also in `agent.run`) is a
list of single-key maps from an option ID that the agent advertises to one of its
values, set with `session/set_config_option` in list order before the prompt, for a new and a loaded
(`session`) session alike; a
missing option or unoffered value fails the attempt. A DAG-level `acp_permission` applies only to
ACP steps; CLI providers never receive it as a flag. A denial selects the agent's reject option and
fails the attempt. Only `end_turn` succeeds. A graceful Stop sends
`session/cancel` and waits for the agent to end its turn; a forced Stop (after
`max_clean_up_time_sec`) or a timeout also closes the connection. Stop skips
fallback. Use `timeout_sec` to bound a turn. Client filesystem/terminal
callbacks, interactive authentication, `session/resume`, and local adapters inside
containers are unsupported; remote steps ignore a DAG-level `container:`.

## DAG-Level Defaults and Fallback

Use top-level `harness:` to define shared defaults for every harness step in the DAG.

```yaml
harness:
  provider: claude
  model: sonnet
  fallback:
    - provider: codex
      sandbox: workspace-write
    - provider: copilot
      yolo: true
      silent: true

steps:
  - id: step1
    action: harness.run
    with:
      prompt: "Write tests"

  - id: step2
    action: harness.run
    with:
      prompt: "Fix bugs"
      model: opus
      effort: high

  - id: step3
    action: harness.run
    with:
      prompt: "Generate docs"
      provider: copilot
      fallback:
        - provider: claude
          model: haiku
```

Merge rules:

- DAG-level primary harness config is the base
- Step-level `with` overlays it
- Step-level `with.fallback` replaces DAG-level `fallback`
- Step-level `with.fallback: []` disables inherited fallback
- New DAGs should use `action: harness.run`. Legacy step-level `type: harness` remains loadable for backward compatibility.
- A top-level `harness:` config only supplies defaults. It does not set the type of a step that does not name one, so shell `run:` steps can sit alongside harness steps in the same DAG.
- A step that named its prompt with a bare `command:`, relying on the removed inference, is rejected while loading. Port it to `action: harness.run` with `with.prompt`, and `with.stdin` where it used `script:`.

## Model Connections

`connection` names a model connection of the server, so the CLI uses a key that Dagu holds instead of its own sign-in. It works on each CLI with protocols in the table of the built-in agent CLIs in `references/steptypes.md`, on the step and on each `fallback` entry.

```yaml
steps:
  - id: review
    action: harness.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      effort: high
      prompt: Review the change and list the risks.
      fallback:
        - provider: codex
          connection: openai-team
          model: gpt-5
```

- With `connection`, Dagu passes `model` and `effort` to the CLI itself, points the CLI at a relay of the attempt, and starts it without its stored login, so the CLI never holds the connection's key. The AI Steps section of `references/steptypes.md` lists the protocols and `effort` levels of each CLI.
- Each adapter removes or replaces only its own CLI's provider, credential, and config variables in the step environment, and gives the CLI a new config folder of the attempt. For example, `claude` removes every `ANTHROPIC_` and `CLAUDE_CODE_` variable but those of telemetry and sets `CLAUDE_CONFIG_DIR`, and `codex` removes every `OPENAI_` and `CODEX_` variable and sets `CODEX_HOME`. Credentials of other providers in the step environment, such as `OPENAI_API_KEY` on a `claude` step, stay visible to the CLI.
- Another built-in provider fails validation with `adapter_missing`; a local custom `harnesses:` provider gets `connection` as a CLI flag, and a remote ACP provider refuses it. A step whose `provider` is a reference cannot set `connection`.
- A step on a connection cannot run in a container or set an option that changes the CLI's provider, endpoint, or credential, such as `cloud: true` for `codex` or `managed: true` and `server` for `opencode` (`option_conflict`). An `opencode` step on a connection runs the one-shot CLI, not a managed session.
- A harness step takes the DAG's `llm.connection` only when the server sets `ai.require_connections: true`; that setting also refuses an attempt on a CLI's own sign-in, for both `harness.run` and `agent.run`.

See the AI Steps section of `references/steptypes.md` for protocols, errors, and `llm.connection`. For a coding agent limited to the tools the step names, use `agent.run` instead.

## MCP Servers

`with.mcp_servers` gives a `claude` step, or a step of a local ACP agent (`protocol: acp`, stdio, advertising HTTP MCP support), the MCP servers of `mcp` connections, or of inline entries with `name` and `url`, through Dagu's MCP gateway, in a local run, and for `claude` also on a worker (a local ACP agent runs only locally). The visual editor does not edit it on `harness.run`; set it in YAML:

```yaml
steps:
  - id: answer
    action: harness.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Search the docs for how to rotate an API key, and answer in three sentences.
      mcp_servers:
        - connection: docs
          tools: [search, read_page]
          unattended: [search, read_page]
```

- Declare it on the step, not in `harness:` defaults or in `fallback`. Every attempt, `fallback` entries included, must be `claude` or a local ACP agent (`protocol: acp`, stdio), outside a container.
- List in `unattended` each tool the agent should call; the gateway refuses any other tool.
- An inline entry's `url` and headers cannot refer to a secret on `harness.run` or `agent.run`, since the CLI would hold it; `dagu validate` refuses it. Use an `mcp` connection for a server that needs a key. See `references/steptypes.md` for inline entries.
- Do not also set the CLI's own MCP or permission flags, such as `mcp_config`, `strict_mcp_config`, `allowed_tools`, or `disallowed_tools`.

## Agent Skills

`with.skills` installs Agent Skills into the step's working directory before each provider attempt, fallbacks included, so the agent finds them through its own skill discovery. `skills` may be a variable such as `skills: ${params.skills}` holding a JSON array, e.g. `[{"source":"owner/repo","name":"tdd"}]`; items must be `{source, name}` objects (skills of the skills directory need a literal list); it is validated at run time and Node.js is inferred for the DAG.

```yaml
working_dir: /srv/repo
steps:
  - id: implement
    action: harness.run
    with:
      provider: claude
      fallback:
        - provider: codex
      skills:
        - source: obra/superpowers@22f0b463e7a5e579904dd6211a520321035526f7
          name: test-driven-development
      prompt: Implement the approved plan.
```

- `source` is a GitHub `owner/repo`, optionally `@<tag>` or `@<full commit SHA>`. Without a revision the default branch is used; pin a full commit SHA for repeatable runs. Abbreviated commits are rejected.
- `name` is the skill's lowercase name. Names are unique within a step, and each name has one source across the DAG.
- Supported providers: those with Yes in the `harness.run` skills column of the table of the built-in agent CLIs in `references/steptypes.md`, on the host, and `opencode` not with `managed: true`. Containers, node targets, and custom `harnesses:` providers are rejected.
- Declare skills on the step. They are rejected on fallback entries and in DAG-level `harness:` defaults. An explicit empty list clears skills a handler would inherit.
- Dagu adds Node.js to the DAG tools for the installer unless the DAG already declares `nodejs/node`, and only steps with skills see it.
- Skills land where the installer puts them for the provider, such as `.claude/skills/<name>` or `.agents/skills/<name>`. An identical copy is reused, and a copy Dagu installed is replaced when the source changes. A different copy Dagu did not install, or one edited since, fails the step. Caches a skill writes while it runs, such as `__pycache__`, do not count as edits. A copy Dagu installed from a full commit SHA, unedited since, is reused without the network. Add these directories to `.gitignore` if the agent should not commit them.
- With skills, `with.cd` (codex), `with.workspace` (cursor) and `with.cwd` (grok, omp) must name the step's working directory. Use step `working_dir` to choose another directory.

## Containerized Harness Steps

`container:` is optional for `harness.run`. It can be defined at the DAG root or on a specific harness step.

Use root-level `container:` when all compatible steps should run in the same DAG-level container. Image-mode root containers create a shared container for the run; `container.exec` uses an existing container. A harness step without its own `container:` executes the provider CLI inside that shared container.

```yaml
container:
  image: my-codex-runner:latest
  pull_policy: always
  working_dir: /workspace
  volumes:
    - .:/workspace:rw

steps:
  - id: fix_tests
    action: harness.run
    with:
      provider: codex
      prompt: "Fix the failing tests in this repository"
      sandbox: workspace-write
      skip-git-repo-check: true
    timeout_sec: 600
```

Use step-level `container:` when only that harness step needs a container, or when it needs a different container from the DAG-level one. If both root-level and step-level containers are present, the step-level container is used for that step.

```yaml
steps:
  - id: fix_tests
    action: harness.run
    container:
      image: my-codex-runner:latest
      pull_policy: always
      working_dir: /workspace
      volumes:
        - .:/workspace:rw
    with:
      provider: codex
      prompt: "Fix the failing tests in this repository"
      sandbox: workspace-write
      skip-git-repo-check: true
    timeout_sec: 600
```

Container rules:

- The selected provider binary must exist inside the container that runs the step.
- Built-in provider adapters and custom providers with `prompt_mode: arg` or `prompt_mode: flag` can run in a container.
- In a container, the provider reads the same stdin as on the host: `with.stdin`, and the prompt of a custom provider with `prompt_mode: stdin`.
- A step-level image-mode container creates a container for the step. Dagu uses the provider binary as the container entrypoint and passes provider arguments as the command.
- Do not set `container.name` for image-mode harness steps. Use `container.exec` when the step must execute inside an existing container.
- For a root-level container, Dagu executes the full provider command inside the shared DAG-level container.
- A step-level container inherits user-defined runtime values such as DAG env, step env, params, secrets, and step outputs. The engine process environment is not injected.
- A root-level shared-container harness env filters host-path runtime values such as `PWD`, DAG run log paths, artifact paths, and step stream paths. Do not rely on those host paths inside the shared container.
- Step-level `container.env` overrides inherited values with the same key.
- `$DAGU_OUTPUT_FILE` names a file in the container. Dagu copies it to the host after the provider succeeds.
- DAG resource limits are applied to created step-level harness containers and created DAG-level containers when the container runtime supports those limits. Existing-container exec mode cannot change that container's host resources.
- Provider flags still belong under `with:`. For example, Codex `sandbox: workspace-write` configures Codex inside the outer container boundary.
- Docker or Podman is selected by the Dagu service process. This is not configured in the DAG YAML.

## Pattern 1: Checkout a Repository and Run a Harness

```yaml
type: graph

params:
  - REPOSITORY: https://github.com/dagucloud/dagu.git
  - REF: main
  - PROMPT: "Review this repository and identify the highest-impact improvement."

steps:
  - id: checkout
    action: git.checkout
    with:
      repository: "${params.REPOSITORY}"
      ref: "${params.REF}"
      path: "${context.paths.work_dir}/repo"

  - id: review
    depends: [checkout]
    working_dir: "${context.paths.work_dir}/repo"
    action: harness.run
    with:
      provider: opencode
      model: openrouter/deepseek/deepseek-v4-flash
      prompt: "${params.PROMPT}"
    timeout_sec: 600
```

`git.checkout` clones the repository when the target is absent and refreshes an existing checkout otherwise. The per-run work directory gives concurrent DAG runs separate checkouts, keeps the workspace available for retries, and removes it when the DAG run is cleaned up.

## Pattern 2: Multiple Harness Steps

Chain harness steps that invoke external CLIs, passing output between steps via env-scope `output:` variables or `${step_id.stdout}` file references.

```yaml
type: graph

params:
  - topic: ""

steps:
  - id: research
    action: harness.run
    with:
      prompt: "Research every approach to: ${params.topic}. List all approaches with pros, cons, and when to use each."
      provider: claude
      model: sonnet
    output: RESEARCH

  - id: review
    action: harness.run
    with:
      prompt: "Review the research provided on stdin for completeness and gaps"
      # Interpolated before execution, then piped to the harness CLI on stdin.
      stdin: |
        Review this research for completeness and gaps:

        ${env.RESEARCH}
      provider: codex
      sandbox: workspace-write
      skip-git-repo-check: true
    depends: [research]
    output: REVIEW

  - id: refine
    action: harness.run
    with:
      prompt: "Refine this research incorporating the review feedback provided via stdin."
      stdin: |
        === Research ===
        ${env.RESEARCH}

        === Review Feedback ===
        ${env.REVIEW}
      provider: claude
      model: sonnet
    depends: [review]
    output: REFINED
```

The inline `with.prompt` or combined `with.prompt_files` text is the prompt. For host subprocess runs, built-in adapters handle `with.stdin` according to the provider table. Custom `arg`/`flag` harnesses receive it on stdin. For custom `stdin` harnesses, stdin receives the prompt, then a blank line, then `with.stdin` when both are present.

## Pattern 3: Parameterized

```yaml
params:
  - PROVIDER: claude
  - MODEL: sonnet
  - PROMPT: "Analyze this codebase"

steps:
  - id: agent
    action: harness.run
    with:
      prompt: "${params.PROMPT}"
      provider: "${params.PROVIDER}"
      model: "${params.MODEL}"
    output: RESULT
```

## Provider Examples

### Claude Code

```yaml
steps:
  - id: task
    action: harness.run
    with:
      prompt: "Write tests for the auth module"
      provider: claude
      model: sonnet
      effort: high
      max-turns: 20
      max-budget-usd: 2.00
      permission-mode: auto
      allowed-tools: "Bash,Read,Edit"
    timeout_sec: 300
    output: RESULT
```

### Codex

```yaml
steps:
  - id: task
    action: harness.run
    with:
      prompt: "Fix failing tests in src/"
      provider: codex
      sandbox: workspace-write
      ephemeral: true
      skip-git-repo-check: true
    timeout_sec: 300
```

### Copilot

```yaml
steps:
  - id: task
    action: harness.run
    with:
      prompt: "Refactor the authentication middleware"
      provider: copilot
      autopilot: true
      yolo: true
      silent: true
      no-ask-user: true
      no-auto-update: true
    timeout_sec: 300
```

### OpenCode

```yaml
steps:
  - id: task
    action: harness.run
    with:
      prompt: "Refactor the database layer"
      provider: opencode
      model: openrouter/deepseek/deepseek-v4-flash
    timeout_sec: 300
```

### Oh My Pi (OMP)

Install `omp` and sign in on the execution host. Use `provider: omp` for Oh My Pi and `provider: pi` for the Pi CLI. In print mode, OMP writes its final answer to stdout.

```yaml
steps:
  - id: review
    action: harness.run
    with:
      provider: omp
      prompt: "Review the latest commit for regressions."
      model: openai/gpt-5.2
      no_session: true
    timeout_sec: 300
```

`agent.run` runs OMP as a text agent with its own configured model. To pass CLI flags such as `--model`, use `harness.run`.

### Pi

```yaml
steps:
  - id: task
    action: harness.run
    with:
      prompt: "Design a rate limiting middleware"
      provider: pi
      thinking: high
      tools: read,bash
    timeout_sec: 300
```

### DeepSeek Harness

```yaml
steps:
  - id: task
    action: harness.run
    with:
      prompt: "Review the current branch and fix the failing tests"
      provider: deepseek
    timeout_sec: 300
```

### Kilo Code

```yaml
steps:
  - id: task
    action: harness.run
    with:
      prompt: "Review the current branch and fix the failing tests"
      provider: kilo
    timeout_sec: 300
```

Kilo runs as `kilo run --auto -- "<prompt>"` by default for unattended execution.

### Antigravity CLI

```yaml
steps:
  - id: task
    action: harness.run
    with:
      prompt: "Review the current branch and fix the failing tests"
      provider: antigravity
      args: ["--dangerously-skip-permissions"]
    timeout_sec: 300
```

Without `--dangerously-skip-permissions`, `agy` denies each tool that needs an approval, such as many shell commands, and the step can still succeed. Without a sign-in, it waits one minute for one, then the step fails.

### Grok Build

```yaml
steps:
  - id: task
    action: harness.run
    with:
      prompt: "Review the current branch and fix the failing tests"
      provider: grok
      args: ["--always-approve"]
    timeout_sec: 300
```

Without `--always-approve`, the run ends at the first tool that needs an approval, and the step still succeeds. `--allow` and `--deny` set rules for single tools. Grok loads the `AGENTS.md`, skills, hooks, and MCP servers of a project only when it trusts the folder; `--trust` makes it trust the folder from then on.

## Notes

1. **Model names** — Look up current model names from each provider's documentation. Do not rely on hardcoded names; they change frequently.
2. **Prompt as a parameter** — Expose the prompt via `params:` so users can customize from UI/CLI without editing the DAG.
3. **Timeouts** — Set `timeout_sec:` (300-600s+) on harness steps. External CLI providers can run for minutes.
4. **Retry on transient failures** — Add `retry_policy: { limit: 3, interval_sec: 30 }` to handle rate limits and network errors.
5. **Working directory** — Use `working_dir:` on the step. The CLI operates relative to this directory.
6. **Output capture** — Use a step-level `output_schema` for typed values: Dagu adds the schema to the prompt, asks at most once for a correction of a reply that does not match, and publishes each listed property as `${steps.<step_id>.outputs.<name>}`. An option such as `--output-format json` turns the first two off (see `harness.run` in `references/steptypes.md`). Use string-form `output: VAR_NAME` for small flat values, declared `outputs:` for explicit `${steps.<step_id>.outputs.<name>}` values, object-form `output:` for structured `${step_id.output.*}` access, and `stdout.artifact` / `stderr.artifact` when large provider output, reports, JSON, Markdown, or logs should be stored as DAG-run artifacts. Use `${step_id.stdout}` only when a downstream step needs the stdout log file path. Some CLIs, such as `antigravity`, `gemini`, `grok`, and `opencode`, write every message of the agent to stdout, also one before a tool call, so stdout can hold more than the last reply.
7. **Exit codes** — `0` means success. Provider process or container failures keep the provider's exit code when available; setup and internal errors use `1`; timeouts use `124`. Explicit ACP Stop uses the signal exit code (normally `143`, or `137` when forced).
8. **Failure output** — Recent stderr is included in the error message on failure. When failed stdout exists, Dagu also includes a recent stdout tail and writes that tail to stderr.
9. **Fallback behavior** — If the primary harness config fails and the context is still active, fallback entries are tried in order. Failed-attempt stdout is not emitted to step stdout; its recent tail may be written to stderr and included in failure diagnostics. Stderr from failed attempts remains visible in logs.
10. **Live progress** — While `claude` runs, the step's stderr shows its messages, tool calls, failed calls, and repeated model requests as they happen, such as `[Bash] npm test`; stdout gets only the reply, when the agent ends. For this Dagu passes `--output-format stream-json --verbose` and turns the events back into text. A step that sets `output-format` itself, as a key or in `args`, keeps it and has no such lines. `codex` writes its own progress to stderr. In `agent.run`, `claude` and `codex` both show these lines, and no argument turns them off. The web UI shows stderr of a step as long as its stdout is empty.
