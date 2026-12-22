# Spec 116: Workload Identity

## Status

Not implemented. No workflow key uses workload identity yet, and the REST API
takes [identity connections](#identity-connections) only behind a development
switch.

Behavior lands in parts, tracked in #5443. Each part that implements a
section of this spec updates this status and adds conformance tests for what
the binary shows.

## Scope

This spec defines:

- the connections that hold the target of an identity, and what may use them

This spec does not define:

- how a cloud provider, or any other verifier, trades a token for its own
  credentials
- how another system's token is accepted by Dagu

## Goal

A step reaches a cloud with a token that lasts minutes, and the server keeps
no long-lived cloud key. DAGs that share a target name one record of it.

## Related Specs

- [RFC 043: Workload Identity](../rfcs/043-workload-identity.md) gives the
  design and its reasons.
- [Spec 107](107-connections.md) defines connections, their names, their
  owners, and who may manage them.

## Behavior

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
- A blank setting counts as absent.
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
