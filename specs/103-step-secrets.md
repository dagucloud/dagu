# Spec 103: Step Secrets

By default, the steps of a DAG get all its secrets. The step key `secrets` changes this: it names the secrets
that a step gets. As soon as one step has the key, no step gets a secret that it does not name itself.

## Example

This DAG tests a project and pushes it. A message goes out when something fails:

```yaml
secrets:
  - name: GIT_TOKEN
    provider: env
    key: PROD_GIT_TOKEN
  - name: CHAT_TOKEN
    provider: env
    key: PROD_CHAT_TOKEN
steps:
  - id: test
    run: npm ci && npm test
  - id: push
    depends: test
    secrets: [GIT_TOKEN]
    run: ./push.sh
handler_on:
  failure:
    secrets: [CHAT_TOKEN]
    run: ./notify.sh
```

| Step | Secrets that it gets |
| --- | --- |
| `test` | None |
| `push` | `GIT_TOKEN` |
| The `failure` handler | `CHAT_TOKEN` |

`npm ci` and `npm test` run code from many packages, and this code can read every variable of its step. Here it
finds no token. Without the two lines with the step key `secrets`, all three would get both tokens.

## Scope

This spec defines:

- the step key `secrets`, and which steps can have it
- what the other steps and the fields of the DAG get when one step has the key
- how Dagu keeps secrets away from a step with `agent.run`
- when a worker gets the value of a stored secret
- what the key does not protect against

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Where secrets come from, when Dagu reads them, and how it masks them | [Spec 069](069-secrets-providers.md) |
| Environment variables, and which value wins | [Spec 006](006-value-resolution-env.md) |
| Runtime profiles | [Spec 070](070-runtime-profiles.md) |
| SSH credentials that come from a stored secret | [Spec 042](042-ssh-run.md#credentials) |
| Secrets in a DAG with `type: agent` | [Spec 032](032-agent-dag.md#secrets) |
| The step `agent.run` | [Spec 091](091-agent-node.md) |
| DAGs and MCP servers as tools of a model | [Spec 090](090-agent-tools.md) |
| Sandboxes | [Spec 117](117-sandbox.md) |
| The tokens of a workload identity | [Spec 116](116-workload-identity.md#agents) |

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Handler**: a step under `handler_on`, which runs before the other steps or after an event, such as the
  failure of the run.
- **Agent step**: a step with `action: agent.run`.
- **Body step**: a step in the body of a `foreach` step.
- **Child run**: a run of a DAG that a step of another run starts.
- **Base config**: a file with settings that all DAGs inherit.
- **Stored secret**: a secret that Dagu itself keeps. A DAG names it with `ref`.
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The
  coordinator is the Dagu process that sends runs to the workers.
- **Dagu user**: the operating system user of the Dagu process that runs the step.

## The key

`secrets` on a step is a list of names from the `secrets` of the DAG. A name that the DAG does not declare is a
validation error, and so is a name that is in the list twice.

A secret in the list is an environment variable of the step. The fields of the step can also refer to it, as in
`${GIT_TOKEN}` ([Spec 006](006-value-resolution-env.md#secrets-in-commands-and-fields)).

The template of a custom action can have the key too. It then applies to each step that uses the action. A step
with a list of its own gets only the secrets of its own list.

### Which steps can have the key

Every step and every handler can have the key, with these exceptions. Here the key is a validation error, even with
an empty list:

| Place | Reason |
| --- | --- |
| An agent step | It [never gets a secret](#agents-and-tools). |
| A `foreach` step, and a body step | See [Steps in a `foreach` body](#steps-in-a-foreach-body). |
| `defaults` | It would give the secrets to every step. Set the key on each step that needs it. |

### References to a secret that the step does not get

A field cannot refer to a secret that its step does not get. This is a validation error, which names the field, the
step and the secret. Only a reference to a field of a JSON secret, such as `${TOKEN.key}`, is not an error. It gets no
value.

```text
field 'steps[0].run': step "test" refers to the secret "GIT_TOKEN", which it does not get; add GIT_TOKEN to the secrets of the step
```

A secret with the provider `env` has a second name: the variable that it reads. In the example, a reference to
`PROD_GIT_TOKEN` is an error in the same places as one to `GIT_TOKEN`.

## Step scope

A DAG has **step scope** when at least one of its steps or handlers has the key `secrets`. An empty list,
`secrets: []`, counts too. Step scope changes what every step gets:

| Step | Without step scope | With step scope |
| --- | --- | --- |
| An ordinary step or a handler | All secrets | The secrets of its own list. Without a list, none |
| A `foreach` step and its body steps | All secrets | None |
| An agent step | None | None |

So the first key in a DAG takes all secrets away from the other steps. Add the key to each step that needs a
secret.

- Each DAG has a step scope of its own, also when one file holds several DAGs.
- A step that does not get a secret finds no variable with its name, even when `env` of the DAG sets one. The
  step can still set the name in its own `env`.
- Step scope does not change masking. Dagu masks every secret of the run in the logs of all steps
  ([Spec 069](069-secrets-providers.md#what-dagu-masks)).

### Fields of the whole DAG

Some fields belong to the DAG and not to a step. With step scope, only some of them can refer to a secret. It depends
on who gets the value of the field:

| Fields | Who gets the value | Can refer to a secret |
| --- | --- | --- |
| `env`, `dotenv`, `params`, `shell`, `shell_args`, `working_dir`, `container`, `sandbox`, `ssh.shell` | Every step | No |
| `preconditions`, `queue` | No step | No |
| `ssh` except `shell`, `smtp`, `mail_accounts`, `error_mail`, `info_mail`, `wait_mail`, `registry_auths`, `s3`, `otel` | Only Dagu, for example to sign in to a mail server | Yes, to every secret. No step has to list it. |
| Defaults for steps, such as `defaults`, `harnesses`, `llm`, `redis` and `kubernetes` | The steps that use them | Yes, when each of these steps lists the secret |

A reference that is not allowed is a validation error.

In a DAG with an agent step, the fields with "No" cannot refer to a secret even without step scope, because a value
that reaches every step reaches the agent too. Only `preconditions` can, since they run in no step.

In a DAG with `type: agent`, `llm` and the descriptions of the tasks belong to the agent.
[Spec 032](032-agent-dag.md#secrets) defines the rules for them and for the key of the model.

### Credentials that no step gets

Without step scope, every entry of `secrets` is a variable of every step. A stored secret that only Dagu needs, to
sign in to a container registry, does not need such an entry. Name it in `registry_auths` instead:

```yaml
registry_auths:
  ghcr.io:
    username: my-user
    password: { secret: ci/registry-token }
```

- `password` and `auth` are a string or `{ secret: <ref> }`. [Spec 042](042-ssh-run.md#credentials) defines the rules
  for `<ref>`, and the same form for SSH connections. Anything else is a validation error.
- Dagu reads the value when the run starts, and masks it. No step gets it as a variable.
- For the same registry, `password` of the DAG replaces `password` of the base config, and `auth` replaces `auth`,
  whatever the form of either. Use the same key in both, because Dagu uses only one of the two when a login has both.

### Secrets of a runtime profile

A runtime profile can bring secrets that the DAG does not declare. No step can list such a secret, so with step scope
no step gets it.

To give it to a step, declare it in the DAG. The provider `env` also finds the entries of a profile:

```yaml
secrets:
  - name: DB_PASSWORD
    provider: env
    key: DB_PASSWORD
steps:
  - id: migrate
    secrets: [DB_PASSWORD]
    run: ./migrate.sh
```

## Handlers

A handler gets secrets by the same rules as a step, and its key also gives the DAG step scope. When only a handler
has the key, the steps get no secret.

This is also true for a handler in the base config. Its key gives step scope to every DAG that inherits the handler.

## Steps in a `foreach` body

Without step scope, a body step gets all secrets, like any other step.

With step scope, a body step gets none, and it cannot have the key. The `foreach` step cannot refer to a secret either,
for example in `env`, `items` or `key`, because the body steps can read these values.

When a body step needs a secret in such a DAG, let it start a child DAG that declares the secret:

```yaml
secrets:
  - name: GIT_TOKEN
    provider: env
    key: PROD_GIT_TOKEN
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: ./push.sh
  - id: publish
    foreach:
      items: [linux, macos]
      steps:
        - id: upload
          action: dag.run
          with:
            dag: upload-build
            params: { PLATFORM: "${foreach.item}" }
---
name: upload-build
params: [PLATFORM]
secrets:
  - name: UPLOAD_TOKEN
    provider: env
    key: PROD_UPLOAD_TOKEN
steps:
  - id: upload
    run: ./upload.sh "$PLATFORM"
```

`upload.sh` gets `UPLOAD_TOKEN`. It does not get `GIT_TOKEN`.

## Child runs

What a child run gets from its parent depends on where it runs:

| The child run runs | Secrets that it gets from the parent |
| --- | --- |
| In the process of the parent | Those that the calling step gets |
| On a worker | None |

A child DAG should therefore declare every secret that it needs. Its run reads these secrets itself, and the calling
step does not need the key for them.

When the child DAG has step scope, its steps can list only the secrets that the child DAG declares. So none of them
gets a secret from the parent.

## Containers, SSH and sandboxes

A step can always refer to the secrets of its list. Whether its program also finds them as variables depends on
where the program runs ([Spec 006](006-value-resolution-env.md#which-steps-get-a-variable)):

| The program runs | How it gets a secret of the list |
| --- | --- |
| On the host, or in a sandbox | As a variable |
| In the `container` of the step | As a variable, when `env` of the step or of the container names it |
| In the `container` of the DAG, or over SSH | Only as a part of the command, as in `${env.GIT_TOKEN}`. It is then [an argument of a process](#what-this-does-not-protect-against). |

This step hands its secret to the program in its container:

```yaml
secrets:
  - name: GIT_TOKEN
    provider: env
    key: PROD_GIT_TOKEN
steps:
  - id: push
    secrets: [GIT_TOKEN]
    container:
      image: alpine/git
      env:
        - GIT_TOKEN: ${GIT_TOKEN}
    run: git push origin HEAD
```

## Agents and tools

- **`agent.run`.** An agent step never gets a secret, in any DAG. It does not give the DAG step scope, so without a key
  the other steps still get all secrets. The [next section](#values-at-the-agent-step) says what happens when a value
  reaches the agent step in another way.
- **`harness.run`.** This is an ordinary step. The agent that it starts can read each secret that the step gets.
- **`chat.completion`.** This is an ordinary step too. When the key of its model is a secret, the step has to list
  this secret ([Spec 059](059-chat-completion.md#api-key)). Dagu masks every secret in the messages to the model.
- **A DAG as a tool.** Each call starts a [child run](#child-runs). When an agent step makes the call, the child run
  gets no secret from it, so the DAG of the tool has to declare what it needs. In the result, the agent finds the
  secrets of its own run masked.

## Values at the agent step

A secret can reach an agent step although the step does not get it. For example, an earlier step can put it into its
output variable. So Dagu looks for the value of every secret of the run in what it gives to the agent:

| Where the value is | What happens |
| --- | --- |
| A variable of the step | The agent starts without this variable. The log of the step names the variable. |
| A variable that the agent needs: `HOME`, `TMPDIR`, `PATH`, `DAGU_OUTPUT_FILE`, one that Dagu sets for the agent, or, on [its own sign-in](093-model-connections.md#the-own-sign-in-with-agentrun), the one that names the folder of the sign-in | The step fails. The error names the variable. |
| `prompt`, the text of `prompt_files`, `stdin`, `system`, `args`, the model, the patterns of `shell`, `output_schema`, `session`, `session_config` or the working directory | The step fails. The error names the field. |
| What Dagu adds to the prompt of a [step that runs again](091-agent-node.md#prompt-of-a-step-that-runs-again) | The value is masked. |
| The name, the description or the inputs of a DAG tool | The step fails. The error tells which tool. |
| An argument of the agent program, or a file that Dagu writes for it | The step fails. For a file, the error names it. |

- The step fails before the agent starts. No log and no error shows the value.
- Dagu finds a value in the same forms as masking does. It does not find a value that a program has
  [changed](069-secrets-providers.md#what-stays-visible), for example into Base64.
- There is no minimum length. A short secret such as `1` also removes a variable that has nothing to do with it, or
  fails a step with a `1` in its prompt.

Two more rules keep secrets from the agent:

- The agent gets no variable whose name starts with `DAGU_`, except `DAGU_OUTPUT_FILE`.
- A program of the Dagu user can ask a running run for its status. Every secret of the run is masked in the answer.

**In a child run**, all these rules also cover the secrets of the parent run. A child run on a worker knows only those
that reach it in its parameters, through `pass_env` or in its `parallel` item.

## Resolution

Dagu reads most secrets once, when the run starts ([Spec 069](069-secrets-providers.md#when-dagu-reads-a-secret)). One
case is different: a stored secret, in a run on a worker, in a DAG with step scope. The worker gets the value as late
as possible:

1. **When the run starts**, the worker only asks the coordinator whether each stored secret can be read. If one cannot,
   the run fails before its first step.
2. **When a step that lists the secret starts**, the worker asks for the value, for this step. After the step, Dagu
   gives the value to no later process, unless another step lists the secret.

Two kinds of secrets are an exception: one that a [field that only Dagu reads](#fields-of-the-whole-dag) refers to, and
the key of the model in a DAG with `type: agent`. The worker gets their values when the run starts.

The coordinator gives the value for a step only when all of these are true:

- The run still belongs to this worker, and has not ended.
- The step lists the secret.
- The step has not ended. A step that is about to run again has not ended. An action of a DAG with `type: agent` never
  counts as ended during the run, because the agent can run it again.

Otherwise the step fails with `PermissionDenied`. The error names the step and the secret.

## What this does not protect against

- **Other ways to the same value.** Step scope follows names, not values. A step can read a secret with the provider
  `env` from the environment of the Dagu process. Dagu does not check a dotenv file, or a value that a command
  computes.
- **A step that passes a secret on.** When a step puts a secret into an output, later steps read the real value
  ([Spec 069](069-secrets-providers.md#within-a-run)).
- **What the Dagu user can read.** An agent step runs as the Dagu user. The agent can read the files of this user,
  such as a dotenv file or the data directory of Dagu ([Spec 093](093-model-connections.md#policy)). Where the system
  allows it, the agent can also read the environment of the user's other processes, such as a step that runs at the
  same time with its secrets. A [sandbox](117-sandbox.md#what-is-isolated) limits both.
- **Files that an agent changed.** A later step that runs such a file, for example with `npm test`, runs the code of
  the agent. This code can read the secrets of that step. Run such checks inside the agent step, or in a separate run.
- **Arguments of a process.** The operating system can let other local users read them. Give a secret to a program as a
  variable, not as an argument.
