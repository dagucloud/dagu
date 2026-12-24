# Spec 108: Peer Transport and Worker Invites

## Status

Partially implemented. Implemented: the unset default of `peer.insecure`,
[Client Transport](#client-transport), the
[Start Line](#start-line), the
[Per Coordinator](#per-coordinator) line, the warnings of
[Ignored Settings](#ignored-settings),
[Bring Your Own Certificates](#bring-your-own-certificates), the
[Peer CA](#peer-ca) and the
[Published CA Certificate](#published-ca-certificate), the rows of
[Configuration Conflicts](#configuration-conflicts) for `peer.ca_cert_file`
and `peer.ca_key_file`, [`dagu peer init`](#dagu-peer-init), the
[Coordinator Line](#coordinator-line), the
[Coordinator Certificate](#coordinator-certificate),
[One Port](#one-port), [Credentials](#credentials),
[Require TLS](#require-tls), the
[h2c Reasons](#h2c-reasons), the `connection`, `plaintextReason`,
`certificateId`, `inviteId`, and `removing` of the
[Workers List](#workers-list), `connection` and `plaintext_reason` in its
Dagu Cloud report, the [h2c Callers](#h2c-callers), the `Connection` column
and the h2c callers of the [Workers Page](#workers-page), the coordinator
call of
[Join Readiness](#join-readiness), the [Invites](#invites) and their
[Coordinator Calls](#coordinator-calls), the
[REST API](#rest-api), the
[Coordinator Side](#coordinator-side) of enrollment with the
[Worker Certificate](#worker-certificate) and its record,
[Renewal](#renewal), [Runs of a Certificate](#runs-of-a-certificate), the
coordinator side of [Revocation](#revocation) and
[Removal](#removal), the
[Worker Side](#worker-side) of enrollment, the
[Worker Files](#worker-files), the [Worker Start](#worker-start), the
[Worker Lock](#worker-lock), the [Environment](#environment) in the
heartbeat and in `GetWorkers`, the [Removed Worker](#removed-worker), the
rows of [Configuration Conflicts](#configuration-conflicts) for
`worker.invite`, the worker's [Messages](#messages),
[`dagu worker --check`](#dagu-worker---check), and
[`dagu worker invite`](#dagu-worker-invite). Clients that share a
coordinator's data directory use built-in TLS.

Behavior lands in parts, tracked in #4292. Each part that implements a
section of this spec updates this status and adds conformance tests for what
the binary shows.

Until a part lands, its keys have no effect, and peer processes connect as
they do without this spec: an unset `peer.insecure` selects h2c as `true`
does, the coordinator serves h2c, or TLS when `peer.cert_file` and
`peer.key_file` are set, and every peer authenticates with the peer token.

## Scope

This spec defines:

- the keys `peer.ca_cert_file`, `peer.ca_key_file`, `worker.invite`, and
  `coordinator.require_tls`, and the unset default of `peer.insecure`
- how a client picks its transport, and the precedence of its settings
- the chosen-transport log and the warning for an ignored TLS setting
- the peer CA, the CA certificate a coordinator publishes in its data
  directory, and `dagu peer init`
- the coordinator certificate, and TLS and h2c on one port
- `coordinator.require_tls`
- the h2c fallback: which clients fall back, when, and for how long
- the h2c reasons a client sends, and how the coordinator reports them
- invites, their kinds, and their records
- enrollment, the worker's certificate, its files, and its lock
- the expiry and renewal of worker certificates
- revocation, removal with running runs, and certificate record pruning
- join readiness
- configuration conflicts
- the start checks of bring-your-own certificates
- `dagu worker --check` and `dagu worker invite`
- the REST endpoints for invites, removal, and join readiness
- the contracts of the **Add worker** dialog and the Workers page
- the MCP action behind **Add worker**
- failure messages, and the values that never appear in output
- behavior across Dagu versions

This spec does not define:

- the meaning of `peer.cert_file`, `peer.key_file`, `peer.client_ca_file`,
  and `peer.skip_tls_verify`, which stays as it is
- the peer token itself, which stays as it is
- Web UI and API HTTPS, and the HTTP health endpoints
- reaching a coordinator behind NAT
- the default listen address of the coordinator
- binding a certificate to its worker ID, narrowing what a worker
  certificate may call, and replacing the CA (RFC 029 open questions 2 to 4)
- the Helm chart's values, and Dagu Cloud's console

## Goal

Coordinator traffic uses TLS by default wherever a process can get the CA
without a setting and the network path carries TLS. A worker on another
host joins with one copied command. **Remove** keeps that worker out.
Nothing that works today breaks on upgrade, and every failure says what is
wrong and what to do.

## Gates

| ID | State | Decision |
| --- | --- | --- |
| G1 | Closed 2026-12-01 | RFC 029 open question 1: `coordinator.require_tls` stays `false` by default in v3.0. From v3.0, a TLS file selects TLS without `peer.insecure: false`, and no client falls back to h2c when TLS fails on the network path. Before v3.0, a client that sets `peer.ca_cert_file` falls back like other clients. Every rule of this spec applies as written until v3.0 changes those two. |

## Related Specs

- [RFC 029: Built-in Peer TLS and Worker Invites](../rfcs/029-built-in-peer-tls.md)
  gives the design and its reasons.

## Terms

The data directory is `paths.data_dir`.

A peer process is a process that serves or calls the coordinator's gRPC
port: the coordinator, the scheduler, the server, a worker, `start-all`, a
CLI command that calls the coordinator, and a run process.

A client is a peer process when it calls a coordinator.

The peer token is `peer.token`, or the token the coordinator generates in
its data directory.

A credential is what a call proves its caller with, as
[Credentials](#credentials) lists.

h2c is HTTP/2 over plaintext TCP.

The peer CA is the CA that signs coordinator and worker certificates: the
one a coordinator generates, or the one `peer.ca_cert_file` and
`peer.ca_key_file` supply.

Built-in TLS is TLS whose server certificate the peer CA signs and whose
client checks the name `coordinator.dagu.invalid`.

Own certificates are `peer.cert_file` and `peer.key_file` on a coordinator.
A coordinator with own certificates does not use built-in TLS.

An invite is the string `worker.invite` carries. A worker certificate is a
certificate a coordinator issues to a worker at enrollment. An invite worker
is a worker that has `worker.invite` set or holds a worker certificate.

The published CA certificate is the copy of the peer CA certificate that a
coordinator keeps in its data directory for the clients that share it.

A TLS source is what lets a client use built-in TLS: a worker invite or
certificate, `peer.ca_cert_file`, or the published CA certificate while the
service registry in the client's data directory lists a coordinator that
reports built-in TLS.

A TLS setting is `peer.cert_file`, `peer.key_file`, `peer.client_ca_file`,
`peer.skip_tls_verify: true`, or `peer.ca_cert_file`.

A transport-level handshake failure is a TLS handshake whose connection is
reset or closed before the server's first handshake message, or whose first
bytes from the server are not a TLS record. A certificate that does not
verify, a name that does not match, a pin that does not match, and a TLS
alert from the server are not transport-level failures.

## Behavior

### Keys

| Key | Flag | Environment variable | Default |
| --- | --- | --- | --- |
| `peer.insecure` | `--peer.insecure` | `DAGU_PEER_INSECURE` | Unset |
| `peer.ca_cert_file` | `--peer.ca-cert-file` | `DAGU_PEER_CA_CERT_FILE` | Unset |
| `peer.ca_key_file` | `--peer.ca-key-file` | `DAGU_PEER_CA_KEY_FILE` | Unset |
| `worker.invite` | `--worker.invite` | `DAGU_WORKER_INVITE` | Unset |
| `coordinator.require_tls` | None | `DAGU_COORDINATOR_REQUIRE_TLS` | `false` |

- `peer.insecure` takes `true`, `false`, or no value. Unset is not `false`.
- `peer.ca_cert_file` is a PEM file with one CA certificate. On a
  coordinator it is the peer CA, with `peer.ca_key_file`. On a client it is
  the CA that signs coordinator certificates.
- `peer.ca_key_file` is the PEM private key of `peer.ca_cert_file`. Only a
  coordinator reads it.
- `coordinator`, `worker`, and `start-all` take `--peer.insecure` and
  `--peer.ca-cert-file`, as they take the other `--peer.*` flags. Only
  `coordinator` and `start-all` take `--peer.ca-key-file`. Other peer
  processes read these keys from the config file and the environment.
- Config output masks `worker.invite` as it masks `peer.token`.

### Client Transport

A client picks its transport from the first row that matches:

| Configuration | Transport |
| --- | --- |
| `peer.insecure: true` | h2c |
| `peer.insecure: false` with `peer.cert_file`, `peer.key_file`, `peer.client_ca_file`, or `peer.skip_tls_verify: true` | TLS with those settings, verified against `peer.client_ca_file` or the system roots |
| A TLS source | Built-in TLS |
| `peer.insecure: false` | None: the process exits with code 1 at start with `TLS enabled but no certificates provided` |
| None of these | h2c |

- Rows 1, 2, 4, and 5 behave as a Dagu that predates this spec does.
- A TLS setting that no matching row uses has no effect, and the process
  warns at start, as [Ignored Settings](#ignored-settings) states. In
  particular, `peer.cert_file`, `peer.key_file`, or `peer.client_ca_file`
  without `peer.insecure: false` selects no TLS, as before this spec.
- A client on built-in TLS presents a client certificate only when it is an
  invite worker that holds a worker certificate. Every other client on
  built-in TLS presents none and sends the peer token.
- A worker's run processes use the worker's transport and credential.

#### Local Coordinator

- `start-all`, and each run it launches, connects to the coordinator of that
  `start-all` at the address the coordinator listens on, on loopback when it
  listens on all interfaces. The host need not resolve the address the
  coordinator advertises.
- When that address does not accept a connection, the client connects to the
  advertised address.
- Everything else follows the advertised address: the service registry
  entry, workers, and the name TLS verifies.

#### Built-in TLS Sources

- An invite worker without a worker certificate verifies the coordinator
  against the invite's pin. One with a worker certificate verifies it
  against the CA certificate it stored at enrollment.
- A client with `peer.ca_cert_file` verifies every coordinator against that
  certificate.
- A client with neither of the above that can read the published CA
  certificate in its own data directory, while the service registry there
  lists a live coordinator entry with `"tls": "builtin"`, uses built-in TLS
  and verifies against that certificate. This holds however the client
  finds coordinators:
  - A client that finds coordinators in the service registry uses built-in
    TLS for each entry with `"tls": "builtin"`, and h2c for an entry
    without it.
  - A client with `worker.coordinators`, such as a worker, uses built-in TLS
    for each of those addresses. An address need not match a registry
    entry: in Compose, the worker dials the service name while the entry
    holds the advertised host. An address that a live entry holds follows
    that entry, as for a client that finds coordinators in the registry.
- The client checks the published CA certificate and the registry when it
  opens a connection. Without both, it has no TLS source, and it uses h2c
  as before this spec. A client with `peer.insecure: false` never uses h2c:
  such a connection fails with `TLS enabled but no certificates provided`.
- A connection on h2c without a TLS source checks again at most every 10
  seconds. When a new connection would use built-in TLS, as once a
  coordinator that registered after the client connected reports it, the
  client opens one for its next call. Calls in flight end on the old
  connection.
- At start, the [Start Line](#start-line) and row 4 of
  [Client Transport](#client-transport) count the published CA certificate
  as a TLS source when the client can read it, since a coordinator that
  shares the data directory may register after the client starts. Each
  connection still checks the registry.
- Built-in TLS verifies the chain against the CA certificate, and requires
  the server certificate to name `coordinator.dagu.invalid` and to allow
  server authentication. It does not compare the dialed address with the
  certificate.
- A client on built-in TLS sends the host it dials as the TLS server name,
  so a proxy in front of several coordinators can route each connection by
  it without ending TLS. An IP address goes out as no server name, as TLS
  requires. The coordinator presents the same certificate whatever name a
  client sends.

#### Unlisted Addresses

- An address that no live registry entry lists, dialed with the published
  CA certificate as the only TLS source, may belong to a coordinator of
  another Dagu, such as a team coordinator dialed from a laptop that runs
  `start-all`.
- When the server certificate on such an address does not chain to the
  published CA certificate, the client has no TLS source for that address.
  It uses h2c, as before this spec, and sends the reason `no TLS source`.
  A client with `peer.insecure: false` fails the call instead.
- It keeps h2c for that address for 10 minutes, as a window that
  [Fallback to h2c](#fallback-to-h2c) describes.
- An address that a live registry entry lists, a worker certificate, an
  invite, and `peer.ca_cert_file` never fall back on a certificate that
  does not verify.

#### Fallback to h2c

- A client on built-in TLS with `peer.insecure` unset that holds no worker
  certificate falls back to h2c for a coordinator address when its TLS
  handshake to that address ends in a transport-level failure.
- A fallback opens a window: the client uses h2c for that address for 10
  minutes. When the window ends, the client opens a new connection for its
  next call, which tries built-in TLS again.
- The clients of a process share the window, and keep it in the data
  directory, where processes that start later on the host read it. Only the
  client that opens a window pays the failed handshake and logs its
  warning, which names the address and the handshake error. A data
  directory that hosts share keeps each host's windows apart. A process
  ignores a window there that ends more than 10 minutes after its own
  time, which a clock that ran ahead wrote.
- A call whose attempt failed before it got a connection is sent once more
  over h2c while the window is open, so a fallback fails no call. A call
  that reached a coordinator is never sent again. The same holds for a call
  that met a certificate on an [unlisted address](#unlisted-addresses).
- These never fall back:
  - an invite worker, with or without a worker certificate
  - a client on TLS from row 2 of [Client Transport](#client-transport)
  - a client with `peer.insecure: false`
  - a handshake that fails for any reason other than a transport-level
    failure, such as a certificate that does not verify, except as
    [Unlisted Addresses](#unlisted-addresses) states
- A coordinator with `coordinator.require_tls: true` refuses the calls a
  client makes after a fallback, as [Require TLS](#require-tls) states. The
  first refusal ends the window, and the client's next call opens a new
  connection that tries built-in TLS again.
- The fallback also covers a coordinator that a downgrade left on h2c only
  while its published CA certificate remains: the handshake fails at the
  transport level, and the client keeps working over h2c.

### Chosen Transport

#### Start Line

The coordinator, the scheduler, the server, a worker, and `start-all` log
one line at start, at level info, for the transport they use as clients. A
CLI command and a run process log the line, and the warnings of
[Ignored Settings](#ignored-settings), at level debug, so their terminal
output does not change.

| Case | Line |
| --- | --- |
| Row 1 | `Peer transport: h2c (from peer.insecure: true)` |
| Row 2 | `Peer transport: TLS (from peer.insecure: false)` |
| Invite worker with a worker certificate | `Peer transport: built-in TLS (from worker certificate)` |
| Invite worker without one | `Peer transport: built-in TLS (from worker.invite)` |
| `peer.ca_cert_file` | `Peer transport: built-in TLS (from peer.ca_cert_file)` |
| The published CA certificate | `Peer transport: built-in TLS (from the coordinator's data directory)` |
| None of these | `Peer transport: h2c (from no TLS source)` |

A coordinator that does not call other coordinators logs no start line. A
scheduler, a server, or `start-all` with `coordinator.enabled: false` calls
no coordinator, so it logs no start line and no warning of
[Ignored Settings](#ignored-settings).

#### Per Coordinator

When a client's transport to one coordinator address differs from its
start line, it logs a line for that address, at level info, once each time
the transport to that address changes:

```text
Peer transport to <host>:<port>: <transport> (from <source>)
```

`<source>` is `the coordinator's data directory`, `no TLS source`, or
`tls failed on the network path`.

#### Coordinator Line

A coordinator logs one line at start for what it serves:

| Case | Line |
| --- | --- |
| Generated CA | `Coordinator transport: built-in TLS and h2c (from the generated CA)` |
| `peer.ca_cert_file` | `Coordinator transport: built-in TLS and h2c (from peer.ca_cert_file)` |
| Either, with `coordinator.require_tls: true` | `Coordinator transport: built-in TLS only (from coordinator.require_tls)` |
| Own certificates | `Coordinator transport: TLS (from peer.cert_file)` |
| A generated CA that cannot be created or read | `Coordinator transport: h2c (from no peer CA)` |

`start-all` logs both its coordinator line and its start line.

#### Ignored Settings

- At start, a client logs one warning per TLS setting that no matching row
  of [Client Transport](#client-transport) uses. The warning names the
  setting, its value, and the change that would use it:

  ```text
  Peer TLS setting ignored: peer.cert_file (/etc/dagu/client.crt) has no effect while peer.insecure is not false; set peer.insecure: false to use it
  Peer TLS setting ignored: peer.ca_cert_file (/etc/dagu/ca.crt) has no effect while peer.insecure is true; remove peer.insecure: true to use it
  ```

- A coordinator uses `peer.cert_file`, `peer.key_file`, and
  `peer.client_ca_file` to serve whatever `peer.insecure` says, so a process
  that only serves logs no such warning.
- `dagu worker --check` prints the same warnings.

#### h2c Reasons

- A client sends a reason in the call metadata key `dagu-peer-h2c-reason` on
  every call over h2c. It sends no reason over TLS.

  | Value | When |
  | --- | --- |
  | `peer.insecure` | Row 1 |
  | `no TLS source` | Row 5, a registry entry without `"tls": "builtin"`, a published CA certificate the client cannot read, or an [unlisted address](#unlisted-addresses) whose certificate does not chain to it |
  | `tls failed on the network path` | After a fallback |

- A call over h2c without the key comes from a Dagu that predates this
  spec, and the coordinator reports it as `older version`. It reports a
  value outside this table as `older version` too.
- The coordinator ignores the key on a call over TLS.

### Peer CA

- A coordinator without own certificates and without `peer.ca_cert_file`
  uses a generated CA:
  - On its first start, it generates an ECDSA P-256 CA and keeps it in its
    data directory, readable by its user only. Coordinators that start
    together on one data directory end with one CA.
  - The CA certificate's `notAfter` is `99991231235959Z`, the value RFC 5280
    gives for a certificate with no expiry date.
  - Later starts reuse it. It is never regenerated, also not while the
    coordinator runs for a time with `peer.ca_cert_file` or with own
    certificates.
- `peer.ca_cert_file` with `peer.ca_key_file` supplies the CA instead. The
  certificate must be a CA certificate whose key usage, when present,
  allows certificate signing. The key must match it, and the coordinator
  generates nothing.
- A coordinator with own certificates has no peer CA.
- A coordinator that cannot create or read its generated CA, such as one
  whose data directory it cannot write, logs a warning and starts without a
  peer CA: it serves h2c only, publishes no CA certificate, and registers no
  `"tls": "builtin"`, so it starts as it did before this spec. With
  `coordinator.require_tls: true`, it exits with code 1 at start instead.

#### Published CA Certificate

- A coordinator with a peer CA writes the certificate of the CA it uses,
  generated or from `peer.ca_cert_file`, to its data directory as the
  published CA certificate, at start when it is missing or differs, and
  again whenever it refreshes its registry entry and finds it missing.
  After a failed write at start, each refresh retries it over what the
  file held then, until it succeeds or another coordinator publishes. When
  the file could not be read then either, the retry writes over what it
  finds.
  Publishing never changes the generated CA.
- A coordinator that fails to start after it wrote the file removes it
  while it still holds its certificate. A running coordinator then writes
  its own again on its next refresh.
- A coordinator with own certificates removes the published CA certificate
  at start, so clients that share its data directory stay off built-in
  TLS. A coordinator that only failed to create or read its generated CA
  leaves it in place for the other coordinators that share the data
  directory.
- The coordinator adds `"tls": "builtin"` to the service registry entry it
  registers. A coordinator without a peer CA does not.
- Older processes ignore the field and the file. A client uses the
  published CA certificate only while the registry lists a live entry with
  `"tls": "builtin"`, so a certificate that an older coordinator leaves
  behind selects nothing.

#### `dagu peer init`

```text
dagu peer init --out <dir>
```

- It writes `ca.crt`, `ca.key`, and `token` into `<dir>`, each readable by
  its user only, and creates `<dir>` when it is missing.
- `ca.crt` and `ca.key` are a CA as the coordinator generates one. `token`
  is a peer token in the format the coordinator generates: 64 lowercase hex
  characters and a newline.
- It reads no config file, needs no running Dagu, and prints the three
  paths.
- When any of the three files exists, it writes none, names the file, and
  exits with code 1.

### Coordinator Certificate

- At each start, a coordinator with a peer CA issues itself a server
  certificate from the CA. It keeps the certificate and its key in memory
  and never writes them.
- The certificate's `notAfter` is `99991231235959Z`. Its subject alternative
  names are the DNS name `coordinator.dagu.invalid`, the advertised host as
  a DNS name or an IP address, the host name, and the URI
  `urn:dagu:coordinator`, which marks it as a coordinator certificate. Its
  extended key usage is server authentication only.
- Clients tell a coordinator certificate by its name, its URI, and its
  usage, never by its `notAfter`, so its lifetime can change without a
  client update.
- A name that is not ASCII appears in its IDNA form. A name without one is
  left out, and the coordinator still starts.
- The coordinator's TLS handshake sends the server certificate followed by
  the CA certificate.
- No worker certificate names `coordinator.dagu.invalid` or allows server
  authentication.

### One Port

- A coordinator with a peer CA reads the first byte of each connection. A
  TLS handshake record (`0x16`) starts TLS. Anything else is served as h2c.
  One gRPC server serves both, on `coordinator.port`.
- Built-in TLS needs TLS 1.3 or later.
- TLS requests a client certificate and accepts a connection without one. A
  client certificate that does not chain to the peer CA fails the
  handshake.
- A coordinator with own certificates serves TLS only, and checks client
  certificates against `peer.client_ca_file` when it is set. It serves no
  h2c, no built-in TLS, and no invite or enrollment calls.

### Credentials

A call proves a credential when it carries one of these:

- the peer token
- a worker certificate that is neither revoked nor expired
- on a coordinator with own certificates, a client certificate that
  `peer.client_ca_file` verified

The rules are the same over TLS and h2c:

- One credential is enough. A call that proves a certificate passes whatever
  token it carries.
- With `coordinator.require_token: true`, a call without a credential fails
  with `Unauthenticated`.
- With `false`, the default, such a call passes, unless it carries a token and
  the coordinator's `peer.token` is set to another one. A generated token
  refuses no other token, since coordinators that share no data directory
  generate different ones.
- The calls of [Coordinator Calls](#coordinator-calls) take only the peer
  token. `Enroll` and the gRPC health service need no credential.
- A worker gets an [identity token](116-workload-identity.md#tokens-on-workers)
  only with a credential, whatever `coordinator.require_token` says.
- The refusal says how to get a credential. With a peer CA, it names the
  address the caller dialed, in double quotes for IPv6, or `<host:port>` when
  `--address` of [`dagu worker invite`](#dagu-worker-invite) would not take
  its form:

  ```text
  the coordinator requires a credential, and this call has none. For a worker, run 'dagu worker invite --address 192.168.1.20:50055' on the coordinator's host, and start the worker with the command it prints. For any other process, set peer.token to the coordinator's peer token
  ```

  Without a peer CA, there are no invites:

  ```text
  the coordinator requires a credential, and this call has none. Set peer.token to the coordinator's peer token, or set peer.client_ca_file on the coordinator and peer.cert_file and peer.key_file on this process
  ```

  With another token, each starts with `the peer token does not match the
  coordinator's peer token` instead. No refusal says where the coordinator
  keeps its token.
- The coordinator logs a warning, with the caller's address, the method, and
  what to do, for a call it refuses for its credential, `Coordinator refused a
  call`, and for one it lets pass without, `Coordinator accepted a call without
  a credential`. It logs each at most once per 10 minutes and remote host, and
  at most 64 such lines in 10 minutes.

### Require TLS

- With `coordinator.require_tls: true`, a coordinator refuses every call over
  h2c, except the gRPC health service, with `Unauthenticated` and the
  message:

  ```text
  the coordinator requires TLS: upgrade this process, or remove peer.insecure: true
  ```

- It refuses the call and keeps the connection open, so the client can show
  the reason.
- A refused client logs, at level error, the line for the
  [h2c reason](#h2c-reasons) of the connection that carried the call. It
  logs the line once, until a call to that coordinator other than a health
  check succeeds:

  | h2c reason | Line |
  | --- | --- |
  | `peer.insecure` | `The coordinator requires TLS. Remove peer.insecure: true.` |
  | `no TLS source` | `The coordinator requires TLS. Set peer.ca_cert_file to the coordinator's CA certificate.` |
  | `tls failed on the network path` | `The coordinator requires TLS. Let the network path to it pass TLS.` |

- The refused call ends with `Unauthenticated` and that line as its
  message, so the client's own errors and retries name the same change.
- A Dagu that predates this spec prints the coordinator's message above.
- `coordinator.require_tls` has no effect on a coordinator with own
  certificates, which serves no h2c.

### Invites

#### Format

- An invite is `dagu1.<pin>.<secret>`.
- `<pin>` is the base64url SHA-256 of the DER encoding of the peer CA
  certificate, without padding: 43 characters.
- `<secret>` is 32 random bytes in base64url without padding: 43
  characters.
- An invite names no coordinator address, no label, and no worker ID.

#### Kinds

| Kind | Enrolls | Expiry when not given | Ends |
| --- | --- | --- | --- |
| `single_use` | One worker | 24 hours after creation | At its first enrollment, at expiry, or when deleted |
| `reusable` | Any number of workers | None | At expiry, if any, or when deleted |

- An invite created with an expiry ends at that expiry, whatever its kind.
- A deleted invite enrolls no worker. Workers that enrolled with it keep
  their certificates.

#### Invite Records

The `worker_invites` collection keeps one record per invite:

| Field | Value |
| --- | --- |
| `id` | A random ID, assigned on create |
| `kind` | `single_use` or `reusable` |
| `expires_at` | The expiry, or none |
| `address` | The `host:port` the invite was made for, or none |
| `created_by` | The user, or `peer token` for a call that carried only the peer token |
| `created_at` | The creation time |
| `use_count` | The number of enrollments it admitted |
| `last_used_at` | The time of its last enrollment, or none |

- No record holds the invite or its secret.
- Two coordinators never both accept one single-use invite.
- An invite ends when it is used up or expires. Once a day, each
  coordinator deletes the records of invites that ended more than 7 days
  ago. A reusable invite without an expiry never ends, and its record stays
  until the invite is deleted.

### Coordinator Calls

New coordinator calls create, list, and delete invites, remove a worker, and
report join readiness.

- Each takes the peer token, whatever `coordinator.require_token` says. A
  call without it fails with `Unauthenticated`. A call with a worker
  certificate fails with `PermissionDenied`.
- On a coordinator without a peer CA, each call except join readiness
  fails with `FailedPrecondition`. With own certificates:

  ```text
  invites need the built-in CA: this coordinator uses peer.cert_file and peer.key_file
  ```

  After a failure to create or read its generated CA:

  ```text
  invites need the built-in CA: this coordinator could not create or read its CA; see its start warning
  ```

  Join readiness still answers, and reports the reason in
  `builtinTLSReason`.
- The REST API, `dagu worker invite`, and the MCP action call them.

### Enrollment

```text
worker                                          coordinator
  | TLS dial; check the chain against the pin     |
  | Enroll(invite, CSR, worker ID, host,          |
  |        keeps certificate) ------------------->| check the invite; consume it if single use
  |<------------------ certificate, CA certificate | record it in worker_certificates
  | later calls: TLS + worker certificate         |
```

#### Worker Side

- An invite worker without a worker certificate dials over TLS and accepts
  the coordinator only when the CA certificate in the handshake has the
  invite's pin and the server certificate chains to it, names
  `coordinator.dagu.invalid`, and allows server authentication.
- A coordinator whose CA does not have the pin belongs to a different Dagu
  only when its server certificate is a
  [coordinator certificate](#coordinator-certificate): it names
  `coordinator.dagu.invalid`, carries the URI `urn:dagu:coordinator`, allows
  server authentication only, and a CA in the handshake signed it. Any
  other certificate is own certificates, and the worker counts that
  coordinator as unavailable.
- A coordinator's refusal of `Enroll` decides over a handshake that an
  earlier connection attempt to the same address failed.
- Own certificates are no coordinator certificate even when the invite's CA
  signed them, so the worker counts such a coordinator as unavailable,
  whether it enrolls or holds a worker certificate.
- Another Dagu at one address ends enrollment only when no coordinator of
  the invite's CA answered in the same round. An answer, also one that
  asks to try again, keeps the worker retrying.
- It sends `Enroll` with the invite, a certificate signing request, its
  worker ID, its host name, and whether it can keep its certificate for
  later starts. Once enrolled, it calls the coordinator with the
  certificate it got.
- On built-in TLS with a worker certificate, it does not send the peer
  token. A worker with `worker.invite` and `peer.token` logs this once at
  start.

#### Coordinator Side

`Enroll` needs no peer token. It succeeds when:

- it arrives over TLS
- the secret matches an invite that has not ended
- the certificate signing request verifies and holds an ECDSA P-256 key
- the invite is reusable, or the worker can keep its certificate
- the request's key is not the key of a revoked certificate

On success the coordinator, in this order, consumes a single-use invite,
increments `use_count` and sets `last_used_at`, records the certificate,
and returns the certificate and the CA certificate.

A worker that loses the response holds no certificate. Its retry with the
consumed single-use invite is refused like any used invite, and its message
asks for a new command from **Add worker**. A reusable invite enrolls the
retry as a new certificate.

#### Worker Certificate

- The subject common name is a random certificate ID.
- A URI subject alternative name `urn:dagu:invite:<invite ID>` names the
  invite.
- The extended key usage is client authentication only. It is not a CA.
- `notAfter` is 90 days after its issuance. A worker renews it, as
  [Renewal](#renewal) states.
- The coordinator takes only the key from the request. Names and extensions
  the request asks for have no effect.

#### Renewal

- `RenewCertificate` takes the calling worker certificate and no peer
  token. It returns the certificate issued again with the same certificate
  ID, invite, and key, valid for 90 days from the call, and records the new
  `notAfter` before it returns.
- It refuses:
  - a call without a worker certificate, with `Unauthenticated`
  - a revoked certificate, as [Revocation](#revocation) states
  - a `removing` certificate, also one that a removal reached while it was
    issued, with `FailedPrecondition`; the new certificate is not returned
  - a certificate whose record was pruned, with `FailedPrecondition`, until
    a heartbeat writes the record again
  - a certificate with no expiry date, with `FailedPrecondition`
- A renewal revokes nothing. The certificate it replaces stays valid until
  its own `notAfter`, so run processes and copies of the worker that still
  hold it keep working.
- A worker renews its certificate once less than two thirds of its
  validity remain, 30 days after issuance for a 90-day certificate: at
  start, and at a check once a day while it runs. It keeps the renewed
  certificate as it keeps its enrollment and uses it for every later
  connection. A refusal as revoked stops it as
  [Worker Start](#worker-start) states. Any other failure keeps the current
  certificate, and the worker tries again an hour later.
- A call with an expired worker certificate fails with `Unauthenticated`
  and the message `the worker certificate expired: enroll the worker
  again`, also on a connection opened before it expired. `Enroll` is the
  exception, as its invite admits it.
- A worker certificate with no expiry date, as builds before this rule
  issued, is accepted as before and is never renewed.

#### Runs of a Certificate

- A call about a run acts for the run only with the worker certificate
  that accepted it: a status report, a run heartbeat, a log or artifact
  stream, a request for a secret, connection token, node, or runtime
  profile, and a read of DAG state, a DAG definition, or a run status that
  names the attempt it acts for. A request for an identity token is one too
  (Spec 116 §Tokens on Workers). A call with another worker certificate that names the run's
  worker is refused: a request with `PermissionDenied`, the others as for a
  superseded attempt. A call on the peer token acts for any run, as before
  this spec, since every worker on it shares one credential. A connection
  token request and an identity token request are the exceptions: on the peer
  token they act only for the attempt whose claim token they carry (Spec 107
  §Workers).
- A lease written again names the certificate that accepted the run: the
  one that reported the status it is written from, or else the one the
  run's status records. A lease that the stale-run check writes again for
  a run whose status records none names the certificate of the heartbeat
  that confirmed the run.
- A run's status keeps the certificate that accepted the run, which the
  coordinator records from the lease. A report about a run that ended,
  whose lease is gone, counts only with that certificate.
- `GetWorkers` with a worker certificate lists only the workers that use
  that certificate.

#### Certificate Records

The `worker_certificates` collection keeps one record per certificate:

| Field | Value |
| --- | --- |
| `id` | The certificate ID |
| `invite_id` | The invite it enrolled with |
| `state` | `active`, `removing`, or `revoked` |
| `worker_id` | The worker ID at its last heartbeat |
| `worker_ids` | The worker IDs its heartbeats reported, at most the 8 most recently seen, each with when it was last seen |
| `host` | The host name the worker reported |
| `environment` | `host`, `container`, or `kubernetes`, from the worker's heartbeat |
| `created_at` | The enrollment time |
| `last_heartbeat_at` | The time of its last recorded heartbeat, or none before the first |
| `enrolled_as` | The worker ID it enrolled as, or none for a record written before the field |
| `enrolled_removals` | How many removals of that worker ID had begun when its enrollment started |
| `expires_at` | The `notAfter` of its latest issuance, or none for a certificate with no expiry date |

- `Enroll` refuses the key of a certificate from the moment it is
  `removing` until its record is pruned. A worker enrolls again with a new
  key.
- A heartbeat with a worker certificate that is not newer than the stored
  `last_heartbeat_at` writes nothing. Otherwise it writes the record when
  the stored `last_heartbeat_at` is more than 24 hours old, or none, when
  the worker ID it reports is not among `worker_ids`, when that ID returns
  after another one and was last seen more than a minute before, or when
  the host or environment it reports changed and the stored
  `last_heartbeat_at` is at least a minute old. A new worker ID joins
  `worker_ids` at once, a returning one becomes the most recently seen,
  and the least recently seen beyond 8 goes. So a removal finds a worker
  by any ID it reported lately, while workers that share a certificate
  write at most once a minute each. It writes the record again when it was
  pruned, with the `notAfter` of the certificate the heartbeat came with as
  `expires_at`. It keeps the stored state.
- Once a day, each coordinator deletes the records in state `active` whose
  `last_heartbeat_at`, or `created_at` when it is none, is more than 90
  days old.
- It also deletes the records in state `revoked` whose `expires_at` is more
  than 91 days old. A renewal that a removal reached while it was issued
  extends `notAfter` by less than 90 days past the `expires_at` the removal
  kept, so no certificate with the ID is valid by then; the extra day
  covers clocks that differ between coordinators.
- Records in state `revoked` without `expires_at` stay.
- A coordinator accepts a worker certificate when it chains to the peer CA
  and its ID is not in the revoked set. A certificate whose record was
  pruned still connects.

#### Worker Files

- A restart reuses the credential the worker enrolled for.
- Run processes the worker starts use the same credential.
- A worker that cannot keep a credential, and has none from an earlier
  start, enrolls again at each start.
- A restart that reuses a credential takes the [lock](#worker-lock) first,
  with or without `worker.invite`. When the lock cannot be taken, as on a
  read-only volume, the worker exits with code 1 and says to make its
  `paths.data_dir` writable.
- A worker that must replace its credential with one from the invite's CA,
  and could not keep the new one, exits with code 1 before it enrolls and
  says to make its `paths.data_dir` writable.
- A credential from an earlier start that cannot be read stops the worker
  with code 1, and the message says how to recover. The worker never falls
  back to the peer token in its place.

#### Worker Start

| At start | Behavior |
| --- | --- |
| No certificate from an earlier start | Enrolls with `worker.invite` |
| A certificate whose CA has the pin of `worker.invite`, or no `worker.invite` | Connects with it and ignores `worker.invite`, so a restart does not use up a single-use invite |
| A certificate whose CA does not have the pin of `worker.invite` | Enrolls again with the invite and uses the new certificate from then on. A restart with the same invite then keeps the new certificate |
| A certificate the coordinator refuses as revoked, and an invite other than the one it enrolled with | Enrolls again with the new invite and uses the new certificate from then on |
| A certificate the coordinator refuses as revoked, and the same invite or none | Exits with the message of [Messages](#messages) |
| A certificate that has expired, and `worker.invite` | Enrolls again with the invite and uses the new certificate from then on |
| A certificate that has expired, and no `worker.invite` | Exits with the message of [Messages](#messages) |
| A certificate no reachable coordinator's CA signed, and no invite of another CA | Exits with the message of [Messages](#messages) |
| A certificate, and `peer.insecure: true` | Row 1 of [Client Transport](#client-transport) applies: the worker uses h2c and the peer token, and warns at start that its certificate is unused |

- A worker that keeps a certificate asks the coordinators in
  `worker.coordinators`, in order, whether they accept it before it starts,
  with one call to the first that answers. While none answers, it starts
  with the certificate, and its calls retry.
- A refusal as revoked, from the start or from any call while the worker
  runs, is recorded with the worker's enrollment before the worker stops,
  so a later start with the same invite or none exits at once, without
  calling a coordinator. Any refusal decides: a coordinator that has not
  reread the revoked set yet does not outweigh one that has.
- This holds while the worker keeps its enrollment. A fresh worker
  instance, one that kept no enrollment or starts without the one it had,
  enrolls again while its reusable invite exists. In Kubernetes, a
  restarted container that kept its enrollment exits again, and one whose
  enrollment was held in memory only is a fresh worker instance. A
  replacement pod that starts without the enrollment is a fresh worker
  instance, and one that starts with it exits again.

#### Worker Lock

- Only a worker that reuses a certificate from an earlier start, or
  enrolls for one it keeps for later starts, takes the lock. A worker that
  cannot keep its certificate enrolls at each start and takes none, and so
  do workers that share a data directory on the peer token, as in
  shared-filesystem mode.
- The worker takes the lock before it enrolls or connects and holds it
  while it runs. The lock is a file lock of the operating system, which
  holds it while the process lives, also while the process is paused, and
  releases it when the process exits, however it exits. Nothing refreshes
  it.
- A worker that finds the lock held waits at most 30 seconds, for a
  previous process that is still stopping. When the lock is released within
  that wait, the worker takes it, so a restarted container whose previous
  process held the lock starts at once.
- When the 30 seconds pass with the lock still held by another process,
  the worker exits with code 1 and the message of [Messages](#messages).
  It never waits longer.
- On a network filesystem, a host that stops without its processes
  exiting keeps the lock until the filesystem's lease for it ends.

#### Environment

- A worker's heartbeat reports `kubernetes` when `KUBERNETES_SERVICE_HOST`
  is set, `container` when `/.dockerenv` or `/run/.containerenv` exists, and
  `host` otherwise.

### Revocation

- Revoking a certificate sets its record's state to `revoked` and adds its
  ID to the revoked set.
- Every call with a worker certificate is checked against the revoked set,
  so calls on open connections are refused too, `Enroll` among them: a
  revoked certificate cannot enroll again by presenting itself. A refused
  call fails with `Unauthenticated` and the message
  `this worker was removed from the coordinator`. The gRPC health service
  is the one exception: it answers whatever certificate a call carries, so
  a removed worker learns of its removal from its own calls, not from a
  coordinator that looks down.
- The coordinator that revokes applies it at once. Every other coordinator
  rereads the revoked set, and the set of `removing` certificates, every 30
  seconds, also when idle.
- `Enroll` refuses a request whose key is the key of a revoked certificate
  whose record was not pruned.

#### Removal

A removal names a worker by its worker ID and takes `finish`, the default,
or `stop`. It may also name the certificate the worker was listed with,
as the REST API always does:

- Only that certificate is removed. Other certificates of the same worker
  ID, such as one enrolled again before its first heartbeat, keep working.
- Nothing happens unless the request pairs the certificate with its
  worker. A certificate already in removal pairs with the worker its
  removal named, or with a worker ID that its certificate record or its
  removal record keeps among the IDs its heartbeats reported, also one
  reported after the removal began: a revoked one then answers `removed`,
  so a retry of a removal whose answer was lost succeeds, also after the
  worker took a new ID, once or more, and on another coordinator, and a
  removing one answers with its removal,
  which `stop` moves from `finish` to `stop`. An active certificate pairs
  with a worker its record names, or whose fresh heartbeat carries it.
- A request that does not pair fails with `FailedPrecondition` for a
  worker ID a heartbeat or a certificate record knows, by any of the IDs
  the record keeps, as when the
  connected worker uses another certificate, and with `NotFound`
  otherwise. A worker that joined again with a new certificate is then not
  removed by a retry, and no audit entry is written.
- The answer names the worker the removal names, which the removal's
  audit entry records. A removal names its worker once, when first
  accepted. A retry, or a `stop` that moves it from `finish`, names the
  same worker, whatever ID the request paired with.

| Worker | `finish` | `stop` |
| --- | --- | --- |
| Not connected: its last heartbeat is stale, and no worker connects with its certificate | Revoked at once | Revoked at once |
| Connected, no running tasks | `removing` | `removing` |
| Connected, with running tasks | `removing` | `removing`, and a cancel request is tried for each run |

- In state `removing`:
  - `Poll` gives the worker no new tasks.
  - A dispatch counts the worker as no worker it can go to. A run bound to
    the worker's node fails at once with `FailedPrecondition`, as one bound
    to an offline node does, and the message
    `worker node "<node>" is being removed`. The coordinator reads the
    bound worker's certificate state from the store for that check, so a
    coordinator that has not reread the removals yet refuses the run too.
    A queued run whose handoff to the worker is refused so fails, rather
    than staying queued. A repeat of a dispatch admitted before the removal
    still succeeds, also one admitted through another coordinator, which
    the check looks up in the store, and a dispatch whose check cannot read
    the store fails with `Unavailable`, so the caller tries again.
  - A run already admitted and waiting for the worker when the worker is
    removed stays queued, as for an offline worker.
  - A worker accepts a task only while the store shows its certificate
    `active`: the coordinator that the acceptance reaches reads the
    certificate's state before it creates the task's lease. An acceptance
    that reads `removing` or `revoked` is refused, also when a coordinator
    that has not reread the removals yet handed the task out. The claim
    stays until it expires, so an acceptance of the same claim still under
    way on another coordinator cannot race a return to the queue. Only a
    task refused before its lease was written returns to the queue then.
  - One exception: a retry of an acceptance whose claim already has its
    lease, written before the removal, goes on as the first acceptance
    did, so the run it holds is waited for.
  - An acceptance that read `active` just before the removal was stored
    creates its lease, so the removal waits for that run like the others.
    After it creates the lease, the coordinator records the acceptance on
    the removal, or finds the certificate `revoked` and refuses the call.
    A revocation for `finish` that was decided before an acceptance it did
    not see is decided again from the runs as they are then, so it never
    revokes a worker whose acceptance just succeeded. A lease is never
    withdrawn once written, since a retry of the same claim may own it, so
    a run whose acceptance was refused ends through the stale-lease
    check.
  - Calls for the runs the worker already holds keep working.
  - A task counts as held from the moment the worker accepts it, which
    creates its lease, until the worker reports its end or its lease
    expires. The lease names the worker certificate the acceptance came
    with, and keeps the one it was written with, none included. A task the
    worker never accepted returns to the queue when its claim expires. A
    task whose acceptance was refused after its lease was written does not:
    its claim is dropped, and it ends through the stale-lease check. An
    acceptance marks its claim before it writes the lease. When the claim
    times out:
    - a mark younger than the claim timeout keeps the claim, so the
      acceptance can finish;
    - a lease that the claim's acceptance wrote ends the claim without
      returning the task, whose run the stale-lease check then owns;
    - a mark as old as the claim timeout without a lease is of an
      acceptance that died, and the task returns to the queue.

    An expiry records its decision on the claim before the task can be
    claimed again, so an acceptance that marks the claim either comes first
    and keeps the task, or finds the claim gone and is refused. A coordinator that stops between the two leaves the decision,
    and the next pass returns the task. A coordinator that takes a task
    back from a worker in removal decides on the claim the same way, so it
    and the claim's expiry return the task once between them.
  - The certificate is held by each worker whose fresh heartbeat carries
    it, so a worker ID that changes at a restart is still waited for, and
    a replacement that took the worker ID with another certificate is not.
    A heartbeat that a coordinator predating the certificate ID in
    heartbeats recorded holds it when it comes from the worker the removal
    names. A lease counts toward the certificate when it names it, or,
    written without a certificate ID, under a holder's worker ID.
  - The certificate is revoked when no worker that holds it holds a task, at
    least 30 seconds after the coordinator knows the store wrote the
    certificate `removing`, timed from when the write returned or when the
    state reached the coordinator, never from an earlier time, or when no
    worker that holds it has a fresh heartbeat.
  - The state survives a coordinator restart.
  - Every coordinator sees `removing` at its next successful reread,
    within 30 seconds while rereads succeed, and gives the worker no task
    after that. Task acceptance reads the store, so a coordinator that has
    not seen it yet still refuses the worker's tasks.
- Other coordinators apply a revocation at their next successful reread,
  within 30 seconds while rereads succeed. A coordinator whose reread fails
  keeps its last copy and applies a revocation made elsewhere at the first
  reread that succeeds. Until then, the worker's calls to it for the runs
  it held keep working, and it accepts no new task there, since the
  acceptance reads the store.
- With `stop`, the coordinator asks each run to stop, also a run whose
  acceptance was under way when the removal began: after a coordinator
  creates a task's lease, it reads the certificate's state again and asks
  when a removal with `stop` began, and the acceptance stands. The request
  is written on the run's lease, only while the lease names the removed
  certificate, and the worker learns of it from its heartbeat, which
  returns the run as cancelled, and ends the run. A heartbeat to another
  coordinator returns the cancel within 30 seconds, once that coordinator
  has read the removal. The coordinator does not end the
  attempt itself, so a stop never races an acceptance of the attempt. The 2
  minutes of a stop count from the time that the stop request's write
  recorded on the removal, which a later stop keeps, so every coordinator
  reaches the same deadline, and the removal fails when that write
  does. The certificate is revoked when the
  runs end, but not before 30 seconds in `removing`, when no worker that
  holds it has a fresh heartbeat, or at that deadline, whichever comes
  first. Each coordinator arms the deadline as soon as it has read the
  removals, at startup too, and at the deadline only revokes, apart from the
  rereads, the listings, the stop requests, heartbeats, and every other
  removal; a revocation write that fails is tried again 5 seconds later for
  that removal alone, and no other path writes the revocation of a removal
  past its deadline. Each reread asks again for the runs still held while
  the removal waits, so a run an earlier pass missed is asked too. A pass
  that cannot list the leases asks none. Runs whose worker stops reporting
  after the revocation end through the stale-lease check.
- A stop cancels only the attempts whose lease names the removed
  certificate, whatever a heartbeat reports. A lease of another certificate
  is never canceled, and neither is a lease that names no certificate, that
  of a worker on the peer token or one written by a coordinator that
  predates the field, nor an attempt without a lease. Such a run goes on
  while its worker reports it. Only an attempt whose worker stops
  reporting, as a revoked worker does, ends through the stale-lease check;
  a run that another worker holds is left as it is. Only the
  attempt that the lease names is canceled, not a newer attempt of the same
  run.
- A removal with `stop` of a worker in `removing` cancels its runs as above.
- A removal that names a worker ID whose heartbeat is stale, while a worker
  under another ID connects with the same certificate, as after a restart,
  makes the certificate `removing` for that worker instead of revoking it.
  It removes that certificate only: the enrollments of that worker's ID
  and its other certificates stay as they are.
- A worker on the peer token cannot be removed. The removal fails and says
  to stop the worker on its host, or to change the peer token.
- A fresh heartbeat that a coordinator predating the certificate ID in
  heartbeats recorded as a certificate connection, under the removed worker
  ID, an ID in the certificate's `worker_ids`, or on the certificate's
  host, does not say which certificate the worker holds. The removal fails
  with `FailedPrecondition` and says to update every coordinator first.
- A removal by a worker ID finds each certificate whose `worker_id` or
  `worker_ids` names it, and the removal records keep those IDs. A
  certificate in removal names the IDs of both its records: the at most 8
  its removal record kept when the removal began, with the workers the
  removal named, and the at most 8 that heartbeats wrote to its
  certificate record since.
- Coordinators order the enrollments and removals of one worker ID
  through one shared record per worker ID: a removal counts itself there
  before it looks for the worker's certificates, and an enrollment, after
  recording its certificate, confirms there that no removal began since it
  started. An enrollment that started before the removal counted itself
  either recorded its certificate in time for the removal to revoke it, or
  fails with `PermissionDenied` and the message
  `this worker was removed while it enrolled; enroll it again`, and its
  certificate is revoked. An enrollment that starts after the removal
  counted itself is a new one and succeeds, and the removal leaves its
  certificate active unless it carries a key of a certificate the removal
  found. The removal tells the two apart by `enrolled_as` and
  `enrolled_removals`. A removal of a connected worker leaves a
  certificate that another connected worker ID holds as it is, though its
  `worker_ids` name the removed one, also when that worker's heartbeat
  reaches a coordinator that predates the certificate ID in heartbeats.
- The removal decides from the heartbeats as it reads them. A worker that
  connects again while the removal runs is removed all the same: its next
  call is refused, and the coordinator logs that it connected.

#### Removed Worker

- A worker whose certificate is refused as revoked stops the runs it holds,
  since it can no longer report them, keeps its certificate, and exits with code
  1 and the message of [Messages](#messages). It logs each run it stops,
  with its DAG, run ID, and attempt. With `finish`, the coordinator revokes
  once the worker holds no run, so the worker stops none unless its
  heartbeats stopped reaching the coordinator. With `stop`, it stops the
  runs that did not end in time.
- It learns of the refusal from any of its calls, its heartbeat every
  second among them, and stops at the first refusal, also while a
  coordinator that has not reread the revoked set yet still accepts its
  heartbeats. It stops admitting runs at once, before it records the
  refusal, and a run it accepted that has not started yet never starts.
  Its exit and the release of its lock wait for the record.
- Once it learned of the refusal, it exits with the message, also when a
  signal stops it at the same time.
- In Kubernetes, it also writes the message, on one line, to
  `/dev/termination-log`, the default `terminationMessagePath`, which the
  chart keeps, so `kubectl describe pod` shows it. It writes the file only
  when it exists. Elsewhere it writes no file.
- Its runs end on the coordinator as they do when a worker stops sending
  heartbeats.

### Workers List

- Each worker in `GetWorkers` and `GET /api/v1/workers` has `connection`:
  `certificate`, `tls`, or `plaintext`. The coordinator takes it from the
  connection that carries the worker's heartbeat.
  - `certificate`: TLS with a worker certificate.
  - `tls`: TLS without one.
  - `plaintext`: h2c.
- A `certificate` worker also has `certificateId`, `inviteId`, and
  `removing: true` while its certificate is `removing`.
- A worker whose certificate the coordinator's revoked set holds is left
  out, though its heartbeat record stays until stale cleanup, so a removed
  worker leaves the list once it is revoked.
- A `plaintext` worker also has `plaintextReason`: `peer.insecure`,
  `no TLS source`, `tls failed on the network path`, or `older version`.
- The coordinator keeps `connection` and `plaintextReason` in the worker's
  heartbeat record, so every coordinator that shares the records lists
  them. A record that a coordinator predating this spec wrote has neither,
  and the worker has no `connection`.
- A worker whose heartbeat reports an environment also has `environment`.
- When no coordinator lists the workers, `GET /api/v1/workers` answers
  `200` with `errors` and `errorReason`, one of the `details.reason` names
  of the [REST API](#rest-api): `no_coordinator` when none is configured,
  registered, or reachable, or the reason of the coordinator's refusal. A
  list that some coordinators answered has no `errorReason`.
- The Dagu Cloud report adds `connection` to each entry of
  `health.workers[]`, and `plaintext_reason` to a `plaintext` one, with the
  values above. It lists them on the plans that get the worker list today.
  The list stays within its 64 KiB cap, which counts the added fields. A
  worker whose record has no `connection` has neither field.

#### h2c Callers

- A coordinator keeps, in memory, the hosts that called it over h2c in the
  last 10 minutes, other than workers' calls and health checks, keyed by
  remote host (without the port) and reason, with the time of the last
  call. It keeps at most 64 entries and drops the oldest first. It drops
  expired entries when it records or lists one, with no timer.
- A worker's call is one that only workers and their runs make: `Poll`,
  `Heartbeat`, `AckTaskClaim`, `RunHeartbeat`, `ReportStatus`,
  `StreamLogs`, `StreamArtifacts`, `GetWorkspaceBundle`, `GetDAG`, the
  state calls (`GetState`, `PutState`, `DeleteState`, `ListState`), the
  agent session cleanup calls, the `Resolve` calls, and `Enroll`. The
  [Workers List](#workers-list) shows how workers connect. The
  [Coordinator Calls](#coordinator-calls), worker removal among them, are
  not workers' calls, so the list holds them.
- The list holds the calls that `coordinator.require_tls` refuses too.
- `GET /api/v1/services/coordinator` returns them as `h2cCallers` for each
  active coordinator, with `host`, `reason`, and `lastCallAt`, the latest
  call first. A coordinator that predates this spec, or that does not
  answer within 2 seconds, has no `h2cCallers`.

### Join Readiness

A coordinator reports, from its own host:

| Field | Value |
| --- | --- |
| `listenHost`, `port` | `coordinator.host` and `coordinator.port` |
| `configFile` | The config file the coordinator read, or the default path it would read |
| `loopbackOnly` | True when `coordinator.host` is `localhost`, an address in `127.0.0.0/8`, or `[::1]` |
| `hostSource` | Where `coordinator.host` came from: `default`, `file` with its path, `env` with the variable, or `flag` with the flag |
| `advertise` | `coordinator.advertise` when set explicitly, else none |
| `environment` | `host`, `container`, or `kubernetes`, by the rule of [Environment](#environment) |
| `addresses` | When `environment` is `host`: for `coordinator.host` empty, `0.0.0.0`, or `[::]`, its interface addresses other than loopback and link-local ones; for another IP address that is not loopback, that address. Else none |
| `builtinTLS` | True only when the coordinator has a usable peer CA. False for a coordinator with own certificates, and for one that serves h2c only because it cannot create or read its generated CA |
| `builtinTLSReason` | Why `builtinTLS` is false: `ownCertificates` for a coordinator with own certificates, `caUnavailable` for one that cannot create or read its generated CA. None when `builtinTLS` is true |
| `ready` | True when `loopbackOnly` is false and `builtinTLS` is true |

- The report reads no file and starts nothing periodic.
- `GET /api/v1/workers/join-readiness` returns the report of each
  coordinator in the registry, and `lastInviteAddress`: the `address` of the
  newest invite that has one.

### REST API

| Endpoint | Effect |
| --- | --- |
| `POST /api/v1/workers/invites` | Body `{"reusable": false, "expiresIn": "24h", "address": "192.168.1.20:50055"}`, every field optional. Returns `201` with `{"id", "invite", "expiresAt"}`. Only this response contains the invite |
| `GET /api/v1/workers/invites` | Lists invites with `id`, `kind`, `createdBy`, `createdAt`, `expiresAt`, `useCount`, `lastUsedAt`, and `address`. No secret |
| `DELETE /api/v1/workers/invites/{id}` | Deletes the invite. `204`, also when a coordinator's answer is lost: within the same request, the server confirms from the invites that it is gone. `400` for a value that is not an invite ID, a UUID, before any coordinator call, so an invite pasted in its place reaches no log or audit entry. `404` when none has the ID, so a second delete answers `404` |
| `POST /api/v1/workers/removals` | Removes the worker the body names, as in `{"workerId": "<worker ID>", "certificateId": "<certificate ID>", "runs": "finish"}`. `workerId` and `certificateId` are required; `certificateId` is the one the [Workers List](#workers-list) shows. The worker ID is in the body, so any worker ID works, also one with `/` or `%` or one that equals a fixed route. `"runs": "finish"`, the default, or `"stop"`. Returns `{"state": "removing"}` or `{"state": "removed"}`. `400` for another `runs` value, or without `workerId` or `certificateId`. `404` when no worker has the ID |
| `GET /api/v1/workers/join-readiness` | Returns the reports of [Join Readiness](#join-readiness) |

- Each endpoint is admin only. An API key with the admin role can call it.
  The server does not forward a create, delete, or removal to a remote
  node, so the audit entry names the admin who made it.
- `expiresIn` is a positive Go duration of at most 2562047h47m16s.
- `address` is `host:port`. The host is a hostname, an IPv4 address in
  dotted decimal, or an IPv6 address in brackets without a zone. A
  hostname has dot-separated labels of 1 to 63 ASCII letters, digits,
  hyphens, and underscores, as in a Compose service name such as
  `dagu_coordinator`, none starting or ending with a hyphen, at most 253
  characters in all, and no trailing dot. The port is a decimal number
  from 1 to 65535 without a sign or leading zero. Any other address, as
  one with `/`, `?`, `#`, `@`, or whitespace, answers `400` before any
  coordinator call.
- With several coordinators, the server sends each call except join
  readiness to one of them, since they share the invite and certificate
  records: the first in the registry's sorted order that answers.
  `GET /api/v1/workers/invites` returns that coordinator's read of the
  records. A create goes to the next coordinator only when the request
  never reached one, so no invite is created twice.
- No access log line or audit entry holds an invite. The server redacts an
  invite pasted into a request path or query.
- `POST /api/v1/workers/invites` does not check `loopbackOnly`, since
  automation may reach a loopback listener through a tunnel. It refuses
  only a coordinator without built-in TLS.
- When the coordinator refuses or cannot be reached, the server answers:

  | Case | Status |
  | --- | --- |
  | A coordinator with own certificates, or one that could not create or read its CA (`FailedPrecondition`) | `409`, with the coordinator's message |
  | A worker on the peer token, for a removal | `409` |
  | A worker that no longer connects with or holds the named certificate, for a removal | `409` |
  | No coordinator is running or reachable | `503` |
  | The coordinator refuses the server (`Unauthenticated`) | `503`, with the coordinator's reason: for a missing peer token, that the server needs `peer.token`; for `coordinator.require_tls`, that the server must not set `peer.insecure: true` |
- Each such answer carries `details.reason`, a name that does not change
  with the message: `own_certificates`, `ca_unavailable`,
  `peer_token_missing`, `peer_token_mismatch`, `require_tls`,
  `coordinator_refused`, `coordinator_conflict`, `retry_later`,
  `older_coordinator`, `no_coordinator`, `peer_token_worker`, or
  `certificate_changed`. A coordinator in the join readiness report that
  did not answer has the same name in `errorReason`. The coordinator sends
  the name as a status detail; the server names the refusals of an earlier
  coordinator by their messages.
- Each create, delete, and removal writes an audit entry with the invite ID
  or the worker and certificate IDs: `worker_invite_create`,
  `worker_invite_delete`, and `worker_remove`. No audit entry holds an
  invite.

### `dagu worker invite`

```text
dagu worker invite --address <host:port> [--reusable] [--expires <duration>]
```

- `--address` is required. It is stored as the invite's `address` and used
  in the printed command.
- The command calls the coordinator with the peer token, so it runs on any
  host whose processes have the peer token. It calls the coordinators of
  `worker.coordinators` when set, else those in the service registry of its
  data directory, as listed once when it starts. The create reaches only
  coordinators whose join readiness it read. A `worker.coordinators` that
  is set but holds no valid `host:port` fails the command; the service
  registry is not used in its place. A service registry that lists no
  coordinator fails the command with an error that names the registry's
  folder and says to run the command as the coordinator's user with its
  `DAGU_HOME`, or to set `worker.coordinators` and the coordinators'
  `peer.token`. The desktop CLI, which reads discovery records instead
  ([Spec 110](110-desktop-mode.md)), says that Dagu Desktop is not
  running or its coordinator is off.
- `--expires` is a positive Go duration of at most `2562047h47m16s`. An
  empty value fails like any other that is not a duration.
- It first reads join readiness. While a coordinator is not ready, it
  prints the change to make for each such coordinator to standard error,
  creates no invite, and exits with code 1. For `loopbackOnly`, the change
  follows `hostSource`, and without `builtinTLS`, it follows
  `builtinTLSReason`, as the dialog's step 1 does. For a loopback
  `--address`, a coordinator with built-in TLS is ready also when it is
  `loopbackOnly`.
- A failed call prints the coordinator's refusal, except that a refusal for
  the peer token says to set the same `peer.token` on the calling host. A
  coordinator that fails to generate, store, or delete the invite gets that
  failure and its log as the place to look. Any other failure gets only its kind
  and that `dagu worker --check` on the calling host shows why.
- `--address` loses surrounding spaces, as in the Add worker dialog. It
  must be valid UTF-8, hold no invite, and be one `host:port` without a
  comma, which would split the printed `--worker.coordinators`. It takes
  the addresses the Add worker dialog takes, and also a loopback address or
  `localhost`, for a worker on the coordinator's own host that does not share
  its data directory. The port is a decimal number
  from 1 to 65535 without a sign or leading zero. The host is a hostname of
  dot-separated labels of 1 to 63 letters, digits, hyphens, and
  underscores, neither starting nor ending with a hyphen, at most 253
  characters, with no trailing dot, other than a container ID; an IPv4
  address in dotted decimal; or an IPv6 address in brackets without a zone.
  An IP address is not unspecified, link-local, multicast, or broadcast.
- When the output cannot be written, it tries to delete the invite it
  created and exits with code 1. It says, naming the invite by its ID only,
  that the invite was deleted, or that the delete failed and the invite
  must be deleted before it is used.
- It logs no peer transport line, for the start or for any coordinator,
  even at the debug level.
- On success it prints the invite kind and expiry, the invite, and the
  command to run on the worker host, or for a loopback `--address`, on the
  coordinator's host, and exits with code 0. The command
  quotes an address that a POSIX shell would change, such as an IPv6
  address in brackets:

  ```text
  Invite (single use, expires 2026-11-28T10:00:00Z):
    dagu1.<pin>.<secret>
  Run on the worker host:
    dagu worker --worker.coordinators=192.168.1.20:50055 --worker.invite=dagu1.<pin>.<secret>
  ```

### `dagu worker --check`

- It loads the worker's configuration, prints the start line and the
  warnings of [Ignored Settings](#ignored-settings) to standard output
  instead of logging them, and then for each address in
  `worker.coordinators`:
  - the transport the worker picks for the address and what selected it,
    by the same decision as the worker's connections, as
    `<transport> (from <source>)` of [Per Coordinator](#per-coordinator),
    and for an open h2c window, when it ends and the handshake error that
    opened it
  - whether the address is reachable, directly or through the HTTPS proxy
    that the environment names for the address, as gRPC dials it, and
    otherwise the message of [Messages](#messages)
  - the handshake result: none over h2c, or the names the server
    certificate covers, each marked `DNS:` or `IP:`, and the CA it chains
    to. A handshake that `peer.skip_tls_verify: true` let pass says that
    the certificate was not verified.
  - the credential the worker would use: a client certificate, and the peer
    token from `peer.token`, the one the coordinator generated, or none
  - what the coordinator answered to a health check and to a call that
    needs the credential
- Without `worker.coordinators`, it checks each live coordinator in the
  service registry of its data directory instead, then exits with code 1,
  since a worker does not start without `worker.coordinators`.
- It reports an h2c worker whose address serves only TLS as such.
- An invite worker also gets whether the coordinator's CA matches the
  invite's pin, and, with a worker certificate, its certificate ID, invite
  ID, and whether the coordinator accepts it. It uses the credential the
  worker would start with, by [Worker Start](#worker-start), refuses the
  settings that the start refuses with the same messages, and takes no
  lock, so it runs beside the worker. A worker without a certificate has no
  credential before it enrolls, so it gets the health check only.
- A removal that the worker recorded fails the check with the removed
  worker's message after the coordinators are checked, whatever they
  answer. The check decides by the same read of the enrollment that it
  dials with.
- A coordinator that refuses the worker certificate as revoked gets what
  the start does then. With an invite other than the one the worker
  enrolled with, it passes with
  `this worker was removed from the coordinator; it enrolls again with worker.invite when it starts`,
  without using the invite, or fails with the start's message when the
  worker could not keep the new certificate.
- A failed handshake states the names the server certificate covers, the
  address dialed, and the CA the certificate chains to. It names each
  problem in plain words: a name the certificate does not cover, an IP
  address the certificate lists as a DNS name, a CA the worker does not
  trust, an expired certificate, a certificate without server
  authentication, and a coordinator that requires a client certificate and
  refuses the worker's, or its lack of one.
- After a failed built-in TLS handshake from which the worker falls back,
  as [Fallback to h2c](#fallback-to-h2c) and
  [Unlisted Addresses](#unlisted-addresses) state, it says so and checks
  the call over h2c, as the worker would make it.
- A call that `coordinator.require_tls` refuses gets the client's message
  of [Messages](#messages).
- A coordinator that does not answer within the dial timeout gets that
  message, not a transport error.
- A worker with namespaces on fails a coordinator that answers its call
  without namespaces, as one older than the worker does, with the reason the
  worker logs when it takes no task from it. The call's answer says whether
  the coordinator serves namespaces; a worker that does not read it checks
  as before.
- It never enrolls, never consumes an invite, registers no worker, takes no
  task, and opens or ends no h2c window. Over h2c, the coordinator lists the
  host among its [h2c callers](#h2c-callers), as for any call that is not a
  worker's.
- It exits with code 0 when every coordinator passes, and with code 1
  otherwise.

```text
$ dagu worker --check --worker.coordinators=127.0.0.1:50055 --peer.insecure=false --peer.client-ca-file=ca.crt
Peer transport: TLS (from peer.insecure: false)
Coordinator 127.0.0.1:50055
  Transport: TLS (from peer.insecure: false)
  Reachable: yes
  Handshake: failed, the certificate does not cover 127.0.0.1
    Address dialed: 127.0.0.1:50055
    Certificate covers: DNS:coordinator.example.com
    Certificate chains to: Example CA
Error: 1 of 1 coordinators did not pass the check
```

A worker that was removed:

```text
$ dagu worker --check --worker.coordinators=coord.example.com:50055 --worker.invite=dagu1.<pin>.<secret>
Peer transport: built-in TLS (from worker certificate)
Coordinator coord.example.com:50055
  Transport: built-in TLS (from worker certificate)
  Reachable: yes
  Handshake: TLS
    Certificate covers: DNS:coordinator.dagu.invalid
    Certificate chains to: Dagu peer CA
  Invite pin: matches the coordinator's CA
  Credential: worker certificate 6c1f..., from invite 3f0c...; no peer token
  Coordinator answered: This worker was removed from the coordinator
  Get a new command from "Add worker" to add it again.
Error: 1 of 1 coordinators did not pass the check
```

The other answers to an invite worker are
`serving, and it accepted the worker certificate`, and, before it enrolls,
`serving; the worker enrolls with its invite when it starts`. A coordinator
of another Dagu fails the handshake with the message of
[Messages](#messages) for the worker's case, such as
`Handshake: failed, coord.example.com:50055 belongs to a different Dagu (its CA does not match the invite)`.

### Configuration Conflicts

A process whose settings contradict each other exits with code 1 at start
and prints the message:

| Settings | Message |
| --- | --- |
| `worker.invite` with `peer.insecure: true` | `worker.invite needs TLS: remove peer.insecure: true` |
| `worker.invite` with `peer.cert_file`, `peer.key_file`, `peer.client_ca_file`, or `peer.skip_tls_verify: true` | `worker.invite needs the built-in CA: remove <setting> or the invite` |
| `worker.invite` with a `peer.ca_cert_file` whose pin differs from the invite's | `peer.ca_cert_file is not the CA that worker.invite names: remove peer.ca_cert_file or use an invite from this CA` |
| `peer.ca_cert_file` or `peer.ca_key_file` with `peer.cert_file`, `peer.key_file`, or `peer.client_ca_file` | `use the built-in CA (peer.ca_cert_file, peer.ca_key_file) or your own certificates (peer.cert_file, peer.key_file, peer.client_ca_file), not both` |
| `peer.ca_cert_file` with `peer.skip_tls_verify: true` | `peer.skip_tls_verify turns off the check that peer.ca_cert_file makes: remove one` |
| `peer.ca_key_file` without `peer.ca_cert_file` on a coordinator | `peer.ca_key_file needs peer.ca_cert_file` |
| `peer.ca_cert_file` without `peer.ca_key_file` on a coordinator | `peer.ca_cert_file needs peer.ca_key_file on a coordinator` |
| A single-use invite with a data directory the worker cannot write | `a single-use invite needs a writable data directory: use a reusable invite, or make <path> writable` |

- `worker.invite` with `peer.token` is not a conflict. The worker starts,
  enrolls, and stops sending the token once it holds a certificate.
- A single-use invite's kind is known only to the coordinator. A worker that
  cannot write its data directory says so in `Enroll`, and the coordinator
  refuses a single-use invite without consuming it. The worker then exits
  with the message above.
- Each row involves a key that is new with this spec, so no configuration
  that starts today fails.
- A worker that holds a certificate and has `peer.insecure: true`, without
  `worker.invite`, is not a conflict: row 1 applies, as
  [Worker Start](#worker-start) states.

### Bring Your Own Certificates

- A coordinator with own certificates exits with code 1 at start when the
  key does not match the certificate, naming both files.
- It warns at start when the certificate does not name the address it
  advertises: `coordinator.advertise`, else the detected hostname, else
  `coordinator.host` when no hostname is detected. It also warns when the certificate has expired or
  expires within 14 days.
- A process that serves and calls with the same `peer.cert_file` while
  `peer.client_ca_file` is set, such as `start-all`, warns at start when the
  certificate does not allow client authentication. It does not fail: its
  local runs work, and dispatching to workers would fail.

### User Interface

#### Add Worker

- **Add worker** is in System status, in its Workers section, for admins. It reads join
  readiness and creates the invite on the server that serves the page.
  While System status shows a remote node, **Add worker** is disabled and
  says to switch to the local server.
- Step 1 shows each coordinator whose join readiness is not ready. `<port>`
  below is the reported `port`:
  - While `loopbackOnly`, the change for how Dagu was started:
    - in Kubernetes: for `hostSource` `env` or `flag`, the change below;
      otherwise `DAGU_COORDINATOR_HOST=0.0.0.0` on the coordinator's
      workload. A coordinator in its own pod shares its storage with the
      scheduler and the web UI, so all three need a volume they can each
      write; worker pods keep their own volumes. With the
      Helm chart, that is `deploymentMode: distributed`: an existing
      `ReadWriteOnce` claim cannot change its access mode, so its data moves
      to a `ReadWriteMany` claim, and `persistence.existingClaim` and
      `persistence.accessMode: ReadWriteMany` are set before the upgrade, as
      the chart's README describes
    - in a container: recreate it with `-p <port>:<port>`, and with
      `-e <variable>=0.0.0.0`, where `<variable>` is the `hostSource`
      variable or `DAGU_COORDINATOR_HOST`. A flag wins over a variable, and
      a variable over a config file, so for `hostSource` `flag` the change
      to that flag replaces `-e`
    - for `hostSource` `env` or `flag`: that variable or flag with the
      value `0.0.0.0`
    - otherwise: the file `hostSource` names, else `configFile`, and to set
      `host: 0.0.0.0` inside its `coordinator:` block, adding the block if
      the file has none. It offers no block to append, which could repeat
      the key
  - Without `builtinTLS`, that invites need the built-in CA, and for
    `builtinTLSReason` `ownCertificates`, that the coordinator uses
    `peer.cert_file` and `peer.key_file`, or for `caUnavailable`, that it
    could not create or read its CA and to see its start warning.
  - Each change needs a restart.
- The dialog explains a refused call by `details.reason`, and a coordinator
  that did not report by `errorReason`, in its own words with the change to
  make. It never shows the message of the server or of a coordinator.
- Step 1 keeps, even when ready, the reminder to publish port `<port>` in a
  container, and in Kubernetes the statement that workers outside the
  cluster need the coordinator Service to be of type `LoadBalancer` or
  `NodePort`.
- The dialog reads join readiness when it opens, again when the server is
  back after a restart, and when the admin asks to check again. It does not
  poll. The server is back when System status's `/workers` refresh succeeds
  after it failed. The dialog also reads join readiness each time the
  admin returns to its window, once for the return's focus and visibility
  events, also when ready, since a restart can be quicker than that
  refresh and change the port. The newest reading wins over one still
  running. Step 3 waits for each reading.
- Step 2 is a required address field. It starts once, when the first
  reading arrives, with `lastInviteAddress`, or with `advertise`, or
  empty. It suggests `addresses`, and none in a
  container, where it asks for the address of the machine that runs the
  container. It never guesses a host from the machine's name, a container
  ID, or the browser's host; an explicit `advertise` may be a DNS name.
- In Kubernetes, step 2 first asks where the workers run, with neither
  answer chosen, since an advertised address is often a Service name that
  only pods in the cluster resolve. Inside this cluster starts with the
  address a pod advertises, or empty when none does. It asks the admin to
  check that worker pods can reach the address, and says that workers in
  another namespace need the namespace-qualified Service address, such as
  `dagu-coordinator.<namespace>.svc:50055`.
  Outside the cluster empties the field and asks for the load balancer's
  address, or a node's address and the assigned node port. Either answer's
  hint replaces the container hint of a container that reports beside the
  pod. Step 3 waits for the answer. The field's description names the
  hint and any refusal.
- The field holds `host:port`, trimmed of surrounding white space as the
  MCP action trims it, and keeps a pasted line break, which the rule below
  refuses inside the address. Its starting value and each suggestion pass the rule
  below, and an advertised address takes the `port` of the
  coordinator that reported it. A later reading never changes the field,
  also when the last pod stops reporting. When the endpoints the
  coordinators report moved since the reading the field came from, and
  the field holds none of them, step 2 says which endpoint the
  coordinator now reports, compared with the host in lowercase; only one
  that passes the rule below is offered. **Use this address** or a
  suggestion puts an endpoint in the field and makes its reading the one
  later readings compare with.
- Step 2 refuses an address that a worker on another host cannot dial: one
  that is not `host:port` with a port from 1 to 65535 written without a
  sign or leading zero; whose host is not an IPv4 address, an IPv6
  address in brackets without a zone, or a host name of dot-separated
  labels of letters, digits, underscores, and inner hyphens, at most 63
  characters each and 253 in all, with no trailing dot; or whose host is `0.0.0.0`,
  `[::]`, a loopback, link-local, multicast, or broadcast address,
  `localhost`, a container ID (12 or 64 lowercase hexadecimal
  characters), or text shaped like an invite.
  `POST /api/v1/workers/invites` checks only the form, the same
  `host:port` rule without the reachability checks, since automation may
  reach the coordinator through a tunnel.
- Step 3 and the MCP action refuse a worker label that a worker would
  refuse at start, by the worker's own parsing and label rules: each label
  is one `key` or `key=value`, a key holds only letters, digits, `-`, `_`,
  and `.`, a value only those and `/`, and each key appears once, compared
  without case. They also refuse `os` and `arch`, which a worker sets from
  its own host. A label entry holds no comma. A refusal names the label by
  its position, the later one for a repeated key, never by its text. A
  line break within a key or a value breaks the rules, and one next to
  `=` or around a label is trimmed. The commands carry the address
  without the space and line breaks around it, and each label in
  canonical form, `key` or `key=value`, with the space and line breaks
  around its key and value removed, as the worker drops them.
- Step 3 offers a new invite only after steps 1 and 2, and not while a
  reading of step 1 runs, as after a restart; readiness gates only Create
  invite, and invites already made stay in view. Its tab sets the invite
  kind:

  | Tab | Invite | Command |
  | --- | --- | --- |
  | Linux | Single use by default | `dagu worker` with `--worker.coordinators`, `--worker.labels` when given, and `--worker.invite` |
  | Docker | Single use by default | `docker run` with `-v dagu-worker:/var/lib/dagu` and `DAGU_WORKER_INVITE` |
  | Kubernetes | Reusable only | A Secret with the invite, and a Deployment that maps it to `DAGU_WORKER_INVITE` and whose data directory is an `emptyDir` |

- Labels and the address go into the command, not the invite.
- The commands quote each argument a POSIX shell treats specially, so an
  IPv6 address keeps its brackets. The manifest's container arguments
  write each `$` as `$$`, so no argument expands a variable such as
  `DAGU_WORKER_INVITE`, and only the Secret holds the invite.
- The manifest names its Secret `dagu-worker-invite-<id>` and its
  Deployment and pod label `dagu-worker-<id>`, where `<id>` is the whole
  invite ID in lowercase, so another invite's manifest in the same
  namespace adds a worker instead of replacing one. An ID that is not a
  UUID keeps only its letters, digits, and hyphens, without a hyphen at
  either end, and at most 44 characters, so each name fits Kubernetes.
- The container commands run `ghcr.io/dagucloud/dagu:<tag>`, where `<tag>`
  is the server's version without its leading `v`. A release tagged
  `vX.Y.Z` or `vX.Y.Z-<prerelease>` publishes that image. A version has a
  published image when it matches `^[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9_.-]*)?$`
  and has at most 128 characters, unless it is a development build:
  `0.0.0`, or a version ending in a `git describe` suffix such as
  `-12-g1a2b3c4` or in `-next`, which no release is tagged with. A server
  without a published image, such as one whose version is `dev`, gets no
  container command, and step 3 says so.
- Workers on one Docker host each need their own volume: a second worker
  on `dagu-worker` finds the first one's lock. Step 3 says to change the
  volume name for each further worker on the host.
- The dialog waits on the page's existing `/workers` refresh for a worker
  with the invite's ID, and then shows its ID and labels. Closing the dialog
  keeps the invite.
- The dialog lists each invite it created until it closes, newest first
  and open, each with the address, kind, tab, and labels it was made
  with, its command, and its wait. The form only feeds the next invite:
  changing the address or the labels never changes a command made
  before. The dialog stays open while an invite request is pending, and
  the address, the labels, the tab, and the invite kind hold until it
  ends. One status region, mounted outside what readiness hides, says
  that the invite is being created and then that it was. A new invite
  moves the focus to its command's copy button only if the focus is
  still where the request left it. At 60 seconds without a worker each
  invite reads `/workers` once
  itself, since the page's refresh may be paused; a failed or partial read
  says the list could not be read.
- When no worker arrives within 60 seconds and a complete read of
  `/workers` finds none, it lists the usual causes (a firewall or security
  group closes the port, a container does not publish it, the address is
  not reachable from the worker) and a diagnostic for the tab, built from
  the invite's address and ID: `dagu worker --check` on the worker host
  for Linux and Docker, and `kubectl logs` for the invite's Deployment in
  Kubernetes. On Linux the check runs with each inherited `DAGU*`
  variable removed by `env -u` and a new empty `DAGU_HOME`, so no
  inherited invite, data directory, or other Dagu setting stops it before
  it dials, while the shell's proxy settings stay. It starts only once
  that directory exists, and removes it on exit, keeping the check's
  exit status, also in a shell with `set -e`.

#### Workers Page

The Workers page is the list of workers on System status.

- The `Connection` column shows `Certificate`, `TLS`, or
  `Plaintext · <reason>` with the change to make below it. A list too
  narrow for the column shows the same line under the worker ID:

  | `plaintextReason` | Shown | Change |
  | --- | --- | --- |
  | `peer.insecure` | `Plaintext · peer.insecure: true in its config` | `Remove peer.insecure: true to use TLS` |
  | `no TLS source` | `Plaintext · no TLS source` | `Set peer.ca_cert_file to use TLS` |
  | `tls failed on the network path` | `Plaintext · TLS failed on the network path` | `Let its network path pass TLS` |
  | `older version` | `Plaintext · older version` | `Upgrade it to use TLS` |

  A worker with `no TLS source` shows the change
  `Restart it with an invite to use TLS` instead, since only a worker takes
  an invite. For an admin on the local node, that change opens
  **Add worker**.

  `Plaintext` links to the transport security documentation. It is a
  neutral line with no alert. A worker without `connection` shows
  `Connection not reported`.
- **Remove** is on `certificate` workers with a `certificateId`. A worker
  without `connection` gets no Remove and no line. On the local node, when
  the list has a `tls` or `plaintext` worker, a line below the list says
  that Remove
  applies only to workers that joined with an invite. The same line says
  that a `tls` or `plaintext` worker, which includes a worker on its own
  certificates, has no Remove, and how to stop one: on its host, or by
  changing what the coordinator accepts from it.
- The confirmation and **Stop runs now** act on what the list showed when
  the admin opened them: the worker's `certificateId`, the workers on that
  certificate, and their runs. A refresh never changes what they offer. It
  only locks them, with "This worker changed. Close and confirm again.",
  when it shows another certificate or none, a removal started since, no
  row for the worker, or a read that failed or carried coordinator errors.
  A locked dialog sends nothing and stays locked.
- A failed read of the workers list, or a list answer that carries
  coordinator errors, shows the page's own words in the list and raises
  no page notice. A list answer with `errorReason` names that reason's
  cause and change, and the list's counts are left out until a read
  without errors. The confirmation drops the warning about
  a reusable invite once it expires, on the same clock as the invites list.
- After a refused request, the confirmation and **Stop runs now** take
  no second one: they say to close and confirm again from the list. Enter
  confirms only on the confirm button.
- A removal answered `removing` or `removed` counts as accepted, also when
  another admin started it or the certificate was revoked already. Any
  other answer is a failure.
- The confirmation and **Stop runs now** close by themselves when every
  step they took succeeded. Otherwise only the admin closes them. While a
  request is under way, which for the confirmation includes the invite
  delete after the removal, the dialog shows what was submitted in place
  of its choices, and Cancel and the close button are unavailable.
- A removal revokes the certificate and Stop cancels its runs, so both
  dialogs name every worker on the certificate when there are several,
  and list their runs, each by its DAG and run ID and a child run also by
  its root run. They say that a run the list does not show gets a cancel
  request too. With runs, the confirmation offers
  **Remove after its runs finish** (`finish`, the default) and
  **Stop its runs and remove** (`stop`), which sends a cancel request to
  each run on the certificate and removes the worker within two minutes,
  whether or not its runs have ended. **Stop runs now** says the same. A
  `removing` worker shows `Removing (<n> runs left)`, or
  `Removing (1 run left)`, and **Stop runs now** while it has runs. The
  count comes from the page's existing `/workers` refresh.
- For a worker on a reusable invite that is still active, the confirmation
  says the invite still admits new workers, names the other workers that
  use it, and offers to delete it. An invite the page's list lacks is read
  once more before the removal can start. When the invites cannot be read,
  the confirmation says so and offers to read them again, and the removal
  stays available; the latest read decides, so an invite from an earlier
  read is not shown after a failed one. The invite is deleted only after the server accepted
  the removal, never before. When that delete fails, the confirmation says
  the removal was accepted and the invite was not deleted, and offers to
  delete that same invite again; it closes once that delete succeeds.
  From the accepted removal on, the confirmation shows and acts on the
  invite recorded then, whatever the list shows later.
- For a worker with `environment: kubernetes`, the confirmation says that
  if a Deployment manages the pod, the pod keeps restarting until the
  Deployment is scaled down. A replacement pod
  can join again while its reusable invite is active, so the confirmation
  offers to delete the invite as well.
- **Invites** lists invites with kind, a short ID, creator, creation and
  expiry times, use count, and last use, and deletes one. The confirmation
  names the invite by its short ID, kind, and creation time. An invite that
  was used up or expired shows as such for 7 days after it ended, then
  leaves the list, also while the page's refresh is paused.
- The list reads the invites once the page's first workers list arrived,
  when the page opens or shows another node, when its refresh resumes or
  is run by hand, after a delete, after an invite is created in Add
  worker, and once 5 seconds after the last of the workers that join. A
  join is a worker ID, certificate, or invite the list did not show
  before, so a worker that leaves and comes back is no join. The list
  reads nothing while the tab is hidden, and does not retry a failed read
  on its own. A delete reads the local invites again when it ends, and so
  does a created invite, also after a switch to another node and back.
  Reads asked for while the tab is hidden run as one once it shows, and
  reads asked for during a read share it, except that a read started
  before a delete, a created invite, a join, or a new baseline, as on a
  return to a node, does not answer for after it. A list whose workers
  could not be read takes an empty list as its baseline. An invite's state
  turns with its expiry on the same clock. On a remote node, a 403 says
  the credentials this server uses for that node lack admin access there.
  Only the last read of a node shows its list or its failure.
- On a remote node, the page lists the invites and the workers but offers
  no **Delete**, **Remove**, or **Stop runs now**, since the server refuses
  them for a remote node. Above the invites, and below the workers when one
  of them would have Remove or is removing, a line says to open the Dagu
  UI of that node to use them.
- A refused call shows its cause and the change to make, chosen by the
  `details.reason` of a 409 or a 503, else by the HTTP status. For
  `coordinator_refused` and for a reason the page does not know, whose
  cause only the server names, the server's message follows as a quoted
  detail line, never as the cause. The page shows no other server message,
  and none in a page notice. An answer other than a 2xx is a failure, and
  so is a list read whose 2xx answer has no `invites` list; a delete
  succeeds with its empty 204. A 404 of the list says the selected server
  does not offer worker invites.
- System status lists the [h2c callers](#h2c-callers) under each
  coordinator, with host, the line and change of the table above, and the
  time of the last call. It uses its existing fetch of
  `GET /api/v1/services/coordinator`.

#### MCP Action

- `dagu_execute` with `action: add_worker`, admin only, returns join
  readiness, and creates an invite when every coordinator is ready, with
  the fields of the `POST /api/v1/workers/invites` body: `address`,
  `reusable`, and `expiresIn`. `labels` go into the commands.
- Without `address`, it creates no invite, as the dialog shows step 3 only
  after step 2.
- It checks that the caller is an admin, then its input, then asks the
  coordinators. It refuses a `dagu_execute` field it does not take, such
  as `name`, an `address` and `labels` as step 2 and step 3 do, an
  `address` or label that holds invite text, and an `expiresIn` that
  `POST /api/v1/workers/invites` would refuse, with `invalid_tool_input`,
  before asking any coordinator. A refusal does not repeat the text it
  refuses, and an unknown field whose name holds invite text is refused
  without its name.
- `coordinators` holds, for each coordinator, `ready`, its report or
  `error` and `errorReason` as join readiness gives them, the `changes` of
  step 1 while it is not ready, and the `notes` that step 1 keeps even when
  ready. `addressOptions` holds `initial`, the value step 2 starts with, and
  `suggestions`, the addresses step 2 suggests, each one that step 2
  accepts.
- While a coordinator is not ready, or does not report, it creates no
  invite.
- The result that creates the invite holds `inviteId`, `invite`, `kind`,
  `expiresAt` when the invite expires, and `commands`: `linux`, `docker`,
  and, for a reusable invite only, `kubernetes`, as step 3's tabs give
  them. On a server with no published image, `commands` holds only
  `linux`, and `imageUnavailable` says why.
- Only the result that creates the invite contains it. Each call is in the
  audit log, including one refused for its `address`, `labels`, or
  `expiresIn`, and the entry of the call that creates an invite has its
  ID. The entries record no string the caller sent. A call that is not
  valid tool input, such as an unknown field or a value of the wrong type,
  is refused before it is audited, as for every `dagu_execute` action.
- It is for local MCP callers only: a signed-in admin or an admin API key
  on the server's MCP endpoint. It follows the access rule of the worker
  REST API, so with `auth.mode: none` any local MCP caller may use it. A
  call that Dagu Cloud carries over the relay runs below admin, as
  [RFC 002](../rfcs/002-dagu-cloud-connector.md) keeps every relay call,
  so it gets `unauthorized`, is audited, and creates no invite. Dagu Cloud
  creates no worker invite.
- A non-admin gets `unauthorized`. No coordinator running or reachable, or
  a coordinator that refuses the server, gives `resource_unavailable` with
  the message of [REST API](#rest-api). Only coordinators of an earlier
  release give `conflict`. An error that the REST API gives a reason
  carries it as `reason`. A create refused for `own_certificates` or
  `ca_unavailable` gives `conflict` with the message step 1 shows for that
  reason, not the coordinator's.

### Secrets in Output

- No CA key, worker key, or peer token appears in an API response, CLI
  output, MCP result, log line, audit entry, or Dagu Cloud report.
- An invite appears only in the output of the call that creates it: the
  `POST /api/v1/workers/invites` response, the `dagu worker invite` output,
  or the MCP result that creates it. That output may show it more than
  once, such as the invite and the command that carries it. No later
  response, listing, log line, audit entry, or report contains it.

### Versions

| Coordinator | Client | Result |
| --- | --- | --- |
| Predates this spec | Any client without an invite | No CA and no registry field, so the client uses h2c |
| This spec | Predates this spec | The coordinator serves h2c on the same port |
| Predates this spec, beside one of this spec | Invite worker | The worker counts the older coordinator as unavailable and tries the next |
| Downgraded | Invite worker | The worker fails until it gets `peer.token` and `peer.insecure: true`, and loses `worker.invite`. Clients on the peer token keep working |
| Downgraded, its published CA certificate left behind | Client on the peer token | The older coordinator's registry entry has no `"tls": "builtin"`, so the client uses h2c. A client that dials before the entry changes falls back on the failed handshake |

- A remote worker keeps its configuration until it gets an invite.
- A worker certificate with no expiry date, which builds before
  [Renewal](#renewal) issued, stays valid and is never renewed.
- No run data, index, or migration changes.

## Constraints

- A coordinator rereads the revoked and `removing` sets every 30 seconds.
  Each removal with `stop` has its own deadline, 2 minutes after the stop
  request's write, at which the coordinator only revokes it, apart from the
  rereads, the cancel requests, and every other removal; a revocation
  write that fails is tried again at most every 5 seconds, for that
  removal alone. It prunes certificate and ended invite records once a
  day. A worker checks its certificate's expiry once a day and calls the
  coordinator only when renewal is due, about once every 30 days, and at
  most once an hour after a failed renewal. Nothing else in this spec runs
  on a timer. A worker's certificate lock needs no refresh.
- The reread reads the records of `removing` and `revoked` certificates
  only, so its cost grows with removed workers, not with enrollments.
- A client that uses the published CA certificate reads it and the registry
  when it opens a connection. Connections are long-lived, so this does not
  grow with runs.
- A coordinator with a peer CA checks that the published CA certificate
  exists each time it refreshes its registry entry, which it does already.
  It adds no timer.
- Join readiness is read only by the dialog, at the times
  [Add Worker](#add-worker) lists, and by `dagu worker invite`. Each read
  also reads the invite records for `lastInviteAddress`, so its cost grows
  with the invites that have not been pruned.
- The clients on a host that fell back try TLS again at most once per
  coordinator address per 10 minutes, or after a refusal of
  `coordinator.require_tls`. They write the window record only when a
  window opens or ends, and keep at most 64 windows per host.
- A connection on h2c without a TLS source reads the published CA
  certificate and the registry at most every 10 seconds.
- A heartbeat writes a certificate record at most once a day, at once
  when it reports a worker ID that `worker_ids` lacks, and at most once a
  minute for a returning worker ID or while the host or environment it
  reports changes. `worker_ids` holds at most 8 IDs. A coordinator passes
  each worker's heartbeat to the record at most once a minute, which reads
  the record and writes only as above, so the record orders worker IDs by
  when any coordinator last saw them.
- Each worker ID that a removal named or that enrolled keeps one small
  record that orders its enrollments and removals.
- Invites are read only at enrollment and when listed.
- The h2c callers take at most 64 entries per coordinator.

## Errors

### Messages

A worker prints the cause and the next step:

| Case | Message |
| --- | --- |
| The address does not answer | `Cannot reach coordinator at <host>:<port>`<br>`Check that the coordinator accepts workers from other hosts, that port <port> is open on the way, and that the address is right.` |
| `Enroll` refuses the invite | `The invite is invalid, expired, or already used`<br>`Get a new command from "Add worker". For several hosts, use a reusable invite.` |
| A coordinator with own certificates, for a worker that enrolls | `Coordinator at <host>:<port> serves TLS with its own certificates, so this worker cannot join it with an invite`<br>`Remove peer.cert_file and peer.key_file from the coordinator's config, so it serves built-in TLS.` |
| A reply to `Enroll` whose certificate is not for the request's key, does not chain to the invite's CA, allows more than client authentication, or names no certificate ID or invite ID | `Coordinator at <host>:<port> returned a certificate that does not match this worker's request`<br>`Check the coordinator address.` |
| A coordinator without built-in TLS, for a worker that enrolls | `Coordinator at <host>:<port> does not serve built-in TLS, so this worker cannot join it`<br>`Upgrade the coordinator, and check that its start line reads "Coordinator transport: built-in TLS".` |
| The CA in the handshake does not have the invite's pin | `<host>:<port> belongs to a different Dagu (its CA does not match the invite)`<br>`Check the coordinator address.` |
| A worker with a certificate and no `worker.invite` meets a coordinator whose CA did not sign that certificate | `<host>:<port> belongs to a different Dagu than the one this worker joined`<br>`Get a new command from "Add worker" to join it.` |
| The same with the `worker.invite` it enrolled with, or another invite from that CA | `<host>:<port> belongs to a different Dagu (its CA does not match the invite)`<br>`Check the coordinator address.` |
| The worker certificate is refused as revoked | `This worker was removed from the coordinator`<br>`Get a new command from "Add worker" to add it again.` |
| The same, in Kubernetes | `This worker was removed from the coordinator`<br>`Scale its Deployment down to stop it, or get a new command from "Add worker" to add it again.` |
| The worker certificate expired, and the worker has no `worker.invite` | `This worker's certificate expired`<br>`Get a new command from "Add worker" to add it again.` |
| The lock is held by a live worker | `Another worker uses this data directory`<br>`Give each worker its own data directory or volume.` |
| The coordinator refuses h2c | `The coordinator requires TLS`<br>The change for the h2c reason, as [Require TLS](#require-tls) states |

A client refused by `coordinator.require_tls` after a fallback also logs the
handshake error that caused the fallback.

### Cases

| Case | Result |
| --- | --- |
| A configuration conflict | The process exits with code 1 at start, with the message of [Configuration Conflicts](#configuration-conflicts) |
| `peer.ca_cert_file` that is not a CA certificate, whose key usage does not allow certificate signing, or a CA key that does not match it | The coordinator exits with code 1 at start, naming the files |
| Own certificates whose key does not match | The coordinator exits with code 1 at start, naming both files |
| `dagu peer init` into a directory with one of its files | Exits with code 1, writing nothing |
| A server certificate that does not verify, or lacks `coordinator.dagu.invalid` | The call fails. The client does not fall back. The only exception is a certificate on an [unlisted address](#unlisted-addresses) that does not chain to the published CA certificate. One that chains to it but lacks `coordinator.dagu.invalid` fails |
| A transport-level handshake failure of a worker certificate client or an invite worker | The call fails. The worker tries the next coordinator |
| An invite worker and a coordinator without built-in TLS | The worker counts it as unavailable and tries the next |
| A coordinator that cannot create or read its generated CA | A warning, and the coordinator serves h2c only, as [Peer CA](#peer-ca) states. With `coordinator.require_tls: true`, it exits with code 1 at start |
| No coordinator reachable for an invite worker | The worker keeps retrying as it does today, logging the message of the last failure |
| `Enroll` refuses the invite, no reachable coordinator has the invite's pin, or no reachable coordinator's CA signed the worker's certificate | The worker exits with code 1 and the message of [Messages](#messages) |
| A worker setting that stops the worker at start, such as an invalid label, a health check port in use, or a lock that cannot be taken | The worker exits with code 1 before it enrolls, so it uses up no invite |
| `peer.insecure: false` without a TLS setting or a TLS source | The process exits with code 1 at start with `TLS enabled but no certificates provided`, as before this spec |
| `Enroll` over h2c | `Unauthenticated`: `enrollment needs TLS` |
| `Enroll` with an invite that has ended or does not exist | `PermissionDenied`: `the invite is invalid, expired, or already used` |
| `Enroll` with a single-use invite from a worker that cannot keep its certificate | `FailedPrecondition`; the invite is not consumed |
| `Enroll` with a certificate signing request that cannot be read, whose signature does not verify, or whose key is not ECDSA P-256 | `InvalidArgument`; the invite is not consumed |
| `Enroll` with the key of a `removing` or revoked certificate | `PermissionDenied`: `this key belongs to a removed worker` |
| `Enroll` of a worker ID that a removal ran for alongside it | `PermissionDenied`: `this worker was removed while it enrolled; enroll it again`. The rejected certificate is revoked, so its key is refused, and a single-use invite is spent: a new enrollment needs a new key, together with a reusable invite that is still valid or a new invite |
| A call with a revoked worker certificate | `Unauthenticated`: `this worker was removed from the coordinator` |
| A call with an expired worker certificate, other than `Enroll` | `Unauthenticated`: `the worker certificate expired: enroll the worker again` |
| `RenewCertificate` without a worker certificate | `Unauthenticated` |
| `RenewCertificate` with a `removing` certificate, one whose record was pruned, or one with no expiry date | `FailedPrecondition`; nothing is issued |
| A call with a worker certificate to a coordinator that could not yet read the revoked set | `Unavailable`, so the worker tries again or tries the next coordinator |
| A removal of a worker on the peer token | `FailedPrecondition`, saying to stop the worker on its host or to change the peer token |
| An acceptance of a task by a worker whose certificate is `removing` | Not accepted. Refused before its lease is written, the task returns to the queue when its claim expires; refused after, it ends through the stale-lease check. A retry of an acceptance that holds its lease goes on, as [Removal](#removal) states. When the certificate is `revoked`: `Unauthenticated`, with the message above |
| A removal of a worker ID that no heartbeat or certificate names | `NotFound` |
| A call over h2c with `coordinator.require_tls: true` | `Unauthenticated`, with the message of [Require TLS](#require-tls) |
| Any other call without a credential, with `coordinator.require_token: true` | `Unauthenticated`, with the message of [Credentials](#credentials) |
| An invite, removal, or join readiness call without the peer token | `Unauthenticated` |
| An invite, removal, or join readiness call with a worker certificate | `PermissionDenied` |
| An invite call or `Enroll` on a coordinator without a peer CA | `FailedPrecondition`, with the message of [Coordinator Calls](#coordinator-calls) |
| `POST /api/v1/workers/invites` with an invalid `expiresIn` or `address` | `400`, naming the field |
| An invite or removal endpoint called by a non-admin | `403` |
| `dagu worker invite` without the peer token | Exits with code 1, saying to set the same `peer.token` on the calling host |
| `dagu worker invite` while a coordinator is not ready | Exits with code 1 and prints the change to make |

## Examples

### `start-all` After the Upgrade

A `start-all` from a config without `peer` keys:

```text
Coordinator transport: built-in TLS and h2c (from the generated CA)
Peer transport: built-in TLS (from the coordinator's data directory)
```

The data directory holds the generated CA and the published CA
certificate. The scheduler, the server, and local runs call the coordinator
over TLS. The same data directory started again keeps the same CA.

### Two Transports on One Port

A coordinator of this spec on port 50055. A worker that predates this spec,
with `peer.insecure: true`, and a worker of this spec that shares the data
directory, with `worker.coordinators: coordinator:50055`, both connect.

- `GET /api/v1/workers` shows the old worker with `connection: plaintext`
  and `plaintextReason: older version`, and the new one with
  `connection: tls`.
- With `coordinator.require_tls: true`, the old worker's calls fail with the
  [Require TLS](#require-tls) message, and the new one keeps working.

### Ignored File

A worker on another host, sharing no data directory:

```yaml
peer:
  client_ca_file: /etc/dagu/ca.crt
worker:
  coordinators: coord.example.com:50055
```

```text
Peer TLS setting ignored: peer.client_ca_file (/etc/dagu/ca.crt) has no effect while peer.insecure is not false; set peer.insecure: false to use it
Peer transport: h2c (from no TLS source)
```

The worker connects over h2c, as before the upgrade.

### Plaintext Proxy

A worker shares the data directory, and its path to the coordinator passes
a proxy that expects plaintext gRPC.

```text
Peer transport: built-in TLS (from the coordinator's data directory)
Peer transport to coordinator:50055: h2c (from tls failed on the network path)
```

The worker keeps working over h2c and sends
`dagu-peer-h2c-reason: tls failed on the network path`. The Workers page
shows `Plaintext · TLS failed on the network path`. After 10 minutes, its
next call opens a new connection that tries TLS again.

### Single-Use Invite

1. `dagu worker invite --address 192.168.1.20:50055` prints an invite.
2. `dagu worker --worker.coordinators=192.168.1.20:50055 --worker.invite=<invite>`
   on host A logs `Peer transport: built-in TLS (from worker.invite)`,
   enrolls, and keeps its certificate for later starts. The invite's
   `use_count` is 1.
3. Host A restarts the worker. It logs
   `Peer transport: built-in TLS (from worker certificate)` and does not
   call `Enroll`.
4. Host B runs the same command and exits with
   `The invite is invalid, expired, or already used`.

### Remove With Running Runs

Worker `worker-a1` holds a certificate and runs two tasks.

1. `POST /api/v1/workers/removals` with
   `{"workerId": "worker-a1", "certificateId": "<its certificate>"}`
   returns `{"state": "removing"}`. The Workers page shows `Removing (2 runs left)`.
2. `Poll` gives `worker-a1` no task. Both runs finish and report their
   status.
3. Once `worker-a1` holds no task, by the coordinator's count, and at
   least 30 seconds have passed since the removal, the certificate is
   revoked. The worker's next call fails, and it exits with
   `This worker was removed from the coordinator`.
4. A restart of `worker-a1` with the same invite exits with the same
   message. A restart with a new invite enrolls with a new key.

### Two Workers on One Volume

Two containers mount `dagu-worker:/var/lib/dagu`, with one reusable invite.
The first enrolls and holds the lock. The second waits 30 seconds while the
first holds the lock, also while it is paused, then exits with code 1 and
`Another worker uses this data directory`.

### Configuration Conflicts

```text
$ dagu worker --worker.invite=dagu1.<pin>.<secret> --peer.insecure=true
worker.invite needs TLS: remove peer.insecure: true

$ dagu coordinator --peer.ca-cert-file=ca.crt --peer.ca-key-file=ca.key --peer.cert-file=server.crt --peer.key-file=server.key
use the built-in CA (peer.ca_cert_file, peer.ca_key_file) or your own certificates (peer.cert_file, peer.key_file, peer.client_ca_file), not both
```

### `dagu peer init`

```text
$ dagu peer init --out ./peer
peer/ca.crt
peer/ca.key
peer/token

$ dagu peer init --out ./peer
peer/ca.crt exists; dagu peer init writes no file over an existing one
```

The second run exits with code 1.

## Conformance

Black-box tests go in `conformance/spec108_peer_transport/`. Each part of
#4292 adds the tests for the behavior it implements: h2c and TLS on one
port, `start-all` on TLS after the upgrade with no setting, the fallback
behind a plaintext proxy, enrollment, a restart that does not consume a
single-use invite, **Remove** holding across a restart, revocation of an
open connection, and a second worker refused on one data directory.
