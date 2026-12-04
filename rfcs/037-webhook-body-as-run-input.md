# RFC 037: The Webhook Body as a Run Input

- **Status:** Proposed
- **Date:** 2026-12-04
- **Affected areas:** `spec` (params parsing, the reserved name), `ir`
  (`DAG.WebhookPayload`, run status), `runctx` and `runtime/agent` (the
  export and the file), the paths that restore a run's params or hand them
  to another process (`cmd`, `service/frontend`, `runtimeenv/transport`,
  `service/scheduler`, `service/coordinator`, `service/worker`), `examples`,
  RFC 028, and `docs`

## Summary

A webhook's body reaches its run as the param `WEBHOOK_PAYLOAD`. A param can
be copied by anything that resolves after it, so no rule decided while
params resolve can know how large the run's environment will be. This RFC
takes the body out of the params. It is kept apart in the run's record,
param and env resolution never see it, and the steps get it as
`WEBHOOK_PAYLOAD_FILE` and, when the host can hold it, as
`WEBHOOK_PAYLOAD`. That decision reads only the body and the host, is made
once where the steps run, and is never stored.

## Problem statement

A webhook body is a param on `main`, so it travels wherever params go: into
`WEBHOOK_PAYLOAD`, `DAG_PARAMS_JSON` and `${params}`, into
`${params.WEBHOOK_PAYLOAD}`, into params that an `eval` derives from it, and
into DAG `env` entries that refer to it. Three faults follow (#4581):

- A body with a NUL byte is accepted, but no environment value can hold
  one, so no step can start (`exec: environment variable contains NUL`).
- A large body is checked only as `WEBHOOK_PAYLOAD`, at step start, after
  the params JSON and derived values already copied it. On Linux an entry
  of 128 KiB or more stops the step from starting.
- The params parser misread a quoted value that ends in an escaped
  backslash, so a body ending in `\` became different params.

PR #4587's current head decides during the build whether to withhold the
body, records the decision on the DAG (`WebhookPayloadWithheld`), and has
every reader of the params apply it. Review found:

1. **CI fails.** `TestEveryJSONExcludedFieldIsClassified` refuses
   `WebhookPayloadWithheld`, which is in neither `restoredFields` nor
   `buildOutcomeFields`.
2. **The size decision uses incomplete params (P1).** The decision is made
   where a declared body enters the `eval` scope. A 70 KiB body passes. A
   later param `DERIVED` with `eval: "${params.WEBHOOK_PAYLOAD}"` then
   copies it, and the params JSON entry holding both is 140 KiB, which
   Linux refuses.
3. **Queued dispatch and retry resolve dotenv paths against the raw body
   (P2).** `runtimeenv/transport` and `cmd/helper.go` assign the stored
   params to the DAG before the rebuild that decides. A dotenv path
   `settings-${params.WEBHOOK_PAYLOAD}.env` then names a different file on a
   queued run than on a fresh one.
4. **A base config can keep a stale decision (P2).** The base is merged
   with `mergo.WithOverride`, which keeps a base `true` over a child's
   `false`. A body withheld under the base's default stays withheld under a
   short webhook override.
5. **The `\x5c` rewrite outlived its parser fix (P3).** `quoteParamValue`
   still spells a trailing backslash as `\x5c` for a parser that no longer
   needs it.

The cause is the body being a param. Whether the environment fits depends
on what resolves after the decision, while what resolves after it depends
on the decision (2). Recording the decision creates a field that every
restore and every merge must carry (1, 3, 4).

## Goals

1. A webhook request that Dagu accepts starts its run, whatever bytes the
   body holds, up to `webhooks.max_payload_size`.
2. Steps read the exact body from `WEBHOOK_PAYLOAD_FILE`, on every host and
   every retry.
3. Steps get `WEBHOOK_PAYLOAD` whenever the host can hold it, and Dagu
   copies the body into no other value.
4. The rule that sets `WEBHOOK_PAYLOAD` reads only the body and the host,
   runs in one place, and stores nothing.
5. The params parser reads back every value that `strconv.Quote` writes.

## Non-goals

- **`WEBHOOK_HEADERS`.** It stays a param. It holds only the headers that
  the author forwards, and HTTP refuses NUL in a header value.
- **Copies the author makes.** A DAG `env` entry or a step that copies
  `${WEBHOOK_PAYLOAD}` makes the author's value, which counts toward the
  host's environment limits like any other.
- **Bodies that are not valid UTF-8.** The file holds them byte for byte.
  Public URL bodies reach the engine as JSON strings from the relay, so
  they are valid UTF-8.

## Design

### Invariants

- **V1** No value that resolves while the DAG loads holds the body: no
  param, `eval`, params JSON, `worker_selector`, or dotenv path.
- **V2** Dagu copies the body into no environment entry but
  `WEBHOOK_PAYLOAD`, and into that one only on a host that can hold it.
- **V3** The body reaches `WEBHOOK_PAYLOAD_FILE` byte for byte, across
  enqueue, queue, dispatch, retry, and transport to a worker.
- **V4** Nothing about whether the body is exported is stored.

### Rules

- **W1 One entry.** A given param named `WEBHOOK_PAYLOAD`, in `NAME=value`
  or JSON form, is the run's webhook body. The build takes it out where it
  parses the given params, before any default, `eval`, reference, or params
  JSON resolves, and keeps it as `ir.DAG.WebhookPayload`, on the final DAG
  after any base config is merged. A run without a body and a run with an
  empty one differ. This is how a webhook supplies the body, how a run
  started by hand can supply one, and how a run recorded before this change
  supplies it again.
- **W2 Reserved name.** A DAG or base config that declares a param named
  `WEBHOOK_PAYLOAD` is refused at load, with a message that names
  `${env.WEBHOOK_PAYLOAD}` and `WEBHOOK_PAYLOAD_FILE`.
- **W3 Record.** The run's status keeps the body as `webhookPayload`. Its
  `paramsList`, which holds the resolved params, never contains it, since
  the resolved params never do.
- **W4 One reader, one writer.** One function reads a status's params and
  returns them with the body. For a status recorded before this change, it
  takes the body out of `paramsList`. Every path that restores a DAG from a
  status uses it, including those that assign params before they resolve
  dotenv paths. One function writes the given params that a run hands to
  another build of itself: its params, quoted, and the body as
  `WEBHOOK_PAYLOAD=`. W1 takes the body out again on the other side.
- **W5 One export.** On the host that runs the steps, `runctx` adds two
  managed run variables for a run with a body: `WEBHOOK_PAYLOAD_FILE`,
  always, and `WEBHOOK_PAYLOAD`, when `ir.WebhookPayloadExportable` holds:
  the body has no NUL byte and `WEBHOOK_PAYLOAD=<body>` is shorter than the
  host's entry limit, 128 KiB on Linux and macOS and 32,767 characters on
  Windows. Like `DAG_RUN_ID`, both exist only once the run starts, so the
  DAG's `env` and step fields that name them resolve then. The agent
  writes the file before the run context is built and removes it when the
  run ends, as today.
- **W6 One quoting.** A backslash inside a double-quoted param value escapes
  the next byte, and every writer quotes with `strconv.Quote`. The `\x5c`
  rewrite goes.

### What references see

| Reference | Sees |
| --- | --- |
| `$WEBHOOK_PAYLOAD` in a step's process | The body when exported |
| `${WEBHOOK_PAYLOAD}`, `${env.WEBHOOK_PAYLOAD}` in a step field or the DAG's `env` | The export, resolved where the run starts |
| `WEBHOOK_PAYLOAD_FILE` | The file, for every run with a body |
| `${params.WEBHOOK_PAYLOAD}` anywhere | An unknown binding, refused as `unknown params.WEBHOOK_PAYLOAD binding` |
| `${params}`, `DAG_PARAMS_JSON` | The params, without the body |
| A param's `eval`, `worker_selector`, dotenv paths | No body: they resolve before the run's variables exist |

Managed run variables take precedence over params and env entries of the
same name, so nothing can shadow the export or the file's path.

### Why there is no cycle

The export reads the body and the host's limit, and nothing that resolves.
Values that resolve later may copy the export, but each copy is an entry of
its own, the size of the export, and `DAG_PARAMS_JSON`, the one entry that
gathers the params, never holds the body. No decision is made during the
build, so nothing about the body is stored on the DAG, restored, or merged.

### Findings resolved

1. No decision field exists. `WebhookPayload` is excluded from JSON like
   `Params` and restored from the rebuild, so it joins `restoredFields`, and
   the rebuild test covers it.
2. Params never hold the body, so no `eval` can copy it into the params
   JSON.
3. A status's `paramsList` never holds the body, and every restore reads
   through W4, so dotenv paths resolve against the same params on every
   path.
4. No field is merged; W1 sets the body after the merge.
5. The rewrite goes (W6).

### Where each rule lives

| Rule | Its one place |
| --- | --- |
| W1 | The build's parsing of given params (`spec`) |
| W2 | Param declaration validation (`spec`) |
| W3 | The status builder (`ir`), which copies the DAG's body |
| W4 | One reader and one writer, used by `cmd`'s restore, the API's retry, `runtimeenv/transport`, the scheduler's dispatch, the coordinator's task load, the worker's retry, and the command-step child (`subflow`) |
| W5 | `runctx`'s managed run variables, with `ir.WebhookPayloadExportable` as the predicate |
| W6 | `quotedParamEnd` and `QuoteRuntimeParams` (`spec`) |

Removed from the PR's head: `ir.WithholdsWebhookPayload`,
`ir.ReferencedParams`, `ir.DAG.WebhookPayloadWithheld`, `payloadDecision`
and the decision inside `resolveLegacyEntries`, the agent's withholding,
the `WEBHOOK_PAYLOAD` case of `isInternalRuntimeParam`, and the `\x5c`
rewrite. The parser fix in `quotedParamEnd` and the per-host entry limit
stay.

## Security

- A sender's bytes never reach a param's `eval` command or any value that
  resolves at load.
- The file stays private to the run and is removed when the run ends.
- The status holds the body as it holds params today, readable by those who
  can read the run.

## Failure behavior

- **A NUL byte, or a body too large for this host.** `WEBHOOK_PAYLOAD` is
  unset, the file holds the body, and the run starts.
- **The file cannot be written.** The run fails to start, as today.
- **A DAG declares `WEBHOOK_PAYLOAD`.** It fails to load with the message
  of W2. A webhook request for it fails with that error and starts nothing.
- **A field refers to `${params.WEBHOOK_PAYLOAD}`.** It fails where it
  resolves, as any unknown param does.

## Performance

- A run start scans the body once for NUL and compares one length.
- The build no longer builds the params JSON twice, removes a member from
  it, or compacts it.
- `paramsList` no longer holds the body, and `webhookPayload` holds it
  once. `params`, the string the run was given, holds it as today.

## Compatibility

| Use | `main` | This RFC |
| --- | --- | --- |
| `$WEBHOOK_PAYLOAD` in a shell | The body; unset when too large | The same; also unset with a NUL byte |
| `${env.WEBHOOK_PAYLOAD}` in a step field or the DAG's `env` | The body; none when too large | The same; also none with a NUL byte |
| `WEBHOOK_PAYLOAD_FILE` | Always set | Unchanged |
| `${params.WEBHOOK_PAYLOAD}` | The body, or a declared default | Refused as an unknown binding |
| `${params}` | Holds the body | Never holds it |
| `DAG_PARAMS_JSON` | Holds a body that fits | Never holds it |
| A param's `eval` that reads the body | Copies it | `${params.WEBHOOK_PAYLOAD}` is refused; `${WEBHOOK_PAYLOAD}` is unset |
| A declared `WEBHOOK_PAYLOAD` param | A default for runs by hand, the body for webhook runs | The DAG is refused at load |
| `dagu start <dag> -- WEBHOOK_PAYLOAD=...` | A param that passes through | Sets the body |
| `WEBHOOK_HEADERS` | A param | Unchanged |

The repository's example `examples/workspace-demo/dags/webhook-intake.yaml`
declares `WEBHOOK_PAYLOAD` and reads `${params.WEBHOOK_PAYLOAD}`. It changes
to read `${env.WEBHOOK_PAYLOAD}` and to show `dagu start webhook-intake --
WEBHOOK_PAYLOAD='{"order_id": "manual"}'` for a run by hand. The docs'
runtime variables, webhook, and public URL pages change likewise, and RFC
028's "What the run receives" points here.

## Migration of existing on-disk state

- **Statuses recorded before this change** hold the body in `params` and
  `paramsList`. W4 takes it out of `paramsList`, so a queued run dispatched
  after the upgrade, and a retry of an older run, behave as new ones. No
  record is rewritten.
- **DAG snapshots** hold nothing about the body. The PR's decision field
  was never released.
- **Downgrade.** A status written by this version holds the body only in
  `webhookPayload`, which an older binary ignores. A retry by an older
  binary runs without `WEBHOOK_PAYLOAD` and the file.
- **Mixed versions during an upgrade.** A task to an older worker carries
  the body as the given param `WEBHOOK_PAYLOAD` (W4), which the older
  worker reads as it does today.

## Verification and acceptance criteria

- A NUL body (`a\0b`): the run starts, the file holds `61 00 62`,
  `WEBHOOK_PAYLOAD` is unset, and `DAG_PARAMS_JSON` holds no body.
- Finding 2: a 70 KiB body, and a later `DERIVED` param whose `eval` reads
  `${params.WEBHOOK_PAYLOAD}` or `${WEBHOOK_PAYLOAD}`. Neither gets the
  body: the first is an unknown binding, the second is unset. Every entry
  of every step's environment fits, and only `WEBHOOK_PAYLOAD` holds the
  body.
- `ir.WebhookPayloadExportable` at one byte under and at the limit, for the
  Linux and Windows limits.
- A dotenv path naming `${params.WEBHOOK_PAYLOAD}` resolves the same on a
  fresh run, a queued run, and a retry (finding 3).
- A base config and a child, with and without a body, give the same export
  as the child alone (finding 4).
- Every string that `strconv.Quote` writes, including ones ending in `\`
  and mixing `\"` and `\\"`, parses back byte for byte (finding 5).
- `TestEveryJSONExcludedFieldIsClassified` passes with `WebhookPayload` in
  `restoredFields`, and the rebuild test restores the body (finding 1).
- A status recorded before this change, with the body in `paramsList`: its
  retry gets the body as a run input, and its dotenv paths do not see it.
- A DAG declaring `WEBHOOK_PAYLOAD` fails to load with W2's message.
- `dagu start <dag> -- WEBHOOK_PAYLOAD=x` sets the file and the export.
- A remote worker and a command-step child get the exact body.
- The webhook example runs with the new reference.

## Alternatives considered

- **Decide during the build and record the decision** (the PR's current
  head). The decision cannot see what resolves after it (finding 2), and
  its field must be carried by every restore and merge (findings 1, 3, 4).
- **Decide from the body alone and keep it a param.** No cycle, but every
  reader of the params must apply the rule, `eval` copies still reach the
  params JSON, and the scheduler and a worker on another OS decide
  differently.
- **A file-backed run input, exported only into the completed step
  environment** (the review's proposal). Adopted, with two changes. The
  export is a managed run variable rather than a variable of the step's
  process alone, so `${env.WEBHOOK_PAYLOAD}` in step fields and the DAG's
  `env` keeps working; it still reads only the body and the host, so no
  cycle returns. The body is recorded in the run's status and handed over
  as a given param, which every store and transport already carries,
  rather than in a new file in the run's directory, which a remote worker
  cannot read and which needs a new field in the coordinator's task.
- **Keep the body in `paramsList` and filter it at each reader.** Every
  reader must filter, and the readers that assign `paramsList` directly are
  where finding 3 came from.
- **Bind a declared `WEBHOOK_PAYLOAD` param to the body when it fits**, to
  keep `${params.WEBHOOK_PAYLOAD}` working. It puts the body back into
  resolution, and the cycle with it.
- **Keep `\x5c` for older parsers.** Only an older worker during an upgrade
  reads params that this version writes, and it misreads the same params
  when its own version writes them. The body no longer depends on it.

## Future enhancements

- `WEBHOOK_HEADERS` as a run input, if forwarded headers grow beyond what an
  environment entry holds.
- Showing a run's webhook body on its run page, apart from its params.

## References

- Issue #4581 and PR #4587
- RFC 028: Public URLs for Per-DAG Webhooks
  (`rfcs/028-public-webhook-urls.md`)
- Docs: `writing-workflows/runtime-variables.md`,
  `server-admin/authentication/webhooks.md`,
  `server-admin/authentication/public-webhook-urls.md`
