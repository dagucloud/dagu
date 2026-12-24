# RFC 043: Workload Identity

- **Status:** Implemented
- **Date:** 2026-12-22
- **Builds on:** [RFC 025](025-connections.md) (connections), Spec 103
  (step secrets), Spec 107 (connections), and Spec 102 (namespaces)
- **Amends:** [RFC 002](002-dagu-cloud-connector.md) (goal 5)
- **Affected areas:** `connection` (identity providers and records), a
  new `connection/identity` (signing key, tokens, setup generation),
  `persis/file` (key store), `spec` and `ir` (the key `identity`),
  `runtime` (token files, environment, refresh), `runtime/agent` (local
  signer), `runtime/builtin/s3`, `secret/providers` (`aws`, `gcp`,
  `azure`, `vault`), `service/coordinator` and `service/worker` (token
  RPC), `proto`, `service/frontend` (identity and connections API),
  `cloudconn` (key upload), `cmd` (`dagu identity`), `api/v1`, `ui`,
  `specs`, `conformance`, `docs`, and Dagu Cloud (key upload and
  discovery endpoints)

## Summary

Let a step reach AWS, Google Cloud, Azure, or Vault with a token that lasts
minutes, and keep no long-lived cloud key on the server. GitHub Actions
gives its hosted runners this through OIDC. This RFC gives it to
self-hosted Dagu servers.

Each server signs its own tokens with a key that never leaves it. A token
names the server, the namespace, and the DAG. The cloud checks the
signature against the server's public keys, which Dagu Cloud publishes, and
trades the token for its own short-lived credentials. Minting is local: no
token needs a call to Dagu Cloud.

A DAG or a step names its target inline, `identity: {aws:
arn:aws:iam::111122223333:role/dagu-backup}`, or through a reusable
connection. Dagu writes the token to a file and sets the variables that the
clouds' own CLIs and SDKs read. `s3.*` and the `aws`, `gcp`, `azure`, and
`vault` secret providers use the same identity. `dagu identity setup`
prints the cloud side, ready to apply.

```text
 server or coordinator (data dir)          step process            cloud
   signing key (RS256), server ID            |                       |
   |                                         |                       |
   |-- step starts: sign JWT --------------->| token file, env vars  |
   |   iss, sub = server:..:dag:..,          |-- AssumeRoleWith ---->| checks iss, aud,
   |   aud, exp = 15 min                     |   WebIdentity / STS   | sub, signature
   |-- refresh before exp ------------------>|<-- cloud credentials-|
   |-- step ends: remove the files           |                       |
                                                                     |
 public keys: <issuer>/jwks.json -------------------------- fetched or uploaded
   sent by the server to Dagu Cloud, which publishes them
```

## Problem statement

- **Steps hold long-lived cloud keys.** A step that writes to S3 or
  BigQuery needs an AWS access key or a Google service-account key in
  `.env`, a secret, or the Dagu user's home directory. The key works from
  anywhere until someone revokes it, and every step of the server can
  read it.
- **Secret providers need the same keys.** The `vault` provider needs a
  Vault token in the config (`secrets.vault.token`,
  `internal/secret/providers/vault.go:159`). The `aws`, `gcp`, and `azure`
  providers use the Dagu process's ambient credentials, which outside a
  cloud are long-lived keys.
- **Google blocks the key route.** New Google Cloud organizations enforce
  `iam.disableServiceAccountKeyCreation` by default. A factory or branch
  server then has no supported way to reach BigQuery.
- **Audit logs name the key, not the run.** CloudTrail shows the IAM user
  of the key. Nothing ties a call to the DAG run that made it.
- **Federation is hard to set up and to debug.** An OIDC trust needs the
  issuer, `sub`, and audience spelled exactly in four places, and a denial
  says only "not authorized".

## Goals

1. A step gets cloud credentials without any long-lived cloud secret on
   the server or its workers.
2. A trust policy can allow one server, one namespace, or one DAG.
3. The AWS CLI and SDKs, `gcloud`, `bq`, Google's and Azure's client
   libraries, and the Vault CLI work in the step without Dagu-specific
   code.
4. Minting needs no network call. A server that is connected to Dagu Cloud goes
   on signing while it cannot reach it.
5. Cloud audit logs name the server, the DAG, and, on AWS, the run.
6. DAGs that use no identity behave as before.
7. Dagu writes the cloud side of a trust, and a denied token tells the
   author what the trust must allow.

## Non-goals

- **Inbound workload identity.** Another system's OIDC token accepted by
  Dagu's API stays a non-goal, as in [RFC 036](036-service-accounts.md).
- **Steps that run elsewhere.** `ssh` steps, `kubernetes.run`, remote
  nodes, and containers on a remote Docker host run their command where
  Dagu writes no file. They refuse `identity`. So do containers on a Windows
  host, which cannot have the files at the same path.

## Guarantees

Promised:

- Dagu sends the private signing key nowhere: not to a worker, not to Dagu
  Cloud, and not to a step. This keeps no DAG author from it (see below).
- A token is minted only for a step or a secret of a run whose DAG names
  the identity, inline or through a connection of the run's namespace.
- `sub` is derived from the run's records, never from a value the step or
  a worker sends.
- A token lasts at most 15 minutes. Its file exists only while its step
  attempt runs.
- A token is never stored in run status, outputs, events, or audit
  entries, and its value is masked in step logs.
- The issuer changes only with the server ID or `license.cloud_url`.

Not promised:

- **Separation between DAG authors on one server.** A server and its
  workers are one trust domain, and any DAG author can get the signing key,
  also when every run goes to workers. Moving runs to workers does not
  separate authors: a worker's labels are not bound to its certificate, and
  a step runs as the worker's user and can read the worker's credential, so
  an author can claim another DAG's run and get its token. Separate teams
  need separate servers. See [Trust boundary](#trust-boundary).
- **Protection from a compromised worker that joined with the peer
  token.** It can get any token that its coordinator can mint.
- **Short life of the cloud's credentials.** The cloud decides how long
  the credentials it trades for a token last.

## Design

### Signing key

- On first use, Dagu generates a 2048-bit RSA key and signs with RS256.
  Microsoft Entra ID accepts only RS256 from an outside issuer, and AWS
  STS, Google STS, and Vault accept it too. Each published key has
  `"use": "sig"`, which Entra requires.
- The key set is stored in `<data_dir>/identity/`, mode `0o700`, its files
  `0o600`. Private keys are encrypted with `internal/cmn/crypto`, with the
  key that encrypts connection secrets.
- Creation uses an exclusive write, as the peer CA does
  ([RFC 029](029-built-in-peer-tls.md)), so processes that share the data
  directory share one key set.
- Each key has a `kid`, its JWK thumbprint (RFC 7638), and a state:
  `next`, `current`, or `retired`. Only `current` signs.
- A key set that exists but cannot be decrypted fails every mint. Dagu
  never replaces it: a new key breaks every verifier that holds the old
  one.
- The server ID is the one in `<data_dir>/license/server_id`
  (`internal/license/serverid.go`), a UUID that a license or an identity
  creates when it first needs one.

### Tokens

| Claim | Value |
| --- | --- |
| `iss` | The issuer |
| `sub` | See below |
| `aud` | The identity's audience |
| `iat`, `nbf` | Now, and 60 seconds before it, for verifiers whose clock runs behind |
| `exp` | 15 minutes after `iat` |
| `jti` | A new UUID v7 per token |
| `server_id`, `namespace`, `dag` | Always set, whatever the scope |
| `dag_source` | `dag`, `library`, `inline`, or `test` |
| `run_id`, `attempt_id` | The run and its attempt |
| `root_dag`, `root_run_id` | The root run, which differs for a child run |
| `step`, `step_retry` | The step's name and retry count; empty for a secret |
| `identity` | The connection's name, or the provider of an inline identity |

**`sub`.** Its scope is `dag` by default, or `namespace` or `server`, set on
the identity. The three forms are prefixes of one another:

| Scope | `sub` |
| --- | --- |
| `server` | `server:<server-id>` |
| `namespace` | `server:<server-id>:namespace:<namespace>` |
| `dag` | `server:<server-id>:namespace:<namespace>:<source>:<path>` |

- `<namespace>` is the run's namespace. While namespaces are off, it is
  the DAG's workspace, or `default` for a DAG without one, the name v3.0
  gives that namespace (Spec 102).
- `<source>` and `<path>` say where the code came from: `dag` and the
  file's path in the namespace's DAG directory without `.yaml`
  (`etl/daily`), while a `.yml` file keeps its extension, since both files
  can run; `library` and the file's path in the library; `inline`
  and the DAG's name, for an inline spec (`executeDAGRunFromSpec`), a
  draft, or a file outside both directories; `test` and the identity's
  name, for `dagu identity test`. A DAG defined inside another file takes
  that file's path.
- **Labeled segments** read in a trust policy, as GitHub's
  `repo:<owner>/<repo>:ref:<ref>` does. **No segment holds `:`**: server
  IDs are UUIDs, namespace names hold `[A-Za-z0-9_-]`, and a DAG path with
  another character gets no token. So `server:<id>:namespace:ops:*` matches
  only that namespace.
- **The server ID is in every form.** A Google pool or a Vault mount may
  trust several issuers, whose subjects share one space.
- **The file path, not the DAG name.** The `name` key and the inline spec
  API can produce any name. Only who can write a file controls what runs
  under its `sub`. A policy on `dag:deploy-prod` never matches an inline
  run named `deploy-prod` or a library DAG.

**Choosing a scope.** The scope sets how much of the server a token's
`sub` names, so it decides how many DAGs one trust serves and which role a
DAG's own tokens can name. It is not an isolation boundary between authors:
a server and its workers are one trust domain (see
[Trust boundary](#trust-boundary)), so a narrow scope bounds mistakes and
keeps attribution, not another author who can edit DAGs or run a step on a
worker. `namespace` and `server` let one trust serve many DAGs, at the
cost of letting each of them name the role. The `dag` and `namespace`
claims stay in the token, so Google's attribute mapping and the AWS session
name still name the DAG.

**Azure defaults to `namespace`.** Microsoft Entra ID matches `sub`
exactly, with no wildcard, and one app or managed identity holds at most
20 federated credentials. With `dag`, each DAG needs its own credential,
and a namespace with more than 20 Azure DAGs needs another app. Since
`dag` adds no protection against the people who can write the namespace's
DAGs, `namespace` is the default for `azure`. An author who wants one DAG
sets `scope: dag`.

Google limits `google.subject` to 127 bytes. A `gcp` identity whose `sub`
is longer fails admission, naming the limit. Renaming or moving a DAG file
changes its `dag` `sub`.

### Issuer and discovery

The issuer is in every trust policy. It is always at Dagu Cloud:
`<license.cloud_url>/oidc/servers/<server-id>`.

- **Decided on 2026-12-23: Dagu Cloud is the only issuer.** Nobody uses the
  feature yet, one way is simpler to set up and to explain, and another can be
  added later, while removing one after a release breaks the users of it. See
  [Alternatives considered](#alternatives-considered) for the ways that this
  leaves out.
- **Connection.** Minting needs a server that is connected to Dagu Cloud, with a
  license of any plan, the free one included. An offline license does not
  connect a server. Without a connection, a run with an identity is refused
  before its first step, and so are a test and a setup, saying to connect it.
- **Documents.** The discovery document at
  `<issuer>/.well-known/openid-configuration` names `issuer`, `jwks_uri`
  (`<issuer>/jwks.json`), `id_token_signing_alg_values_supported:
  ["RS256"]`, `response_types_supported: ["id_token"]`,
  `subject_types_supported: ["public"]`, and `claims_supported`.
- **AWS and Azure** fetch the documents themselves.
- **Google** takes an uploaded JWKS (`--jwk-json-path`) and **Vault** PEM
  keys (`jwt_validation_pubkeys`), and then never fetch.
- **One issuer per server, never per workspace.** A shared issuer would let
  a compromised server A mint a token that claims to be server B.
- **Keys replace keys only with a proof.** The servers of a workspace can share
  one license key, so whoever has it can activate with the ID of another server
  and upload keys for it. Dagu Cloud therefore replaces the keys of a server ID
  only when one of the keys that it has for the ID signed the upload: a JWT that
  names the server and the thumbprints of the new keys, valid for five minutes.
  Dagu Cloud says which keys it has, and the server picks one of them, so a
  rotation needs nobody even after uploads that failed.
- **The first upload is trusted.** No key exists that could prove it.
- **Lost keys need an owner.** A server that has none of the keys, such as one
  with a new data directory and the same ID, is refused. An owner of the
  workspace allows its new key, by its ID, on the server's page in the Dagu
  Cloud console. That holds for one upload within an hour, and the audit log
  records it.
- A coordinator signs with the key set, server ID, and license of its data
  directory, as it must already share that directory to serve connections.

### Key rotation

1. `dagu identity rotate` adds a `next` key. It is published at once: Dagu
   Cloud receives it, and `dagu identity setup` includes it.
2. The admin applies the new setup to each verifier that holds uploaded keys.
3. `dagu identity rotate --activate` makes the `next` key `current`. The
   old key becomes `retired`. This is refused until Dagu Cloud has had the
   `next` key for one hour, since verifiers cache the keys: AWS and Azure would
   refuse every token signed before. Until then, the old key goes on signing.
   A later failed upload does not matter, since Dagu Cloud goes on serving the
   keys that it accepted.
4. A retired key leaves the published set 20 minutes after it retired, the
   longest token lifetime plus five minutes of skew. Reading the set applies
   this. The private key is deleted once Dagu Cloud accepted keys without it,
   since it may be the one that proves the upload.

`rotate` acts through the server (`POST /identity/rotate`, admins only),
so the Dagu Cloud upload follows at once. Rotation is never automatic: a
verifier with uploaded keys learns of a key only when the admin uploads
it.

For a leaked key, `dagu identity rotate --activate --now` adds and
activates a key and withdraws every other one, without the 20 minutes of a
retired key: a setup applied in that time would keep the leaked key trusted.
A withdrawn key signs no token. It only proves the upload that replaces it, and
is deleted after that.
Tokens that the old keys signed stop verifying. The admin then applies the new
setup to each verifier that holds uploaded keys;
Dagu Cloud drops the old keys on the upload that the rotation sends.

### Naming an identity

```yaml
identity:                         # DAG level: every step whose process Dagu starts
  aws: arn:aws:iam::111122223333:role/dagu-etl
steps:
  - id: extract
    run: aws s3 cp s3://example-raw/today.csv .
  - id: load
    identity:                     # replaces the DAG's identity for this step
      gcp: {pool_provider: projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka, project: example-plant}
    run: bq load plant.readings today.csv
  - id: triage
    action: agent.run             # agent steps never inherit; this one names none
    with: {provider: claude, prompt: Summarize today.csv}
  - id: notify
    identity: false               # opts out
    run: ./notify.sh
```

`identity` takes a map from provider to target, a connection name, or a
list of either, at most one per provider. `false` opts a step out.

| Provider | Settings | Short form | Audience |
| --- | --- | --- | --- |
| `aws` | `role_arn`, optional `region` | `role_arn` | `sts.amazonaws.com` |
| `gcp` | `pool_provider`, optional `service_account` and `project` | `pool_provider` | `https://iam.googleapis.com/` + `pool_provider` |
| `azure` | `tenant_id`, `client_id`, optional `authority_host` | None | `api://AzureADTokenExchange` |
| `vault` | `address`, `role`, `mount` (default `jwt`), optional `vault_namespace` and `ca_cert` | None | Required: the role's `bound_audiences` |
| `oidc` | `audience` | `audience` | As set |

Every target also takes `scope` and, except `oidc`, `audience` to replace
the default. Values are literal, as connection names are, so admission and
`dagu identity setup` read them before any value is evaluated.

**Inline is enough.** The cloud's trust policy pins `iss` and `sub`, so a
DAG that names a role which does not trust its `sub` gets nothing. A
required record would add ceremony, not security.

**Connections are for reuse.** An identity connection is a connection of
RFC 025 with `grant: workload_identity` and an `identity` block of the
settings above. It belongs to a namespace and holds no secret. A new
provider trait, `workloadIdentity`, marks the five providers
(`internal/connection/provider.go`). `allow_token_export` is refused.
`with.connection`, mail, and the `connection` secret provider refuse an
identity connection, and `identity` refuses any other.

**DAG level.** A DAG-level `identity` applies to every step whose process
Dagu starts, to `s3.*`, and to the secret providers. `sub` names the DAG,
not the step, so naming it on one step only limits which of the DAG's
processes hold credentials; the cloud sees the same `sub`. `defaults`
does not take `identity`: the DAG level is its one place.

**Agent steps never inherit.** `agent.run` and `harness.run` get an
identity only by naming it, as they name `tools`. The token is not a secret
of the run: Spec 103's filtering of an agent step's inputs does not apply
to it, and its value is masked.

**Where it works.** Command and script steps, containers Dagu starts on
its Docker host, `harness.run`, `agent.run`, and `s3.*`. A step of a
`foreach` body neither names nor inherits one (open question 5).

Building a DAG adds each connection that a step, a handler, or a secret
uses as an identity to `ir.DAG.Connections` with the consumer `identity`.
Admission checks each of them in the run's namespace, the settings of each
target in use, the issuer, and, for `gcp`, the length of `sub`. A run that
uses no identity is not checked. The build reads no record, so the provider
of a connection is checked at admission.

### What a step gets

All files are in a new directory for the step attempt, mode `0o700`, under
the system temporary directory, never the log directory. A container gets
it mounted read-only at the same path, except for `AZURE_CONFIG_DIR`, which
is in the container's memory: the Azure CLI does not start when it cannot
write there.

| Provider | Variables | Removed |
| --- | --- | --- |
| `aws` | `AWS_WEB_IDENTITY_TOKEN_FILE`, `AWS_ROLE_ARN`, `AWS_ROLE_SESSION_NAME`, `AWS_REGION` when set; `AWS_SHARED_CREDENTIALS_FILE` points to an empty file | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, `AWS_PROFILE` |
| `gcp` | `GOOGLE_APPLICATION_CREDENTIALS` and `CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE`, to an external account file; `GOOGLE_CLOUD_PROJECT` and `CLOUDSDK_CORE_PROJECT` from `project` | None |
| `azure` | `AZURE_FEDERATED_TOKEN_FILE`, `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_AUTHORITY_HOST` when set, `AZURE_CONFIG_DIR`, a directory of the attempt | `AZURE_CLIENT_SECRET`, `AZURE_CLIENT_CERTIFICATE_PATH`, `AZURE_USERNAME`, `AZURE_PASSWORD` |
| `vault` | `VAULT_ADDR`, `VAULT_TOKEN`, `VAULT_NAMESPACE` and `VAULT_CACERT` when set | None |
| `oidc` | `DAG_RUN_IDENTITY_TOKEN_FILE` | None |

- **`aws`.** The CLI and SDKs call `AssumeRoleWithWebIdentity` and read the
  file again on each call. The session name is `dagu-<dag>-<run-id>`, at
  most 64 characters: the DAG part is cut first, then the start of the run
  ID, and `/` becomes `.`. Removing static keys keeps a key of the Dagu
  user from winning over the identity.
- **`gcp`.** The file is an `external_account` credential with the pool
  provider as `audience`, `https://sts.googleapis.com/v1/token`, and the
  token file as its `credential_source`, plus
  `service_account_impersonation_url` with `service_account`. Client
  libraries read the first variable, `gcloud` and `bq` the second.
- **`azure`.** `WorkloadIdentityCredential`, which `DefaultAzureCredential`
  tries, reads the variables; removing static secrets keeps it from using
  them first. The Azure CLI does not: a step runs `az login
  --service-principal -u "$AZURE_CLIENT_ID" -t "$AZURE_TENANT_ID"
  --federated-token "$(cat "$AZURE_FEDERATED_TOKEN_FILE")"`, and the login
  stays in `AZURE_CONFIG_DIR`, deleted with the attempt.
- **`vault`.** Before the command, Dagu logs in at
  `<address>/v1/auth/<mount>/login` with the role and the token. The Vault
  token's TTL is the role's `token_ttl`; a longer step renews it itself.
  When the step ends, Dagu revokes it with `auth/token/revoke-self`.
- **`oidc`.** The name avoids the `DAGU_` prefix, which Spec 103 strips
  from an agent step's environment.

### Token files

- A token is minted when the step attempt starts, after preconditions and
  before the command. A retry mints a new one.
- The file is replaced by an atomic rename when the token has less than
  five minutes left, so every 10 minutes. Readers never see a partial file.
  An `azure` file is replaced with 11 minutes left, so every 4 minutes:
  Azure's client libraries use a token for 10 minutes after they read it, so
  the file must never hold one with less left.
- Each token, and each Vault token, is added to the step's masker while the
  step runs, as RFC 025 masks a refreshed access token. The masker drops it
  after twice its lifetime, when no verifier accepts it.
- When the attempt ends, by success, failure, timeout, or cancel, Dagu
  deletes the directory. A file that a crash leaves holds a token that
  expires within 15 minutes.
- The step's node status records each identity's target, `sub`, the first
  token's `jti`, and the count of tokens minted. It never records a token.

### Built-in actions and secret providers

- **`s3.*`** builds its AWS credentials from the step's `aws` identity,
  through the token file, as the SDK's web identity provider does. Setting
  `access_key_id` or `profile` beside an `aws` identity, in the step or in
  the DAG's `s3` block, is a validation error. When RFC 038 moves `s3.*`
  into its own process, the variables above serve it unchanged. No other
  official action calls a cloud API.
- **Secret providers.** A secret of provider `aws`, `gcp`, `azure`, or
  `vault` uses the DAG-level identity of the same provider, or the one that
  `options.identity` names; `options.identity: none` keeps the ambient
  credentials. Dagu mints the token in memory, with no step and no file,
  and the provider trades it: `aws` through the SDK's web identity
  provider, `gcp` through an external account credential that reads the
  token from Dagu, `azure` through a client assertion credential, and
  `vault` by a login whose token reads the secret and is revoked at once.
  `secrets.vault.token` and ambient keys are then unused.
- On a worker, secrets resolve on the worker, which mints through its
  coordinator as a step does.

### Workers

A worker has no data directory and no key. It asks its coordinator with a
new RPC, `MintIdentityToken`.

- **Authorization** is that of `ResolveConnectionToken`: the attempt was
  dispatched to this worker, proven by its claim token or worker
  certificate. On top of that, the caller must prove a credential, whatever
  `coordinator.require_token` says: a worker certificate, the peer token, or
  a client certificate that `peer.client_ca_file` verified. A claim token
  proves none when the peer token is not required, since whoever reaches the
  port can claim a run.
- **Per step,** as Spec 103 fetches a step's secrets: the DAG snapshot's
  step names or inherits the identity, and neither the attempt nor the
  step has a final status. A secret's request names no step and needs only
  an attempt without a final status.
- **Claims** come from the coordinator's records. The worker sends the
  step name, the retry count, and the identity, which the coordinator
  checks against the snapshot.
- **The answer** holds the token, its lifetime in seconds, and the
  identity's settings, which hold no secret. A relative lifetime makes the
  worker's clock irrelevant.
- The worker writes the files, logs in to Vault, and refreshes through the
  same RPC. The coordinator never calls a cloud.
- A worker reports the consumer `identity`. A DAG with the key `identity`
  is dispatched only to a worker that reports it, as Spec 107 rules, also
  when nothing uses the identity: any other worker cannot read the key. A
  parent without the key goes to any worker, which may run a child with it
  in its own process. So upgrade every worker before any DAG names an
  identity.
- **Dispatches** count as requests, since a worker starts the child runs
  of its runs through the coordinator. The coordinator takes the file and
  the workspace of a DAG that uses an identity from its own records, and
  refuses such a DAG from a worker certificate unless a run of that worker
  calls it. See [Trust boundary](#trust-boundary).
- **Calls.** Two files can hold DAGs of one name. So for a child run the
  worker sends the calls that lead to it from the run that it was given:
  for each, the name that the step gives and the hash of the definition
  that it loaded. The coordinator starts at its own record and checks one
  call at a time. A step of the DAG reached so far must spell out the name,
  the name must find a DAG from there, and that DAG must have the hash. The
  coordinator refuses the run otherwise.

### Setup generation

```sh
dagu identity setup aws --role-arn arn:aws:iam::111122223333:role/dagu-backup \
  --namespace ops --dag nightly-backup
dagu identity setup gcp --pool-provider projects/123456789/locations/global/workloadIdentityPools/dagu/providers/osaka \
  --namespace plant --scope namespace
dagu identity setup --connection backup-s3 --dag ops/nightly-backup --format cloudformation
```

`dagu identity setup aws|gcp|azure|vault` takes the target as the settings
of [Naming an identity](#naming-an-identity), the namespace, and a DAG path
or a scope, and prints the cloud side with the issuer,
`sub`, and audience filled in:

| Provider | Terraform | Native form |
| --- | --- | --- |
| `aws` | IAM OIDC provider and a role with the trust policy | `aws iam create-open-id-connect-provider` and `create-role`; a CloudFormation template and a script that creates the stack |
| `gcp` | Pool, OIDC provider with the current JWKS, and the principal's binding | `gcloud iam workload-identity-pools ... create-oidc --jwk-json-path` |
| `azure` | Federated identity credential on the app or managed identity | `az ad app federated-credential create` or `az identity federated-credential create` |
| `vault` | JWT auth backend with the PEM keys, and a role with `bound_subject`, `bound_audiences`, and `user_claim` | `vault write auth/<mount>/config` and `auth/<mount>/role/<role>` |

- The output grants no cloud permission beyond the trust: the author adds
  the role's permissions.
- After a rotation, the output holds the new keys for Google and Vault, except
  a Terraform configuration for a provider or a mount that exists.
- The Connections page and the identity panel of a DAG show the same
  output with copy buttons, from `POST /identity/setup`.

### Explaining denials

- `dagu identity test aws|gcp|azure|vault|oidc` with a target, or `dagu
  connection test <name>`, mints a token with `dag_source: test`, prints
  its `iss`, `sub`, and `aud`, and the condition a trust policy needs for
  them. Except for `oidc`, it then trades the token: STS
  `GetCallerIdentity` after `AssumeRoleWithWebIdentity`, Google's STS
  exchange, a client credentials exchange at Entra ID, or a Vault login,
  and prints the provider's answer.
- **A failed step.** Dagu cannot see the error that the AWS SDK raises
  inside the step's process. When a step with an identity fails, Dagu
  appends one line to its log per identity: the target, `iss`, `sub`, and
  `aud`, and what the trust must allow. It holds no token.
- **Dagu's own calls**, the Vault login and the secret providers, show the
  provider's error beside the same claims.

### Dagu Cloud

Dagu Cloud hosts the discovery documents of each connected server. It never
receives a private key and never signs.

```http
POST /api/v1/servers/identity/keys
Authorization: Bearer <heartbeat_secret>
{"license_id", "server_id", "jwks": {"keys": [<public JWK>, ...]}}

200 {"issuer": "https://console.dagu.sh/oidc/servers/<server-id>",
     "jwks": {"keys": [...]}}

GET /oidc/servers/<server-id>/.well-known/openid-configuration
GET /oidc/servers/<server-id>/jwks.json
```

- **Channel.** The license credentials that `cloudconn` uses for RFC 034's
  token requests, not `cloudreport`'s periodic report, whose level may be
  off.
- **When.** At start, when the key set differs from the last one Dagu Cloud
  acknowledged, after each rotation, and before the first step of a run whose
  key it lacks. A failure retries with backoff until accepted. Nothing else is
  periodic.
- **Check.** When the answer's JWKS or issuer differs from the server's
  own, the server logs an error and writes an audit entry.
- **Rules.** Dagu Cloud accepts only 2048-bit RSA public keys marked
  `"use": "sig"`, at most three. It serves a server's documents while the
  server belongs to a workspace, and answers `404` once the server is
  removed or its license is revoked, which also cuts off a lost server.

### CLI, API, and UI

| Command | Purpose |
| --- | --- |
| `dagu identity show` | Issuer, server ID, keys with `kid`, state, and age, the Dagu Cloud upload state, and the trust boundary |
| `dagu identity rotate [--activate] [--now]` | [Key rotation](#key-rotation) |
| `dagu identity setup ...` | [Setup generation](#setup-generation) |
| `dagu identity test ...` | [Explaining denials](#explaining-denials) |
| `dagu connection add aws\|gcp\|azure\|vault\|oidc <name>` | Adds an identity connection, with `--namespace` |

The REST API gains `GET /identity`, `POST /identity/rotate`, and `POST
/identity/setup`, and the connections API accepts the new providers. Only
admins rotate.

**The trust boundary is shown where trusts are made.** The Connections
page, the output of `dagu identity setup`, and `dagu identity show` state
that the server and its workers are one trust domain: whoever can write a
DAG on the server can get a token for any of its DAGs, also when every run
goes to workers, and that separating teams takes separate servers.

## Examples

### 1. Nightly S3 backup from an on-premises server

The server is connected to Dagu Cloud. It keeps no AWS key.

```yaml
# ops/nightly-backup.yaml
schedule: "0 2 * * *"
identity:
  aws: arn:aws:iam::111122223333:role/dagu-backup
steps:
  - id: dump
    run: pg_dump -Fc app > /backup/app.dump
  - id: upload
    action: s3.upload
    with: {bucket: example-backups, key: "app/${DAG_RUN_ID}.dump", source: /backup/app.dump}
```

`dagu identity setup aws --role-arn <arn> --namespace ops --dag
nightly-backup` prints the IAM OIDC provider and this trust policy, in
Terraform, CLI, and CloudFormation forms:

```json
{
  "Effect": "Allow",
  "Principal": {"Federated": "arn:aws:iam::111122223333:oidc-provider/console.dagu.sh/oidc/servers/<server-id>"},
  "Action": "sts:AssumeRoleWithWebIdentity",
  "Condition": {"StringEquals": {
    "console.dagu.sh/oidc/servers/<server-id>:aud": "sts.amazonaws.com",
    "console.dagu.sh/oidc/servers/<server-id>:sub":
      "server:<server-id>:namespace:ops:dag:nightly-backup"
  }}
}
```

The role's permissions allow `s3:PutObject` on the bucket. CloudTrail
records `sub` on `AssumeRoleWithWebIdentity`, and the session name
`dagu-nightly-backup-01JFX3...` on each later call, which leads to the run.

### 2. Factory servers sending data to BigQuery

Each factory runs its own server on the plant network, unreachable from
the internet, and the organization blocks service-account keys. A server needs
outbound HTTPS access to Dagu Cloud, to connect and to send its public keys, and
to Google Cloud. Google Cloud holds each server's keys and never fetches them.

```yaml
# plant/ship-readings.yaml, the same file on every server
schedule: "*/15 * * * *"
identity:
  gcp: {pool_provider: projects/123456789/locations/global/workloadIdentityPools/dagu/providers/osaka, project: example-plant}
steps:
  - id: load
    run: bq load --source_format=CSV plant.readings ./out/readings.csv
```

On each server, `dagu identity setup gcp --pool-provider <name> --namespace
plant --dag ship-readings` prints the provider with the
server's JWKS inline and the binding of its principal,
`principal://iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/dagu/subject/server:<server-id>:namespace:plant:dag:ship-readings`,
to `roles/bigquery.dataEditor`. A principal per server keeps one plant
from writing as another.

### 3. A production deploy role, and a read-only agent

```yaml
# release/deploy-prod.yaml
steps:
  - id: deploy
    identity: {aws: arn:aws:iam::111122223333:role/deploy-prod}
    run: aws ecs update-service --cluster prod --service api --force-new-deployment
  - id: triage
    identity: {aws: arn:aws:iam::111122223333:role/readonly-logs}
    action: harness.run
    with:
      provider: claude
      prompt: If the deploy failed, read the CloudWatch logs of the api service and say why.
```

- Both roles trust `server:<server-id>:namespace:release:dag:deploy-prod`.
  An inline run named `deploy-prod`, a library DAG, or a DAG in another
  namespace gets another `sub`, and STS refuses it.
- The agent names only the read-only role. A token that leaks from it
  expires within 15 minutes; the credentials traded for it last the
  role's session duration, so the role's permissions bound a leak.
- Whoever has `developer` in `release` can change this file and so use its
  identity. A namespace does not contain this, and neither does moving runs
  to workers: the server and its workers are one trust domain (see
  [Trust boundary](#trust-boundary)). Release DAGs that must be isolated
  from other authors belong on a separate Dagu server, on a host and OS
  user of their own.

## Amendments

**RFC 002.** Goal 5 gains a second exception:

> A step with an identity ([RFC 043](043-workload-identity.md)) needs a server
> that is connected to Dagu Cloud. It needs no call to Dagu Cloud, but AWS and
> Azure fetch the server's keys from there. While Dagu Cloud cannot serve them,
> they may refuse the token.

## Failure behavior

| Situation | Behavior |
| --- | --- |
| The server is not connected to Dagu Cloud | The run fails admission, saying how to connect the server |
| Unknown connection, or one of another provider | The run fails admission, naming the connection |
| `gcp` with a `sub` over 127 bytes | The run fails admission, naming the limit |
| `s3.*` with static keys or a profile beside an `aws` identity | Validation fails |
| Key set cannot be decrypted | The step fails before its command. The key set is not replaced |
| Trust policy refuses the token | The tool fails with the provider's error, and Dagu appends the claims line to the step's log |
| Vault login or a secret provider's trade fails | The step or the run fails before the command, with the provider's error and the claims. The retry policy applies |
| Coordinator unreachable at a refresh | The file keeps its token until it expires, and the worker retries |
| Dagu Cloud unreachable from the server | Uploads retry. Minting is unaffected |
| Dagu Cloud unreachable from the provider | The provider may refuse new tokens until it can fetch the keys |
| Server removed from its workspace | Dagu Cloud answers `404`, and AWS and Azure refuse every new token |
| The server's clock is wrong during a rotation | Dagu Cloud does not take the proof and goes on serving the old keys. The server says so and retries, so it publishes the new ones once the clock is right |
| The server has none of the keys that Dagu Cloud has for it | Dagu Cloud goes on serving those, so AWS and Azure refuse every new token. The error names the page where an owner allows the new key |
| No worker reports `identity` | The run waits or fails, saying the workers must be upgraded |

## Performance

- **Per step attempt.** One RS256 signature, about a millisecond, and two
  or three small file writes. A worker makes one RPC. Nothing happens for
  steps without `identity`.
- **Per secret.** One signature and one trade with the provider, which the
  ambient credentials would also make.
- **While a step runs.** One signature and one file write every 10
  minutes, or every 4 for `azure`. It stops when the attempt ends.
- **At the expected load.** At one identity run per second, about one
  signature per second on the signing process.
- **Bytes.** A token is about 800 bytes. Node status grows by about 200
  bytes per step that uses an identity: 20 MB a day at 100,000 such steps.
  Nothing grows with stored runs or DAGs.
- **Dagu Cloud.** No call per token. One upload at start, once the server has
  a key, and one per rotation. An upload that replaces keys takes two requests.
- **Idle cost.** None. No ticker, watcher, or scan. No index change and no
  migration.

## Compatibility and rollout

New and opt-in. A DAG without `identity` behaves as before, and a secret
of a DAG without one keeps its ambient credentials.

- An older binary refuses a DAG with `identity` as an unknown key, and
  serves no connection of the new providers.
- A worker older than its coordinator does not report `identity`, so
  identity DAGs are not dispatched to it.
- A downgrade leaves the key set unused. Upgrading again uses it.
- Copying a data directory copies its server ID, keys, and license: the copy
  is the same issuer.

Everything ships in one release: the key set, minting, all five providers,
inline and DAG-level identities, `s3.*` and the secret providers, the
worker RPC, `dagu identity`, setup generation, and the Dagu Cloud issuer.
Dagu Cloud's endpoints deploy before the release, so the issuer works from its
first day.

The behavior goes into a new spec, which Spec 107 links for identity
connections.

## Security

### Trust boundary

- **The server asserts every claim.** The DAG path, the namespace, and the
  run ID are what the server says. A verifier can check only that the
  server signed them.
- **Pin the issuer and `sub`.** A trust policy must name the issuer, which
  is the server, and a `sub`. A relying party of `oidc`, whose audience
  the DAG author chooses, must pin `iss`, `sub`, and `aud`: any DAG of the
  server can mint a token for any audience.
- **The admin can mint anything.** An admin can change any DAG, and anyone
  with the data directory and the encryption key can sign any `sub`.
- **So can local steps, and so can anyone who runs a step on a worker.**
  Steps that run locally run as Dagu's OS user and can read the key, as RFC
  025 states for tokens. Moving every run to workers does not bind DAG
  authors: a worker's labels are not bound to its certificate, and a step
  runs as the worker's user and can read the worker's credential, so it can
  claim another DAG's run and get its token. A server and its workers are
  therefore one trust domain, and separate teams need separate servers. The
  UI and the setup output say so (see [CLI, API, and UI](#cli-api-and-ui)).
- **With the peer token, every worker is trusted with every identity that
  its coordinator can mint.** All workers and the server share that
  credential, so a compromised worker can start any DAG, be given the run,
  and get its tokens. The same holds for an inline spec in any namespace,
  or with any workspace label. A coordinator that accepts calls without a
  credential trusts everyone who reaches its port: such a caller gets no
  token itself, but can dispatch a DAG to a worker that does. Identities
  with workers need `coordinator.require_token: true`, or own certificates
  with `peer.client_ca_file`. Then every holder of a certificate from that
  CA is trusted like a worker on the peer token, so the CA should sign for
  Dagu only.
- **With a worker certificate (Spec 108), a worker gets tokens only for
  the runs that it holds** and for the child runs that those call by a name
  spelled out in the DAG. It cannot start a run to get an identity. It can
  claim any waiting run, though: a certificate binds neither the worker's
  ID nor its labels, so `worker_selector` keeps no run from a compromised
  worker.
- **Who writes the file controls its `sub`.** Through the UI, the API, git
  sync, or the file system. A namespace role covers every DAG in the
  namespace, which is why `namespace` scope costs little against people.
- **Naming a target grants nothing.** An inline role, project, or Vault
  role is reached only if its trust names the DAG's `sub`. A namespace
  manager no longer sees every target in one place; node status and the
  cloud's audit log record each use.
- **Parameters cross into child runs.** A child DAG's steps take the
  child's `sub`, so a role pinned to a child DAG trusts its callers'
  parameters. The `root_dag` claim lets a policy also pin the caller.
- **Dagu Cloud is in the verification path of AWS and Azure.** It cannot
  sign, but a compromised Dagu Cloud could publish a key of its own for the
  server's issuer. The upload check detects a changed set. Google Cloud and
  Vault hold the keys themselves, which keeps Dagu Cloud out.
- **The workspace's license key does not let its holder sign as a server.**
  Replacing a server's keys takes one of its private keys, or an owner of the
  workspace. Two things remain. Whoever has the license key can activate with a
  server's ID and so cut that server off from Dagu Cloud until it activates
  again, though its published keys stay. And they can upload keys first for an
  ID that has none yet; the real server is then refused, and says so.

### Keys and tokens

- The private key is encrypted at rest with the connection encryption key,
  in files of mode `0o600`. It never leaves the data directory.
- Token files are `0o600` in a `0o700` directory for one attempt, deleted
  when it ends. Secret providers keep tokens in memory only.
- Tokens never enter run status, outputs, events, audit entries, API
  responses, or Dagu's logs. Each value is masked in the step's logs. The
  denial line holds claims, never a token. Credentials that a tool trades a
  token for inside the step are not known to Dagu and are not masked.
- Every token has a unique `jti`. Verifiers that track `jti` refuse
  replays. A 15-minute `exp` bounds a replay elsewhere.
- **Clock skew.** `nbf` is 60 seconds early for verifiers that run behind.
  Workers never set a time: the coordinator signs and returns a relative
  lifetime.

## Verification and acceptance criteria

1. An `aws` step uploads to S3 with no AWS key on the host.
2. A `gcp` step runs `bq load` against a provider with an uploaded JWKS,
   from a server with no inbound access.
3. A `vault` step reads a secret with the Vault token Dagu got, and the
   token is revoked after the step.
4. A trust policy on `dag:deploy-prod` refuses an inline run named
   `deploy-prod`, a library DAG of that name, and the same DAG on another
   server.
5. A step on a worker gets a token whose claims match the coordinator's
   records. A request for a step that neither names nor inherits the
   identity, or for a finished attempt, fails with `PermissionDenied`.
6. A step that runs for 40 minutes keeps working. Its file is replaced
   about every 10 minutes, or every 4 for `azure`.
7. After the step ends, by success, failure, or cancel, its directory is
   gone.
8. No token appears in run status, outputs, events, audit entries, or API
   responses, and a step that prints its token logs a masked value.
9. Rotation with `--activate` keeps every verifier working when the new key
   was uploaded first. A retired key leaves the JWKS after 20 minutes.
10. An undecryptable key set fails the step and leaves the files as they
    were.
11. The upload check logs an error when Dagu Cloud serves a key the server
    does not have.
12. An `azure` step reads a blob with Azure's client library, with no client
    secret on the host.
13. Applying `dagu identity setup`'s Terraform, CLI, or CloudFormation
    output for each provider makes criteria 1, 2, 3, and 12 pass without
    hand edits.
14. A DAG-level `aws` identity serves a `run` step, `s3.upload`, and an
    `aws` secret, and not an `agent.run` step that names none.
15. A server that is not connected to Dagu Cloud refuses a run with an
    identity before its first step, and says how to connect it.
16. A denied `aws` step's log ends with its `iss`, `sub`, and `aud`.
17. Someone with the workspace's license key who activates with a server's ID
    cannot replace its published keys. The server itself rotates its keys
    without help, also after uploads that failed.

## Alternatives considered

- **Dagu Cloud signs every token.** Each step attempt would need Dagu
  Cloud online, against RFC 002's goal 5, and Dagu Cloud would hold the
  power to mint for every server.
- **One issuer per Dagu Cloud workspace.** Servers would share a signing
  key, or Dagu Cloud would accept tokens from any server of the workspace.
  Either way a compromised server could mint as any other.
- **Static keys in connections or secrets.** The status quo. Keys last
  until revoked, work from anywhere, and Google's default organization
  policy refuses to create them.
- **Required connection records.** A namespace manager would see every
  target in one place, but the trust policy already decides who gets in,
  and each new role would need a record before a DAG could use it.
- **A token endpoint the step calls with any audience,** as GitHub Actions
  offers. `oidc` with an inline audience gives the same reach, and
  relying parties pin `sub`. An endpoint would add a process listener for
  no gain.
- **More issuers than Dagu Cloud.** Until 2026-12-23, the design had two
  more: the server itself, which served the documents at
  `<public_url>/oidc`, and a static copy, such as one on S3, that `dagu
  identity export` wrote. A server chose its issuer at its first token
  and pinned it, a setting could name another, and `dagu identity issuer
  set` changed it. With them, a server without Dagu Cloud could use
  every provider, and AWS and Azure did not depend on Dagu Cloud. They
  also brought a choice, a pin, and ways for a trust to break that every
  user would have to learn. Either can be added later.
- **A link that opens the AWS console with the stack filled in.**
  CloudFormation takes a template from a link only when the template is in
  S3, so the Dagu project would have to publish each version of it in a
  public bucket. The script creates the same stack, and checks the account.
- **The DAG name in `sub`, and automatic rotation.** See [Tokens](#tokens)
  and [Key rotation](#key-rotation).

## Open questions

1. **Key custody.** A signer under another OS user, or a cloud KMS key, so
   local steps cannot read the private key. That would make `sub`
   conditions hold in local mode.
2. **Activation delay.** How long Dagu Cloud should publish a `next` key
   before `--activate` is allowed, given verifiers' JWKS caches. One hour is
   the proposal.
3. **AWS session tags.** Adding `https://aws.amazon.com/tags` with the
   namespace, DAG, and run, so IAM policies and CloudTrail see them as
   principal tags.
4. **Moving to another workspace.** What happens to a server's issuer when it
   moves to another Dagu Cloud workspace.
5. **`foreach` bodies** and containers on remote Docker hosts.
