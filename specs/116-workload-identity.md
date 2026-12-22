# Spec 116: Workload Identity

## Status

Not implemented.

The behavior is behind the undocumented switch
`experimental_workload_identity`, off by default. With the switch off,
`dagu identity` answers as a command that does not exist, and the paths of
[Serving](#serving) and the [Identity API](#identity-api) are not found.
Implemented so far, with the switch on:

- [Issuer](#issuer), its [documents](#documents), and
  [Key Rotation](#key-rotation), with the upload to [Dagu Cloud](#dagu-cloud)
- [CLI](#cli) and [Identity API](#identity-api)
- [Identity Connections](#identity-connections). No step gets a token yet.

Behavior lands in parts, tracked in #5443. Each part that implements a
section of this spec updates this status and adds conformance tests for what
the binary shows.

## Scope

This spec defines:

- the server's signing keys, their storage, and their rotation
- the claims of an identity token, and its subject
- the issuer, how it is chosen, and how it is pinned
- the public documents by which verifiers learn the keys, and how Dagu Cloud
  gets them
- the commands and the API by which an admin sees and changes these
- the connections that hold the target of an identity, and what may use them

This spec does not define:

- how a cloud provider, or any other verifier, trades a token for its own
  credentials
- how another system's token is accepted by Dagu

## Goal

A step reaches a cloud with a token that lasts minutes, and the server keeps
no long-lived cloud key. A trust policy can allow one server, one namespace,
or one DAG, and it keeps working until an admin changes the server's issuer
or keys.

## Related Specs

- [RFC 043: Workload Identity](../rfcs/043-workload-identity.md) gives the
  design and its reasons.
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
| `iss` | The pinned [issuer](#issuer) |
| `sub` | The [subject](#subject) |
| `aud` | The identity's audience, one string |
| `iat` | When the token was minted |
| `nbf` | 60 seconds before `iat` |
| `exp` | 15 minutes after `iat` |
| `jti` | A new UUID v7 |
| `server_id` | The server ID |
| `namespace` | The run's namespace, as in the subject |
| `dag`, `dag_source` | The DAG's path and source, as in the subject of scope `dag` |
| `run_id`, `attempt_id` | The run and its attempt |
| `root_dag`, `root_run_id` | The root run's DAG, as `<source>:<path>`, and its ID. They are those of the run itself unless it is a child run |
| `step`, `step_retry` | The step's name and retry count. They are `""` and `0` for a secret |
| `identity` | The connection's name, or the provider of an inline identity |

- The claims come from the records of the run, never from a value that a
  step or a worker sends.
- `root_dag` holds the source, so a policy that pins a root DAG does not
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
  DAG's workspace, or `default` for a DAG without one.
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

### Issuer

A server has one issuer, which every trust policy names.

| Issuer | URL |
| --- | --- |
| Dagu Cloud | `<license.cloud_url>/oidc/servers/<server-id>` |
| The server | `<public_url>/oidc` |
| A static copy of the documents | Any other URL |

- Every issuer is an HTTPS URL without user, query, and fragment: clouds
  refuse another scheme, and every token shows its issuer. A setting that
  gives another URL is refused.
- `identity.issuer` is `cloud`, `server`, or a URL. A trailing `/` of a URL
  is dropped.
- The first mint chooses the issuer and pins it, in `identity/issuer` of the
  data directory. The first of these that applies wins:
  1. `identity.issuer`. `cloud` needs a server that is
     [connected to Dagu Cloud](#dagu-cloud), and `server` needs a
     `public_url` that gives an issuer.
  2. Dagu Cloud, when the server is connected to it.
  3. The server, when `public_url` gives an issuer.
- When none applies, the mint fails and names
  `dagu identity export --issuer <url>`, which pins a URL.
- When Dagu cannot tell whether the server is connected to Dagu Cloud, the
  mint fails and pins nothing.
- A pinned issuer stays: a license or a `public_url` that is added, changed,
  or removed later does not move it. Only an explicit command replaces it.
- When `identity.issuer` differs from the pinned issuer, every mint fails
  with an error that names both, and the pin stays.
- When several processes pin at once, all use the first issuer stored.

#### Documents

The public documents hold the keys that are [published](#signing-key) at the
time, and never a private key.

- `<issuer>/.well-known/openid-configuration`, the discovery document, holds:

| Field | Value |
| --- | --- |
| `issuer` | The issuer |
| `jwks_uri` | `<issuer>/jwks.json` |
| `id_token_signing_alg_values_supported` | `["RS256"]` |
| `response_types_supported` | `["id_token"]` |
| `subject_types_supported` | `["public"]` |
| `claims_supported` | The name of each claim in [Tokens](#tokens) |

- `<issuer>/jwks.json` is a JSON Web Key Set (RFC 7517). Each key has `kty`,
  `use: "sig"`, `alg: "RS256"`, `kid`, `n`, and `e`.
- The PEM form has one `PUBLIC KEY` block per key, for verifiers that take
  keys instead of a URL.

#### Serving

The server serves both documents at `<base_path>/oidc`, which is its issuer
when `public_url` holds the same base path.

- They need no login, and a headless server serves them too.
- The discovery document names the server's issuer, whoever publishes the
  keys there. It is not found while the server has no issuer.
- The JWKS is not found before the first key exists. A request creates
  nothing.
- Both are answered from memory. A key or an issuer that another process
  stored appears within one minute, and a rotation by the server at once.
- When the key set cannot be read, the last keys that were read stay
  published. The answer is 503 when there are none.
- A verifier may cache them for five minutes.

#### Dagu Cloud

Dagu Cloud serves the documents of a server whose issuer it is. The server
sends it the published keys.

- A server is connected to Dagu Cloud when its license is an activation that
  checks in there. A server with an offline license, from `license.jwt`,
  `DAGU_LICENSE`, or `DAGU_LICENSE_FILE`, never is.
- When it cannot be told, no issuer is chosen: the activation cannot be read
  or verified, the configured license key is not activated yet, or the
  activation is for another server ID.
- While the server is pinned to its Dagu Cloud issuer, it sends the published
  keys:
  - when it starts, unless Dagu Cloud last accepted the same keys for the same
    license
  - after a [rotation](#key-rotation) through the server
  - when [`GET /identity`](#identity-api) finds keys that Dagu Cloud lacks and
    that were not sent yet, as after the first token, which the process of a
    run mints
  - when a `retired` key leaves the published keys, or at the next start when
    the server did not run then
- The request holds the license ID, the server ID, and the public keys, and is
  authenticated by the license's credentials. It never holds a private key.
- A failed request is repeated, with waits that grow to five minutes, until
  Dagu Cloud accepts it. Minting never waits for it.
- A `next` key cannot be activated while Dagu Cloud lacks it: verifiers would
  refuse every token that it signs. Replacing the keys at once stays possible.
- Dagu Cloud keeps an issuer for the workspace that published keys under it
  first. When the server is connected to another workspace, Dagu Cloud refuses
  the keys. The server logs an error and does not repeat the request until the
  keys change or it starts again.
- Dagu Cloud answers what it serves. When its issuer or keys differ from the
  server's, the server logs an error, writes the audit entry
  `identity_keys_mismatch` of category `system`, and does not count the keys
  as accepted.

### Key Rotation

Rotation is never automatic. A verifier that holds uploaded keys learns of a
key only when the admin uploads it.

- **Add.** A new key joins the set as `next` and is published at once. A set
  that has a `next` key refuses another.
- **Activate.** The `next` key becomes `current`, and the old `current` key
  becomes `retired`. It is refused when the set has no `next` key, or when
  that key has been published for less than one hour, since a verifier that
  caches the keys may not know it yet.
- **Replace at once,** for a key that leaked. A new key becomes `current`,
  and every other key leaves the set, since whoever read one key could read
  them all. None of them is published again, so the tokens they signed stop
  verifying.
- A `retired` key leaves the published keys 20 minutes after it retired: the
  15 minutes of the longest token, and five minutes for clocks that differ.
  The server's own documents then leave it out without a change of the set.
  The private key is deleted when the set next changes.
- A set holds at most three keys. A fourth drops the key that retired first,
  which happens only when keys are rotated several times within 20 minutes.
- A rotation counts for the next token of every process that shares the data
  directory.

### CLI

| Command | Effect |
| --- | --- |
| `dagu identity show` | Shows the state that [`GET /identity`](#identity-api) returns |
| `dagu identity export [--issuer <url>] --out <dir>` | Writes the public documents |
| `dagu identity issuer set <cloud\|server\|url>` | Changes the pinned issuer |
| `dagu identity rotate [--activate [--now]]` | [Rotates](#key-rotation) the keys |

- No command prints a token or a private key.
- `show` and `rotate` call the server of the CLI context, which must run.
  `export` and `issuer set` work on the data directory, without a server.

`export`:

- writes `.well-known/openid-configuration`, `jwks.json`, and `keys.pem`,
  which holds the PEM form, and replaces those of an earlier export
- creates the first key when there is none
- with `--issuer`, pins that issuer when none is pinned, and fails when
  another one is pinned
- without `--issuer`, uses the pinned issuer, or the one that the next token
  would pin. It pins nothing

`issuer set`:

- refuses an issuer that no token could name: `cloud` on a server that is not
  [connected to Dagu Cloud](#dagu-cloud), `server` without a `public_url` that gives an issuer, and one that
  `identity.issuer` contradicts
- names, when another issuer is pinned, both issuers and the trusts that stop
  working, and asks to confirm
- takes effect with the next token
- with `cloud`, sends the published keys to Dagu Cloud. When that fails, the
  issuer is still changed, and the command says why Dagu Cloud lacks the keys

`rotate`:

- adds a `next` key without a flag, and activates it with `--activate`
- with `--activate --now`, replaces every key at once. It first says that
  tokens already signed stop verifying, and that a running step fails until
  its token is replaced, and asks to confirm
- refuses `--now` without `--activate`

A command that asks to confirm changes nothing without a terminal, unless
`--yes` is set.

### Identity API

Both endpoints need the admin role, and return the same state:

| Endpoint | Effect |
| --- | --- |
| `GET /identity` | Changes no key and no issuer |
| `POST /identity/rotate` | [Rotates](#key-rotation) the keys, with `activate` and `now` as the flags of `dagu identity rotate`. It is recorded in the audit log |

| Field | Value |
| --- | --- |
| `serverId` | The server ID |
| `issuer` | The pinned issuer, or the one that the next token would pin. Absent when there is none |
| `issuerSource` | Who publishes the keys at the issuer: `cloud`, `server`, or `static` for the admin |
| `issuerPinned` | Whether the issuer is pinned |
| `keys` | The published keys, each with `kid`, `state`, and `createdAt`. A `next` key has `activatableAt`, and a `retired` one `retiredAt` |
| `cloudUpload` | How the published keys stand at [Dagu Cloud](#dagu-cloud): `acknowledgedAt`, when it accepted them, or `error`, why the last upload failed. With neither, the upload is under way. Absent unless the server is pinned to its Dagu Cloud issuer |
| `error` | Why the server signs no token now, such as an `identity.issuer` that differs from the pinned issuer |
| `trustBoundary` | The trust boundary, as a sentence |

- A rotation that the key set does not allow answers 409, as does one before
  the first key exists. `now` without `activate` answers 400.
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

- Only the key `identity` may name an identity connection, and it may name no
  other connection. A DAG that breaks either rule fails admission with an
  error that names the connection.
- `with.connection`, mail, the `connection` secret provider, `mcp_servers`, and
  model steps refuse an identity connection.
- No request returns a token for one. A worker that asks the coordinator for
  its token is refused.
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
- The roles are those of Spec 107. Creating or changing an identity connection
  needs manager or above.
