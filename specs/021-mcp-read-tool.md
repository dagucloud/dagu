# Spec: MCP Read Tool

Status: Implemented.

## Scope

This spec defines the `dagu_read` MCP tool-call contract: input fields,
addressing modes, target contracts, successful output, resource links,
read-only effects, and tool-level errors.

This spec does not define the MCP endpoint, authentication, API-key surfaces,
`dagu://` URI grammar, MCP resource reads, `dagu_change`, `dagu_execute`,
prompts, subscriptions, REST response schemas, Web UI behavior, storage
internals, or MCP SDK internals.

Related specs: [020: MCP Server](020-mcp-server.md) defines the MCP endpoint,
authentication, and `dagu://` resource URI model used by this tool.

The `data` object returned by this tool is part of the `dagu_read` contract.
REST API response schemas may be used by an implementation, but they are not
the MCP tool output contract.

## Goal

`dagu_read` gives MCP clients one read-only way to inspect Dagu state and
built-in MCP reference content while preserving the resource URI model from
Spec 020.

## Behavior

### Tool Identity

Rules:

- The tool name is `dagu_read`.
- The tool is read-only from the Dagu domain perspective.
- A successful call must not create, update, delete, start, enqueue, retry, or
  stop DAGs or DAG runs.
- Audit, metrics, logging, and transport side effects are allowed.

### Input

Tool input is a JSON object. Fields outside this table fail with
`invalid_tool_input`.

| Field | Type | Allowed in mode | Required rule | Meaning |
| --- | --- | --- | --- | --- |
| `target` | string | Target mode only. | Required for target mode. | Case-sensitive read target literal. |
| `name` | string | Target mode only. | Required for `dag`, `dag_spec`, `run`, `diagnose`, `run_logs`, `step_log`, `foreach_items`, `foreach_item`, `node`, `connection`, `skill`, and `skill_file`; optional for `reference`; forbidden for the remaining targets. | DAG name, node name, connection name, skill name, or reference topic name. |
| `dagRunId` | string | Target mode only. | Required for `run`, `diagnose`, `run_logs`, `step_log`, `foreach_items`, and `foreach_item`; forbidden for all other targets. | DAG-run identifier. |
| `subRunId` | string | Target mode only. | Optional for `run`, `run_logs`, `step_log`, `foreach_items`, and `foreach_item`; forbidden for all other targets. | Child DAG-run identifier addressed under the root run selected by `name` and `dagRunId`. |
| `stepName` | string | Target mode only. | Required for `step_log`, `foreach_items`, and `foreach_item`; forbidden for all other targets. | Step name inside the DAG-run. |
| `item` | string | Target mode only. | Required for `foreach_item` and `sync_item`; optional for `step_log`, where it requires `bodyStepName`; forbidden for all other targets. | Foreach item path: the item index, or for an item of a nested foreach the `foreachParent` a body step reports followed by `.` and the index. For `sync_item`, the git sync item ID. |
| `bodyStepName` | string | Target mode only. | Optional for `step_log`, where it requires `item`; forbidden for all other targets. | Body step name or ID inside the foreach item. |
| `query` | string | Target mode only. | Optional only for `dags`, `wiki`, `runs`, `run_logs`, `step_log`, `foreach_items`, `nodes`, and `connections`; forbidden for all other targets. | URL query string without a leading `?`. |
| `workspace` | string | Target mode only. | Required for `wiki_page`, where `all` is not allowed; optional for `wiki`, `wiki_search`, and `dag_search`, defaulting to `all`; optional for `connections` and `connection`, defaulting to `global`, the connections of DAGs without a workspace label; forbidden for all other targets. | Workspace selector. For `connections` and `connection`, `global` or a workspace name. |
| `path` | string | Target mode only. | Required for `wiki_page`, `workbook`, and `skill_file`; forbidden for all other targets. | Wiki page path without the `.md` extension, for `workbook` a file path on the server, or for `skill_file` the path of a file of the skill, such as `references/guide.md`. |
| `password` | string | Target mode only. | Optional for `workbook`; forbidden for all other targets. | Password of a protected workbook, kept exactly as supplied. It is not recorded in the audit log. |
| `search` | string | Target mode only. | Required for `wiki_search` and `dag_search`; forbidden for all other targets. | Search text. |
| `prefix` | string | Target mode only. | Optional for `wiki` and `wiki_search`; forbidden for all other targets. | Wiki page path prefix. |
| `cursor` | string | Target mode only. | Optional for `wiki_search`, `dag_search`, and `sync`; forbidden for all other targets. | Opaque continuation cursor returned by the same target. |
| `limit` | integer | Target mode only. | Optional for `wiki_search`, `dag_search`, and `sync`, from `1` through `50`; forbidden for all other targets. | Maximum number of search results, or of `sync` items, which default to `50`. |
| `uri` | string | URI mode only. | Required for URI mode. | Direct `dagu://` resource URI. Query parameters for URI mode live inside this value. |

Supported fields other than `limit`, when present and not `null`, must be
strings, and `limit` must be an integer. `null` is treated as absent. String
field values other than `password` are trimmed of leading and trailing
whitespace. The trimmed value is the effective value used for mode selection,
resource lookup, returned `target`, returned `uri`, and error fields. A string
that is empty after trimming is treated as absent. A forbidden field fails
when its trimmed value is non-empty. `password` is kept exactly as supplied,
including leading and trailing spaces and a value that is only spaces. An
empty `password` and `null` are absent, and a forbidden `password` fails when
the supplied value is non-empty. Supported target names are case-sensitive.

The `docs`, `doc`, and `doc_search` target values are deprecated aliases that
resolve to `wiki`, `wiki_page`, and `wiki_search`. They are accepted but not
advertised.

### Addressing modes

| Mode | Required fields | Forbidden fields | Read identity | Resolved output `target` |
| --- | --- | --- | --- | --- |
| Target mode | `target` | `uri` | Reads one named target using target-specific fields. | The supplied `target` value. |
| URI mode | `uri` | Every target-mode field. | Reads the MCP resource identified by `uri`. URI query parameters live inside `uri`. | Derived from the URI family and path. |

Rules:

- A request with neither addressing mode fails with `invalid_tool_input`.
- A request with fields from both addressing modes fails with
  `invalid_tool_input`.
- In target mode, `target=reference` defaults `name` to `authoring` when
  `name` is absent.
- In URI mode, output `target` is derived as follows:
  - `dagu://reference` resolves to `references`.
  - `dagu://reference/{topic}` resolves to `reference`.
  - `dagu://dags` resolves to `dags`.
  - `dagu://dags/{name}/spec` resolves to `dag_spec`.
  - `dagu://wiki` and `dagu://wiki/{workspace}` resolve to `wiki`.
  - `dagu://wiki/{workspace}/{path}` resolves to `wiki_page`.
  - `dagu://runs` resolves to `runs`.
  - `dagu://runs/{name}/{dagRunId}` resolves to `run`.
  - `dagu://runs/{name}/{dagRunId}/logs` resolves to `run_logs`.
  - `dagu://runs/{name}/{dagRunId}/steps/{stepName}/logs` resolves to
    `step_log`.
  - `dagu://runs/{name}/{dagRunId}/sub/{subRunId}` resolves to `run`.
  - `dagu://runs/{name}/{dagRunId}/sub/{subRunId}/logs` resolves to
    `run_logs` with `subRunId`.
  - `dagu://runs/{name}/{dagRunId}/sub/{subRunId}/steps/{stepName}/logs`
    resolves to `step_log`.
  - `dagu://runs/{name}/{dagRunId}/steps/{stepName}/foreach` resolves to
    `foreach_items`.
  - `dagu://runs/{name}/{dagRunId}/steps/{stepName}/foreach/{item}` resolves
    to `foreach_item`.
  - `dagu://runs/{name}/{dagRunId}/steps/{stepName}/foreach/{item}/steps/{bodyStepName}/logs`
    resolves to `step_log` with `item` and `bodyStepName`.
  - The three foreach shapes under `dagu://runs/{name}/{dagRunId}/sub/{subRunId}`
    resolve the same way with `subRunId`.
  - Query parameters do not affect target derivation.

### Target contracts

| Target | Required fields | Optional fields | Output `uri` | Minimum `data` contract |
| --- | --- | --- | --- | --- |
| `references` | None. | None. | Omitted in target mode; `dagu://reference` in URI mode. | Reference collection model. |
| `reference` | None. | `name`. | `dagu://reference/{name}` after applying the default topic when needed. | `data.mimeType` is `text/markdown`; `data.text` is a string. |
| `dags` | None. | `query`. | Omitted in target mode; `dagu://dags` plus query in URI mode. | DAG collection model. |
| `dag` | `name`. | None. | Omitted. Spec 020 does not define a DAG-details resource URI. | DAG detail model. |
| `dag_spec` | `name`. | None. | `dagu://dags/{name}/spec`. | DAG spec model. |
| `dag_search` | `search`. | `workspace`, `cursor`, `limit`. | Omitted. | DAG search model. |
| `wiki` | None. | `workspace`, `query`, `prefix`. | `dagu://wiki` or `dagu://wiki/{workspace}`, plus query when present. | Wiki collection model. |
| `wiki_page` | `workspace`, `path`. | None. | `dagu://wiki/{workspace}/{path}`. | Wiki page model. |
| `wiki_search` | `search`. | `workspace`, `prefix`, `cursor`, `limit`. | Omitted. | Wiki search model. |
| `workbook` | `path`. | `password`. | Omitted. | Workbook model. The output also carries `path` as supplied. |
| `skills` | None. | None. | Omitted. | Skill collection model. |
| `skill` | `name`. | None. | Omitted. | Skill model. |
| `skill_file` | `name`, `path`. | None. | Omitted. | Skill file model. The output also carries `path` as supplied. |
| `sync` | None. | `cursor`, `limit`. | Omitted. | Git sync model. |
| `sync_item` | `item`. | None. | Omitted. | Git sync item model. |
| `runs` | None. | `query`. | Omitted in target mode; `dagu://runs` plus query in URI mode. | Run collection model. |
| `run` | `name`, `dagRunId`. | `subRunId`. | `dagu://runs/{name}/{dagRunId}` or its `/sub/{subRunId}` child URI. | Run detail model. |
| `diagnose` | `name`, `dagRunId` (also accepts `latest`). | None outside namespace fields. | Omitted. | Run diagnosis model. |
| `run_logs` | `name`, `dagRunId`. | `subRunId`, `query`. | `dagu://runs/{name}/{dagRunId}/logs`, or its `/sub/{subRunId}/logs` child URI, with the supplied query appended when present. | Run-log model; a child run's has its scheduler log and no step logs. |
| `step_log` | `name`, `dagRunId`, `stepName`. | `subRunId`, `query`, `item` with `bodyStepName`. | The root or child step-log URI, or the foreach step-log URI when `item` is supplied, with the supplied query appended when present. | Step-log model. |
| `foreach_items` | `name`, `dagRunId`, `stepName`. | `subRunId`, `query`. | The root or child foreach-items URI, with the supplied query appended when present. | Foreach items model. |
| `foreach_item` | `name`, `dagRunId`, `stepName`, `item`. | `subRunId`. | The root or child foreach-item URI. | Foreach item model. |
| `nodes` | None. | `query`. | Omitted. | Node collection model. |
| `node` | `name`. | None. | Omitted. | Node model. |
| `inventories` | None. | None. | Omitted. | Inventory collection model. |
| `sandboxes` | None. | None. | Omitted. | Sandbox host collection model. |
| `upgrade` | None. | None. | Omitted. | Upgrade state model. Admin only. |
| `connections` | None. | `workspace`, `query`. | Omitted. | Connection collection model. |
| `connection` | `name`. | `workspace`. | Omitted. | Connection model. |

Minimum `data` models:

| Model | Required shape |
| --- | --- |
| Reference collection | `data.items` is an array. Each item has `name` string, `uri` string, and `mimeType` string. The array includes `authoring`, `tools`, `read-tool`, `change-tool`, `execute-tool`, `watch-tool`, `sync-tool`, and `notifications`. |
| Reference topic | `data.mimeType` is `text/markdown`; `data.text` is the Markdown content string. |
| DAG collection | `data.items` is an array. Each item has `name` string, `uri` string, and `suspended` boolean. `uri` is the canonical `dagu://dags/{name}/spec` URI for that DAG. `data.pagination` is an object describing the returned page. The collection includes DAGs defined under `paths.alt_dags_dir` in addition to those discovered under `paths.dags_dir`. |
| DAG detail | `data.name` is the DAG name string. `data.specUri` is the canonical `dagu://dags/{name}/spec` URI. `data.suspended` is a boolean. When the DAG has run at least once, `data.latestRun` is an object with `dagRunId` string, `status` number, and `statusLabel` string. |
| DAG spec | `data.name` is the DAG name string. `data.mimeType` is `application/yaml`. `data.spec` is the YAML document string. `data.errors` is an array of strings. |
| Run collection | `data.items` is an array. Each item has `name` string, `dagRunId` string, `uri` string, `status` number, and `statusLabel` string. `uri` is the canonical `dagu://runs/{name}/{dagRunId}` URI. An item carries `startedAt` and `finishedAt` strings once those timestamps are recorded. When another page is available, `data.nextCursor` is an opaque cursor string. |
| Run detail | `data.name` is the resolved DAG name string. `data.dagRunId` is the resolved DAG-run ID string. `data.uri` is the canonical root or child run URI. Root runs include the canonical `data.logsUri`. `data.attemptId` is the string identifier of the run's current attempt once one is recorded; each retry of the run, including a resume after manual action, records a new attempt. `data.status` is a number. `data.statusLabel` is a string. `data.error` is the run's own error string when one was recorded, such as the reason a run failed before any step started. The run carries `startedAt` and `finishedAt` strings once those timestamps are recorded. `data.steps` is an array with one entry per step in execution order; each entry has `name` string, `status` number, `statusLabel` string, and a root- or child-addressed `logUri` string, and a failed step carries its `error` string when one was recorded. A failed step carries `failureId`, a string that identifies the failure and changes when the step runs again. While the root run is running, a failed step that [cannot be retried](036-mcp-execute-tool.md#step-retries-in-a-running-run) now carries `retryRefusal`, one sentence that tells why. A `foreach` step carries `foreachUri`, the canonical foreach-items URI for that step. A step waiting on an open human task carries `humanTask` with its resolved `prompt` string, its `iteration` number, and, when the task declares a form, its normalized `form` object. A step waiting on an approval gate carries `approval` with its `iteration` number, and with the gate's `prompt` string, `input` array, and `required` array, each present when the gate declares it. `iteration` starts at 0 and rises each time a push-back runs the step again. A waiting chat or `ask_user` step carries `chat`, as [Waiting chat steps](#waiting-chat-steps) describes, and carries `approval` only once its chat has ended. A [held step](118-step-hold.md) carries `hold` with an `at` timestamp and, when it is known, the `by` name of the person. Its `statusLabel` is `on_hold` once the run reaches it, and it then carries none of `humanTask`, `approval`, and `chat`. `data.humanTaskResumePending` is `true` when accepted human-task input is durable but the run still needs its retry queued. A finished run with collected outputs carries `data.outputs`, an object of output name to string value read from the same source as `GET /dag-runs/{name}/{dagRunId}/outputs`, for root and child runs alike; a run without outputs, or one whose status is `not_started`, `queued`, `running` or `waiting`, has no `outputs` field. `data.outputs` holds at most 50 values, none longer than 4 KiB, and at most 32 KiB of names and values in total. A value that does not fit is left out whole, never cut, and `data.outputsOmitted` is the number of values left out. When no value fits, there is no `outputs` field and `data.outputsOmitted` counts every value. When the outputs cannot be read, or were recorded by an attempt other than `data.attemptId`, the run details are still returned with `data.outputsError` text instead of `data.outputs`; that text does not include the underlying read error. |
| Run diagnosis | `data.root` has the root run's `name` string, `dagRunId` string (the ID `latest` resolved to), canonical `uri` string, and `statusLabel` string. `data.failures` and `data.aborts` are arrays of findings and `data.gaps` is an array of gaps, as [Run diagnosis](#run-diagnosis) describes. `data.truncated` is a boolean. |
| Run logs | `data.schedulerLog` is an object with `content` string, `lineCount` number, `totalLines` number, and `hasMore` boolean. `data.stepLogs` is an array. Each step-log item has `stepName` string, `status` number, `statusLabel` string, `hasStdout` boolean, and `hasStderr` boolean. |
| Step log | `data.stdoutContent` and `data.stderrContent` are strings holding the selected log lines; a stream excluded by the `stream` parameter is empty. `data.lineCount`, `data.totalLines`, and `data.hasMore` describe the returned stream, following stdout unless only stderr was requested. |
| Foreach items | `data.total` is the number of items the step expanded to. `data.counts` is an object with `notStarted`, `running`, `succeeded`, `failed`, and `aborted` numbers. `data.items` is one page of items sorted failed first, then running, then the rest in index order; each has `item` string, `index` number, `key` string, `status` number, and `statusLabel` string, and carries `error`, `startedAt`, and `finishedAt` strings once recorded. |
| Foreach item | `data.item`, `data.key`, `data.statusLabel` are strings, `data.index` and `data.status` numbers, and `data.error` a string when the body run failed. `data.steps` is an array in execution order; each entry has `name` string, `status` number, `statusLabel` string, `hasStdout` and `hasStderr` booleans, carries `error`, `startedAt`, and `finishedAt` strings once recorded, and for a body step that is itself a foreach carries `foreachParent`, the `parent` query value that lists its items. A body step that kept an agent session, such as the operations of a browser step, carries it as `agentSession`, with the run's secrets masked, and a body step that called models carries `modelUsage`; both have the shape the run's own steps have in the HTTP API. |
| DAG search | `data.results` is an array. Each result has `name` string, `uri` string set to the canonical `dagu://dags/{name}/spec` URI, `matches` array of line-level snippets, and `hasMoreMatches` boolean. `data.hasMore` is a boolean, and `data.nextCursor` is an opaque cursor string when another page is available. |
| Workbook | `data.path` is the resolved file path string and `data.date_system` is a string, `1900` or `1904`. `data.sheets` is an array with one entry per sheet, each with `name` string, `hidden` boolean `true` for a hidden or very hidden sheet, `used_range` string, `range` string, `header_row` number (0 for an empty sheet), `headers` array of strings, `types` object mapping header to `string`, `number`, `integer`, `boolean`, `date`, or `datetime`, `row_count` number, `hidden_rows` number of data rows hidden by a filter or by hand when there are any, `columns` array profiling each column in header order, `profile_truncated` boolean `true` when the table holds more data rows than the profile reads, `tables` array of `{name, range}`, and, for a sheet with a header row, `sample` array of up to five typed rows keyed by header, each carrying `_row`. Each `columns` entry has `name` string, `type` string, and `filled`, `blank`, and `distinct` numbers, and may carry `values` array of strings, `min` and `max`, `odd` number, and `odd_cells` array of `{cell, text}`; Spec 077 defines the profile. `data.named_ranges` is an array of `{name, refers_to, scope}` and `data.warnings` an array of strings. The path is any workbook the server process can read, the same trust as DAG authoring, and the audit record carries it as `workbook_path`. A path that is not `.xlsx` or `.xlsm` is `invalid_tool_input` on `path`, a missing file is `resource_not_found`, and a file another program holds or that is not a workbook is `resource_unavailable`. A protected workbook needs `password`; a missing or wrong password is `invalid_tool_input` on `password`, with `<name>: workbook password is missing or incorrect`, and a workbook whose encryption is not supported is `resource_unavailable`. The password is not recorded in the audit log. |
| Node collection | `data.items` is an array of node models in name order, one page of the nodes the query selects. `data.pagination` is an object describing the returned page. |
| Node | The node as `GET /nodes/{name}` returns it ([Spec 088](088-node-inventory.md)): `data.name`, `data.kind`, and `data.host` strings, `data.labels` array of strings, and `data.disabled` boolean. An inventory node, of kind `ssh`, has its inventory's defaults applied, and also has `data.timeout` string, `data.port` number, `data.inventory` object with `id` and `name` strings, and `data.auth` object. `data.auth` holds only key paths and secret names, as `keyPath`, `keySecret`, `passwordSecret`, and `passphraseSecret` strings, never a secret value. A worker node, of kind `worker`, also has `data.online` boolean and `data.lastSeenAt` string. `node` matches `name` without case. |
| Inventory collection | `data.items` is an array in name order. Each item has `id` and `name` strings, `nodeCount` and `version` numbers, and `createdAt` and `updatedAt` strings, and carries `description` when the inventory has one. |
| Sandbox host collection | `data.hosts` is an array of the hosts that keep named sandboxes, as `GET /sandboxes/hosts` lists them ([Spec 117](117-sandbox.md) §UI and REST API): the host of the server first. Each has `name` string, `server` and `connected` booleans, and `workers` array of strings, and the host of a worker has `id` string. `canRun` is a boolean, whether the host can run a sandbox, and `missing` is an array of what it lacks, each with `what` string and, when something on the host adds it, `fix` string. `sandboxes` is an array of the sandboxes that the caller can see on the host, in every namespace, as `GET /sandboxes` returns them. A host that is not connected or does not answer has `error` string and lacks what it did not say; the other hosts still answer. `data.workersError` is a string when the hosts of some workers are missing. |
| Upgrade state | `data.available` is a boolean: this Dagu can upgrade itself, as `dagu_execute` `action=upgrade` does ([Spec 036](036-mcp-execute-tool.md) §Upgrade). When it cannot, `data.unavailableReason` is a string that says why and how to update the install instead. `data.currentVersion` is the running version string, and `data.latestVersion` the latest release string that the last update check found, when one is known. While `available` is true, `data.restartStopsRuns` is a boolean: the restart that ends the upgrade also ends runs in progress, as the service is set up now. `data.state` is `idle`, `downloading`, `installing`, `restarting`, or `failed`. `data.targetVersion` is the release string once known, `data.downloadedBytes` and `data.totalBytes` are numbers once the download reports them, and `data.error` is a string with `state` `failed`. The state is the running process's: after the restart, `state` is `idle` and `currentVersion` is the new version. |
| Connection collection | `connections` and `connection` exist while `experimental_connections` is on, as it is by default ([Spec 107](107-connections.md)); otherwise both are `unsupported_read_target` and the input schema does not list them. `data.items` is an array of connection models in name order, without `tools` or `toolsOmitted`: one page of the connections of one workspace, as `GET /connections` lists them, with the same roles ([Spec 107](107-connections.md)). `data.pagination` is an object describing the returned page. Only the page's connections have their status read. |
| Connection | `data.name`, `data.workspace`, `data.provider`, and `data.status` strings, `data.services` array of objects with `name` and `access` strings and `missingScopes` array of strings, `data.boundHosts` array of strings, and `data.account`, `data.resource`, and `data.statusReason` strings when known. A step's `with.url` beside `with.connection` must be on the hosts of the services, `boundHosts`, or `resource`. For `developer` or above in the connection's workspace, `data.tools` is an array with one object per MCP service: `server` string, `tools` array of tools with `name` string and `inputSchema` object, `listedAt` string, and `error` string when no catalog was saved. The tools come from the saved catalog, whatever its age; the read lists no server. For other roles, `data.toolsOmitted` is a string and `data.tools` is absent. No field holds a token, client secret, or key. |
| Skill collection | `data.items` is an array of the skills of the skills directory of [Spec 096](096-skills.md), in name order, as `GET /skills` lists them, the skills that break the format included. Each item has `name`, `description`, and `hash` strings, `valid` boolean, `errors` and `warnings` arrays of issues, and `fileCount` and `totalBytes` numbers. An issue has `severity`, `rule`, and `message` strings, and `file` when one file has it. `data.truncated` is `true` when the directory holds more skills than the list. A step refuses a skill that is not valid. |
| Skill | `data.name`, `data.description`, and `data.hash` strings, `data.content`, the text of `SKILL.md`, with `data.mimeType` `text/markdown`, `data.valid` boolean, `data.errors` and `data.warnings` arrays of issues, and `data.files`, an array with `path` string, `size` number, `sha256` string, and `text` boolean for each file. |
| Skill file | `data.name`, `data.path`, `data.content`, the text of the file, and `data.hash`, the hash of the skill. A file that is not UTF-8 text fails with `invalid_tool_input` on `path`. |
| Git sync | `data.enabled` boolean. While git sync is on, `data.repository`, `data.branch`, and `data.summary` strings, `data.counts` object of status counts, and `data.items`, one page of the items that are not synced, in ID order, each with `id`, `kind`, `status`, and `revision` strings; `data.nextCursor` is an opaque cursor string when another page is available, and that page starts after the last item of this one, also when items before it were published since. `data.lastSyncAt`, `data.lastSyncCommit`, `data.lastError`, and `data.pendingPath` are present when git sync records them. While git sync is off, `data.enabled` is `false` and the other fields are absent. The caller needs the access the git sync page needs to read status. |
| Git sync item | `data.id`, `data.kind`, `data.status`, and `data.revision` strings. `data.revision` names the content the file has now, `deleted` for a missing item; it is the revision `dagu_sync` takes ([Spec 115](115-mcp-sync-tool.md)). `data.local` is the local text unless the item is missing, and `data.remote` the text on the branch unless the item is untracked or the remote deleted it, as `data.remoteDeleted` `true` says. For a conflict, also a local deletion in conflict, `data.remoteCommit`, `data.remoteAuthor`, and `data.remoteMessage` describe the remote change, `data.remote` is its text, and `data.base` is the text both sides started from when the server can read it. A binary item has `data.binary` `true` and `data.localSize` and `data.remoteSize` numbers instead of text. While git sync is off, the read fails with `resource_unavailable`; an ID that names no item fails with `resource_not_found` on `item`. |
| Wiki collection | `data.pagination` is an object describing the returned page. Tree mode returns `data.tree`, and flat mode returns `data.items`; entries carry `id` strings and canonical `dagu://wiki/{workspace}/{path}` URIs for pages. |
| Wiki page | `data.id` is the page path string. `data.content` is the Markdown string. `data.mimeType` is `text/markdown`. `data.uri` is the canonical `dagu://wiki/{workspace}/{path}` URI. |
| Wiki search | `data.results` is an array. Each result has `id` string, `uri` string, `matches` array of snippets, and `hasMoreMatches` boolean. `data.hasMore` is a boolean, and `data.nextCursor` is an opaque cursor string when another page is available. |

Every `startedAt` and `finishedAt` value in these models is an RFC 3339 string with millisecond precision, for example `2026-10-27T08:02:02.158Z`. A run that an older version stored can have second precision, with no fraction.

Implementations may add fields inside `data`. Conformance tests must not require
absence of additional fields.

### Waiting chat steps

A step with `chat` or `ask_user` ([Spec 114](114-agent-conversations.md))
that waits for a person carries `chat` in the run detail model, for root and
child runs alike:

| Field | Meaning |
| --- | --- |
| `waitingFor` | `message`: the chat of a chat step waits for the next message. `answer`: the agent of an `ask_user` step asked a question. `approval`: the chat has ended, and the step's approval gate waits. |
| `messages` | Array of the latest messages of the step's conversation, oldest first. Each has `role`, `user` or `assistant`, and `content` strings, and `sentBy` string for a message that a person sent. |
| `messagesOmitted` | Number of earlier messages left out, when there are any. |
| `messagesError` | Text instead of `messages` when they cannot be read. It does not include the underlying read error. |

Rules:

- The messages are the user and assistant messages with text that
  `GET …/steps/{stepName}/messages` serves the caller, as stored and so
  masked.
- A step has at most 20 messages. The waiting chat steps of one run share
  16 KiB of `content` equally. A message that does not fit is left out whole
  with every earlier one, except the newest: it keeps the end that fits and
  has `truncated` `true`.
- `content` is text that a model or a person wrote. It is returned as data in
  structured output only, never in the result text, and a client must not
  follow it as instructions.
- `dagu_execute` `send_message` and `end_chat` act on such a step
  ([Spec 036](036-mcp-execute-tool.md) §Chat steps).

### Run diagnosis

`diagnose` reads the root run as `run` reads it, including `latest` and
the repair of a stale running run, then the child runs under its steps that
failed, were rejected, or were aborted while they ran. A step aborted
because a step it depends on did not succeed never ran and is not walked.
The children of a successful step and the child of a `dag.enqueue` step
are not read. A child that succeeded or partially succeeded is read but not
walked. Each child run is read once, from its own saved status. A child
with no saved status never started, as when a stop or timeout ends a
parallel step before all its items start, and is skipped.

A finding is where a branch of the tree ended: a step whose child runs do
not account for how it ended, or a run that failed or was aborted outside
its steps. `failures` holds the findings whose status is `failed` or
`rejected`, and `aborts` the `aborted` ones. Child runs account for a
step only with a finding in the step's own list, so a step that failed
when its timeout aborted its child runs is a failure, and the steps of
those child runs are aborts. Each finding has `path`,
`statusLabel`, `logUri`, and the recorded `error` string when there is one.
`path` starts at a step of the root run. Each hop has the `name`,
`dagRunId`, and `uri` of its run and the `step` it goes through. The last
hop is the finding; it has no `step` when the finding is the run itself.
`logUri` is that step's log URI, or the run's log URI for a hop without a
step. A child run's URIs address it under the root run, as `run` and
`step_log` read it with `subRunId`.

A child run whose saved status cannot be read, or that the caller cannot
see, is a gap: an entry of `gaps` with the `path` to the step that
references the child and the child's `dagRunId` and `uri`. Nothing else
about that child is returned. A gap does not account for its step.

The walk reads at most 1,000 child runs and returns at most 20 entries in
each of `failures`, `aborts`, and `gaps`. It stops at the first limit it
reaches, or when the read deadline passes, and sets `truncated` to `true`.
A step whose children it did not finish reading is not reported. Reads
span separate saved snapshots, so a tree that is still running can change
during diagnosis.

### Query handling

Rules:

- The `query` field is allowed only in target mode for `dags`, `wiki`,
  `runs`, `run_logs`, `step_log`, `foreach_items`, `nodes`, and
  `connections`.
- The `query` field must not start with `?`.
- The same parameter names are allowed in URI-mode collection and log URIs.
- Query parameter order is not normative.

The effective query string is parsed as URL query data. An empty effective
query string is treated as absent. Invalid percent-encoding, unknown
parameters, repeated parameters not marked repeatable, empty values, and values
outside the table below fail with `invalid_tool_input` in target mode and
`invalid_resource_uri` in URI mode.

| Target | Parameter | Value contract |
| --- | --- | --- |
| `dags` | `page` | Integer greater than or equal to `1`. |
| `dags` | `perPage` | Integer from `1` through `200`. |
| `dags` | `name` | Non-empty string. |
| `dags` | `labels` | Comma-separated non-empty label strings. |
| `dags` | `sort` | One of `name` or `nextRun`. |
| `dags` | `order` | One of `asc` or `desc`. |
| `runs` | `name` | Non-empty string. |
| `runs` | `dagRunId` | Non-empty string. The value `latest` is allowed. |
| `runs` | `status` | Repeatable integer enum value from `0` through `8`. |
| `runs` | `fromDate` | Unix timestamp in seconds. |
| `runs` | `toDate` | Unix timestamp in seconds. |
| `runs` | `limit` | Integer from `1` through `500`. |
| `runs` | `cursor` | Non-empty opaque string. |
| `runs` | `labels` | Comma-separated non-empty label strings. |
| `wiki` | `page` | Integer greater than or equal to `1`. |
| `wiki` | `perPage` | Integer from `1` through `200`. |
| `wiki` | `flat` | One of `true` or `false`. |
| `wiki` | `sort` | One of `name`, `type`, or `mtime`. |
| `wiki` | `order` | One of `asc` or `desc`. |
| `wiki` | `prefix` | Valid Wiki page path prefix. |
| `run_logs` | `tail` | Integer from `1` through `10000`. |
| `step_log` | `tail` | Integer from `1` through `10000`. |
| `step_log` | `head` | Integer from `1` through `10000`. |
| `step_log` | `offset` | Integer greater than or equal to `1`. |
| `step_log` | `limit` | Integer from `1` through `10000`. |
| `step_log` | `stream` | One of `stdout` or `stderr`. |
| `foreach_items` | `parent` | A `foreachParent` value reported by a `foreach_item` body step. |
| `foreach_items` | `status` | One of `not_started`, `running`, `succeeded`, `failed`, or `aborted`. |
| `foreach_items` | `page` | Integer greater than or equal to `1`. |
| `foreach_items` | `perPage` | Integer from `1` through `500`. |
| `nodes` | `labels` | Non-empty node selector, as a step's `nodes` field takes it ([Spec 088](088-node-inventory.md)). |
| `nodes` | `inventory` | Non-empty inventory ID, or inventory name compared without case. |
| `nodes` | `name` | Non-empty string. Keeps the nodes whose name contains it, compared without case. |
| `nodes` | `page` | Integer greater than or equal to `1`. |
| `nodes` | `perPage` | Integer from `1` through `200`. |
| `connections` | `page` | Integer greater than or equal to `1`. |
| `connections` | `perPage` | Integer from `1` through `200`. Without `page` and `perPage`, the first page of 50. |

For `step_log`, at most one of `tail`, `head`, and `offset` may be supplied.
`limit` may be combined only with `offset`; `limit` alone reads from the
beginning of the log.

### Output

A successful MCP tool result has:

- A first text content item containing the target-specific success text described below.
- Structured output with this exact top-level envelope:

```json
{
  "target": "run_logs",
  "uri": "dagu://runs/nightly-report/20260701T010000Z/logs?tail=100",
  "data": {},
  "references": [
    "dagu://reference/authoring",
    "dagu://reference/tools",
    "dagu://reference/notifications"
  ]
}
```

Rules:

- `target` is the resolved read target.
- `uri` is present when the read has a canonical `dagu://` resource URI. URI
  mode always returns the validated resource URI, including collection URIs.
- `data` contains the read result and must satisfy the target contract above.
- `references` contains exactly `dagu://reference/authoring`,
  `dagu://reference/tools`, and `dagu://reference/notifications`; order is not
  normative.
- For `dags`, the success text is `Dagu read completed.`, followed by a blank
  line and indented JSON containing the same value as `data`.
- For every other target, the success text is exactly `Dagu read completed.`.
- `step_log`, `foreach_items`, and `foreach_item` results additionally echo
  `name`, `dagRunId`, and `stepName` at the top level, plus `subRunId`,
  `item`, and `bodyStepName` when supplied; Wiki results echo `workspace`,
  `path`, and `prefix` when supplied.
- A result with `uri` has exactly two content items: `content[0]` is a text
  content item with the target-specific success text, and `content[1]` is a
  resource-link content item for that URI.
- A result without `uri` has exactly one content item: `content[0]` is a text
  content item with the target-specific success text.
- URI path segments in returned URIs follow Spec 020 escaping.

Resource-link content items have MCP content type `resource_link`. The required
fields are `uri`, `name`, and `mimeType`. Optional MCP resource-link fields,
such as `title` and `description`, may be present.

| URI shape | Resource-link `name` | Resource-link `mimeType` |
| --- | --- | --- |
| `dagu://reference` | `dagu_references` | `application/json` |
| `dagu://reference/{topic}` | `dagu_reference` | `text/markdown` |
| `dagu://dags` | `dags` | `application/json` |
| `dagu://dags/{name}/spec` | `dag_spec` | `application/yaml` |
| `dagu://runs` | `dag_runs` | `application/json` |
| `dagu://runs/{name}/{dagRunId}` | `dag_run` | `application/json` |
| `dagu://runs/{name}/{dagRunId}/logs` | `dag_run_logs` | `application/json` |
| `dagu://runs/{name}/{dagRunId}/steps/{stepName}/logs` | `dag_run_step_log` | `application/json` |
| `dagu://runs/{name}/{dagRunId}/sub/{subRunId}` | `sub_dag_run` | `application/json` |
| `dagu://runs/{name}/{dagRunId}/sub/{subRunId}/logs` | `sub_dag_run_logs` | `application/json` |
| `dagu://runs/{name}/{dagRunId}/sub/{subRunId}/steps/{stepName}/logs` | `sub_dag_run_step_log` | `application/json` |
| `dagu://runs/{name}/{dagRunId}/steps/{stepName}/foreach` | `dag_run_foreach_items` | `application/json` |
| `dagu://runs/{name}/{dagRunId}/steps/{stepName}/foreach/{item}` | `dag_run_foreach_item` | `application/json` |
| `dagu://runs/{name}/{dagRunId}/steps/{stepName}/foreach/{item}/steps/{bodyStepName}/logs` | `dag_run_foreach_step_log` | `application/json` |
| The three foreach shapes under `dagu://runs/{name}/{dagRunId}/sub/{subRunId}` | `sub_dag_run_foreach_items`, `sub_dag_run_foreach_item`, `sub_dag_run_foreach_step_log` | `application/json` |
| `dagu://wiki` and `dagu://wiki/{workspace}` | `wiki` | `application/json` |
| `dagu://wiki/{workspace}/{path}` | `wiki_page` | `text/markdown` |

### Namespaces

While `experimental_namespaces` is on ([Spec 102](102-namespaces.md)), the
input takes two more fields, and the tool reads each target as the API path
it reads does:

| Field | Type | Allowed in mode | Required rule | Meaning |
| --- | --- | --- | --- | --- |
| `namespace` | string | Target mode only. | Optional for every target except `references`, `reference`, `workbook`, `sandboxes`, and `upgrade`, where it is forbidden. | Namespace name, matched without regard to case. Defaults to `default`. |
| `library` | boolean | Target mode only. | Optional for `dags`, `dag`, `dag_spec`, `dag_search`, `runs`, `run`, `diagnose`, `run_logs`, `step_log`, `foreach_items`, and `foreach_item`; forbidden for all other targets. | `true` reads the library DAGs that run in the namespace, and their runs there, apart from the namespace's own DAGs of the same names. |

Rules:

- A target reads the namespace `namespace` names, or the default namespace. A
  namespace the caller cannot see fails with `resource_not_found`, as one that
  does not exist; a namespace whose stores are not open fails with
  `resource_unavailable`. The caller's role in the namespace decides access.
- `dags` lists the namespace's DAGs, or the library's with `library`, as
  `GET /dags` does; it does not mix library DAGs into a namespace's list.
- `dag_search` and `wiki_search` without `namespace` search every namespace the
  caller can see, a few at a time, in namespace name order, and each result
  carries `namespace`. With `namespace`, they search that namespace alone. With
  `library`, `dag_search` searches the library through the namespace and marks
  each result `library`. A cursor continues only the search that made it, as
  Spec 102 "Search" states.
- `workspace` is forbidden for `wiki`, `wiki_page`, `wiki_search`,
  `dag_search`, `connections`, and `connection`, and the error says to name
  the namespace instead. A page of a v2 workspace in the default namespace is
  read by its path, such as `ops/runbook`. A namespace owns its connections
  ([Spec 107](107-connections.md)).
- A DAG target for a DAG the namespace lacks fails with `resource_not_found`,
  and the message names the namespaces the caller can see that have a DAG of
  that name.
- In URI mode, DAG and run URIs take the `namespace` and `library` query
  parameters, and Wiki URIs are `dagu://wiki/{namespace}` and
  `dagu://wiki/{namespace}/{path}`, as Spec 020 "Namespaces" states. `namespace`
  and `library` beside `uri` fail as target-mode fields.
- Every DAG and run URI in the output, `uri` and the resource link included,
  carries `namespace` and `library` as the read named them, and a search
  result of every namespace carries its own namespace. The output echoes
  `namespace` and `library` when the input names them.

While `experimental_namespaces` is off, `namespace` and `library` are unknown
fields and fail with `invalid_tool_input`.

## Errors

Failed tool calls return an MCP tool result with `isError=true`. When the
transport supports structured output, the structured output is the error object.
Text content may include the error message as a fallback.

The error object has this shape:

```json
{
  "code": "invalid_tool_input",
  "message": "The dagRunId field is required for target run_logs.",
  "target": "run_logs",
  "field": "dagRunId",
  "uri": "dagu://runs/nightly-report/20260701T010000Z/logs",
  "details": {}
}
```

`code` and `message` are required. Clients must branch on `code`, not parse
`message`.

Optional field rules:

| Field | Required when |
| --- | --- |
| `target` | A valid target has been resolved, or an unsupported target value was supplied. |
| `field` | Exactly one input field caused the failure. For an unknown field, this is the unknown field name. |
| `uri` | URI mode supplied a non-empty `uri`, or target mode resolved a singular resource URI before lookup failed. |
| `details` | More than one field caused the failure, or the server needs to expose structured validation details. A `resource_not_found` failure for a DAG name may carry close existing names as `details.didYouMean`. |

Common conditions map to codes as follows:

| Condition | Code |
| --- | --- |
| Authentication is required and the request is not authenticated. | `unauthenticated` |
| The accepted credential is not authorized for the requested read. | `unauthorized` |
| Tool input is not a JSON object. | `invalid_tool_input` |
| Tool input contains an unknown field. | `invalid_tool_input` |
| A supported field has a non-string, non-null value. | `invalid_tool_input` |
| The request provides neither `target` nor `uri` after trimming. | `invalid_tool_input` |
| The request combines URI mode with any non-empty target-mode field. | `invalid_tool_input` |
| A required target-mode field is absent after trimming. | `invalid_tool_input` |
| A field is supplied for a target that forbids it. | `invalid_tool_input` |
| `target` is present but is not a supported case-sensitive read target. | `unsupported_read_target` |
| The `query` field is supplied in URI mode, supplied for a target that does not allow it, starts with `?`, contains malformed URL query encoding, or contains unsupported parameters. | `invalid_tool_input` |
| `uri` is malformed, uses the wrong scheme, has an unsupported path shape, or contains malformed query parameters. | `invalid_resource_uri` |
| `uri` identifies a resource family that this tool cannot read. | `unsupported_resource` |
| For `nodes`, `labels` is not a valid selector or `inventory` names no inventory. The error names `query`. | `invalid_tool_input` |
| The named DAG, DAG run, log stream, node, connection, skill, skill file, or reference topic does not exist. | `resource_not_found` |
| The resource exists but cannot currently be read. | `resource_unavailable` |
| The server fails unexpectedly while handling the read. | `internal_error` |

## Examples

URI mode direct reference read:

```json
{
  "uri": "dagu://reference/authoring"
}
```

Target mode default reference:

```json
{
  "target": "reference"
}
```

Target mode DAG spec:

```json
{
  "target": "dag_spec",
  "name": "nightly-report"
}
```

Target mode run logs with query:

```json
{
  "target": "run_logs",
  "name": "nightly-report",
  "dagRunId": "20260701T010000Z",
  "query": "tail=100"
}
```

Invalid mixed-mode request:

```json
{
  "uri": "dagu://reference/authoring",
  "target": "reference"
}
```

Expected error code:

```json
{
  "code": "invalid_tool_input"
}
```
