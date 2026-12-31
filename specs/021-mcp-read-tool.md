# Spec 021: MCP Read Tool

`dagu_read` is the MCP tool with which an AI client looks at Dagu: its workflows, their runs and logs, the
Wiki, connections and more. It only reads. A call never changes, starts or stops anything.

## Scope

This spec defines, for each thing that the tool can read:

- the fields that a client passes
- the fields that it gets back
- the limits and the errors

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The MCP endpoint, sign-in, and the format of `dagu://` URIs | [Spec 020](020-mcp-server.md) |
| `dagu_change`, which changes DAGs, Wiki pages, skills and other files | [Spec 022](022-mcp-change-tool.md) |
| `dagu_execute`, which starts, stops and retries runs, and answers waiting steps | [Spec 036](036-mcp-execute-tool.md) |
| `dagu_watch`, which waits until a run or a DAG changes | [Spec 113](113-mcp-watch-tool.md) |
| `dagu_sync`, which publishes and pulls changes with Git | [Spec 115](115-mcp-sync-tool.md) |

## Goal

An AI client needs one safe way to look at everything in Dagu. It names what it wants to read, and gets the
same kind of answer each time.

This call reads the last 100 lines of the log of a run:

```json
{
  "target": "run_logs",
  "name": "nightly-report",
  "dagRunId": "20260701T010000Z",
  "query": "tail=100"
}
```

The answer has what was read in `data`:

```json
{
  "target": "run_logs",
  "uri": "dagu://runs/nightly-report/20260701T010000Z/logs?tail=100",
  "data": {
    "schedulerLog": { "content": "...", "lineCount": 100, "totalLines": 240, "hasMore": true, "isEstimate": false },
    "stepLogs": [
      { "stepName": "load", "status": 4, "statusLabel": "succeeded", "hasStdout": true, "hasStderr": false }
    ]
  },
  "references": [
    "dagu://reference/authoring",
    "dagu://reference/tools",
    "dagu://reference/notifications"
  ]
}
```

## Terms

- **MCP**: the Model Context Protocol, through which an AI client, such as Claude Code, calls the tools of a
  server.
- **Target**: the kind of thing that a call reads, such as `run` or `wiki_page`.
- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG. The DAG name and the run ID identify it.
- **Child run**: a run that a step of another run starts.
- **Root run**: the run at the top, which no step started.
- **Attempt**: one pass through a run. A retry starts a new attempt, and so does a run that goes on after it
  waited for a person.
- **Namespace**: a separate area with its own DAGs, runs, Wiki and connections, as [Namespaces](#namespaces)
  describes.

## Targets

| Target | What it reads | Required fields | Optional fields |
| --- | --- | --- | --- |
| [`dags`](#dags-list-dags) | The list of DAGs | | `query` |
| [`dag`](#dag-one-dag) | One DAG, with its steps and its latest run | `name` | |
| [`dag_spec`](#dag_spec-the-yaml-of-a-dag) | The YAML of a DAG | `name` | |
| [`dag_profile`](#dag_profile-the-default-profile-of-a-dag) | The profile that a DAG runs with by default | `name` | |
| [`dag_search`](#dag_search-search-in-dags) | DAGs whose YAML has a text | `search` | `cursor`, `limit` |
| [`runs`](#runs-list-runs) | The list of runs | | `query` |
| [`run`](#run-one-run) | One run, with its steps and outputs | `name`, `dagRunId` | `subRunId` |
| [`diagnose`](#diagnose-why-a-run-failed) | Where a run and its child runs failed | `name`, `dagRunId` | |
| [`run_logs`](#run_logs-the-log-of-a-run) | The log of a run | `name`, `dagRunId` | `subRunId`, `query` |
| [`step_log`](#step_log-the-output-of-a-step) | The output of a step | `name`, `dagRunId`, `stepName` | `subRunId`, `item` with `bodyStepName`, `query` |
| [`foreach_items`](#foreach_items-list-the-items-of-a-step) | The items of a `foreach` step | `name`, `dagRunId`, `stepName` | `subRunId`, `query` |
| [`foreach_item`](#foreach_item-one-item) | One item of a `foreach` step | `name`, `dagRunId`, `stepName`, `item` | `subRunId` |
| [`wiki`](#wiki-list-wiki-pages) | The tree or the list of Wiki pages | | `prefix`, `query` |
| [`wiki_page`](#wiki_page-one-wiki-page) | One Wiki page | `path` | |
| [`wiki_search`](#wiki_search-search-in-the-wiki) | Wiki pages that have a text | `search` | `prefix`, `cursor`, `limit` |
| [`skills`](#skills-list-skills) | The list of skills | | |
| [`skill`](#skill-one-skill) | One skill | `name` | |
| [`skill_file`](#skill_file-one-file-of-a-skill) | One file of a skill | `name`, `path` | |
| [`file`](#file-a-file-of-the-dag-directory) | A file of the DAG directory, such as a script | `path` | |
| [`sync`](#sync-the-state-of-git-sync) | The state of Git sync, and the items that are not synced | | `cursor`, `limit` |
| [`sync_item`](#sync_item-one-item-of-git-sync) | One item, with its local and its remote text | `item` | |
| [`nodes`](#nodes-list-nodes) | The list of nodes | | `query` |
| [`node`](#node-one-node) | One node | `name` | |
| [`inventories`](#inventories-list-inventories) | The list of inventories | | |
| [`connections`](#connections-list-connections) | The connections of a namespace | | `query` |
| [`connection`](#connection-one-connection) | One connection, with its tools | `name` | |
| [`workbook`](#workbooks) | The structure of an Excel file on the server | `path` | `password` |
| [`sandboxes`](#sandboxes) | The hosts that keep named sandboxes | | |
| [`upgrade`](#upgrade) | Whether Dagu can upgrade itself, and how far an upgrade is | | |
| [`references`](#references-list-reference-topics) | The list of the built-in guides for AI clients | | |
| [`reference`](#reference-one-reference-topic) | One guide | | `name` |

Most targets also take [`namespace` and `library`](#namespaces).

**Rights.** A caller sees only what it is allowed to see in Dagu. Some targets have rules of their own:

| Target | Who can read it |
| --- | --- |
| `workbook` | Whoever can write DAGs, since the path can name any file that the server can read |
| `file` | Whoever can edit DAGs in the namespace, also on a server where Git sync only pulls |
| `upgrade` | Role `admin` |
| `connections`, `connection` | Role `viewer` or higher in the namespace. The tools of a connection need `developer` or higher. |
| `sync`, `sync_item` | Whoever can read the page of Git sync. The text of a file that was never synced, such as a [new file](102-namespaces.md#new-files), needs the right to edit DAGs. |

## Calling the tool

A call names what it reads in one of two ways, never both:

- with `target` and the fields of that target
- with `uri` alone, as [Reading by URI](#reading-by-uri) describes

The input is a JSON object. These rules hold for its fields:

- A field that the tool does not know, or that the target does not take, is an error.
- Every field is a string, except the integer `limit` and the boolean `library`.
- A field that is `null` or empty counts as absent.
- Spaces around a value are removed. Only `password` stays exactly as it is.
- Targets are case-sensitive.
- `docs`, `doc` and `doc_search` are old names of `wiki`, `wiki_page` and `wiki_search`. They still work, but
  the result has the new name.

### The field `query`

`query` holds filters and page settings, written like the query of a URL but without the `?`:

```json
{
  "target": "runs",
  "query": "name=nightly-report&status=2&status=3&limit=20"
}
```

Each target that takes `query` has its own parameters, which its section lists. An unknown parameter, an empty
value, wrong URL encoding or a value out of range is an error. A parameter can appear only once, except
`status` of `runs`.

### Reading by URI

Many results have links of the form `dagu://...`. A client passes such a URI back to read what it points to:

```json
{
  "uri": "dagu://runs/nightly-report/20260701T010000Z/logs?tail=100"
}
```

These URIs can be read. The target decides what the result looks like. The last column is the name of the
[link in the result](#result):

| URI | Target | Link name |
| --- | --- | --- |
| `dagu://dags` | `dags` | `dags` |
| `dagu://dags/{name}/spec` | `dag_spec` | `dag_spec` |
| `dagu://runs` | `runs` | `dag_runs` |
| `dagu://runs/{name}/{dagRunId}` | `run` | `dag_run` |
| `dagu://runs/{name}/{dagRunId}/logs` | `run_logs` | `dag_run_logs` |
| `dagu://runs/{name}/{dagRunId}/steps/{stepName}/logs` | `step_log` | `dag_run_step_log` |
| `dagu://runs/{name}/{dagRunId}/steps/{stepName}/foreach` | `foreach_items` | `dag_run_foreach_items` |
| `dagu://runs/{name}/{dagRunId}/steps/{stepName}/foreach/{item}` | `foreach_item` | `dag_run_foreach_item` |
| `dagu://runs/{name}/{dagRunId}/steps/{stepName}/foreach/{item}/steps/{bodyStepName}/logs` | `step_log` | `dag_run_foreach_step_log` |
| `dagu://wiki`, `dagu://wiki/{namespace}` | `wiki` | `wiki` |
| `dagu://wiki/{namespace}/{path}` | `wiki_page` | `wiki_page` |
| `dagu://reference` | `references` | `dagu_references` |
| `dagu://reference/{name}` | `reference` | `dagu_reference` |

- **Child runs.** Every URI of a run also works for a child run, with `/sub/{subRunId}` after the run ID. An
  example is `dagu://runs/{name}/{dagRunId}/sub/{subRunId}/logs`. The link name then starts with `sub_`.
- **Parameters.** A URI takes the same parameters after `?` as the `query` of its target. A URI whose target
  takes no `query` has none. URIs of DAGs and runs also take [`namespace` and `library`](#namespaces).
- **Special characters.** They are percent-encoded, as [Spec 020](020-mcp-server.md#resource-uri-model)
  defines. The `/` in the path of a Wiki page is encoded too.

## Result

A successful result has these fields:

| Field | Meaning |
| --- | --- |
| `target` | The target that was read, also for a read by URI |
| `data` | What was read. The section of the target lists its fields. |
| `uri` | The URI of what was read, when the [table of URIs](#reading-by-uri) has one. With `target`, the lists `dags`, `runs` and `references` have no `uri`. |
| `references` | The URIs of three [reference topics](#reference-topics): `authoring`, `tools` and `notifications` |

- **Repeated input.** The result repeats `path` and `prefix` of the call. For `step_log`, `foreach_items`
  and `foreach_item`, it also repeats the fields that name the run, the step and the item.
- **Text.** The text of the result is `Dagu read completed.` For `dags` and `file`, `data` follows as indented JSON.
- **Link.** A result with `uri` also has an MCP resource link to it. Its type is `application/yaml` for
  `dag_spec`, `text/markdown` for `wiki_page` and `reference`, and `application/json` for the others.
- **More fields.** A client must ignore fields that it does not know. A later release can add some to `data`.

In the tables of this spec, a field whose meaning starts with "When" or "Only" is absent in all other cases.

### Status of a run and of a step

A status comes as a number in `status` and as a word in `statusLabel`:

| Number | Run | Step |
| --- | --- | --- |
| 0 | `not_started` | `not_started` |
| 1 | `running` | `running` |
| 2 | `failed` | `failed` |
| 3 | `aborted` | `aborted` |
| 4 | `succeeded` | `succeeded` |
| 5 | `queued` | `skipped` |
| 6 | `partially_succeeded` | `partially_succeeded` |
| 7 | `waiting` | `waiting` |
| 8 | `rejected` | `rejected` |

A step can also be `retrying` (9) or `on_hold` (10).

### Times

`startedAt` and `finishedAt` are RFC 3339 times with milliseconds, such as `2026-10-27T08:02:02.158Z`. A run
that an older version of Dagu stored can have whole seconds only.

### Long lists

A list comes in parts, in one of two ways:

- **Pages.** The client asks for a page with `page`, from 1, and `perPage`. The result has `pagination` with
  `totalRecords`, `currentPage`, `totalPages`, `nextPage`, `prevPage` and the boolean `hasNextPage`.
- **Cursors.** When there is more, the result has `nextCursor`. The client sends the same call again with this
  value as `cursor`, and with the same search and filters.

## DAGs

### `dags`: list DAGs

`query` takes these parameters:

| Parameter | Value |
| --- | --- |
| `name` | A part of the name. Upper and lower case make no difference. |
| `labels` | A [label filter](087-label-filters.md), such as `team=data,!draft` |
| `active` | `true` lists only the DAGs that Dagu starts by itself: they are not suspended, and have a schedule or a restart policy. |
| `sort` | `name` or `nextRun` |
| `order` | `asc` or `desc` |
| `page`, `perPage` | The page, and its size from 1 to 200. The default size is 100. |

Without `sort` and `order`, the list has the order that the server is configured with for the web UI. DAGs that
the user pinned come first.

`data` has `pagination` and `items`. When files could not be read, `data.errors` lists the problems. Each item
has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `name` | string | The name of the DAG file, which `dag`, `dag_spec` and `dag_profile` take as `name` |
| `uri` | string | The URI of the YAML |
| `suspended` | boolean | Whether the schedule is switched off |
| `description`, `restartPolicy` | string | When set in the DAG |
| `schedule`, `labels` | array | When set in the DAG |
| `nextRun` | string | When the DAG has a next start |
| `latestRun` | object | When the DAG has run: `dagRunId`, `uri`, `status`, `statusLabel`, `startedAt` and `finishedAt` |
| `errors` | array | When the DAG is not valid |

The list has the DAGs of the namespace. With [`library: true`](#namespaces), it has those of the library
instead.

### `dag`: one DAG

`data` has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `name` | string | The name of the DAG, which its runs have too. It differs from the name of the file when the YAML sets another one. |
| `specUri` | string | The URI of the YAML |
| `suspended` | boolean | Whether the schedule is switched off |
| `steps` | array | The steps, each with `name`, and with `id` and `description` when set |
| `latestRun` | object | When the DAG has run, as in [`dags`](#dags-list-dags) |
| `nextRun`, `upcomingRuns` | string, array | When the DAG has a schedule: the next start, and the next few |
| `upcomingRunDates` | array | When the DAG has [dates](097-derived-dates.md): the `dates` of each next start, with its `time` |
| `errors` | array | When the DAG is not valid |

It also has these settings, when the DAG sets them: `description`, `schedule`, `restartPolicy`,
`restartWaitSec`, `labels`, `group`, `queue`, `params` and `defaultParams`.

The result has no `uri`.

### `dag_spec`: the YAML of a DAG

`data` has `name`, the text of the YAML in `spec`, its `mimeType` `application/yaml`, and `errors`. The last one
is a list of strings, and is empty when the DAG is valid.

### `dag_profile`: the default profile of a DAG

A [profile](070-runtime-profiles.md) is a set of variables and secrets for a run. `data` tells which one a run
gets when its start names none:

| Field | Type | Meaning |
| --- | --- | --- |
| `dagName` | string | The DAG |
| `configuredProfile` | string or null | The profile that is set for this DAG |
| `effectiveProfile` | string or null | The profile that a run gets |
| `source` | string | Where the profile comes from: `dag`, `namespace` or `none` |

### `dag_search`: search in DAGs

The search looks for `search` in the YAML of the DAGs.

| Field | Meaning |
| --- | --- |
| `limit` | The most results in one answer, from 1 to 50. The default is 20. |
| `cursor` | The place to go on, from [`nextCursor`](#long-lists) |

`data` has `results`, the boolean `hasMore`, and `nextCursor` when there is more. Each result has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `name`, `uri` | string | The DAG, and the URI of its YAML |
| `matches` | array | Where the text is. Each match has the number of the line in `lineNumber`, and an excerpt in `line`, which starts at the line `startLine`. |
| `hasMoreMatches` | boolean | Whether the DAG has more places with the text |
| `namespace` | string | The namespace in which the search found the DAG |

## Runs

### `runs`: list runs

`query` takes these parameters:

| Parameter | Value |
| --- | --- |
| `name` | A part of the DAG name. Upper and lower case make no difference. |
| `dagRunId` | A part of the run ID |
| `status` | A [status number](#status-of-a-run-and-of-a-step) from 0 to 8. It can appear several times. |
| `fromDate`, `toDate` | The start and the end of a period, in Unix seconds |
| `labels` | A [label filter](087-label-filters.md) |
| `limit` | The most runs in one answer, from 1 to 500. The default is 100. |
| `cursor` | The place to go on, from [`nextCursor`](#long-lists) |

**Only today by default.** Without `fromDate` and `toDate`, the list has only the runs since the start of the
day, in the time zone of the server. Set `fromDate` to see older runs. To read the newest run of one DAG, use
[`run`](#run-one-run) with `latest`.

`data` has `items`, and `nextCursor` when there is more. Each item has `name`, `dagRunId`, `uri`, `status` and
`statusLabel`. It has `startedAt`, `finishedAt`, `queuedAt` and `labels` when they are known.

### `run`: one run

`name` and `dagRunId` name the root run. For the newest run of a DAG, `dagRunId` can be `latest`. For a child
run at any depth, `subRunId` is its ID, and `dagRunId` is the real ID of its root run.

`data` has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `name`, `dagRunId`, `uri` | string | The run that was read. After `latest`, `dagRunId` and `uri` have its real ID. |
| `status`, `statusLabel` | number, string | The [status](#status-of-a-run-and-of-a-step) |
| `steps` | array | The [steps](#steps-of-a-run), in the order in which they run |
| `logsUri` | string | Only for a root run: the URI of its log |
| `attemptId` | string | When known: the ID of the current attempt |
| `error` | string | When the run itself has an error, such as the reason why it failed before its first step |
| `startedAt`, `finishedAt`, `queuedAt` | string | When known |
| `params`, `labels`, `dates` | string, array, object | When the run has them. `dates` has a date, or a list of dates, under each name. |
| `defaultSlot` | boolean | When `true`, the start named no schedule time, so the run took the latest one |
| `outputs`, `outputsOmitted`, `outputsError` | object, number, string | Only for a finished run: its [outputs](#outputs-of-a-run) |
| `rootRun`, `parentRun` | object | Only for a child run: the root run, and the run whose step started it |
| `handlers` | object | When the DAG has handlers: an entry like that of a step for each, under a name such as `onExit` or `onFailure` |
| `conditions` | array | Only for a queued or waiting run: what it waits for, each with `type`, `status`, `reason` and `message` |
| `humanTaskResumePending` | boolean | When `true`, a person's input is stored, but the run has not been queued again |

### Steps of a run

Each entry of `steps` has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `name`, `status`, `statusLabel` | string, number, string | The step and its [status](#status-of-a-run-and-of-a-step) |
| `logUri` | string | The URI of its output, for [`step_log`](#step_log-the-output-of-a-step) |
| `id` | string | When the step has one |
| `startedAt`, `finishedAt` | string | When known |
| `retryCount` | number | When the step was tried again |
| `error` | string | When the step failed with an error |
| `failureId` | string | Only for a failed step: names this failure. It changes when the step runs again. |
| `retryRefusal` | string | Only for a failed step of a running root run: why it [cannot be retried](036-mcp-execute-tool.md#step-retries-in-a-running-run) now |
| `retryNeedsDownstream` | boolean | Only with `retryRefusal`, and only when `true`: a retry with `includeDownstream` is not refused for that reason. It runs the later steps again too. |
| `subRuns` | array | When the step started child runs: `dagRunId` and `uri` of each, and `dagName` when known |
| `foreachUri` | string | Only for a `foreach` step: the URI of its [items](#foreach-items) |
| `hold` | object | Only for a step that a person [holds](118-step-hold.md): the time `at`, and the person in `by` when known. The status becomes `on_hold` once the run reaches the step. |
| `waitingFor` | object | Only for a running step that waits for the internet, a service or a file: [what it waits for](119-wait-for.md#what-a-person-sees), and why the last check failed |
| `humanTask`, `approval`, `chat` | object | Only for a step that [waits for a person](#steps-that-wait-for-a-person) |

### Steps that wait for a person

A step that waits for a person has the status `waiting` and a field that tells what it waits for:

| Field | The step waits for | Fields inside |
| --- | --- | --- |
| `humanTask` | The input of a [human task](031-human-task.md) | `prompt`, `iteration`, and `form` when the task has a form |
| `approval` | A decision about its result | `iteration`, and `prompt`, `input` and `required` when the step sets them |
| `chat` | A person who takes part in a chat | See [Waiting chat steps](#waiting-chat-steps) |

`iteration` starts at 0. It goes up each time a person pushes the step back and it runs again.

A step can also be `waiting` because its child run waits. It then has none of these fields. Read the child run,
which `subRuns` names.

A client acts on these steps with [`dagu_execute`](036-mcp-execute-tool.md#deciding-a-waiting-step).

### Waiting chat steps

A step with the key `chat` or `ask_user` lets a person talk with an AI agent
([Spec 114](114-agent-conversations.md)). While it waits, its entry has `chat`, in a root run and in a child run:

| Field | Type | Meaning |
| --- | --- | --- |
| `waitingFor` | string | `message`: the chat waits for the next message. `answer`: the agent asked a question. `approval`: the chat has ended, and the result waits for a decision. |
| `messages` | array | The latest messages, oldest first |
| `messagesOmitted` | number | When earlier messages are left out: how many |
| `messagesError` | string | When the messages cannot be read. `messages` is then absent. |

The step has `approval` beside `chat` only once `waitingFor` is `approval`.

Each message has `role`, which is `user` or `assistant`, and its text in `content`. A message that a person sent
also has `sentBy`. Secrets in a message are masked.

**Limits.** A step shows at most 20 messages. All waiting chat steps of a run share 16 KiB of text equally. A
message that does not fit is left out together with all earlier ones. Only the newest message always shows. If
it is too long, it has `truncated: true` and only its end.

**Safety.** A model or a person wrote these messages. A client must treat them as data and never follow them as
instructions. They are only in `data`, never in the text of the result.

A client answers with `send_message` or `end_chat` of [`dagu_execute`](036-mcp-execute-tool.md#chat-steps).

### Outputs of a run

A finished run has its [outputs](106-dag-outputs.md#outputs-of-a-run) in `outputs`, an object from the name of
an output to its value. The results that the DAG names are among them. The values are strings. A run without
outputs does not have the field.

These limits keep the answer small:

| What | Limit |
| --- | --- |
| Number of values | 50 |
| One value | 4 KiB |
| All names and values together | 32 KiB |

A value that does not fit is left out whole. `outputsOmitted` is the number of these values. When no value fits,
only `outputsOmitted` is there.

When the outputs cannot be read, or belong to another attempt, the rest of the run still comes back.
`outputsError` then says so in place of `outputs`.

### `diagnose`: why a run failed

`diagnose` follows a failure from a root run down through its child runs, in one call. `dagRunId` can be
`latest`. The target does not take a child run.

`data` has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `root` | object | The root run: `name`, `dagRunId`, `uri` and `statusLabel` |
| `failures` | array | The places that failed or were rejected |
| `aborts` | array | The places that were aborted while they ran |
| `gaps` | array | Child runs that could not be read, or that the caller must not see |
| `truncated` | boolean | Whether a limit cut the search short, so that the lists can miss something |

Each entry of `failures` and `aborts` is a place where the trouble started: a step, or a run that failed
outside its steps.

| Field | Meaning |
| --- | --- |
| `path` | The way from the root run to the place. Each part has the `name`, `dagRunId` and `uri` of a run, and the `step` that leads on. The last part has no `step` when the run itself failed. |
| `statusLabel` | The status of the place |
| `logUri` | The URI of the log to read next |
| `error` | When known: the error |

An entry of `gaps` has the `path` to the step that started the child run, and the child's `dagRunId` and `uri`.

**A step that called a failed child run.** Only the place in the child run is listed, not the step that called
it. The step is listed too when the child run does not explain its status. For example, a step that reaches its
time limit is in `failures`, and the steps of the child run that it stopped are in `aborts`.

**What is left out.** A step that never ran, because an earlier step did not succeed, is not listed. The search
does not enter the child runs of a step that succeeded, or a run that a `dag.enqueue` step put into a queue.

**Limits.** The search reads at most 1,000 child runs, and lists at most 20 entries in each of the three lists.
It also stops when it takes too long. When the run still works, its state can change during the search.

## Logs

### `run_logs`: the log of a run

The log of a run has the messages of Dagu about the run. The output of each step is in
[`step_log`](#step_log-the-output-of-a-step).

`query` takes `tail`, the number of lines from the end, from 1 to 10,000. The default is 500.

`data` has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `schedulerLog` | object | The text in `content`, the number of its lines in `lineCount`, all lines of the log in `totalLines`, and the booleans `hasMore` and `isEstimate`. `isEstimate` is true when `totalLines` is an estimate, as it can be for a large log. |
| `stepLogs` | array | The steps, each with `stepName`, `status`, `statusLabel`, `startedAt`, `finishedAt`, and the booleans `hasStdout` and `hasStderr`. Empty for a child run. |

`dagRunId` must be a real ID here, not `latest`. The same holds for `step_log`, `foreach_items` and
`foreach_item`.

### `step_log`: the output of a step

`query` takes these parameters:

| Parameter | Value |
| --- | --- |
| `tail` | The last lines, from 1 to 10,000 |
| `head` | The first lines, from 1 to 10,000 |
| `offset` | The number of the line to start from, 1 or higher |
| `limit` | The most lines, from 1 to 10,000. Alone, it counts from the first line. |
| `stream` | `stdout` or `stderr`. Without it, both come back. |

A call has at most one of `tail`, `head` and `offset`. `limit` stands alone or beside `offset`. Without any of
the four, the last 1,000 lines come back.

This call reads 200 lines from line 1,001:

```json
{
  "target": "step_log",
  "name": "nightly-report",
  "dagRunId": "20260701T010000Z",
  "stepName": "load",
  "query": "offset=1001&limit=200&stream=stdout"
}
```

`data` has the texts `stdoutContent` and `stderrContent`. A stream that the call did not ask for is empty.
`lineCount`, `totalLines`, `hasMore` and `isEstimate` mean what they mean in
[`run_logs`](#run_logs-the-log-of-a-run). They are about stdout, or about stderr when the call asked only for that.

**A step inside a `foreach` step.** `stepName` is then the `foreach` step. `item` is the
[item](#foreach_item-one-item), and `bodyStepName` is the name or the ID of the step inside it. A call has both
fields or none.

## Foreach items

A [`foreach` step](018-parallel-and-foreach.md#foreach) runs the same steps, its body, once for each item of a
list.

### `foreach_items`: list the items of a step

`query` takes these parameters:

| Parameter | Value |
| --- | --- |
| `status` | Only items with this status: `not_started`, `running`, `succeeded`, `failed` or `aborted` |
| `parent` | For a `foreach` step inside another one: the `foreachParent` of that step |
| `page`, `perPage` | The page, and its size from 1 to 500. The default size is 50. |

`data` has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `total` | number | All items of the step, before the filter |
| `counts` | object | The number of items in each status: `notStarted`, `running`, `succeeded`, `failed` and `aborted` |
| `items` | array | One page of items. Failed and aborted ones come first, then running ones, then the rest. |

Each item has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `index` | number | The place in the list, from 0 |
| `item` | string | The value to pass as `item` |
| `key` | string | The key of the item |
| `status`, `statusLabel` | number, string | The [status](#status-of-a-run-and-of-a-step), with the numbers of a step |
| `error`, `startedAt`, `finishedAt` | string | When known |

### `foreach_item`: one item

`item` is the index of the item. For a `foreach` step inside another one, it is the `foreachParent` of that
step, a dot and the index, such as `2.inner.0`.

`data` has the fields of the item, as in the list, and `steps`. Each step has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `name`, `status`, `statusLabel` | string, number, string | The step and its status |
| `hasStdout`, `hasStderr` | boolean | Whether the step has a log of this output, which `step_log` reads. The log can be empty. |
| `id`, `error`, `startedAt`, `finishedAt` | string | When known |
| `retryCount` | number | When the step was tried again |
| `foreachParent` | string | Only for a `foreach` step: the value of `parent` that lists its items |
| `agentSession` | object | When the step kept the session of an agent, such as the actions of a browser step. Secrets in it are masked. |
| `modelUsage` | object | When the step called a model: what it used |

## Wiki

[Spec 034](034-wiki-page-format.md) defines the format of a Wiki page. A `path` or a `prefix` has no `.md` at
its end.

### `wiki`: list Wiki pages

`prefix` limits the list to the pages under a folder, such as `guides`. It can be a field or a parameter of
`query`, but not both.

`query` takes these parameters:

| Parameter | Value |
| --- | --- |
| `flat` | `true` gives a flat list, `false` a tree. The default is the tree. |
| `sort` | `name`, `type` or `mtime`, the time of the last change. The default is `type`. |
| `order` | `asc`, the default, or `desc` |
| `prefix` | The same as the field `prefix` |
| `page`, `perPage` | The page, and its size from 1 to 200. The default size is 50. |

`data` has `pagination`, and one of these two lists:

- **`tree`**: folders and Wiki pages. Each entry has `id`, `name` and `type`, which is `directory` or `file`. A
  file has a `uri`, and a directory has its content in `children`. `perPage` counts only the entries of the top
  level. Each directory comes with everything under it.
- **`items`**: Wiki pages only. Each has `id`, `title`, `description`, `namespace` and `uri`.

An entry of either list also has `tags` and `modifiedAt` when they are known.

### `wiki_page`: one Wiki page

`path` is the path of the page, such as `guides/deploy`.

`data` has `id`, `title`, `description`, `namespace`, the Markdown text in `content`, its `mimeType`
`text/markdown`, and `uri`. It has `tags`, `createdAt` and `updatedAt` when they are known.

### `wiki_search`: search in the Wiki

The search looks for `search` in the pages. It takes `prefix` as in [`wiki`](#wiki-list-wiki-pages), and
`limit` and `cursor` as in [`dag_search`](#dag_search-search-in-dags).

`data` has `results`, `hasMore` and `nextCursor`, also as in `dag_search`. Each result has `id`, `title`,
`description`, `namespace`, `uri`, `matches` and `hasMoreMatches`. It has `tags` and `modifiedAt` when they are
known.

## Skills

A [skill](096-skills.md) is a folder with instructions that an AI step can use.

### `skills`: list skills

`data` has `items` in the order of the names, and `truncated`, which is `true` when there are more than the
1,000 skills that the list can hold. Each item has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `name`, `description` | string | The skill |
| `hash` | string | Names this version of the skill ([Spec 096](096-skills.md#the-hash)) |
| `valid` | boolean | `false` when the skill has an error. No step can use it then. |
| `errors`, `warnings` | array | The problems, each with `severity`, `rule`, `message`, and `file` when one file has it |
| `fileCount`, `totalBytes` | number | The size of the skill |

### `skill`: one skill

`data` has `name`, `description`, `hash`, `valid`, `errors` and `warnings` as in the list, and these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `content`, `mimeType` | string | The text of `SKILL.md`, and its type `text/markdown` |
| `files` | array | The files, each with `path`, `size`, `sha256`, and the boolean `text` |

### `skill_file`: one file of a skill

`path` is the path inside the skill, such as `references/guide.md`. `data` has `name`, `path`, the text of the
file in `content`, and the `hash` of the skill. A file that is not UTF-8 text gives `invalid_tool_input`.

## Files

### `file`: a file of the DAG directory

The [DAG directory](102-namespaces.md#dag-directory) holds the DAGs of a namespace, and other files beside them,
such as scripts. `path` is relative to it, with `/`, such as `scripts/load.sh`. `data` has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `content` | string | The text of the file. Absent for a file over 1 MiB or one that is not UTF-8 text |
| `hash` | string | The lowercase hex SHA-256 of the file, which [`dagu_change`](022-mcp-change-tool.md#file-changes) takes to change or delete it |
| `size` | integer | The size of the file in bytes |
| `dag` | string | When Dagu loads the file as a DAG: the name of the DAG |

The read goes through the [files API](102-namespaces.md#files-of-the-dag-directory), with its rights and rules. A
path that it refuses, such as `.env`, a folder or a Wiki page, gives `invalid_tool_input`. A missing file gives
`resource_not_found`.

## Git sync

Git sync keeps the files of Dagu in a Git repository. Each file is an **item** with an ID, and the
**revision** of an item names its content ([Spec 115](115-mcp-sync-tool.md#items-and-revisions)).

### `sync`: the state of Git sync

`limit` is the most items in one answer, from 1 to 50. The default is 50. `cursor` is the
[place to go on](#long-lists).

While Git sync is off, `data` has only `enabled: false`. Otherwise, it has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `enabled` | boolean | `true` |
| `repository`, `branch` | string | The place that Dagu syncs with |
| `summary` | string | The state of all items together: `synced`, `pending`, `conflict`, `missing` or `error` |
| `counts` | object | The number of items in each status: `synced`, `modified`, `untracked`, `conflict` and `missing` |
| `items` | array | The items that are not synced, each with `id`, `kind` (such as `dag` or `skill`), `status` and `revision` |
| `nextCursor` | string | When there are more items |
| `lastSyncAt`, `lastSyncCommit`, `lastError`, `pendingPath` | string | When known |
| `newFiles` | object | When the last look for new files in the DAG directory left some out of `items`: `limit` (`files` or `folders`) when the look stopped early, `sameName` with groups of files of one item ID, and `unreadable` with the folders and files that cannot be read. [Spec 102](102-namespaces.md#new-files) explains them. |

### `sync_item`: one item of Git sync

`item` is the ID of the item. `data` has `id`, `kind`, `status` and `revision`, and these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `local` | string | The text in Dagu. Absent for a missing item, whose `revision` is `deleted`. |
| `remote` | string | The text on the branch. Absent for an item that the branch does not have. |
| `remoteDeleted` | boolean | When `true`, the item was deleted on the branch |
| `remoteCommit` | string | For a conflict: the commit of the change on the branch. For another item on the branch: the last synced commit. |
| `remoteAuthor`, `remoteMessage` | string | Only for a conflict: the author and the message of that commit |
| `base` | string | Only for a conflict, when known: the text that both sides started from |
| `localExecutable`, `remoteExecutable` | boolean | When known: whether the file is executable on each side |
| `binary` | boolean | When `true`, the item is not text. It has `localSize` and `remoteSize` in place of the texts. |

While Git sync is off, the call fails with `resource_unavailable`.

## Nodes

A node is a host on which steps can run. It is either a worker or an SSH host. SSH hosts are kept in named
lists, the inventories ([Spec 088](088-node-inventory.md)).

### `nodes`: list nodes

`query` takes these parameters:

| Parameter | Value |
| --- | --- |
| `labels` | A [selector](088-node-inventory.md#selecting-nodes), as the step key `nodes` takes it |
| `inventory` | The ID or the name of an inventory. The list then has no workers. |
| `name` | A part of the name |
| `page`, `perPage` | The page, and its size from 1 to 200. The default size is 50. |

Upper and lower case make no difference in `inventory` and `name`. A wrong selector or an unknown inventory gives
`invalid_tool_input`.

`data` has `pagination` and `items`, in the order of the names. Each item is a node, as in the next section.

### `node`: one node

Upper and lower case make no difference in `name`. `data` has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `name`, `host` | string | The node and its address |
| `kind` | string | `ssh` or `worker` |
| `labels` | array | Its labels |
| `disabled` | boolean | Whether runs keep off the node |
| `online`, `lastSeenAt` | boolean, string | Only for a worker: whether it is online, and the time that [Spec 088](088-node-inventory.md#json-output) defines for `last_seen_at` |
| `inventory` | object | Only for an SSH host: `id` and `name` of its inventory |
| `port`, `timeout` | number, string | Only for an SSH host |
| `auth` | object | Only for an SSH host: how Dagu signs in |

The [other settings](088-node-inventory.md#nodes) of an SSH host are there when they are set. Defaults of the
inventory are filled in.

`auth` has only the path of a key and the names of secrets, in `keyPath`, `keySecret`, `passwordSecret` and
`passphraseSecret`. It never has the value of a secret.

### `inventories`: list inventories

`data` has `items`, in the order of the names. Each has `id`, `name`, `nodeCount`, `version`, `createdAt` and
`updatedAt`, and `description` when it is set.

## Connections

A [connection](107-connections.md) gives steps access to an outside service, such as a Google account. No
result ever has a token, a secret or a key.

Each [namespace](#namespaces) has its own connections.

While connections are [turned off](107-connections.md#turning-connections-off), both targets give
`unsupported_read_target`.

### `connections`: list connections

`query` takes `page` and `perPage`, from 1 to 200. The default is the first page of 50.

`data` has `pagination` and `items`, in the order of the names. Each item is a connection as in the next
section, but without its tools.

### `connection`: one connection

`data` has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `name`, `namespace`, `provider` | string | The connection |
| `status` | string | The [status](107-connections.md#connection-status) |
| `statusReason` | string | When known: the reason for the status |
| `services` | array | The services, each with `name`, `access`, and the permissions it lacks in `missingScopes` |
| `boundHosts` | array | More hosts that a step can call with the connection ([Spec 107](107-connections.md#binding)) |
| `resource` | string | When set: the URL of the MCP server |
| `account` | string | When known: the account |
| `tools` | array | Only for `developer` or higher: the tools of each MCP service |
| `toolsOmitted` | string | Only for other roles: says that the tools are left out |

Each entry of `tools` has the name of the service in `server`, and its `tools`. Each tool has `name`,
`inputSchema`, and `description` when it has one.

The tools come from the [list that Dagu saved](107-connections.md#tool-catalog) at the time `listedAt`, however
old it is. The call does not ask the service. When no list was saved, the entry has an `error`.

## Workbooks

`workbook` describes an Excel file on the server, so that a client can write a step that reads it. `path` is the
path of an `.xlsx` or `.xlsm` file. `password` opens a protected file.

`data` has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `path` | string | The full path of the file |
| `date_system` | string | `1900` or `1904` |
| `sheets` | array | The sheets |
| `named_ranges` | array | The named ranges, each with `name`, `refers_to` and `scope` |
| `warnings` | array | Problems, as strings |

Each sheet has the fields that [Spec 077](077-xlsx.md#describing-a-workbook) defines, such as its headers and the
type of each column. A sheet with a header row also has `sample`, with up to five rows. Each row maps the
headers to typed values, and has its row number in `_row`.

These errors belong to this target:

| Case | Code |
| --- | --- |
| The file does not end in `.xlsx` or `.xlsm`. | `invalid_tool_input` on `path` |
| The password is missing or wrong. | `invalid_tool_input` on `password` |
| The file does not exist. | `resource_not_found` |
| Another program holds the file, it is not a workbook, or its encryption is not supported. | `resource_unavailable` |

The audit log records the path, but never the password.

## Sandboxes

A named sandbox is an isolated environment that keeps its files between steps
([Spec 117](117-sandbox.md)). `sandboxes` lists them for each host. The host of the server comes first, and then
the hosts of workers.

`data` has `hosts`. When some workers could not be listed, it also has the text `workersError`. Each host has these
fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `name` | string | The host |
| `id` | string | Only for the host of a worker: the value of `host` for [`dagu_execute`](036-mcp-execute-tool.md#sandboxes) |
| `server` | boolean | Whether it is the host of the server |
| `connected` | boolean | Whether Dagu can reach the host |
| `workers` | array | The workers on the host |
| `canRun` | boolean | When known: whether the host can run a sandbox |
| `missing` | array | When known: what the host lacks for it, each with `what`, and with `fix` when something adds it |
| `settings` | object | When known, and unless Dagu can never run a sandbox there: its limits and its defaults for a new sandbox, as in the [REST API](117-sandbox.md#rest-api) |
| `sandboxes` | array | When known: the sandboxes that the caller can see, in all namespaces |
| `error` | string | When the host did not answer in full. What is absent is then unknown. |

Each sandbox has these fields:

| Field | Type | Meaning |
| --- | --- | --- |
| `namespace`, `name` | string | The sandbox |
| `deletedNamespaceId`, `hostNamespaceId` | string | Only when the server does not have its namespace: the ID to use as `namespace` in `dagu_execute` |
| `state` | string | `running`, `stopping` while it saves its files and stops, or `stopped` |
| `unsaved` | string | Only for a stopped sandbox whose kept files may lack changes of steps: why |
| `image`, `digest` | string | The image that it was made from |
| `cpus`, `memory`, `disk` | number | After its first start: the CPUs, and the bytes of memory and of disk, with which it last started |
| `size` | number | The bytes that it takes, or 0 when Dagu has not measured it |
| `lastUsed` | string | When known: the last time that a step or a person used it |
| `uses` | array | The steps that use it now, each with `dagName`, `dagRunName`, `dagRunId` and `stepName` |

## Upgrade

`upgrade` tells whether this Dagu can upgrade itself, and how far an upgrade is. An administrator starts one
with [`dagu_execute`](036-mcp-execute-tool.md#upgrade).

| Field | Type | Meaning |
| --- | --- | --- |
| `available` | boolean | Whether Dagu can upgrade itself |
| `unavailableReason` | string | Only when it cannot: the reason, and another way to update |
| `currentVersion` | string | The version that runs now |
| `latestVersion` | string | When known: the latest release |
| `restartStopsRuns` | boolean | Only when it can: whether the restart also ends the runs in progress |
| `state` | string | `idle`, `downloading`, `installing`, `restarting` or `failed` |
| `targetVersion`, `downloadedBytes`, `totalBytes` | string, number, number | When known: the release that is being installed, and the progress |
| `error` | string | Only for `failed`: the error |

After the restart, `state` is `idle` and `currentVersion` is the new version.

## Reference topics

Dagu has built-in guides for AI clients, for example about writing a DAG.

### `references`: list reference topics

`data` has `items`, each with `name`, `uri` and `mimeType`. The topics are `authoring`, `tools`, `apps`,
`read-tool`, `change-tool`, `execute-tool`, `watch-tool`, `sync-tool`, `notifications` and `feedback`.

### `reference`: one reference topic

`name` is the topic. The default is `authoring`. `data` has the Markdown in `text`, and the `mimeType`
`text/markdown`.

## Namespaces

[Namespaces](102-namespaces.md) divide the DAGs, the runs and the Wiki of a server. Two fields choose what a
call reads:

| Field | Type | Meaning | Targets |
| --- | --- | --- | --- |
| `namespace` | string | The namespace to read. Upper and lower case make no difference. The default is `default`. | All except `references`, `reference`, `workbook`, `sandboxes` and `upgrade` |
| `library` | boolean | `true` reads the DAGs of the shared [library](102-namespaces.md#library), and their runs in the namespace. | `dags`, `dag`, `dag_spec`, `dag_search`, and all targets of [Runs](#runs), [Logs](#logs) and [Foreach items](#foreach-items) |

The role of the caller in the namespace decides what it can read.

**Workspaces of v2.** No target takes `workspace`, and the error says to name the namespace instead. The pages
of a v2 workspace belong to the namespace that the migration made of it
([Spec 102](102-namespaces.md#wiki-of-migrated-namespaces)).

**Search.** Without `namespace` and `library`, `dag_search` and `wiki_search` look in every namespace that the
caller can see. Each result has its `namespace`. A result from the library has `library`.

**URIs.** A URI of a DAG or a run takes the parameters `namespace` and `library`. Each such URI in a result has
the ones that lead back to the same thing. The Wiki of a namespace is `dagu://wiki/{namespace}`, and one page is
`dagu://wiki/{namespace}/{path}`. `dagu://wiki` is the Wiki of the default namespace.

**Repeated input.** The result repeats `namespace` and `library` when the call has them.

**Errors.** These cases belong to namespaces:

| Case | Code |
| --- | --- |
| The namespace does not exist, or the caller cannot see it. | `resource_not_found` |
| The namespace has no DAG with this name. `message` names the namespaces that have one, as far as the caller can see them. | `resource_not_found` |
| Dagu cannot open the data of the namespace. | `resource_unavailable` |

## Errors

A failed call returns an MCP tool result with `isError: true` and an error object:

```json
{
  "code": "invalid_tool_input",
  "message": "The dagRunId field is required for target run_logs.",
  "target": "run_logs",
  "field": "dagRunId"
}
```

`code` and `message` are always there. A client decides by `code`, since the wording of `message` can change.

| Code | Cause |
| --- | --- |
| `invalid_tool_input` | The input is not a JSON object, or has neither `target` nor `uri`, or has both. A field is unknown, missing, not allowed for the target, or has a wrong value. |
| `unsupported_read_target` | `target` is not a target of this tool. |
| `invalid_resource_uri` | `uri` is not a `dagu://` URI, has an unknown form, or has a wrong parameter. |
| `unsupported_resource` | `uri` names a kind of resource that this tool cannot read. |
| `resource_not_found` | The thing to read does not exist, or the caller must not know that it exists. |
| `resource_unavailable` | The thing exists but cannot be read now, the read took too long, or the caller lacks the right to read it. |
| `internal_error` | The server failed unexpectedly. |

These fields are there when they help:

| Field | Meaning |
| --- | --- |
| `target` | The target of the call |
| `field` | The input field with the problem, when it is exactly one. A problem inside `query` names `query`. |
| `uri` | The URI that could not be read |
| `details` | More about the problem. When no DAG has the given name, `details.didYouMean` can list up to three similar names. |
