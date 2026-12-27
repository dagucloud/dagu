# Spec 069: Secrets Providers

A secret is a value that a workflow needs but must not contain, such as a password or a token. The workflow
file only says where the value is kept. Dagu reads the value when a run starts, gives it to the steps as an
environment variable, and hides it in logs and run records.

## Scope

This spec defines:

- how a workflow declares a secret
- the providers, and what `key` and `options` mean for each of them
- when Dagu reads a secret, and what happens when it cannot
- what Dagu hides, and what this means for a retry
- the credentials and the settings that each provider needs on the server

It does not define the pages and the API that manage the secrets that Dagu itself stores.

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Which steps get a secret | [Spec 103](103-step-secrets.md) |
| How commands and fields use an environment variable, and which value wins | [Spec 006](006-value-resolution-env.md) |
| Secrets of a runtime profile | [Spec 070](070-runtime-profiles.md) |
| SSH credentials that come from a stored secret | [Spec 042](042-ssh-run.md) |
| Reading a secret with a workload identity | [Spec 116](116-workload-identity.md#secrets) |
| Connections, and using their tokens as secrets | [Spec 107](107-connections.md#token-export) |
| Secrets in a workflow test | [Spec 101](101-workflow-tests.md#secrets) |

## Goal

Everyone who can open a workflow file, or its Git history, can read a password in it. A workflow with
secrets can be shared, because it has only the name and the place of each value. When a value changes at
that place, the next run uses the new one, and the file stays the same.

```yaml
secrets:
  - name: DB_PASSWORD
    provider: aws
    key: prod/db
    options:
      field: password
  - name: API_TOKEN
    provider: env
    key: PROD_API_TOKEN
steps:
  - id: migrate
    run: ./migrate.sh
```

`migrate.sh` reads `DB_PASSWORD` and `API_TOKEN` from its environment. When it prints one of the values, the
log shows `*******` instead.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Child run**: a run of a DAG that a step of another run starts.
- **Provider**: the place from which Dagu reads a secret, such as AWS Secrets Manager or a file.
- **Stored secret**: a secret that Dagu itself keeps. No outside provider is involved.
- **Masking**: replacing the value of a secret with `*******`.
- **Output**: a value that a step gives to later steps. An **output variable** is an output that a step sets
  with `output: NAME`.
- **Run record**: what Dagu keeps about a run, such as its status, its errors and the outputs of its steps.
- **Handler**: a step under `handler_on`, which runs before the other steps or after an event, such as the
  failure of the run.
- **Base config**: a file with settings that all DAGs inherit.
- **Dagu process**: the process that executes the run.
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The
  coordinator is the Dagu process that sends runs to the workers.

## Declaring a secret

`secrets` at the top level of a DAG is a list. Each entry has these keys:

| Key | Meaning |
| --- | --- |
| `name` | Required. The environment variable that the steps get. |
| `provider` | The name of a [provider](#providers). |
| `key` | What to read from the provider. Each provider has its own format. |
| `options` | More settings for the provider. |
| `ref` | The name of a [stored secret](#stored-secrets). |

An entry has either `provider` and `key`, or `ref`. `options` goes only with a provider.

### Names

- A name has letters, digits and `_`, and does not start with a digit.
- It appears only once in the list.
- It does not start with `DAGU_`, and is not a variable that Dagu sets for every run or step, such as
  `DAG_NAME` ([Spec 017](017-built-in-run-context.md)). Do not use the name of a variable that only some runs
  have, such as `WEBHOOK_PAYLOAD` or `DAG_FAILED_STEPS`, since the value of Dagu replaces the secret there.

### Values of `key` and `options`

Dagu uses `key` and `options` as they are written. It does not replace a reference such as
`${params.STAGE}` in them.

Each option is text. Put a number in quotes, as in `version: "3"`. Without the quotes, the DAG fails
validation.

### Stored secrets

`ref` reads a secret that Dagu itself stores:

```yaml
secrets:
  - name: DB_PASSWORD
    ref: prod/db-password
```

The value of `ref` has one or more parts, separated by `/`. Each part starts with a lowercase letter or a
digit. The other characters are lowercase letters, digits and `-`.

Where Dagu looks for the secret depends on the server:

- With [namespaces](102-namespaces.md#settings), it looks in the namespace of the DAG.
- Without namespaces, it looks in the workspace that the `workspace` label of the DAG names. When there is
  no secret with this name, or no label, it looks among the global secrets.

A secret that was disabled fails the run.

### Secrets of a base config

A DAG without `secrets` gets the secrets of its base config. A DAG with its own `secrets` gets only those.
Dagu does not merge the two lists.

## Providers

| Provider | What it reads |
| --- | --- |
| [`env`](#env) | An environment variable |
| [`file`](#file) | A file |
| [`aws`](#aws) | A secret in AWS Secrets Manager |
| [`gcp`](#gcp) | A secret in Google Cloud Secret Manager |
| [`azure`](#azure) | A secret in Azure Key Vault |
| [`alibaba`](#alibaba) | A secret in Alibaba Cloud Key Management Service |
| [`vault`](#vault) | One field of a secret in HashiCorp Vault |
| [`kubernetes`](#kubernetes) | One entry of a Kubernetes Secret |
| [`connection`](#connection) | The token of a connection |

`aws`, `gcp`, `azure` and `vault` also have the option `identity`, which
[Spec 116](116-workload-identity.md#secrets) defines.

An option that the provider does not know fails the run with `aws`, `gcp`, `azure`, `alibaba` and
`connection`. The other providers ignore it.

[Setting up the providers](#setting-up-the-providers) lists what each provider needs on the server.

### One field of a JSON secret

A secret in a cloud often holds several values as a JSON object, such as
`{"user": "app", "password": "s3cret"}`. With `aws`, `gcp`, `azure` and `alibaba`, the option `field`
selects one of them:

- `field` is the name of a field at the top level of the object.
- A text arrives without its quotes. Any other value, such as a number or an object, stays JSON.
- The run fails when the secret is not a JSON object or does not have the field.

Without `field`, the steps get the whole secret.

### `env`

`key` is the name of an environment variable. Dagu takes the first one that it finds:

1. a variable from `env`, a `dotenv` file or the [runtime profile](070-runtime-profiles.md) of the run
2. a variable of the Dagu process

A parameter or another secret of the DAG does not count.

This provider does not read the [credentials of Dagu](006-value-resolution-env.md#which-host-variables-reach-a-step)
from the Dagu process, such as `DAGU_ENCRYPTION_KEY`. A `key` with such a name fails the run, unless the first place has
a variable with this name.

There are no options.

### `file`

`key` is the path of a file. An absolute path is used as it is. A relative path is looked up in these
folders, in this order:

1. the `working_dir` of the DAG
2. the folder of the DAG file
3. the current folder of the Dagu process

There are no options.

The value is the complete content of the file. A line break at the end belongs to it too, so the steps get it.

For a DAG with a step in a sandbox, [Spec 117](117-sandbox.md) limits which files Dagu reads.

### `aws`

`key` is the name of the secret or its full ARN.

| Option | Meaning |
| --- | --- |
| `region` | The region of the secret |
| `version_id` | The ID of the version to read |
| `version_stage` | The stage of the version to read, such as `AWSPREVIOUS`. The default is the current version. |
| `field` | See [One field of a JSON secret](#one-field-of-a-json-secret) |

Dagu uses the first region that is set:

1. the region in the ARN, or `region`. When both are set and differ, the run fails.
2. the setting `secrets.aws.region`
3. the AWS settings of the Dagu process, such as `AWS_REGION`

A secret with binary data arrives as Base64 text.

### `gcp`

`key` is the ID of the secret or its full name:

```text
prod-db
projects/my-project/secrets/prod-db
projects/my-project/secrets/prod-db/versions/5
projects/my-project/locations/us-central1/secrets/prod-db
projects/my-project/locations/us-central1/secrets/prod-db/versions/5
```

| Option | Meaning |
| --- | --- |
| `project_id` | The project of the secret. The default is the setting `secrets.gcp.project_id`. |
| `location` | The location of a regional secret. The default is the setting `secrets.gcp.location`. |
| `version` | The version to read. The default is `latest`. |
| `field` | See [One field of a JSON secret](#one-field-of-a-json-secret) |

A full name already has the project and the location, so it cannot go with `project_id` or `location`. A name
with a version cannot go with `version`.

### `azure`

`key` is the name of the secret or its URL:

```text
prod-db
https://my-vault.vault.azure.net/secrets/prod-db
https://my-vault.vault.azure.net/secrets/prod-db/<version>
```

| Option | Meaning |
| --- | --- |
| `vault_url` | The URL of the key vault, such as `https://my-vault.vault.azure.net`. The default is the setting `secrets.azure.vault_url`. |
| `version` | The version to read. The default is the latest one. |
| `field` | See [One field of a JSON secret](#one-field-of-a-json-secret) |

A URL in `key` cannot go with `vault_url`. A URL with a version cannot go with `version`.

The host must be a key vault in the public cloud, the US government cloud or the cloud in China.

### `alibaba`

`key` is the name of the secret or its full ARN, such as
`acs:kms:cn-hangzhou:1234567890123456:secret/prod-db`.

| Option | Meaning |
| --- | --- |
| `region` | The region of the secret. The default is the setting `secrets.alibaba.region`. |
| `version_id` | The ID of the version to read |
| `version_stage` | The stage of the version to read. The default is the current version. |
| `field` | See [One field of a JSON secret](#one-field-of-a-json-secret) |

A run fails when no region is set, or when `region` and the region in the ARN differ.

### `vault`

`key` is the path of the secret, followed by the name of a field. With the option `field`, `key` is only the
path. These two entries read the same value:

```yaml
secrets:
  - name: DB_PASSWORD
    provider: vault
    key: kv/data/prod/db/password
  - name: DB_PASSWORD_AGAIN
    provider: vault
    key: kv/data/prod/db
    options:
      field: password
```

With version 2 of the KV engine, write `data` after the path of the engine, as in the example. A `key` with
no `/` reads the field `value`.

| Option | Meaning |
| --- | --- |
| `field` | The field to read |
| `vault_address` | The URL of the Vault server |
| `vault_token` | The token with which Dagu signs in |
| `vault_ca_cert` | A file with the CA certificate of the server |
| `vault_client_cert`, `vault_client_key` | Files with a client certificate and its key |

Each option that starts with `vault_` replaces one of the [settings](#settings). For example, `vault_address`
replaces `secrets.vault.address`. Everyone who can open the DAG file can read a token in `vault_token`, so
prefer the setting.

### `kubernetes`

`key` is the name of the Secret and the name of an entry in it, as in `app-secrets/db-password`.

| Option | Meaning |
| --- | --- |
| `namespace` | The Kubernetes namespace. The default is the setting `secrets.kubernetes.namespace`, and then `default`. |
| `secret_name` | The name of the Secret. `key` is then only the name of the entry. |
| `secret_key` | The name of the entry. `key` is then only the name of the Secret. |
| `kubeconfig` | The file that describes the cluster and the sign-in. It replaces the setting `secrets.kubernetes.kubeconfig`. |
| `context` | The context in this file. It replaces the setting `secrets.kubernetes.context`. |

`name` means the same as `secret_name`, and `field` the same as `secret_key`.

### `connection`

`key` is the name of a connection in the namespace of the DAG. The steps get an access token of this
connection. [Spec 107](107-connections.md#token-export) defines who must allow this, how long the token works
and what it does not protect.

The option `service` names a service of the connection. The run fails when the connection does not have it.

## When Dagu reads a secret

Dagu reads all secrets of a DAG once, before the first step of a run. A step that repeats, or that its
retry policy starts again, keeps the same values.

These read the secrets again:

- a retry of a run
- a run that goes on after an approval or a human task

A child run reads the secrets that its own DAG declares
([Spec 006](006-value-resolution-env.md#secrets-for-a-child-run)).

A stored secret can be read later: on a worker, when steps list the secrets that they need. Then Dagu reads
it when such a step starts ([Spec 103](103-step-secrets.md#resolution)).

`dagu validate` reads no secret. `dagu dry` reads them, but only warns about one that it cannot read.

## Using a secret in a step

A secret is an environment variable of the step. By default, every step gets every secret of the DAG, except
a step with `agent.run`. [Spec 103](103-step-secrets.md) defines how to give a secret to some steps only.

[Spec 006](006-value-resolution-env.md#secrets-in-commands-and-fields) defines what happens to the value when a
command or a field refers to it.

## When a secret cannot be read

### Errors before a run

These mistakes fail `dagu validate`, and the run does not start. The error names the secret:

- `name` breaks a rule of [Names](#names).
- The entry has both `ref` and `provider` or `key`, or lacks one of `provider` and `key`.
- `options` is used with `ref`.
- `ref` does not have the form of [Stored secrets](#stored-secrets).
- A value in `options` is not text.
- With `provider: connection`, `key` is a reference, or cannot be the name of a connection.

### Errors when a run starts

Validation does not check whether the provider exists, or whether it accepts `key` and `options`. Such a
mistake fails the run when it starts, and so does a value that Dagu cannot read.

The run then fails before its first step. No step and no handler runs. The error gives the cause, and in most
cases names the secret and the provider:

| Cause in the error | Meaning |
| --- | --- |
| `unknown secret provider: <provider>` | No provider has this name. |
| `environment variable "<key>" is not set` | `env` did not find the variable. |
| `environment variable "<key>" is a credential of Dagu, which no DAG can read` | `key` of `env` names one of the credentials of Dagu. |
| `secret file not found: <path>` | `file` did not find the file. |
| `AWS Secrets Manager secret "<key>" was not found` | The secret does not exist in this region. |
| `connection "<key>" does not allow token export` | An admin has not [allowed it](107-connections.md#token-export). |

## Masking

Masking keeps a secret out of the places where Dagu shows or stores text. It does not limit a step, which has
the real value and can send it anywhere.

### What Dagu masks

Dagu masks each secret of a run in these places:

- the logs of every step, also of a step that does not get the secret
- the files that `stdout` and `stderr` of a step name
- what `dagu start` and similar commands print about the run
- the run record: errors, outputs, the fields of the steps, and the parameters and the `parallel` items that a
  step gives to its child runs

A child run also masks the secrets of the run that started it.

Inside JSON, characters such as `"` and line breaks are written in another way. Dagu also finds a secret in
this form.

Some programs drop the line breaks at the end of a value, as `$(...)` in a shell does. Dagu finds the value with and
without them, and does not mask the line breaks themselves.

**Values in a JSON secret.** When a DAG takes a value out of a JSON secret with a path, as in `${DATA.password}`,
Dagu masks this value too, from the start of the run:

- The path can be in the DAG file or in its base config.
- It can also start at a variable or a parameter that has the value of the secret, or a part of it.
- Dagu does not mask a selected value with fewer than four characters, nor `true`, `false` and `null`. Too much
  other text contains them.

[Spec 107](107-connections.md#masking) defines which tokens Dagu masks although no secret holds them.

### What stays visible

Dagu looks for the whole value. So these stay visible:

- a value that a program has changed, for example into Base64
- a part of the value, such as one line of a private key
- a value that a step takes out of a JSON secret itself, such as with `jq`
- files that a step writes itself, also artifacts
- the parameters in the record of a child run. The child DAG should declare the secret itself, and not take it
  as a parameter.

A very short value causes the opposite problem. With the secret `1`, Dagu masks every `1` in the logs.

## Outputs that hold a secret

### Within a run

Masking does not change what steps give to each other. When a step publishes an output that holds a secret,
the later steps of the run read the real value. Only the run record has the masked one.

### After a retry

Some runs do not execute every step. They take the outputs of a finished step from the run record, and there a
secret is masked. This happens in:

- a retry of a run or of a single step, also with a changed DAG
- a run that goes on after an approval or a human task
- a run that takes over outputs of another run
- a retry of a step that starts child runs, also by its `retry_policy`. Dagu then retries the child runs.
- a retry by the `retry_policy` of a step inside a child run that a `parallel` step started

A step that reads a masked output in such a run fails, so that it never works with asterisks in place of the
value:

```text
step "use" reads output "token" of step "login", which was stored masked because it holds a secret; step "login" has to run again, together with the steps after it, to produce it
```

An output without a secret is used again as usual.

### How to avoid the error

Let a step read a secret itself, and not through the output of another step:

```yaml
secrets:
  - name: API_TOKEN
    provider: env
    key: PROD_API_TOKEN
steps:
  - id: build
    run: ./build.sh
    approval:
      prompt: Deploy this build?
  - id: deploy
    depends: build
    run: ./deploy.sh
```

`deploy.sh` reads `API_TOKEN` from its environment. It gets the real value after the approval too, because
Dagu reads the secret again when the run goes on.

Some secrets come from a step, such as a token from a login. Then retry this step, together with the steps
after it. If they belong to a child run, retry the child run and not its parent.

After an approval or a human task, no retry helps. The step before it cannot run again unless the approval or
the task opens again. So a step after it must always read the secret itself.

### Which references fail

A step fails when one of its fields has a reference to a masked output:

| Reference | What must not be masked |
| --- | --- |
| `${steps.<id>.outputs.<name>}` | This output |
| `${<id>.outputs}`, or a part of it | Every output that the step published. If it published none, its captured output |
| `${<id>.output}`, or a part of it | The captured output of the step |
| `$NAME`, `${NAME}`, `${env.NAME}`, or a part of it | The output variable `NAME`, unless `env` of the step sets another value |

For a part, the whole output counts. `${login.output.region}` fails when any other field of the output holds a
secret.

A supplied value replaces the masked one, and the reference works. It can come from the
[start of a run with selected steps](013-step-run.md#selected-step-runs), or from an input of an approval with
the name of the output variable. One reference still fails: `${<id>.output}` of a step that also has
`stdout.outputs`.

### Where a step gets the masked text

In these cases there is no error, and the reader gets `*******`:

- **A program that reads an output variable from its environment.** This includes `$NAME` in `run`, when
  [the shell replaces it](006-value-resolution-env.md#plain-variables-in-run), and a variable that `pass_env`
  passes on. It does not include `$NAME` in a `condition`: there, the step fails.
- **A handler or a human task.** They only report about the run. The preconditions of a human task are still
  checked.

### When the step fails

The step usually fails before it does anything. This holds also when only a precondition reads the output:
the step then fails, and is not skipped.

Some fields are read later, and then the step fails at that moment:

- `items` of a `foreach`: when the step starts its items
- the condition of a `repeat_policy`, and a field of `output` in the object form: after the command has run

Another attempt would fail in the same way. So `retry_policy` and `repeat_policy` do not start one, and
`mark_success` of `continue_on` does not turn the failure into a success.

## Setting up the providers

This section is for the operator of the server.

### Credentials

A DAG names no credentials for a cloud. Dagu uses what the Dagu process has:

| Provider | What the Dagu process needs |
| --- | --- |
| `env` | The variable in its environment, unless the DAG or a profile sets it |
| `file` | Permission to read the file |
| `aws` | Any credentials that the AWS tools find: environment variables, the AWS configuration files, or the role of the host or the container |
| `gcp` | Application Default Credentials: a credentials file, the login of the `gcloud` tool, or the service account of the host |
| `azure` | A service principal in environment variables, a managed identity, or the login of the Azure CLI |
| `alibaba` | Any credentials that the Alibaba Cloud tools find: environment variables, their configuration file, or the role of the host |
| `vault` | A Vault token, from the [settings](#settings) or from `VAULT_TOKEN` |
| `kubernetes` | A kubeconfig file: the one from the settings, the one in `KUBECONFIG`, or `~/.kube/config`. Without any of them, the service account of the pod in which Dagu runs |
| `connection` | Nothing. Dagu stores the sign-in of the connection. |

With a [workload identity](116-workload-identity.md#secrets), Dagu reads secrets from `aws`, `gcp`, `azure` and
`vault` without credentials of its own.

### Settings

These settings in the configuration file are defaults for all DAGs. An option of a secret replaces its setting.

| Setting | Meaning |
| --- | --- |
| `secrets.aws.region` | The AWS region |
| `secrets.gcp.project_id` | The Google Cloud project |
| `secrets.gcp.location` | The location of regional secrets in Google Cloud |
| `secrets.azure.vault_url` | The URL of the key vault |
| `secrets.alibaba.region` | The Alibaba Cloud region |
| `secrets.alibaba.endpoint` | The host name of a private endpoint, without `https://` |
| `secrets.alibaba.ca_file` | A file with the CA certificate of this endpoint. It needs `secrets.alibaba.endpoint`. |
| `secrets.vault.address` | The URL of the Vault server |
| `secrets.vault.token` | The Vault token |
| `secrets.vault.token_file` | A file with the Vault token, in place of `secrets.vault.token` |
| `secrets.vault.ca_cert` | A file with the CA certificate of the Vault server |
| `secrets.vault.client_cert`, `secrets.vault.client_key` | Files with a client certificate and its key |
| `secrets.kubernetes.namespace` | The Kubernetes namespace |
| `secrets.kubernetes.kubeconfig` | The kubeconfig file |
| `secrets.kubernetes.context` | The context in the kubeconfig file |

Each setting can also come from an environment variable. For `secrets.aws.region`, it is
`DAGU_SECRETS_AWS_REGION`, and the others follow the same pattern.

- **Vault.** For a value that is not set, the standard variables of Vault apply, such as `VAULT_ADDR`.
- **AWS.** `AWS_ENDPOINT_URL` sends the requests to a private or compatible endpoint.
- **Alibaba Cloud.** With `endpoint`, a secret cannot come from another region than `secrets.alibaba.region`.

### Reading secrets on a worker

A worker reads the secrets of its runs itself. So the credentials, the settings, the environment variables and
the files of this section must be on each worker.

Stored secrets and `connection` are the exceptions. The worker gets these values from the coordinator, and
needs nothing of its own.
