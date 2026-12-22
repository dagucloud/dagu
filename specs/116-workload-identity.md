# Spec 116: Workload Identity

## Status

Not implemented.

The behavior is behind the undocumented switch
`experimental_workload_identity`, off by default. With the switch off, the
key `identity` is an unknown field of a DAG and of a step.

Implemented so far, with the switch on:

- [Naming an identity](#naming-an-identity). A step gets no credentials yet.
- The setting of [Configuration](#configuration), which nothing reads yet.

## Scope

This spec defines workload identity: how a DAG names what the process of a
step may reach, and how that process gets there with a token that Dagu
signs, and no stored key.

It does not define other connections
([Spec 107](107-connections.md)) or the secrets of a step
([Spec 103](103-step-secrets.md)).

## Goal

A step that calls a cloud API needs credentials. A stored key is a secret
that leaks and expires. With workload identity, the cloud trusts a DAG of a
server, and Dagu proves to the cloud which DAG is running.

## Naming an identity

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

### Values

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
- `pool_provider` holds the number of the project, not its ID.
- `authority_host` is an HTTPS URL, and `address` an HTTPS or HTTP URL.
  Neither holds a user name, a query, or a fragment.

### Which steps get it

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

### Base config

An `identity` replaces the whole `identity` of the layer before it, and never
merges with it. The layers are the base config of the server, that of the
namespace or workspace, and the DAG.

A handler that a later layer also sets keeps its `identity`, `false`
included, as long as it keeps its command. A layer that writes another
command for the handler names an `identity` with it, or the handler gets the
DAG's:

| Before | A later layer sets | The handler |
| --- | --- | --- |
| `identity: false`, `run: ./notify.sh` | `timeout_sec: 5` | gets none |
| `identity: backup`, `run: ./notify.sh` | `timeout_sec: 5` | gets `backup` |
| `identity: backup`, `run: ./notify.sh` | `run: ./report.sh` | gets the DAG's |
| `identity: backup`, `run: ./notify.sh` | `identity: warehouse` | gets `warehouse` |

A handler's command is its `run` or `action`, or a legacy key in place of
them such as `command`. Between two base configs it is also `with.command`,
`with.args`, `with.prompt`, and `with.prompt_files`.

### Workers

A DAG that names an identity, inline or by connection, has the connection
consumer `identity`. It is dispatched only to a worker that reports that
consumer, as [Spec 107](107-connections.md#workers) states.

### Errors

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

## Configuration

| Setting | Environment variable | Value |
| --- | --- | --- |
| `identity.issuer` | `DAGU_IDENTITY_ISSUER` | `cloud`, `server`, or an HTTPS URL |

The issuer is part of every trust policy, which compares it as text, so the
URL has no user name, query, fragment, or trailing slash. Any other value
stops Dagu when it loads its configuration.
