# Workload Identity

A step or a secret gets a token that lasts 15 minutes and trades it for the credentials of a cloud, so no cloud key is stored in Dagu. The server signs the token, and the provider must trust the DAG first.

## Name An Identity

```yaml
identity:                         # the steps whose process Dagu starts
  aws: arn:aws:iam::111122223333:role/dagu-etl
steps:
  - id: extract
    run: aws s3 cp s3://example-raw/today.csv .
  - id: load
    identity:                     # replaces the DAG's identity for this step
      gcp:
        pool_provider: projects/123456789/locations/global/workloadIdentityPools/dagu/providers/plant
        project: example-plant
    run: bq load plant.readings today.csv
  - id: notify
    identity: false               # no identity
    run: ./notify.sh
```

`identity` takes a map from provider to target, the name of an identity connection, or a list of either, with at most one identity per provider. `false` is valid only on a step. Every value is literal: no `${...}`.

| Provider | Required | Optional | Short form | What the step gets |
| --- | --- | --- | --- | --- |
| `aws` | `role_arn` | `region` | `role_arn` | `AWS_ROLE_ARN` and `AWS_WEB_IDENTITY_TOKEN_FILE`, which the AWS CLI and SDKs read |
| `gcp` | `pool_provider`, with the project's number | `service_account`, `project` | `pool_provider` | `GOOGLE_APPLICATION_CREDENTIALS`, and the same for `gcloud` and `bq` |
| `azure` | `tenant_id`, `client_id` | `authority_host` | none | `AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_FEDERATED_TOKEN_FILE` |
| `vault` | `address` (HTTPS), `role`, `audience` | `mount`, `vault_namespace`, `ca_cert` | none | `VAULT_ADDR` and `VAULT_TOKEN`; Dagu logs in and ends the Vault token after the step |
| `oidc` | `audience` | none | `audience` | `DAG_RUN_IDENTITY_TOKEN_FILE`, a file with the token itself |

- Every target also takes `scope` and `audience`.
- The Azure CLI does not read the token file. Log in first: `az login --service-principal -u "$AZURE_CLIENT_ID" -t "$AZURE_TENANT_ID" --federated-token "$(cat "$AZURE_FEDERATED_TOKEN_FILE")"`.
- For `oidc`, read the file for each request, such as `curl -H "Authorization: Bearer $(cat "$DAG_RUN_IDENTITY_TOKEN_FILE")" https://api.example.com`. Dagu replaces the token in it before it expires.

## Which Steps Get It

| Step | Takes `identity` | Inherits the DAG's |
| --- | --- | --- |
| `run`, also in a container that Dagu starts; `container.run` and `docker.run` with an image; `s3.*` | Yes | Yes |
| `harness.run`, `agent.run` | Yes | No |
| Every other step, such as `ssh.run`, `kubernetes.run`, `http.request`, a step with `nodes`, the steps of a `foreach` body, and `dag.run` | No | No |

- A child DAG does not get the parent's identity. Write `identity` in the child, whose own file is then in the token.
- A DAG with an identity does not load when a step of a `foreach` body would inherit it. Move the work to a child DAG with its own `identity`, and call it from the body with `dag.run`. If the steps need no identity, set `identity: false` on the `foreach` step.
- `defaults` does not take `identity`. A base config does, and a DAG's `identity` replaces it whole.
- An `s3.*` step with an `aws` identity takes no `access_key_id`, `secret_access_key`, `session_token`, or `profile`.
- `dagu test` gives no token to a step.

## Secrets

A secret of the provider `aws`, `gcp`, `azure`, or `vault` is read with the DAG's identity of that provider. `options.identity` names another identity connection, or `none` for the credentials of the Dagu process. The identity of a step does not count.

```yaml
identity:
  aws: arn:aws:iam::111122223333:role/dagu-etl
secrets:
  - name: DB_PASSWORD
    provider: aws
    key: etl/db-password
  - name: PROXY_PASSWORD
    provider: aws
    key: shared/proxy-password
    options:
      identity: none
steps:
  - id: load
    run: ./load.sh
```

## Scope

`scope` sets how much the token's `sub` names, and so what a trust policy can tell apart. `dag` is the default, and `namespace` is that of `azure`.

| `scope` | `sub` | Who can use a target that trusts it |
| --- | --- | --- |
| `dag` | `server:<server-id>:namespace:<namespace>:dag:<path>` | One DAG file |
| `namespace` | `server:<server-id>:namespace:<namespace>` | Every DAG of one namespace |
| `server` | `server:<server-id>` | Every DAG of the server |

- `<path>` is the path of the file in the DAG directory without `.yaml`, such as `etl/daily`. Moving or renaming the file changes the `sub`, so set up the trust again and remove the old one, which a new file at the old path could use.
- The claim `dag` holds the last part alone, such as `dag:etl/daily`, and `root_dag` the same of the DAG that started the run.
- A DAG of the library has `library:<path>` in place of `dag:<path>`. A DAG in neither directory, such as a spec sent to the API, has `inline:` and its name.
- A path holds only letters, digits, `-`, `_`, `.`, and `/`. A DAG with another character in its path gets no token.
- Google Cloud takes a `sub` of at most 127 bytes.

## Set Up The Trust

Write `identity` into the DAG first: the commands read the provider, the role, the scope, and the audience from it. The server must run, and be connected to Dagu Cloud with an online license, for which the free plan is enough. Then, signed in to the provider as an admin:

```bash
dagu identity setup etl > setup.sh   # changes nothing itself
sh setup.sh
dagu identity test etl               # sends the token that a run gets
```

- Give the role the permissions that the DAG needs. The script grants none.
- The script is for a Unix shell. On Windows, that is WSL. It needs `jq` to edit what exists: a role in AWS, and an auth mount or a role in Vault. `--format keys` always needs it for Vault.
- `--format terraform` prints a Terraform configuration instead. `references/cli.md` lists the flags and the roles that the commands need.
- After `dagu identity rotate add`, send the new key to Google Cloud and Vault with `dagu identity setup etl --format keys > keys.sh`, which you read and then run with `sh keys.sh`. Only then run `dagu identity rotate activate`. The other providers fetch the keys from Dagu Cloud.
- Do not run a setup script or a rotation for the user without being asked: the script changes their cloud account.

## Errors

| Error | What to do |
| --- | --- |
| `this server cannot sign identity tokens: it is not connected to Dagu Cloud` | Connect the server: **Plan & features** in the web UI, or `dagu license activate <key>`. An offline license does not connect it |
| The provider refuses the token | Run `dagu identity test <dag>`. It prints `iss`, `sub`, `aud`, and what the trust must hold. Run `dagu identity setup <dag>` again |
| The provider refuses a new key | AWS and Azure can take up to one hour to fetch it. Google Cloud and Vault hold the keys: run `dagu identity setup <dag> --format keys > keys.sh`, read the script, then `sh keys.sh` |
| `this server does not have the keys that Dagu Cloud has for it` | Restore the data directory that has the keys, or have an owner of the Dagu Cloud workspace allow the new key on the page that the message names |
| `the clock of this server is wrong` | Set the clock. The server then sends its keys by itself |
| `unknown field "identity"` | This Dagu is too old. Upgrade the server and every worker before a DAG names an identity |
| `the identity of the DAG does not reach "<step>" in foreach.steps` | See [Which Steps Get It](#which-steps-get-it) |
| A run is refused, or stays `queued`, though a worker matches | Upgrade the workers: a run whose DAG has the key `identity` goes only to a worker that knows it |

A Dagu server and its workers are one trust domain: whoever can write DAGs on the server can get a token for any of its DAGs, also when every run goes to workers. To separate teams, use separate Dagu servers.
