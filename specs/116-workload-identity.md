# Spec 116: Workload Identity

## Status

Not implemented.

The behavior is behind the undocumented switch
`experimental_workload_identity`, off by default. With the switch off, the
key `identity` is an unknown field of a DAG and of a step, the REST API
refuses [identity connections](#identity-connections), `dagu identity` and
the identity providers of `dagu connection add` answer as commands that do
not exist, and the paths of the [Identity API](#identity-api) and the
[Setup API](#setup-api) are not found.

Behavior lands in parts, tracked in #5443. Each part that implements a
section of this spec updates this status and adds conformance tests for what
the binary shows.

Implemented so far, with the switch on:

- [Naming an Identity](#naming-an-identity).
- [Issuer](#issuer), with the upload of the keys to [Dagu Cloud](#dagu-cloud),
  and [Key Rotation](#key-rotation).
- [CLI](#cli) and [Identity API](#identity-api).
- [Identity Connections](#identity-connections).
- [Testing an Identity](#testing-an-identity).
- [Runs](#runs), [Tokens on Workers](#tokens-on-workers),
  [Secrets](#secrets), [S3 Actions](#s3-actions),
  [Files and Variables](#files-and-variables), and
  [Step Attempts](#step-attempts).
- [Setup Documents](#setup-documents), by `dagu identity setup`, the
  [Setup API](#setup-api), and the web UI. No template is published yet, so
  there is no quick-create link.

## Scope

This spec defines:

- how a DAG names an identity, and which of its steps get it
- how `s3.*` steps use an `aws` identity
- the server's signing keys, their storage, and their rotation
- the claims of an identity token, and its subject
- the issuer, and what a server needs to have it
- how Dagu Cloud, where verifiers read the public keys, gets them
- the commands and the API by which an admin sees and changes these
- the connections that hold the target of an identity, and what may use them
- the test of an identity, and how it trades a token with each provider
- which identity a secret is read with
- the files and the variables through which a step's process uses its identity
- the documents that make a cloud or Vault trust the tokens of a server

This spec does not define:

- how a cloud provider, or any other verifier, trades a token for its own
  credentials
- how another system's token is accepted by Dagu

## Goal

A step reaches a cloud with a token that lasts minutes, and the server keeps
no long-lived cloud key. A trust policy can allow one server, one namespace,
or one DAG, and it keeps working until an admin changes the server's keys. The
cloud's own CLIs and SDKs work in the step without code for Dagu.

## Related Specs

- [RFC 043: Workload Identity](../rfcs/043-workload-identity.md) gives the
  design and its reasons.
- [Spec 056](056-s3.md) defines the S3 actions.
- [Spec 069](069-secrets-providers.md) defines secrets and their providers.
- [Spec 102](102-namespaces.md) defines namespaces and the library.
- [Spec 107](107-connections.md) defines connections, their names, their
  owners, and who may manage them.

## Terms

The data directory is `paths.data_dir`.

The server ID is the UUID in `license/server_id` of the data directory. A
server has one with or without a license.

A verifier is a system that checks a token: a cloud's token service, Vault,
or another relying party.

## Behavior

### Naming an Identity

```yaml
identity:                         # every step whose process Dagu starts
  aws: arn:aws:iam::111122223333:role/dagu-etl
steps:
  - id: extract
    run: aws s3 cp s3://example-raw/today.csv .
  - id: load
    identity:                     # replaces the DAG's identity for this step
      gcp:
        pool_provider: projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka
        project: example-plant
    run: bq load plant.readings today.csv
  - id: notify
    identity: false               # opts out
    run: ./notify.sh
```

#### Values

`identity` on a DAG or a step takes one of:

- a map from provider to target
- the name of an identity connection
- a list of either
- `false`, on a step only

It names at least one identity, and at most one per provider. A DAG that
names a connection twice, or a provider twice inline, is invalid. The
provider of a connection is not known when a DAG loads.

| Provider | Required settings | Optional settings | Short form | Default `audience` |
| --- | --- | --- | --- | --- |
| `aws` | `role_arn` | `region` | `role_arn` | `sts.amazonaws.com` |
| `gcp` | `pool_provider` | `service_account`, `project` | `pool_provider` | `https://iam.googleapis.com/` and `pool_provider` |
| `azure` | `tenant_id`, `client_id` | `authority_host` | None | `api://AzureADTokenExchange` |
| `vault` | `address`, `role`, `audience` | `mount` (default `jwt`), `vault_namespace`, `ca_cert` | None | None |
| `oidc` | `audience` | None | `audience` | None |

- A target written as text sets the setting of the short form.
- Every target also takes `scope`: `dag`, `namespace`, or `server`. It
  defaults to `dag`, and to `namespace` for `azure`.
- Every setting is a string, and it and every connection name is literal. A
  value reference is an error.
- The key spells in snake case what the REST API, and so
  [Files and Variables](#files-and-variables), spell in camel case:
  `authority_host` is `authorityHost`, `vault_namespace` is `vaultNamespace`,
  `ca_cert` is `caCert`, and `service_account` is `serviceAccount`.
- `pool_provider` holds the number of the project, not its ID.
- `authority_host` and `address` are HTTPS URLs without a user name, a query,
  or a fragment. HTTP is refused, also to a loopback address.

#### Which steps get it

A step gets the identities that its own `identity` names. A step without
the key gets those of the DAG, if the table says that it inherits them.
`identity: false` gives it none, and is valid on every step but a
`human.task` and the steps of a `foreach` body. Handlers follow the same
rules.

| Step | Takes `identity` | Inherits |
| --- | --- | --- |
| `run`, also in a container that Dagu starts | Yes | Yes |
| `container.run` and `docker.run` with an image | Yes | Yes |
| `s3.*` | Yes | Yes |
| `harness.run`, `agent.run` | Yes | No |
| Every other step | No | No |

These are among the other steps:

- `ssh.run`, `sftp.*`, `kubernetes.run`, and a `run` step of a DAG with `ssh`
- a step with `nodes`, and a `run` step of a DAG with `node: required`
- a step in a container that is there before the run: `container.exec`,
  `container_name` without an image
- `harness.run` whose every provider is a remote ACP agent
- a `foreach` step and the steps of its body, a sub-DAG call, and
  `human.task`

`defaults` does not take `identity`.

A `foreach` body gets no identity, and must not run as another principal
unnoticed. So when a DAG has an `identity` and a body has a step that would
inherit it anywhere else, the DAG is invalid unless the `foreach` step has
`identity: false`. To give the work an identity, move it to a DAG that has the
key, which may be in the same file and then has the same
[subject](#subject), and call that DAG from the body:

```yaml
name: load-plants
steps:
  - id: each
    foreach:
      items: [osaka, kobe]
      steps:
        - action: dag.run
          with: {dag: load-plant, params: "PLANT=${foreach.item}"}
---
name: load-plant
params: {PLANT: ""}
identity:
  aws: arn:aws:iam::111122223333:role/dagu-etl
steps:
  - id: load
    run: ./load.sh "${params.PLANT}"
```

#### Base config

An `identity` replaces the whole `identity` of the layer before it, and never
merges with it. The layers are the base config of the server, that of the
namespace or workspace, and the DAG.

A step that a later layer changes keeps its `identity`, `false` included, as
long as it keeps its command. A layer that writes another command for the
step names an `identity` with it, or the step gets the DAG's, if it inherits
one:

| Before | A later layer sets | The step |
| --- | --- | --- |
| `identity: false`, `run: ./notify.sh` | `timeout_sec: 5` | gets none |
| `identity: backup`, `run: ./notify.sh` | `timeout_sec: 5` | gets `backup` |
| `identity: backup`, `run: ./notify.sh` | `run: ./report.sh` | gets the DAG's |
| `identity: backup`, `run: ./notify.sh` | `identity: warehouse` | gets `warehouse` |

This holds for every step that a later layer can change:

| Layers | Steps |
| --- | --- |
| Two base configs | A handler, a step of a `steps` map, and the `template` of an entry of `actions` or `step_types` |
| The base config and the DAG | A handler |

A list of steps, and so a `foreach` body, is replaced whole.

A step's command is its `run` or `action`, or a legacy key in place of them
such as `command` or `type`, which an entry of `step_types` holds beside its
`template`. Between two base configs it is also `command`, `args`, `prompt`,
and `prompt_files` under `with` or `config`.

A name is not followed: a step that keeps `action: deploy` keeps its
`identity` when a later layer changes what `deploy` runs.

#### Workers

A DAG that [uses](#runs) an identity, inline or by connection, has the
connection consumer `identity`. It is dispatched only to a worker that reports
that consumer, as [Spec 107](107-connections.md#workers) states.

#### Errors

`dagu validate` rejects these cases. The error names the field:

- a value that is none of the forms above, or names no identity
- an unknown provider or setting, a missing setting, and a setting that is
  malformed, not a string, or not literal
- a name that no connection can have
- a provider or a connection that occurs two times
- `identity: false` on a DAG
- `identity` in `defaults`, with the advice to set it on the DAG
- an identity on a step that does not take it. The error names the step and
  the reason.
- a `foreach` body whose steps lose the DAG's identity. The error names them,
  and says what to write instead.

### S3 Actions

An `s3.*` step with an `aws` identity, its own or the DAG's, works with the
credentials of the identity's role, and no others.

- Dagu trades the identity's token for them at AWS STS, under the session name
  of the step. It trades again, with the token of that time, before they
  expire.
- The token and the role are those that Dagu gave the step, whatever the `env`
  of the DAG or the step sets. A step that got none fails before any request.
- The AWS credentials of the Dagu process do not apply: its variables, its
  files in `~/.aws`, and a role of its own.
- The bucket's region is the `region` of the step, or else of the `s3` block,
  or else `AWS_REGION` of the step's environment, which the identity's
  `region` [sets](#files-and-variables), or else `us-east-1`. An `AWS_REGION`
  of the Dagu process does not count.
- The token goes to STS in the region of that `AWS_REGION`, or else in the
  bucket's. `AWS_ENDPOINT_URL_STS`, or else `AWS_ENDPOINT_URL`, in the step's
  environment names another endpoint, as it does for
  [a step's process](#aws).

An `s3.*` step cannot have both an `aws` identity and one of `access_key_id`,
`secret_access_key`, `session_token`, and `profile`:

- The setting counts whether the step's `with` or the `s3` block of the DAG
  has it, and whichever layer, base config or DAG, sets it or the identity.
- `dagu validate` rejects a step with an inline identity. For an identity
  connection, whose provider only its record tells, the run fails before its
  first step. The error names the step and the settings.
- An empty string in `with` drops the setting of the `s3` block for that step.
- A step without the identity, such as one with `identity: false`, keeps the
  settings.

### Signing Key

- A server signs with 2048-bit RSA keys and RS256 only.
- The first token creates the key set, with one key.
- Each key has an ID, its JWK thumbprint (RFC 7638), which is the `kid` in
  the header of the tokens it signs. Each key has one state:

| State | Published | Signs |
| --- | --- | --- |
| `next` | Yes | No |
| `current` | Yes | Yes |
| `retired` | For 20 minutes after it retired | No |
| `withdrawn` | No | No. It only [proves an upload](#proof-of-an-upload) |

- The key set is in `identity/keys.json` of the data directory. The
  directory has mode `0700`, and its files have mode `0600`. On Windows, only
  the user that runs Dagu has access.
- A private key is stored encrypted, with the key that encrypts connection
  secrets. It never leaves the data directory.
- Processes that share the data directory share one key set. When several
  create it at once, all use the first one stored.
- When the key set exists and cannot be read or decrypted, every mint fails.
  Dagu never replaces it: a new key would break every verifier that holds
  the old one.

### Tokens

A token is a JWT. Each of these claims is always present:

| Claim | Value |
| --- | --- |
| `iss` | The [issuer](#issuer) |
| `sub` | The [subject](#subject) |
| `aud` | The identity's audience, one string |
| `iat` | When the token was minted |
| `nbf` | 60 seconds before `iat` |
| `exp` | 15 minutes after `iat` |
| `jti` | A new UUID v7 |
| `server_id` | The server ID |
| `namespace` | The run's namespace, as in the subject |
| `dag` | The DAG, as `<source>:<path>`, the end of the [subject](#subject) of scope `dag` |
| `run_id`, `attempt_id` | The run and its attempt |
| `root_dag`, `root_run_id` | The root run's DAG, in the form of `dag`, and its ID. They are those of the run itself unless it is a child run |
| `step`, `step_retry` | The step's name and retry count. They are `""` and `0` for a secret |
| `identity` | The connection's name, or the provider of an inline identity |

- The claims come from the records of the run, never from a value that a
  step or a worker sends.
- `dag` and `root_dag` hold the source, so a policy that pins one does not
  match an inline DAG of the same name.
- Minting makes no network call.

#### Subject

The subject follows the identity's scope. Each form is a prefix of the next:

| Scope | `sub` |
| --- | --- |
| `server` | `server:<server-id>` |
| `namespace` | `server:<server-id>:namespace:<namespace>` |
| `dag` | `server:<server-id>:namespace:<namespace>:<source>:<path>` |

- `<namespace>` is the run's namespace. While namespaces are off, it is the
  workspace of the DAG's file, or `default` for a file without one.
- `<source>` and `<path>` say where the DAG's code comes from:

| `<source>` | `<path>` | When |
| --- | --- | --- |
| `dag` | The file's path in the namespace's DAG directory | The file is in that directory |
| `library` | The file's path in the library | The file is in the library |
| `inline` | The DAG's name | An inline spec, a draft, a file outside both directories, or a file whose name does not end in `.yaml` or `.yml` |
| `test` | The identity's name | A test of an identity, which runs no DAG |

- A file's path has `/` between its parts and no `.yaml` extension:
  `etl/daily`. When one directory holds the other, the inner one decides.
- Two files of one directory never share a path, since both can run. So
  `etl/daily.yml` keeps its extension, and so does a file whose path without
  `.yaml` would still end in `.yaml` or `.yml`.
- A DAG defined inside another DAG's file takes that file's path.
- A namespace holds only letters, digits, `-`, and `_`. A DAG path holds only
  those, `.`, and `/`. A DAG or a namespace with another character gets no
  token, whatever the scope. So no part of a subject holds `:` or a wildcard
  of a trust policy.
- Google Cloud accepts a subject of at most 127 bytes.

#### Runs

The server mints the tokens of a run. A step gets a token only of an identity
that [is its own](#which-steps-get-it), and a secret only of one that a
[secret uses](#secrets).

The DAG's file, name, and labels are those that the run recorded when it was
admitted:

- A retry keeps the subject after the file moved or changed its name. It runs
  the recorded text, but a file that the text reads by a relative path, such as
  a script or one of `prompt_files`, is read as it is now. A run that starts
  later gets the new path.
- `working_dir` and the DAG's name change no path. A spec in a request, an
  edited retry, and a draft are `inline`, whatever file has their name.
- A child run takes the file of its own DAG. `root_dag` names the file of the
  DAG that the root run recorded.
- A backfilled run takes the file that the backfill's definition was read from.
  A backfill that an earlier version recorded names no file, so its runs are
  `inline`.
- While namespaces are off, the workspace of a file is that of the first DAG
  in it, and every DAG in the file has it. An action's DAG has the workspace
  of the DAG that runs it. A run whose `workspace` label names another one,
  whether its own DAG or its start gave the label, gets no token.

A run with an identity fails before it reads a secret or starts a step, and
its error names the connection, the setting, or the limit, when:

- a name is not an identity connection of the run's namespace, or connections
  are off
- the DAG or a step has two identities of one provider. Validation finds
  those that do not depend on a connection's record
- the server is not [connected to Dagu Cloud](#connection), or has no
  [issuer](#issuer) for another reason
- the server has a key set that cannot be read
- the DAG or its namespace gets no token for a character in it
- the subject for a `gcp` identity is over 127 bytes

A DAG uses an identity that a step, a handler, or a secret of it gets,
inherited ones included, and a run whose DAG uses none of those that it names
starts as any other. A [secret](#secrets) that can have an identity and names
none counts as a user of each connection of the DAG, since only the record of
a connection tells its provider.

This check mints no token. After it, the run
[sends the keys to Dagu Cloud](#dagu-cloud).

A [workflow test](101-workflow-tests.md) mints no token: it would act as the
DAG.

##### Files Behind Links

The subject holds the path at which the directory lists the DAG, whatever the
links on it lead to. In a mounted Kubernetes ConfigMap, `etl.yaml` is `dag:etl`.

- It is the same for a run that the command line, the API, a schedule, a parent
  DAG, or a backfill starts, on the server's host or on a worker. The exception
  is a child run that is sent to a worker, and whose DAG a parent in a
  subdirectory names by a path from there, such as `./load`: the coordinator
  does not find that file, so the run is `inline`, or
  [refused](#dispatches-of-workers) when its parent runs on a worker too. Name
  the DAG without a path there.
- It stays when a link is pointed elsewhere, as an update of a ConfigMap or
  git-sync does, also for a retry and for a run that was still queued.
- Only the text that a run recorded keeps it. A run that is rescheduled with the
  current DAG file runs the file that the link leads to now. When the link is
  gone, or leads out of the directory and such links are not followed, as with
  `dag_discovery.symlinks` off, it runs the recorded file instead, and that
  file's own path names the DAG.
- A link in the directory to a file outside of it names its DAG as a file
  there does. Two links to one file are two DAGs.
- The DAG directory and the library may themselves be links.
- A file that `dagu start` or `dagu enqueue` is given by another path has that
  path. The file that a link in the directory leads to, given by its own path,
  is another DAG than the link, or `inline` when it is outside the directory.

#### Tokens on Workers

A worker holds no key and signs nothing. It asks its coordinator for each
token, with the request `MintIdentityToken`. The coordinator signs the token
with the keys, the server ID, and the license of its data directory, and
answers it with its lifetime in seconds and the identity's settings. It calls
no cloud.

A request says which run, step, retry, and identity it is for. Nothing in it
becomes a claim: the coordinator refuses it, with `PermissionDenied`, unless
its records show that:

- the attempt was dispatched to the worker, which the claim token of the
  attempt proves, or the [worker certificate](108-peer-transport.md#runs-of-a-certificate)
  that accepted it
- the run is that of the attempt, or a child run in the attempt's process: each
  [call](#calls-on-workers) that leads to it is one of the DAG before it, and the
  worker reported the child run
- the run has no final status
- for a step, the step gets the identity, it has not ended, and the request
  has its retry count
- for a secret, a secret of the DAG [uses](#runs) the identity

The check of a [run](#runs) before its first secret and step holds on a worker
too. A worker whose run uses an identity asks for it once, with the request
`AdmitIdentities`. The coordinator checks every identity that the DAG uses by
its own records, with the same errors as on the server, and then
[sends the keys to Dagu Cloud](#dagu-cloud). The request needs no report of the
run, and its answer holds nothing.

- With the switch off on the coordinator, it refuses both requests.
- **Upgrade every worker, and turn the switch on there, before any DAG names an
  identity.** A run whose DAG, or a DAG in the same file, has the key
  `identity` goes only to a worker that reports the consumer `identity`, also
  when [nothing uses](#runs) the identity or the key is an opt-out, since any
  other worker cannot read the key. A child DAG of another file does not count,
  so a worker without the feature or with the switch off can be given the parent
  and run such a child in its own process. The child then fails when the DAG or
  a step has the key, but a Vault secret that names an identity is read with the
  `VAULT_TOKEN` of the worker.
- A coordinator that does not know the request fails the run, and the error
  says to upgrade the coordinator.
- When the coordinator cannot be reached, the step or the secret fails.
- No log of the coordinator or of the worker holds a token.

##### Calls on Workers

The file of a child DAG decides its `sub`, and two files can hold DAGs of one
name. So a worker tells the calls that lead to a child run, from the run that it
was given down: for each call, the name that the step gives and the SHA-256 of
the definition that the worker loaded. The coordinator starts at its own record
of the run that the worker was given, and finds each DAG itself:

- A step of the DAG reached so far must spell out the name. A DAG that only
  stands in the same file, or that a step only enqueues, is not called. A step
  with `nodes` calls its own DAG.
- The name finds a DAG as the step does: one in the file of the DAG reached so
  far, or else a DAG file. A DAG of the same name and text in another file does
  not count, not even in that of a run further up.
- The definition must be the one that the coordinator holds at the time of the
  request. It records none of a child run in the process of its caller, so when
  that child's file is edited, the run gets no more tokens. Start the root run
  again.
- A run below a DAG that no step calls by a spelled-out name, such as one that
  an expression names, an action's, or a tool's of an agent step, gets no
  token. Neither does that DAG.
- At most 100 calls can lead to a run.

##### Dispatches of Workers

A dispatch names the DAG's file and its definition, and a worker can dispatch
too: a child run of its run goes through its coordinator. So for a DAG that
uses an identity, the coordinator records what its own records show:

- The run gets the file and the workspace of the DAG that the coordinator
  recorded for the run before, with the same definition, or that its
  [calls](#calls-on-workers) find. When its caller runs on a worker and the
  calls find none, the dispatch is refused.
- A run of a [backfill](086-backfill.md) keeps the file of the text that the
  backfill pinned, and so do its retries and the runs of the DAGs in that text.
- A caller on the server's host may compute the name. When that name does not
  find the definition, the child run is `inline` and has the workspace of its
  caller, as for an action's DAG. A `workspace` label in the dispatch or in its
  base config gives it no other.
- Without such a record, a root run gets the file that the dispatch names, if
  it holds the definition, and the workspace of the definition. A file that
  was edited since the dispatch gives the run no token while namespaces are
  off. A spec without a file is `inline` in its own workspace.
- `root_dag` of a root run whose DAG uses no identity is `inline` once the
  DAG's file no longer holds the definition that the run recorded.

##### Trust in Workers

What a worker can reach depends on how it joined:

- **With the peer token, every worker is trusted with every identity that its
  coordinator can mint.** All of them hold the same credential, which is also
  that of the server and the scheduler. A worker that is taken over can start
  any DAG and be given the run. It can also start an inline spec in any
  namespace, or with any `workspace` label, and get tokens for it. A
  coordinator that accepts calls without the token trusts everyone who reaches
  its port in the same way. `coordinator.require_token` limits who may call
  it.
- **With a [worker certificate](108-peer-transport.md#worker-certificate), a
  worker gets tokens only for the runs that it holds**, and for the child runs
  that those call. It starts a run of a DAG that uses an identity only as
  a child run, and only when the [calls](#calls-on-workers) that lead to it
  begin at a run that it holds, with the base config that the coordinator
  holds, and under the name that its step or its file gives. Any other start of
  such a DAG is refused before it runs, and the error gives the reason. When an
  expression gives the name, it says to write the name in the step, or to run
  the parent on the server's host. A worker can still start any DAG that uses
  no identity, but unless calls lead to that DAG in the same way, no child run
  of it gets a token.
- **A certificate does not limit which waiting runs a worker can claim.** It
  binds neither the worker's ID nor its labels, so a worker that is taken over
  can claim a run that `worker_selector` meant for others, and get its tokens.
- A coordinator that lost the record of a run that a certificate holds gives it
  no more tokens, and so does one whose switch was off when the run started.
  Start the run again.
- In a run that it was given, a worker decides what the steps do. It also says
  which step runs, at which retry, which child runs start, and with which
  parameters. So `step`, `step_retry`, and the `run_id` of a child run are
  what the worker reported.

### Issuer

Every trust policy names the server's issuer. It is always at Dagu Cloud, which
publishes the server's public keys there:

`<license.cloud_url>/oidc/servers/<server-id>`

- The issuer is an HTTPS URL without user, query, and fragment, since clouds
  refuse another scheme and every token shows its issuer. While
  `license.cloud_url` gives another URL, every mint fails, and the error names
  the setting.
- The server ID in it is in lowercase with hyphens, as Dagu creates it. For
  another spelling, every mint fails.
- It stays the same until the server ID or `license.cloud_url` changes.
  Neither another license nor `public_url` changes it.

#### Connection

A server signs tokens only while it is connected to Dagu Cloud: no verifier
would find its keys otherwise.

- A server is connected when its license is an activation that checks in there.
  Every plan counts, the free one too, and so does a license that expired.
- A server without a license is not connected, and neither is one with an
  offline license, from `license.jwt`, `DAGU_LICENSE`, or `DAGU_LICENSE_FILE`.
- While the server is not connected, every mint fails, and so do the admission
  of a [run](#runs) with an identity, a [test](#testing-an-identity), and a
  [setup](#setup-documents). The error says that the server is not connected to
  Dagu Cloud, how to connect it, that a free license is enough, and that an
  offline license does not connect it.
- They fail too, with the reason, when it cannot be told: the activation cannot
  be read or verified, the configured license key is not activated yet, or the
  activation is for another server ID.
- The check reads the data directory alone and makes no network call, so a
  server that cannot reach Dagu Cloud for a while goes on signing.

#### Dagu Cloud

The server sends Dagu Cloud the keys that are [published](#signing-key) at the
time, as a JSON Web Key Set (RFC 7517). Each key has `kty`, `use: "sig"`,
`alg: "RS256"`, `kid`, `n`, and `e`. Dagu Cloud serves the keys below the
issuer, with the discovery document `<issuer>/.well-known/openid-configuration`.

- The server sends the published keys:
  - once when it starts, also when Dagu Cloud accepted the same keys before: a
    restored data directory may hold older keys than Dagu Cloud has
  - after a [rotation](#key-rotation) through the server
  - when a `retired` key leaves the published keys, or at the next start when
    the server did not run then
  - when its license is activated, or renewed after it expired
  - when [`GET /identity`](#identity-api) finds keys that were not sent yet
- None of these creates the first key, or sends anything before there is one.
- A run with an identity sends the published keys before its first step, when
  Dagu Cloud lacks them. It creates the first key when there is none. It tries
  once: after five seconds, or a failure, the run goes on and logs a warning,
  and the next run tries again. For a run on a worker, the coordinator sends the
  keys and logs the warning.
- A [test of an identity](#testing-an-identity) does the same before it mints.
  When the server runs the test, it then repeats a failed request, as below.
  `dagu identity test` runs in its own process and tries once. The next test
  tries again, and the server sends the keys at the next of the times above.
- A [setup](#setup-documents) does the same before it returns the documents,
  except for Google Cloud and Vault, whose setup holds the keys.
- The request holds the license ID, the server ID, and the public keys, and is
  authenticated by the license's credentials. It never holds a private key.
- The server repeats a failed request of its own, with waits that grow to five
  minutes, until Dagu Cloud accepts it. Minting never waits for it.
- A refusal for the license, the server ID, or the keys is not repeated, nor
  is a request while the server is not connected. The server logs an error,
  and sends the keys again when it starts, and when they or the license
  change. No run sends refused keys again.
- Dagu Cloud keeps an issuer for the workspace that published keys under it
  first. It refuses the keys of a server that is connected to another one.
- Dagu Cloud answers what it serves. When its issuer or keys differ from the
  server's, the server treats that as a refusal, and writes the audit entry
  `identity_keys_mismatch` of category `system`.

##### Proof of an Upload

All servers of a workspace can be activated with the same license key, so the
credentials of an upload do not tell which server sent it. Dagu Cloud therefore
replaces the keys of a server ID only with a proof that one of the keys that it
has for the ID signed.

- The first upload for a server ID needs no proof, and neither does one of the
  keys that Dagu Cloud has already.
- The server first sends the keys without a proof. When Dagu Cloud needs one, it
  answers 409 with the code `key_proof_required` and, in `key_ids`, the IDs of
  the keys that can sign it. The server signs the proof with one of those, which
  may be in any [state](#signing-key), and sends the keys again with it. So a
  rotation needs nobody, whatever became of the uploads before it.
- The proof is a JWT in the field `proof`, signed with RS256:

| Part | Value |
| --- | --- |
| Header `typ` | `dagu-identity-keys+jwt` |
| Header `kid` | The ID of the key that signed it |
| `iss`, `sub` | The server ID |
| `aud` | The [issuer](#issuer), followed by `/keys` |
| `iat`, `exp` | When it was signed, and five minutes later |
| `keys` | The IDs of the uploaded keys, in the order of the upload |

- The proof is for one set of keys of one server, since the ID of a key is its
  thumbprint. No token of a step is a proof, and no cloud takes a proof for a
  token. It is not logged.
- **A server that has none of the keys** of Dagu Cloud lost them, such as with
  a new data directory and the same server ID. Its keys are not published, so
  clouds that fetch them refuse its tokens. The error names the server's
  `current` key and the page of Dagu Cloud where an owner of the workspace
  allows that key once. It also says how to replace that key first, since one
  from an old backup may have leaked. This is a failure and not a refusal, so
  the server repeats the request, and each run with an identity tries again.
- **A clock that is wrong** by more than five minutes spoils the proof. Dagu
  Cloud answers 409 with the code `clock_skew`. This too is a failure and not a
  refusal, so the keys are sent once the clock is right.
- A restored data directory shares a key with Dagu Cloud unless every key was
  replaced since the backup. So after a rotation, the server's start publishes
  the restored keys. After a leak, it does not bring the leaked key back: the
  server has then lost its keys.
- A server whose data directory is not kept, but whose server ID is, loses its
  keys with every new directory.

### Key Rotation

Rotation is never automatic. A verifier that holds uploaded keys learns of a
key only when the admin uploads it.

- **Add.** A new key joins the set as `next` and is published at once. A set
  that has a `next` key refuses another.
- **Activate.** The `next` key becomes `current`, and the old `current` key
  becomes `retired`. It is refused when the set has no `next` key, and until
  Dagu Cloud has had that key for one hour, since a verifier that caches the
  keys may not know it yet. It is also refused when the keys that Dagu Cloud
  last accepted lack the `next` key, or when that cannot be told: verifiers
  would refuse every token that the key signs. The refusal says why Dagu Cloud
  lacks the key. The `current` key goes on signing.
- **Replace at once,** for a key that leaked. A new key becomes `current`,
  and every other key becomes `withdrawn`, since whoever read one key could
  read them all. None of them is published again. A verifier trusts the old
  keys, also the leaked one, as long as it has a copy of them:
  - Dagu Cloud serves the old keys until it accepted the new one.
  - Google Cloud and Vault trust them until the admin sends the new key. The
    script for an [existing provider](#existing-providers) puts it in place of
    the old keys.
  - AWS, Azure, and the services of `oidc` identities trust them until their
    copy of Dagu Cloud's keys expires. AWS and Azure document no time for this.
- A `retired` key leaves the published keys 20 minutes after it retired: the
  15 minutes of the longest token, and five minutes for clocks that differ. It
  becomes `withdrawn` when the keys are next rotated.
- At most three keys are published. A fourth withdraws the key that retired
  first, which happens only when keys are rotated several times within 20
  minutes.
- The private key of a key that is not published any more is deleted once Dagu
  Cloud accepted keys without it. Until then it may be needed for a
  [proof](#proof-of-an-upload).
- A rotation counts for the next token of every process that shares the data
  directory.

### CLI

| Command | Effect |
| --- | --- |
| `dagu identity show` | Shows the state that [`GET /identity`](#identity-api) returns |
| `dagu identity setup <provider> <settings>`, or `--connection <name>` | [Prints](#setup-command) what makes a target trust the server's tokens |
| `dagu identity test <provider> <settings>` | [Tests](#testing-an-identity) a target that the flags describe |
| `dagu identity rotate <add\|activate\|replace>` | Makes one step of a [rotation](#key-rotation) of the keys |

- No command prints a token or a private key.
- `show` and `rotate` call the server of the CLI context, which must run.
  `setup` and `test` work on the data directory, without a server.

`rotate`:

- with `add`, adds a `next` key, and with `activate`, activates it
- with `replace`, replaces every key at once. It first says until when each
  provider trusts the old keys, and that a running step can fail until its token
  is replaced, and asks to confirm
- with `add` and `replace`, then says how the keys reach the providers, in this
  order: whether Dagu Cloud has them, and where to see why not; the command that
  prints the script for Google Cloud and Vault, and what the script needs; and
  that the others fetch them. It advises no pipe into a shell, since the script
  is to be read, and run as an admin of the provider

A command that asks to confirm changes nothing without a terminal, unless
`--yes` is set.

### Identity API

Both endpoints need the admin role, and return the same state:

| Endpoint | Effect |
| --- | --- |
| `GET /identity` | Changes no key |
| `POST /identity/rotate` | Makes one step of a [rotation](#key-rotation) of the keys: `step` is `add`, `activate`, or `replace`, as in `dagu identity rotate`. It is recorded in the audit log |

| Field | Value |
| --- | --- |
| `serverId` | The server ID |
| `issuer` | The [issuer](#issuer), also while the server is not connected to Dagu Cloud. Absent when the server ID or `license.cloud_url` gives none |
| `keys` | The published keys, each with `kid`, `state`, and `createdAt`. A `next` key has `activatableAt`, except while Dagu Cloud lacks the key, and a `retired` one has `retiredAt` |
| `cloudUpload` | How the published keys stand at [Dagu Cloud](#dagu-cloud): `acknowledgedAt`, when it accepted them, or `error`, why the last upload failed. With neither, the upload is under way. Absent before the first key, and while the server signs no token |
| `error` | Why the server signs no token now, such as that it is not [connected](#connection) |
| `trustBoundary` | The trust boundary, as a sentence |

- A rotation that the key set does not allow answers 409, as does one before
  the first key exists. A missing or unknown `step` answers 400.
- The trust boundary: while steps run on the server's host, DAG authors can
  mint a token with any `sub`. A condition on one DAG or one namespace binds
  them only when every run goes to workers. It is always present, since a DAG
  can choose the server's host for its steps.

### Identity Connections

An identity connection is a connection of Spec 107 that names a target: who
accepts this server's tokens, and with which settings. It holds no secret.

- Its `provider` is `aws`, `gcp`, `azure`, `vault`, or `oidc`, and its `grant`
  is `workload_identity`.
- Its settings are in `identity`. The REST API names them as this table does:

| Provider | Required | Optional | Default `scope` | Default `audience` |
| --- | --- | --- | --- | --- |
| `aws` | `roleArn` | `region` | `dag` | `sts.amazonaws.com` |
| `gcp` | `poolProvider` | `serviceAccount`, `project` | `dag` | `https://iam.googleapis.com/` and `poolProvider` |
| `azure` | `tenantId`, `clientId` | `authorityHost` | `namespace` | `api://AzureADTokenExchange` |
| `vault` | `address`, `role` | `mount` (default `jwt`), `vaultNamespace`, `caCert` | `dag` | None: `audience` is required |
| `oidc` | None | None | `dag` | None: `audience` is required |

- Every provider takes `scope`, which is `dag`, `namespace`, or `server`, and
  `audience`.
- A setting other than `scope` that is an empty string counts as absent.
- Values are literal. A value that holds a reference, such as `${ROLE}`, is
  refused, as are a missing required setting, a malformed one, and one of
  another provider.
- `address` and `authorityHost` are HTTPS URLs without a user name, a query,
  or a fragment. Tokens are sent to them, so plain HTTP is refused, also for a
  loopback address.
- `mount` and `tenantId` become part of a URL's path, so neither has a segment
  of dots alone, such as `..`.
- The connection has no app, services, scopes, bound hosts, or resource, and
  `allow_token_export` is refused. No OAuth app has one of these providers.
- It has no token state. Its status is `connected` from the start, and there
  is nothing to sign in to or to reconnect.

#### Use

- Only the key `identity`, and `options.identity` of a [secret](#secrets), may
  name an identity connection, and neither may name another connection. A DAG
  that breaks either rule fails admission with an error that names the
  connection.
- `with.connection`, mail, the `connection` secret provider, `mcp_servers`, and
  model steps refuse an identity connection.
- No request for the token of a connection returns one for it. A worker asks
  for the tokens of a run as [Tokens on Workers](#tokens-on-workers) states.
- A run on a worker may use one whatever host its settings name: the host that
  runs the step reaches the target.

#### REST API

- `POST /connections` takes `provider` and `identity`, and calls no provider.
  `grant` may be left out.
- A refused setting answers 400 with an error that names it as the request
  does, such as `identity.roleArn`.
- `PATCH /connections/{name}` takes `identity` alone and replaces the settings
  as a whole. A setting that the request leaves out is removed.
- Responses and audit entries show the settings as they were given. A setting
  that is absent has its default.
- `GET /connection-providers` lists, in `identityFields`, the settings of each
  provider, which of them are required, and their defaults. A default that
  depends on another setting holds that setting's name in angle brackets.
- A response also has `issuer`, the `iss` of the connection's tokens, and
  `subjectPrefix`, their `sub` with the scope `namespace`. `issuer` is as in the
  [Identity API](#identity-api), and both are absent while the switch is off.
- The roles are those of Spec 107. Creating or changing an identity connection
  needs manager or above.

#### Connection Commands

- `dagu connection add <provider> [<name>]` creates one, with each setting as
  a flag. The flag is the setting's name in lower case, with a hyphen between
  its words, such as `--role-arn`. The `project` of `gcp` is `--gcp-project`,
  since `--project` is the old name of `--namespace`.
- It asks for a missing name or required setting on a terminal, and fails
  without one. An error names a setting by its flag.
- `show` and `list` print the settings, and `providers` the settings that each
  provider takes.
- `reconnect` and `rotate` refuse an identity connection and name
  `dagu connection test`. `remove` says that the trust at the provider stays.
- With the switch off, `dagu connection add <provider>` answers as a command
  that does not exist.

### Testing an Identity

A test mints a token, trades it once with the provider, and says what the
provider answered. No DAG has to run.

| Test | Target | Where it runs |
| --- | --- | --- |
| `dagu identity test <provider>` | The settings that the flags give, named as those of [`dagu connection add`](#connection-commands) | The host of the command, on the data directory |
| `dagu connection test <name>` and `POST /connections/{name}/test` | An identity connection | The server |

- The token is as one of a run, and lasts as long. Its `identity` is
  the connection's name, or the provider for `dagu identity test`, and its `dag`
  is `test:` and that name. It names no run and no step.
- Its namespace is that of the connection. `dagu identity test` takes
  `--namespace`, or `--workspace` while namespaces are off.
- As with a run, the first token of a server creates the key. A test fails
  while the server is not [connected](#connection), cannot tell whether it is,
  or has no issuer. The endpoint then answers 409 with the reason.

The trade depends on the provider:

| Provider | Trade | Accepted as |
| --- | --- | --- |
| `aws` | `AssumeRoleWithWebIdentity` at the STS endpoint of `region`, or, without one, of `us-east-1`, `cn-north-1`, or `us-gov-west-1` by the role's partition. Then `GetCallerIdentity` with the credentials | The ARN of the assumed role |
| `gcp` | An exchange at Google's token service. With `serviceAccount`, also an access token of that account | The service account, or the pool provider without one |
| `azure` | A client credentials request, for Microsoft Graph of that cloud, at the tenant's token endpoint under `authorityHost` | The client ID |
| `vault` | A login, as in [Vault](#vault). The Vault token is revoked at once | The role and its policies |
| `oidc` | None. Only the relying party can say whether it accepts the token | None |

The result holds:

- the token's `iss`, `sub`, and `aud`
- what the provider must hold to accept them, in the provider's own terms. For
  `aws`, it is the condition of the role's trust policy. For scope `dag`, it
  holds the `sub` of a DAG with `<path>` in place of the path, since a trust
  that holds the `sub` of the test refuses every DAG. It also names the form of
  a library DAG, and says that the setup for the DAG gives the exact `sub`
- who the provider took the token for, or the error of the trade, with the
  provider's message
- for scope `dag`, that the `sub` names the test. A trust of one DAG refuses
  the test, and a test that passes does not show that a DAG would
- when the provider refuses the token and the key that signs is less than an
  hour old, that the provider may not have the key yet and to try again later.
  No other failure gets this note
- that a Vault token could not be revoked. The test still passes

Rules:

- Neither the result nor an error holds the token or a credential that the
  provider gave. Of an answer that is not in the provider's format, such as a
  web page, they hold the status alone.
- A command fails when the trade fails.
- The endpoint answers 200 for a trade that fails. `services` has one result
  with an empty `service`, and `identity` has `issuer`, `subject`, `audience`,
  `trust`, `principal`, and `notes`.
- The token is as good as a run's, so the endpoint takes a test only from who
  could write and run a DAG with the connection: developer or above in its
  namespace, on a server whose `write_dags` and `run_dags` permissions are on
  and whose DAGs git sync does not keep read-only. It answers 403 otherwise.
- The audit log records each test of a connection that minted a token: the
  connection, its provider, the host that the token goes to, the `sub`, the
  `aud`, and the outcome.
- The test sends the token to the `address` or the `authorityHost` of the
  connection, which only a manager or above sets. No request names a target
  of its own.

### Secrets

A secret of the provider `aws`, `gcp`, `azure`, or `vault` can be read with an
identity in place of the credentials of the Dagu process.

```yaml
identity:
  aws: arn:aws:iam::111122223333:role/dagu-etl
secrets:
  - name: DB_PASSWORD             # the DAG's aws identity
    provider: aws
    key: etl/db-password
  - name: BILLING_KEY             # the identity connection billing-vault
    provider: vault
    key: kv/data/billing/key
    options:
      identity: billing-vault
  - name: PROXY_PASSWORD          # the credentials of the Dagu process
    provider: aws
    key: shared/proxy-password
    options:
      identity: none
```

- `options.identity` names an identity connection of the secret's provider, or
  is `none`. It is literal. A connection with the name `none` cannot be named.
- Without it, the secret gets the DAG's identity of its provider. When the DAG
  has none, the secret is read with the credentials of the Dagu process, as
  Spec 069 states.
- The identity of a step does not count, since secrets resolve before the
  first step.
- A registry secret, which has `ref`, takes no options and gets no identity.
- Each read gets a token of its own, which names no step.
- The token, and the credentials that the provider gives for it, stay in
  memory and are dropped after the read. Dagu writes no file and sets no
  variable for them.

With an identity, no credentials of the Dagu process are used: not those of
its variables, its files, its host, or its `secrets` configuration, such as
`secrets.vault.token`. A secret whose identity cannot be used fails, and never
falls back to them.

The first of these that is set applies. An option holds for its secret alone:

| Provider | Setting | Order |
| --- | --- | --- |
| `aws` | Region of the secret | `options.region` or the ARN, the identity's `region`, `secrets.aws.region`, the AWS settings of the Dagu process |
| `aws` | Region of the trade at STS | The identity's `region`, `secrets.aws.region`, that of the secret, the AWS settings of the Dagu process |
| `gcp` | Project | `options.project_id` or the resource name, the identity's `project`, `secrets.gcp.project_id` |
| `azure` | Vault | `options.vault_url` or the secret's URL, `secrets.azure.vault_url` |
| `vault` | Server, namespace, and CA certificate | The identity's alone |

- **AWS.** The role session name is that of a [step](#aws). The endpoint
  variables, such as `AWS_ENDPOINT_URL_STS`, and the settings in
  `AWS_CONFIG_FILE` that are not credentials keep applying. `AWS_PROFILE`
  selects the profile of those settings, so it must name one that exists.
- **Google Cloud.** Tokens go to `googleapis.com`, whatever
  `GOOGLE_CLOUD_UNIVERSE_DOMAIN` says.
- **Azure.** Tokens go to the identity's `authority_host`, or else to the
  public cloud, whatever `AZURE_AUTHORITY_HOST` says. An
  `AZURE_REGIONAL_AUTHORITY_NAME` of the Dagu process still selects the
  regional host of Microsoft Entra ID, which the Azure SDK gives no way to
  turn off.
- **Vault.** Dagu logs in as for a [step](#vault), reads the secret, and ends
  the Vault token, also when the read fails. When Vault refuses to end it, the
  run's log has a warning. A leased secret, such as a database account that
  Vault makes for the read, would end with the token, so it is refused. A
  secret with an identity takes none of `vault_address`, `vault_token`,
  `vault_ca_cert`, `vault_client_cert`, and `vault_client_key`.

Errors:

- `dagu validate` rejects `options.identity` on a secret of another provider,
  and a value that is neither `none` nor a name that a connection can have.
- An identity connection of another provider than the secret's fails the run.
- When a provider refuses the token, the run fails before its first step. The
  error holds the provider's message and what the trust must hold, with the
  token's `iss`, `sub`, and `aud`, and never the token. For a `gcp` identity
  without `service_account`, a refused read gives this error too, since Google
  accepts every subject that the pool provider accepts.

### Files and Variables

A step's process gets files and variables for each of its identities. The
files are in a directory of the step attempt, with mode `0600`. The token
file holds the identity's token alone.

Dagu also removes variables that the process would inherit, when a tool would
use them instead of the identity's credentials, or would send those
credentials to a server that the identity does not name. [AWS](#aws) has
two exceptions, `AWS_CONFIG_FILE` and the endpoint variables.

| Provider | Variables set | Variables removed |
| --- | --- | --- |
| `aws` | `AWS_WEB_IDENTITY_TOKEN_FILE`, `AWS_ROLE_ARN`, `AWS_ROLE_SESSION_NAME`, `AWS_SHARED_CREDENTIALS_FILE`; `AWS_REGION` and `AWS_DEFAULT_REGION` with `region` | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, `AWS_PROFILE`, and the older names `AWS_ACCESS_KEY`, `AWS_SECRET_KEY`, `AWS_DEFAULT_PROFILE`; `AWS_BEARER_TOKEN_BEDROCK` |
| `gcp` | `GOOGLE_APPLICATION_CREDENTIALS`, `CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE`; `CLOUDSDK_AUTH_ACCESS_TOKEN_FILE` and `CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT`, both empty; `GOOGLE_CLOUD_PROJECT` and `CLOUDSDK_CORE_PROJECT` with `project` | `CLOUDSDK_AUTH_ACCESS_TOKEN` |
| `azure` | `AZURE_FEDERATED_TOKEN_FILE`, `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_CONFIG_DIR`; `AZURE_AUTHORITY_HOST` with `authorityHost` | `AZURE_CLIENT_SECRET`, `AZURE_CLIENT_CERTIFICATE_PATH`, `AZURE_USERNAME`, `AZURE_PASSWORD`, `AZURE_TOKEN_CREDENTIALS`; `AZURE_AUTHORITY_HOST` without `authorityHost` |
| `vault` | `VAULT_ADDR`, `VAULT_TOKEN`; `VAULT_NAMESPACE` with `vaultNamespace`, `VAULT_CACERT` with `caCert` | `VAULT_AGENT_ADDR`, `VAULT_SKIP_VERIFY`; `VAULT_NAMESPACE` without `vaultNamespace` |
| `oidc` | `DAG_RUN_IDENTITY_TOKEN_FILE` | None |

#### AWS

- `AWS_SHARED_CREDENTIALS_FILE` names an empty file, so the keys in
  `~/.aws/credentials` do not apply.
- `AWS_CONFIG_FILE` stays as it is, since the file also holds settings such as
  the region. Some SDKs prefer the credentials or the role of its `[default]`
  profile to the identity.
- `AWS_ENDPOINT_URL_STS` and `AWS_ENDPOINT_URL` stay as they are, and the
  CLIs and SDKs send the token to the endpoint that they name. A private or
  compatible endpoint needs them, and an identity has no setting for it.
- `AWS_ROLE_SESSION_NAME` is `dagu-<dag>-<run-id>`, where `<dag>` is the DAG's
  path, as in the [subject](#subject). AWS shows it in CloudTrail on each call.
- The session name has at most 64 characters. The end of `<dag>` is cut
  first. When no room is left for `<dag>`, the name is `dagu-<run-id>`, and
  the start of the run ID is cut.
- Each `/`, and each other character that AWS refuses in a session name,
  becomes `.`.

#### Google Cloud

- Both credential variables name one external account credential file. It
  names the pool provider, Google's token service, and the token file, and
  holds no token.
- With `serviceAccount`, the file also names the service account to
  impersonate.
- An empty variable overrides the same setting in the gcloud config of the
  Dagu user. Otherwise a token file or an account to impersonate there would
  replace the identity.

#### Azure

- `AZURE_TOKEN_CREDENTIALS` selects the credentials that Azure's default
  credential tries, and can leave out the token file.
- `AZURE_CONFIG_DIR` names a directory of the attempt that the Azure CLI
  creates and can write to, also [in a container](#containers). A login ends
  with the attempt.
- The Azure CLI does not read the token file. A step logs in with
  `az login --service-principal --federated-token`.

#### Vault

- Dagu logs in at `<address>/v1/auth/<mount>/login` with the role and the
  token. The process gets the Vault token, not the identity's token.
- Only the identity's settings decide the server, the namespace, and the
  role of the login. Other Vault settings, such as a proxy or a client
  certificate, come from the environment of the Dagu process.
- The login always verifies the server's certificate, whatever
  `VAULT_SKIP_VERIFY` says. A server with a private authority needs `caCert`,
  or that authority among those that the Dagu process trusts. The
  certificate must match the host of `address`, or the name in the Dagu
  process's `VAULT_TLS_SERVER_NAME` when that is set.
- The Vault server can redirect the login and the revocation once, as a
  standby node does to the active one. Dagu then sends the token to the host
  that the server names, but never from HTTPS to plain HTTP.
- Dagu ends the Vault token with `auth/token/revoke-self`.
- An error of the login or the revocation holds Vault's message, and never a
  token.

### Step Attempts

- After a step's preconditions and before its command, Dagu gets a token for
  each identity of the step, logs in to Vault, and writes the files. A retry
  and a repetition are new attempts, with new tokens.
- The files are in a new directory below the system's temporary directory,
  with mode `0700`.
- When the attempt ends, by success, failure, timeout, or cancel, Dagu revokes
  the Vault token and deletes the directory. When Dagu itself is killed, the
  directory stays, with tokens that expire within 15 minutes.
- When a token, a file, or the Vault login fails, the step fails before its
  command. Its retry policy applies.
- A step whose action a [workflow test](101-workflow-tests.md) mocks gets no
  token.

#### Refresh

While the attempt runs, Dagu replaces each token file before its token
expires. A process never reads part of a token.

| Provider | A new token replaces one with | Interval |
| --- | --- | --- |
| `aws`, `gcp`, `oidc` | 5 minutes left | 10 minutes |
| `azure` | 11 minutes left | 4 minutes |

- Azure's client libraries use a token for ten minutes after they read it, so
  an `azure` file always holds one with at least ten minutes left.
- When Dagu cannot get a new token, the file keeps the one it has, and Dagu
  tries again every 30 seconds. A request for a token fails after 30 seconds
  without an answer, also before the command.
- Dagu does not renew the Vault token. Its lifetime is that of the role, and a
  longer step renews it itself.

#### Containers

A container that Dagu starts has the files at the same path, read-only.

- `AZURE_CONFIG_DIR` is in the memory of the container, and can be written to.
- The container of a DAG has the files of each step while that step runs, so
  steps that run in it at the same time can read each other's. It has no such
  directory when no step or handler that runs in it has an identity.
- The files belong to the user that runs Dagu. The process in the container
  reads them as root or with that user's ID.
- The variables of the table are set and removed there too, whatever the
  container or its image sets.

A step fails before its command when its container cannot get the files:

- The container runs on a remote Docker host, whose address is not a local
  socket.
- Dagu runs on Windows.
- `container_name` names a container that already runs.

#### Agents

A token is not a secret of the run, so
[Spec 103](103-step-secrets.md) does not remove it from the environment of
an `agent.run` step. The managed host of OpenCode has one environment for
every step, so a step with an identity uses the OpenCode CLI instead, and
fails when it needs the managed host.

#### Logs and records

- Each token, the Vault token included, is masked in the step's logs, its
  outputs, its error, its recorded fields, and what Dagu logs about it. So is
  the signature of a token alone, which is its secret part.
- Text is masked before a limit cuts it, such as the end of the output that
  the error of a step quotes.
- A tool call of an `agent.run` step whose arguments hold a token is refused,
  as [Spec 091](091-agent-node.md) refuses one with a secret, since a child
  run records its params.
- A token is masked until twice its lifetime after Dagu got it. No verifier
  accepts it by then.
- Dagu does not find a token that the process encodes, such as in Base64, and
  does not change the files and artifacts that the process writes.
- The files that a CLI keeps of a
  [conversation](114-agent-conversations.md) stay as the CLI wrote them, since
  a changed one cannot be continued. A token that the agent saw can be in
  them. The API never serves them.
- The record of the step holds, for each identity, the provider, the target,
  `sub`, the `jti` of the first token, and the number of tokens. It never
  holds a token.
- When the process of a step fails, the step's log ends with one line for each
  identity. It names the target, `iss`, `sub`, and `aud`, and says what the
  target must hold to accept the token. Dagu does not know why the process
  failed, so the line does not say that the target refused. A canceled step
  has no such line.
- When the Vault login fails, the line is there too, and the error of the step
  has Vault's message.

### Setup Documents

Dagu writes the setup of AWS, Google Cloud, Azure, and Vault in two forms: a
Terraform configuration, and a POSIX shell script for the provider's own CLI.
AWS has a third form, [CloudFormation](#cloudformation). The forms are
alternatives. Dagu applies none, and writes them without a network call.

- Every form pins the token's `iss`, `sub`, and `aud`. The `sub` matches
  exactly, with no wildcard and no prefix.
- Every form grants only the trust. It names no permission of the cloud, and
  the admin adds those. An application, a managed identity, or a service
  account that exists gives the DAG every role it has. For a Google Cloud
  principal without a service account, the admin passes the role to the
  document when applying it, as the variable whose name ends in `_role` in
  Terraform and `DAGU_ROLE` in the script.
- While steps run on the server's host, each form carries this sentence:

  > While steps run on the host of the Dagu server, DAG authors can mint a
  > token with any sub. A condition on one DAG or one namespace binds them
  > only when every run goes to workers.

- A script stops at its first failure.
- The names of the Terraform blocks follow what the setup creates, so the
  setups of several DAGs can be files of one directory. Two setups that write
  one role or credential have the same block names, which Terraform refuses.

| Provider | Creates | Verifies tokens with |
| --- | --- | --- |
| AWS | An IAM OIDC provider, and the role with its trust policy | The keys at the issuer |
| Google Cloud | A pool, an OIDC provider in it, and the binding of the `sub`'s principal to the service account or the project | The server's keys, uploaded |
| Azure | A federated credential on the application or the managed identity | The keys at the issuer |
| Vault | A JWT auth mount and a role in it | The server's keys, uploaded |

#### Setup Command

`dagu identity setup` prints the documents. Its target is an identity
connection with `--connection`, or `aws`, `gcp`, `azure`, or `vault` with the
flags of [`dagu connection add`](#connection-commands).

| Flag | Meaning |
| --- | --- |
| `--dag` | The DAG to trust, by name or by path, as `dagu start` takes it. The scope `dag` requires it, which is the default of every provider but Azure |
| `--namespace`, or `--workspace` while namespaces are off | The namespace to trust. A DAG names its own workspace, and another `--workspace` is refused |
| `--format` | `terraform`, `cli`, or, for AWS, `cloudformation`, to print that form alone. Every form is printed without it |
| `--provider-exists`, `--pool-exists` | That the provider's [registration](#existing-providers), or the Google Cloud pool, exists |
| `--managed-identity` with `--resource-group` | The Azure managed identity that the client ID belongs to. Without them, it belongs to an application |

- It fails while the server is not [connected](#connection) or has no issuer.
- The `sub` is that of the tokens in the DAG's runs. It names the file as its
  directory lists it, on a file system that ignores case too, and also when
  `--dag` reaches that directory by another path. A run that is started with
  another spelling or path can have another `sub`, and the command says so.
- With a provider's own flags, `--dag` also gives the settings whose flags are
  omitted: `--scope`, `--audience`, and, for Vault, `--mount` and
  `--vault-namespace`. They come from the DAG's identity for the same role, pool
  provider, client ID, or Vault role that has the value of each of these flags
  given, and of `--service-account`. An empty `--vault-namespace` is the root
  namespace. `--region`, `--gcp-project`, `--authority-host`, and `--ca-cert`
  are not compared, and never come from the DAG.
  - When several identities match, the command refuses to choose, and lists the
    flags of each. When one matches, the command warns of the others, which the
    setup gives no access.
  - When none matches, the command uses the flags and the general defaults, and
    warns that no identity of the DAG matches.
  - The Google Cloud service account never comes from the DAG. The warning names
    the one that the DAG has.
  - An AWS or Vault role holds one trust, so the identities that share one need
    the same scope and audience, or a role each. An Azure client ID takes one
    audience for each `sub`, so its identities of one scope need the same
    audience, or a client ID each.
- The setup is for the server whose data directory the command reads, so it
  runs where that server does. Each document starts with a comment that names
  the server ID and that directory, in which `_` replaces a character that a
  shell reads. The command warns when it created the server ID or the first
  signing key, even when it then fails.
- A document that uploads keys needs one, so the command creates the first key
  for Google Cloud and Vault. The other providers read the keys at the issuer,
  so the command [sends the keys](#dagu-cloud) to Dagu Cloud before it prints
  the setup, and creates the first one when there is none.
- The documents go to standard output. Standard error gets the `iss`, `sub`,
  and `aud`, the server ID, the data directory, the address of a Vault, the
  quick-create link when there is one, and what can make the trust fail or reach
  further than expected: keys that Dagu Cloud did not get, a `sub` that other
  DAGs share, and a scope or an audience that the DAG must set too.
- An `oidc` connection has no setup. The command prints its `iss`, `sub`, and
  `aud`, which the relying party must pin, and fails.

#### Existing Providers

A cloud registers an issuer once. When it already trusts the server, the setup
adds only what the new `sub` needs:

| Provider | Terraform | Script |
| --- | --- | --- |
| AWS | Reads the OIDC provider, and fails when it lacks the audience | Adds the audience to the OIDC provider |
| AWS, [CloudFormation](#cloudformation) | | Adds the audience to the OIDC provider, then creates the stack. The quick-create link does not add it, so the provider must list it already |
| Google Cloud | Reads the pool's provider, and fails when it has another issuer, attribute condition, or mapping of the `sub`, or lacks the audience | Replaces the provider's keys, attribute mapping, and attribute condition, and adds the audience to those it has |
| Vault | Uses the mount as it is | Replaces the mount's configuration, and so its keys. Keeps a role that already pins the issuer, the `sub`, and the audience, with the claims and policies that the admin added |

Azure has no such registration. Each `sub` is a credential of its own.

An existing provider can belong to another server or another login, and an
existing role to another DAG. A script changes nothing when:

- the Google Cloud provider or the Vault mount trusts another issuer. After
  the server's own issuer changes, the admin changes it there first.
- the Vault role exists and pins another issuer, `sub`, or audience, or
  whether it does cannot be read. Vault would keep the role's policies, and so
  give them to the new `sub`.

An AWS role that exists keeps its trust, and the script fails. Terraform cannot
check a Vault role. It takes over one that exists, so the document tells the
admin to look first.

#### Provider Rules

- AWS and the managed identities of Azure: the document fails before it
  changes anything when the CLI or the Terraform provider is signed in to
  another account, or finds a managed identity with another client ID. The
  [quick-create link](#cloudformation) has no such check.
- Google Cloud: the pool's provider refuses a token whose `sub` names another
  server. The providers of one pool share their principals, so without this a
  server could act as a DAG of another.
- Google Cloud checks the audience in the provider, not per `sub`. A token
  passes with any audience that an earlier setup added for this server.
- Vault: the script changes nothing when the admin's `VAULT_ADDR` is not the
  address of the identity. A DAG author writes that address, and the Vault CLI
  sends the admin's token to it. The script also ignores `VAULT_AGENT_ADDR`,
  and an admin's `VAULT_NAMESPACE` that is not the identity's.
- Vault: a mount serves one server, since it has one list of keys. The role
  pins the issuer besides the mount.
- A document that uploads keys holds those the server published when Dagu
  wrote it. After a key rotation, the admin applies a new one. A script is then
  one for an [existing provider](#existing-providers), also where a script made
  the provider or the mount, and it says so: the other script stops where one
  exists.
- The Terraform form for an [existing provider](#existing-providers) of Google
  Cloud, or an existing mount of Vault, uploads no keys, and says so. After a
  key rotation, the admin updates the keys with the script, or with the
  document that made the provider or the mount. Until then, the cloud accepts
  tokens of the old keys, also of a leaked one.

#### CloudFormation

The AWS setup is also a CloudFormation stack, with the same trust as the other
forms.

- One template serves every server and role. Its parameters are `Issuer`,
  `Subject`, `Audience`, `RoleName`, `RolePath`, and `CreateOIDCProvider`,
  which is `false` when the account already has the OIDC provider. The
  parameters refuse a value that the policy would read as syntax.
- A script saves the template as `dagu-identity-aws.yaml` in the working
  directory, creates a stack from it, and waits until the stack is complete. It
  creates no stack when it cannot save the template. It never updates a stack:
  when the role's stack exists, the script fails, and the role keeps its trust.
- A failed creation leaves a stack in `ROLLBACK_COMPLETE`, which has no role
  but keeps its name. The script tells the admin to delete that stack before
  running it again.
- The stack's name is `dagu-identity-<role>`. A character that a stack name
  does not take becomes `-`, and the name then ends with a hash of the role's
  name, so no two roles share a stack.
- The quick-create link opens the AWS console with the published template and
  every parameter filled in. There is no link when no template URL is
  configured, or when the role is in another partition than `aws`.
- The link creates the role in the account that the browser is signed in to,
  and does not check that it is the account of the role's ARN.
- The stack goes to the target's region. Without one, it goes to `us-east-1`
  in the partition `aws`, and to the AWS CLI's region in the others.
- The OIDC provider outlives the stack that made it, since roles of other
  stacks may use it.

#### Setup API

`POST /identity/setup` returns the setup of one identity. It needs viewer or
above in the workspace or the namespace, as reading a connection does.

| Request field | Value |
| --- | --- |
| `connection` | The name of an identity connection |
| `provider`, `identity` | Instead of `connection`: a provider and its settings, as `POST /connections` takes them |
| `dag` | The file name of the DAG that the provider must trust, without a directory. Required for the scope `dag` |
| `providerExists` | Whether the cloud already trusts this server: its OIDC provider, or the mount of Vault, [exists](#existing-providers) |
| `poolExists` | Whether the pool of Google Cloud exists |
| `managedIdentity` | The `resourceGroup` and `name` of the managed identity of Azure that the client ID belongs to. Absent, it belongs to an application |

- With `dag`, the `sub` and the connection are those of that DAG's runs.
  Without it, they are of the namespace that the request addresses, or, while
  namespaces are off, of the query parameter `workspace`.
- A `workspace` other than the DAG's, or any while namespaces are on, answers
  400. A DAG or a connection that does not exist, or that the caller may not
  see, answers 404.
- On a file system that ignores case, the `sub` has the name of the DAG's
  file or link as its directory lists it, however `dag` spells it.

| Response field | Value |
| --- | --- |
| `provider`, `identity` | The target, with every default filled in |
| `issuer` | As in the [Identity API](#identity-api) |
| `subject` | The `sub` |
| `terraform`, `cli`, `cloudFormation` | The forms. `cloudFormation` also has the `account` of the role |
| `error`, `errorCode` | Why there is no form. The code is `not_connected` while the server is not connected to Dagu Cloud, `no_key` when there is no key yet and the caller may not create it, and absent for the other reasons |
| `trustBoundary` | The trust boundary, as a sentence |
| `notes` | What to know of this `sub` before a provider trusts it, each with a `code` and a `message` |

- While the server is not [connected](#connection) or has no issuer, for a
  refused [value](#values), or for a DAG that gets no token, the answer is 200
  with `error` and the claims that are known.
- Everyone reads in `error` that the server is not connected. Another reason why
  it cannot sign a token, such as a key file that it cannot read, is logged, and
  shows in `error` to an admin alone. Others, and everyone while an external
  policy decides, read there that the server's log has it.
- Later versions may add codes. A client shows the text for one that it does
  not know.
- `oidc` has no form and no `error`. Its relying party must require the
  `issuer`, the `subject`, and the audience.
- A setup for Google Cloud or Vault holds the server's keys. While there are
  none, only a caller who may create connections in the workspace or the
  namespace creates the first one. For anyone else, the answer is 200 with the
  claims, and `error` says that there is no key and who can create it.
- For AWS and Azure, the endpoint [sends the keys](#dagu-cloud) to Dagu Cloud
  before it answers. The same callers create the first one. For anyone else, the
  answer has the forms, and no key is created.
- For a `sub` with the source `inline`, the note `inline_subject` says that a
  run of an inline spec of the same name in the namespace gets the same `sub`.
- The details of a DAG list, in `identities`, each identity that the DAG, a
  step, a handler, or a secret names, with the names of the steps that get it
  and of the secrets read with it. A secret that gets a connection of the DAG
  by its provider is not named there.

#### Values

A value reaches a document quoted for the place it is in, so no value adds a
command, an expression, or a claim.

The setup fails with an error that names the setting, and writes no document,
when:

- the issuer or the address of Vault is not an `https` URL, has user
  information, a query, or a fragment, or holds a character that a URI does
  not take unescaped in its host or path
- the issuer ends with `/`, or, for AWS, has a port, an IPv6 address, or a `*`
- the mount or the namespace of Vault has a segment of dots alone, which
  would lead to another path
- the `sub` is not one that Dagu signs
- the `sub` has more than 127 bytes, for Google Cloud, or a claim more than
  600 characters, for Azure
- the audience does not start with a letter or a digit, or holds a character
  other than those and `._~:/@+-`
- a setting of the provider is not in the form that the provider accepts
- the server's keys are missing, or are not RS256 signature keys
