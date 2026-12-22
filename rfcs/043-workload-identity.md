# RFC 043: Workload Identity

- **Status:** Proposed
- **Date:** 2026-12-22
- **Builds on:** [RFC 025](025-connections.md) (connections), Spec 103
  (step secrets), Spec 107 (connections), and Spec 102 (namespaces)
- **Amends:** [RFC 002](002-dagu-cloud-connector.md) (goal 5)
- **Affected areas:** `connection` (identity providers and records), a new
  `connection/identity` (signing key, tokens, discovery documents),
  `persis/file` (key store), `spec` and `ir` (the step key `identity`),
  `runtime` (token files, environment, refresh), `runtime/agent` (local
  signer), `service/coordinator` and `service/worker` (token RPC), `proto`,
  `service/frontend` (discovery routes, connections API and UI),
  `cloudconn` (key upload), `cmd` (`dagu identity`), `api/v1`, `ui`,
  `specs`, `conformance`, `docs`, and Dagu Cloud (key upload and discovery
  endpoints)

## Summary

Let a step reach AWS, Google Cloud, or Vault with a token that lasts
minutes, and keep no long-lived cloud key on the server. GitHub Actions
gives its hosted runners this through OIDC. This RFC gives it to
self-hosted Dagu servers.

Each server signs its own tokens with a key that never leaves it. A token
names the server, the namespace, and the DAG of one step attempt. The
cloud provider checks the signature against the server's public keys and
trades the token for its own short-lived credentials. Minting is local:
no token needs Dagu Cloud.

A step asks for an identity with the key `identity`, which names a
connection of a new provider: `aws`, `gcp`, `azure`, `vault`, or `oidc`.
Dagu writes the token to a file and sets the variables that the cloud's
own CLIs and SDKs read, so tools work unchanged.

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
   served by the server, copied to static hosting, or hosted by Dagu Cloud
```

## Problem statement

- **Steps hold long-lived cloud keys.** A step that writes to S3 or
  BigQuery needs an AWS access key or a Google service-account key in
  `.env`, a secret, or the Dagu user's home directory. The key works from
  anywhere until someone revokes it, and every step of the server can
  read it.
- **The `vault` secret provider needs a Vault token in the config**
  (`secrets.vault.token`, `internal/secret/providers/vault.go:153`). The
  `aws` and `gcp` secret providers use the Dagu process's ambient
  credentials, which outside a cloud are long-lived keys.
- **Google blocks the key route.** New Google Cloud organizations enforce
  `iam.disableServiceAccountKeyCreation` by default. A factory or branch
  server then has no supported way to reach BigQuery.
- **Audit logs name the key, not the run.** CloudTrail shows the IAM user
  of the key. Nothing ties a call to the DAG run that made it.
- **Connections cover OAuth only.** RFC 025's connections hold a user's
  OAuth grant. No connection proves who the server is.

## Goals

1. A step gets cloud credentials without any long-lived cloud secret on
   the server or its workers.
2. A trust policy can allow one server, one namespace, or one DAG.
3. The AWS CLI and SDKs, `gcloud`, `bq`, Google's and Azure's client
   libraries, and the Vault CLI work in the step without Dagu-specific
   code.
4. Minting needs no network call. A server without Dagu Cloud, or without
   internet access, can use Google Cloud and Vault.
5. Cloud audit logs name the server, the DAG, and, on AWS, the run.
6. DAGs that use no identity behave as before.

## Non-goals

- **Inbound workload identity.** Another system's OIDC token accepted by
  Dagu's API stays a non-goal, as in [RFC 036](036-service-accounts.md).
- **Steps that run elsewhere.** `ssh` steps, `kubernetes.run`, and remote
  nodes run their command on another host, where Dagu writes no file. They
  refuse `identity`.

## Guarantees

Promised:

- The private signing key never leaves the data directory. Workers, Dagu
  Cloud, and steps on workers never receive it.
- A token is minted only for a step that names the identity, of a run
  whose DAG declares it, in the namespace that owns the connection.
- `sub` is derived from the run's records, never from a value the step or
  a worker sends.
- A token lasts at most 15 minutes. Its file exists only while its step
  attempt runs.
- A token is never stored in run status, outputs, events, or audit
  entries, and its value is masked in step logs.

Not promised:

- **Protection from the server's admin, or from DAG authors on a server
  that runs steps locally.** Both can read the key. See
  [Trust boundary](#trust-boundary).
- **Short life of the cloud's credentials.** The cloud decides how long
  the credentials it trades for a token last.

## Design

### Signing key

- On first use, Dagu generates a 2048-bit RSA key and signs with RS256.
  Microsoft Entra ID accepts only RS256 from an outside issuer, and AWS
  STS, Google STS, and Vault accept it too, so one algorithm serves every
  provider. Each published key has `"use": "sig"`, which Entra requires.
- The key set is stored in `<data_dir>/identity/`, created with mode
  `0o700`, its files `0o600`. Private keys are encrypted with
  `internal/cmn/crypto`, with the key that encrypts connection secrets
  (`DAGU_ENCRYPTION_KEY` or `<data_dir>/auth/encryption_key`).
- Creation uses an exclusive write, as the peer CA does
  ([RFC 029](029-built-in-peer-tls.md)), so processes that share the data
  directory share one key set.
- Each key has a `kid`, its JWK thumbprint (RFC 7638), and a state:
  `next`, `current`, or `retired`. Only `current` signs.
- A key set that exists but cannot be decrypted fails every mint. Dagu
  never replaces it on its own: a new key breaks every verifier that holds
  the old one.
- The server ID is the one in `<data_dir>/license/server_id`
  (`internal/license/serverid.go`), a UUID that exists with or without
  Dagu Cloud.

### Tokens

| Claim | Value |
| --- | --- |
| `iss` | `identity.issuer` |
| `sub` | `server:<server-id>:namespace:<namespace>:<source>:<path>` |
| `aud` | The connection's audience |
| `iat`, `nbf` | Now, and 60 seconds before it, for verifiers whose clock runs behind |
| `exp` | 15 minutes after `iat` |
| `jti` | A new UUID v7 per token |
| `server_id`, `namespace`, `dag` | The parts of `sub` |
| `dag_source` | `dag`, `library`, `inline`, or `test` |
| `run_id`, `attempt_id` | The run and its attempt |
| `root_dag`, `root_run_id` | The root run, which differs for a child run |
| `step`, `step_retry` | The step's name and its retry count |
| `connection` | The identity connection's name |

**`sub`.** The parts:

- `<namespace>` is the run's namespace. While namespaces are off, it is
  the DAG's workspace, or `default` for a DAG without one. `default` is the
  name v3.0 gives that namespace (Spec 102), so trust policies survive the
  migration. A namespace name never changes.
- `<source>` and `<path>` say where the step's code came from:

| `<source>` | `<path>` | When |
| --- | --- | --- |
| `dag` | The file's path in the namespace's DAG directory, without extension: `nightly-backup`, or `etl/daily` | The run's DAG file is in that directory |
| `library` | The file's path in the library | A library DAG, in the namespace that runs it |
| `inline` | The DAG's name | A run from an inline spec, an unsaved draft, or a file outside both directories |
| `test` | The connection's name | `dagu connection test` |

Reasons for this form:

- **Labeled segments** read in a trust policy without a key, as GitHub's
  `repo:<owner>/<repo>:ref:<ref>` does.
- **No segment can hold `:`.** Server IDs are UUIDs, namespace names hold
  `[A-Za-z0-9_-]`, and DAG names `[a-zA-Z0-9_.-]`. A step whose DAG path
  holds another character gets no token. A pattern such as
  `server:<id>:namespace:ops:*` therefore matches only that namespace.
- **The server ID is in `sub`.** A Google workload identity pool and a
  Vault JWT mount may trust several issuers, and their subjects share one
  space. Without the server ID, server A's `dag:deploy` would be server B's.
- **The file path, not the DAG name.** The `name` key, the inline spec
  API's `name` field (`executeDAGRunFromSpec`), and a local DAG in another
  file can each produce any name. Paths in the DAG directory are unique,
  and only who can write that file controls what runs under its `sub`.
  The steps of a local DAG take the path of the file that defines it.
- **Separate `library`, `inline`, and `test`.** A policy that allows
  `dag:deploy-prod` never matches an inline run named `deploy-prod`, a
  library DAG, or a connection test.

Google limits `google.subject` to 127 bytes, which a 64-character
namespace and a 40-character DAG name exceed. A `gcp` step whose `sub` is
longer fails admission, naming the limit. Renaming or moving a DAG file
changes its `sub`.

### Issuer and discovery

`identity.issuer` in the server config sets the issuer. It has no default:
the issuer is in every trust policy, and changing it breaks them all.
Identity steps fail admission until it is set.

| Issuer | Set as | Who publishes the keys |
| --- | --- | --- |
| The server | `https://dagu.example.com/oidc`, under `public_url` | The server, to verifiers that reach it |
| A static copy | `https://example-oidc.s3.ap-northeast-1.amazonaws.com/osaka` | The admin, who copies `dagu identity export`'s files there |
| Dagu Cloud | `cloud`, which becomes `https://console.dagu.sh/oidc/servers/<server-id>` | Dagu Cloud, from the server's uploads |

Google and Vault also take the keys uploaded to them, so any of the three
works for them even when no verifier can reach the issuer URL.

- **Documents.** The discovery document at
  `<issuer>/.well-known/openid-configuration` names `issuer`, `jwks_uri`
  (`<issuer>/jwks.json`), `id_token_signing_alg_values_supported:
  ["RS256"]`, `response_types_supported: ["id_token"]`,
  `subject_types_supported: ["public"]`, and `claims_supported`.
- **The server serves both** at `/oidc/.well-known/openid-configuration`
  and `/oidc/jwks.json` under its base path, without authentication, from
  memory. They hold the issuer, the server ID, and public keys.
- **AWS** requires a public HTTPS issuer: IAM fetches the documents itself.
- **Azure** requires one too: Microsoft Entra ID fetches the documents
  itself.
- **Google** workload identity federation accepts an uploaded JWKS
  (`--jwk-json-path`), and then never fetches.
- **Vault** JWT auth accepts PEM public keys (`jwt_validation_pubkeys`),
  and then never fetches.
- **One issuer per server, never per workspace.** A shared issuer would let
  a compromised server A mint a token that claims to be server B. Each
  server's issuer trusts only its own keys.
- A coordinator signs with the key set and server ID of its data
  directory. It is the same issuer as the server only when it shares that
  directory, as it must already to serve connections.

### Key rotation

1. `dagu identity rotate` adds a `next` key. It is published at once: the
   server serves it, Dagu Cloud receives it, and `dagu identity export`
   writes it.
2. The admin uploads the new JWKS or PEM file to each verifier that holds
   uploaded keys.
3. `dagu identity rotate --activate` makes the `next` key `current`. The
   old key becomes `retired`.
4. A retired key stays in the JWKS for 20 minutes, the longest token
   lifetime plus five minutes of skew. Then its private key is deleted and
   it leaves the published set.

Rotation is never automatic. A verifier with uploaded keys learns of a new
key only when the admin uploads it, so an automatic switch would break it
without warning.

For a leaked key, `dagu identity rotate --activate --now` adds and
activates a key and retires the old one at once. The admin then removes the
old key from each verifier: a Dagu Cloud issuer drops it on the next
upload, which the rotation sends.

### Identity connections

An identity connection names a cloud target. It is a connection of
RFC 025: it belongs to a namespace, managers add and remove it, DAGs
declare it, and admission checks it. It holds no secret.

| Provider | Settings | Audience |
| --- | --- | --- |
| `aws` | `role_arn`, optional `region` | `sts.amazonaws.com` unless set |
| `gcp` | `pool_provider` (a workload identity pool provider's resource name), optional `service_account` and `project` | `https://iam.googleapis.com/` + `pool_provider` unless set |
| `azure` | `tenant_id`, `client_id` (an app registration or a user-assigned managed identity), optional `authority_host` | `api://AzureADTokenExchange` unless set |
| `vault` | `address`, `role`, `mount` (default `jwt`), optional `vault_namespace` and `ca_cert` | Required: the role's `bound_audiences` |
| `oidc` | None | Required |

- The metadata record has `grant: workload_identity` and an `identity`
  block with the settings, as a model connection has `model`. It has no
  app, services, scopes, bound hosts, or token state record. A new
  provider trait, `workloadIdentity`, marks the four providers
  (`internal/connection/provider.go`).
- `allow_token_export` is refused: a token reaches a step only through
  `identity`. `with.connection`, mail, and the `connection` secret
  provider refuse an identity connection, and `identity` refuses any other.
- `dagu connection test <name>` mints a token with `dag_source: test` and
  trades it at the provider: STS `GetCallerIdentity` for `aws`, an STS
  exchange for `gcp`, a client credentials exchange at Microsoft Entra ID
  for `azure`, and a login for `vault`. It reports the provider's answer,
  so an admin checks a trust policy before any DAG runs.
- The Connections page shows the issuer, the form of `sub` in the
  connection's namespace, and a trust policy snippet for the provider.

**Why a connection.** RFC 025 already gives a named, namespace-owned,
declared target with admission, worker authorization, consumer reporting,
and masking. An inline `identity: {role_arn: ...}` would rebuild each of
them. The connection also lets a namespace manager see in one place which
cloud roles the namespace's DAGs reach.

**Why a step key, not `with.connection`.** `with.connection` exists only
for actions whose executor sends HTTP requests (`mcp.call`,
`http.request`). An identity serves a whole process, and `run` steps have
no `with`. The step key `identity` works on any step whose process Dagu
starts.

### Using an identity in a step

```yaml
steps:
  - id: upload
    identity: backup-s3          # or a list: [backup-s3, vault-ops]
    run: aws s3 cp out.tar.gz s3://example-backups/
```

- `identity` takes a connection name or a list of names, at most one per
  provider. Names are literal, as all connection names are.
- Building a DAG adds each name to `ir.DAG.Connections`, with the new
  consumer `identity.<provider>`. Admission checks the name in the run's
  namespace, its provider, `identity.issuer`, and, for `gcp`, the length of
  `sub`.
- `identity` is refused in `defaults`, as Spec 103 refuses `secrets`
  there: each grant is on the step that uses it.
- It is allowed on command and script steps, steps in a `container` Dagu
  starts, `harness.run`, and `agent.run`. For `agent.run` it is a grant the
  step makes, like `tools`. The token is not a secret of the run: Spec
  103's filtering of an agent step's inputs does not apply to it, and its
  value is masked.
- It is refused on steps whose command runs on another host: `ssh`,
  `kubernetes.run`, and remote nodes.

### What a step gets

All files are in a new directory for the step attempt, created with mode
`0o700` under the system temporary directory, never under the log
directory. A step in a container gets the directory mounted read-only at
the same path.

**`aws`**

| Variable | Value |
| --- | --- |
| `AWS_WEB_IDENTITY_TOKEN_FILE` | The token file |
| `AWS_ROLE_ARN` | `role_arn` |
| `AWS_ROLE_SESSION_NAME` | `dagu-<dag>-<run-id>`, at most 64 characters |
| `AWS_REGION` | `region`, when set |

- The CLI and SDKs call `AssumeRoleWithWebIdentity` themselves, and read
  the file again on each call.
- The session name keeps the whole run ID when it can. When the name
  exceeds 64 characters, the DAG part is cut first, then the start of the
  run ID. `/` in a DAG path becomes `.`. Both use only characters AWS
  allows.
- `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, and
  `AWS_PROFILE` are removed from the step's environment, and
  `AWS_SHARED_CREDENTIALS_FILE` points to an empty file. Otherwise a static
  key of the Dagu user would win over the identity.

**`gcp`**

- Dagu writes an external account credential file:

```json
{
  "type": "external_account",
  "audience": "//iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/dagu/providers/osaka",
  "subject_token_type": "urn:ietf:params:oauth:token-type:jwt",
  "token_url": "https://sts.googleapis.com/v1/token",
  "credential_source": {"file": "<token file>", "format": {"type": "text"}}
}
```

- With `service_account`, it adds `service_account_impersonation_url`.
- `GOOGLE_APPLICATION_CREDENTIALS` and
  `CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE` point to it. Client libraries
  read the first, and `gcloud` and `bq` the second.
- `project` sets `GOOGLE_CLOUD_PROJECT` and `CLOUDSDK_CORE_PROJECT`.

**`azure`**

| Variable | Value |
| --- | --- |
| `AZURE_FEDERATED_TOKEN_FILE` | The token file |
| `AZURE_CLIENT_ID` | `client_id` |
| `AZURE_TENANT_ID` | `tenant_id` |
| `AZURE_AUTHORITY_HOST` | `authority_host`, when set |
| `AZURE_CONFIG_DIR` | A directory in the step attempt's directory |

- Azure's client libraries read these variables through
  `WorkloadIdentityCredential`, which `DefaultAzureCredential` tries.
- The Azure CLI does not read them. A step signs in with `az login
  --service-principal -u "$AZURE_CLIENT_ID" -t "$AZURE_TENANT_ID"
  --federated-token "$(cat "$AZURE_FEDERATED_TOKEN_FILE")"`. The login
  stays in `AZURE_CONFIG_DIR`, which is deleted with the attempt, never in
  the Dagu user's `~/.azure`.
- `AZURE_CLIENT_SECRET`, `AZURE_CLIENT_CERTIFICATE_PATH`,
  `AZURE_USERNAME`, and `AZURE_PASSWORD` are removed from the step's
  environment. Otherwise `DefaultAzureCredential` would use a static
  secret first.
- Entra ID matches `sub` exactly, without wildcards, and one app or
  managed identity holds at most 20 federated credentials. A trust names
  one DAG, so a namespace with many DAGs that reach Azure needs more than
  one app or managed identity.

**`vault`**

- Before the command starts, Dagu logs in at
  `<address>/v1/auth/<mount>/login` with the role and the token.
- The step gets `VAULT_ADDR`, `VAULT_TOKEN`, and, when set,
  `VAULT_NAMESPACE` and `VAULT_CACERT`.
- The Vault token is masked. Its TTL is the role's `token_ttl`. A step that
  runs longer renews it itself, as a Vault client does.
- When the step ends, Dagu revokes it with `auth/token/revoke-self`.

**`oidc`**

- `DAG_RUN_IDENTITY_TOKEN_FILE` holds the token file's path. The name
  avoids the `DAGU_` prefix, which Spec 103 strips from an agent step's
  environment.

### Token files

- A token is minted when the step attempt starts, after preconditions and
  before the command. A retry mints a new one.
- The file is replaced with an atomic rename when the token has less than
  five minutes left, so every 10 minutes. Readers never see a partial file.
- Each token minted for the step is added to the step's masker while the
  step runs, as RFC 025 masks a refreshed access token.
- When the attempt ends, by success, failure, timeout, or cancel, Dagu
  deletes the directory. A file that a crash leaves behind holds a token
  that expires within 15 minutes.
- The step's node status records the connection, `sub`, the first token's
  `jti`, and the count of tokens minted. It never records a token.

### Workers

A worker has no data directory and no key. It asks its coordinator with a
new RPC, `MintIdentityToken`.

- **Authorization** is that of `ResolveConnectionToken`: the attempt was
  dispatched to this worker, proven by its claim token or worker
  certificate.
- **Per step,** as Spec 103 fetches a step's secrets: the DAG snapshot's
  step names the identity, and neither the attempt nor the step has a final
  status.
- **Claims** come from the coordinator's records. The worker sends only
  the step name and retry count, which the coordinator checks against the
  snapshot.
- **The answer** holds the token, its lifetime in seconds, and the
  connection's settings, which hold no secret. A relative lifetime makes
  the worker's clock irrelevant, as for connection tokens.
- The worker writes the files, sets the variables, logs in to Vault, and
  refreshes through the same RPC. The coordinator never calls a cloud.
- A worker reports the consumers `identity.aws`, `identity.gcp`,
  `identity.azure`, `identity.vault`, and `identity.oidc`. A DAG with an
  identity step is dispatched only to a worker that runs its consumers, as
  Spec 107 rules.

### Dagu Cloud

Dagu Cloud hosts the discovery documents of each server whose issuer is
`cloud`. It never receives a private key and never signs.

```http
POST /api/v1/servers/identity/keys
Authorization: Bearer <heartbeat_secret>
{"license_id", "server_id", "jwks": {"keys": [<public JWK>, ...]}}

200 {"issuer": "https://console.dagu.sh/oidc/servers/<server-id>",
     "jwks": {"keys": [...]}}
```

```http
GET /oidc/servers/<server-id>/.well-known/openid-configuration
GET /oidc/servers/<server-id>/jwks.json
```

- **Channel.** The server sends the request with the license credentials
  that `cloudconn` uses for RFC 034's token requests. It is not part of
  `cloudreport`'s periodic report, whose report level may be off.
- **When.** At start, when the key set differs from the last one Dagu Cloud
  acknowledged, and after each rotation. A failure retries with backoff
  until accepted. Nothing else is periodic.
- **Check.** The answer returns the JWKS that Dagu Cloud serves. When it
  differs from the server's own, the server logs an error and writes an
  audit entry.
- **Rules.** Dagu Cloud accepts only 2048-bit RSA public keys marked
  `"use": "sig"`, at most three. It serves a server's documents while the
  server belongs to a workspace, and answers `404` once the server is
  removed or its license is revoked. That is also the way to cut off a
  lost server.

### CLI and API

| Command | Purpose |
| --- | --- |
| `dagu identity show` | Issuer, server ID, keys with `kid`, state, and age, and the Dagu Cloud upload state |
| `dagu identity export --out <dir>` | Writes `.well-known/openid-configuration`, `jwks.json`, and `keys.pem` for the configured issuer |
| `dagu identity rotate [--activate] [--now]` | [Key rotation](#key-rotation) |
| `dagu connection add aws\|gcp\|azure\|vault\|oidc <name>` | Adds an identity connection, with `--namespace` |

The REST API gains `GET /identity` for admins and accepts the new providers
in the connections API. Only admins rotate keys.

## Examples

### 1. Nightly S3 backup from an on-premises server

The server keeps no AWS access key. Its issuer is `cloud`, or a static copy
on S3.

```yaml
# ops/nightly-backup.yaml
schedule: "0 2 * * *"
steps:
  - id: dump
    run: pg_dump -Fc app > /backup/app.dump
  - id: upload
    identity: backup-s3
    run: aws s3 cp /backup/app.dump s3://example-backups/app/$(date +%F).dump
```

```sh
dagu connection add aws backup-s3 --namespace ops \
  --role-arn arn:aws:iam::111122223333:role/dagu-backup --region ap-northeast-1
```

One-time AWS setup: an IAM OIDC provider for the issuer with client ID
`sts.amazonaws.com`, and this trust policy on the role. Its permissions
policy allows `s3:PutObject` on the bucket.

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

### 2. Factory servers sending data to BigQuery

Each factory runs its own Dagu server on the plant network. None is
reachable from the internet, and the organization blocks service-account
keys. Each server's `identity.issuer` is its own URL, such as
`https://dagu-osaka.plant.example/oidc`.

```yaml
# plant/ship-readings.yaml, the same file on every server
schedule: "*/15 * * * *"
steps:
  - id: load
    identity: bigquery
    run: bq load --source_format=CSV plant.readings ./out/readings.csv
```

```sh
dagu identity export --out ./oidc        # on each server
dagu connection add gcp bigquery --namespace plant --project example-plant \
  --pool-provider projects/123456789/locations/global/workloadIdentityPools/dagu/providers/osaka
```

One-time Google Cloud setup: a pool `dagu`, and per server an OIDC
provider with the server's keys uploaded.

```sh
gcloud iam workload-identity-pools providers create-oidc osaka \
  --location=global --workload-identity-pool=dagu \
  --issuer-uri="https://dagu-osaka.plant.example/oidc" \
  --jwk-json-path=./oidc/jwks.json \
  --attribute-mapping="google.subject=assertion.sub"
```

Each server's principal gets `roles/bigquery.dataEditor` on the dataset and
`roles/bigquery.jobUser` on the project:

```text
principal://iam.googleapis.com/projects/123456789/locations/global/workloadIdentityPools/dagu/subject/server:<server-id>:namespace:plant:dag:ship-readings
```

Google never fetches anything from the plant. A principal per server keeps
one plant from writing as another.

### 3. A production deploy role for one DAG

```yaml
# release/deploy-prod.yaml
steps:
  - id: deploy
    identity: deploy-prod
    run: aws ecs update-service --cluster prod --service api --force-new-deployment
```

The role's trust policy allows exactly
`server:<server-id>:namespace:release:dag:deploy-prod`, as in example 1.

- An inline run named `deploy-prod`, a library DAG, or a DAG in another
  namespace gets another `sub`, and STS refuses it.
- Namespace roles cover every DAG of the namespace (Spec 102). Whoever has
  `developer` in `release` can change `deploy-prod.yaml`. Keep the release
  DAGs in a namespace of their own.
- The condition protects against other DAG authors only when steps run on
  workers. On a server that runs steps locally, any DAG author can read the
  signing key. The server's admin can always mint any `sub`.

### 4. A read-only role for an AI agent step

```yaml
# ops/etl-triage.yaml
steps:
  - id: triage
    identity: aws-readonly
    action: harness.run
    with:
      provider: claude
      prompt: Find why last night's ETL failed. Read the CloudWatch logs of the etl-* functions.
```

The role `aws-readonly` allows `logs:FilterLogEvents` and
`logs:GetLogEvents`, and its trust policy allows only
`...:namespace:ops:dag:etl-triage`. The agent can read logs and nothing
else. Other steps of the DAG get no AWS credentials. A token that leaks
from the step expires within 15 minutes. The credentials the CLI traded it
for last the role's session duration, one hour by default, so the role's
permissions, not the expiry, bound a leak.

### Audit

- **CloudTrail** records `sub` on `AssumeRoleWithWebIdentity`, and the
  session name in the ARN of every later call:
  `arn:aws:sts::111122223333:assumed-role/dagu-backup/dagu-nightly-backup-01JFX3...`.
  The run ID leads to the run in Dagu.
- **Google Cloud audit logs** name the principal, whose subject is `sub`:
  the server, the namespace, and the DAG. The step's node status records
  `sub` and the time, which find the run.
- **Vault** audit logs record the login with the role and the token's
  claims as metadata.

## Amendments

**RFC 002.** Goal 5 gains a second exception:

> A step whose identity's issuer is Dagu Cloud ([RFC 043](043-workload-identity.md))
> needs no call to Dagu Cloud, but its cloud provider fetches the server's
> keys from Dagu Cloud. While Dagu Cloud cannot serve them, the provider may
> refuse the token.

## Failure behavior

| Situation | Behavior |
| --- | --- |
| `identity.issuer` not set | The run fails admission, naming the setting |
| Unknown connection, or one of another provider | The run fails admission, naming the connection |
| `gcp` with a `sub` over 127 bytes | The run fails admission, naming the limit |
| Key set cannot be decrypted | The step fails before its command. The key set is not replaced |
| Trust policy refuses the token | The tool fails with the provider's error. `dagu connection test` shows the same |
| Vault login fails | The step fails before its command, with Vault's error. The retry policy applies |
| Coordinator unreachable at a refresh | The file keeps its token until it expires, and the worker retries. Calls after expiry fail in the tool |
| Dagu Cloud unreachable from the server | Uploads retry. Minting is unaffected. Verifiers keep the last published keys |
| Dagu Cloud unreachable from the provider | The provider may refuse new tokens until it can fetch the keys |
| Server removed from its workspace | Dagu Cloud answers `404`, and AWS refuses every new token |
| No worker runs the identity consumers | The run waits or fails, saying the workers must be upgraded |

## Performance

- **Per step attempt.** One RS256 signature, about a millisecond, and two
  or three small file writes. A worker makes one RPC. Nothing happens for
  steps without `identity`.
- **While a step runs.** One signature and one file write every 10
  minutes. It stops when the attempt ends.
- **At the expected load.** At one run per second, each with an identity
  step, that is one signature per second on the signing process.
- **Bytes.** A token is about 800 bytes. Node status grows by about 200
  bytes per step that uses an identity: 20 MB a day at 100,000 such steps.
  Nothing grows with stored runs or DAGs.
- **Dagu Cloud.** No call per token. One upload at start when keys changed,
  and one per rotation.
- **Discovery routes.** Two small documents served from memory. No file
  read per request.
- **Idle cost.** None. No ticker, watcher, or scan. No index change and no
  migration.

## Compatibility and rollout

New and opt-in. A DAG without `identity` and a server without
`identity.issuer` behave as before.

- An older binary refuses a DAG with `identity` as an unknown key, and
  serves no connection of the new providers, as for any unknown provider.
- A worker older than its coordinator does not report the new consumers,
  so identity DAGs are not dispatched to it.
- A downgrade leaves the key set unused. Upgrading again uses it.
- Copying a data directory copies its server ID and keys: the copy is the
  same issuer.

Everything ships in one release: the key set, minting, all five
providers, the worker RPC, `dagu identity`, the discovery routes, and
`identity.issuer: cloud`. Dagu Cloud's key upload and discovery endpoints
deploy before that release, so every issuer works from its first day.

The behavior goes into a new spec, which Spec 107 links for identity
connections.

## Security

### Trust boundary

- **The server asserts every claim.** The DAG path, the namespace, and the
  run ID are what the server says. A verifier can check only that the
  server signed them.
- **Pin the issuer.** A trust policy must name the issuer, which is the
  server. Everything else in the token comes from that server.
- **The admin can mint anything.** An admin can change any DAG, and anyone
  with the data directory and the encryption key can sign any `sub`.
- **So can local steps.** Steps that run locally run as Dagu's OS user and
  can read the key, as RFC 025 states for tokens. Only when every run goes
  to workers do `sub` conditions bind DAG authors. A worker receives only
  the tokens of the steps dispatched to it.
- **Who writes the file controls its `sub`.** Through the UI, the API, git
  sync, or the file system. A namespace role covers every DAG in the
  namespace.
- **Parameters cross into child runs.** A child DAG's steps take the
  child's `sub`. A DAG that may call it can pass parameters that its steps
  use, so a role pinned to a child DAG trusts its callers' parameters. The
  `root_dag` claim lets a policy also pin the caller.
- **A Dagu Cloud issuer puts Dagu Cloud in the verification path.** It
  cannot sign, but a compromised Dagu Cloud could publish a key of its own
  for the server's issuer. The upload check detects a changed set. A static
  copy or uploaded keys keep Dagu Cloud out.

### Keys and tokens

- The private key is encrypted at rest with the connection encryption key,
  in files of mode `0o600`. It never leaves the data directory.
- Token files are `0o600` in a `0o700` directory for one attempt, deleted
  when it ends.
- Tokens never enter run status, outputs, events, audit entries, or Dagu's
  logs. Each value is masked in the step's logs. Credentials that a tool
  trades a token for inside the step are not known to Dagu and are not
  masked.
- `aud` is fixed by the connection. A step cannot ask for a token for
  another audience.
- Every token has a unique `jti`. Verifiers that track `jti` refuse
  replays. A 15-minute `exp` bounds a replay elsewhere.
- **Clock skew.** `nbf` is 60 seconds early for verifiers that run behind.
  Workers never set a time: the coordinator signs and returns a relative
  lifetime.

## Verification and acceptance criteria

1. An `aws` step uploads to S3 with no AWS key on the host, through a
   Dagu Cloud issuer and through a static copy on S3.
2. A `gcp` step runs `bq load` against a provider with an uploaded JWKS,
   from a server with no inbound access.
3. A `vault` step reads a secret with the Vault token Dagu got, and the
   token is revoked after the step.
4. A trust policy on `dag:deploy-prod` refuses an inline run named
   `deploy-prod`, a library DAG of that name, and the same DAG on another
   server.
5. A step on a worker gets a token whose claims match the coordinator's
   records. A request for a step that does not name the identity, or for a
   finished attempt, fails with `PermissionDenied`.
6. A step that runs for 40 minutes keeps working. Its file is replaced
   about every 10 minutes.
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
12. An `azure` step reads a blob with Azure's client library through a
    Dagu Cloud issuer, with no client secret on the host.

## Alternatives considered

- **Dagu Cloud signs every token.** Each step attempt would need Dagu
  Cloud online, against RFC 002's goal 5, and Dagu Cloud would hold the
  power to mint for every server. Local signing keeps runs local-first and
  limits Dagu Cloud to hosting public keys, which a static copy can replace.
- **One issuer per Dagu Cloud workspace.** Servers would share a signing
  key, or Dagu Cloud would accept tokens from any server of the workspace.
  Either way a compromised server could mint as any other.
- **Static keys in connections or secrets.** The status quo. Keys last
  until revoked, work from anywhere, and Google's default organization
  policy refuses to create them.
- **A token endpoint the step calls with any audience,** as GitHub Actions
  offers. A step could then mint tokens for any verifier. A fixed audience
  per connection lets a manager decide which verifiers a namespace's DAGs
  reach.
- **An inline `identity` block, the DAG name in `sub`, and automatic
  rotation.** See [Identity connections](#identity-connections),
  [Tokens](#tokens), and [Key rotation](#key-rotation).

## Open questions

1. **Key custody.** A signer under another OS user, or a cloud KMS key, so
   local steps cannot read the private key. That would make `sub`
   conditions hold in local mode.
2. **Activation delay.** How long a Dagu Cloud or self-served issuer should
   publish a `next` key before `--activate` is allowed, given verifiers'
   JWKS caches. One hour is the proposal.
3. **AWS session tags.** Adding `https://aws.amazon.com/tags` with the
   namespace, DAG, and run, so IAM policies and CloudTrail see them as
   principal tags.
4. **Dagu Cloud plans.** Whether hosted discovery needs a plan, and what
   happens to a server's issuer when it moves to another workspace.
5. **Secret providers.** Whether the `aws`, `gcp`, and `vault` secret
   providers take an identity connection, which would remove
   `secrets.vault.token` and ambient keys from the server.
6. **`foreach` bodies** and containers on remote Docker hosts.
