# Spec 116: Workload Identity

With a workload identity, a workflow step signs in to AWS, Google Cloud, Azure, Vault or another service
without a stored key. Dagu gives the step a signed token that names the server and the workflow. The
service checks the token and gives the step short-lived access in return.

## Scope

This spec defines:

- how a workflow names an identity, and which of its steps get it
- how a step, an `s3.*` action and a secret use it
- identity connections, which store the settings of an identity under a name
- how an admin makes a cloud or Vault trust a DAG, and how to test this trust
- what a token says about the server and the DAG
- what a server needs to sign tokens, and how its keys are rotated
- what differs for a run on a worker
- what an identity protects against, and what it does not
- the commands, the REST API, the MCP actions, the UI and the permissions of identities

It does not define how a provider trades a token for access of its own, or how Dagu could accept the
token of another system.

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The S3 actions | [Spec 056](056-s3.md) |
| Secrets and their providers | [Spec 069](069-secrets-providers.md) |
| Namespaces, and the library of DAGs that they share | [Spec 102](102-namespaces.md) |
| The names, owners and commands of all connections | [Spec 107](107-connections.md) |
| How a worker proves to the coordinator who it is | [Spec 108](108-peer-transport.md) |
| Sandboxes | [Spec 117](117-sandbox.md) |

## Goal

A step that writes to a cloud usually needs a key that works from anywhere until someone revokes it. With
an identity:

- Dagu stores no key of the cloud. A token lasts 15 minutes.
- The cloud can trust a whole server, one namespace or one DAG.
- The command-line tools and libraries of the clouds work in the step as they are.

In this DAG, `extract` acts as an AWS role. `load` acts at Google Cloud, and no longer as the AWS role.
`notify` has no identity:

```yaml
identity:
  aws: arn:aws:iam::111122223333:role/dagu-etl
steps:
  - id: extract
    run: aws s3 cp s3://example-raw/today.csv .
  - id: load
    depends: [extract]
    identity:
      gcp:
        pool_provider: projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka
        project: example-plant
    run: bq load plant.readings today.csv
  - id: notify
    depends: [load]
    identity: false
    run: ./notify.sh
```

Four things make an identity work:

1. An admin [connects the server to Dagu Cloud](#connecting-the-server). A free license is enough.
2. The author of the DAG [names the identity](#giving-an-identity-to-steps).
3. An admin of the cloud applies the setup that `dagu identity setup <dag>` prints. It makes the cloud
   [trust the DAG](#making-a-provider-trust-a-dag).
4. `dagu identity test <dag>` [shows whether the cloud accepts the DAG](#testing-an-identity).

Whoever runs the server should also read [Signing keys](#signing-keys), [Runs on
workers](#runs-on-workers) and [What an identity protects against](#what-an-identity-protects-against).

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Child run**: a run of a DAG that a step of another run starts.
- **Provider**: the system that accepts a token: AWS, Google Cloud, Azure, Vault, or any other service.
- **Identity**: a provider and the settings that say whom a step acts as there, such as an AWS role.
- **Token**: a text that the Dagu server signs. It says which server, namespace and DAG it is for. It is
  a JSON Web Token (JWT).
- **Claim**: one named value in a token.
- **Subject**: the claim that names the server, the namespace and the DAG.
- **Audience**: the claim that names who the token is meant for.
- **Issuer**: the URL that names this Dagu server in each token. The public keys of the server are found
  there.
- **Trust**: the rule at a provider that accepts tokens with a certain issuer, subject and audience.
- **Signing key**: the private key with which the server signs tokens. A provider checks a token with the
  public key that belongs to it.
- **Server ID**: a random ID (UUID) that Dagu creates once and keeps in its data directory.
- **Namespace**: a part of a Dagu server with its own DAGs and connections
  ([Spec 102](102-namespaces.md)).
- **Base config**: settings that all DAGs of a namespace share.
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The
  coordinator is the Dagu process that sends runs to the workers.
- **Dagu Cloud**: the hosted service of Dagu. It publishes the public keys of the server.
- **Dagu user**: the operating system user of the Dagu process that runs the step.

## Giving an identity to steps

### The key `identity`

A DAG and a step can have the key `identity`. Its value is one of these:

- a map from a provider to its settings
- the name of an [identity connection](#identity-connections)
- a list of maps and names
- `false`, on a step only. The step then has no identity.

```yaml
identity:
  - billing-vault
  - aws: arn:aws:iam::111122223333:role/dagu-etl
    oidc: https://orders.example.com
```

- The key names at least one identity, and at most one for each provider.
- Each name and each setting is written out. A reference such as `${params.ROLE}` is a validation error.
- `defaults` cannot have the key.

### Providers and settings

| Provider | Setting | Meaning |
| --- | --- | --- |
| `aws` | `role_arn` | Required. The ARN of the IAM role that the step acts as. |
| `aws` | `region` | The AWS region for the tools of the step and for the exchange of the token. |
| `gcp` | `pool_provider` | Required. The full name of a provider in a workload identity pool. It has the number of the project, not its ID. |
| `gcp` | `service_account` | The email of the service account that the step acts as. Without it, the DAG itself needs roles at Google Cloud. |
| `gcp` | `project` | The project in which the tools of the step work. |
| `azure` | `tenant_id` | Required. The ID or a domain name of the tenant. |
| `azure` | `client_id` | Required. The client ID of an application or a managed identity. |
| `azure` | `authority_host` | The sign-in URL of a national cloud. The default is the public cloud. |
| `vault` | `address` | Required. The URL of the Vault server. |
| `vault` | `role` | Required. The role of the JWT auth method. |
| `vault` | `mount` | The path of the JWT auth method. The default is `jwt`. |
| `vault` | `vault_namespace` | The Vault namespace of the auth method. |
| `vault` | `ca_cert` | A file with the CA certificate of the Vault server, on the host that runs the step. |
| Every provider | `audience` | The audience of the token. The next table has the defaults. |
| Every provider | `scope` | Whether the provider trusts one `dag`, one `namespace` or the whole `server`. See [Scope of the trust](#scope-of-the-trust). |

`oidc` stands for any other service that accepts OpenID Connect tokens. It has only `audience` and
`scope`.

| Provider | Default audience |
| --- | --- |
| `aws` | `sts.amazonaws.com` |
| `gcp` | `https://iam.googleapis.com/`, followed by `pool_provider` |
| `azure` | `api://AzureADTokenExchange` |
| `vault`, `oidc` | None. `audience` is required. |

Three providers have a short form, in which one text replaces the map of settings. For `aws` the text is
`role_arn`, for `gcp` it is `pool_provider`, and for `oidc` it is `audience`.

`address` and `authority_host` must be HTTPS URLs, since Dagu sends the token there. Plain HTTP is
refused even for a server on the local host. The URLs cannot have a user name, a query or a fragment.

### Scope of the trust

`scope` decides how much the subject of the token names, and so which DAGs a provider trusts together:

| `scope` | The provider trusts |
| --- | --- |
| `dag` | The DAGs of one file. This is the default, except for `azure`. |
| `namespace` | Every DAG of the namespace. This is the default for `azure`, where an application can trust only a few subjects. |
| `server` | Every DAG of the server. |

[The subject](#the-subject) shows the exact text for each scope.

### Which steps get an identity

A step with its own `identity` gets exactly what this key names, and nothing from the DAG. A step without
the key gets the identity of the DAG, if it inherits. Handlers follow the same rules.

| Step | Can have `identity` | Inherits from the DAG |
| --- | --- | --- |
| `run`, on the host or in a container that Dagu starts | Yes | Yes |
| `container.run` and `docker.run` with an image | Yes | Yes |
| `s3.*` | Yes | Yes |
| `agent.run`, `harness.run` | Yes | No |
| Any other step | No | No |

An agent never inherits, so it acts at a cloud only when its own step says so.

Dagu hands the token over in a file, which works only for a process that it starts itself. So these steps
cannot have an identity:

- a step that runs on another host: `ssh.run`, `sftp.*`, `kubernetes.run`, a step with `nodes`, and a
  `run` step of a DAG with `ssh` or with `node: required`
- a step in a container that exists already: a `container` with `exec`, or `container.run` or
  `docker.run` with `container_name` and no image
- `harness.run`, when it can only use [remote agents](067-harness.md)

A step that starts a child DAG cannot have one either. The child DAG names its own identity.

`identity: false` is valid on any step, except on `human.task` and in the body of a `foreach` step.

### Steps in a `foreach` body

The steps in the body of a `foreach` step get no identity. When the DAG has an identity that such a step
would inherit elsewhere, validation fails, so that the step does not run as someone else by surprise.
There are two ways out:

- Set `identity: false` on the `foreach` step. Its body then runs without an identity.
- Move the work to a child DAG with its own `identity`. The child can be in the same file, and then has
  the same subject.

```yaml
steps:
  - id: each
    foreach:
      items: [osaka, kobe]
      steps:
        - action: dag.run
          with: { dag: load-plant, params: "PLANT=${foreach.item}" }
---
name: load-plant
params: { PLANT: "" }
identity:
  aws: arn:aws:iam::111122223333:role/dagu-etl
steps:
  - id: load
    run: ./load.sh "${params.PLANT}"
```

### Identities from a base config

A base config can set `identity` too. The `identity` of a DAG replaces the whole `identity` of its base
config. The values are never merged. The same holds when the migration from v2 makes one base config
[from two](102-namespaces.md#base-config-of-migrated-namespaces).

A DAG can change a handler that its base config defines. Whether the handler keeps its `identity` depends
on the command:

| The DAG sets on the handler | The handler gets |
| --- | --- |
| Other keys only, such as `timeout_sec` | What its `identity` in the base config says, also `false` |
| A new command, such as `run` | The identity of the DAG, if it inherits |
| `identity` | That identity |

The same holds when the second of these base configs changes a handler, a step of a `steps` map or a custom
action from the first one. A step that keeps `action: deploy` keeps its command, even when the base config
changes what `deploy` runs.

## Using an identity in a step

### Environment variables

Dagu gets a token for each identity of a step, and sets the variables that the tools of the provider
read. A variable whose name ends in `TOKEN_FILE` names the file with the token.

| Provider | Variables |
| --- | --- |
| `aws` | `AWS_WEB_IDENTITY_TOKEN_FILE`, `AWS_ROLE_ARN`, `AWS_ROLE_SESSION_NAME`, `AWS_SHARED_CREDENTIALS_FILE`. With `region`: `AWS_REGION`, `AWS_DEFAULT_REGION` |
| `gcp` | `GOOGLE_APPLICATION_CREDENTIALS`, `CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE`. With `project`: `GOOGLE_CLOUD_PROJECT`, `CLOUDSDK_CORE_PROJECT` |
| `azure` | `AZURE_FEDERATED_TOKEN_FILE`, `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_CONFIG_DIR`. With `authority_host`: `AZURE_AUTHORITY_HOST` |
| `vault` | `VAULT_ADDR`, `VAULT_TOKEN`. With the matching settings: `VAULT_NAMESPACE`, `VAULT_CACERT` |
| `oidc` | `DAG_RUN_IDENTITY_TOKEN_FILE` |

These values win over the `env` of the step and of the DAG.

Dagu also removes variables that would make a tool use other credentials, or send the credentials to
another server:

| Provider | Removed variables |
| --- | --- |
| `aws` | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, `AWS_PROFILE`, `AWS_BEARER_TOKEN_BEDROCK`, and the older names `AWS_ACCESS_KEY`, `AWS_SECRET_KEY`, `AWS_DEFAULT_PROFILE` |
| `gcp` | `CLOUDSDK_AUTH_ACCESS_TOKEN`. `CLOUDSDK_AUTH_ACCESS_TOKEN_FILE` and `CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT` become empty. |
| `azure` | `AZURE_CLIENT_SECRET`, `AZURE_CLIENT_CERTIFICATE_PATH`, `AZURE_USERNAME`, `AZURE_PASSWORD`, `AZURE_TOKEN_CREDENTIALS`. Without `authority_host`, also `AZURE_AUTHORITY_HOST` |
| `vault` | `VAULT_AGENT_ADDR`, `VAULT_SKIP_VERIFY`. Without `vault_namespace`, also `VAULT_NAMESPACE` |

### Life of a token

- Dagu gets the token after the preconditions of the step and before its command. Each retry and each
  repetition gets a new one.
- A token is valid for 15 minutes. In a longer step, Dagu replaces the token in the file before it
  expires. So a program must read the file each time it needs the token, and must not keep a copy.
- When Dagu cannot get a new token during the step, the file keeps the old one while Dagu tries again.
- Only the Dagu user can read the files. Dagu deletes them when the step ends, whatever its result.
- If Dagu itself is killed, the files stay. The tokens in them still expire within 15 minutes.

The provider decides how long the access lasts that it gives for a token.

### AWS

The AWS CLI and the AWS libraries trade the token by themselves.

- The keys in `~/.aws/credentials` do not apply.
- The AWS config file still applies, since it also holds settings such as the region. Some libraries
  prefer the credentials or the role of its `[default]` profile to the identity. So keep that profile
  free of both.
- `AWS_ENDPOINT_URL_STS` and `AWS_ENDPOINT_URL` still apply, for a private or compatible endpoint. The
  token goes to the endpoint that they name.

CloudTrail shows each call under the session name `dagu-<dag>-<run-id>`, where `<dag>` is the path of the
DAG file as in the [subject](#the-subject). AWS allows 64 characters, so the end of a long path is cut.
Characters that AWS refuses, such as `/`, become `.`.

### Google Cloud

`gcloud`, `bq` and the Google libraries trade the token by themselves. A token file or an account that
the `gcloud` settings of the Dagu user name does not apply.

Without `service_account`, no account stands between the DAG and Google Cloud. An admin gives roles
directly to the subject of the DAG.

### Azure

The Azure libraries trade the token by themselves. The Azure CLI does not, so the step signs in first:

```yaml
steps:
  - id: list
    identity:
      azure: { tenant_id: contoso.example, client_id: 0f0f0f0f-1111-2222-3333-444444444444 }
    run: |
      az login --service-principal --tenant "$AZURE_TENANT_ID" --username "$AZURE_CLIENT_ID" \
        --federated-token "$(cat "$AZURE_FEDERATED_TOKEN_FILE")"
      az storage blob list --account-name exampledata --container-name raw --auth-mode login
```

This login ends with the step. It does not touch the login of the Dagu user.

### Vault

Dagu signs in to Vault before the command starts. The step gets a Vault token, and not the token of Dagu.

- The role in Vault decides how long the Vault token lives. Dagu does not renew it, so a longer step does
  this itself.
- Dagu revokes the Vault token when the step ends.
- Dagu always checks the certificate of the server. A private CA must be in `ca_cert`, or among those
  that the host trusts.
- Other settings of the sign-in, such as a proxy or a client certificate, come from the environment of
  the Dagu process.
- A Vault server can redirect the sign-in once, as a standby server does. Dagu follows, but never to
  plain HTTP.

### Other services

With `oidc`, the step sends the token itself:

```yaml
steps:
  - id: orders
    identity:
      oidc: https://orders.example.com
    run: |
      curl -H "Authorization: Bearer $(cat "$DAG_RUN_IDENTITY_TOKEN_FILE")" https://orders.example.com/today
```

The service must check the issuer, the subject and the audience. The audience alone proves nothing, since
each DAG of the server can ask for any audience. [Tokens](#tokens) describes what the service receives.

### Containers

A container that Dagu starts gets the files at the same path, read-only, and the same variables.

- The process in the container must run as root or with the user ID of the Dagu user. Any other user
  cannot read the files.
- When a DAG has a `container`, its steps share this container. Steps that run at the same time can then
  read each other's tokens.

The step fails before its command when the files cannot reach the container:

- The Docker host is a remote one.
- Dagu runs on Windows.
- `container_name` names a container that runs already.

In a sandbox, the files are read-only too ([Spec 117](117-sandbox.md#files)).

### Agents

An agent that gets an identity can read the token, as any process of the step can. The rules that keep
[secrets away from an agent](103-step-secrets.md#values-at-the-agent-step) do not apply to a token.

- In an `agent.run` step, a tool call whose arguments hold a token is refused.
- A step with an identity cannot use a [managed OpenCode session](067-harness.md#managed-opencode). It
  uses the OpenCode CLI, and fails when it has `managed: true`.

### Masking and records

Dagu masks each token, and each Vault token, in the logs, the outputs, the error and the recorded fields
of the step.

- Dagu does not find a token that the process has changed, for example into Base64.
- Dagu does not mask files and artifacts that the process writes itself.
- The files that an agent CLI keeps of a [conversation](114-agent-conversations.md) can hold a token that
  the agent saw. No API returns these files.

The record of the step holds, for each identity that got a token in its latest attempt, the provider, the
target, the subject, the ID of the first token and the number of tokens. It never holds a token. The REST
API returns it as the [identities of the step](#identities-in-the-details-of-a-run), and the UI shows it.

## S3 actions

An `s3.*` step with an `aws` identity works with the access of that role, and with nothing else. The AWS
credentials of the Dagu process do not apply.

The region of the bucket is the first of these that is set:

1. `region` of the step, or else of the `s3` block of the DAG
2. `region` of the identity
3. `AWS_REGION` in the `env` of the step or the DAG
4. `us-east-1`

The token is traded in the region from line 2 or 3, or else in that of the bucket. The variables for a
private endpoint apply as for [any other step](#aws).

Such a step cannot also have `access_key_id`, `secret_access_key`, `session_token` or `profile`, from its
own `with` or from the `s3` block. With an identity in the DAG file, this is a validation error. With an
identity connection, the run fails before its first step. When the `s3` block has such a setting, a step
can do one of these:

- set `identity: false`, and use the keys of the block
- set the same key to an empty string in `with`, and use the identity

## Secrets

Dagu can read a secret from AWS, Google Cloud, Azure or Vault with an identity:

```yaml
identity:
  aws: arn:aws:iam::111122223333:role/dagu-etl
secrets:
  - name: DB_PASSWORD             # read with the aws identity of the DAG
    provider: aws
    key: etl/db-password
  - name: BILLING_KEY             # read with the identity connection billing-vault
    provider: vault
    key: kv/data/billing/key
    options:
      identity: billing-vault
  - name: PROXY_PASSWORD          # read with the credentials of the Dagu process
    provider: aws
    key: shared/proxy-password
    options:
      identity: none
```

`options.identity` is the name of an identity connection for the provider of the secret, or `none`.
Without it:

- The secret is read with the identity that the DAG has for this provider.
- If the DAG has none, the secret is read with the credentials of the Dagu process, as in [Spec
  069](069-secrets-providers.md).

The identity of a step never counts, since Dagu reads secrets before the first step. A secret with `ref`
takes no options and gets no identity.

### Settings that apply to a secret

With an identity, Dagu uses none of its own credentials, and never falls back to them. Its other settings
still count, such as a private AWS endpoint. For these settings, the first one that is set applies:

| Provider | Setting | Order |
| --- | --- | --- |
| `aws` | Region of the secret | `options.region` or the ARN of the secret, `region` of the identity, `secrets.aws.region`, the AWS settings of the Dagu process |
| `aws` | Region where the token is traded | `region` of the identity, `secrets.aws.region`, the region of the secret |
| `gcp` | Project | `options.project_id` or the full name of the secret, `project` of the identity, `secrets.gcp.project_id` |
| `azure` | Key vault | `options.vault_url` or the URL of the secret, `secrets.azure.vault_url` |
| `vault` | Address, namespace and CA certificate | The identity alone |

### Vault secrets

- Dagu signs in to Vault for each secret, and revokes the Vault token after the read.
- A leased secret is refused, such as a database account that Vault creates for the reader. It would stop
  working when the Vault token ends.
- A secret with an identity cannot have `vault_address`, `vault_token`, `vault_ca_cert`,
  `vault_client_cert` or `vault_client_key` in its options.

## Identity connections

An identity connection stores the settings of one identity under a name, so that several DAGs can use it.
It is a connection of [Spec 107](107-connections.md) that holds no secret. Nobody signs in to it, and its
status is always `connected`.

It takes the settings of [Providers and settings](#providers-and-settings), with the same defaults.

### Use

- A DAG names the connection in the key `identity`, or in `options.identity` of a secret.
- No other use can name it, such as `mcp.call`, mail or a model. In the same way, `identity` cannot name
  a connection of another kind.
- A run whose DAG breaks this rule fails before its first step. The error names the connection.

### Connection commands

This command stores an identity for two DAGs to share:

```text
dagu connection add aws warehouse --role-arn arn:aws:iam::111122223333:role/dagu-etl --region us-east-1
```

- `add` takes `aws`, `gcp`, `azure`, `vault` or `oidc`. Each setting is an option with hyphens, such as
  `--role-arn`. The exception is `project` of `gcp`, which is `--gcp-project`.
- On a terminal, `add` asks for what is missing. At the end, it shows what to write in the DAG, and the
  `dagu identity setup` command to run next.
- `update` [changes the settings](#changing-the-settings). It takes the options that `add` has for the
  provider of the connection. A setting without its option keeps its value. An empty value, such as
  `--region ""`, removes an optional setting.
- `update` fails without an option. It also fails with an option of another provider, and names the
  provider of the connection.
- `reconnect`, `rotate` and `test` refuse an identity connection. Use `dagu identity test` in place of
  `test`.
- `remove` deletes the connection in Dagu. The trust at the provider stays.

### Changing the settings

This command corrects the role, and keeps the region:

```text
dagu connection update warehouse --role-arn arn:aws:iam::111122223333:role/dagu-load
```

The name and the provider of a connection cannot change.

Most changes, such as another role or another scope, need a new trust at the provider. The web UI and
`update` then say that [the setup](#making-a-provider-trust-a-dag) must be applied again. A change of these
settings needs no new trust:

- `region`, `authority_host` and `ca_cert`
- `project`, when the connection has a `service_account`

The trust for the old settings stays at the provider until its admin removes it.

A change also reaches runs that started before it:

- Each step that starts after the change uses the new settings. The same holds for a retry.
- A step that already runs keeps its target, such as the role. When Dagu [replaces its
  token](#life-of-a-token), the new token has the new scope and audience. After a change of one of these,
  the provider can refuse the step.

## Making a provider trust a DAG

A provider refuses the tokens of a DAG until its admin sets up the trust. Dagu writes this setup, but
never applies it.

### The setup command

`dagu identity setup <dag>` prints the setup for the identity of a DAG. `--format` chooses the form:

| Format | What it prints |
| --- | --- |
| `cli`, the default | A shell script that calls the command-line tool of the provider. On Windows, it needs WSL. |
| `terraform` | A Terraform configuration |
| `keys` | A script that only [sends new keys](#sending-new-keys-to-google-cloud-and-vault) to Google Cloud or Vault |

The document goes to the standard output. The issuer, the subject, the settings and the next command go
to the standard error.

An admin of the provider runs the script or applies the configuration. The author of the DAG chose the
target, such as the role or the address of Vault, so check it first.

An `oidc` identity has no document. The command prints the issuer, the subject and the audience, which
the admin of the service must require.

### What the setup creates

| Provider | Once for each Dagu server | For each subject |
| --- | --- | --- |
| AWS | An OIDC provider in IAM | An entry in the trust policy of the role |
| Google Cloud | A workload identity pool with a provider | A role for the subject, on the service account or on the project |
| Azure | Nothing | A federated credential on the application or the managed identity |
| Vault | A JWT auth method | An entry in the claims of the role |

- The trust names the issuer, the subject and the audience exactly. It has no wildcard.
- The setup grants only the trust. An admin adds permissions, such as access to a bucket.
- A role, an application or a service account that exists gives the DAG everything it is allowed to do.
- For Google Cloud without a service account, the admin names the role when applying the setup. The
  script reads it from `DAGU_ROLE`, and the project from `DAGU_PROJECT` when the identity has no
  `project`. In Terraform, the role is the variable whose name ends in `_role`.
- In Terraform, `azure` works only for an application. For a managed identity, use the script.
- A pool provider at Google Cloud and an auth method in Vault each serve one Dagu server.

### Running the script again

The script looks at what exists and changes only what is missing. So it can run again, and for another
DAG with the same role. It does not ask, but it prints each change to something that exists before it
makes it.

A role keeps its permissions and the subjects that it trusts already. A pool provider and an auth method
get the keys that the server publishes now, in place of the old ones.

The script stops without a further change when it finds something that it should not touch:

| Provider | The script stops when |
| --- | --- |
| AWS | The admin is signed in to another account than that of the role. |
| Google Cloud | The pool provider trusts another issuer. |
| Vault | `VAULT_ADDR` of the admin is not the address in the DAG, the auth method trusts another issuer or fetches its keys itself, or the role was not made by this setup. |

The scripts for AWS and Vault need `jq` to change a role or an auth method that exists.

Terraform cannot see that a Vault role exists already, and takes it over. Look for the role first.

## Testing an identity

`dagu identity test <dag>` sends the provider the token that a run of the DAG would get, and shows the
answer. The DAG does not run. The token has the subject of the real runs, so a trust that passes the test
also holds for them.

| Provider | A pass shows |
| --- | --- |
| `aws` | The role that AWS gave |
| `gcp` with a service account | The service account |
| `gcp` without a service account | Only that Google accepted the token, and not whether a run gets any access. The output has a command that lists the roles of the subject in a project. |
| `azure` | The client ID |
| `vault` | The role and its policies. The Vault token is revoked at once. |
| `oidc` | Nothing. Only the service itself can say whether it accepts the token, so Dagu does not send it. |

- A pass does not show what the identity is allowed to do.
- When the provider refuses the token, the command fails. It shows the message of the provider, the
  claims of the token, and what the provider must hold to accept it.
- AWS and Azure can need some time to learn a new key. When they refuse a key that is less than an hour
  old, the output says to try again later.
- The server sends the token from its own host. The test does not show whether a worker can reach the
  provider.
- The output never holds a token.

## When an identity does not work

A run fails before its first step, and before it reads a secret, in these cases. The error names the
cause:

- The server is not [connected to Dagu Cloud](#connecting-the-server), or cannot sign tokens for another
  reason.
- A name in `identity` is not an identity connection in the namespace of the run, or connections are
  [turned off](107-connections.md#turning-connections-off).
- Two identities of the DAG or of a step are for the same provider. `dagu validate` cannot find this for
  a connection, since it does not read connections.
- The DAG [cannot have a subject](#dags-without-a-subject).
- The subject for Google Cloud has more than 127 bytes. Use a shorter path or a wider `scope`.

An identity that no step and no secret uses is not checked.

Other problems show later:

| Problem | Result |
| --- | --- |
| The provider refuses the token for a secret | The run fails before its first step. The error says what the provider must trust. |
| Dagu gets no token, or Vault refuses the sign-in | The step fails before its command. Its retry policy applies. |
| The provider refuses the token in the step | The command of the step sees the error. |

When the process of a step with an identity fails, the end of its log shows the claims of each token, and
what the provider must hold to accept it. Dagu cannot tell whether the provider was the cause.

A [workflow test](101-workflow-tests.md) gets no token, since it would act as the real DAG.

## Tokens

### Claims

A token is signed with RS256. It always has these claims:

| Claim | Value |
| --- | --- |
| `iss` | The [issuer](#the-issuer) |
| `sub` | The [subject](#the-subject) |
| `aud` | The audience, as one text |
| `iat`, `exp` | When Dagu signed the token, and 15 minutes later |
| `nbf` | One minute before `iat`, for a provider whose clock is late |
| `jti` | A new ID for each token |
| `server_id` | The server ID |
| `namespace` | The namespace of the run |
| `dag` | The DAG, such as `dag:etl/daily`, as at the end of a subject |
| `run_id`, `attempt_id` | The run, and the attempt of the run |
| `root_dag`, `root_run_id` | The DAG and the run at the top. For a run that is no child run, they equal `dag` and `run_id`. |
| `step`, `step_retry` | The name of the step, and its number of retries. For a secret, they are `""` and `0`. |
| `identity` | The name of the identity connection, or else the provider |

### The subject

| Scope | Subject |
| --- | --- |
| `server` | `server:<server-id>` |
| `namespace` | `server:<server-id>:namespace:<namespace>` |
| `dag` | `server:<server-id>:namespace:<namespace>:<source>:<path>` |

`<source>` and `<path>` say where the DAG comes from:

| Where the DAG comes from | Source | Path | Example |
| --- | --- | --- | --- |
| A file in the DAG directory of the namespace | `dag` | The path of the file in that directory | `dag:etl/daily` |
| A file in the library | `library` | The path of the file in the library | `library:reports/weekly` |
| Anything else, such as a definition in an API request, a draft, an edited retry, or a file in another folder | `inline` | The name of the DAG | `inline:cleanup` |

- The ending `.yaml` is left out. The ending `.yml` stays, as in `dag:etl/daily.yml`.
- All DAGs in one file have the subject of the file.
- The keys `name` and `working_dir` do not change the subject of a file.
- Anyone who may run a definition from a request can choose its name. So a trust for an `inline` subject
  covers every such definition with this name in the namespace.
- A `workspace` label does not change the subject.

### When a subject changes

- **A file is moved or renamed.** Later runs have a new subject, and the provider must trust it anew. A
  retry of an earlier run keeps the old one. The old trust should be removed from the provider, since a
  new DAG with the old file name would get the same access. A rename in the web UI or
  [over MCP](022-mcp-change-tool.md#renaming-a-dag) warns about both when an identity in the file has the
  scope `dag`. The identities of steps, secrets and other DAGs in the file count. A named connection
  counts with its own scope, and also when Dagu cannot read it.
- **A file is a symbolic link.** The subject has the path of the link, and not of the file that it leads
  to. It stays the same when the link later leads elsewhere. So `etl.yaml` in a mounted Kubernetes
  ConfigMap is always `dag:etl`.
- **A run is started with the path of a file.** `dagu start /srv/other/etl.yaml` runs an `inline` DAG,
  even when a link in the DAG directory leads to this file.
- **A DAG runs in a backfill.** The runs keep the file that the backfill was started from.

### DAGs without a subject

A DAG gets no token, with any scope, in these cases:

- The path of its file has a character other than letters, digits, `-`, `_`, `.` and `/`. A space is an
  example.
- The name of its namespace has a character other than letters, digits, `-` and `_`.

## Dagu Cloud

A provider needs the public keys of the server to check a token. Dagu Cloud publishes these keys on the
internet, where AWS, Azure and other services read them. So a server signs tokens only while it is
connected to Dagu Cloud.

### Connecting the server

A server is connected when it has an activated license. Each plan counts, also the free one, and so does
a license that has expired. An admin activates a license in the web UI, on the page "Plan & features", or
with `dagu license activate`.

A server without a license is not connected. An offline license, from `license.jwt`, `DAGU_LICENSE` or
`DAGU_LICENSE_FILE`, does not connect a server either.

Dagu needs no network to sign a token. A connected server that cannot reach Dagu Cloud for a while goes
on signing.

### The issuer

The issuer is a URL of Dagu Cloud with the server ID:

```text
https://console.dagu.sh/oidc/servers/<server-id>
```

- `license.cloud_url` can set another address in place of `https://console.dagu.sh`. It must start with
  `https`, or the server signs no token.
- The issuer changes only when the server ID or `license.cloud_url` changes. Each provider must then
  trust the new one. Another license or another `public_url` does not change it.
- A service that supports OpenID Connect finds the public keys through
  `<issuer>/.well-known/openid-configuration`.

### Publishing the keys

Dagu sends the public keys to Dagu Cloud by itself: when the server starts, after a rotation, after a
change of the license, and before a run that needs a key that Dagu Cloud lacks. It never sends a private
key.

A run waits at most five seconds for this, and then goes on with a warning in the log. A failed request
is repeated until Dagu Cloud accepts the keys.

### When Dagu Cloud refuses the keys

AWS, Azure and the services of `oidc` identities then refuse the tokens that a missing key signs.
`dagu identity show` and the [Plan & features page](#user-interface) give the reason:

| Reason | What to do |
| --- | --- |
| The license was revoked, or is no longer valid for this server. | Renew the license, or activate it again. |
| The keys of this server were first published from another Dagu Cloud workspace. | Connect the server to that workspace again, and restart it. |
| The server lost its keys, for example with a new data directory. | Restore the data directory. Or let an owner of the Dagu Cloud workspace allow the new key, on the page that the error names. |
| The clock of the server is wrong by more than five minutes. | Set the clock. |

The server then sends its keys again by itself.

## Signing keys

The server creates its first key when a token or a setup first needs one. The private key stays on the
server, encrypted with the [encryption key](107-connections.md#encryption-key) of the connections.

When Dagu cannot read its keys, it signs no token. It does not create new ones by itself, because each
provider that holds the old keys would refuse them. Restore the data directory or the encryption key.

### Rotating the keys

Dagu never rotates its keys by itself, since Google Cloud and Vault get a new key only from an admin. A
rotation has these steps:

1. `dagu identity rotate add` creates the next key and publishes it. The current key goes on signing.
2. An admin [sends the keys](#sending-new-keys-to-google-cloud-and-vault) to Google Cloud and Vault. The
   other providers fetch them.
3. `dagu identity rotate activate` makes the next key sign. This is refused until Dagu Cloud has had the
   key for one hour, since a provider can use its old copy of the keys until then.

An admin can also make each step on the [Plan & features page](#user-interface) of the web UI.

Each published key has one of these states:

| State | Meaning |
| --- | --- |
| `next` | It is published, and does not sign. There is at most one. |
| `current` | It signs. |
| `retired` | It no longer signs. It stays published for 20 minutes, until its last tokens have expired. |

### Sending new keys to Google Cloud and Vault

Google Cloud and Vault do not fetch the public keys. They hold the ones that an admin gave them. After a
rotation, print a script for each pool provider and each auth method, with any DAG that uses it:

```text
dagu identity setup <dag> --format keys
```

The script replaces the keys there with those that the server publishes now. It creates nothing, and
changes no role and no permission. For the other providers, which fetch the keys, the command fails.
The web UI has the same script under **Keys only** in the setup of an identity.

If Terraform manages the pool provider or the auth method, print and apply the Terraform configuration
again.

### When a key leaked

`dagu identity rotate replace` puts one new key in place of all keys at once. So does **Replace all
keys** on the [Plan & features page](#user-interface). Both ask first. A step that runs can fail until it gets
its next token.

A provider trusts the old keys, also the leaked one, for some time:

| Provider | Trusts the old keys until |
| --- | --- |
| Google Cloud, Vault | An admin sends them the new key. |
| AWS, Azure, services of `oidc` identities | Their copy of the keys expires, after Dagu Cloud got the new key. AWS and Azure do not say how long this takes. |

### Backups

Keep the data directory of a server that uses identities. A server that starts with a new one each time
loses its keys each time.

A restored backup brings back the keys of its time. If Dagu Cloud still has one of them, the server
publishes the restored keys by itself. If not, Dagu Cloud [refuses
them](#when-dagu-cloud-refuses-the-keys). So a leaked key that was replaced does not come back with a
backup.

## Runs on workers

A worker has no signing key. It asks the coordinator for each token, and trades the token with the
provider itself. So the host of the worker must reach the provider. When the worker cannot reach the
coordinator, the step or the secret fails.

The coordinator signs a token only for a run that it sent to this worker, or for a child run in it. It
does so only while the step that uses the identity runs, or for a secret that uses it.

### Upgrading workers

**Upgrade the coordinator and every worker before a DAG names an identity.** An older worker does not
know the key.

- A run whose DAG file has the key `identity`, even with `false`, goes only to a worker that knows it.
  When only older workers match, the run waits or fails, and the error says to upgrade them ([Spec
  107](107-connections.md#workers)).
- An older worker can still start a child DAG of another file in its own process. The child then fails.
  But a Vault secret with `options.identity` is read with the Vault token of the worker.

### Child DAGs on workers

When the parent runs on a worker, the coordinator must find each child DAG by itself. Two rules follow:

- **Write out the name of the child DAG in the step.** A child gets no token when its name comes from a
  reference, when it belongs to a remote action, or when an agent starts it as a tool. The runs below it
  get none either. If such a child uses an identity and has to go to a worker of its own, it does not
  start.
- **Do not edit the file of a child DAG while it runs.** The running child can then get no more tokens.
  Start the root run again.

When the parent runs on the host of the server, its children have no such limits. One exception: a child
that is sent to a worker and named by a path, such as `./load`, has an `inline` subject. Name it without
a path.

## What an identity protects against

With an identity, there is no key to steal that works for months: a token expires within minutes. An
identity does not separate the authors of DAGs on one server from each other. Against a worker that
someone took over, it protects only in part.

### Authors of DAGs

A Dagu server and its workers are one trust domain. Whoever can write a DAG on the server can get a token
for each DAG of the server. This is so even when all runs go to workers, since a DAG can choose the host
of the server with `worker_selector: local`.

So a trust for one DAG limits mistakes, and tells the DAGs apart in the logs of the provider. To separate
teams, use separate Dagu servers.

### Workers

What a worker that was taken over can reach depends on how it joined the coordinator:

- **With the shared token of all workers**, it can start any DAG in any namespace and get its tokens. The
  same holds for everyone who can reach the port of a coordinator without `coordinator.require_token`.
- **With a [certificate of its own](108-peer-transport.md#worker-certificate)**, it gets tokens only for
  runs that it holds, and for the child runs that these call. It cannot start another run of a DAG that
  uses an identity.

A certificate does not limit which waiting runs a worker can take. A worker that was taken over can take
a run that `worker_selector` meant for another worker, and get its tokens.

The claims `step` and `step_retry`, and the `run_id` of a child run, are what the worker reported. All
other claims come from the records of the coordinator.

## `dagu identity`

| Command | Use |
| --- | --- |
| `show` | Shows the issuer, the server ID, the keys, and whether Dagu Cloud has them |
| `setup <dag>` | Prints [the setup](#the-setup-command) that makes a provider trust the DAG |
| `test <dag>` | [Tests](#testing-an-identity) whether the provider accepts the DAG |
| `rotate add`, `activate` or `replace` | [Rotates the keys](#rotating-the-keys) |

Each command asks the server of the CLI context, which must be running. No command prints a token or a
private key.

`setup` and `test` take these arguments:

| Argument | Meaning |
| --- | --- |
| `<dag>` | The name of the DAG file, without a path. A file in a subdirectory is not found. |
| `--identity` | Which identity, when the DAG has several: the name of a connection, or the target, such as the ARN of a role. Without it, the error lists the names. |
| `--library` | The DAG is in the library. |
| `--namespace` | The namespace. |

- `--identity` can name a connection that the DAG does not use. So the trust can exist before the DAG
  needs it.
- `--identity` works without a DAG for a connection whose `scope` is `namespace` or `server`.

`rotate replace` asks before it acts. Without a terminal, it needs `--yes`.

## REST API

| Route | Use |
| --- | --- |
| `GET /identity` | Returns the [state of the server](#state-of-the-server). |
| `POST /identity/rotate` | Rotates the keys. `step` is `add`, `activate` or `replace`. It returns the new state. |
| `POST /identity/setup` | Returns the [setup](#setup-through-the-api) of an identity. |
| `POST /identity/test` | [Tests](#test-through-the-api) an identity. |

The API writes the settings of a provider in camel case: `role_arn` is `roleArn`.

### State of the server

| Field | Value |
| --- | --- |
| `serverId` | The server ID |
| `issuer` | The issuer, also while the server is not connected |
| `keys` | The published keys, each with `kid`, `state` and `createdAt`. A `next` key has `activatableAt` once Dagu Cloud has it, and a `retired` key has `retiredAt`. |
| `cloudUpload` | `acknowledgedAt`, when Dagu Cloud accepted the keys, or `error`, why it does not have them. With neither, Dagu is sending them. |
| `error` | Why the server signs no token |
| `trustBoundary` | A sentence that says that the server and its workers are one trust domain |

A rotation that the keys do not allow answers 409 and changes nothing. An example is `add` when there is
a `next` key, or any step before the first key exists.

### Naming an identity in a request

`setup` and `test` take the same request:

| Field | Value |
| --- | --- |
| `dag` | The name of the DAG file. It is optional for a connection whose `scope` is `namespace` or `server`. |
| `identity` | Which identity, as in `--identity`. It is optional for a DAG that has one identity. |

- The query parameter `namespace` selects the namespace.
- `library=true` finds the DAG in the library.
- The identities of a DAG include those of its steps, handlers and secrets, and those of the other DAGs
  in its file.

| Status | When |
| --- | --- |
| 400 | The request matches no identity or several, or names a connection with the scope `dag` without a DAG. |
| 403 | The caller lacks a [permission](#permissions). |
| 404 | The DAG or the connection does not exist, or the caller may not see it. |

### Setup through the API

| Field | Value |
| --- | --- |
| `provider`, `identity` | The provider and its settings, with the defaults |
| `issuer`, `subject` | The claims that the provider must trust |
| `cli`, `terraform` | The two forms of the setup. An `oidc` identity has none. |
| `keys` | The script that only sends the keys, for Google Cloud and Vault |
| `notes` | Warnings about the subject, each with `code` and `message`. The code `inline_subject` marks an `inline` subject. |
| `trustBoundary` | As in the state of the server |
| `error`, `errorCode` | Why there is no setup |

When Dagu cannot write a setup, the answer is still 200, with `error` and the claims that are known.
`errorCode` is `not_connected` when the server is not connected to Dagu Cloud. It is `no_key` when the
server has no key and the caller may not create one. For any other reason, it is absent.

### Test through the API

The answer is 200, also when the provider refuses the token. It is 409 when the server cannot sign a
token.

| Field | Value |
| --- | --- |
| `ok` | Whether the provider accepted the token. It is always `true` for `oidc`. |
| `principal` | Whom the provider took the token for. When it is absent and `ok` is `true`, the test cannot tell whether a run gets access. |
| `error` | Why the provider refused the token |
| `issuer`, `subject`, `audience` | The claims of the token |
| `trust` | What the provider must hold to accept the token |
| `notes` | More that helps to read the result |

A request that names a remote node is refused.

### Identity connections through the API

The routes are those of [Spec 107](107-connections.md#rest-api), with these differences:

- `POST /connections` takes `provider` and the settings in `identity`. `grant` is `workload_identity`,
  and can be left out.
- `PATCH /connections/{name}` takes only `identity`, and replaces all settings.
- An error names the setting, such as `identity.roleArn`.
- A response also has `issuer`, and `subjectPrefix`, the subject with the scope `namespace`.
- `GET /connection-providers` lists the settings of each provider in `identityFields`, with their
  defaults.

### Identities in the details of a DAG

The details of a DAG list its identities in `identities`. Each entry has the `name` to use in a request,
and the names of its `steps` and `secrets`. When the server is not connected to Dagu Cloud,
`identityErrorCode` is `not_connected`.

### Identities in the details of a run

In the details of a run, each step and handler lists in `identities` whom its latest attempt acted as:

| Field | Value |
| --- | --- |
| `provider` | The provider |
| `target` | The role ARN for `aws`. The service account for `gcp`, or `pool_provider` without one. The tenant and the client ID for `azure`. The address, the mount and the role for `vault`. The audience for `oidc`. |
| `subject` | The [subject](#the-subject) of the tokens |
| `tokenId` | The claim `jti` of the first token |
| `tokens` | The number of tokens. A long step gets [several](#life-of-a-token). |

- The list comes from the run and not from the DAG. So it stays the same when the DAG changes later.
- An identity is listed once it has a token, also when the provider refuses this token.
- A step that got no token has no `identities`.
- An identity that only [reads secrets](#secrets) is not listed. Dagu reads secrets before the first step,
  and the run keeps no record of these tokens.

## MCP

An AI client uses two actions of `dagu_execute`. [Spec 036](036-mcp-execute-tool.md#identities) defines them:

| Action | Used in place of |
| --- | --- |
| `setup_identity` | `dagu identity setup` |
| `test_identity` | `dagu identity test` |

They return what the REST API returns, and need the same permissions. But a setup has only the document that the
parameter `format` names. The result of `setup_identity` says that the setup changes the cloud account of the user, and
that the client runs it only when the user asks for that.

## User interface

- **Page of a DAG.** It lists the identities of the DAG with their steps and secrets. Each one shows its
  setup, and has a button to test it. The page warns when the server is not connected to Dagu Cloud.
- **Page of an identity connection.** It shows the setup and the test too. For the scope `dag`, it asks
  for the DAG. Edit [changes the settings](#changing-the-settings), for a person who may do so.
- **Details of a step in a run.** They show the provider and the target of each identity that the step used.
  Each one opens to its subject and the ID of its first token, to copy. The subject is what providers log.
  The token ID helps with a service that logs it, such as one that takes `oidc` tokens.
- **Plan & features page.** Under **Signing keys**, it shows an admin the [keys](#signing-keys) of the server.

**Signing keys** shows:

- each published key with its state and its age
- whether Dagu Cloud has the keys, or why not
- why the server signs no token, when it signs none, and that Dagu Cloud gets no new keys meanwhile

It shows less for a server without a key, or with keys that it cannot read:

- When the server is connected to Dagu Cloud, **Signing keys** shows only why the server signs no token.
  When the server can sign, **Signing keys** is not there.
- When the server is not connected, **Signing keys** is not there.

The buttons make the steps of a [rotation](#rotating-the-keys):

| Button | What it does |
| --- | --- |
| **Add next key** | Adds the next key. It is not there while a next key waits. |
| **Activate** | Makes the next key sign. It works once Dagu Cloud has had the key for one hour. Until then, the time from which it works stands beside it. As long as Dagu Cloud does not have the key, there is no such time, and the page says that it is one hour after Dagu Cloud has the key. |
| **Replace all keys** | Replaces every key, for a key that [leaked](#when-a-key-leaked). It asks first, and says which providers trust the old keys for how long, and that running steps can fail. |

While a next key waits, and after a replacement, the page says how each provider gets the new key.

## Permissions

A role counts in the namespace of the DAG or the connection.

| Action | Needed role |
| --- | --- |
| Read the setup of an identity | `viewer` or higher |
| Read a setup that creates the first key of the server | `manager` or higher |
| See which identities a step of a run used | `viewer` or higher |
| Test an identity | `developer` or higher |
| Test an identity of a DAG in the library | `admin` |
| Create, change or remove an identity connection | `manager` or higher |
| See the state of the server, or rotate the keys | `admin` |

- A test sends a real token. So it also needs a server whose permissions `write_dags` and `run_dags` are
  on, and whose DAGs git sync does not keep read-only.
- A connection decides where DAGs send their tokens. So creating or changing one also needs `write_dags`,
  and is refused while git sync keeps the DAGs read-only. Removing one needs neither.
- Only an admin reads why the server cannot sign tokens or send its keys, since the reason can name files
  of the server. Other callers read that the log of the server has it. The exception is a server that is
  not connected, which everyone can read.

### External authorization

When an external policy decides on requests in place of roles, Dagu asks it for these actions:

| Action | Asked for |
| --- | --- |
| Create or change an identity connection | `connections.write` and `workflows.write` |
| Test an identity | `connections.write`, `workflows.write` and `runs.start` |

A test must name the DAG file exactly, including upper and lower case.

### Audit

The audit log records:

- each rotation of the keys, as `identity_rotate`
- each test that signed a token, as `identity_test`, with the target, the host, the subject, the audience
  and the outcome
- a difference between the keys at Dagu Cloud and those of the server, as `identity_keys_mismatch`
- each change of an identity connection, as for [other connections](107-connections.md#audit)

The first three have the category `system`. The log has no entry for each token of a step.
