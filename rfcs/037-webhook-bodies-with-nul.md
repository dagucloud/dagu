# RFC 037: Webhook Bodies That Contain NUL

- **Status:** Proposed
- **Date:** 2026-12-04
- **Affected areas:** `cmn/value` (the process environment of a scope) and
  `runctx` (the params layer of a run's scope)

## Problem

[#4581](https://github.com/dagucloud/dagu/issues/4581): a webhook body that
contains a NUL byte fails its step. The step's process gets the body as
the environment variable `WEBHOOK_PAYLOAD`, and no environment value can
hold NUL, so the process cannot start. Only public webhook URLs pass such
a body. A local endpoint's body is JSON, which holds no raw NUL.

## Design

The body stays a param, exactly as on main, and main's size rule stays as
it is. Before the steps run, `webhookPayload`
(`internal/runtime/agent/webhook_payload.go`) writes every webhook body to
a private file named by `WEBHOOK_PAYLOAD_FILE`. When the `WEBHOOK_PAYLOAD=`
entry is too large for one environment entry (`maxEnvEntry`), it also
removes the body from the steps' params and from `DAG_PARAMS_JSON` and
`DAGU_PARAMS_JSON`.

### The export rule

The fix adds one rule at the one point where a scope becomes a process
environment: `EnvScope.ToSlice` (`internal/cmn/value/envscope.go`), the
`KEY=value` list for `cmd.Env`. Every host process a step starts takes
its environment from it: command and script steps, harness CLIs, and
preconditions through `runtime.AllEnvs`, and command substitution
directly.

- When `runctx.NewContext` (`internal/runctx/context.go`) adds the run's
  params to the scope, it marks the `WEBHOOK_PAYLOAD` entry.
- `ToSlice` leaves out a marked entry whose value holds NUL. The name is
  then absent from the list, and no value it shadows takes its place.
- A same-named value from DAG `env`, step `env`, or a profile is a
  separate entry and is exported as configured.

Shell steps read the body from `WEBHOOK_PAYLOAD_FILE`. Nothing changes in
process:

- `$WEBHOOK_PAYLOAD` and `${params.WEBHOOK_PAYLOAD}` still resolve to the
  body, so an HTTP step's `with.body: "$WEBHOOK_PAYLOAD"` still sends its
  bytes.
- `${params}`, `DAG_PARAMS_JSON`, and `DAGU_PARAMS_JSON` keep the body.
  JSON text writes NUL as `\u0000` and never holds a raw NUL, so these
  follow the size rule alone.

### Bytes

The fix changes no bytes: it only decides whether one entry is exported.
Verified on main, a body of valid UTF-8 with NUL reaches the file and
the in-process value byte for byte:

1. `intake.WebhookRuntimeParams` (`internal/intake/webhook.go`) writes
   the body with `strconv.Quote`, so NUL becomes the escape `\x00`.
2. The params parser undoes it with `strconv.Unquote`
   (`unquoteParamValue`, `internal/spec/params.go`). An undeclared
   `WEBHOOK_PAYLOAD` passes through literally, never evaluated
   (`isInternalRuntimeParam`, `internal/spec/dparams_runtime.go`).
3. The queued status keeps the params as the JSON list `paramsList`, where
   NUL is `\u0000`, and decoding gives it back.
4. The process that runs the run restores its params from that list:
   locally in `restoreDAGFromStatus` (`internal/cmd/helper.go`), which
   quotes and parses them again as in steps 1 and 2, and on a worker from
   the status its task carries as JSON.
5. `webhookPayload` writes the value with `os.WriteFile`, as bytes, and
   runctx puts the same value in the scope.

A body that is not valid UTF-8 never reaches a webhook run on main. The
relay frame carries the body as a JSON string, decoded into a Go string
(`deliver`, `internal/cloudrelay/conn.go`), and a local endpoint's body
is JSON. Both decodings replace an invalid byte with U+FFFD. The stored
status would do the same: `encoding/json` writes invalid UTF-8 as U+FFFD,
which alters any param on main and is out of scope.

## Known limits

- **Configured values follow normal precedence.** A DAG `env`, step
  `env`, or profile value named `WEBHOOK_PAYLOAD`, or one that copies the
  body, such as an `eval` or a derived param, is exported as configured
  and fails on NUL as today; read `WEBHOOK_PAYLOAD_FILE` instead.
- **Harness containers.** A harness step in a container takes the scope
  as a map that in-process resolution also reads, so it still receives
  the entry and fails on NUL as today; run that harness on the host.
- **Older workers.** An older worker, or a downgraded server, still
  exports the entry and fails the step as today; upgrade workers first.

## Out of scope

Each of these is a separate defect on main:

- A body that ends in a backslash corrupts the run's params,
  [#4620](https://github.com/dagucloud/dagu/issues/4620).
- `DAG_PARAMS_JSON` can outgrow an environment entry while
  `WEBHOOK_PAYLOAD` fits,
  [#4621](https://github.com/dagucloud/dagu/issues/4621).
- A param that is not valid UTF-8 is altered by the stored status,
  [#4623](https://github.com/dagucloud/dagu/issues/4623).
- A crash between the queued status and the queue item loses a delivery,
  [#4580](https://github.com/dagucloud/dagu/issues/4580), the subject of
  [RFC 036](036-queue-admission-of-new-runs.md).

## Verification

- Send a public webhook URL a body of valid UTF-8 with NUL, and dispatch
  it from the queue. The shell step starts without `WEBHOOK_PAYLOAD`, and
  `WEBHOOK_PAYLOAD_FILE` holds the exact bytes, locally, on a worker, and
  after a retry from the stored status.
- In the same run, an HTTP step with `with.body: "$WEBHOOK_PAYLOAD"`
  sends the exact bytes. `DAG_PARAMS_JSON`, `DAGU_PARAMS_JSON`,
  `${params}`, `WEBHOOK_HEADERS`, and the other params are as on main.
- A DAG `env` value named `WEBHOOK_PAYLOAD` is exported as configured.
- Bodies without NUL, small and oversized, behave as on main.
