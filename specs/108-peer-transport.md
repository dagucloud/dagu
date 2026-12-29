# Spec 108: Peer Transport and Worker Invites

A Dagu coordinator sends runs to workers, and workers can be on other hosts. This spec defines how these
processes connect safely: how the traffic is encrypted, how a worker joins, and how an operator removes a worker.

## Scope

This spec defines:

- how a worker on another host joins with an invite, and how it gets and renews its certificate
- how an operator removes a worker, and what happens to its runs
- when Dagu processes use TLS between them, and when they use plaintext
- the settings under `peer`, the key `worker.invite`, and the keys `coordinator.require_tls` and
  `coordinator.require_token`
- the commands `dagu worker invite`, `dagu worker --check` and `dagu peer init`
- the API endpoints, the pages of the web UI and the MCP action for invites and removals

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The MCP tool that has the action `add_worker` | [Spec 036](036-mcp-execute-tool.md#adding-a-worker) |
| Which workers are nodes, and when a worker is offline | [Spec 088](088-node-inventory.md#worker-nodes) |
| Runs that are bound to one worker | [Spec 089](089-node-targeting.md#runs-bound-to-a-worker-node) |
| Namespaces, and what a worker sees of them | [Spec 102](102-namespaces.md) |
| Which connection tokens a worker gets | [Spec 107](107-connections.md#workers) |
| The coordinator of Dagu Desktop | [Spec 110](110-desktop-mode.md) |
| Which identity tokens a worker gets | [Spec 116](116-workload-identity.md#runs-on-workers) |

This spec does not cover HTTPS for the web UI and the API, the HTTP health endpoints, a coordinator behind NAT, or
the values of the Helm chart.

## Goal

An operator adds a worker on another host with one copied command. The connection is encrypted, and each side knows
who the other is. The operator handles no certificate files.

- **Removing a worker keeps it out.** Other workers are not affected.
- **An upgrade breaks nothing.** Older processes and processes without TLS go on working, until the operator
  decides to refuse plaintext.
- **Every refusal names the cause and the next step.**

## Terms

- **DAG**: a workflow, written in a YAML file. A **run** is one execution of a DAG.
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The coordinator is the
  Dagu process that sends runs to the workers.
- **Data directory**: the directory where a Dagu process keeps its files, set by `paths.data_dir`. Coordinators that
  work together share one.
- **Plaintext**: a connection without encryption. Log lines and some messages call it `h2c`.
- **Peer CA**: the certificate authority that signs the certificates of a coordinator and its workers. A coordinator
  creates one by itself.
- **Built-in TLS**: TLS with certificates from the peer CA.
- **Own certificates**: certificates that the operator gives the coordinator with `peer.cert_file` and
  `peer.key_file`. Such a coordinator has no built-in TLS.
- **Invite**: a text that lets a worker join. It starts with `dagu1.`.
- **Worker certificate**: the certificate that a worker gets when it joins with an invite.
- **Peer token**: a secret that all processes of one Dagu installation share. A process that has no worker
  certificate shows it to the coordinator.

## Connecting a worker on another host

1. **Let the coordinator accept other hosts.** By default, it listens only on its own host. Set another address,
   restart it, and open its port, `50055` by default, for the host of the worker. In a container, publish the port
   too.

   ```yaml
   coordinator:
     host: 0.0.0.0
   ```

2. **Create an invite** for the address at which the worker reaches the coordinator. Use **Add worker** in the web
   UI, the command below, the [API](#rest-api) or the [MCP action](#mcp-action):

   ```text
   $ dagu worker invite --address 192.168.1.20:50055
   Invite (single use, expires 2026-11-28T10:00:00Z):
     dagu1.<pin>.<secret>
   Run on the worker host:
     dagu worker --worker.coordinators=192.168.1.20:50055 --worker.invite=dagu1.<pin>.<secret>
   ```

3. **Run the printed command** on the host of the worker. The worker then appears in **System status** with the
   connection `Certificate`.

A worker that joins this way has these guarantees:

- **It knows the coordinator.** The invite names the peer CA. The worker checks the coordinator against it before it
  sends anything, the invite included.
- **The coordinator knows the worker.** Each worker has a certificate of its own, so an operator can remove one
  worker alone.
- **It never uses plaintext.** When TLS does not work, the connection fails.
- **It never sends the peer token.** The host of the worker does not need it.

Only settings under `peer` on the worker itself can undo this. See [Starting again](#starting-again).

**The open port.** An invite protects its worker. It does not close the port to others: by default, a process that
reaches the port can call the coordinator over plaintext and without a credential. To refuse such calls, set
[`coordinator.require_tls`](#require-tls) and [`coordinator.require_token`](#peer-token) on the coordinator:

```yaml
coordinator:
  host: 0.0.0.0
  require_tls: true
  require_token: true
```

## Settings

### On the coordinator

A coordinator needs only `coordinator.host` for workers on other hosts. The other settings are for special needs.

| Key | Default | Effect |
| --- | --- | --- |
| `coordinator.host` | `127.0.0.1` | The address that the coordinator listens on. `0.0.0.0` accepts connections on every network interface. |
| `coordinator.port` | `50055` | The port, for TLS and for plaintext. |
| `coordinator.advertise` | The host name | The address that the coordinator gives to processes that share its data directory. |
| `coordinator.require_tls` | `false` | Refuses plaintext. See [Require TLS](#require-tls). |
| `coordinator.require_token` | `false` | Refuses calls that have no credential. See [Peer token](#peer-token). |
| `peer.token` | Generated | The peer token. See [Peer token](#peer-token). |
| `peer.ca_cert_file`, `peer.ca_key_file` | Generated | The certificate and the private key of a peer CA that the operator supplies. See [Peer CA](#peer-ca). |
| `peer.cert_file`, `peer.key_file`, `peer.client_ca_file` | Unset | Own certificates. See [Bring your own certificates](#bring-your-own-certificates). |

### On a worker

A worker on another host needs `worker.coordinators` and `worker.invite`.

| Key | Effect |
| --- | --- |
| `worker.coordinators` | The coordinators, each as `host:port`. The worker tries them in order. |
| `worker.invite` | The invite with which the worker joins. After that, the worker uses its certificate, and the invite can stay in place. |
| `peer.ca_cert_file`, `peer.token` | A way to join without an invite. See the next section. |
| `peer.insecure` | Unset by default. `true` selects plaintext, and `false` rules it out. See [TLS or plaintext](#tls-or-plaintext). |
| `peer.cert_file`, `peer.key_file`, `peer.client_ca_file`, `peer.skip_tls_verify` | For a coordinator with own certificates. See [Bring your own certificates](#bring-your-own-certificates). |

### On other processes

Invites are only for workers. The scheduler, the web server and CLI commands also call the coordinator.

- **A process that shares the data directory of the coordinator** needs no setting. It finds the certificate of the
  peer CA and the peer token there, and uses built-in TLS. This holds for a worker too.
- **A process without that data directory** needs the certificate of the peer CA and the peer token:

  ```yaml
  peer:
    ca_cert_file: /etc/dagu/peer/ca.crt
    token: <the peer token>
  ```

  [`dagu peer init`](#dagu-peer-init) creates both, for the coordinator and for these processes.

`dagu start-all` connects to its own coordinator on the same host. This works also when the host cannot resolve the
address that the coordinator gives to others.

### Flags and environment variables

| Key | Flag | Environment variable |
| --- | --- | --- |
| `coordinator.host`, `coordinator.port` | `--coordinator.host`, `--coordinator.port` | `DAGU_COORDINATOR_HOST`, `DAGU_COORDINATOR_PORT` |
| `coordinator.advertise` | `--coordinator.advertise` | `DAGU_COORDINATOR_ADVERTISE` |
| `coordinator.require_tls` | None | `DAGU_COORDINATOR_REQUIRE_TLS` |
| `coordinator.require_token` | None | `DAGU_COORDINATOR_REQUIRE_TOKEN` |
| `worker.coordinators` | `--worker.coordinators` | `DAGU_WORKER_COORDINATORS` |
| `worker.invite` | `--worker.invite` | `DAGU_WORKER_INVITE` |
| `peer.token` | None | `DAGU_PEER_TOKEN` |
| `peer.insecure` | `--peer.insecure` | `DAGU_PEER_INSECURE` |
| `peer.ca_cert_file` | `--peer.ca-cert-file` | `DAGU_PEER_CA_CERT_FILE` |
| `peer.ca_key_file` | `--peer.ca-key-file` | `DAGU_PEER_CA_KEY_FILE` |

- `dagu coordinator`, `dagu worker` and `dagu start-all` take the `--peer.*` flags. `dagu worker` has no
  `--peer.ca-key-file`, because only a coordinator uses that key. Other processes read the configuration file and
  the environment.
- `peer.insecure` takes `true`, `false` or no value. No value is not the same as `false`.

Some settings contradict each other. The process then does not start. See
[Configuration conflicts](#configuration-conflicts).

## Invites

An invite has the form `dagu1.<pin>.<secret>`. `<pin>` identifies the peer CA, and `<secret>` admits the worker. The
invite contains no address, no labels and no worker ID.

Anyone who holds an invite can add a worker with it, until the invite ends. Dagu shows it only once, and stores no
copy of it. Every later list shows only its ID.

### Kinds

| | Single use | Reusable |
| --- | --- | --- |
| Admits | One worker | Any number of workers |
| Expires, when the creator gives no time | After 24 hours | Never |
| Ends | When a worker joins with it, when it expires, or when it is deleted | When it expires or is deleted |
| Needs a data directory that the worker can write | Yes | No |

- **An ended invite admits no worker.** Workers that joined with it before stay connected.
- **Several coordinators** share their invites. A single-use invite admits one worker in all of them.
- **An invite that was used up or expired** stays in the list for 7 days.

### Invite address

The dialog **Add worker**, `dagu worker invite` and the MCP action need the address that workers call. Dagu puts it
into the command for the worker, not into the invite. They take `host:port`:

- The host is a host name, an IPv4 address, or an IPv6 address in brackets. A host name can contain underscores, as
  the service names of Docker Compose do. It cannot end with a dot.
- The port is a number from 1 to 65535.

They refuse an address that a worker on another host cannot call: `localhost`, a loopback address, `0.0.0.0`,
`[::]`, a link-local, multicast or broadcast address, and the ID of a container.

The REST API checks only the form. A script may have a reason to use a local address, such as a tunnel.

## How a worker gets its certificate

The worker gets its certificate when it joins:

1. It starts with an invite and calls the first address in `worker.coordinators`.
2. It checks that the coordinator has a certificate from the peer CA that the invite names. If not, it does not send
   the invite.
3. It creates a private key and asks the coordinator for a certificate. The private key never leaves the worker.
4. The coordinator checks the invite and returns the certificate. From then on, the worker uses it for every call.

The worker keeps the certificate and the key in its data directory, so a restart does not need the invite again. The
runs that the worker executes use the same certificate.

**When the worker cannot join.** While no coordinator answers, the worker tries again and logs the last reason. When
the answer is final, such as a refused invite, it exits with code 1 and one of the [errors](#messages-of-a-worker).
With several coordinators, it goes on to the next one when a coordinator has no built-in TLS.

**A wrong setting does not use up the invite.** The worker first checks its other settings, such as its labels and
its health port. It asks for a certificate only when they are right.

### Worker certificate

- It is valid for 90 days, and the worker [renews](#renewal) it.
- It proves only that its holder is a worker. It cannot serve as the certificate of a coordinator, and it cannot
  sign other certificates.
- It replaces the peer token in all calls that a worker makes.
- It does not admit its holder to administration. These calls need the peer token: creating, listing and deleting
  invites, removing a worker, reading the [join readiness](#join-readiness), watching the screens of a worker, and
  managing the sandboxes on its host.
- It is not bound to a worker ID. `worker.id` can change without a new invite.

### Runs of a certificate

A worker with a certificate acts only for the runs that it accepted. The coordinator refuses these calls for another
run:

- reporting a status, a log or an artifact
- asking for a secret, a node or a runtime profile
- asking for a [connection token](107-connections.md#workers) or an
  [identity token](116-workload-identity.md#runs-on-workers)

DAG state, DAG definitions and the status of runs are protected in the same way in every namespace except the default
one. In the default namespace, every worker can use them.

In the list of workers, a worker sees only the workers that use the same certificate.

**Workers on the peer token** share one secret, so the coordinator cannot tell them apart. Each of them can act for
any run. Only some requests still need a proof that this worker has the run: those for connection tokens and identity
tokens, requests to a model, and calls of MCP servers through the coordinator.

### Starting again

What a worker does at a start depends on the certificate in its data directory and on `worker.invite`:

| Certificate | `worker.invite` | Result |
| --- | --- | --- |
| None | Set | It joins with the invite. |
| Valid | From the same Dagu, or not set | It connects with the certificate. The invite is not used up. |
| Valid | From another Dagu | It joins the other Dagu with the invite, and keeps the new certificate. |
| Refused, because the worker was removed | Another invite than before | It joins again, and keeps the new certificate. |
| Refused, because the worker was removed | The same invite, or not set | It exits. See [Removed worker](#removed-worker). |
| Expired | Set | It joins again with the invite, if the invite has not ended. |
| Expired | Not set | It exits. |
| From another Dagu than its coordinators | From the Dagu of the certificate, or not set | It exits. |

Two more rules apply:

- **A certificate that the worker cannot read** stops the worker, and the error says how to recover. The worker does
  not use the peer token in its place.
- **`peer.insecure: true` turns the certificate off.** The worker then uses plaintext and the peer token, and logs a
  warning. With `peer.insecure: false` and [own certificates](#bring-your-own-certificates), it does not use the
  certificate either. It then uses TLS with its own certificates, without a warning.

### One data directory per worker

Each worker that joined with an invite needs a data directory of its own. A second worker on the same directory waits
at most 30 seconds, in case the first one is just stopping. Then it exits with code 1. For Docker, this means one
volume per worker.

A worker that ends, also in a crash, frees its data directory at once. There is one exception: when a host with a
data directory on a network filesystem fails, the directory stays in use until the filesystem notices this.

Workers that use the peer token can share a data directory.

**A worker that cannot write its data directory** needs a reusable invite. It keeps its certificate only in memory
and joins again at each start. With a single-use invite, it exits, and the invite is not used up.

## Renewal

The operator does nothing. The worker renews its certificate by itself, at a start or while it runs, when it is more
than 30 days old. The new certificate is again valid for 90 days.

- **The renewal fails.** The worker keeps its certificate and tries again every hour.
- **The worker is off for so long that its certificate expires.** It then needs a valid invite in `worker.invite` to
  join again. An invite that was used up does not help.
- **The worker is being removed.** Its certificate is not renewed.

A renewal does not end the older certificate, which stays valid until its own expiry. A removal covers both.

## Removal

An administrator removes a worker with **Remove** in the web UI or with the [API](#rest-api). There is no CLI command
and no MCP action for it. A removal cannot be undone, also while it waits for runs.

Only a worker with a worker certificate can be removed. See
[Workers that cannot be removed](#workers-that-cannot-be-removed).

### Finish or stop

The administrator chooses what happens to the runs of a worker that is connected:

| | `finish`, the default | `stop` |
| --- | --- | --- |
| In the web UI | **Remove after its runs finish** | **Stop its runs and remove** |
| New runs | The worker gets none. | The worker gets none. |
| Runs that the worker has | They go on to their end, and their results are kept. | Dagu asks each run to stop. |
| When the worker is removed | When it has no run left, but not before 30 seconds | When all its runs have ended, but not before 30 seconds, and after 2 minutes at the latest |

- **While it waits, the worker is `removing`.** An administrator can still change `finish` to `stop`.
- **A worker that is not connected** is removed at once. A worker counts as not connected when it has sent no sign of
  life for 30 seconds. This also ends the wait of `finish` and `stop`.
- **A restart of the coordinator** does not end a removal.
- **With several coordinators**, each applies the removal within 30 seconds. The worker cannot take a new run from
  any of them in this time.

### What happens to its runs

| Run | Result |
| --- | --- |
| The worker has it, and `finish` | It ends as usual. |
| The worker has it, and `stop` | It is stopped, like a run that a person stops. |
| It still runs when the worker is removed | The worker ends it but can no longer report it. Dagu marks it as failed when it has heard nothing of it for five minutes. |
| The worker was offered it but had not accepted it | It goes back and waits for another worker. |
| It is bound to this worker, and starts or leaves its queue during the removal | It fails at once with `worker node "<node>" is being removed`. |
| It is bound to this worker, and already waits for it | It waits and fails as in [Spec 089](089-node-targeting.md#runs-bound-to-a-worker-node). |

A run can still be active when the worker is removed for two reasons: it did not stop within the 2 minutes, or the
worker lost its connection.

`stop` stops only the runs that this worker accepted. A run that another worker has meanwhile taken over goes on.

### Keeping the worker out

The certificate of a removed worker and its private key never work again, also on connections that are open.

**The invite is not deleted.** A single-use invite is used up anyway. But a reusable invite still admits new workers:

- A worker that keeps its data directory remembers that it was removed. The old invite does not bring it back.
- A worker that lost its data directory looks like a new worker, and joins again with the reusable invite. To prevent
  this, delete the invite. The dialog of **Remove** offers to do so.

**In Kubernetes**, a Deployment starts the pod of a removed worker again and again. Scale the Deployment down. A
replacement pod usually has a new, empty data directory, so delete the reusable invite too.

### Workers that cannot be removed

| Worker | What to do instead |
| --- | --- |
| It uses the peer token. It would connect again at once. | Stop it on its host, or change the peer token. |
| It uses a client certificate from the operator. | Stop it on its host, or change which certificates the coordinator accepts. |
| It is connected to a coordinator of an older version, which does not report its certificate. | Update every coordinator, then remove it. |

A removal names the worker and its certificate, as the list of workers shows them:

- When the worker has joined again since then, the removal fails, and the worker stays.
- Two running workers can hold the same certificate, for example after a copy of a data directory. A removal covers
  both, and the dialog names them.

## Removed worker

A worker learns that it was removed from its next call to a coordinator, usually within a second. It then:

1. takes no more runs, and ends the runs that it still has. It logs each of them with its DAG, run ID and attempt.
2. remembers that it was removed.
3. exits with code 1 and this message:

   ```text
   This worker was removed from the coordinator
   Get a new command from "Add worker" to add it again.
   ```

In Kubernetes, the second line says to scale the Deployment down or to get a new command. `kubectl describe pod` shows
the message too.

A later start with the same invite, or with none, exits at once with the same message. No coordinator is needed for
that. A worker that a service manager starts again therefore stays out.

### A worker that was removed by mistake

The worker does not come back by itself, and Dagu cannot take the removal back. To add it again:

1. Wait until the worker has exited.
2. Create a new invite.
3. Start the worker with the new invite. Its data directory can stay.

The worker then has a new certificate. With the same `worker.id`, it is the same
[worker node](088-node-inventory.md#worker-nodes) as before. Runs that failed because of the removal stay failed. Retry
them.

## TLS or plaintext

A coordinator with built-in TLS serves TLS and plaintext on the same port. Each process that calls it chooses one of
them. The first matching row decides:

| Settings of the calling process | Connection |
| --- | --- |
| `peer.insecure: true` | Plaintext |
| `peer.insecure: false`, and `peer.cert_file`, `peer.key_file`, `peer.client_ca_file` or `peer.skip_tls_verify: true` | TLS with [own certificates](#bring-your-own-certificates) |
| A worker certificate or an invite | Built-in TLS |
| `peer.ca_cert_file` | Built-in TLS |
| None of the above, but it shares the data directory of a coordinator with built-in TLS. `peer.insecure: false` can be set. | Built-in TLS |
| `peer.cert_file`, `peer.key_file` or `peer.client_ca_file` | TLS with [own certificates](#bring-your-own-certificates) |
| `peer.insecure: false` | None. The process exits with code 1 and `TLS enabled but no certificates provided`. |
| None of these | Plaintext |

A process that starts before the coordinator, with the same data directory, changes to TLS when the coordinator is
there.

A process can have both the data directory of a coordinator and certificate files. It then uses built-in TLS for the
address that the coordinator registered, and the files for every other address.

**The address does not matter for built-in TLS.** Dagu does not compare the certificate of the coordinator with its
address. So a process can use an IP address, another name, or a forwarded port. A proxy between them must pass TLS
through without ending it. It can choose the coordinator by the host name that the process calls. Built-in TLS needs
TLS 1.3.

### When TLS fails

**TLS that a setting or the data directory selects never becomes plaintext.** The call fails when the certificate of
the coordinator is wrong, when a certificate file is missing or damaged, and when something on the way does not let TLS
through. In the last case, for example behind a proxy that expects plaintext, the process logs what to change, and
`dagu worker --check` prints the same:

```text
The coordinator's address did not answer with TLS. If a proxy on the way passes only plaintext, let it pass TLS, or set peer.insecure: true to use plaintext.
```

With `peer.insecure: false` and own certificates, only the check prints it. The process logs the error of the
connection.

**A coordinator of another Dagu.** A process can share the data directory of one coordinator and call another one that
is not registered there. An example is a laptop that runs its own `dagu start-all` and calls the coordinator of a team.
The process has nothing to check that coordinator with, so it uses plaintext, as every process without a TLS setting
does:

- It tries built-in TLS first, as the address can be another name of its own coordinator. It changes to plaintext when
  the address answers without TLS, or with a certificate of another peer CA.
- It uses plaintext for 10 minutes, with the reason `no TLS source`, and then tries TLS again. No call fails because of
  this. Other processes on the host with the same data directory do the same for these 10 minutes.
- When the address is registered in the meantime, it changes to TLS.

Set `peer.ca_cert_file` to use TLS there, or `peer.insecure: false` to refuse plaintext.

### Require TLS

With `coordinator.require_tls: true`, a coordinator refuses every plaintext call except health checks. The process
that called logs what to change, and its call fails with the same text:

| Why the process uses plaintext | Message |
| --- | --- |
| `peer.insecure: true` | `The coordinator requires TLS. Remove peer.insecure: true.` |
| It has no way to check the coordinator | `The coordinator requires TLS. Set peer.ca_cert_file to the coordinator's CA certificate.` |
| Its version is too old for built-in TLS | `the coordinator requires TLS: upgrade this process, or remove peer.insecure: true` |

A process that tried TLS before it [used plaintext](#when-tls-fails) also logs the error of that TLS connection. It
tries TLS again with its next call, without waiting for the 10 minutes.

Before you set the key, look at the connections in **System status**. [Seeing how processes
connect](#seeing-how-processes-connect) explains them. The key has no effect on a coordinator with own certificates,
which never serves plaintext.

### Log lines

Each process logs at its start what it uses. A line about a process that calls a coordinator starts with
`Peer transport:`:

| Line | Reason |
| --- | --- |
| `built-in TLS (from worker certificate)` | It is a worker that has joined. |
| `built-in TLS (from worker.invite)` | It is a worker that is about to join. |
| `built-in TLS (from peer.ca_cert_file)` | The key is set. |
| `built-in TLS (from the coordinator's data directory)` | It shares the data directory. |
| `TLS (from peer.insecure: false)` | It uses own certificates, and the key is set. |
| `TLS (from peer TLS files)` | It uses own certificates. |
| `h2c (from peer.insecure: true)` | Plaintext is set. |
| `h2c (from no TLS source)` | It has no way to check a coordinator. |

A line about what a coordinator serves starts with `Coordinator transport:`:

| Line | Reason |
| --- | --- |
| `built-in TLS and h2c (from the generated CA)` | The default. |
| `built-in TLS and h2c (from peer.ca_cert_file)` | The operator supplies the peer CA. |
| `built-in TLS only (from coordinator.require_tls)` | Plaintext is refused. |
| `TLS (from peer.cert_file)` | It has own certificates. |
| `h2c (from no peer CA)` | It could not create or read its peer CA. A warning before this line says why. |

- **A connection that differs from the start line**, for example to a coordinator of another Dagu, gets a line of its
  own: `Peer transport to <host>:<port>: h2c (from no TLS source)`.
- **CLI commands and runs** log these lines only at the level `debug`.
- **A TLS setting that has no effect** causes a warning that names the setting and what to change:

  ```text
  Peer TLS setting ignored: peer.client_ca_file (/etc/dagu/ca.crt) has no effect while peer.insecure is true; remove peer.insecure: true to use it
  ```

## Peer token

The peer token is for every process that has no worker certificate. The coordinator generates one in its data
directory, readable only by its user. Processes that share this directory find it there. To choose the token, set
`peer.token` to the same value on the coordinator and on every process that calls it.

`coordinator.require_token` decides whether a call without it is accepted:

| Call | `false`, the default | `true` |
| --- | --- | --- |
| With the right peer token | Accepted | Accepted |
| With a worker certificate, or with a client certificate that `peer.client_ca_file` verifies | Accepted | Accepted |
| With no credential | Accepted | Refused |
| With a wrong peer token | Refused when the coordinator sets `peer.token`. Otherwise accepted, with a warning in its log. | Refused |

These rules are the same for TLS and plaintext. Two kinds of calls have a rule of their own:

- **Administration always needs the peer token itself**, whatever the key says: creating, listing and deleting
  invites, removing a worker, reading the join readiness, watching the screens of a worker, and managing the
  sandboxes on its host.
- **A health check never needs a credential.**

The refusal of a worker names the command that creates an invite:

```text
the coordinator requires a peer token: set peer.token. A worker can join with an invite instead: run 'dagu worker invite --address 192.168.1.20:50055' on the coordinator's host
```

## Peer CA

A coordinator creates its peer CA at its first start and keeps it in its data directory, readable only by its user.
The CA has no expiry date, and Dagu never replaces it. Coordinators that share a data directory share the CA.

The coordinator also publishes the certificate of its CA in the data directory. Processes that share the directory
read it there to check the coordinator.

**Keep the data directory.** With an empty one, the coordinator creates another CA. All workers then need a new
invite.

**When the coordinator cannot create or read its CA**, it logs a warning, serves only plaintext and creates no
invites. With `coordinator.require_tls: true`, it exits with code 1 instead.

**A CA from the operator** replaces the generated one. It is useful when processes need the CA certificate as a file.
On the coordinator, set `peer.ca_cert_file` to the certificate and `peer.ca_key_file` to its private key. The
certificate must be a CA certificate that may sign others, and the key must match. Otherwise the coordinator exits
with code 1 and names the files.

Use this CA only for Dagu. The coordinator accepts a client certificate that it signed in place of the peer token.

### `dagu peer init`

```text
$ dagu peer init --out ./peer
peer/ca.crt
peer/ca.key
peer/token
```

This command creates a peer CA and a peer token for the settings above. It reads no configuration and needs no
running Dagu. It creates the directory when it is missing. Only the current user can read the files.

When one of the three files exists, the command writes nothing, names the file and exits with code 1.

## Bring your own certificates

An operator who has a certificate authority can use its certificates instead of built-in TLS. The coordinator then
serves only TLS. It creates no invites, and workers need certificate files:

```yaml
# Coordinator
peer:
  cert_file: /etc/dagu/server.crt
  key_file: /etc/dagu/server.key
  client_ca_file: /etc/dagu/ca.crt
```

```yaml
# Worker
peer:
  cert_file: /etc/dagu/worker.crt
  key_file: /etc/dagu/worker.key
  client_ca_file: /etc/dagu/ca.crt
```

| Key | On the coordinator | On a process that calls it |
| --- | --- | --- |
| `peer.cert_file`, `peer.key_file` | The certificate that it shows. | The certificate that it shows, if the coordinator asks for one. |
| `peer.client_ca_file` | The CA of the clients. A client without a certificate from it is refused. When the key is not set, clients need no certificate. | The CA of the coordinator. Without it, the CAs that the operating system trusts. |
| `peer.skip_tls_verify: true` | No effect | It does not check the certificate of the coordinator. Without one of the files above, it needs `peer.insecure: false`. |

- **Use a CA that signs only for Dagu.** Every client certificate that `peer.client_ca_file` verifies counts as the
  peer token until it expires.
- **Every process that calls the coordinator needs these keys**, also one that shares its data directory.
- **The address matters here.** The certificate must name the address that the processes call.
- **The files replace plaintext, not built-in TLS.** A process with a worker certificate goes on using it. A process
  that shares the data directory of a coordinator with built-in TLS goes on using that for the address that the
  coordinator registered. Set `peer.insecure: false` to use the files instead.
- **`peer.cert_file` and `peer.key_file` belong together.** With only one of them, the connection fails.

At its start, the coordinator checks its certificate:

| Problem | Result |
| --- | --- |
| The key does not match the certificate | It exits with code 1 and names both files. |
| The certificate does not name the address that the coordinator gives to other processes | Warning |
| The certificate has expired, or expires within 14 days | Warning |
| A process that serves and also calls, such as `dagu start-all`, has `peer.client_ca_file`, but its certificate does not allow client authentication | Warning. Sending runs to workers would fail. |

## Seeing how processes connect

### Worker list

`GET /api/v1/workers` and **System status** show how each worker is connected:

| `connection` | Meaning |
| --- | --- |
| `certificate` | TLS with a worker certificate. `certificateId` and `inviteId` name the certificate and the invite. `removing` is `true` while a removal waits. |
| `tls` | TLS without a worker certificate |
| `plaintext` | No TLS. `plaintextReason` says why. |

The values of `plaintextReason`, and what to do:

| `plaintextReason` | What to do |
| --- | --- |
| `peer.insecure` | Remove `peer.insecure: true` from its configuration. |
| `no TLS source` | Restart the worker with an invite. For another process, set `peer.ca_cert_file`. |
| `tls failed on the network path` | Let the network pass TLS. Only a process of v2 has this reason: it falls back to plaintext where TLS fails. |
| `older version` | Upgrade the process. |

- A removed worker is not in the list.
- `environment` tells where the worker runs. See [Environment](#environment).
- A worker has no `connection` when a coordinator of an older version reported it.
- When no coordinator can give the list, the answer is still `200`. It then has `errors`, and `errorReason` holds one
  of the [reasons](#reasons).
- The reports to Dagu Cloud contain `connection` and `plaintext_reason` with the same values.

### Plaintext callers

A coordinator remembers which hosts called it over plaintext in the last 10 minutes, apart from workers and health
checks. This includes calls that `coordinator.require_tls` refused. The list holds at most 64 entries.

`GET /api/v1/services/coordinator` returns them for each coordinator as `h2cCallers`, with `host`, `reason` and
`lastCallAt`. The reasons are those of the table above. The field is missing when the coordinator does not answer or
is too old.

### Environment

Dagu detects where a coordinator or a worker runs, and adapts the instructions in **Add worker** to it:

| Value | Detected when |
| --- | --- |
| `kubernetes` | The environment variable `KUBERNETES_SERVICE_HOST` is set. |
| `container` | The file `/.dockerenv` or `/run/.containerenv` exists. |
| `host` | Otherwise |

## Commands

### `dagu worker invite`

```text
dagu worker invite --address <host:port> [--reusable] [--expires <duration>]
```

This command creates an invite and prints the command for the worker, as in
[Connecting a worker on another host](#connecting-a-worker-on-another-host).

| Option | Meaning |
| --- | --- |
| `--address` | Required. The address at which the worker calls the coordinator. See [Invite address](#invite-address). |
| `--reusable` | Creates a reusable invite. The default is single use. |
| `--expires` | How long the invite is valid, such as `48h`. The defaults are in [Kinds](#kinds). |

**Where it can run.** The command needs the peer token and a coordinator. On the host of the coordinator, it finds
both by itself when it runs as the same user with the same `DAGU_HOME`. On another host, set `peer.token` and
`worker.coordinators`, and [`peer.ca_cert_file`](#on-other-processes) for TLS.

**When it creates no invite.** It exits with code 1 and names the reason:

- A coordinator does not accept other hosts or cannot serve invites. The command prints what to change, as
  [Add worker](#add-worker) does.
- It finds no coordinator, or the coordinator refuses its peer token.
- An option is not valid.

When the command cannot write its output, it deletes the invite again. If that fails too, it names the ID of the invite,
which the operator then has to delete.

### `dagu worker --check`

This command shows how a worker with the current settings would connect, and why it cannot. It never uses up an
invite, takes no runs, and can run beside the worker. It takes the same options as `dagu worker`.

For each address in `worker.coordinators`, it prints:

- the kind of connection and what selected it
- whether the address can be reached, directly or through the HTTPS proxy that the environment names
- the names in the certificate of the coordinator, the CA that signed it, and what is wrong with it
- for a worker with an invite, whether the coordinator belongs to the Dagu that the invite names
- the credential that the worker would use, and what the coordinator answers to it

This worker was removed:

```text
$ dagu worker --check --worker.coordinators=coord.example.com:50055 --worker.invite=dagu1.<pin>.<secret>
Peer transport: built-in TLS (from worker certificate)
Coordinator coord.example.com:50055
  Transport: built-in TLS (from worker certificate)
  Reachable: yes
  Handshake: TLS
    Certificate covers: DNS:coordinator.dagu.invalid, DNS:coord.example.com
    Certificate chains to: Dagu peer CA
  Invite pin: matches the coordinator's CA
  Credential: worker certificate 6c1f..., from invite 3f0c...; no peer token
  Coordinator answered: This worker was removed from the coordinator
  Get a new command from "Add worker" to add it again.
Error: 1 of 1 coordinators did not pass the check
```

- **Exit code.** It is 0 when every coordinator passes, and 1 otherwise.
- **An unused invite** is not tested, because a test would use it up. The check only says that the worker will join
  when it starts. A removed worker with a new invite passes too, because it joins again when it starts.
- **Without `worker.coordinators`**, the command checks the coordinators that are registered in its data directory.
  It then still exits with code 1, because a worker does not start without this setting.
- **Namespaces.** A worker does not pass when the coordinator does not serve namespaces, like one of an older
  version ([Spec 102](102-namespaces.md)).

## REST API

All these endpoints need the admin role. An API key with this role can call them.

| Endpoint | Effect |
| --- | --- |
| `POST /api/v1/workers/invites` | Creates an invite. |
| `GET /api/v1/workers/invites` | Lists the invites, without their text. |
| `DELETE /api/v1/workers/invites/{id}` | Deletes an invite. Answers `204`. |
| `POST /api/v1/workers/removals` | Removes a worker. |
| `GET /api/v1/workers/join-readiness` | Tells whether workers on other hosts can join. |

Creating and deleting an invite and removing a worker each write an audit entry: `worker_invite_create`,
`worker_invite_delete` and `worker_remove`. The server never passes these three calls on to a remote node, so that
the audit log names the administrator.

### Creating and listing invites

All fields of the request are optional:

```json
{ "reusable": false, "expiresIn": "24h", "address": "192.168.1.20:50055" }
```

- `expiresIn` is a duration such as `24h`. The defaults are in [Kinds](#kinds).
- `address` is only a note. The list shows it, and **Add worker** offers the newest one again.

The answer is `201` with `id`, `invite` and `expiresAt`. Only this answer contains the invite.

An entry of the list has `id`, `kind` (`single_use` or `reusable`), `createdBy`, `createdAt`, `expiresAt`,
`useCount`, `lastUsedAt` and `address`. `createdBy` is `peer token` for an invite from `dagu worker invite`.

This endpoint creates an invite also when the coordinator listens only on its own host. A script may reach it through
a tunnel.

### Removing a worker

```json
{ "workerId": "worker-a1", "certificateId": "6c1f...", "runs": "finish" }
```

`workerId` and `certificateId` are required. `GET /api/v1/workers` shows both. `runs` is `finish`, the default, or
`stop`. [Removal](#removal) explains them.

The answer has `state`: `removing` while the worker still has time for its runs, and `removed` after that. Sending
the same request again is safe, and returns the present state.

### Join readiness

The answer has `coordinators` with one entry for each coordinator, and `lastInviteAddress`, the address of the newest
invite that has one. An entry has `instanceId`, `host` and `port`. It also has `report`, or `error` and `errorReason`
when the coordinator did not answer.

| Field of `report` | Meaning |
| --- | --- |
| `ready` | Workers on other hosts can join: `loopbackOnly` is `false` and `builtinTLS` is `true`. |
| `listenHost`, `port` | The address and the port that the coordinator listens on. |
| `loopbackOnly` | The coordinator accepts only calls from its own host. |
| `hostSource` | Where `coordinator.host` was set: `kind` is `default`, `file`, `env` or `flag`, and `name` is the file, the variable or the flag. |
| `configFile` | The configuration file of the coordinator. |
| `advertise` | `coordinator.advertise`, when it is set. |
| `environment` | See [Environment](#environment). |
| `addresses` | Addresses of the host that a worker can try. Empty in a container. |
| `builtinTLS` | The coordinator can serve built-in TLS. |
| `builtinTLSReason` | Why not: `ownCertificates` or `caUnavailable`. |

`ready` does not tell whether a firewall is open. Only the worker can find that out.

### Status codes

| Status | When |
| --- | --- |
| `400` | A value is missing or not valid. |
| `403` | The caller is not an administrator. |
| `404` | No invite or no worker has this ID. |
| `409` | The coordinator cannot do it. `details.reason` says why. |
| `503` | No coordinator answers, or the coordinator refuses the server. `details.reason` says why. |

### Reasons

`details.reason` is a fixed name, while the message can change:

| Reason | Meaning |
| --- | --- |
| `own_certificates` | The coordinator has own certificates, so it has no invites. |
| `ca_unavailable` | The coordinator could not create or read its peer CA. |
| `peer_token_missing`, `peer_token_mismatch` | The server needs the `peer.token` of the coordinator. |
| `require_tls` | The coordinator refuses plaintext, and the server uses it. |
| `peer_token_worker` | The worker uses the peer token, so it cannot be removed. |
| `certificate_changed` | The worker no longer uses this certificate. List the workers again. |
| `older_coordinator` | The version of the coordinator is too old. |
| `no_coordinator` | No coordinator is running or can be reached. |
| `retry_later` | The coordinator cannot answer at the moment. |
| `coordinator_conflict`, `coordinator_refused` | Another conflict or refusal. The message explains it. |

## Web UI

**System status** shows the workers and the invites. Only administrators can add and remove workers and see invites.

**System status can show another Dagu server**, a remote node. It then lists the workers and the invites of that
server, but adding and removing work only in the web UI of that server itself.

### Add worker

**Add worker** leads through three steps:

1. **The coordinator.** The dialog shows what stops each coordinator from accepting workers, and what to change. The
   instructions fit the way in which Dagu was started: a configuration file, a variable, a flag, a container or
   Kubernetes. Each change needs a restart.
2. **The address** at which the worker calls the coordinator. The dialog suggests addresses that it knows. In a
   container, it asks for the address of the machine that runs the container. In Kubernetes, it first asks whether
   the workers run inside the cluster.
3. **The invite and the command.** The administrator can give labels for the worker, and chooses how it runs:

| Tab | Invite | Command |
| --- | --- | --- |
| **Linux** | Single use or reusable | `dagu worker` |
| **Docker** | Single use or reusable | `docker run`, with a volume that keeps the certificate |
| **Kubernetes** | Reusable | A Secret with the invite, and a Deployment |

- **Labels** follow the rules of `worker.labels`. The dialog refuses `os` and `arch`, which each worker sets itself.
- **Docker** needs another volume name for each further worker on the same host.
- **A server that is not a released version** has no matching container image. It offers only the Linux command.
- **The invite is shown only in this dialog.** Closing the dialog does not delete it.

The dialog then waits for the worker. When none has joined after 60 seconds, it lists the usual causes and a command
that finds the problem: `dagu worker --check`, or `kubectl logs` in Kubernetes.

### Workers page

The list of workers shows the [connection](#worker-list) of each worker. A worker on plaintext has the reason and the
change beside it, such as `Plaintext · peer.insecure: true in its config` and
`Remove peer.insecure: true to use TLS`. Plaintext is not shown as an error, because it can be on purpose. The hosts
in [Plaintext callers](#plaintext-callers) appear under each coordinator in the same way.

**Remove** is in the menu of each worker that joined with an invite. Its dialog:

- shows the runs of the worker, and offers the choice between [finish and stop](#finish-or-stop)
- says when the worker used a reusable invite that is still valid, and offers to delete it too
- reminds the administrator to scale down the Deployment of a worker in Kubernetes

While the removal waits, the worker shows `Removing (2 runs left)` and the button **Stop runs now**. When the worker
changes while a dialog is open, the dialog sends nothing and asks to open it again.

**Invites** lists each invite with its kind, a short ID, who created it and when, its expiry, and its use. An
administrator can delete an invite there.

## MCP action

`dagu_execute` with `action: add_worker` does the same as **Add worker**
([Spec 036](036-mcp-execute-tool.md#adding-a-worker)). It takes these parameters:

| Parameter | Meaning |
| --- | --- |
| `address` | The address at which the worker calls the coordinator. Without it, the call only reports whether the coordinators are ready. |
| `reusable` | `true` creates a reusable invite. |
| `expiresIn` | How long the invite is valid, such as `24h`. |
| `labels` | A list of labels for the worker. |

The result has these fields:

| Field | Meaning |
| --- | --- |
| `ready` | Whether every coordinator is ready. If not, the call creates no invite. |
| `coordinators` | For each coordinator, `ready`, the `report` of the [join readiness](#join-readiness) or an `error`, the `changes` to make, and `notes`, such as the port to publish. |
| `addressOptions` | `initial`, the address to start from, and `suggestions`. |
| `invite`, `inviteId`, `kind`, `expiresAt` | The new invite. Only this result contains its text. |
| `commands` | The commands `linux`, `docker` and, for a reusable invite, `kubernetes`. |
| `imageUnavailable` | Why there are no container commands. |

The call fails with these codes:

| Code | When |
| --- | --- |
| `invalid_tool_input` | A parameter is unknown or not valid. The error does not repeat the refused value. |
| `unauthorized` | The caller is not an administrator. |
| `resource_unavailable` | No coordinator is running, or the coordinator refuses the server. |
| `conflict` | The coordinator cannot create invites, or its version is too old. |

An error that has a [reason](#reasons) in the REST API has the same `reason` here.

Only callers on the MCP endpoint of the server itself can use the action. A call through Dagu Cloud is never an
administrator, so it gets `unauthorized`. Dagu Cloud cannot create an invite. With `auth.mode: none`, every caller on
the endpoint can use the action.

The audit log has an entry for each call, except for one with an unknown parameter or a value of the wrong type. The
entry contains no text that the caller sent.

## Secrets in output

- **An invite** appears only in the answer to the call that creates it. No list, log line, audit entry or report
  contains it, also when a person pastes it into a wrong field or into the address of a request.
- **`dagu config`** hides `worker.invite` and `peer.token`.
- **Private keys and the peer token** never appear in an API answer, the output of a command, an MCP result, a log,
  an audit entry or a report to Dagu Cloud.
- **Steps** do not get `DAGU_WORKER_INVITE` from the environment of their worker.

## Processes of different versions

Processes with and without built-in TLS work together. An upgrade needs no new setting.

- **An older worker or an older coordinator** makes the connection use plaintext. The coordinator serves both on the
  same port.
- **A worker with an invite** cannot join an older coordinator. With several coordinators, it uses another one.
- **Upgrade every coordinator before you remove a worker.** See
  [Workers that cannot be removed](#workers-that-cannot-be-removed).
- **After a downgrade** to a coordinator without built-in TLS, workers that joined with an invite cannot connect. Set
  `peer.token` and `peer.insecure: true` on them, and remove `worker.invite`. Other processes go on working.
- **A worker certificate without an expiry date**, from an early version, stays valid and is never renewed.

## Errors

### Messages of a worker

A worker that cannot connect prints the cause and the next step:

| Cause | Message |
| --- | --- |
| The address does not answer | `Cannot reach coordinator at <host>:<port>`<br>`Check that the coordinator accepts workers from other hosts, that port <port> is open on the way, and that the address is right.` |
| The invite has ended or is wrong | `The invite is invalid, expired, or already used`<br>`Get a new command from "Add worker". For several hosts, use a reusable invite.` |
| The coordinator has own certificates | `Coordinator at <host>:<port> serves TLS with its own certificates, so this worker cannot join it with an invite`<br>`Remove peer.cert_file and peer.key_file from the coordinator's config, so it serves built-in TLS.` |
| The coordinator has no built-in TLS | `Coordinator at <host>:<port> does not serve built-in TLS, so this worker cannot join it`<br>`Upgrade the coordinator, and check that its start line reads "Coordinator transport: built-in TLS".` |
| The coordinator is not the one that the invite names | `<host>:<port> belongs to a different Dagu (its CA does not match the invite)`<br>`Check the coordinator address.` |
| The coordinator is not the one that the worker joined, and the worker has no invite | `<host>:<port> belongs to a different Dagu than the one this worker joined`<br>`Get a new command from "Add worker" to join it.` |
| The coordinator returned a wrong certificate | `Coordinator at <host>:<port> returned a certificate that does not match this worker's request`<br>`Check the coordinator address.` |
| The worker was removed | `This worker was removed from the coordinator`<br>`Get a new command from "Add worker" to add it again.` |
| The certificate expired, and the worker has no invite | `This worker's certificate expired`<br>`Get a new command from "Add worker" to add it again.` |
| Another worker uses the data directory | `Another worker uses this data directory`<br>`Give each worker its own data directory or volume.` |

In the cases of the address, of own certificates and of missing built-in TLS, the worker goes on trying and logs the
message. In all other cases, it exits with code 1.

[Require TLS](#require-tls) and [Peer token](#peer-token) have the messages of the settings that refuse a call.

### Configuration conflicts

A process whose settings contradict each other exits with code 1 at its start:

| Settings | Message |
| --- | --- |
| `worker.invite` and `peer.insecure: true` | `worker.invite needs TLS: remove peer.insecure: true` |
| `worker.invite` and `peer.cert_file`, `peer.key_file`, `peer.client_ca_file` or `peer.skip_tls_verify: true` | `worker.invite needs the built-in CA: remove <setting> or the invite` |
| `worker.invite` and the `peer.ca_cert_file` of another CA | `peer.ca_cert_file is not the CA that worker.invite names: remove peer.ca_cert_file or use an invite from this CA` |
| `peer.ca_cert_file` or `peer.ca_key_file`, and `peer.cert_file`, `peer.key_file` or `peer.client_ca_file` | `use the built-in CA (peer.ca_cert_file, peer.ca_key_file) or your own certificates (peer.cert_file, peer.key_file, peer.client_ca_file), not both` |
| `peer.ca_cert_file` and `peer.skip_tls_verify: true` | `peer.skip_tls_verify turns off the check that peer.ca_cert_file makes: remove one` |
| On a coordinator, `peer.ca_key_file` without `peer.ca_cert_file` | `peer.ca_key_file needs peer.ca_cert_file` |
| On a coordinator, `peer.ca_cert_file` without `peer.ca_key_file` | `peer.ca_cert_file needs peer.ca_key_file on a coordinator` |
| A single-use invite, and a data directory that the worker cannot write | `a single-use invite needs a writable data directory: use a reusable invite, or make <path> writable` |

`worker.invite` and `peer.token` together are not a conflict. The worker uses its certificate and does not send the
token.
