# Operating a Running Dagu Server

Use this file when a request targets a running Dagu instance rather than local files: listing or changing DAGs, starting, stopping or retrying runs, or reading run status and logs.

## Detect the target (once per session, without asking)

Do not ask whether the user means a server or local files. Finish this detection before running any list, run or change command; never run a local-only command (`dagu ls`, `validate`, `dry`, `rm`) alongside it. A remote context or a healthy server found here means the answer must come from the server (routing order below), not from local files; local results are allowed only through a disclosed fallback: the no-key fallback in step 4 or the local-only fallback at the end of this file. Decide in this order:

1. The user names a context, URL, or "local": use it. If they name a remote server without a context or URL, ask for it.
2. Dagu MCP tools (`dagu_read`, `dagu_change`, `dagu_execute`, `dagu_watch`, `dagu_sync`) are already connected: use them.
3. `dagu context list` shows a current remote context: use it. If `local` is current and exactly one remote context exists, use that; if several remote contexts could apply (for example staging and production), ask which.
4. Probe `GET <url>/api/v1/health` on the first candidate that exists: a configured URL, else the address of a listening `dagu` process (`ss -ltnp` on Linux, `lsof -iTCP -sTCP:LISTEN -nP` on macOS, `netstat -ano` on Windows), else `localhost:8080`. The port is often not 8080. If it is healthy, use it, and send one read without credentials (`GET <url>/api/v1/dags`). Success means authentication is off and no key is needed. A 401 means the server needs a credential, not that it is unusable: `WWW-Authenticate: Bearer` asks for an API key, and `Basic` asks for a username and password instead; look for either as follows. Look for the key by the variable name the user or project instructions give; otherwise list environment variable names only (`awk 'BEGIN { for (k in ENVIRON) print k }'`, or `Get-ChildItem Env: | Select-Object -ExpandProperty Name` in PowerShell) and use one that is clearly meant for this server. Send a key only to a configured URL or a `dagu` process found by that listener check, and only over HTTPS or to a loopback address; for the `localhost:8080` guess or plain HTTP to another host, ask first. Connected MCP tools and a remote context hold their own credential and need no key from the environment. If several variables fit, ask. If none fits and no such tier is available, the server is present but unusable: for a read-only request fall back to the local CLI and files (for example `dagu ls`), and begin the answer with a hint that a server was found at `<url>` but no key was available, so these are local results, and how to query the server (name the key variable in project instructions, or `dagu context add`). For a change, ask first. Send an API key as a Bearer token, and a username and password with Basic auth. If it is not healthy, report the server as unavailable and ask before any local change; do not move on to another candidate. A failed probe of the `localhost:8080` guess alone means no server (step 5).
5. No candidate exists: no server. Use the local CLI and file edits as usual, saying once that no server was found.

Ask only if a server is detected and the request could equally mean local DAG files.

## Routing order

Once a server is detected, use the first tier that supports the operation and reaches the selected target; a tier pointing at a different server (for example connected MCP tools for production when staging was named) is not eligible. Fall back only when it is unavailable, unsupported, or its key lacks that surface (403 on REST or MCP) (after a timed-out write, check the run list before retrying so it does not start twice), and say which tier was used when it affects the result.

1. **MCP**, either already-connected Dagu tools or the server's `<server>/mcp` endpoint: tools `dagu_read`, `dagu_change`, `dagu_execute`, `dagu_watch`, `dagu_sync`.
2. **REST API** (`<server>/api/v1`).
3. **CLI remote context** (`dagu --context <name> ...`), only for commands that support it.
4. **Local CLI or file edits**, last resort when a server was detected. These act on local files, not on the server.

Setting `DAGU_HOME` or `DAGU_DAGS_DIR` only points a local CLI at the server's files. It is not a server request, and once a server is detected, a server-requested action must never silently become a local one.

## Prerequisites (check once per session)

- **Endpoint:** find the server's listen address from its configuration or process (listener check from step 4). Do not dump a process environment; it may hold secrets.
- **Dagu Desktop:** listens on `127.0.0.1`, at port 8080 or the port its Settings show, and needs a credential over TCP like any server. The MCP clients that Dagu Desktop set up run `dagu mcp` over its local socket; use them as connected Dagu MCP tools.
- **Credential:** check by name only, never print the value. MCP and REST take `Authorization: Bearer <key>`, or a username and password when the server uses `auth.mode: basic`. API keys can be limited to surfaces (`rest_api`, `mcp`, `a2a`), so a REST-only key can be rejected by MCP.
- **Key owner:** an API key belongs to a service account or to a user. It acts as its owner.
  - A service account's key has the account's role and namespace grants.
  - A user's key has its own role, but never more than its owner has now. A `developer` key of a `viewer` can read but not run.
  - An unknown key, an expired key, and a key of a disabled account or user all answer 401. Report it and stop. Do not fall back to a tier with another credential.
  - A key without the request's surface gets 403 on REST and MCP, and 401 on A2A.
- **Reachability:** MCP `initialize` then `tools/list`; REST `GET /api/v1/health` (no auth) and `GET /api/v1/dags`. Close any MCP session you open with `DELETE` and the session id.
- **Remote context:** `dagu context list`. Creating one changes CLI state, so ask first. Use `dagu context add <name> --server <url>/api/v1` and let the CLI prompt for the key instead of passing it in argv. The prompt needs an interactive terminal; without one the command fails with `--api-key is required`, so ask the user to run it.
- **Namespace:** a server holds one or more namespaces, each with its own DAGs, runs, and settings. REST paths that address DAGs, runs, queues, secrets, profiles, notification routes, incident policies, base config, wiki pages, git sync, files of the DAG directory, or connections, and MCP targets that address DAGs, runs, wiki pages, or connections, take `namespace`, a name matched without regard to case; without it they address the default namespace, except that DAG and Wiki search (REST `/search/dags` and `/search/wiki`, MCP `dag_search` and `wiki_search`) then cover every namespace the caller can see; DAG search with `library=true` searches the library in the default namespace, and Wiki search takes no `library`. `GET /api/v1/namespaces` lists the namespaces the caller can see, with the caller's role in each. A namespace the caller cannot see answers `404`, as a missing one does, and a `404` for a DAG the namespace lacks, other than a library DAG, names the namespaces the caller can see that have a DAG of that name, so retry with that `namespace`. MCP DAG and run URIs outside the default namespace carry `?namespace=<name>`. A CLI remote context addresses the namespace that `--namespace` or `DAGU_NAMESPACE` names, else the default one, and first checks with `GET /api/v1/namespaces` that the server lists it.
- **Write permission:** a successful read does not prove writes are allowed, and `dagu_change` with `mode=preview` never writes. Write permission is known only when an apply succeeds; report an authorization error as is.
- **No credential found:** follow the fallback in detection step 4. Never search files or shell history for keys.

## Capability matrix

| Operation | MCP | REST | CLI remote context |
|---|---|---|---|
| List namespaces | not supported; `dag_search` without `namespace` covers every visible namespace | `GET /namespaces` | not supported (`dagu namespace list` is local-only) |
| List or read DAGs | `dagu_read` (`dags`, `dag_spec`) | `GET /dags`, `GET /dags/{fileName}/spec` | not supported (`dagu ls` is local-only) |
| Validate a spec | `dagu_change` `mode=preview` | `POST /dags/validate` | not supported (`dagu validate` is local-only) |
| Create or update a DAG | `dagu_change` `upsert_dag`: preview, then apply | `POST /dags`, `PUT /dags/{fileName}/spec` | no |
| Rename or delete a DAG (ask first) | `dagu_change` `rename_dag` / `delete_dag` | `POST /dags/{fileName}/rename`, `DELETE /dags/{fileName}` | no |
| Start, enqueue, retry, stop | `dagu_execute` | DAG and DAG-run endpoints | `start`, `enqueue`, `retry`, `stop`, `restart`, `dequeue` |
| Run status, history, logs | `dagu_read` (`runs`, `run`, `run_logs`) | `GET /dag-runs`, `GET /dag-runs/{name}/{id}` | `history`, `status` |
| Run diagnosis | `dagu_read` (`diagnose`) | Use the run and child-run endpoints separately | no |
| Wait until a run, child run, or DAG changes | `dagu_watch` (`run`, `dag`, `dag_spec`): pass the last result's `version` as `since`; a run changes with its own steps, so watch a child run with `subRunId` to follow its steps | Poll `GET /dag-runs/{name}/{id}`, `GET /dags/{fileName}`, or `GET /dags/{fileName}/spec` | no |
| List or read connections | `dagu_read` (`connections`, `connection`) | `GET /connections`, `GET /connections/{name}`, `GET /connections/{name}/tools` | `dagu connection list`, `show`, `tools` |
| List, read, or change skills (`skills/<name>/`; ask before delete) | `dagu_read` (`skills`, `skill`, `skill_file`); `dagu_change` `upsert_skill` (`SKILL.md`, creates a missing skill), `upsert_skill_file`, `delete_skill_file`, `delete_skill`: preview, then apply | `GET /skills`, `GET /skills/{name}`; `PUT /skills/{name}` writes `SKILL.md`, `PUT`/`DELETE /skills/{name}/files?path=<path>` one file, `DELETE /skills/{name}` the skill; each write and delete sends `If-Match` with the hash read (428 without), and only a create of `SKILL.md` sends `If-None-Match: *` instead | no |
| List, read, or change scripts and other files of the DAG directory (ask before delete) | `dagu_read` (`file`) reads one with its `hash`, no list; `dagu_change` `upsert_file` (creates a missing file), `delete_file`: preview, then apply, with the `hash` read to change or delete a file that exists | `GET /files?path=<folder>`, `GET /files/content?path=<path>` for the text (up to 1 MiB) and its `hash`; `PUT /files/content?path=<path>` with a JSON body (`Content-Type: application/json`) of `content` and the `hash` read (none to create), `DELETE /files/content?path=<path>&hash=<hash>`; 409 when the hash is missing or stale, so read again; 400 for a path spelled otherwise than on disk, so use the spelling the error names; a DAG file is checked as a DAG | no |
| Commit changed DAGs, Wiki pages, skills, or files to git (git sync on; ask first) | `dagu_read` (`sync`, `sync_item`) for the items and revisions, or the `git.items` a `dagu_change` apply returns; then `dagu_sync` `publish` with them: preview, then apply; `pull` and `discard` | `GET /sync/status`, `POST /sync/publish-all` with `itemIds`, and `deleteItemIds` for `missing` items whose files it deletes from the branch, in one commit (without both, no deletion), `POST /sync/pull`, `POST /sync/items/{itemId}/discard`; no revision check | not supported (`dagu sync` runs on the server host) |
| List or read nodes and inventories | `dagu_read` (`nodes`, `node`, `inventories`) | `GET /nodes`, `GET /nodes/{name}`, `GET /inventories` | nodes: `dagu nodes list`, `show`; inventories: `dagu nodes export` prints them with their nodes |
| Forget an offline worker node (admin; ask first) | not supported | `DELETE /nodes/{name}` | `dagu nodes forget` |
| Add a worker on another host (admin) | `dagu_execute` `add_worker`: first without `address` for readiness, then with `address` | `GET /workers/join-readiness`, then `POST /workers/invites` | not supported; `dagu worker invite` runs on a host with the coordinator's peer token |
| Upgrade Dagu to the latest release (admin; ask first; a binary install run by its installer's service, with `allow_web_upgrade` on; a new major version only on the host, after a backup) | `dagu_read` (`upgrade`) for the versions and why it cannot, then `dagu_execute` `upgrade`; Dagu restarts and the MCP session ends; runs keep running unless `restartStopsRuns` is true, so say so first | `GET /system/upgrade`, then `POST /system/upgrade` | not supported (`dagu upgrade` runs on the server host, then restart Dagu) |
| List named sandboxes (beta) and what a host lacks to run one | `dagu_read` (`sandboxes`) | `GET /sandboxes/hosts`, `GET /sandboxes`, `GET /sandboxes/check` | not supported; `dagu sandbox ls` and `check` act on their own host |
| Stop a named sandbox, or delete it with its tools and sign-ins (delete: admin; ask first) | `dagu_execute` `stop_sandbox` or `delete_sandbox`, with `name`, and `host` for the host of a worker | `POST /sandboxes/{namespace}/{name}/stop`, `DELETE /sandboxes/{namespace}/{name}` | not supported; `dagu sandbox stop` and `rm` act on their own host |
| List the images and agent CLIs that a host keeps for sandboxes, or delete one or all that nothing needs (admin; ask before a deletion) | not supported | `GET /sandboxes/cache`, `DELETE /sandboxes/cache?id=<id>` or `?unused=true`, with `host` for the host of a worker | not supported; `dagu sandbox cache ls` and `rm` act on their own host |
| Make a cloud trust a DAG with `identity`, and test it (ask before running the script) | `dagu_execute` `setup_identity`, then `test_identity`; see `references/identity.md` | `POST /identity/setup`, `POST /identity/test` | `dagu identity setup`, `dagu identity test` |
| List or delete worker invites (admin; ask before deleting) | not supported | `GET /workers/invites`, `DELETE /workers/invites/{id}` | no |
| Remove a worker that joined with an invite (admin; ask first) | not supported | `POST /workers/removals` `{"workerId": "<worker ID>", "certificateId": "<certificate ID>", "runs": "finish"}` (`runs`: `finish` or `stop`) | no |
| List or manage API keys and service accounts (builtin auth; admin, or a namespace `manager` for accounts and own user keys scoped only to namespaces they manage; no management role answers 403; out-of-scope IDs answer 404 and lists omit them; ask before delete, disable, or expiry changes) | not supported | `GET`/`POST /api-keys` and `GET`/`PATCH`/`DELETE /api-keys/{keyId}` (every key the caller manages, both kinds), `GET`/`POST /service-accounts`, `GET`/`PATCH`/`DELETE /service-accounts/{id}`, `POST /service-accounts/{id}/keys`, `PATCH`/`DELETE /service-accounts/{id}/keys/{keyId}` | no |
| Approve, reject, push back a waiting step | `dagu_execute`, with `expectedIteration` from the `iteration` of the step's `approval` or `humanTask` | `POST …/steps/{step}/approve`, `reject`, or `push-back`, and `…/human-tasks/{id}/complete` or `push-back`, with `?expectedIteration=` from the step's `approvalIteration`, or `0` without one | not supported |
| Read, answer, or end a waiting chat or `ask_user` step | `dagu_read` (`run`): the step's `chat` has `waitingFor` and its latest messages; then `dagu_execute` `send_message` or `end_chat` with the run's `attemptId` | `GET`/`POST /dag-runs/{name}/{id}/steps/{step}/messages` (`{"message": "..."}`), `POST …/end-chat`; sub-run steps under `/dag-runs/{name}/{id}/sub-dag-runs/{subId}/steps/{step}/` | not supported (`dagu chat` is local-only) |
| Keep a step that has not started from starting, or release it (ask before a release) | `dagu_execute` `hold` or `release` with `stepName`; a held step has `hold` in `dagu_read` (`run`) | `PUT …/steps/{step}/hold` (`{"hold": true}` or `false`) | `hold`, `release` |
| Set the status of a step whose work was done by hand (ask first) | `dagu_execute` `set_status` with `stepName`, `status`, the step's `failureId`, and for `succeeded` the `outputs`; an output that the workflow reads and that has no value is refused and named in `details.outputs` | `GET …/steps/{step}/settable-outputs`, then `PATCH …/steps/{step}/status` | not supported |
| Schedule | `schedule:` via `dagu_change` | edit the DAG spec | no separate command |

The live MCP `tools/list` schema and the server's OpenAPI document are authoritative over this table. Commands that cannot run remotely fail with `only supports the local context`; do not retry them locally without saying so.

## Practical notes

- MCP is JSON-RPC over HTTP: `initialize`, `notifications/initialized`, then `tools/call`, sending the returned `Mcp-Session-Id` header on every later request and `Accept: application/json, text/event-stream`. Tool arguments are flat, for example `dagu_change` `{type, name, spec, mode}` and `dagu_execute` `{action, name, dagRunId}`, `dagu_read` `{target: "dags"}`; `mode` defaults to `preview`, so send `mode=apply` to write.
- For failure diagnosis, call `dagu_read` with `{"target":"diagnose","name":"pipeline","dagRunId":"latest"}` and the same namespace and library fields used to read the run. Each entry of `failures` and `aborts` has the `path` of steps from the root to where a branch ended, the recorded `error`, and a `logUri` to read next. Check `gaps` and `truncated` before treating the result as complete.
- For create and update, preview, check `valid`, apply, then read the DAG back.
- To preview a step retry, call `dagu_execute` with `action: "retry"`, `name`, `dagRunId`, `stepName`, and `dryRun: true`. For a nested step, use the root run and add the owning `subDAGRunId`. `includeDownstream: true` includes descendants in that run. Check `retryPlan`, then omit `dryRun` and use the concrete root `dagRunId` to submit.
- Report a run's `statusLabel` (such as `succeeded`), not the numeric `status`.
- Pass the key to `curl` through a config file on stdin (`-K -`) so it stays out of argv and output.
- A new key's secret is in the create response (`key`) only. Prefer asking the user to create keys in the Web UI. When you create one by API, write the response to a file with mode 600, never to tool output or chat, and give the user the path.
- A service account holds the role and namespace grants. Its keys only prove the caller is the account.
- Key limit: at most 10 keys per service account (the 11th answers 409). Expired keys count until deleted.
- `PATCH /service-accounts/{id}` with `"disabled": true` stops all the account's keys. `false` restores the unexpired ones.
- `expiresAt` (RFC 3339) makes a key fail from that time. On create it must be in the future. On `PATCH`, a past time expires the key at once, and `null` removes the expiry, which revives an expired key. Answers show `expired: true` once it passes.
- To rotate a service account's key, confirm the old key's new expiry with the user first, then:
  1. Read the old key with `GET /service-accounts/{id}`. If it has expired, create a new key instead.
  2. `POST /service-accounts/{id}/keys` with a new, unique `name` and the old key's `allowedSurfaces`; add `expiresAt` if the new key should expire. If it times out, look for that name under the account before retrying; if it exists and the secret is lost, report that and leave the old key alone.
  3. `PATCH /service-accounts/{id}/keys/{oldKeyId}` with an `expiresAt` a few days ahead, or its current `expiresAt` if that is sooner. Never extend it. The Web UI's Rotate uses 7 days.
  4. If the `PATCH` is refused, the new key exists and the old expiry is unchanged. If its outcome is unknown, read the old key back. Report the result; do not create another key on retry.
  5. Both keys work until the old one expires, while the account is enabled.
- A step with `wait_for: internet` asks `https://cp.cloudflare.com/generate_204`, then `https://www.gstatic.com/generate_204`. Where a network blocks them, set `internet_check_urls`, or `DAGU_INTERNET_CHECK_URLS` with commas, to `https://` addresses on the host that executes the runs: a worker uses its own.
- An invite from `POST /workers/invites` appears only in that response. Hand it to the user for the worker host; never log, store, or repeat it. Take `certificateId` for a removal from `GET /workers`.

## Publish a DAG as an A2A agent

A server can serve DAGs to other agents over A2A 1.0 JSON-RPC. It is off by default.

It needs `auth.mode: builtin` (other modes answer 401 to every A2A call) and `queues.enabled: true` (otherwise new messages are refused). Ask before changing the server configuration or restarting it.

1. Set `a2a.enabled: true` and `public_url` in the server configuration, then restart. Without `public_url` the server refuses to start. Agent URLs are built from it.
2. Confirm who may run the DAG, then add one YAML file per agent to `paths.a2a_dir` (default `<dags_dir>/a2a`). It goes live at once for every A2A key that can run the DAG. Deleting the file removes the agent.
3. Check the files with `dagu validate <paths.a2a_dir>`. A missing, invalid, or wrong-surface key gets 401 before any agent lookup. With a valid key, an invalid file answers 404 on its agent URLs and is left out of the catalog, so read the reason from `dagu validate` or the server log.
4. Confirm who receives the key and what it may run. Give them a key with `allowedSurfaces: ["a2a"]`, usually a service account's key whose role can run the DAG (`operator`). The key can run every published DAG its effective access can run. `PATCH` replaces `allowedSurfaces`, so send the full list when adding `a2a`.

Publishing file fields:

| Field | Meaning |
|---|---|
| file name | Agent ID: letters, digits, `_`, `-`, at most 64. Extension `.yaml`. |
| `dag` | Required. A DAG name in the default namespace. Each DAG has at most one publishing file; two files for one DAG, or for DAGs that share a run storage name, are all invalid. |
| `name`, `description` | Shown to callers. Default to the DAG's. |
| `tags` | List of strings shown to callers. |
| `text_param` | The declared param a plain-text message fills. |
| `text_output` | The DAG's only output, published as one `text/plain` part of the `outputs` artifact instead of a JSON data part. Its step must declare it as a string: an `outputs` entry of type `string` or of no type, a `type: string` property of `output_schema`, or the `field` of `stdout.outputs` when its `decode` is omitted or `text`. The file is invalid when the name is unknown, the output is not such a string, or the DAG declares other outputs. |
| `retired` | `true` refuses new messages and hides the card and catalog entry. Existing tasks stay readable with direct `GetTask` by the original caller with access to the run's namespace, but `a2a.get_task` fails because it reads the card first. |
| `stream_progress` | `true` lets `SendStreamingMessage` streams carry filtered ACP tool progress (kind and status only). Default `false`. |

Unknown fields make the file invalid.

Endpoints, under `public_url`:

| Path | Purpose |
|---|---|
| `GET /a2a/agents/<id>/.well-known/agent-card.json` | Agent Card |
| `POST /a2a/agents/<id>` | JSON-RPC: `SendMessage`, `SendStreamingMessage`, `GetTask`, `SubscribeToTask`, `CancelTask` |
| `GET /.well-known/ai-catalog.json` | Agents this key may run |

- A message holds exactly one part. A data part (a JSON object) becomes the DAG's params. A text part fills `text_param`, and is refused when the file sets none.
- Send integers beyond 2^53 as strings; larger JSON numbers are rounded.
- A `TASK_STATE_COMPLETED` task's `outputs` artifact holds the DAG's root `outputs`. It is absent when the DAG has none, when every result is missing, skipped, or masked, or when they exceed `max_output_size` (the status message then says so).
- A partially succeeded run is also `TASK_STATE_COMPLETED`. Check the run in Dagu when that difference matters.
- A blocking `SendMessage` returns when the run ends or waits for a person, or after `a2a.max_wait` (default `30s`, counted from admission). Poll `GetTask` while the task is still submitted or working.
- `SendStreamingMessage` streams the task until it ends, or for `a2a.max_wait`. `SubscribeToTask` streams a task that has not ended, so a client follows a long run by subscribing again.
- Another Dagu DAG calls the agent with `a2a.send` and `a2a.get_task` (`steptypes.md`). They need an `https` agent URL. `a2a.send` sends a text part, so the publishing file needs `text_param`.

## Ask first

Deleting DAGs, purging run history, deleting worker invites, removing workers, deleting or disabling API keys or service accounts, editing the DAG directory by hand, or an unclear target. Otherwise proceed without asking which context to use.

## Local-only fallback

- `dagu ls`, `validate`, `dry` and `rm` are local-only. Use them for local inspection or an intentionally managed DAG directory.
- If tiers 1-3 are unavailable, say so and state that the action will be local before taking it; ask first if it changes anything.
- On a denial of a specific operation, report it and stop. Do not look for a more privileged key.
- `dagu start <path>` proves only that a file can run, not that the server discovered it.
- Before local CLI use against the server's data, match its paths and verify with `dagu config`.
- To schedule a DAG by file, place it in the directory the running scheduler reads, which can differ from the CLI's: check the server's `--dags` flag, `DAGU_HOME`, `DAGU_DAGS_DIR` and `dag_discovery.symlinks` (`dagu schema config`), and confirm the DAG shows a next run on the server.
