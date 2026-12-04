# RFC 037: The Webhook Body as a Run Input

- **Status:** Proposed
- **Date:** 2026-12-04
- **Affected areas:** `spec` (params, the params JSON, rebuilds), `ir`
  (`DAG.WebhookPayload`, run status, the restore classification), `runctx`
  and `runtime/agent` (the export and the file), webhook ingress
  (`service/frontend`, `publicwebhook`, `intake`), the paths that restore
  a run or hand it to another process (`cmd`, `runtimeenv/transport`,
  `service/scheduler`, `service/coordinator`, `service/worker`,
  `subflow`), and `docs`

## Summary

A webhook's body reaches its run as the param `WEBHOOK_PAYLOAD` today, so
it travels wherever params go, and no check made while params resolve can
bound the run's environment. This RFC keeps the body apart from the
params, from ingress to the steps, as a run input recorded with the run.
When the run starts, one rule reads only the body and the host and decides
whether to export it inline. `WEBHOOK_PAYLOAD_FILE` always carries it.
`${params.WEBHOOK_PAYLOAD}` and `${env.WEBHOOK_PAYLOAD}` keep working as a
runtime alias of the exported value. A declared `WEBHOOK_PAYLOAD`, its
default, and a value given by hand keep working for runs without a
webhook body.

## Problem statement

A webhook body is a param on `main`, so it travels wherever params go:

- into `WEBHOOK_PAYLOAD`, `${params}`, `DAG_PARAMS_JSON`, and
  `DAGU_PARAMS_JSON`;
- into params that an `eval` derives from it;
- into DAG `env` entries that refer to it.

Three faults follow (#4581):

- A body with a NUL byte is accepted, but no environment value can hold
  one, so no step can start (`exec: environment variable contains NUL`).
- A large body is checked only as `WEBHOOK_PAYLOAD`, at step start. By
  then derived params, and the params JSON that lists them, already hold
  copies. On Linux an entry of 128 KiB or more stops the step from
  starting.
- The params parser misread a quoted value that ends in an escaped
  backslash, so a body ending in `\` became different params.

PR #4587's head decides during the build whether to withhold the body. It
records the decision on the DAG (`WebhookPayloadWithheld`), and every
reader of the params applies it. Review found:

1. **CI fails.** `TestEveryJSONExcludedFieldIsClassified` refuses the
   decision field.
2. **The size decision uses incomplete params.** A 70 KiB body passes the
   check. A later param whose `eval` reads it then puts a second copy into
   the params JSON, whose 140 KiB entry Linux refuses.
3. **Queued dispatch and retry resolve dotenv paths against the raw
   body.** They assign the stored params to the DAG before the rebuild
   that decides.
4. **A base config can keep a stale decision.** `mergo.WithOverride`
   keeps a base `true` over a child's `false`.

The cause is the body being a param. Whether the environment fits depends
on what resolves after the decision, and what resolves after it depends
on the decision.

This RFC's first draft took the body out of the params but failed review:

- it refused a declared `WEBHOOK_PAYLOAD` and `${params.WEBHOOK_PAYLOAD}`,
  which breaks existing DAGs, including the repository's example;
- a same-run rebuild could drop the body;
- it promised exact bytes without saying which bytes each endpoint
  delivers;
- it promised that a run always starts, which a check of one entry cannot
  promise.

## Goals

1. A body's bytes never stop a run from starting by themselves. Neither a
   NUL byte nor a size up to `webhooks.max_payload_size` does.
2. Steps on the agent's file system read the body, exactly as its
   endpoint delivered it, from `WEBHOOK_PAYLOAD_FILE`. This holds on every
   attempt, and on every host that runs the agent.
3. `$WEBHOOK_PAYLOAD`, `${params.WEBHOOK_PAYLOAD}`, and
   `${env.WEBHOOK_PAYLOAD}` give the body whenever it is exported. Dagu
   copies the body into no param, no params JSON, and no other entry.
4. Existing DAGs keep working. This covers a declared `WEBHOOK_PAYLOAD`
   and its default, a value given by hand, and the repository's example.
5. One rule decides the export. It reads only the body and the host, and
   stores nothing.
6. The params parser reads back every value that `strconv.Quote` writes.

## Non-goals

- **`WEBHOOK_HEADERS`.** It stays a param. It holds only the headers that
  the author forwards, and HTTP refuses NUL in a header value.
- **Copies the author makes.** A step or DAG `env` entry that copies the
  body makes a value of the author's, which counts toward the host's
  limits like any other.
- **A raw ingress path.** No endpoint needs one (see Ingress), so bodies
  that are not valid UTF-8 reach Dagu from neither.
- **Budgeting a step's whole environment.** The export is best effort; the
  file is the guarantee.

## Design

### Invariants

- **V1 Apart.** No param, no `${params}`, and neither params JSON export
  ever holds the body.
- **V2 One export.** Only `WEBHOOK_PAYLOAD` carries the body inline, and
  only where the host can hold it as one entry. The alias references give
  the same value.
- **V3 Exact bytes.** `WEBHOOK_PAYLOAD_FILE` holds the bytes the endpoint
  promises. This holds across enqueue, the queue, dispatch, every
  rebuild, retry, transport to a worker, and command-step children.
- **V4 Nothing stored about the export.**

### Ingress

Each endpoint promises these bytes:

| Endpoint | The body |
| --- | --- |
| Local `POST /webhooks/{name}`, with a `payload` member | That member's value, encoded by Go's `encoding/json`, as today |
| Local, any other valid JSON body | The request's bytes as sent |
| Local, an empty body | `{}`, as today |
| Public URL | The bytes the relay delivers: the sender's body, which the relay carries as a JSON string, so it is valid UTF-8 and may hold NUL |
| `dagu start`, `dagu enqueue`, the API's run endpoints | None; a `WEBHOOK_PAYLOAD` param can supply one (see Sources) |

Both webhook endpoints hand the body to the enqueue as its own input
rather than as `WEBHOOK_PAYLOAD=` in the params string. Only
`WEBHOOK_HEADERS` stays in the params string.

A run's body is absent, or present with zero or more bytes. A public URL
request with an empty body has a present, empty body. A local request
never does, because its empty body becomes `{}`.

### Sources

1. The body that the run's webhook supplied, or that its record holds,
   even when empty.
2. Otherwise, a `WEBHOOK_PAYLOAD` param as the params resolve: one given
   by hand, or else the declaration's default or `eval`.
3. Otherwise, the run has no body.

A body from source 1 satisfies a declaration of `WEBHOOK_PAYLOAD`. The
declaration's default and `eval` do not run, and its `required` flag and
type are not checked against the body. A param from source 2 becomes the
body once the params resolve. Either way, `WEBHOOK_PAYLOAD` then leaves
the param map. The build's param resolution does all of this in one
place.

`spec.buildResolvedParamsJSON` returns raw JSON params verbatim today,
even after a member was taken out. It now returns them verbatim only when
they hold no `WEBHOOK_PAYLOAD` member. Otherwise it encodes the object
again without that member, and keeps every other member's value as
written.

### Record, restore, and transport

- **Record.** The run's status keeps the body as `webhookPayload`, a
  base64 value, which is absent when the run has none. Base64 keeps NUL
  and any other byte. A run recorded by this version never holds the body
  in `params` or `paramsList`.
- **One decoder.** One function reads a status into its params and its
  body, with this precedence:
  1. `webhookPayload`;
  2. a `WEBHOOK_PAYLOAD` entry of `paramsList`, for a status recorded
     before this change;
  3. a `WEBHOOK_PAYLOAD` entry of the raw `params` string, when
     `paramsList` is empty.

  A legacy entry leaves the params it returns, as a source 2 param does.
  Params that an older run derived from the body keep the copies they
  recorded.
- **Every restore uses the decoder,** before any dotenv path resolves:
  - `cmd`'s restore of a run;
  - the API's retry;
  - `runtimeenv/transport`;
  - the scheduler's dispatch, including its fallback to `params`;
  - the coordinator's task load;
  - the worker's retry.
- **Rebuilds.** The DAG carries the body as `ir.DAG.WebhookPayload`,
  excluded from JSON like `Params`. Every same-run rebuild takes it as an
  input apart from the params, and sets it on the rebuilt DAG. This
  covers `RebuildFromYAML`, `EvaluateDeferredParams`, and rebuilds
  without YAML. `RestoreUnpersistedFrom` copies the field, which joins
  `restoredFields`.
- **Transport.** The body crosses process boundaries in two places only:
  - inside the queued status, which the store, the retry process, and the
    coordinator's task already carry;
  - in a command-step child's request: in process from the parent DAG,
    and in a dispatched start task as a new bytes field.

  No params string, argument list, or `--params-stdin` carries it.

### The export

`runctx` builds a run's environment in layers. Last of all, above
secrets, it sets the two names from the run's own body, whatever any other
layer, the parent run, `pass_env`, or the base environment holds:

- `WEBHOOK_PAYLOAD_FILE`: this run's file when the run has a body, and
  unset otherwise.
- `WEBHOOK_PAYLOAD`: the body when `ir.WebhookPayloadExportable` holds,
  and unset otherwise.

`ir.WebhookPayloadExportable` holds when both of these do:

- the body has no NUL byte;
- `WEBHOOK_PAYLOAD=<body>` is under the host's entry limit: 128 KiB on
  Linux and macOS, and 32,767 UTF-16 code units on Windows.

`${params.WEBHOOK_PAYLOAD}` and `${env.WEBHOOK_PAYLOAD}` in the DAG's
`env` and in step fields resolve when the run starts, like `DAG_RUN_ID`.
They give the body when it is exported and empty when it is withheld.
Without a body, they resolve as an absent param or variable does today.
Neither enters the param map, so neither reaches `${params}` or a params
JSON export.

Each agent writes its own file, from the body it was given, before it
builds the run context. That covers a retry, a worker, and a command-step
child; none reads another agent's file. The file goes in a private
temporary directory, mode `0600`. The agent removes it when the run
ends.

The export reads the body and the host, and nothing that resolves. A
value that resolves later can copy the export, but that copy is an entry
of its own. Nothing about the export is decided during the build, so
nothing is stored, restored, or merged.

### Before the run starts

A param's default or `eval`, a dotenv path, and `worker_selector` resolve
while the DAG loads, before the run's variables exist. There:

- **`${params.WEBHOOK_PAYLOAD}` with a source 1 body** is an unresolved
  reference. It is left as written, and the build records its
  unresolved-reference notice, as for any binding it cannot resolve.
- **`${params.WEBHOOK_PAYLOAD}` with a source 2 param** gives that param,
  as today.
- **`${WEBHOOK_PAYLOAD}` and `${env.WEBHOOK_PAYLOAD}`** resolve from the
  loading process's environment, as any variable does, and never from the
  run's body.

A webhook DAG that reads the body in one of these places moves the read
into a step, which reads `WEBHOOK_PAYLOAD_FILE` and writes an output for
later steps. The docs' migration notes say so.

### Quoting

A backslash inside a double-quoted param value escapes the next byte. The
writer still spells a trailing backslash as `\x5c`, which both this parser
and released parsers read as `\`. A review of the PR asked to drop that
spelling, but a worker one version behind still needs it to read the
params this version writes.

### Where each rule lives

| Rule | Its one place |
| --- | --- |
| Ingress | `intake`'s webhook enqueue, used by both endpoints |
| Sources, V1 | The build's param resolution (`spec`), with `buildResolvedParamsJSON` |
| Record and decode | The status builder, and one decoder (`ir`) used by every restore |
| Rebuilds | `RebuildFromYAML` and `EvaluateDeferredParams` (`spec`), with `RestoreUnpersistedFrom` (`ir`) |
| V2, the export | `runctx`'s last layer, with `ir.WebhookPayloadExportable` |
| The file | The agent's start (`runtime/agent`) |
| Quoting | `quotedParamEnd` and `QuoteRuntimeParams` (`spec`) |

Removed:

- from the PR's head:
  - `ir.WithholdsWebhookPayload`, `ir.ReferencedParams`, and
    `ir.DAG.WebhookPayloadWithheld`;
  - `payloadDecision`, and the decision inside `resolveLegacyEntries`;
  - the agent's withholding;
  - the `WEBHOOK_PAYLOAD` case of `isInternalRuntimeParam`;
- from the first draft:
  - the reserved name and its load error;
  - the writer that put the body back into the params on the wire.

The parser fix in `quotedParamEnd` and the per-host entry limit stay.

## Security

- A sender's bytes never reach a param's `eval` command, or any value that
  resolves at load.
- The file stays private to the run.
- The status holds the body as it holds params today, readable by those
  who can read the run.

## Failure behavior

- **A NUL byte, or a body too large for this host.** `WEBHOOK_PAYLOAD` is
  unset, the alias references give empty, the file holds the body, and
  the run starts.
- **The file cannot be written.** The run fails to start, as today.
- **A pre-run field reads a webhook body.** The reference stays as
  written, and the build records a notice.

## Performance

- A run start scans the body once for NUL and measures one entry.
- The build no longer builds the params JSON twice, removes a member from
  it, or compacts it.
- The status holds the body once, base64-encoded, at 4/3 of its size,
  where it held it in `params` and in `paramsList` before.

## Compatibility

| Use | `main` | This RFC |
| --- | --- | --- |
| `$WEBHOOK_PAYLOAD` in a step's process | The body; unset when too large | The same; also unset with a NUL byte |
| `${params.WEBHOOK_PAYLOAD}` or `${env.WEBHOOK_PAYLOAD}` in a step field or the DAG's `env` | The body; `${params...}` even when too large | The body when exported; empty when withheld |
| `${params.WEBHOOK_PAYLOAD}` in a param's `eval`, a dotenv path, or `worker_selector` | The body | A webhook run: left as written, with a notice. A run by hand: the param, as today |
| `WEBHOOK_PAYLOAD_FILE` | Set whenever a `WEBHOOK_PAYLOAD` param exists | Set whenever the run has a body: the same runs |
| A declared `WEBHOOK_PAYLOAD` | A default for runs by hand, replaced by a webhook's body | The same; a webhook's body also satisfies `required` and is not type-checked |
| An empty public URL body | The param `WEBHOOK_PAYLOAD=` | A present, empty body, which wins over a declared default |
| `${params}`, `DAG_PARAMS_JSON`, `DAGU_PARAMS_JSON` | Hold the body (the JSON only when it fits) | Never hold it |
| Raw JSON params with a `WEBHOOK_PAYLOAD` member | Kept verbatim in the params JSON | The member leaves the params JSON |
| A DAG `env` entry, a secret, or an inherited variable named `WEBHOOK_PAYLOAD` or `WEBHOOK_PAYLOAD_FILE` | Can shadow the run's values, or show through when withheld | The run's own values win |
| `WEBHOOK_HEADERS` | A param | Unchanged |

The repository's example `examples/workspace-demo/dags/webhook-intake.yaml`
declares `WEBHOOK_PAYLOAD` with a default and reads
`${params.WEBHOOK_PAYLOAD}` in a step. It works unchanged. The docs'
runtime variables, webhook, and public URL pages gain the precedence, the
alias, the pre-run behavior, and the limits below. RFC 028's "What the run
receives" points here.

## Migration of existing on-disk state

- **Statuses recorded before this change** hold the body in `params` and
  `paramsList`. The decoder takes it from there as the body. A queued run
  dispatched after the upgrade, and a retry of an older run, therefore
  get the file and the export. Params they derived from the body keep the
  copies they recorded. No record is rewritten.
- **DAG snapshots** hold nothing about the body. The PR's decision field
  was never released.

## Known limits

Each limit is a rare case or a mixed-version window. None is designed
around.

- **Rollback with queued or retried webhook runs.** An older binary reads
  only params, so a run recorded by this version gets no body after a
  rollback: no `WEBHOOK_PAYLOAD` and no file. **Rule:** drain queued
  webhook runs before rolling back, and retry this version's webhook runs
  before rolling back.
- **Older workers.** A dispatched webhook run reaches a worker one version
  behind without its body. **Rule:** upgrade workers before the
  scheduler, the server, and the coordinator.
- **The whole environment.** The export is checked one entry at a time. A
  body under the entry limit can still push a step's environment past the
  host's total, and the step then fails to start. The total is about 2
  MiB on Linux by default, and 1 MiB on macOS for arguments and
  environment together. **Rule:** keep the rest of a webhook DAG's
  environment small.
- **Executors off the agent's file system.** SSH, Docker, and Kubernetes
  steps get `WEBHOOK_PAYLOAD_FILE` as a path on the agent's host.
  **Rule:** read `$WEBHOOK_PAYLOAD`, or mount the path into the
  container.
- **A killed agent.** It leaves the file, mode `0600`, in the temporary
  directory. The operating system's temporary cleanup removes it.
- **Very large bodies with distributed workers.** The status carries the
  body at 4/3 of its size inside gRPC messages capped at 16 MiB.
  **Rule:** keep `webhooks.max_payload_size` under 10 MiB when runs go to
  workers.

## Verification and acceptance criteria

- **Bytes, end to end.** The file equals the endpoint's promise:
  - through the local endpoint: a `payload` member, a raw JSON body, and
    an empty body as `{}`;
  - through a public URL: `\u0000` as a NUL byte, and an empty body as
    present and empty;
  - after a queued dispatch across a scheduler restart;
  - after the deferred-param rebuild, and a rebuild without YAML;
  - after a local retry and a remote retry;
  - in a command-step child, in process and dispatched.

  Cases include a trailing backslash, and the configured maximum after
  encoding. An absent body and an empty one stay apart.
- **Launch.** Start real processes with a body one byte under the entry
  limit and at it, on Linux and on Windows. The Windows case includes
  non-BMP text, counted in UTF-16. Assert that the step ran, as well as
  its values.
- **Alias parity.** When exported, `$WEBHOOK_PAYLOAD`,
  `${params.WEBHOOK_PAYLOAD}`, and `${env.WEBHOOK_PAYLOAD}` are equal.
  When withheld, the first is unset and the others are empty, and no
  secret, DAG `env` entry, or inherited value of the same name shows
  through.
- **Isolation.**
  - A child run without a body sees neither name.
  - A command-step child reads its own file after the parent's is gone.
- **Legacy statuses.** Use real fixtures:
  - the body in `paramsList`, with a derived param;
  - the body in raw `params` only;
  - a declared default.

  Each follows the decoder's precedence. A mixed-version dispatch in each
  direction follows the stated rules.
- **Params JSON.**
  - Object input with `WEBHOOK_PAYLOAD`: neither export holds it, and
    every other member is as written.
  - Array input: kept verbatim.
- **Pre-run references.** With a webhook body, a param's `eval`, a dotenv
  path, and `worker_selector` keep the reference and record a notice.
  With a param given by hand, they see the param.
- **The PR's finding 2.** Use a 70 KiB body and a later param whose
  `eval` reads `${params.WEBHOOK_PAYLOAD}`. The workflow runs to
  completion, and neither params JSON export holds the body.
- **Sources.**
  - A webhook body, even an empty one, satisfies a required declaration
    and wins over its default.
  - A run by hand without the param fails as today.
- **Quoting.** Values ending in `\` read back byte for byte, both with
  this parser and with the last released one.
- **Classification.** `TestEveryJSONExcludedFieldIsClassified` passes with
  `WebhookPayload` in `restoredFields`.
- **The example.** The repository's example runs unchanged.

## Alternatives considered

- **Decide during the build and record the decision** (the PR's head).
  The decision cannot see what resolves after it, and its field must be
  carried by every restore and merge.
- **Decide from the body alone and keep it a param.** No cycle, but every
  reader of the params must apply the rule, `eval` copies still reach the
  params JSON, and hosts on different systems decide differently.
- **Reserve the name and refuse `${params.WEBHOOK_PAYLOAD}`** (the first
  draft). It breaks declared params and the repository's example. With
  the alias kept outside the params, nothing in the design needs it.
- **Carry the body as a given param on the wire** (the first draft). It
  puts the body back into params at every boundary, and it depends on the
  old parser. The status already crosses every boundary that matters.
- **Resolve the alias before the run starts.** That puts the body back
  into values that resolve at load, and the cycle with it.
- **File-only delivery.** It guarantees the launch, but it drops the
  `$WEBHOOK_PAYLOAD` that existing DAGs read.
- **Budget the whole environment at launch.** Every launch path would
  need the accounting, out of proportion to the risk.

## Future enhancements

- `WEBHOOK_HEADERS` as a run input, if forwarded headers grow beyond what
  an environment entry holds.
- Delivering the file into SSH and container steps.
- Showing a run's webhook body on its run page, apart from its params.

## References

- Issue #4581 and PR #4587
- RFC 028: Public URLs for Per-DAG Webhooks
  (`rfcs/028-public-webhook-urls.md`)
- Docs: `writing-workflows/runtime-variables.md`,
  `server-admin/authentication/webhooks.md`,
  `server-admin/authentication/public-webhook-urls.md`
