# Workload Identity

A step or a secret gets a token that lasts 15 minutes and trades it for the credentials of a cloud, so no cloud key is stored in Dagu. The server signs the token, and the provider must trust the server first.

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
| Every other step, such as `ssh.run`, `kubernetes.run`, `http.request`, a step with `nodes`, `foreach` and the steps of its body, and `dag.run` | No | No |

- A child DAG does not get the parent's identity. Write `identity` in the child, whose own file is then in the token.
- A step of a `foreach` body runs with the credentials of the Dagu process, if there are any, and no error says so. Move the work to a child DAG with `identity`, and call it with `parallel`.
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
| `namespace` | `server:<server-id>:namespace:<namespace>` | Every DAG of one namespace, or of one workspace while namespaces are off |
| `server` | `server:<server-id>` | Every DAG of the server |

- A DAG of the library has `library:<path>` in place of `dag:<path>`. A DAG in neither directory, such as a spec sent to the API, has `inline:` and its name.
- `<path>` is the path of the file in the DAG directory without `.yaml`, such as `etl/daily`. Moving or renaming the file changes the `sub`, so set up the trust again.
- A path holds only letters, digits, `-`, `_`, `.`, and `/`. A DAG with another character in its path gets no token.
- Google Cloud takes a `sub` of at most 127 bytes.

## Set Up The Trust

Only an admin of the provider can do this. The server must be connected to Dagu Cloud with an online license, for which the free plan is enough. On the server's host, as the user of the Dagu server:

```bash
dagu identity setup aws --role-arn arn:aws:iam::111122223333:role/dagu-etl --dag etl.yaml --format cli > setup.sh
```

Review the script and run it, then give the role the permissions that the DAG needs. `references/cli.md` lists the commands. Do not run a setup document for the user without being asked: it changes their cloud account.

## Errors

| Error | What to do |
| --- | --- |
| `this server cannot sign identity tokens: it is not connected to Dagu Cloud` | Connect the server: **Plan & features** in the web UI, or `dagu license activate <key>`. An offline license does not connect it |
| The provider refuses the token | Compare `iss`, `sub`, and `aud` in the last lines of the step's log with the trust. Run `dagu identity setup` again for the DAG |
| The provider refuses a new key | The provider may have cached the keys. Try again after some minutes, up to one hour |
| `this server does not have the keys that Dagu Cloud has for it` | Restore the data directory that has the keys, or have an owner of the Dagu Cloud workspace allow the new key on the page that the message names |
| `the clock of this server is wrong` | Set the clock. The server then sends its keys by itself |
| `unknown field "identity"` | This Dagu is too old. Upgrade the server and every worker before a DAG names an identity |
| `identity token denied: this worker sent no credential that the coordinator accepts` | Give the worker a credential, then start the run again. Best: run `dagu worker invite` on the coordinator's host, and set `worker.invite` on the worker. With own certificates, set `peer.client_ca_file` on the coordinator, and `peer.cert_file` and `peer.key_file` on the worker. Or set `peer.token` on the worker to the coordinator's peer token |
| `the DAG uses an identity, so the matching workers must support it: upgrade older ones` | Upgrade the workers: a run with `identity` goes only to a worker that knows the key. A run from a queue does not fail. It stays `queued` until such a worker is up |

A Dagu server and its workers are one trust domain. Whoever can write a DAG on the server — through the UI, the API, git sync, an inline spec, or shell access to the server or a worker — can get a token for any of the server's DAGs. Moving every run to workers does not change this: a worker's labels are not bound to its certificate, and a step can read the worker's credential. To separate teams, use separate Dagu servers.

Identities with workers need `coordinator.require_token: true`, or own certificates with `peer.client_ca_file`. Otherwise anyone who reaches the coordinator's port can dispatch a DAG, and a worker with a credential runs it and gets tokens for it. Set `coordinator.require_token` once every worker has joined with an invite or sends the peer token: any other worker, also one with an own certificate, can then make no call.
