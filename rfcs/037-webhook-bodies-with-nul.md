# RFC 037: Webhook Bodies That Contain NUL

- **Status:** Proposed
- **Date:** 2026-12-04
- **Affected areas:** `runtime/agent` (the webhook payload rule)

## Problem

[#4581](https://github.com/dagucloud/dagu/issues/4581): a webhook body that
contains a NUL byte fails its step. The step gets the body as the
environment variable `WEBHOOK_PAYLOAD`, and no environment value can hold
NUL, so the step's process cannot start. Only public webhook URLs pass such
a body. A local endpoint's body is JSON, which holds no raw NUL.

## Design

The body stays a param, exactly as on main.

Main already delivers an oversized body by file. Before the steps run, the
agent calls `webhookPayload` (`internal/runtime/agent/webhook_payload.go`)
on the run's params:

- For every run with a `WEBHOOK_PAYLOAD` param, it writes the value to a
  private temporary file and sets `WEBHOOK_PAYLOAD_FILE` to its path.
- When the `WEBHOOK_PAYLOAD=` entry is too large for one environment entry
  (`maxEnvEntry`: 128 KiB on Linux and macOS, 32,767 characters on
  Windows), it removes the param from the steps' params and the body from
  `DAG_PARAMS_JSON` and `DAGU_PARAMS_JSON`.

The fix widens that one predicate from "too large" to "cannot be an
environment value": too large, or contains NUL.

```go
if len(params[i]) >= maxEnvEntry() || strings.IndexByte(payload, 0) >= 0 {
```

A body with NUL then takes the oversized body's path. The step starts,
reads the body from `WEBHOOK_PAYLOAD_FILE`, and has no `WEBHOOK_PAYLOAD`.
The params JSON could carry NUL as `\u0000`, but the body leaves it too,
as for an oversized body, so the variables agree. A body without NUL under
the bound keeps `WEBHOOK_PAYLOAD` as today. The rule covers every run with
a `WEBHOOK_PAYLOAD` param, as the size rule does today.

### NUL round trip

Verified on main, the stored params carry NUL byte for byte to the file:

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
5. `webhookPayload` writes the value with `os.WriteFile`, as bytes.

### Known limit

A param, DAG `env` value, or step field that copies the body, such as an
`eval` or a derived param, copies the NUL and fails as an oversized copy
does today. Read `WEBHOOK_PAYLOAD_FILE` instead.

## Out of scope

These hold on main for any body, oversized ones included, and are filed:

- A body that ends in a backslash corrupts the run's params,
  [#4620](https://github.com/dagucloud/dagu/issues/4620).
- `DAG_PARAMS_JSON` can outgrow an environment entry while
  `WEBHOOK_PAYLOAD` fits,
  [#4621](https://github.com/dagucloud/dagu/issues/4621).
- A crash between the queued status and the queue item loses a delivery,
  [#4580](https://github.com/dagucloud/dagu/issues/4580), the subject of
  [RFC 036](036-queue-admission-of-new-runs.md).

## Verification

- Send a public webhook URL a body with NUL. The step starts,
  `WEBHOOK_PAYLOAD_FILE` holds the exact bytes, `WEBHOOK_PAYLOAD` is
  unset, and `DAG_PARAMS_JSON` lacks the body.
- Retry that run, and run it on a worker. The file holds the same bytes.
- Send a body without NUL under the bound. `WEBHOOK_PAYLOAD` and the
  params JSON carry it as today.
