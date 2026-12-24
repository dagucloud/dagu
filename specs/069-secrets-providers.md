# Spec: Secrets Providers

## Status

Partially implemented.

Conformance covers direct provider references declared on a DAG's `secrets:`
field, build-time validation of that field, live resolution for the
`env`, `file`, `aws`, and `connection` providers, and a retry that fails a step reading an
output stored masked while it reuses outputs the step does not read. It does
not cover the namespace secret registry (`ref:`-style references),
which requires a running Dagu server and its secrets management API.

## Scope

This spec covers `secrets:` entries that resolve directly through a named
provider (`provider:` plus `key:`), independent of any registry. It covers:

- Build-time validation of the `secrets:` field shared by every provider.
- Live resolution, failure, and masking behavior for the `env`, `file`,
  `aws`, and `connection` providers.
- Provider-specific reference parsing for `gcp`, `azure`, `alibaba`, and
  `kubernetes`, to the extent it fails before any network client is created.

It does not define:

- The namespace secret registry, its API, or `ref:`-style entries.
- Live network resolution for `gcp`, `azure`, `alibaba`, `kubernetes`, or
  `vault`. Each of these providers only accepts a server address or
  credential file through `options.*` or Dagu's configuration, neither of
  which a DAG's `secrets:` field can set dynamically (`key` and
  `options` values are used literally and are not expanded like `with:` or
  `env:` values). `vault` also falls back to the standard `VAULT_ADDR`,
  `VAULT_TOKEN`, and other `VAULT_*` variables when its Dagu settings are
  unset. `aws` is the exception: its client honors `AWS_ENDPOINT_URL` and
  the AWS credential environment variables directly, which lets a process
  environment override it without any DAG-level indirection.
- Secret value formatting beyond returning it as a single string (JSON field
  extraction via `options.field` is provider plumbing, not normative here).

## Goal

Workflow authors can inject a value from an external secret store into a
DAG's environment without writing that value into the DAG file, and without
that value leaking into logs or run history.

## Behavior

A `secrets:` entry has a `name` (the environment variable step processes
see) and either a registry `ref` or a `provider` plus `key`. `options` is a
map of provider-specific strings.

Build-time validation, independent of any provider:

- `name` is required, must be a valid environment variable name
  (`[A-Za-z_][A-Za-z0-9_]*`), must not start with `DAGU_`, and must not
  collide with a Dagu-managed runtime environment variable (for example
  `DAG_NAME`).
- Names must be unique within a DAG.
- Exactly one of `ref` or `provider` plus `key` must be set.
- `options` is rejected alongside `ref`.
- `ref` must match `[a-z0-9][a-z0-9-]*(/[a-z0-9][a-z0-9-]*)*` in full.
  Each nonempty segment starts with an ASCII lowercase letter or digit,
  followed by ASCII lowercase letters, digits, or hyphens. Internal and
  trailing hyphens are allowed. Empty segments, leading or trailing slashes,
  uppercase letters, underscores, and Unicode characters are rejected.

All secrets are resolved once, before any step runs. A DAG run fails
immediately if any secret fails to resolve; no steps execute.

An unregistered `provider` fails with `unknown secret provider: <name>`.

Every resolved secret value is masked wherever Dagu writes run output: the
step's stdout/stderr log files on disk, the rendered status tree, and stored
run status (error messages, output variables, outputs a step publishes, step
configuration, and the params and `parallel` items that a step lists for its
child runs). The child run itself stores its params as it gets them. Published
outputs include values written to `DAGU_OUTPUT_FILE`. In stored run status, a
secret that appears in escaped form inside JSON text, such as a value
containing `"`, `\`, `<`, `>`, `&`, or a newline, is masked too. The mask
replaces the literal value with `*******`.

A value that the DAG selects from a JSON secret with a path is masked in the
same places, from the start of the run. The path is in a reference of the DAG
file or its base config to the secret, as in `${DATA.password}`, or to a
variable or param that has the value of the secret or of a part of it. A
selected value of fewer than four characters, and `true`, `false`, and `null`,
are not masked, since they are part of too much other text. A value that a step
takes out of the secret on its own, such as with `jq`, is not known to Dagu and
is not masked.

Masking does not change the values steps exchange within a run. A later step
of the same run reads a published output with the secret intact.

A run can instead restore a step's stored result without executing the step
again: a retry of the run or of a step, a retry with an edited DAG, resume after
an approval or a human task, a run that carries another run's outputs, and the
retry of a step that starts a child run, including one in a `parallel:` step,
which retries the child run and restores its steps. A step in a child run of a
`parallel:` step that retries under its own retry policy is retried that way
too, within the same run of the parent. Stored outputs stay masked, and stored
status records which outputs masking changed. A step that reads a recorded
output after such a restore fails, before it runs except where described below,
with an error that names the step and the output and says the producing step has
to run again, together with the steps after it. When both are steps of a child
run, that takes a retry of the child run, not of the parent. A step reads an
output where value resolution inserts it into one of the step's fields:

- `${steps.<id>.outputs.<name>}` reads that published output.
- `${<id>.outputs}` and any path or slice under it read the published outputs
  when the step published any, and the captured output document otherwise.
- `${<id>.output}` and any path or slice under it read the captured output
  text, or the step's output variable when no captured text is stored.
- `${NAME}`, `$NAME`, `${env.NAME}`, and `${NAME.path}` read an output variable
  when the value under that name in the step's scope is the output variable.

Each reference fails only when masking changed the output it reads: a published
output by its name, or all of them when masking changed their names, and
otherwise the stored output or output variable as a whole, whatever part a path
or slice selects. A reference that resolution leaves as written reads nothing:
an escaped reference, and a `js` or `template` script, which is passed on as
written. In a step's command or script that a local POSIX shell runs, Dagu
leaves `$NAME` and `${NAME}` to the shell, which reads them from its environment
like any program, so they are not checked. Dagu inserts the value itself, so the
read is checked, in a condition, with another shell, a direct command, SSH, or a
container, and for a `"${NAME}"` inside a single-quoted span, which it quotes
into place. `${env.NAME}` and the step-output forms are resolved by Dagu
everywhere.

A variable the step's own `env:` defines takes the place of the output variable
in its other fields and in the `env:` entries after the one that defines it, and
of two predecessors that set the same variable, the one later in scope order
does. A foreach body step reads outputs in its own scope, which holds the
foreach step's output variables under its own `env:`. A child run a step starts
checks the reads of its own steps, not the starting step's.

A shell or a program the step runs that reads an output variable from its
environment, and an executor that takes a variable by name, such as through
`pass_env`, receive `*******`; only the reads above are checked. A handler step
and a human task report on the run rather than do its work, so they read an
output stored masked as it is, as `*******`; only a human task's preconditions
are checked, along with the fields resolved before them when it has any. When
masking changed the name of a published output, or masked the published outputs
as text, every published output of that step counts as masked. Outputs that
masking did not change are reused unchanged, and a value supplied for an output
of a carried step replaces the recorded one, including the captured output when
it names the step's `output:` variable, unless the step also stores a legacy
outputs payload, which keeps the captured output recorded. An approval input
replaces the recorded output variable of the same name.

A precondition decides on what it reads, including the fields Dagu resolves
before it: the step's env, working directory, stdout and stderr paths, and retry
and repeat settings. A step whose such field reads a recorded output fails
before its preconditions run, and a precondition that reads one fails the step
whatever it decides, without running a command it would pass the value to. A
step whose preconditions are not met and that read nothing recorded is skipped
as before. A field that an executor resolves while the step runs, such as
foreach items, fails the step at the read, before the executor uses the value. A
repeat condition runs after each execution, so one that reads a recorded output
fails the step after the execution that evaluates it, and so does a field of an
object-form `output:`, which Dagu resolves once the step has produced its
output. The failure is the same on every attempt, so it is not retried,
repeated, or marked successful.

Resume after an approval or a human task cannot run a step before the gate again
without reopening it, so a step after the gate that reads a recorded output
fails on every resume. A step that needs a secret after an approval or a human
task reads the secret itself instead of through an output.

Provider-specific behavior covered here:

- `env`: resolves `key` from the DAG's own env scope and the run's runtime
  profile entries first (see [Spec 070](070-runtime-profiles.md)), then the
  real OS environment. An unset variable fails with
  `environment variable "<key>" is not set`.
- `file`: resolves `key` as a file path. A relative path is resolved against
  the DAG file's own directory. A missing file fails with
  `secret file not found: <path>`.
- `aws`: resolves `key` (a secret name or ARN) through AWS Secrets Manager
  using the standard AWS SDK, which honors `AWS_ENDPOINT_URL` and the AWS
  credential environment variables. A secret Secrets Manager reports as
  missing fails with `AWS Secrets Manager secret "<key>" was not found`.
- `connection`: resolves `key`, a connection name, to an access token of
  that connection in the DAG's namespace ([Spec 107](107-connections.md)).
  `key` must be a literal connection name, which `dagu validate` checks,
  and the entry declares the connection, so the run checks it before its
  secrets resolve. The token stays valid for at least 50 minutes, or half
  the provider's token lifetime when that is shorter; a step that runs
  longer uses a connection-aware step instead. `options.service`, the only
  option, must name one of the connection's services. A connection without
  `allow_token_export`, which only an admin sets, fails with
  `connection "<key>" does not allow token export`. A connection that needs
  reconnecting fails the run too, as every secret failure does. On a worker,
  the token comes from the coordinator.
- `gcp`, `azure`, `alibaba`, `kubernetes`: reference parsing runs before any
  client is created and reports a provider-specific diagnostic for a
  malformed reference (for example, `kubernetes` requires `key` to be
  `secret-name/data-key` or for `options.secret_name` to be set).

[Spec 116](116-workload-identity.md#secrets) defines `options.identity` of the
`aws`, `gcp`, `azure`, and `vault` providers, and the identity that they read a
secret with.

## Errors

Build-time validation failures exit `dagu validate` (and `dagu start`)
nonzero with a diagnostic naming the offending secret and field. Runtime
resolution failures (unknown provider, provider-specific parse errors,
provider fetch errors) fail the DAG run before any step starts, with an
error identifying the secret name and provider.

## Examples

```yaml
secrets:
  - name: API_TOKEN
    provider: env
    key: SOURCE_API_TOKEN
steps:
  - command: |
      curl -H "Authorization: Bearer $API_TOKEN" https://example.invalid
```

```yaml
secrets:
  - name: DB_PASSWORD
    provider: aws
    key: prod/db/password
    options:
      region: us-east-1
      field: password
steps:
  - command: echo "$DB_PASSWORD" | psql-login
```

```yaml
secrets:
  - name: GOOGLE_TOKEN
    provider: connection
    key: work-google
steps:
  - command: |
      curl -H "Authorization: Bearer $GOOGLE_TOKEN" https://gmail.googleapis.com/gmail/v1/users/me/profile
```
