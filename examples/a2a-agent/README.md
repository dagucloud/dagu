# Dagu-to-Dagu A2A example

Instance B publishes the `summarize` DAG as an A2A agent ([RFC 023](../../rfcs/023-a2a-agents.md),
[Spec 111](../../specs/111-a2a-agents.md)). Instance A runs `delegate.yaml`, which uses
`a2a.send` and `a2a.get_task` ([Spec 099](../../specs/099-a2a.md)) to call it. No AI service or real
credential is involved.

| File | Instance | Role |
| --- | --- | --- |
| `summarize.yaml` | B | Target DAG: declared `TEXT` parameter, DAG-level `outputs` (`summary` string, `detail` JSON) |
| `a2a/summarize.yaml` | B | Publishing file: `dag`, `name`, `description`, `tags`, `text_param: TEXT` |
| `delegate.yaml` | A | Caller with a fixed agent URL and the API key in a `secret` |

## Setup

Use disposable directories and free ports; the values below are examples (`$R` is a scratch directory).
Run each instance in its own terminal (or subshell): the `export` lines of one must not leak into the other.

1. Local CA and a server certificate for `localhost` (disposable, never reuse):

   ```sh
   mkdir -p $R/pki
   openssl req -x509 -newkey rsa:2048 -nodes -keyout $R/pki/ca.key -out $R/pki/ca.pem -days 2 -subj "/CN=Dagu example CA"
   openssl req -newkey rsa:2048 -nodes -keyout $R/pki/b.key -out $R/pki/b.csr -subj "/CN=localhost"
   printf 'subjectAltName=DNS:localhost,IP:127.0.0.1\nbasicConstraints=CA:FALSE\n' > $R/pki/ext.cnf
   openssl x509 -req -in $R/pki/b.csr -CA $R/pki/ca.pem -CAkey $R/pki/ca.key -CAcreateserial -out $R/pki/b.pem -days 2 -extfile $R/pki/ext.cnf
   ```

2. Instance B (HTTPS on 18443). `a2a.enabled` needs `public_url`, which is also the base of the agent URLs
   and must match how A reaches B. A2A accepts only built-in authentication with API keys.

   ```sh
   mkdir -p $R/b/dags/a2a
   cp summarize.yaml $R/b/dags/ && cp a2a/summarize.yaml $R/b/dags/a2a/
   export DAGU_HOME=$R/b DAGU_COORDINATOR_ENABLED=false
   export DAGU_A2A_ENABLED=true DAGU_PUBLIC_URL=https://localhost:18443
   export DAGU_CERT_FILE=$R/pki/b.pem DAGU_KEY_FILE=$R/pki/b.key
   export DAGU_AUTH_MODE=builtin DAGU_AUTH_TOKEN_SECRET=<random> \
          DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=<password>
   dagu validate $R/b/dags/a2a          # validates the publishing files
   dagu start-all --host=127.0.0.1 --port=18443
   ```

3. API key for A, with the `a2a` surface (not a default surface). There is no CLI for keys: use the UI
   (API Keys) or `POST /api/v1/api-keys` with an admin token:

   ```json
   {"name":"agent-a","role":"operator","allowedSurfaces":["a2a"],"attributionClass":"service_account","serviceAccountName":"agent-a"}
   ```

   The key is shown once. The role and workspace access are read on every request: the key needs permission
   to run `summarize` (operator is enough), and `CancelTask` also needs the run to belong to the same subject and permission to run the DAG.
   Save it as `$R/a2a.key` with mode 600 and pass it to A as `A2A_TOKEN`; never put it in a DAG, parameter or log.

4. Instance A. Go's HTTP client, which `a2a.send` uses, trusts the CA file named by `SSL_CERT_FILE`. On Linux
   the system certificate directories still load; on macOS and Windows the file replaces the system roots for
   A's process. Certificate verification is never disabled. Check whether `HTTPS_PROXY` applies to `localhost`
   in your environment.

   ```sh
   mkdir -p $R/a/dags && cp delegate.yaml $R/a/dags/
   export DAGU_HOME=$R/a DAGU_COORDINATOR_ENABLED=false DAGU_AUTH_MODE=none   # acceptable only for a throwaway instance on 127.0.0.1
   export SSL_CERT_FILE=$R/pki/ca.pem A2A_TOKEN=$(cat $R/a2a.key)
   dagu start-all --host=127.0.0.1 --port=18081
   dagu start delegate -- PROMPT="one two three four"   # second terminal, same exports (A2A_TOKEN, SSL_CERT_FILE)
   ```

## Discovery

```sh
curl --cacert $R/pki/ca.pem -H "Authorization: Bearer $(cat $R/a2a.key)" https://localhost:18443/.well-known/ai-catalog.json
curl --cacert $R/pki/ca.pem -H "Authorization: Bearer $(cat $R/a2a.key)" \
  https://localhost:18443/a2a/agents/summarize/.well-known/agent-card.json
```

The catalog (AI Catalog v0.9) lists only agents the key may run and links each Agent Card. Both need the key.

## Delegation, replay and cancellation

`delegate.yaml` pins `message_id` to `delegate-${DAG_RUN_ID}`; without it the ID is derived from the run attempt,
step, repeat index and text. Either way a retried step resends the same message ID.
The completed task has one artifact, `outputs`, with one `application/json` data part holding the declared DAG
outputs; `a2a.get_task` exposes it as `${TASK.artifacts[0].parts[0].data.<name>}` (a text part would be `.text`).
The same JSON-RPC calls can be made by hand against `/a2a/agents/summarize` (`$U` below, with `-H "Authorization: Bearer $(cat $R/a2a.key)"`):

```sh
U=https://localhost:18443/a2a/agents/summarize
rpc() { curl --cacert $R/pki/ca.pem -X POST $U -H "Authorization: Bearer $(cat $R/a2a.key)" \
  -H 'A2A-Version: 1.0' -H 'Content-Type: application/json' -d "$1"; }
rpc '{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"replay-1","role":"ROLE_USER","parts":[{"text":"a b c","mediaType":"text/plain"}]},"configuration":{"returnImmediately":true}}}'
rpc '{"jsonrpc":"2.0","id":2,"method":"GetTask","params":{"id":"<task id>"}}'
rpc '{"jsonrpc":"2.0","id":3,"method":"CancelTask","params":{"id":"<task id>"}}'
```

Sending the first request twice returns the same task and starts one run. To cancel an active task, publish a
slow DAG the same way (its own file in `a2a/`), for example `run: sleep 120`, send it, and cancel the returned
task.

## Limitations

- A blocking `SendMessage` waits at most `a2a.max_wait` (default 30s) and then answers the task as it is,
  a deviation from A2A 1.0. Poll `GetTask`, as `delegate.yaml` does. The wait holds a connection and polls the run status.
- `CancelTask` answers the task as it is (possibly still working) and the run stops asynchronously; poll
  until `TASK_STATE_CANCELED`. A terminal task cannot be canceled again (`TASK_NOT_CANCELABLE`).
- Setting `retired: true` in the publishing file stops new messages (`UnsupportedOperationError`) and hides the
  card and catalog entry, while replays and `GetTask`/`CancelTask` of existing tasks keep working until run
  retention. Deleting the publishing file is hard revocation: every endpoint answers 404. Neither deletes a run;
  deleting runs or the DAG removes their tasks.
- Tasks and message ID deduplication are bound to the retained run: once run retention removes the run, `GetTask`
  answers `TaskNotFoundError` and the same ID starts a new one.
  The same ID with different input is refused (`INVALID_PARAMS`).
- Admission has a crash window: if the server dies after creating the run but before queueing it, the run never
  starts, and a replay never enqueues it again (it answers the submitted task or `InternalError`).
- `a2a.send` never retries itself. If its response is lost, the remote task may already run; resend with the same
  message ID (`retry_policy`) only against an agent that deduplicates, such as Dagu.

## Manual acceptance record

Date: 2026-12-10. Binary: `make bin` of commit `604d38896` (version `helm-dagu-2.0.12-290-g604d38896`, no
UI rebuild needed). Linux, B on `https://localhost:18443` (native TLS), A on `http://127.0.0.1:18081`, coordinators
disabled, scratch directories under `/tmp`, synthetic admin and key. Raw replies are trimmed to the relevant fields.

| Check | Commands | Expected | Observed |
| --- | --- | --- | --- |
| Validate | `dagu validate examples/a2a-agent/summarize.yaml`, `.../delegate.yaml`, `dagu validate $R/b/dags/a2a`, `dagu validate $R/b/dags/a2a/summarize.yaml`, `dagu dry summarize.yaml` | no errors | all exit 0; directory: `DAGs: 2 valid`; dry run succeeded. A publishing file validated outside the DAG directory fails with `DAG is not found`, as expected |
| Discovery | catalog and card `curl` above; catalog without a key | entry for `summarize`; 401 without key | catalog `specVersion 0.9`, one entry (`Summarize`, tag `example`); card lists `text/plain` input, outputs `detail: json`, `summary: string`, `maxWaitSeconds: 30`; no key: 401 |
| Delegate A to B over trusted HTTPS | `dagu start delegate` on A | `submitted`, polled to `completed`, data part with outputs | polled 2x; state `completed`; artifact `{"detail":{"chars":18,"words":4},"summary":"4 words"}`; verify step printed `summary: 4 words, words: 4`; run Succeeded |
| Verification is not disabled | same run without `SSL_CERT_FILE` | TLS failure | `x509: certificate signed by unknown authority`, run failed |
| Replay, same message ID and input | `SendMessage` with `messageId: replay-1` twice via curl; count runs of `summarize` on B (`/api/v1/dag-runs?name=summarize`) | same task, one new run | both answered task `1tNIWCX5TQnOAfrfwTrGbz`, `TASK_STATE_COMPLETED`; runs 1 to 2 (the first delegate run, plus one for both sends) |
| Replay, other input | same ID, other text | refused | `-32602 INVALID_PARAMS`, "already used with other parameters" |
| Lost response | `SendMessage` with `returnImmediately` and `messageId: lost-1`, discarding the first reply, then resent twice | same task, one run | same task each time (`SUBMITTED`, later `WORKING`); one run of the slow DAG on B. This is manual replay, not a dropped connection; the lost-response retry of `a2a.send` is covered by the existing automated tests (resend with the same ID: Spec 099 conformance; replay after the run ended and concurrent duplicates: `internal/intg` `TestA2ATaskLifecycle`, `TestA2AConcurrentDuplicatesStartOneRun`) |
| Cancel an active task | `CancelTask` on the `WORKING` task of a 120 s DAG, then `GetTask` 6 times | `CANCELED` stays readable | `CancelTask` answered `WORKING`, all 6 later `GetTask` answered `TASK_STATE_CANCELED`; second cancel answered `TASK_NOT_CANCELABLE` |
| Cancel a queued task | not run | | Not exercised manually; covered by `internal/intg` `TestA2ACancelQueuedRunStaysReadable` (the queued run stays readable as canceled) |
| RFC 036 replacement key | none | | PENDING. RFC 036 is a draft and service accounts are not implemented on this commit (a key only carries `serviceAccountName` attribution). Release gate, not a blocker |
| Existing automated coverage | `DAGU_BIN=$PWD/.local/bin/dagu go test -count=1 ./conformance/spec111_a2a_agents/... ./conformance/spec099_a2a/...` | pass | both `ok` |

A second run followed this guide literally (corrected variable names, A with `DAGU_AUTH_MODE=none`, ports 28443 and
28081 range, key created with `POST /api/v1/api-keys`): catalog, delegation with artifact `4 words`, untrusted-CA
failure, replay (same task, one run), changed input refused, retired agent (new message `UnsupportedOperationError`,
card 404, `GetTask` still served) and deleted publishing file (404) all behaved as described above.

Limitations of this record: the keys in the `curl` commands are throwaway and visible in `ps`; one host, no proxy, no crash-window or retention-expiry fault injection, and
no real network loss.
