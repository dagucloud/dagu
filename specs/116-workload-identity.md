# Spec 116: Workload Identity

## Status

Not implemented. No command, API, or workflow key exposes workload identity
yet. The rules of [Files and Variables](#files-and-variables) hold in the
library that later parts use.

Behavior lands in parts, tracked in #5443. Each part that implements a
section of this spec updates this status and adds conformance tests for what
the binary shows.

## Scope

This spec defines:

- the files and the variables through which a step's process uses its identity

This spec does not define:

- how a cloud provider, or any other verifier, trades a token for its own
  credentials
- how another system's token is accepted by Dagu

## Goal

A step reaches a cloud with a token that lasts minutes, and the server keeps
no long-lived cloud key. The cloud's own CLIs and SDKs work in the step
without code for Dagu.

## Related Specs

- [RFC 043: Workload Identity](../rfcs/043-workload-identity.md) gives the
  design and its reasons.

## Behavior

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
| `aws` | `AWS_WEB_IDENTITY_TOKEN_FILE`, `AWS_ROLE_ARN`, `AWS_ROLE_SESSION_NAME`, `AWS_SHARED_CREDENTIALS_FILE`; `AWS_REGION` and `AWS_DEFAULT_REGION` with `region` | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, `AWS_PROFILE`, and the older names `AWS_ACCESS_KEY`, `AWS_SECRET_KEY`, `AWS_DEFAULT_PROFILE` |
| `gcp` | `GOOGLE_APPLICATION_CREDENTIALS`, `CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE`; `GOOGLE_CLOUD_PROJECT` and `CLOUDSDK_CORE_PROJECT` with `project` | `CLOUDSDK_AUTH_ACCESS_TOKEN`, `CLOUDSDK_AUTH_ACCESS_TOKEN_FILE` |
| `azure` | `AZURE_FEDERATED_TOKEN_FILE`, `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_CONFIG_DIR`; `AZURE_AUTHORITY_HOST` with `authority_host` | `AZURE_CLIENT_SECRET`, `AZURE_CLIENT_CERTIFICATE_PATH`, `AZURE_USERNAME`, `AZURE_PASSWORD`, `AZURE_TOKEN_CREDENTIALS`; `AZURE_AUTHORITY_HOST` without `authority_host` |
| `vault` | `VAULT_ADDR`, `VAULT_TOKEN`; `VAULT_NAMESPACE` with `vault_namespace`, `VAULT_CACERT` with `ca_cert` | `VAULT_AGENT_ADDR`; `VAULT_NAMESPACE` without `vault_namespace` |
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
  path. AWS shows it in CloudTrail on each call.
- The session name has at most 64 characters. The end of `<dag>` is cut
  first. When no room is left for `<dag>`, the name is `dagu-<run-id>`, and
  the start of the run ID is cut.
- Each `/`, and each other character that AWS refuses in a session name,
  becomes `.`.

#### Google Cloud

- Both credential variables name one external account credential file. It
  names the pool provider, Google's token service, and the token file, and
  holds no token.
- With `service_account`, the file also names the service account to
  impersonate.

#### Azure

- `AZURE_TOKEN_CREDENTIALS` selects the credentials that Azure's default
  credential tries, and can leave out the token file.
- `AZURE_CONFIG_DIR` is in the attempt's directory, so a login of the Azure
  CLI ends with the attempt.
- The Azure CLI does not read the token file. A step logs in with
  `az login --service-principal --federated-token`.

#### Vault

- Dagu logs in at `<address>/v1/auth/<mount>/login` with the role and the
  token. The process gets the Vault token, not the identity's token.
- Only the identity's settings decide the server, the namespace, and the
  role of the login. Other Vault settings, such as a proxy or a client
  certificate, come from the environment of the Dagu process.
- Dagu ends the Vault token with `auth/token/revoke-self`.
- An error of the login or the revocation holds Vault's message, and never a
  token.
