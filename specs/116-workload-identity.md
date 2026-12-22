# Spec 116: Workload Identity

## Status

Not implemented. No command, API, or workflow key exposes workload identity
yet. The rules of [Setup Documents](#setup-documents) hold in the library that
later parts use.

Behavior lands in parts, tracked in #5443. Each part that implements a
section of this spec updates this status and adds conformance tests for what
the binary shows.

## Scope

This spec defines:

- the documents that make a cloud or Vault trust the tokens of a server

This spec does not define:

- how a cloud provider, or any other verifier, trades a token for its own
  credentials
- how another system's token is accepted by Dagu

## Goal

An admin makes a cloud trust one server, one namespace, or one DAG by applying
a document that Dagu writes, without composing a trust policy by hand.

## Related Specs

- [RFC 043: Workload Identity](../rfcs/043-workload-identity.md) gives the
  design and its reasons.

## Behavior

### Setup Documents

Dagu writes the setup of AWS, Google Cloud, Azure, and Vault in two forms: a
Terraform configuration, and a POSIX shell script for the provider's own CLI.
The forms are alternatives. Dagu applies neither, and writes them without a
network call.

- Every form pins the token's `iss`, `sub`, and `aud`. The `sub` matches
  exactly, with no wildcard and no prefix.
- Every form grants only the trust. It names no permission of the cloud, and
  the admin adds those. For a Google Cloud principal without a service
  account, the admin passes the role to the document when applying it, as the
  variable whose name ends in `_role` in Terraform and `DAGU_ROLE` in the
  script.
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

#### Existing Providers

A cloud registers an issuer once. When it already trusts the server, the setup
adds only what the new `sub` needs:

| Provider | Terraform | Script |
| --- | --- | --- |
| AWS | Reads the OIDC provider, and fails when it lacks the audience | Adds the audience to the OIDC provider |
| Google Cloud | Reads the pool's provider, and fails when it has another issuer, attribute condition, or mapping of the `sub`, or lacks the audience | Replaces the provider's keys, attribute mapping, and attribute condition, and adds the audience to those it has |
| Vault | Uses the mount as it is | Replaces the mount's configuration, and so its keys |

Azure has no such registration. Each `sub` is a credential of its own.

An existing provider can belong to another server or another login, and an
existing role to another DAG. A script changes nothing when:

- the Google Cloud provider or the Vault mount trusts another issuer. After
  the server's own issuer changes, the admin changes it there first.
- the Vault role exists and trusts another `sub`, or whether it does cannot be
  read. Vault would keep the role's policies, and so give them to the new
  `sub`.

An AWS role that exists keeps its trust, and the script fails. Terraform cannot
check a Vault role. It takes over one that exists, so the document tells the
admin to look first.

#### Provider Rules

- AWS and the managed identities of Azure: the document fails before it
  changes anything when the CLI or the Terraform provider is signed in to
  another account, or finds a managed identity with another client ID.
- Google Cloud: the pool's provider refuses a token whose `sub` names another
  server. The providers of one pool share their principals, so without this a
  server could act as a DAG of another.
- Google Cloud checks the audience in the provider, not per `sub`. A token
  passes with any audience that an earlier setup added for this server.
- Vault: a mount serves one server, since it has one list of keys. The role
  pins the issuer besides the mount.
- A document that uploads keys holds those the server published when Dagu
  wrote it. After a key rotation, the admin applies a new one.

#### Values

A value reaches a document quoted for the place it is in, so no value adds a
command, an expression, or a claim.

The setup fails with an error that names the setting, and writes no document,
when:

- the issuer is not an `https` URL, has user information, a query, a
  fragment, or a trailing `/`, or holds a character that a URI does not take
  unescaped in its host or path
- the issuer has a port or a `*`, for AWS
- the mount or the namespace of Vault has a segment of dots alone, which
  would lead to another path
- the `sub` is not one that Dagu signs
- the `sub` has more than 127 bytes, for Google Cloud, or a claim more than
  600 characters, for Azure
- the audience does not start with a letter or a digit, or holds a character
  other than those and `._~:/@+-`
- the audience starts with `file://` or `fileb://`, for AWS
- a setting of the provider is not in the form that the provider accepts
- the server's keys are missing, or are not RS256 signature keys
