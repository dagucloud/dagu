# Specs

Specs describe data-plane behavior. They are written for implementers and for black-box conformance tests.

Specs are implemented incrementally. A partial implementation must add black-box coverage for the behavior it covers. Documented behavior remains normative even when product implementation has not caught up.

## Status

This table describes conformance status:

- `Implemented`: Dagu does what the spec says, except for its [known gaps](#known-gaps).
- `Partially implemented`: the conformance tests cover only a part of the spec, or Dagu lacks a part of it. The known gaps say what Dagu lacks.
- `Not implemented`: the spec documents target conformance behavior. It must not be treated as product behavior until implementation catches up.

| Spec | Status |
| --- | --- |
| [002: YAML Schema](002-yaml-schema.md) | Implemented |
| [003: Value Resolution and Field Evaluation](003-value-resolution.md) | Implemented |
| [004: Value Resolution Consts](004-value-resolution-consts.md) | Implemented |
| [005: Parameters](005-value-resolution-params.md) | Implemented |
| [006: Environment Variables](006-value-resolution-env.md) | Implemented |
| [007: References to Step Outputs](007-value-resolution-steps.md) | Implemented |
| [009: Step Reference](009-step-reference.md) | Implemented |
| [011: Dynamic Evaluation](011-dynamic-evaluation.md) | Implemented |
| [012: Step Outputs](012-step-outputs.md) | Implemented |
| [013: Step Run](013-step-run.md) | Partially implemented |
| [014: Step Run Command](014-step-run-command.md) | Implemented |
| [015: Step Run Script](015-step-run-script.md) | Implemented |
| [017: Built-In Run Context](017-built-in-run-context.md) | Implemented |
| [018: Parallel and Foreach](018-parallel-and-foreach.md) | Implemented |
| [019: Sub-DAG Working Directory](019-sub-dag-working-directory.md) | Implemented |
| [020: MCP Server](020-mcp-server.md) | Partially implemented |
| [021: MCP Read Tool](021-mcp-read-tool.md) | Implemented |
| [022: MCP Change Tool](022-mcp-change-tool.md) | Implemented |
| [023: Preconditions](023-preconditions.md) | Implemented |
| [030: Git Worktree Action](030-git-worktree-action.md) | Implemented |
| [031: Human Tasks](031-human-task.md) | Implemented |
| [032: Agent DAGs](032-agent-dag.md) | Implemented |
| [033: Build Workflows](033-build-workflows.md) | Implemented |
| [034: Wiki Page File Format](034-wiki-page-format.md) | Implemented |
| [035: File Dependencies](035-file-dependencies.md) | Implemented |
| [036: MCP Execute Tool](036-mcp-execute-tool.md) | Implemented |
| [037: Docker Run Action](037-docker-run.md) | Partially implemented |
| [038: Kubernetes Run Action](038-kubernetes-run.md) | Partially implemented |
| [039: Wait Actions](039-wait.md) | Implemented |
| [040: Router Route Action](040-router-route.md) | Implemented |
| [041: Log Write Action](041-log-write.md) | Implemented |
| [042: SSH Run Action](042-ssh-run.md) | Partially implemented |
| [043: SFTP Transfer Actions](043-sftp-transfer.md) | Partially implemented |
| [044: Mail Send Action](044-mail-send.md) | Partially implemented |
| [045: HTTP Request Action](045-http-request.md) | Partially implemented |
| [046: PostgreSQL Actions](046-postgres.md) | Partially implemented |
| [047: SQLite Actions](047-sqlite.md) | Partially implemented |
| [048: DuckDB and Action Bundles](048-duckdb-action.md) | Partially implemented |
| [049: Data Actions](049-data.md) | Partially implemented |
| [050: Outputs Write Action](050-outputs.md) | Implemented |
| [051: Artifact Actions](051-artifact.md) | Partially implemented |
| [052: File Actions](052-file.md) | Partially implemented |
| [053: Archive Actions](053-archive.md) | Partially implemented |
| [054: Template Action](054-template.md) | Partially implemented |
| [055: Git Checkout Action](055-git-checkout.md) | Partially implemented |
| [056: S3 Actions](056-s3.md) | Partially implemented |
| [057: Redis Actions](057-redis.md) | Partially implemented |
| [058: JQ Filter Action](058-jq-filter.md) | Partially implemented |
| [059: Chat Completion Action](059-chat-completion.md) | Partially implemented |
| [060: Node Script Action](060-node-script.md) | Partially implemented |
| [061: Python Script Action](061-python-script.md) | Partially implemented |
| [062: dbt Action](062-dbt.md) | Partially implemented |
| [063: Schedule Descriptors](063-schedule.md) | Implemented |
| [064: Dry-Run Step Checks](064-dry-run-step-checks.md) | Implemented |
| [067: Harness](067-harness.md) | Partially implemented |
| [068: State Executor](068-state.md) | Implemented |
| [069: Secrets Providers](069-secrets-providers.md) | Partially implemented |
| [070: Runtime Profiles](070-runtime-profiles.md) | Partially implemented |
| [071: Decision Evaluation Action](071-decision-evaluate.md) | Implemented |
| [072: Browser Actions](072-browser.md) | Partially implemented |
| [073: Mailbox Actions](073-mailbox-actions.md) | Partially implemented |
| [074: Computer Actions](074-computer.md) | Partially implemented |
| [075: Repeat Policy](075-repeat-policy.md) | Implemented |
| [076: CLI Run Parameter Input](076-cli-run-params.md) | Implemented for local commands |
| [077: XLSX Actions](077-xlsx.md) | Implemented |
| [078: JS Run Action](078-js-run.md) | Implemented |
| [079: Browser Sessions](079-browser-session.md) | Implemented for local commands |
| [080: DAG Restart Policy](080-restart-policy.md) | Implemented |
| [081: ClickHouse Action](081-clickhouse.md) | Partially implemented |
| [082: Watched Folders](082-watch.md) | Implemented |
| [083: Continuous Runs](083-continuous-runs.md) | Partially implemented |
| [084: Business Calendars](084-business-calendars.md) | Implemented |
| [085: Scheduler High Availability](085-scheduler-ha.md) | Partially implemented |
| [086: Backfill](086-backfill.md) | Partially implemented |
| [087: Label Filters](087-label-filters.md) | Implemented |
| [088: Node Inventory](088-node-inventory.md) | Partially implemented |
| [089: Node Targeting](089-node-targeting.md) | Partially implemented |
| [090: Agent Tools](090-agent-tools.md) | Partially implemented |
| [091: Agent Node](091-agent-node.md) | Partially implemented |
| [093: Model Connections](093-model-connections.md) | Partially implemented |
| [094: Model Gateway](094-ai-gateway.md) | Partially implemented |
| [095: MCP Servers](095-mcp-servers.md) | Partially implemented |
| [096: Skills](096-skills.md) | Partially implemented |
| [097: Derived Dates](097-derived-dates.md) | Implemented |
| [098: MCP Call Action](098-mcp-call.md) | Implemented |
| [099: A2A Actions](099-a2a.md) | Implemented |
| [100: Service Run History](100-service-run-history.md) | Implemented |
| [101: Workflow Tests](101-workflow-tests.md) | Implemented |
| [102: Namespaces](102-namespaces.md) | Partially implemented |
| [103: Step Secrets](103-step-secrets.md) | Partially implemented |
| [106: DAG Outputs](106-dag-outputs.md) | Implemented |
| [107: Connections](107-connections.md) | Partially implemented |
| [108: Peer Transport and Worker Invites](108-peer-transport.md) | Partially implemented |
| [109: Login Shell PATH](109-login-shell-path.md) | Implemented |
| [110: Desktop Mode](110-desktop-mode.md) | Partially implemented |
| [111: A2A Agents](111-a2a-agents.md) | Implemented |
| [112: API Keys and Service Accounts](112-api-keys-and-service-accounts.md) | Implemented |
| [113: MCP Watch Tool](113-mcp-watch-tool.md) | Implemented |
| [114: Agent Conversations](114-agent-conversations.md) | Implemented |
| [115: MCP Sync Tool](115-mcp-sync-tool.md) | Implemented |
| [116: Workload Identity](116-workload-identity.md) | Implemented |
| [117: Sandboxed Steps](117-sandbox.md) | Implemented, in beta |
| [118: Step Holds](118-step-hold.md) | Implemented |
| [119: Waiting Before an Attempt](119-wait-for.md) | Partially implemented |

## Known gaps

Here, Dagu does not yet do what a spec says. The list is not complete.

| Spec | What Dagu does instead |
| --- | --- |
| [003](003-value-resolution.md) | A reference without a value in `working_dir` of a step becomes empty. The step can then run in the parent folder. |
| [007](007-value-resolution-steps.md) | A child run in the process of its parent can read the outputs of the parent's steps. |
| [013](013-step-run.md) | `dagu validate` accepts `shell_args` without `shell`, and `shell: direct`. The key `default_shell` of the configuration has no effect on a run that `dagu start` starts. |
| [018](018-parallel-and-foreach.md) | A `parallel` step that reaches its `timeout_sec` ends `partially_succeeded` when a child run has finished, and so does one with a child DAG that does not exist. In a `foreach` body, the steps of all routes of a `router.route` step run, unless they name the router in `depends`. |
| [020](020-mcp-server.md) | A failed `resources/read` returns a JSON-RPC error in place of the error object. It also ignores some wrong parameters. `dagu_read` has neither of these gaps. |
| [023](023-preconditions.md) | With `action: exec`, a command condition is never met. An error in a condition of a step ends the run as `aborted`, and stops independent steps. |
| [040](040-router-route.md) | When a router with `continue_on` has a `num:` route and its value is no number, the steps of other routes that match still run. The run ends as `aborted`, not `failed`. |
| [059](059-chat-completion.md), [090](090-agent-tools.md), [091](091-agent-node.md), [106](106-dag-outputs.md) | A DAG as a tool does not return its results or the values of `outputs.write` to the model. |
| [064](064-dry-run-step-checks.md) | `dagu dry` calls the model of a DAG with `type: agent`, and repeats a step with `repeat_policy`. |
| [077](077-xlsx.md) | A whole number without quotes, such as `1000` in `where`, does not match a text such as `1,000`. The text `"1000"` does. |
| [083](083-continuous-runs.md) | A step on a worker has no history, and its log has no limit. The log API takes no time parameters. When the timeout of the DAG ends the step, the log lacks the output of the last execution. |
| [086](086-backfill.md) | Slots that pass while a run waits for the conditions of a `wait_for` do not count as missed. |
| [090](090-agent-tools.md) | `tool_for` is an unknown field. Canvas has no slots for the tools of a handler. |
| [093](093-model-connections.md) | The step status lacks the connection, the effort level and the version of the CLI. The run page does not offer Rotate after `key_rejected`. The Connections page does not name the DAGs that use a connection. |
| [094](094-ai-gateway.md) | The keys `ai.relay.*` do not exist. |
| [095](095-mcp-servers.md) | The editor does not warn about tools outside `unattended`. The row of a connection with a fixed token does not list its DAGs. |
| [098](098-mcp-call.md) | The MCP server gets no `notifications/cancelled`. |
| [102](102-namespaces.md) | The Namespaces page cannot end the record of a file that runs in place, and does not list the settings to add to the base config. |
| [107](107-connections.md) | The editor does not warn when `http.request` or a mail step uses an app with `agent`. |
| [115](115-mcp-sync-tool.md) | `publish` fails with `unauthorized`, not with `push_off`, while publishing is off. |
| [119](119-wait-for.md) | `wait_for` takes only a URL, or an object with `url` and `timeout_sec`. The fields `wait_timeout_sec` and `on_wait_timeout` do not exist, and `defaults` cannot have `wait_for`. A handler without a longest wait does not load. A stop does not end the wait of a handler. An answer with the status `502`, `503` or `504` ends a wait. `dagu validate` does not warn about a wait without limit. The API has `waitingFor.host` in place of `kind`, `target` and `reason`. Lists of runs, `dagu status` and MCP do not show a wait. When the timeout of the DAG ends the wait of a step with its own `timeout_sec`, the step is `failed`, not `aborted`. |

**Writing guidelines:**

- Describe observable behavior in a way that cannot be misinterpreted.
- Write specs as observable contracts, not explanations of implementation.
- Keep each file focused on one topic.
- Keep each spec scoped to one owner and explicitly say what it does not define.
- Keep implementation state in the tables above, not in the specs.
- Every numbered spec must include a `Scope` section.
- Name numbered specs with numeric prefixes to show reading order, such as `001-language.md`.
- Define observable behavior, errors, side effects, and lifecycle effects.
- Include examples that can be used as test fixtures.
- Do not require control-plane behavior.
- Remove obsolete functionality or behavior unless an owning spec explicitly keeps it.
- Do not add tests that verify a functionality or behavior is removed.
- Spec is not implementation note. Only document normative behavior.

**Conformance test guidelines:**

- Put each spec's black-box tests in `conformance/<spec_slug>`.
- Put workflow examples in static YAML fixtures under `conformance/<spec_slug>/testdata`.
- Keep Go conformance tests as small tables over fixture filenames and expected outcomes.
- Do not generate DAG YAML dynamically in Go test code.
- Add a new fixture when a behavior needs a new workflow shape.
- Keep setup helpers limited to runtime files or directories that the static fixture needs.

**Each spec should document:**

| Section | Purpose |
| --- | --- |
| Scope | Behavior covered by the spec. |
| Goal | The reason this behavior needs a spec. |
| Behavior | Required behavior. |
| Errors | Invalid input, runtime failure, timeout, abort, and cleanup behavior. |
| Examples | Minimal cases that can become black-box tests. |
