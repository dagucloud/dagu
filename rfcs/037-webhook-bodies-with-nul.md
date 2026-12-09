# RFC 037: Webhook Bodies That Contain NUL

- **Status:** Proposed
- **Date:** 2026-12-04
- **Affected areas:** `cmn/value` (the rule and withheld scope entries),
  `spec` (the scope of param evaluation), `runctx` (the scope of the
  steps), and `runtime/agent` (the payload file and the JSON aliases)

## Problem

[#4581](https://github.com/dagucloud/dagu/issues/4581): a webhook body that
contains a NUL byte fails its step. The step's process gets the body as
the environment variable `WEBHOOK_PAYLOAD`, and no environment value can
hold NUL, so the process cannot start. Only public webhook URLs pass such
a body. A local endpoint's body is JSON, which holds no raw NUL. #4581
asks that such a body reach the step process by file only.

## Design

The body stays a param, exactly as on main: the queued status, the
retry, and the worker's task carry it as today.

### One rule

`cmnvalue.WithheldParam(name, value string) bool`
(`internal/cmn/value`) is the rule. It reports true for `WEBHOOK_PAYLOAD`
when `NAME=value` cannot be an environment value: it is too large for one
entry (128 KiB on Linux and macOS, 32,767 characters on Windows, the
bound `maxEnvEntry` holds on main), or it contains NUL. Main applies the
size half in `webhookPayload` today. The fix adds NUL and moves the
predicate into this one function, which every caller below uses.

### The file and the JSON aliases

Main's oversized-body path stays and now takes a NUL body too.
`webhookPayload` (`internal/runtime/agent/webhook_payload.go`) writes
every webhook body to a private file named by `WEBHOOK_PAYLOAD_FILE`.
When the rule holds, it removes the body from `DAG_PARAMS_JSON` and
`DAGU_PARAMS_JSON`. The step process then gets the body by file only, and
escaped NUL can no longer push the aliases past an entry.

### The scopes

Params become environment entries in two scopes, and both call the rule:

- **Param evaluation.** `spec.addEntryToParamScope`
  (`internal/spec/dparams_runtime.go`) builds the scope that a
  `params[].eval` resolves in and runs its command substitutions with. It
  is built at intake and in every load of the run, before runctx.
- **Step execution.** `runctx.NewContext` (`internal/runctx/context.go`)
  builds the scope that every step resolves in and takes its process
  environment from. A withheld param is also left out of the values that
  the DAG env resolves against, as main's oversized path does today.

For a param the rule withholds, each adds a withheld entry in place of
the value. When a withheld entry wins the scope chain:

- the name is absent from every process environment: no raw entry;
- the name is absent from lookups, so `$WEBHOOK_PAYLOAD` is unset, as for
  an oversized body on main;
- nothing it shadows, such as a host or inherited value of the name,
  takes its place.

A value that a higher layer sets for the name, such as DAG `env`, step
`env`, a selected profile, or a secret, wins as usual and is exported as
configured.

### In-process consumers

`${params.WEBHOOK_PAYLOAD}` and `${params}` read the DAG's params
(`newDAGValueResolutionScope`, `internal/runtime/env.go`), not the scope,
so they keep the body. An HTTP step's
`with.body: "${params.WEBHOOK_PAYLOAD}"` sends the exact bytes. The
reference stays a placeholder until the field is resolved, so the body is
never expanded again.

### Bytes

The fix changes no bytes: it decides only where the body appears.
Verified on main, a body of valid UTF-8 with NUL reaches the file and
`${params.WEBHOOK_PAYLOAD}` byte for byte:

1. `intake.WebhookRuntimeParams` (`internal/intake/webhook.go`) writes
   the body with `strconv.Quote`, so NUL becomes the escape `\x00`.
2. The params parser undoes it with `strconv.Unquote`
   (`unquoteParamValue`, `internal/spec/params.go`).
3. The queued status keeps the params as the JSON list `paramsList`, where
   NUL is `\u0000`, and decoding gives it back.
4. The process that runs the run restores its params from that list:
   locally in `restoreDAGFromStatus` (`internal/cmd/helper.go`), and on a
   worker from the status its task carries as JSON.
5. `webhookPayload` writes the value with `os.WriteFile`, as bytes.

A body that is not valid UTF-8 never reaches a webhook run on main. The
relay frame carries the body as a JSON string (`deliver`,
`internal/cloudrelay/conn.go`), and a local endpoint's body is JSON. Both
decodings replace an invalid byte with U+FFFD.

## Known limits

- **`$WEBHOOK_PAYLOAD` is unset** for a body the rule withholds, as for an
  oversized body today; use `${params.WEBHOOK_PAYLOAD}` in process and
  `WEBHOOK_PAYLOAD_FILE` in a shell.
- **Configured copies follow normal precedence.** A DAG `env`, step
  `env`, profile value, or param that copies the body, such as one set
  from `${params.WEBHOOK_PAYLOAD}`, is exported as configured and fails
  on NUL as today; read `WEBHOOK_PAYLOAD_FILE` instead.
- **Older workers.** An older worker, or a downgraded server, still
  exports the body and fails the step as today; upgrade workers first.
- **Isolated steps.** On Linux an untrusted step runs as the restricted
  user, which cannot read the worker's payload file. This holds for
  oversized bodies on main too, and is filed as
  [#4625](https://github.com/dagucloud/dagu/issues/4625); give the body
  to a trusted step.

## Out of scope

Each of these is a separate defect on main:

- A body that ends in a backslash corrupts the run's params,
  [#4620](https://github.com/dagucloud/dagu/issues/4620).
- `DAG_PARAMS_JSON` can outgrow an environment entry while
  `WEBHOOK_PAYLOAD` fits, for bodies without NUL,
  [#4621](https://github.com/dagucloud/dagu/issues/4621).
- A param that is not valid UTF-8 is altered by the stored status,
  [#4623](https://github.com/dagucloud/dagu/issues/4623).
- A value expanded into an `eval` runs the commands it contains, so a
  precondition `eval` that interpolates `$WEBHOOK_PAYLOAD` runs commands
  from a body without NUL,
  [#4624](https://github.com/dagucloud/dagu/issues/4624). Only NUL bodies
  escaped it on main, because their command failed to start. A withheld
  body is unset in that form.
- A crash between the queued status and the queue item loses a delivery,
  [#4580](https://github.com/dagucloud/dagu/issues/4580), the subject of
  [RFC 036](036-queue-admission-of-new-runs.md).

## Verification

- Declare `WEBHOOK_PAYLOAD` before an unrelated shell-backed
  `params[].eval`. The eval runs, and the file holds the exact bytes.
- Send a NUL body whose raw entry fits but whose escaped JSON exceeds an
  entry. The step sees neither `WEBHOOK_PAYLOAD` nor the body in either
  alias, and other params and `WEBHOOK_HEADERS` survive.
- Run command substitution and preconditions with a NUL body. They
  start. A host value named `WEBHOOK_PAYLOAD` stays absent, and DAG
  `env`, step `env`, and selected profile values of the name keep their
  precedence.
- Dispatch a status written by the old binary, locally and on a worker,
  then retry it. The file and an HTTP step's
  `with.body: "${params.WEBHOOK_PAYLOAD}"` carry the exact bytes.
- Bodies without NUL, small and oversized, behave as on main, except that
  an oversized body now also hides a shadowed value of the name.
