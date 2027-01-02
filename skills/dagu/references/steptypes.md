# Actions

## run: Shell Commands And Scripts

Use top-level `run:` for local shell commands and scripts.

```yaml
steps:
  - id: hello
    run: echo "hello"

  - id: multi_line
    run: |
      echo "step 1"
      echo "step 2"

  - id: ordered
    run:
      - echo "first"
      - echo "second"

  - id: custom_shell
    run: |
      set -euo pipefail
      echo "running in bash"
    with:
      shell: /bin/bash
```

Fields:

- `run` - command string or multi-line shell script
- `stdin` - optional file path piped to the command's standard input, for example `stdin: ${fetch.stdout}`
- `with.shell` - shell interpreter, for example `/bin/bash`
- `with.shell_args` - shell interpreter arguments
- `with.shell_packages` - optional packages to install before execution

Notes:

- Single-line `run:` values are command-form entries.
- Array-form `run:` entries run one by one and stop on the first failing entry.
- Multi-line `run:` values are scripts.
- Dagu sends pipes, redirects, `&&`, and `;` to the selected shell. It does not split that shell syntax into separate Dagu commands.
- DAG-level `shell` and `shell_args` provide defaults for inherited `run` steps. Use `with.shell` and `with.shell_args` when one step needs a different shell invocation.
- Dagu resolves `${...}` references before the shell runs. For large or arbitrary text, prefer `printenv VAR_NAME`, reading `${step_id.stdout}` as a file, or `action: template.render`.
- `stdin` resolves `${...}` references before the command runs; `${step_id.stdout}` gives the path to that step's captured stdout file. A leading `~` expands, relative paths resolve against the step working directory, and the host process environment is not a fallback for `$NAME`.
- A `stdin` path that resolves to nothing, or that still carries a reference, fails the step rather than silently leaving standard input empty.
- `stdin` needs an action that can consume standard input. A DAG-level `container:` makes every inherited step a container step, and `ssh` feeds the remote shell its script over standard input, so neither accepts `stdin`.
- Use scoped Dagu references for named values: `${consts.NAME}`, `${params.NAME}`, and `${env.NAME}`. Use shell `$NAME` only when the target shell should read the variable at execution time.
- When large command output should become an artifact, write it to stdout/stderr and attach the stream directly instead of redirecting inside shell:

```yaml
steps:
  - id: report
    run: ./generate-report --format markdown
    stdout:
      artifact: reports/report.md
```

- Use string-form `output: VAR_NAME` only for small stdout values. Large reports, JSON dumps, Markdown summaries, and logs belong in `stdout.artifact` / `stderr.artifact`.

Connections are on by default; `experimental_connections: false` in the Dagu configuration turns them off. While they are off, a run that declares a connection fails before its first step. A script or CLI that takes a bearer token can get a connection's access token (an OAuth sign-in such as a Google Workspace account, or an `oauth2` connection to any OAuth 2.0 server, including one with the `client_credentials` grant) from the `connection` secret provider:

```yaml
secrets:
  - name: GOOGLE_TOKEN
    provider: connection
    key: work-google
steps:
  - id: profile
    run: |
      curl -H "Authorization: Bearer $GOOGLE_TOKEN" https://gmail.googleapis.com/gmail/v1/users/me/profile
```

- It works only when an admin has set `allow_token_export` on the connection; otherwise the run fails before its first step, naming the connection. Prefer a connection-aware step such as `mcp.call`, which needs no export.
- `key` is a literal connection name in the DAG's namespace, and the run checks it before its first step. `options.service`, the only option, must name one of the connection's services; an `oauth2` connection has none, so leave it out.
- The token is fetched once, at run start, and stays valid for at least 50 minutes, or half the provider's token lifetime when that is shorter. A longer step should use a connection-aware step.
- The value is masked in logs and run status like any secret, but the script can still send or print it, so pass it only to the provider's own hosts.

## docker.run / container.run

Run commands in Docker containers.

```yaml
steps:
  - id: build
    action: docker.run
    with:
      image: golang:1.23
      pull: always
      auto_remove: true
      working_dir: /app
      volumes:
        - /local/src:/app
      command: go build ./...
```

`with` fields: `image`, `container_name`, `pull`, `auto_remove`, `working_dir`, `volumes`, `network`, `platform`, `command`.

Outputs work in a container. `$DAGU_OUTPUT_FILE` names a file in the container that any user can write. Dagu copies it to the host after the command succeeds, through the Docker API, so the image needs no shell or tools for this. The same holds for a step-level `container:` and for steps in the DAG-level container. In an existing container with a read-only root filesystem, Dagu cannot create the file: a step that declares `outputs` fails there.

Dagu can drive Docker or Podman through a Docker-compatible API. Runtime selection is service-level, not a DAG YAML field. Set `DAGU_CONTAINER_RUNTIME=podman` for Podman. Set `DAGU_PODMAN_HOST` only when the Podman socket is not the default.

## git.worktree.add / git.worktree.remove

Create isolated working directories for branches in an existing local Git repository. The actions discover the repository from the step `working_dir`; they do not clone, fetch, or push.

This example creates a generated branch, runs tests inside its worktree, and then removes the worktree explicitly:

```yaml
working_dir: ./repo

steps:
  - id: worktree
    action: git.worktree.add

  - id: test
    depends: worktree
    working_dir: "${steps.worktree.outputs.path}"
    run: go test ./...

  - id: remove_worktree
    depends: test
    action: git.worktree.remove
    with:
      path: "${steps.worktree.outputs.path}"
```

When `branch` is omitted, Dagu generates a stable branch name for that step and DAG run. The default path is `<repository-root>.worktrees/<branch>`.

To create an explicit branch from a local commit, branch, `origin` remote-tracking branch, or tag:

```yaml
working_dir: ./repo

steps:
  - id: worktree
    action: git.worktree.add
    with:
      branch: feature/api
      create_branch: true
      base: main
      path: ../worktrees/feature-api
```

`git.worktree.add` fields:

- `branch` - local branch to check out. Omit it to let Dagu generate one.
- `path` - worktree directory. Relative paths resolve from the repository root.
- `create_branch` - allow creation of an explicitly named branch. Defaults to `false`.
- `base` - local commit, branch, remote-tracking branch, or tag used when creating the branch. Defaults to repository `HEAD`.

The add action is idempotent. It reuses a matching registered worktree without resetting its branch or discarding local changes. Worktrees remain registered until an explicit remove action or an external Git command removes them.

Use `git.worktree.remove` for explicit removal:

```yaml
working_dir: ./repo

steps:
  - id: worktree
    action: git.worktree.add

  - id: remove_worktree
    depends: worktree
    action: git.worktree.remove
    with:
      path: "${steps.worktree.outputs.path}"
      branch: "${steps.worktree.outputs.branch}"
      delete_branch: true
```

`git.worktree.remove` fields:

- `branch` and `path` - provide either selector or both. When both resolve to a worktree, they must identify the same registration.
- `force` - remove a dirty worktree. Defaults to `false`.
- `delete_branch` - delete the local branch after removing the worktree. Requires `branch`.
- `force_delete_branch` - allow deletion of an unmerged branch. Requires `delete_branch: true`.

`force` and `force_delete_branch` protect different data: `force` permits removal of local worktree changes, while `force_delete_branch` permits deletion of unmerged commits.

Both actions publish fixed outputs. Do not add `output`, `outputs`, or `stdout.outputs` to these steps. Read results through `${steps.<id>.outputs.<field>}`.

- Add outputs: `path`, `branch`, `commit`, `worktree_created`, `branch_created`.
- Remove outputs: `path`, `branch`, `worktree_removed`, `branch_deleted`.

Dagu refuses to remove the primary working tree. Worktree mutations against the same repository are serialized, but Git changes made outside Dagu are not covered by that lock.

## dag.run

Execute another DAG as a child DAG.

```yaml
steps:
  - id: child
    action: dag.run
    with:
      dag: child-workflow
      params:
        input: /data/file.csv
```

A later step reads the values that the child returns as `${child.outputs.<name>}`: the results of its root `outputs:`, and what its steps publish with `stdout.outputs` or `outputs.write`. Declared step `outputs:` stay inside the child unless its root `outputs:` maps them.

Pass the values a child needs in `with.params`. With `default_execution_mode: local`, the default, a child without a `worker_selector` runs in the parent's process and also sees the parent run's env, secrets included. A child on a worker gets only its params and what the step's `pass_env` passes.

## Approval Gates

An `approval:` gate pauses a step after its execution until an operator approves, rejects, or pushes it back. It can be decided while other steps of the run still run, and the run goes on with what the decision allows. A waiting run resumes as soon as a step can start, while other steps keep waiting. A resume never runs failed, aborted, or rejected steps of other branches again: the run ends `failed` if a branch failed, and only a retry runs that branch again. Steps with build inputs do not by themselves trigger a resume while other manual steps wait. A push-back during a run is refused while a step that it would run again is still running, or for a build step. An agent DAG takes decisions only once it waits, and a queued run refuses them until it runs or waits. Rejecting ends a waiting run at once; in a running run, the other branches finish first. No `retry_policy` or `repeat_policy` runs a rejected child run again; only a person can retry it.

A waiting run resumes directly after a root approval, a push-back, an agent interaction response, or an agent-session restart, unless the run belongs to an enabled global queue. Global queues require a running scheduler. For queued local managed OpenCode sessions, use `dagu start-all` so the server and scheduler share the session host. Standalone API servers resume unqueued local runs using their own session host; distributed runs retain their owning worker. The API's `resumed: true` indicates an accepted resume, not that execution has started.

Approvals remain saved if resume admission fails. The approval endpoint returns HTTP 503 with `approvalStored: true` and `resumePending: true` in the error details. Use **Retry resume** in the run view or `POST /api/v1/dag-runs/{name}/{dagRunId}/resume` to retry without approving again. This recovery endpoint accepts no approval inputs and is limited to root runs with saved approvals and ready work. Repeated requests while queued or running do not create another execution.

A chat step's gate opens when its chat ends; see Chat Steps, ask_user, And Conversations.

Child approvals and agent interaction responses resume by the same rule. While the root runs another step, a child run that waits takes a decision, a chat message, the end of a chat, an agent interaction response, and an agent-session restart at once, unless a call above it repeats or has `nodes`, or an agent or a handler called it. An agent interaction response is also refused when the agent session is on another host than the innermost running run above the child, as on a worker below a root on the server's host. It goes on when that lets a step start, and keeps waiting otherwise.

## human.task

Pause a root DAG run until an operator completes a processless step. A human task does not execute a command and is distinct from an approval gate: completion always succeeds the step, and there is no reject operation. With `with.push_back`, the operator can instead send the work back to an upstream step with feedback.

```yaml
params:
  RELEASE: v1.2.3

steps:
  - id: review
    action: human.task
    with:
      prompt: Select a deployment window for ${params.RELEASE}
      form:
        type: object
        title: Deployment review
        properties:
          window:
            type: string
            enum: [morning, evening]
          ticket:
            type: string
            pattern: '^CHG-[0-9]+$'
          notify:
            type: boolean
            default: true
        required: [window, ticket]

  - id: deploy
    depends: [review]
    run: ./deploy --window '${steps.review.outputs.window}' --ticket '${steps.review.outputs.ticket}'
```

`with.prompt` is required and supports normal Dagu value references. `with.form` is optional; omit it for an acknowledgement-only task that accepts no input. `with.artifacts` is optional and lists artifact-relative paths to show the operator as review context:

```yaml
steps:
  - id: test
    run: ./run-tests.sh
    stdout:
      artifact: reports/test-report.html

  - id: review
    depends: [test]
    action: human.task
    with:
      prompt: The test report is attached. Approve the release?
      artifacts:
        - reports/test-report.html
```

Artifact paths reject absolute paths, `~`, and `..` segments. They are value-resolved when the task opens, like the prompt, and the resolved path is re-checked under the same rules, so a parameter cannot inject `..`. Referencing an artifact does not enable artifact storage; a step must still write it. A missing artifact never blocks completion.

The form is a flat object JSON Schema:

- `type` must be `object`.
- Property names must start with a letter and contain only letters, digits, or `_`.
- Property types are `string`, `integer`, `number`, and `boolean`.
- Supported property constraints include `default`, `enum`, `oneOf` choices, `minimum`, `maximum`, `minLength`, `maxLength`, and `pattern`.
- `additionalProperties` defaults to `false`. Set it explicitly to `true` only when undeclared completion fields are intended.

Dagu derives outputs from form properties; do not add an `outputs:` field to the human task. Every declared property is a step output, published when submitted or defaulted, and available as `${steps.<step_id>.outputs.<name>}`.

Human tasks require an explicit `id` and cannot be used in sub-DAGs, lifecycle handlers, or `foreach.steps`. A root DAG containing human tasks can run locally or on a distributed worker selected by its DAG-level `worker_selector`. Executor, retry, repeat, timeout, container, step-level worker selector, output capture, and approval fields are not supported on the same step.

Complete a waiting task from a local CLI context:

```sh
dagu human-task complete --run-id=<run-id> --step=review --input window=morning --input ticket=CHG-123 <dag-name>
```

Use `--inputs-json` instead of repeated `--input` flags when input types must be preserved exactly.

A task can be completed or pushed back while other steps of the run still run, with the limits of an approval gate for an agent DAG and a queued run. Completing a human task in a waiting run resumes it when a step can start or no other step is waiting. A distributed run is re-queued, so its scheduler must be running.

Add `with.push_back` when the reviewer may request changes instead of completing:

```yaml
steps:
  - id: implement
    action: harness.run
    with:
      provider: codex
      prompt: Implement the requested change

  - id: review
    depends: [implement]
    action: human.task
    with:
      prompt: Review the implementation
      push_back:
        rewind_to: implement
        form:
          type: object
          required: [feedback]
          properties:
            feedback:
              type: string
```

- `rewind_to` is required and must name a step the task depends on directly or transitively, by `id` or `name`. It cannot be the task itself.
- `form` is optional and follows the `with.form` rules, but `additionalProperties` must stay `false`. Feedback properties never become step outputs.
- A push-back resets `rewind_to` and every step that depends on it directly or transitively, including the task and, in `type: build` DAGs, steps that consume its output paths. A running run goes on at once. A waiting run is queued again when a step can start or no other step is waiting, and otherwise keeps waiting. Failed steps of other branches do not matter.
- A rewound step that calls a child DAG starts a new child run, so every step of the child runs again. The earlier child run stays listed, but takes no decision, message, or retry anymore, and is aborted if it waits. A run that `dag.enqueue` started is independent: it continues, and a new one is enqueued. A plain retry continues the child run instead.
- Rewound steps receive `DAG_PUSHBACK`, `DAG_PUSHBACK_ITERATION`, `${context.pushback.iteration}`, and one environment variable per feedback property, even approval steps whose `approval.input` does not list it. `harness.run`, `agent.run`, and `chat.completion` steps that ran before also get the feedback in their prompt.
- Feedback is limited to 16 KiB as JSON because it is passed as environment variables. `DAG_PUSHBACK` keeps the most recent history entries that fit in 30 KiB.
- The task then opens again with its prompt re-resolved. It can be completed or pushed back again.
- `push_back` is invalid in `type: agent` DAGs.

Push back from a local CLI context, passing the iteration that was reviewed:

```sh
dagu human-task push-back --run-id=<run-id> --step=review --input feedback="Add tests" --expected-iteration 0 <dag-name>
```

## Declared Value Outputs

Declare value-form `outputs:` when a step should publish named values for later steps as `${steps.<step_id>.outputs.<name>}`. Build file outputs use `path` instead; see `references/build.md`.

```yaml
steps:
  - id: build
    run: |
      printf 'image_tag=v1.2.3\n' >> "$DAGU_OUTPUT_FILE"
      {
        printf 'metadata<<JSON\n'
        printf '{"commit":"abc123"}\n'
        printf 'JSON\n'
      } >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image_tag
      - name: metadata
        type: json

  - id: deploy
    depends: [build]
    run: ./deploy.sh '${steps.build.outputs.image_tag}'
```

Rules:

- The step must have an `id`.
- `outputs:` must be a non-empty sequence.
- Each output requires `name`.
- `type` can be `string` or `json`. The default is `string`.
- The step writes output records, or one JSON object, to `$DAGU_OUTPUT_FILE`.
- In `kubernetes.run`, `$DAGU_OUTPUT_FILE` names a file in the Pod, and it must stay under 4,096 bytes, or under 12,288 bytes divided by the number of containers in a Pod with more than three.
- Output records use `name=value` or heredoc form: `name<<DELIMITER`, value lines, matching `DELIMITER`.
- A file that starts with `{` holds one JSON object, and each key is an output.
- The output file must be valid UTF-8.
- With `outputs:`, every declared output must be written exactly once, and an undeclared one fails the step.
- A duplicate output, or invalid JSON, fails the step.
- Dagu captures outputs only after the command succeeds.
- `outputs:` is optional. A step without it publishes every name that it writes, and a value from a JSON object keeps its JSON type.

## outputs.write

Publish DAG or remote action outputs assembled from literals, parameters, or prior step values.

```yaml
steps:
  - id: send
    run: ./scripts/notify.sh "${params.text}"
    output:
      response:
        from: stdout
        decode: json

  - id: publish
    depends: [send]
    action: outputs.write
    with:
      values:
        messageId: ${send.output.response.id}
        status: sent
```

Published values are available as `${publish.outputs.messageId}` in the same DAG. When the step runs inside a remote action DAG, the parent action caller reads the final action outputs as `${action_step.outputs.messageId}`.

Notes:

- `values` must be a non-empty object.
- Keep values small and JSON-compatible; use artifacts for files, reports, logs, screenshots, or large JSON payloads.
- If the remote action manifest declares an `outputs` schema, Dagu validates the final collected action output object after the action DAG returns. `outputs.write` itself does not validate the manifest.

## state.get / state.set / state.delete / state.list / state.diff

Read and write persistent JSON state that survives across DAG runs. Use state actions for cursors, checkpoints, and comparing the current result with the previous run. Use artifacts or external storage for large files.

```yaml
steps:
  - id: load_cursor
    action: state.get
    with:
      key: cursors/feed
      default: null

  - id: save_cursor
    action: state.set
    with:
      key: cursors/feed
      value: ${fetch.output.nextCursor}

  - id: detect_change
    action: state.diff
    with:
      key: snapshots/feed
      value: ${fetch.output.items}
      update: true
```

Scope fields:

- `scope` - state scope: `dag` (default), `root_dag`, `global`, or `custom`
- `store` - name of the store that holds the key. For `custom` scope, this is required. `namespace` is its deprecated name; set one, not both.

Default stores:

- `dag` - current DAG name
- `root_dag` - root DAG name for nested DAG runs
- `global` - `_`
- `custom` - no default; set `store`

Operation fields:

- `state.get`: `key`, optional `default`, `required`
- `state.set`: `key`, `value`, optional `expected_version`, `create_only`
- `state.delete`: `key`
- `state.list`: optional `prefix`, `limit`, `include_values`
- `state.diff`: `key`, `value`, optional `expected_version`, `update`

All state actions write JSON to stdout. Common output fields include `operation`, `scope`, `store`, and key or prefix information. `namespace` repeats `store` for steps that read the deprecated name.

- `state.get` returns `found`, and when found, `value`, `version`, and `hash`. If not found and `default` is set, `value` contains the default.
- `state.set` returns `version`, `hash`, and `created`.
- `state.delete` returns `deleted`.
- `state.list` returns `entries`; entry values are omitted unless `include_values` is true.
- `state.diff` returns `changed`, `foundPrevious`, `current`, optional `previous`, and `version` / `hash` when the stored value was written or already exists.

Values must be JSON-serializable. Dagu normalizes state values before storing them and enforces the state payload size limit after normalization.

## parallel

`parallel:` currently works only with `action: dag.run` or `action: dag.enqueue`.

```yaml
steps:
  - id: fan_out
    action: dag.run
    with:
      dag: process-item
    parallel:
      items:
        - item1
        - item2
        - item3
      max_concurrent: 5

  - id: fan_out_dynamic
    action: dag.run
    with:
      dag: process-item
    parallel: ${params.ITEMS}
```

Each child invocation receives the current item as `ITEM`.

A string item source is parsed as a JSON array when it is one, and otherwise split on a detected separator: line breaks when the string has several lines, else the most frequent of `,` `;` `|` and tab, else whitespace. Detection cannot tell one item containing `|` or `,` from several items on one line, so set `separator` (`newline`, `comma`, `semicolon`, `pipe`, `tab`, or `space`) when items may contain delimiter characters. An explicit separator splits on that separator alone and skips JSON detection; it requires a string `items` value.

```yaml
  - id: restore
    action: dag.run
    with:
      dag: restore-pvc
      params:
        PVC_DETAILS: ${ITEM}
    parallel:
      items: ${get_pvcs.outputs.ALL_PVCS}
      separator: newline
```

`max_concurrent` defaults to 10. Set `defaults.max_concurrent` in a DAG or base config to change it for every `parallel` and `foreach` step that omits `max_concurrent`:

```yaml
defaults:
  max_concurrent: 50
```

A completed `parallel` step publishes a JSON array of each successful child run's outputs on its step outputs channel, so a later step in the same DAG can read `${fan_out.outputs}` or `${fan_out.outputs[0].NAME}`. Entries follow `parallel.items` order with failed children removed, so index `N` is the Nth successful child rather than the Nth item, and a successful child that published nothing contributes an empty object. An entry merges the child's output variables with the values published through root `outputs:`, `stdout.outputs` or `outputs.write`. Declared step `outputs:` are not included. The array does not merge into the run's collected outputs or into a parent run's `${step.outputs}`.

## nodes: Run On Inventory Nodes

`nodes:` runs a step once per node a selector matches: the inventory (SSH) nodes of the run's namespace and all worker nodes, the workers that set `worker.id`, which every namespace shares. A library DAG runs in the namespace that starts or calls it, so it matches that namespace's inventory nodes and all worker nodes too. The selector is the label filter that `dagu history --labels` takes: terms separated by commas, all of which must match, such as `web,env=prod,!canary`. Quote a selector that starts with `!`.

`nodes: {names: [web01, web03]}` runs the step on those nodes instead. Names are literal, compared without case, each given once, and not combined with `labels`. A name of no node fails the step before any node starts (`unknown node "web99"`). `nodes: [web, prod]` lists label terms, never names.

```yaml
steps:
  - id: deploy
    action: dag.run
    with:
      dag: deploy-one
    nodes:
      labels: web,env=${params.env}
      max_concurrent: 1     # nodes at once, 1 to 1000; default 1
      keep_going: false     # start the other nodes after one fails; default false
---
name: deploy-one
node: required              # runs only bound to one node
steps:
  - id: drain
    action: http.request      # runs where the run runs
    with:
      method: POST
      url: https://lb.internal/pools/web/${node.name}/drain
  - id: restart
    run: sudo systemctl restart app   # runs on the node over SSH
```

- `nodes` works on `dag.run` and on command steps (`run`, `command`, `script` without an action, `ssh.run`, `sftp.*`), and not with `parallel`, `foreach`, `worker_selector`, `container`, or `repeat_policy`.
- Each enabled matched node gets its own child run bound to it, in name order. A worker whose ID names an inventory node is not a node. A `dag.run` child must declare `node: required`. A command step runs alone in each child, reading the run's params, env, and earlier steps' outputs, with `timeout_sec` and `retry_policy` per node.
- A reference in the selector must resolve to one label key or value, so `env=${params.env}` cannot be widened by a value such as `prod,!canary`.
- The step fails before any node starts when the selector matches no nodes (`selector matched no nodes`) or only disabled ones. Disabled nodes do not run. A worker node has no `disabled`.
- A child bound to a worker node runs on that worker, dispatched by its ID, and every step of it runs there. A matched worker that is offline fails its node at once, and a worker lost during the run fails its node. In such a run `${node.host}` is the host the worker reports, `${node.port}`, `${node.user}`, and `${node.description}` are empty, and an `ssh.run` or `sftp.*` step without `with.host` or `with.ip` fails the run before any step, since the node has no SSH connection.
- With `keep_going: false`, no node starts after one fails. The step writes `parallel`'s aggregate with `node` on each entry, including `not_started`, `disabled`, and `removed` ones.
- `dagu retry`, or **Retry failed nodes** in the UI, runs a step with `nodes` again only on the nodes that did not succeed, also after the run's process was killed. It keeps the nodes the step last recorded, which are the first attempt's unless a retry had to match the selector again; a node added to the inventory since is not added. Nodes whose child run succeeded or partially succeeded keep their results and do not rerun, even if they left the inventory. Any other node that left it is `removed`, does not run, and does not fail the step. A node disabled now does not run and keeps its child run for a later retry. The remaining nodes rerun their child run or start, with the connection settings the inventory holds now. The step fails before any node starts when every node it keeps is removed or disabled and none kept a result. A step whose previous attempt left no readable node records, or that the run reused from another run, matches its selector again, and later retries keep the nodes it then records.
- A bound child reaches its SSH node as DAG-level `ssh` reaches a host: steps with no action, `ssh.run`, and `sftp.*` run on the node, through its bastion, and other actions run where the run runs: the Dagu host, or the worker that runs it. `with` fields override the node's; `with.host` connects elsewhere; `with.strict_host_key`, `with.known_host_file`, and `with.bastion` are errors. The node's secret refs resolve once per run and are masked. With `strict_host_key` on, the default, only the node's `host_key` or a trusted key is accepted; a node with `strict_host_key: false` accepts any key. A key is trusted from the server: `POST /api/v1/node-connection-tests` reports the fingerprint of an unknown key without sending a credential, and `POST /api/v1/node-host-keys` with that node and fingerprint trusts it.
- A node whose `host` is `vsock/<CID>` is reached over AF_VSOCK, as an `ssh.run` host written that way is (`ssh.run / sftp.upload / sftp.download`); `${node.host}` is `vsock/<CID>`.
- In a bound run, `${node.name}`, `${node.host}`, `${node.port}`, `${node.user}`, `${node.description}`, `${node.labels}` (sorted, comma-separated), `${node.labels.<key>}`, and `${node.labels."gpu.type"}` read the node. A label the node lacks, or a `${node.<path>}` not listed here, fails its run before any step. Quote them in shell commands: `"${node.labels.role}"`.
- To see which nodes failed, `GET /api/v1/dag-runs/{name}/{id}/node-runs` lists one row per node with its run for each step with `nodes`, failed first (`failedOnly=true` keeps those, `step` keeps the runs of one step, `node` keeps one node, and `q` keeps the nodes whose name has that text). Each run names its child (`dagName`, `dagRunId`) and, once finished, how many of its steps succeeded (`steps.done` of `steps.total`) and the step that failed last (`failedStep`). Run details carry each such step's counts as `nodeRuns`, and a bound child's node as `boundNode`.
- `dagu start --node web03` (API and MCP `targetNodes`, **Limit this run to selected nodes** in the run dialog) narrows a run: its steps with `nodes` run only on listed nodes, a step none of whose nodes is listed is skipped without blocking later steps, and the run fails with `no listed node was selected` if every such step is left without a node. A `node: required` DAG started with one `--node` runs bound to it; on a worker node it runs on that worker, from every start path, fails at once while that worker is offline, and its retries fail once the name no longer names that worker. Names must be nodes, inventory or worker; retries, restarts, and queued runs keep the list.
- On a worker, steps with `nodes` and bound children work the same. The worker reads nodes, their secret refs, and trusted host keys from the coordinator, checks host keys itself, and never trusts a new key. Children bound to SSH nodes run on the worker that runs their parent; children bound to worker nodes run on those workers. When a child DAG file whose `dag` holds a reference, such as `deploy-${params.app}`, runs on the worker that runs its parent, it cannot read nodes or registry secrets (`secrets:` entries that use `ref`, SSH `{secret: ...}` credentials), and it fails if it names a workspace other than that of a DAG on the run's path that runs a reference-named child; use a literal `dag` name, or run the parent on the Dagu host. `provider` secrets resolve on the worker, except `provider: connection`, which such a child cannot use either; a child dispatched to a worker, such as one with `worker_selector` or bound to a worker node, is not affected. A narrowed run can select workers and keeps its list there; a `dag.run` child of a narrowed run cannot select workers.
- Coming from Rundeck or Ansible: `coming-from-rundeck.md` and `coming-from-ansible.md` map node filters, dispatch settings, plays, and `--limit` to `nodes`.

## ssh.run / sftp.upload / sftp.download

Remote command execution and file transfer over SSH.

```yaml
steps:
  - id: remote
    action: ssh.run
    with:
      user: deploy
      host: server.example.com
      key: ~/.ssh/id_rsa
      timeout: 60s
      command: systemctl restart app

  - id: upload
    action: sftp.upload
    with:
      user: deploy
      host: server.example.com
      key: ~/.ssh/id_rsa
      source: /local/file.tar.gz
      destination: /remote/file.tar.gz
```

Shared SSH fields: `user`, `host`, `port`, `key`, `password`, `passphrase`, `timeout`, `strict_host_key`, `known_host_file`, `bastion`. `ssh.run` also accepts `shell` and `shell_args`.

A step that declares `outputs` and runs `ssh.run`, or runs without an action under DAG-level `ssh`, publishes them as a local step does: the command writes records to `$DAGU_OUTPUT_FILE`, which the shell on the server exports and creates as `/tmp/dagu-output-<random>` with mode `0600`. After the command succeeds, Dagu copies the file back in a second session on the same connection (at most `max_output_size`, without what the shell's startup files print) and removes it from the server; a failed command's file is removed too, and a step stopped or timed out while its command runs leaves it. The step fails when the file cannot be created or read. A step without `outputs` runs in one session. Outputs do not work with a forced command (`command=` in `authorized_keys`, or `ForceCommand`), which the server runs in each session.

`host` is a DNS name, an IP address, or `vsock/<CID>`, the form `systemd-ssh-proxy` takes: an AF_VSOCK context ID in decimal, dialed at `port` (default `22`) with no TCP network, such as a QEMU guest. A vsock host is reached from Linux only and not through a `bastion`, which is an error before any connection; a `bastion` may itself be a vsock host. Its `known_hosts` entry is `vsock/<CID>`, or `[vsock/<CID>]:<port>` for another port.

`key` is a path, `{file: <path>}`, or `{secret: <ref>}`. `password` and `passphrase` are a string or `{secret: <ref>}`. `bastion` takes the same three fields. A `secret` names a Dagu-managed registry secret, is literal (no `${...}`), resolves once at run start, and is masked but never exported to step environments. A passphrase unlocks an encrypted key, including a default key file. Each hop uses its `key` alone, else its `password`, else the default key files `~/.ssh/id_rsa`, `id_ecdsa`, `id_ed25519`, and `id_dsa` (no other names), then the keys in ssh-agent (`SSH_AUTH_SOCK`). A `key` that is a public key (`.pub`) signs through ssh-agent, which picks one key from an agent that holds many. An encrypted key without a passphrase also signs through ssh-agent when it is in OpenSSH format, which holds its public key; for an encrypted legacy PEM key, give its `.pub` file instead.

```yaml
ssh:
  user: deploy
  host: server.example.com
  key: {secret: ssh/deploy-key}
  passphrase: {secret: ssh/deploy-passphrase}
```

## http.request

HTTP requests.

```yaml
steps:
  - id: api_call
    action: http.request
    with:
      method: POST
      url: https://api.example.com/data
      headers:
        Authorization: "Bearer ${env.TOKEN}"
        Content-Type: application/json
      body: '{"key": "value"}'
      json: true
      timeout: 30
```

Upload files as multipart form data by mapping server field names to local paths. Relative paths resolve from the step working directory:

```yaml
steps:
  - id: upload
    action: http.request
    with:
      method: POST
      url: https://api.example.com/uploads
      form:
        description: nightly-report
      files:
        document: ./report.pdf
```

Do not set the multipart `Content-Type` header manually. `body` cannot be combined with `form` or `files`.

Call an API with a connection's token by naming the connection, a literal name, in place of an `Authorization` header. Connections are on by default; `experimental_connections: false` in the Dagu configuration turns them off. While they are off, a run that declares a connection fails before its first step.

```yaml
steps:
  - id: messages
    action: http.request
    with:
      connection: ops-mail
      method: GET
      url: https://gmail.googleapis.com/gmail/v1/users/me/messages
      format: json
```

The token goes only over HTTPS to the connection's bound hosts. A literal `url` off them fails the run before its first step; a `url` from a reference fails the step before any request. A redirect is followed only to HTTPS on the same host and port. A 401 refreshes the token once and resends the request, unless the request followed a redirect; a token obtained less than a minute earlier is resent without a refresh. `connection` cannot be combined with `debug: true`, `skip_tls_verify: true`, `headers.Authorization`, or `headers.Host`. An `mcp` connection fails the step, since its token is only for its MCP server; call that server with `mcp.call`.

`with` fields: `method`, `url`, `timeout`, `headers`, `query`, `body`, `form`, `files`, `silent`, `debug`, `format`, `output`, `json`, `skip_tls_verify`, `connection`.

## mcp.call

Call one tool on a remote MCP server over Streamable HTTP, without an LLM. Each run connects, sends one `tools/call`, and closes; only `retry_policy` re-runs it.

```yaml
secrets:
  - name: MCP_TOKEN
    provider: env
    key: MCP_TOKEN

steps:
  - id: scrape
    action: mcp.call
    with:
      url: https://mcp.example.com/mcp
      tool: scrape
      arguments:
        url: https://example.com
      headers:
        Authorization: Bearer ${MCP_TOKEN}
    timeout_sec: 60
    output: PAGE

  - id: use
    depends: scrape
    run: echo "${PAGE.structured_content.pages}"
```

stdout is `{"content": [...], "structured_content": ..., "json": ..., "is_error": false}`. Read it with `${PAGE.content}` and `${PAGE.structured_content.<field>}`. For a tool that returns JSON as its only text item and no structured content, `json` holds the parsed object or array, read with `${PAGE.json.<field>}`; otherwise it is `null`. A tool that reports `isError` fails the step. A failed call writes `{"error": {"kind": "...", "message": "..."}}`, where `kind` is `tool`, `auth`, `protocol`, `transport`, `rate_limited` (HTTP 429, with `retry_after` when the server sent `Retry-After`), `confirmation_required`, `timeout`, or `canceled`.

Image, audio, and blob resource data is base64 in the output by default. With `save_binary: true`, each such item is saved to the run artifacts under `mcp/<step id>/`, and the item carries `path` (relative to `$DAG_RUN_ARTIFACTS_DIR`) instead of the data.

Put credentials in `headers`, never in the URL. Values of headers and URL query parameters whose name contains `auth`, `key`, `token`, `secret`, `cookie`, or `password` are masked in the output. Redirects are not followed.

A connection (an OAuth sign-in such as a Google Workspace account, set up by an admin or manager through the REST API) takes the place of `url` and the `Authorization` header. Connections are on by default; `experimental_connections: false` in the Dagu configuration turns them off. While they are off, a run that declares a connection fails before its first step. `server` names the connection's service, such as `gmail`, whose MCP server the call uses; `url` is still allowed, but only on the connection's bound hosts over HTTPS. An `mcp` connection (`dagu connection add mcp`, any remote MCP server that follows the MCP authorization spec) calls its own server and takes no `server`; a run that names one beside it fails before its first step. Both names are literals, and the run checks them before its first step. Dagu sends the token, refreshes it once when the server refuses it unless it was obtained less than a minute earlier, and masks it in the step's logs and output. `headers` may not set `Authorization` or `Host` beside `connection`. With the switch on, `dagu_read` `target=connections` lists a namespace's connections and `target=connection` adds, for a developer or higher in the namespace, the tools each MCP service last listed, without a secret; `dagu example` ends with `connection-mcp-call`, a starter DAG that names the connection given with `--connection`; and `GET /api/v1/connection-templates?connection=<name>` serves the same DAG.

```yaml
steps:
  - id: unread
    action: mcp.call
    with:
      connection: work-google
      server: gmail
      tool: search_threads
      arguments: { query: "is:unread newer_than:1d" }
```

Through a connection, an `auth` error carries `connection`, and `detail: reconnect_required` when the connection needs reconnecting or `detail: insufficient_scope` with the missing `scope`. A server that asks to confirm the action fails the call with `confirmation_required`; approve it once with Try it on the connection's page or with `dagu connection call`, which call the tool anew and do not resume the step, so check that call's result before retrying the run, and save the approval where the provider's form offers that, ask the provider's admin to change the confirmation rules, or call the provider's API with `http.request` and a token from a `provider: connection` secret.

`with` fields: `url`, `tool`, `connection`, `server`, `arguments` (object, or a `${...}` reference to a JSON object), `headers`, `include_raw`, `save_binary`.

## a2a.send and a2a.get_task

Delegate a task to a remote A2A 1.0 agent over JSON-RPC and HTTPS without an LLM. `a2a.send` reads the Agent Card from `/.well-known/agent-card.json` below `agent_url`, sends one nonblocking `SendMessage` to the card's JSON-RPC 1.0 interface, and returns a Task or a direct Message. `a2a.get_task` reads one Task by ID. The remote agent owns the task; Dagu only submits and reads.

```yaml
env:
  - A2A_URL: https://agents.example.com/diag

params:
  - ISSUE_ID: TICKET-123

secrets:
  - name: A2A_TOKEN
    provider: env
    key: A2A_TOKEN

steps:
  - id: send
    action: a2a.send
    with:
      agent_url: ${A2A_URL}
      message: "Diagnose ${params.ISSUE_ID}"
      headers:
        Authorization: Bearer ${A2A_TOKEN}
    output: SEND

  - id: poll
    depends: send
    preconditions:
      - condition: ${SEND.kind}
        expected: task
    action: a2a.get_task
    with:
      agent_url: ${A2A_URL}
      task_id: ${SEND.task_id}
      history_length: 0
      headers:
        Authorization: Bearer ${A2A_TOKEN}
    output: TASK
    repeat_policy:
      repeat: until
      condition: ${TASK.state}
      expected: "re:^(completed|failed|canceled|rejected|input-required|auth-required)$"
      interval_sec: 10
      limit: 360
      on_limit: fail
    continue_on:
      failed: true

  - id: verify
    depends: poll
    env:
      - STATE: ${TASK.state}
    run: test "$STATE" = completed
```

`a2a.send` writes `{"kind": "task", "task_id", "context_id", "state", "status_message", "history", "artifacts", "agent_url", "sent_message_id"}` for a Task and `{"kind": "message", "message_id", "context_id", "task_id", "role", "parts", "text", "agent_url", "sent_message_id"}` for a direct Message; branch on `${SEND.kind}` and skip polling for a Message. `a2a.get_task` writes the Task fields. `state` is one of `submitted`, `working`, `completed`, `failed`, `canceled`, `rejected`, `input-required`, `auth-required`. A remote state is data: the step succeeds whatever it is, so a later step must test for `completed`. Parts, history, and artifacts keep the agent's structure. A tenant, from the card or `with.tenant`, is reported as `tenant`. `sent_message_id` is the submitted `messageId`: `with.message_id` as given (at most 512 characters, no control characters, not empty), otherwise a UUIDv5 of the run attempt ID, step name, repeat index, and message, so a `retry_policy` retry resends the same ID while a new attempt, a `repeat_policy` iteration, another step, or another message gets a new one. An agent that deduplicates by `messageId` returns the existing task; one that does not can still run it twice.

`with` fields: `agent_url`, `headers`, `tenant`; `a2a.send` also `message`, `context_id`, `message_id`, `return_immediately` (default true); `a2a.get_task` also `task_id`, `history_length`. When polling, set `history_length: 0` unless a later step reads `history`; without it the agent may return the whole history on every poll. Unknown fields fail validation. `agent_url` must be an absolute https URL without user info, a query string, or a fragment. `Content-Type`, `Accept`, `A2A-Version`, `Host`, `Content-Length`, `Idempotency-Key`, and `X-Idempotency-Key` cannot be set in `headers`.

Credentials: `headers` go to the Agent Card request and to the JSON-RPC endpoint only when it is on the `agent_url` origin (scheme, host, and effective port). With headers set, a card that advertises another origin is refused, and redirects are never followed. Set `agent_url` in the DAG, such as in `env`, not from `params`; otherwise whoever starts a run chooses where the credentials go. Values of headers whose name contains `auth`, `key`, `token`, `secret`, `cookie`, or `password` are masked in the output and errors; values of other headers and object keys are not masked.

`a2a.send` never retries. If the response is lost after the request was sent, the step fails with `Outcome unknown`: the agent may have accepted the message, and a `retry_policy`, a rerun, or a `repeat_policy` on `a2a.send` (which submits on each iteration) can duplicate the remote work. Put `repeat_policy` only on `a2a.get_task`. The error output carries `message_id` to find the task on the agent. To resume a task in a new run, for example after Dagu restarted, start a DAG at `a2a.get_task` with the same `agent_url`, set in that DAG, and the saved `task_id` and `tenant`; it sends nothing and resolves credentials from secrets again.

A failed call writes `{"error": {"kind": "...", "message": "..."}}`, where `kind` is `discovery`, `auth`, `not_found`, `remote`, `protocol`, `transport`, `timeout`, `canceled`, or `output_limit`. A result larger than `max_output_size` (1MB by default) fails with `output_limit` when the step sets `output`; raise `max_output_size` or send `history_length`. `a2a.get_task` with `output` stops reading a response over twice `max_output_size`. Without `timeout_sec`, discovery and the call share the DAG timeout when one is set, otherwise a 60 second default deadline. Pass remote text to scripts through `env`, never inline in `run`. See `examples/a2a-delegate.yaml` and `examples/a2a-recover.yaml`.

## data.filter

Keep the rows of a list that meet conditions on their fields, read as a page or a sheet writes them, then order and cut them. Use it for rows a `browser.run` or `computer.run` extract read, such as listings or orders, instead of code that parses each value.

```yaml
params:
  - MAX_PRICE: 70000000
steps:
  - id: keep
    action: data.filter
    with:
      from: json
      data: ${steps.read.outputs.listings}   # rows an earlier browser.run step, read, extracted
      where:
        price: {max: "${params.MAX_PRICE}"}   # 4,280万円 reads as 42800000
        access: {max: 5}                      # 京阪本線「天満橋」徒歩4分 reads as 4
        built: {from: "1981-06"}              # 1983年5月 and 昭和58年5月 read as 1983-05
        updated: {within: 7d}                 # 情報更新日：2026/11/12 reads as that day
        address: {any: [北区, 中央区]}
      sort: [built, -price]
      limit: 20
    output: KEPT
```

Each field of `where` takes one kind of condition. Numbers: `min`, `max`; a value reads as the first number in it, with 万 and 億 applied and commas and full-width digits read. Dates: `from`, `to` (a year, a month, or a day, inclusive), `within` (days back from today, as `7d` or `2w`); a value reads as the first date in it: `2026/11/12`, `2026-11-12`, `1983年5月`, a Japanese era date such as `昭和58年5月`, or a year. Text: `is`, `any` (contains one of), `none` (contains none of), compared with full-width letters and digits folded; a text given to `any` or `none` lists the words its commas separate, as `${params.AREAS}` holding `北区,中央区` does. A bound left empty sets no limit, so a parameter defaulting to `""` filters nothing until it is set. A row passes when every condition holds; a row whose value does not read as the condition's kind is left out and counted on stderr, with an example. `sort` orders by fields, `-` before one for descending, comparing each as its condition reads it, else as the kind most of its values read as; values that do not read as it come last. `select` picks the list from an object first. Output is the kept rows as JSON, or in `to`.

## jq.filter

JSON processing.

```yaml
steps:
  - id: transform
    action: jq.filter
    with:
      filter: ".items[] | {name: .name, count: .quantity}"
      data:
        items:
          - name: a
            quantity: 1

  - id: transform_file
    action: jq.filter
    with:
      filter: .name
      input: ${fetch_json.stdout}
```

Use `with.data` for inline JSON or `with.input` for a JSON file path. Do not set both.

`with.args` binds named variables available as `$<key>` in the filter. Values keep their YAML type; string values, including nested strings, resolve Dagu references once through executor-config resolution. Reference-derived numeric strings need `tonumber` for numeric comparisons.

Supplying `args`, including `{}`, makes the entire filter literal jq source. Pass Dagu references through `args`; steps without `args` retain their existing filter interpolation. Keys `name` and `$name` both bind `$name` and cannot be supplied together.

```yaml
params:
  - MIN_PRICE: '4'
steps:
  - id: filter
    action: jq.filter
    with:
      filter: '.items[] | select(.price > ($min_price | tonumber)) | .name'
      data:
        items:
          - {name: apple, price: 5}
          - {name: pear, price: 3}
      raw: true
      args:
        min_price: ${params.MIN_PRICE}
```

Output: `apple`

## js.run

Run a JavaScript function body in an embedded sandbox. No Node.js or other interpreter is needed on the host.

Use it for data transformation between steps instead of inline Python, Node, or `awk`/`sed`/`jq` pipelines. Use `run:` when the work needs a CLI, the network, the filesystem, or a library.

```yaml
steps:
  - id: fetch
    action: http.request
    with:
      method: GET
      url: https://example.com
    output: HTML

  - id: links
    depends: [fetch]
    action: js.run
    with:
      input: ${HTML}
      script: |
        const urls = new Set();
        for (const m of input.matchAll(/href="([^"]+)"/g)) {
          urls.add(new URL(m[1], "https://example.com").href);
        }
        return [...urls];
    output: LINKS
```

`with.script` is a function body; `return` a value to publish it. The text is used as written: Dagu does not resolve `${...}` inside the script, so JavaScript template literals keep working. Pass workflow values through `with.input`.

`with.input` is any YAML value bound to `input`; objects and lists arrive as native objects and arrays. `with.input_file` binds a file's contents instead. A string input that is a JSON object or array is parsed by default, so a captured output from an earlier step arrives as an object; set `format: text` to keep the string, or `format: json` to fail on invalid JSON:

```yaml
  - id: summarize
    depends: [links]
    action: js.run
    with:
      input: ${LINKS}
      script: |
        return {count: input.length, first: input[0]};
```

Output rules: `undefined` writes nothing, a string is written as-is, any other value is written as JSON. Capture it with `output:`.

The sandbox exposes the ECMAScript builtins, `console.*` (written to step stderr), `URL`, and `URLSearchParams`. The language level is ES2022 (classes, destructuring, generators, `async`/`await`, optional chaining, `BigInt`, regex named groups and lookbehind) plus `toSorted` and the ES2025 `Set` methods; absent are ES modules, `Object.groupBy`, `WeakRef`, and host APIs such as `Intl`, `structuredClone`, `TextEncoder`, and `atob`. `await` works for promises that resolve synchronously; there is no `require`, `fetch`, filesystem, `process`, or timers. `with.timeout` takes seconds or a duration and defaults to the step timeout, or `60s` without one. `dagu validate` reports syntax errors with the script line. A thrown error fails the step with the exception and script line in the error, and the stack trace on stderr. A script that returns `undefined` leaves stdout empty and notes that on stderr. Use `node-script@v1` when a script needs real Node.js.

`with` fields: `script`, `input`, `input_file`, `format`, `timeout`.

## template.render

Render text using Go `text/template`.

```yaml
steps:
  - id: render
    action: template.render
    with:
      data:
        name: Alice
      template: |
        Hello, {{ .name }}!
    output: RESULT
```

Reference `with.data` keys with a leading dot: `{{ .name }}`. A bare `{{ name }}` is a function call in Go templates; `dagu validate` rejects it in inline `with.template` text, and a `with.template_ref` template fails the same way when the step runs. Set exactly one of `with.template` or `with.template_ref`. `with.template` is literal template text. `with.template_ref` must be one complete canonical Dagu reference such as `${env.TEMPLATE}` or `${steps.fetch.outputs.template}`; it resolves once to a non-empty string, and references inside the resulting template remain literal. The selected text is rendered as a template, not executed as shell. `with.output` writes rendered content to a file; top-level `output:` captures or publishes step output.

## file.stat / file.read / file.write / file.copy / file.move / file.delete / file.mkdir / file.list

Local filesystem operations.

```yaml
steps:
  - id: ensure_output_dir
    action: file.mkdir
    with:
      path: ${context.paths.artifacts_dir}/reports

  - id: write_report
    action: file.write
    with:
      path: ${context.paths.artifacts_dir}/reports/summary.txt
      content: "status=ok\n"
      overwrite: true

  - id: copy_report
    action: file.copy
    with:
      source: ${context.paths.artifacts_dir}/reports/summary.txt
      destination: ${context.paths.artifacts_dir}/reports/latest.txt
      overwrite: true

  - id: list_reports
    action: file.list
    with:
      path: ${context.paths.artifacts_dir}/reports
      pattern: "*.txt"
```

Use `path` for `file.stat`, `file.read`, `file.write`, `file.delete`, `file.mkdir`, and `file.list`. Use `source` and `destination` for `file.copy` and `file.move`. `file.write` also requires `content`.

`with` fields: `path`, `source`, `destination`, `content`, `mode`, `format`, `pattern`, `overwrite`, `create_dirs`, `atomic`, `recursive`, `missing_ok`, `dry_run`, `include_dirs`, `follow_symlinks`, `max_bytes`.

Safety defaults:

- `overwrite` defaults to false for write, copy, and move.
- `atomic` defaults to true for file writes.
- `recursive` is required for directory copy and directory delete.
- `file.delete` refuses to delete the filesystem root.
- Copy and move reject the same source and destination, and directory copy rejects destinations inside the source tree.

## postgres.query / sqlite.query / postgres.import / sqlite.import

SQL database queries and imports.

```yaml
steps:
  - id: query
    action: postgres.query
    with:
      dsn: "postgres://user:pass@localhost:5432/db"
      query: "SELECT * FROM users WHERE active = true"
      output_format: json
      timeout: 120
      transaction: true
```

`with` fields include `dsn`, `query`, `params`, `timeout`, `transaction`, `isolation_level`, `output_format`, `headers`, `null_string`, `max_rows`, `streaming`, `output_file`, and `import`.

Timestamps in results are RFC 3339, with fractional seconds only when they are not zero: `2024-01-15T10:30:00.123456Z`, `2024-01-15T10:30:01Z`. Their length varies, so compare them as times, not as text.

## clickhouse.query

Run SQL on ClickHouse over its HTTP interface. No ClickHouse client library is needed.

```yaml
steps:
  - id: rollup
    action: clickhouse.query
    with:
      url: "https://clickhouse.example.com:8443"
      user: etl
      password: ${CLICKHOUSE_PASSWORD}
      database: analytics
      query: |
        INSERT INTO daily SELECT * FROM raw WHERE day = {day:Date};
        SELECT count() AS rows FROM daily WHERE day = {day:Date}
      params:
        day: "2024-01-02"
      settings:
        max_execution_time: 300
      output_format: jsonl
```

`with` fields: `url` (required, `http://` or `https://`, no credentials in it), `user`, `password` (sent only as request headers), `database`, `query` or `file` (a `.sql` file, relative to the step working directory), `params`, `settings`, `output_format`, `headers`, `timeout`, `tls_skip_verify`, `tls_ca` (PEM bundle of extra root CAs).

- The password travels in a request header, so use an `https://` URL unless the server is on a trusted network.
- `query` may hold several statements. They run in order in one session (so `SET`, `USE`, and temporary tables carry over) and the step stops at the first error. `database` is the default database; a script selects it once with `USE`, so a `USE` in the script takes effect for later statements. A `SET x` in a script is overridden when `x` is also in `settings`. A multi-replica service behind a load balancer needs session stickiness for scripts.
- `params` are server-side parameters: write `{name:Type}` in the SQL, for example `WHERE day = {day:Date}`. Values are never interpolated into the SQL.
- `settings` are ClickHouse settings applied to every statement; the executor reserves the names it manages itself (query and session ids, formats, compression, and exception reporting). Nothing is read-only by default; set `readonly: 1` for a read-only step. A user whose profile sets `readonly = 1` cannot change settings: on ClickHouse 25.11 and later such a user can run `jsonl` and `csv` steps but not `json`, and on earlier versions every statement fails because the executor turns off `http_write_exception_in_output_format`. A profile with `readonly = 2` works on all versions.
- `output_format` applies to statements without their own `FORMAT` clause: `jsonl` (default, one JSON object per row), `json` (a JSON array of objects), or `csv` (`headers: true` adds a header row). The response is streamed to stdout as it arrives.
- On timeout or cancellation the running statement is stopped on the server with `KILL QUERY`.
- Data import is not part of this action. Inline data after `INSERT ... FORMAT` is not supported; use `INSERT ... VALUES` or `INSERT ... SELECT`.

## redis.<operation>

Redis operations use the operation in the action name.

```yaml
steps:
  - id: cache_set
    action: redis.set
    with:
      url: "redis://localhost:6379"
      key: mykey
      value: myvalue
      ttl: 3600
```

Connection fields: `url`, `host`, `port`, `password`, `username`, `db`, TLS fields, `mode`, `timeout`, `max_retries`.

## s3.upload / s3.download / s3.list / s3.delete

S3 object operations.

```yaml
steps:
  - id: upload
    action: s3.upload
    with:
      region: us-east-1
      bucket: my-bucket
      key: data/output.csv
      source: /local/output.csv
```

Connection fields: `region`, `endpoint`, `access_key_id`, `secret_access_key`, `session_token`, `profile`, `force_path_style`.

With an `aws` `identity`, the step's own or the DAG's, the step uses the credentials of that role and needs no stored key. It then takes no `access_key_id`, `secret_access_key`, `session_token`, or `profile`. See `references/identity.md`.

Custom endpoints may include a path prefix. Dagu preserves the prefix when constructing and signing S3 requests. For example, Supabase can be configured at the DAG level:

```yaml
s3:
  endpoint: "${env.SUPABASE_API_URL}/storage/v1/s3"
  region: "${env.SUPABASE_S3_REGION}"
  access_key_id: "${env.SUPABASE_S3_ACCESS_KEY_ID}"
  secret_access_key: "${env.SUPABASE_S3_SECRET_ACCESS_KEY}"
  force_path_style: true

steps:
  - id: upload
    action: s3.upload
    with:
      bucket: reports
      key: daily/output.csv
      source: /local/output.csv
```

## mail.send

Send email.

```yaml
steps:
  - id: notify
    action: mail.send
    with:
      from: noreply@example.com
      to: team@example.com
      subject: "Build Complete"
      message: "The build finished successfully."
```

SMTP server settings come from global configuration. With `mailbox`, the message
goes through that entry of `mail_accounts` instead, and `from` defaults to its
address.

The DAG's (or base config's) `smtp` may name a `connection` in place of
`password` or `oauth`. It needs `host` and `username`, and `port`
defaults to 587. The token signs in with `XOAUTH2`, over TLS on port 465 and
STARTTLS on any other, only to a host on the connection's bound hosts with a
verified certificate. The connection is checked when mail is sent, also for
`mail_on` notifications, and a server that refuses the token gets one refreshed
token. An `mcp` connection fails the send. A DAG's own `smtp` replaces a base config's whole.

```yaml
smtp:
  host: smtp.example.com
  username: ops@example.com
  connection: ops-mail
```

With `mailbox`, `in_reply_to` answers one found email (its `id`, or the email
from `mail.search`): `to` defaults to its Reply-To or sender, `subject` to
`Re: <subject>`, and the reply is threaded under it.

```yaml
- action: mail.send
  with:
    mailbox: support@example.com
    in_reply_to: ${foreach.email.id}
    message: Thanks, we are on it.
```

## mail.search / mail.organize

Read and organize a mailbox over IMAP or, for a Google account signed in with
OAuth, the Gmail API. Accounts live in the DAG-level (or base
config) `mail_accounts` map, keyed by email address. `provider: google` or
`provider: microsoft` fills in the servers; any other server sets `imap.host`.
Authenticate with `password` or with `oauth` (`google_refresh` or
`microsoft_refresh` and a refresh token). `microsoft_refresh` accepts optional
`scopes` to request instead of `https://outlook.office.com/.default`. A
`provider: google` account with `oauth` uses the Gmail API instead of IMAP and
SMTP: it takes no `imap`, `smtp`, or `username`, folders are Gmail labels, and
its grant needs `https://www.googleapis.com/auth/gmail.modify` or
`https://mail.google.com/`, and the Google Cloud project of `client_id` must have
the Gmail API enabled.

Instead of `password` or `oauth`, `connection` names a connection in the DAG's namespace, a literal name. Its token signs in with `XOAUTH2`
over IMAP and SMTP, also for `provider: google`, and goes only to servers on the
connection's bound hosts with a verified certificate, so the server blocks take no
`skip_tls_verify` or `tls_cert_sha256`. The connection is checked when a step uses
the account, and a server that refuses the token gets one refreshed token. An
`mcp` connection, whose token is only for its MCP server, fails the step.
`dagu connection import` moves an `oauth` block's refresh token into a connection.
With connections on, the editor warns that each `oauth` block a connection
replaces is deprecated: a refresh-token block moves with the import, and a
`microsoft` block becomes an `oauth2` `client_credentials` connection. A
`provider: google` account reads mail over IMAP with a connection, which needs the
`https://mail.google.com/` scope, so import its token only when it holds that
scope. `smtp` with `connection` also needs `host`, which an `oauth` block took from
its provider. The blocks keep working.

```yaml
mail_accounts:
  support@example.com:
    provider: microsoft
    oauth:
      provider: microsoft_refresh
      client_id: ${MS_CLIENT_ID}
      refresh_token: ${SUPPORT_TOKEN}

steps:
  - id: find
    action: mail.search
    with:
      mailbox: support@example.com
      unread: true
  - id: each
    depends: find
    foreach:
      items: ${steps.find.outputs.messages}
      as: email
      steps:
        - id: ticket
          run: ./create-ticket.sh "${foreach.email.subject}"
        - id: done
          depends: ticket
          action: mail.organize
          with:
            mailbox: support@example.com
            emails: ${foreach.email.id}
            mark: read
```

`mail.search` `with` fields: `mailbox`, `folder` (default `INBOX`), `unread`,
`from`, `subject`, `within` (such as `24h` or `7d`), `has_attachments`,
`save_attachments`, `limit` (1-50, default 20). It publishes `messages` (oldest
first, each with `id`, `message_id`, `folder`, `from_name`, `from_address`, `to`, `cc`,
`subject`, `date`, `unread`, `flagged`, `text`, `attachments`), `count`, and
`truncated`. Searching never marks email read.

`mail.organize` `with` fields: `mailbox`, `emails` (an ID, an email from
`mail.search`, an `{id, move_to}` object, or a list), `mark` (`read`, `unread`,
`flagged`, `unflagged`), `move` (`folder`, `archive`, `trash`), `folder`,
`dry_run`. It publishes `changed` and `missing`. To process each email once,
mark it read inside the loop right after its work, so a failed email stays
unread for the next run.

## xlsx.read / xlsx.info / xlsx.list_sheets / xlsx.write / xlsx.append / xlsx.update_rows / xlsx.validate / xlsx.write_cells / xlsx.sheet / xlsx.convert / xlsx.extract

Read and write `.xlsx` workbooks without a spreadsheet application, on any
platform. The pattern a per-row job needs is: read the rows still to do, act on
each, and write each row's result back.

```yaml
steps:
  - id: read
    action: xlsx.read
    with:
      path: ~/Inbox/orders.xlsx
      sheet: Orders
      where: {Status: ""}
  - id: each
    depends: read
    foreach:
      items: ${steps.read.outputs.rows}
      key: ${foreach.item.order_id}
      steps:
        - id: submit
          action: http.request
          with:
            method: POST
            url: https://erp.example.com/orders
            body: ${foreach.item}
            format: json
      collect:
        order_id: ${foreach.item.order_id}
        status: ${steps.submit.outputs.status_code}
    output: RESULTS
  - id: mark
    depends: each
    action: xlsx.update_rows
    with:
      path: ~/Inbox/orders.xlsx
      sheet: Orders
      key: order_id
      rows: ${RESULTS}
      set: {Status: status}
      wait_for_unlock: 5m
```

The loop's `collect` builds one object per row with the key and the result
fields, and `rows` accepts the foreach aggregate directly: a string-form
`output: RESULTS` is the variable `${RESULTS}`, and its `outputs` list is
what gets written back. `http.request` fails on a response outside 2xx, so a
rejected order fails its item body; the loop is then partially succeeded,
the aggregate lists the failed items and holds only the successful bodies in
`outputs`, and the write-back marks the rows that succeeded. The rejected
rows keep an empty Status, so the next run submits only them; the run ends
partially succeeded.

`xlsx.read` `with` fields: `path`, `password`, `sheet` (first sheet by default,
matched case-insensitively), `range` (`A2:F`, `Sheet1!A2:F`, a named range, or a
table; without it the data block is detected, skipping leading empty rows and
columns), `header` (`true`, `false` for `A`, `B`, `C`, a row number, or `[3, 4]`
to join two header rows), `columns` (names or `{name: alias}`), `merged` (`fill`
or `first`), `stop_at_blank`, `keep_empty_rows`, `trim`, `formulas` (`cached`,
`text`, `calculate`), `types` (`{amount: number, due: date}`; a pinned column
also reads Japanese forms: `￥123,000`, `12万3,500円`, `▲1,000`, `(1,000)`,
`10%`, `税込1,000`, `金壱拾弐万参千円也`, `2026年10月3日`, `令和8年10月3日`,
`R8.10.3`, `2026年10月` as its first day, `10月3日` in the current year,
`令和8年10月3日（金） 午後2時30分`, and under `boolean` `はい`/`いいえ`, `有`/`無`,
`済`/`未`, `○`/`×`), `on_type_error`
(`fail`, `warn` to read the cell as null, or `keep` to keep it as read), `where` (`{Status: ""}`, `{Status: {ne: Done}}`,
`{Status: {in: [A, B]}}`), `max_rows` (default 5000), `skip_hidden` (`true`
leaves out rows hidden by a filter or by hand; they are read by default). It
publishes `rows` (objects keyed by header, each with `_row`), `count`, `headers`, `sheet`, `range`,
`warnings`, and `truncated`; do not declare outputs on the step. Numbers stay
numbers, dates become ISO 8601 text, text keeps leading zeros, and errors name
the cell: `orders.xlsx Orders!D17: expected number, found "N/A"`.

`xlsx.info` publishes `path`, `sheets` (each with `name`, `hidden`, `used_range`,
`range`, `header_row`, `headers`, `types`, `row_count`, `hidden_rows`, `columns`,
`profile_truncated`, `tables`), `named_ranges`, `date_system`, and `warnings`;
`xlsx.list_sheets` publishes `sheets` and `count`. `hidden` marks a hidden or
very hidden sheet, and `hidden_rows` counts the data rows a filter or a person
hid; pass `skip_hidden: true` to read only the rows shown. `types` and `columns` cover every data row of
the detected table, up to 5000 (`profile_truncated` when there are more). Each
column has `name`, `type`, `filled`, `blank`, `distinct` (counted up to 1000),
`values` (the distinct values when 12 or fewer repeat), `min` and `max` (number
and date columns), `odd` (cells the type cannot read even when pinned, such as
`未定` in a number column; `１２` or `令和8年10月3日` are not odd), and
`odd_cells` (the first three as `{cell, text}`). Before writing a workflow for a
workbook, read it with `dagu xlsx inspect <path>` or the MCP `workbook` target
to learn its sheets, headers, and types. A protected workbook takes `--password`
or `DAGU_XLSX_PASSWORD` on the command, and `password` on the workbook target.
Use the profile to choose `where`
values, `types`, and `on_type_error`.

`xlsx.write` `with` fields: `path`, `sheet` (created when missing), `rows` (a
list of objects or arrays, usually `${steps.<id>.outputs.rows}`) or `input` (a
`.json`, `.jsonl`, or `.csv` file), `columns` (order and selection; rows from a
step output arrive with keys in alphabetical order, so pass
`columns: ${steps.<id>.outputs.headers}` to keep the sheet's order), `header`,
`mode` (`replace` the sheet, the default, or `append`), `style` (`table`, the
default: bold frozen header, fitted widths, number formats by column; or
`none`), `types`, `formats` (a number format per column, such as
`{Total: "#,##0"}`, for every cell written to it; also on `xlsx.append`),
`atomic` (default `true`), `dry_run`, `wait_for_unlock`, `artifact`. A
replaced sheet is cleared in place, so its position, the defined
names scoped to it, and formulas elsewhere that refer to it stay valid; its
merged regions and tables are removed. Other sheets, widths, styles, and
defined names are untouched. ISO date strings become real dates. `xlsx.append` adds rows below the last used row,
copying the style of the cell above, and writes a header only when the sheet is
empty. Appended fields are placed under the header cell of the same exact name:
a loose match fails with `did you mean`, a name the header lacks adds a column
at the right, and `header: false` writes rows by position onto a sheet with no
header row. An append fails when a cell it would write, or the header cell of
a new column, lies in a merged cell. `output` on `xlsx.append` writes the
result to another workbook and leaves `path` untouched.

`xlsx.update_rows` `with` fields: `path`, `sheet`, `key` (the column that
identifies a row, or `_row`), `key_field` (the row field that carries the key
when it differs from the column, such as `order_id` after a read with
`columns: [{注文番号: order_id}]`; defaults to `key`), `rows`, `set`
(`{Status: status}` takes a field of each row, `{Reviewed: {value: yes}}`
writes one literal, and a literal that is text in the canonical form of a
number such as `"100"` is written as a number unless `type: string` pins it;
omitted, every field other than the key, `key_field`, and `_row` goes to the
column of the same name), `missing`
(`fail`, `skip`, or `append`), `output` (a different workbook to write the
result to, leaving `path` untouched), `atomic`, `dry_run`, `wait_for_unlock`,
`artifact`. Columns the sheet lacks are added at the right. Two checks run
before any cell is written and cannot be turned off: the key column and every
existing `set` column must still be in the header row by name, and a row
addressed by `_row` must still hold its key there. Either failure fails the
step with the file untouched. A merged cell, such as one Status over the
lines of an order, is written once at its top-left cell: rows may give it
the same value, different values fail the step, and a merged cell reaching
outside its column's data rows is refused. A row appended with `missing:
append`, or a new column, that would land in a merged cell fails the step.

Every writer publishes `path`, `sheet`, `changes` (`{sheet, range, rows_updated,
rows_appended, columns_added, cells_changed}`), `dry_run`, and `warnings`.
By default, saves go through a temporary file renamed over the workbook;
`atomic: false` saves in place. A workbook that Excel holds open on Windows
fails with `is open in another program; close it and retry`; a `~$` lock file
nobody holds is only a warning; `wait_for_unlock: 5m` retries with backoff
instead of failing. Writes to one workbook from the same Dagu process, such as
concurrent foreach items, run one at a time; writes from another process or a
distributed worker are not coordinated, so give each workbook one writer there.
`artifact: true` keeps a copy of the saved workbook with
the run's artifacts; a copy that fails after the save is a warning, not a
failed step.

`xlsx.validate` checks a sheet before a workflow acts on it. `with` fields:
`path`, `password`, `sheet`, `range`, `header`, `columns`, `merged`,
`skip_hidden`, `trim`, `formulas`, `max_problems` (default 1000: `count` reports every problem found
while `problems` keeps that many), and the rules `required` (columns the
header row must have), `not_blank` (columns no non-empty row may leave empty;
rows whose cells are all empty are skipped), `unique` (columns whose values may not repeat), `types`
(`{Amount: number}`), and `allowed` (`{Status: [Open, Done]}`); at least one
rule is needed. It publishes `ok`, `problems` (each with `code`:
`missing_column`, `blank`, `type`, `duplicate`, or `not_allowed`; `sheet`,
`cell` and `row` (absent for `missing_column`), `column`, `message`), `count`
(the number of problems), `rows` (the number of rows checked, not the rows
themselves), `headers`, `sheet`, `range`, `warnings`, and `truncated`, and
lists each problem on stderr. By
default the step succeeds with the problems published (`on_problem: warn`);
`on_problem: fail` fails it after listing them, and a failed step publishes
nothing. To stop and ask someone, follow it with a `human.task` step whose
precondition is `${steps.<id>.outputs.count}` with `expected: "num:>0"` and
`continue_on: {skipped: true}`, so a clean workbook skips the task and the
run goes on.

`xlsx.write_cells` fills a template: `cells` maps addresses (`B2`,
`Sheet1!B2`, `'My Sheet'!B2`, or a defined name for one cell; an address
inside a merged cell, or a name over its whole area, writes the merged cell,
and two addresses in one merged cell fail the step) to a value, to
`{value: v, type: t}` to pin the type, to `{formula: "=SUM(B2:B9)"}`, or to
`null` to empty the cell. `merge` lists ranges to merge first (`[A1:D1]`), so
a title can span the template; a range over a filled cell or another merged
region fails the step, and `changes.merged` counts the ranges merged. An ISO
date string becomes a date, and text in the
canonical form of a number (`100`, `-12.5`, not `007` or `1,234`) becomes a
number, so `${foreach.item.amount}`, which arrives as text, lands as a number;
`type: string` keeps such text. Every cell keeps its style, and a date written into
a plain cell gains a date format. `output` writes the result to a new
workbook, which must be a different file, and leaves `path` untouched, so one
template serves many fills; the workbook at `path` must exist. `changes.cells_changed` counts cells that
really changed. `dry_run`, `atomic`, `wait_for_unlock`, and `artifact` apply.

`xlsx.sheet` takes `operation` (`add`, `copy`, `rename`, `delete`), `sheet`
(the new sheet for `add`, the source for `copy`, the sheet to rename or
delete otherwise), `to` (the new name for `copy` and `rename`), `if_exists`
(`fail`, `skip`, or `replace` when the sheet to create exists), `missing`
(`fail` or `skip` when the source is absent), and `position` (1-based; by
default an added sheet goes last and a copy right after its source). It
publishes the writer outputs plus `sheets`, the names afterwards. Rerun
safety comes from `if_exists: skip`. A rename does not rewrite formulas on
other sheets, a delete leaves references to the sheet dangling, and a copy
does not carry tables, images, or charts.

`xlsx.convert` exports a sheet: `path`, `output` (the file; `.csv`, `.json`,
`.jsonl`, or `format`), the read options `sheet`, `range`, `header`,
`columns`, `types`, `trim`, `skip_hidden`, and for csv `encoding` (`utf-8-bom` by default so Excel opens it as UTF-8, `utf-8`,
`shift_jis`; `cp932` is accepted) and `delimiter`. Every row is written, with
no cap; `_row` is not. It publishes `path`, `format`, `count`, `sheet`,
`range`, `warnings`, and with `artifact: true` the file's copy. The reverse
direction is `xlsx.write` with `input`, whose csv also takes `encoding` and
`delimiter`; without `encoding` the input is detected as UTF-8 or else
Shift_JIS, and a file that is neither, or not UTF-8 under `encoding: utf-8`,
fails naming it.

`xlsx.extract` reads fields out of a sheet laid out as a form rather than a
table, such as a supplier's quote whose layout differs by sender. `path`,
`instruction` (what to find), and `schema` (`type: object`, one property per
field, each optionally `description`-ed in the sheet's own language and typed
`string`, `number`, `integer`, `boolean`, or `string` with `format: date` or
`date-time`), plus a model through the DAG-level `llm` block or `with.llm`.
Optional `sheet`, `range`, `send_values` (default true; false shows non-text
cells as their kind only), `cache` (default true), `trim`, `formulas`. A
model is shown the sheet's non-empty cells as `B3 [text,bold]: 見積番号` and
answers only the address of each field's cell, or null; the engine reads the
typed value from that cell, so no value is invented. It publishes each
property, `cells` (property to the `Sheet1!B7` it came from), `sheet`,
`warnings`, and `source` (`model` or `cache`); do not declare outputs. The
model also names the cells that are labels, and the addresses are cached by
the sheet's shape with a digest of each label, so a layout seen before makes
no model request as long as the instruction, the schema, and the labels are
unchanged; a form of the same template with a box left blank is read from
the cache too, while a label renamed in place asks again. `dagu xlsx cache
clear <dag>` drops the cache. A pinned type reads Japanese text as
`xlsx.read` does: amounts such as `￥123,000`, `12万3,500円`, `▲1,000`, or
`10%`, dates such as `2026年10月3日`, `令和8年10月3日 午後2時30分`, or `R8.10.3`,
and `済`/`未` or `○`/`×` under `boolean`.

```yaml
llm:
  provider: anthropic
  model: claude-sonnet-5
  api_key_name: ANTHROPIC_API_KEY
steps:
  - id: fields
    action: xlsx.extract
    with:
      path: inbox/quote.xlsx
      instruction: A supplier's quote. Find the quote number, the delivery date, and the total amount.
      schema:
        type: object
        properties:
          quote_no: {type: string, description: 見積番号}
          delivery: {type: string, format: date, description: 納期}
          total: {type: number, description: 合計金額}
```

`dagu dry` warns, without failing, when the workbook, sheet, or a column
named by a reading, validating, converting, updating, cell-writing, or sheet
step does not exist, and when the `input` file of `xlsx.write` or
`xlsx.append` is missing (those two may create their workbook, so it is not
checked); fields still holding a step-output reference are skipped.


## archive.create / archive.extract / archive.list

Archive operations.

```yaml
steps:
  - id: compress
    action: archive.create
    with:
      source: /data/output
      destination: /data/output.tar.gz
      format: tar.gz
      exclude:
        - "*.tmp"
```

`with` fields: `source`, `destination`, `format`, `compression_level`, `password`, `overwrite`, `strip_components`, `include`, `exclude`.

## AI Steps: Model Connections, MCP Servers, And Skills

`chat.completion`, `agent.run`, and `harness.run` share these keys.

**Model connection.** A model connection is a named API key kept by the server (`dagu connection add model`, or Add on the Connections page). A step names it with `connection` and a `model` of that connection. The DAG holds no key, and the step never sees it: Dagu sends each model request through its own gateway, which also enforces the connection's allowed models.

```yaml
llm:
  connection: anthropic-main
  model: claude-sonnet-4-6

steps:
  - id: summarize
    action: chat.completion
    with:
      prompt: Summarize the release notes.

  - id: review
    action: harness.run
    with:
      provider: codex
      connection: openai-team
      model: gpt-5
      effort: high
      prompt: Review the change.
```

- `connection` is a literal name; a `${...}` reference fails validation. `model` may be a reference. Set `model` beside `connection`, unless `llm.connection` names the same connection and `llm.model` gives one model.
- `effort` (`low`, `medium`, `high`, `xhigh`, `max`) applies to `agent.run` and `harness.run`, within the levels of the CLI in the table below; another level fails with `effort_unsupported`. `chat.completion` keeps `thinking`.
- `llm.connection` is the default of every `chat.completion` step that sets neither `provider`, `connection`, nor a model list, and of every `agent.run` step without `connection`; such a step keeps its own `model` and takes `llm.model` only when it sets none. In a namespace's base config it is the namespace's default model. A `harness.run` attempt of a CLI with protocols in the table below without `connection` takes it only when the process that runs the step (a worker's configuration on a worker) sets `ai.require_connections: true`; the run then fails with `connection_required` when that connection is missing, is not a model connection, or serves none of the CLI's protocols.
- A `chat.completion` step with `connection` sets no `provider`, `base_url`, or `api_key_name`, and no model list. To fall back across connections, give `with.model` entries of `{connection, name}` instead.
- `harness.run` takes `connection` on each CLI with protocols in the table below, on the step and on each `fallback` entry. Another built-in CLI fails validation with `adapter_missing`; a local custom harness gets `connection` as a CLI flag, and a remote ACP harness refuses it. A harness step on a connection cannot run in a container or set an option that changes the CLI's provider or credential (`option_conflict`).
- The connection must serve a protocol of its consumer, and the step uses the first one of the consumer's order that it serves: `chat.completion` uses `anthropic-messages` or `openai-chat`, and each CLI the protocols of the table below. Otherwise the run fails at start with `protocol_mismatch`.
- Without a connection, `harness.run`, and `agent.run` of `claude` and `codex`, use the CLI's own sign-in, and `chat.completion` its `provider` keys. With `ai.require_connections: true` in the server configuration, each fails with `connection_required`.
- A run on a worker cannot use a connection whose base URL is a loopback address, such as the default of the `ollama` preset.
- At run time, a model outside the connection's allowed models fails with `model_not_allowed`. A key the provider rejects (401) fails that request with `key_rejected`, and later requests fail with `reconnect_required` until a manager rotates the key (`dagu connection rotate`).

The built-in agent CLIs. A CLI with protocols has a model adapter: it uses them in that order, and accepts the `effort` levels of its row, those after `on` on that protocol alone. `agent.run` drives a `driven` CLI and runs a `text` CLI as a text agent. A driven CLI turns on the built-in tools of its row, those joined by `+` only together, and gets skills as folders that it reads itself or through the tools `load_skill` and `read_skill_file`. A text CLI gets them in its working directory, as on `harness.run`. It takes every key of `agent.run` and `output_schema` but those of its last column. `harness.run` installs `skills` for a CLI with Yes in its column.

<!-- BEGIN agent CLIs: make schema writes this table from the CLI definitions. -->

| CLI | `agent.run` | Protocols | `effort` | Built-in tools | `skills` | `harness.run` skills | Keys not taken |
|-----|-------------|-----------|----------|----------------|----------|----------------------|----------------|
| `aider` | text | `openai-chat`, `anthropic-messages`, `gemini-generate-content` | `low`, `medium`, `high`, `xhigh`, `max`; None on `anthropic-messages`; None on `gemini-generate-content` | None | Working directory | No | `system`, `dags`, `max_tool_calls`, `tools`, `max_tool_iterations`, `mcp_servers`, `session_config`, `session` |
| `amp` | text | None | None | None | Working directory | Yes | `system`, `dags`, `max_tool_calls`, `tools`, `max_tool_iterations`, `mcp_servers`, `session_config`, `session`, `connection`, `model`, `effort` |
| `antigravity` | text | None | None | None | Working directory | Yes | `system`, `dags`, `max_tool_calls`, `tools`, `max_tool_iterations`, `mcp_servers`, `session_config`, `session`, `connection`, `model`, `effort` |
| `claude` | driven | `anthropic-messages` | `low`, `medium`, `high`, `xhigh`, `max` | `read`, `write`, `edit`, `search`, `shell` | Folders | Yes | `session_config`, `session` |
| `cline` | driven | `anthropic-messages`, `openai-chat`, `gemini-generate-content` | `low`, `medium`, `high`, `xhigh` | `read`, `write+edit`, `search` | Folders | Yes | `session_config`, `session` |
| `codex` | driven | `openai-responses` | `low`, `medium`, `high`, `xhigh`, `max` | `write+edit`, `shell`; `shell` not with `write+edit` | Tools | Yes | `session_config`, `session` |
| `copilot` | driven | `anthropic-messages`, `openai-responses`, `openai-chat` | `low`, `medium`, `high`, `xhigh`, `max` | `read`, `write+edit`, `search` | Tools | Yes | `session_config`, `session` |
| `cursor` | text | None | None | None | Working directory | Yes | `system`, `dags`, `max_tool_calls`, `tools`, `max_tool_iterations`, `mcp_servers`, `session_config`, `session`, `connection`, `model`, `effort` |
| `deepseek` | driven | `openai-chat`, `openai-responses`, `anthropic-messages`, `gemini-generate-content` | `low`, `medium`, `high`, `xhigh`, `max`; `low`, `medium`, `high`, `xhigh` on `gemini-generate-content` | `read`, `write`, `edit`, `search` | Folders | No | `system`, `session_config`, `session` |
| `droid` | driven | `anthropic-messages`, `openai-responses`, `openai-chat` | `low`, `medium`, `high`, `xhigh` | `read`, `write`, `edit`, `search` | Tools | Yes | `session_config`, `session` |
| `gemini` | driven | `gemini-generate-content` | `low`, `medium`, `high` | `read`, `write+edit`, `search`, `shell` | Tools | Yes | `session_config`, `session` |
| `goose` | driven | `anthropic-messages`, `openai-responses`, `openai-chat` | None | `write`, `edit` | Folders | Yes | `session_config`, `session` |
| `grok` | text | None | None | None | Working directory | Yes | `system`, `dags`, `max_tool_calls`, `tools`, `max_tool_iterations`, `mcp_servers`, `session_config`, `session`, `connection`, `model`, `effort` |
| `kilo` | driven | `anthropic-messages`, `openai-responses`, `gemini-generate-content`, `openai-chat` | `low`, `medium`, `high`, `xhigh`, `max`; `low`, `medium`, `high` on `gemini-generate-content` | `read`, `write+edit`, `search`, `shell` | Tools | Yes | `session_config`, `session` |
| `kiro` | text | None | None | None | Working directory | Yes | `system`, `dags`, `max_tool_calls`, `tools`, `max_tool_iterations`, `mcp_servers`, `session_config`, `session`, `connection`, `model`, `effort` |
| `omp` | text | None | None | None | Working directory | No | `system`, `dags`, `max_tool_calls`, `tools`, `max_tool_iterations`, `mcp_servers`, `session_config`, `session`, `connection`, `model`, `effort` |
| `opencode` | driven | `anthropic-messages`, `openai-chat` | `low`, `medium`, `high`, `xhigh`, `max` | `read`, `write+edit`, `search`, `shell` | Tools | Yes | `session_config`, `session` |
| `pi` | driven | `anthropic-messages`, `openai-responses`, `openai-chat` | `low`, `medium`, `high`, `xhigh`, `max` | `read`, `write`, `edit`, `search` | Tools | Yes | `session_config`, `session` |
| `qwen` | driven | `openai-chat`, `anthropic-messages` | None | `read`, `write+edit`, `shell` | Tools | Yes | `session_config`, `session` |

<!-- END agent CLIs -->

**MCP servers.** `mcp_servers` lists `mcp` connections of the namespace: an OAuth sign-in (`dagu connection add mcp`), or a static URL with a token or headers (Connections page, or `POST /connections` with `grant: static`). The step reaches each server through Dagu's MCP gateway and never sees its token. An inline entry names a server in the DAG file instead, with `name` and `url`, and needs no connection.

```yaml
steps:
  - id: triage
    action: chat.completion
    with:
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Find the open issues about login errors.
      mcp_servers:
        - connection: docs
          unattended: [search]
        - connection: tracker
          tools: [search_issues, get_issue]
          unattended: [search_issues, get_issue]
```

- An entry is a connection name, or `{connection, tools, unattended}`. A bare name offers every tool but lets the step call none, since it has no `unattended`. `tools` limits the tools offered; left out, every tool of the server is offered. Names are literals.
- Every tool of an `mcp` connection counts as a write tool, and these steps refuse a call of a tool that `unattended` does not name (`approval_required`). List in `unattended` each tool the step should call.
- A name in `tools` or `unattended` that the server does not list fails the step when it starts.
- Supported on `chat.completion`, on `agent.run` with a driven CLI (see `agent.run`), and on `harness.run` when every attempt, `fallback` entries included, is `claude` or a local ACP agent outside a container; in a local run, and for `claude` on a worker. Declare it on the step, not in `harness:` defaults or `fallback`. `dagu validate` refuses it on any other provider, and on a remote ACP agent.

An inline entry has `name` (required, a connection-style name, not `dagu`), `url` (required, `http` or `https`, no user information), optional `headers` (string values, at most 16), and `tools` and `unattended` as above. An entry has `connection` or `url`, never both.

```yaml
secrets:
  - name: DOCS_KEY
    provider: env
    key: DOCS_API_KEY
steps:
  - id: research
    action: chat.completion
    with:
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Find the release notes.
      mcp_servers:
        - name: docs
          url: https://docs.example.com/mcp
          headers:
            authorization: Bearer ${DOCS_KEY}
          unattended: [search]
```

- Put a credential in a secret. A literal `url` or header value is stored and shown with the DAG, like a literal `env` value.
- The step resolves `url` and the headers when it starts, each reference once, with no command and no host variable; a reference with no value, such as `${CREDS.missing}`, fails the step. The gateway sends the headers only to `url`, follows no redirect, and removes the header values, each value a secret brought in, and the `url` past its host from what the server returns. A 401 fails the listing, or gives a call `auth_rejected`, with no retry.
- On `agent.run` and `harness.run`, an inline `url` or header cannot refer to a secret, since the CLI would hold it; `dagu validate` refuses it, and a value from any other secret, such as a runtime profile's, fails the step before the CLI starts. Use an `mcp` connection for a server that needs a key there.
- The step's own process lists and calls the server, also on a worker, so an inline-only step needs no coordinator support. `experimental_connections: false` on the host that runs the step turns inline entries off too. Every tool counts as a write tool; list in `unattended` each tool the step should call.

**Skills.** `skills` lists skill names on `chat.completion` (in `with` or the DAG-level `llm` block) and `agent.run`, at most 20 per step. A skill is a folder `skills/<name>/` at the top of the namespace's DAGs directory, which DAG discovery skips. Its `SKILL.md` starts with front matter:

```markdown
---
name: refund-policy
description: Rules for refunding an order and when to ask a manager
---
# Refund policy

Refund an order within 30 days. Ask a manager above 100 euros.
```

With that file at `skills/refund-policy/SKILL.md`, a step names the skill:

```yaml
steps:
  - id: answer
    action: chat.completion
    with:
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: May I get a refund for an order from 40 days ago?
      skills: [refund-policy]
```

- `name` equals the folder name: lowercase letters, digits, and single `-`. `description` is required. Other allowed keys are `license`, `compatibility`, `metadata` (string values only), and `allowed-tools`; any other key refuses the skill.
- Besides `SKILL.md`, the folder may hold only `references/`, `scripts/`, and `assets/`. Symlinks, hidden files other than `.gitkeep`, and non-UTF-8 text in `SKILL.md`, `references/`, or `scripts/` refuse the skill. `dagu validate` reports a missing or refused skill, naming the rule.
- The model of a `chat.completion` step reads a skill with the tools `load_skill` and `read_skill_file`. An `agent.run` step gives the skill folders to a CLI with Folders in the `skills` column of the table above, and those two tools to a CLI with Tools. To a CLI with Working directory, a `harnesses:` entry, or a local ACP agent, it gives a copy of each skill in the step's working directory, and its prompt names each `SKILL.md`, as on `harness.run`. Dagu never runs a script of a skill and never expands `${...}` in it, so keep secrets out.
- Manage skills on the Skills page or through `/skills` of the REST API.
- `harness.run` has a different `with.skills`: entries of `{source, name}` that install skills from GitHub. See `references/harnesses.md`.

The visual editor's form for an AI step (Model, Tools, Skills, and Limits sections) writes these same keys. It shows `params` of a `dags` entry read-only, and it does not edit `mcp_servers` of a `harness.run` step, so set those in YAML.

## chat.completion

Send a prompt to a model and print the reply. `with.prompt` (or `with.messages`) is required; every other `with` key (`provider`, `connection`, `model`, `system`, `dags`, `skills`, `mcp_servers`, `max_tool_iterations`, `max_tools`, `tool_result_max_bytes`, `stream`, `thinking`, `web_search`, `files`, `max_file_chars`) configures the model and replaces the DAG-level `llm` block entirely, except that a step setting neither `provider`, `connection`, nor a model list still takes `llm.connection`, and `llm.model` when it sets no `model`. `with.model` can be a list of `{provider, name}` or `{connection, name}` entries tried in order. See the section above for `connection`, `mcp_servers`, and `skills`. `chat: true` or `ask_user: true` makes it a chat or ask_user step; see Chat Steps, ask_user, And Conversations. Either key also replaces the DAG-level `llm` block, as the keys above do, so set the step's model settings beside it.

`with.dags` offers other DAGs to the model as tools. Each entry has `name` and optional `params`; the tool name is the DAG name with each character outside `[A-Za-z0-9_-]` replaced by `_`, at most 64 characters. The tool's description is the DAG's `description`, and its input schema comes from the DAG's declared params. In `params`, a plain value is a fixed input the model never sees, and `{from_ai: true}` or `{from_ai: {description: ...}}` leaves an input to the model; an input not named stays open to the model. A tool DAG is a DAG of the DAGs directory or of the same file. The older list form `tools: [<dag>, ...]` still works but is deprecated, and `dagu validate` warns about it; do not set both. A fixed input must not reference a secret, since the params of a child run are not masked.

```yaml
params:
  - TICKET: T-1001

steps:
  - id: triage
    action: chat.completion
    with:
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: The order of ticket ${params.TICKET} arrived broken. Refund its 40 euros.
      dags:
        - name: refund
          params:
            TICKET: ${params.TICKET}
            AMOUNT:
              from_ai:
                description: Amount to refund, in euros

---
name: refund
description: Refund an amount on a ticket
params: [TICKET, AMOUNT]
steps:
  - id: refund
    with:
      shell: sh
    run: printf 'refunded %s euros on %s\n' "$AMOUNT" "$TICKET"
```

The model sets `AMOUNT`. Reading it as the quoted shell variable `"$AMOUNT"` keeps its text as data; `${AMOUNT}` would write it into the command.

`max_tools` (default 64) limits the catalog: DAG tools, MCP tools, and `load_skill`/`read_skill_file` together; a larger catalog fails the step. `tool_result_max_bytes` (default 524288) cuts each tool result. The server's `agent_tools` configuration block sets both defaults.

With `provider: openrouter`, `provider_order` lists the upstream providers OpenRouter tries first, such as `[azure/eu]`; a `with.model` entry can set its own. OpenRouter can pass over an endpoint, such as one with a regional surcharge, unless the request names it, so an account limited to zero-data-retention endpoints may need it to reach some models. Other providers refuse `provider_order`. Every `llm` block takes it, including the DAG-level one and `with.llm` of `browser.run` and `computer.run`. A request that carries tools, or forces a tool call, also sets OpenRouter's `provider.require_parameters`, so it reaches only endpoints that support them.

`with.files` gives the model files to read with the prompt: a path or glob pattern, a list of them, or a list an earlier step published, such as the emails `mail.search` found with `save_attachments: true`. PDF, Word (`.docx`), Excel (`.xlsx`) and text files go as text ahead of the prompt, each in a `<file name="…">` block; images go as images, scaled down to fit a model; and a PDF page without text, such as a scan, goes as an image too. Up to 50 MB a file, `max_file_chars` characters of text (1,000,000 by default; set it to what the model's context window holds) and 50 images a step. When the provider refuses the request for its length, the error ends with how many characters the files held, so the work can be split. Read a document into typed values with `output_schema`:

```yaml
steps:
  - id: find
    action: mail.search
    with:
      mailbox: billing@example.com
      unread: true
      has_attachments: true
      save_attachments: true

  - id: read
    action: chat.completion
    depends: find
    with:
      provider: anthropic
      model: claude-sonnet-4-6
      prompt: Read the invoice and give its number, date, and total.
      files: ${steps.find.outputs.messages}
    output_schema:
      type: object
      properties:
        number: {type: string}
        date: {type: string}
        total: {type: number}
      required: [number]
```

Add a step-level `output_schema` when later steps need typed values instead of free text:

```yaml
steps:
  - id: classify
    action: chat.completion
    with:
      provider: openai
      model: gpt-5
      prompt: "Classify this note and extract the amount: ${foreach.item.note}"
    output_schema:
      type: object
      properties:
        category: {type: string, enum: [refund, complaint, question]}
        amount: {type: number}
      required: [category]

  - id: record
    depends: classify
    run: ./record.sh '${steps.classify.outputs.category}' '${steps.classify.outputs.amount}'
```

Structured output behavior:

- The model answers through a forced `respond` tool whose parameters are the schema. A plain-text JSON reply is also accepted.
- Unlisted properties are dropped, the rest is validated, and stdout is one JSON object. Each listed property becomes `${steps.<id>.outputs.<name>}`; references to other names are reported as unknown even for an open schema.
- The schema needs `type: object`, at least one property, and every `required` name listed under `properties`. It cannot be combined with `web_search` or a tool named `respond`.
- An invalid answer gets one correction, then the next `with.model` entry is tried. When none answers, the step fails; the error omits the answer and the step's stderr shows each rejected answer and why.
- Validation checks shape, not truth. For extraction, leave a field out of `required` when the text may not contain it; a required field makes the model invent a value.
- With `dags`, the tool DAGs are offered next to `respond`. Reaching `max_tool_iterations` without an answer fails that model like an unusable answer, so the next `with.model` entry starts over, running the tools again. The answer is never streamed.

## agent.run

Run a coding-agent CLI as one step, with only the tools, skills, and MCP servers the step names. Every `harness.run` provider is an `agent.run` provider. A driven CLI reads none of its own settings, servers, or skills. It runs on a model connection, or for `claude` and `codex` on the sign-in of the CLI on the host. Use `harness.run` to give a CLI its own setup.

```yaml
params:
  - NOTE: The order of customer c-42 arrived broken. They ask for a refund of 40 euros.

steps:
  - id: triage
    action: agent.run
    timeout_sec: 600
    retry_policy: {limit: 3, interval_sec: 60, exit_code: [75]}
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      effort: high
      system: Answer only from the note.
      prompt: |
        Write a two-line summary of this support note to summary.txt,
        then classify it.

        ${params.NOTE}
      max_tool_iterations: 10
      tools:
        builtin:
          write: true
          shell:
            allow: ["wc -l *"]
            deny: ["rm *"]
    output_schema:
      type: object
      additionalProperties: false
      properties:
        category: {type: string, enum: [refund, complaint, question]}
        amount: {type: number, description: "Euros the note asks for, or 0"}
      required: [category, amount]

  - id: report
    depends: [triage]
    env:
      - CATEGORY: ${steps.triage.outputs.category}
      - AMOUNT: ${steps.triage.outputs.amount}
    with:
      shell: sh
    run: printf 'category=%s amount=%s\n' "$CATEGORY" "$AMOUNT"
```

`with` is closed: `provider` and exactly one of `prompt` and `prompt_files` are required, and the other keys are `stdin`, `system`, `connection`, `model`, `effort`, `args`, `fallback`, `dags`, `tools`, `skills`, `mcp_servers`, `max_tool_iterations`, `max_tool_calls`, and `chat`, `ask_user`, and `conversation` for `claude` and `codex` (see Chat Steps, ask_user, And Conversations).

The table of the built-in agent CLIs in the AI Steps section gives the keys that each CLI takes and its built-in tools.

- `provider` is a literal name, as on `harness.run`: a `harnesses:` entry, which wins over a built-in CLI of its name, or a built-in CLI. A CLI that the table of the AI Steps section marks `driven` is driven. One that it marks `text`, and an entry without `protocol`, are text agents whose stdout is the result; on a connection, a failed latest model request fails such an attempt with the gateway's reason even when the CLI exits 0; an entry with `protocol: acp` is an ACP agent whose answer is the result. Text and ACP agents take none of `system`, `dags`, `max_tool_calls`, `tools`, and `max_tool_iterations`, and publish no `tool_calls`; an ACP agent that runs on this host takes `mcp_servers`, and a text agent and a remote ACP agent do not. They take `skills` as `harness.run` does, but a remote ACP agent takes none. A key the provider cannot honor fails validation with `the provider "<name>" lacks <capability>, which <key> needs`.
- The model comes from `connection` and `model`, or from `llm.connection` and `llm.model`. Without one, `claude` and `codex` run on the sign-in that the CLI has on the host for the user that runs Dagu (on a worker, on the worker's host), and nothing else of the user's setup loads. `codex` then needs `model`, cannot take `max_tool_iterations`, and needs the sign-in in `auth.json`, not in the system keychain. In a sandbox, and for every other CLI with a model adapter (each CLI with protocols in the table of the AI Steps section), a step without a connection fails `dagu validate` with `connection_required`. Use a connection for a step on untrusted text: an agent with `shell` can read a sign-in file. Any other provider runs on the CLI's own sign-in and takes none of `connection`, `model`, and `effort`. The AI Steps section lists the protocols and `effort` levels of each CLI.
- A driven CLI runs in an empty folder of the attempt unless `tools.builtin` names a tool; then it runs in the step's working directory. See the AI Steps section above.
- `tools.builtin` picks the CLI's own tools of the table of the AI Steps section; it is the only key of `tools`. `read`, `write`, `edit`, and `search` are each `true`. `shell` takes `allow`, a non-empty list of command prefixes where a final ` *` means any arguments, and an optional `deny` that wins over `allow`. `shell: true` and a `*` pattern are invalid; on `codex`, a pattern with another `*`, a quote, or a backslash fails the attempt. A tool the step does not name has no effect.
- `dags` offers DAGs as tools, as on `chat.completion`, through a local MCP bridge of each attempt; `max_tool_calls` (default 100) caps the calls in one attempt. The agent sets each param that `params` does not fix, as the model does on `chat.completion`. Its steps must be command steps on this host (no container, SSH, `approval`, or sub-DAG), it cannot be `type: agent`, and its child run must stay local (`worker_selector: local` under distributed execution). Put it in the step's file so the DAG runs anywhere. A tool DAG alone in its own file also works, but a worker refuses one it would fetch from the coordinator; only a copy in the worker's own DAGs directory runs there.
- `skills` and `mcp_servers` are as in the AI Steps section; every driven CLI takes both.
- `stdin` follows the prompt after a blank line. `args` reaches the CLI as written, after any subcommand and before the arguments that Dagu builds; Dagu does not check it, so an option there can widen what the agent may do. A remote ACP agent takes no `args`.
- A step that runs again after a failed `repeat: until` check gets the check and the last 8 KiB of its output in the prompt; after a push-back, the feedback and the last 8 KiB of its own earlier output, or `not available`. Do not add them to `prompt` yourself. A conversation step does not get its earlier output again.
- `fallback` lists entries of `provider`, `connection`, `model`, `effort`, and `args`, tried in order after an attempt fails with `auth_required`, `rate_limited`, or `error`, `bridge_unavailable` and `gateway_unavailable` included. Every other key of the step applies to each entry, whose provider must take it; a step of a driven CLI takes only driven entries. An entry repeats the task over what the failed attempt left behind. No entry runs after a stop, a timeout, or a successful agent whose result fails `output_schema`. A chat, `ask_user`, or conversation step takes no `fallback`.
- `max_tool_iterations` caps model turns; on `codex` it needs a connection. Reaching it fails the attempt, as on a `chat.completion` step with `output_schema`; an unstructured `chat.completion` step still succeeds there.
- `output_schema` must be closed: `type: object` with `properties`, `additionalProperties: false` on every object, each `required` name listed, top-level property names of a letter followed by letters, digits, or `_`, and no property named `tool_calls`. It cannot be combined with `stdout.outputs`, object-form `output:`, or an `outputs:` entry of the same name. Each property becomes `${steps.<id>.outputs.<name>}`. A CLI with no schema input gets the schema at the end of its prompt and one correction of a reply that does not match. Without it, the step's stdout is the agent's text reply.
- Every successful attempt of a driven CLI publishes `${steps.<id>.outputs.tool_calls}`, a JSON array of the names of the tools the agent called. A later step can refer to it only when the step has a driven CLI.
- Agent outputs are ordinary step outputs, usable in any field. The agent controls them, so a workflow that acts on one checks it in a later step first. `report` above reads them through `env` as `"$NAME"`, which keeps the text out of the shell command.
- Exit code 77 is `auth_required`, such as a rejected key (`key_rejected`), one waiting for rotation (`reconnect_required`), or a CLI that is not signed in; it is never retried. Exit code 75 means rate limited; retry it with `retry_policy.exit_code: [75]` as above.
- An agent step gets no secret: `secrets` on the step, and a secret reference in `prompt`, `stdin`, `system`, or `args`, fail validation, and a variable whose value holds a secret does not reach the CLI.
- Not allowed: `container` (step or DAG level), an `agent.run` step in a `foreach` body or in a `type: agent` DAG. `goose` does not run on Windows.

The agent runs as the Dagu user and can read Dagu's data directory and any other file that user can read. A DAG tool or later step that runs files the agent changed, such as a test command, runs agent code with the Dagu user's rights and that step's secrets, and so does another run of the same files. Run such a check inside the agent step, or under an isolation of its own, such as a container that sees only a copy of the files.

`agent.run` steps also run on workers, which need the CLI on their `PATH`. The coordinator relays their model requests and MCP calls, so a worker never holds a key.

## harness.run

Invoke external coding-agent CLIs through built-in provider adapters or custom harness definitions.

```yaml
harnesses:
  gemini-custom:
    binary: gemini
    prompt_mode: flag
    prompt_flag: --prompt

harness:
  provider: gemini-custom
  model: gemini-2.5-pro
  fallback:
    - provider: claude
      model: sonnet

steps:
  - id: generate_tests
    action: harness.run
    with:
      prompt: "Write unit tests for the auth module"
      yolo: true
    output: RESULT
```

Set exactly one of `with.prompt` (inline text) or `with.prompt_files` (an ordered array of external prompt files). The resulting prompt is passed to the selected provider according to its built-in adapter or custom harness definition. `with.provider` can be a built-in CLI of the table of the AI Steps section or a top-level `harnesses:` entry. For host subprocess runs, each built-in adapter either pipes `with.stdin` to stdin or folds it into the prompt; see `references/harnesses.md` for the provider table. `with.skills` installs Agent Skills into the step's working directory before each attempt of a supported host-local provider; see `references/harnesses.md`.

Harness behavior:

- Built-in provider adapters and custom providers pass non-reserved `with` keys as CLI flags. Built-in adapters normalize `snake_case` keys to kebab-case flags.
- A non-null custom definition shadows a built-in provider with the same name. Deleting the custom definition exposes the built-in again.
- `fallback` is an ordered list of provider configs. Nested fallback is not supported.
- Provider value references must resolve to a concrete provider string before execution. Unresolved `${...}` provider values fail at runtime.
- With a step-level `output_schema`, Dagu asks the agent for one JSON value of that shape, so the prompt need not describe the format. A reply that does not match gets one correction that does not repeat the task, or none above 64 KiB. When there is still no match, the step fails without a `fallback` attempt. Each listed property becomes `${steps.<id>.outputs.<name>}`. An option that makes the CLI print its own JSON, such as `--output-format json`, turns this off, and stdout must match the schema as it is.
- A harness step is named with `action: harness.run`. A top-level `harness:` config supplies defaults to those steps and does not set the type of any other step, so a step written with `run:`, `exec:`, or `script:` under one stays a local command.

Container support:

- Use root-level `container:` to run compatible harness steps inside the shared DAG-level container.
- Use step-level `container:` when only that step needs a container, or when it needs a different container from the root-level container.
- Step-level `container:` takes precedence for that step.
- The selected provider binary must exist inside the container that runs the step.
- A containerized harness step reads `with.stdin` and a `prompt_mode: stdin` prompt as on the host.
- Do not set `container.name` for step-level image-mode harness steps. Use `container.exec` when the step must run inside an existing container.
- Docker or Podman is selected by the Dagu service process, not by a DAG YAML field.

## Chat Steps, ask_user, And Conversations

A chat step runs an agent turn by turn and waits for a person between turns. `with.chat: true` makes a `chat.completion`, `agent.run`, or `harness.run` step one.

```yaml
steps:
  - id: plan
    action: harness.run
    with:
      provider: claude
      prompt: Propose a fix for issue 42. Change no files yet.
      chat: true
      conversation: main

  - id: implement
    action: harness.run
    depends: [plan]
    with:
      provider: claude
      prompt: Implement the plan that we agreed on.
      conversation: main
```

Turns and waiting:

- The first turn runs on the step's prompt. A successful turn leaves the step `waiting`; its reply is the step's stdout and its outputs are the turn's. Dependents do not start. Once no other step runs, the run waits as for an approval gate and its process exits: no process and no worker slot while it waits.
- A person sends a message (UI **Chat** tab, `POST …/steps/{step}/messages` with `{"message": "..."}`, or `dagu chat send`). It is stored, the run resumes, and the message is the next turn's prompt as written: no `${...}` evaluation, no `with.stdin`, no skills list. Up to 65,536 bytes. A run that still runs other steps takes the message and the end of the chat at once, and the turn runs beside them; an agent DAG takes both only once it waits.
- Ending the chat (`POST …/end-chat`, `dagu chat end`, **End chat**) succeeds the step with its last turn's outputs, or, with `approval:`, leaves it waiting for its approval. Stopping the run ends the wait; a retry of the run continues the conversation.
- `POST` answers `409` while the step does not wait for a message (a turn pending or running, the chat or the run ended) or the run cannot take it now, `400` for a step that is not a chat step or an empty or oversized message, and `404` for a missing run or step. Both `POST`s need permission to run the DAG and are audited.
- `timeout_sec` limits each turn. `retry_policy` applies to a failed turn, and a retry answers the same message. When no retry is left, a turn that answers a person leaves the step `waiting` with the error in place of failing it: send a message to go on, or end the chat with its last reply. A failed first turn fails the step. Dagu never resends a prompt that an ACP agent may have seen, so that chat waits also after its first turn.
- A chat step cannot be in `handler_on` or `foreach.steps`, and cannot set `repeat_policy` or `output_schema`. `chat` is invalid in the DAG-level `llm` block and `harness:` defaults, and in a `fallback` entry.

Approval gate: a chat step may set `approval:`. The gate opens when the chat ends. While the chat waits for a message, approve, reject, and push-back answer `400`; after the end, a message answers `409`. A push-back runs a turn on the step's prompt and the feedback in the same conversation, and the chat waits again. As for any approval step, the DAG cannot set `worker_selector`.

Agent chat steps:

- Providers: `claude` and `codex` in `agent.run`; `claude` only in `harness.run`; and in both an ACP agent of `harnesses:` that supports `session/load`, without `ask_user`, on the server host, not on a worker or in a sandbox. Another provider fails validation and names the supported ones. The next two points are about the CLIs: an ACP agent keeps its own session, which goes on only with the same command or endpoint and working directory.
- Dagu keeps the CLI's session with the root DAG-run in `conversations/` of its run directory. Before a turn it places the files where the CLI reads them; the first turn starts a session and later turns resume it. After every turn it removes them from the CLI's folders, `~/.claude` included. When the run's process or the host dies mid-turn, or a removal fails, the next start of Dagu on that host (`server`, `scheduler`, `worker`, `start-all`, `start`) or the next agent chat turn there removes them; `agent-turns/` of the data directory records what to remove. A host is told by its host name, so a container that keeps `~/.claude` in a volume needs a fixed one.
- A turn whose CLI exits on its own, with success or failure, is kept. A timeout, stop, or kill keeps nothing, and a retry runs from the last kept turn. A turn that wrote no session file, or that would pass the server's `conversations.max_size` (default 256 MiB), keeps nothing and fails.
- Refused in a chat step: `session`, `fallback`; in `harness.run` a session option such as `--resume`, `--continue`, `--session-id`, `--fork-session`, `--no-session-persistence`, or `--worktree`, a short option in `args`, an option value that starts with `-`, `--input-format` other than `text`, and a container; and a variable in `env` such as `CLAUDE_CODE_RESUME_FROM_SESSION`.
- `GET …/messages` and `dagu chat show` serve each kept turn as a user prompt and an assistant reply, masked, with `metadata.step`; never the session files.

`with.ask_user: true` gives the agent the tool `ask_user` (one string argument, `question`) instead. The step waits only after a turn whose agent asked; the question is the reply the person sees, and the answer, sent as a message, is the next turn's prompt. A turn that asked nothing succeeds the step, or opens its approval gate. It takes every rule of a chat step and cannot be set with `chat`. It counts against `max_tools`. In `agent.run` and `harness.run` the CLI reaches it through a per-turn MCP bridge, also without `dags`; a `harness.run` ask_user step runs claude with `--strict-mcp-config` and refuses `--mcp-config`, `--strict-mcp-config`, `--allowed-tools`, `--disallowed-tools`, and `--permission-prompt-tool`.

`with.conversation: <name>` on `agent.run` and `harness.run` continues a named conversation of the root DAG-run:

- The name is 1 to 64 letters, digits, `_`, `.`, or `-`, with no reference. A sub DAG-run that names it continues the root's. Two root runs never share one. A chat step without it has a conversation of its own.
- Without `chat` or `ask_user`, the step runs one turn from the last kept turn; `output_schema` and `repeat_policy` stay valid. A retry repeats the prompt from the last kept turn, so make such a step safe to repeat.
- The steps of one conversation use one provider (`agent.run` and `harness.run` may mix) and must be ordered by `depends` or output references, so no two can run at once. Both are validation errors. A turn that meets an active turn of another DAG-run waits for it, in no promised order; the wait counts toward `timeout_sec`, and a step that times out then names the conversation.
- `conversation` is invalid in `chat.completion`, DAG-level `harness:` defaults, a `fallback` entry, `handler_on`, and `foreach.steps`, and takes every provider rule of an agent chat step.

Workers: a DAG-run with a chat, ask_user, or conversation step, of `chat.completion` too, goes only to a worker that reports chat support; otherwise it waits with `NoMatchingWorker` or fails with `no worker runs chat steps: upgrade the matching workers`. The conversation stays on the coordinator's host, and each turn on a worker downloads it and uploads what it appended. Each turn may run on a different worker.

Limits:

- Workspace edits of a turn on one worker do not reach a turn on another.
- A secret that only a sub DAG declares is not masked in other DAG-runs' turns of the same conversation.
- Do not downgrade while a chat or ask_user step waits. 2.31.1 accepts a message or an end for an `agent.run` or `harness.run` chat step but does not continue its conversation. No older binary can answer an ask_user step, and an older binary lets a person approve an ask_user step's gate without an answer.
- An older binary refuses the keys at load in `agent.run`, in `chat.completion` (2.31.1 accepts `chat` there), and, from 2.31.0, in `harness.run` with `args`. Any other `harness.run` step passes them to claude as options, which fail at run time.

## browser.extract / browser.run

Automate a website in a local Chrome with natural-language operations. The model comes from the DAG-level `llm` block, or `with.llm`, which replaces it entirely; use a model that follows tool-call schemas reliably. Chrome or Chromium must be installed on the host that runs the step (`browser.executable` or `CHROME_PATH` selects it). Of the container images, only `ghcr.io/dagucloud/dagu:dev` includes Chromium, on amd64 and arm64; run it with `deploy/docker/browser/compose.yaml` (`docker compose up -d`), which applies the bundled seccomp profile so the browser sandbox can start, and a 1 GB `/dev/shm`. The profile applies to every process in the container and lets DAG steps call `clone`, `setns`, and `unshare` without argument filters, so use it only when the container's DAG steps are trusted.

```yaml
secrets:
  - name: VENDOR_USER
    provider: env
    key: VENDOR_USER
  - name: VENDOR_PASSWORD
    provider: env
    key: VENDOR_PASSWORD

llm:
  provider: anthropic
  model: claude-sonnet-5

steps:
  - id: invoice
    action: browser.run
    with:
      url: https://portal.example.com/billing
      browser:
        profile: vendor
        # Every host the site loads from, including CDNs and sign-in pages.
        allowed_domains: ["*.example.com"]
      variables:
        user: ${VENDOR_USER}
        password: ${VENDOR_PASSWORD}
      do:
        - act: Type %user% into the email field
          when: {selector: "form#login"}
        - act: Type %password% into the password field
          when: {selector: "form#login"}
        - act: Click the Sign in button
          when: {selector: "form#login"}
        - expect: {text: Invoices}
        - extract:
            instruction: The latest invoice
            schema:
              type: object
              properties:
                invoice_number: {type: string}
        - act: Download the latest invoice PDF

  - id: book
    depends: invoice
    run: ./book.sh "${steps.invoice.outputs.invoice_number}"
```

Browser behavior:

- Before writing a browser step for a page you have not seen, work the page in a browser session (`dagu browser session`, see `references/cli.md`) with the same operations, looking at its outline after each, instead of guessing at its fields, buttons, or addresses. Export what worked: the step comes out with its acts recorded, so its first run replays them. With `browser.profile`, sign-in operations run only while the site asks for them, so guard them with `when: {selector: ...}` on the sign-in form.
- Split a task of several stages (sign in, search, collect) into one browser step per stage, each with the same `browser.share: <name>` and `depends` on the stage before it, since the shared name only makes the steps take turns and orders nothing. The steps use one browser in turn: each starts on the page the step before left, signed in, session cookies included, and a step without `url` continues there. A failed stage reruns alone, and the others keep their replays. Give the steps the same `headless`, `executable`, `viewport`, `proxy`, `profile`, `client_certificates`, and `write_gate`. The browser closes when the run ends, also when the run waits for a person between the steps, so add `browser.profile` for a sign-in that should last across runs.
- To work through many records faster, run them in several browsers at once: give the `foreach` a `max_concurrent`, and its browser steps `browser: {share: <name>, share_scope: lane}`. Each of the `max_concurrent` lanes keeps one browser open from item to item, so without `share_scope: lane` the items take turns at one. Record the steps on one item first and run the batch with `ai: never`; each lane signs in for itself, and `profile` is refused.
- Each `do` item sets exactly one of `goto`, `act`, `upload`, `extract`, `expect`, `wait` (`selector` or `duration`), `screenshot`, or `ask`, plus optional `when` (skip unless it holds) and `timeout`.
- An `act` performs one action: "Sign in with %user% and %password%" types into one field and stops. Write one act per field and one for the button. A dropdown that is not a native `<select>` takes two acts: one opens it, the next picks the option.
- `upload: {files, into}` gives local files to a file input; an `act` cannot. `files` is a path or glob pattern relative to the step's working directory, a list of them, or an earlier step's output holding a JSON list of paths, of objects with a `path`, or of `mail.search` emails, whose attachments saved with `save_attachments: true` are uploaded. Each file is at most 50 MB. `into` names the file input, or the button or drop area that opens the file picker, in plain words; the model finds it once and later runs replay it like an act. Leave `into` out when the page has one file input; no model is asked then. The element gets the files directly when it is or holds one file input; otherwise Dagu clicks it and hands the files to the file picker it opens, which never shows; when none opens, the file input nearest it gets them. A file input that takes one file fails when given several. The model never sees the files. Follow an upload with an `expect` for what the site shows once it has the files, such as `{text: "Uploaded", within: 1m}`.
- `expect` and `when` take a statement the model judges, or a fixed check `{text}`, `{selector}`, or `{url}` that reads the page without a model call. Text and selector checks, and `wait: {selector}`, cover the frames the page shows from its own origin, and a selector matches inside open shadow roots too; `wait` also takes a selector that hops into frames with `>>`, or an XPath, as written. Prefer fixed checks for monitoring; they give the same result on every run. A fixed `when` reads the page once; add `within: 10s` when the page may still be loading. A `{text}` check folds full-width characters to half-width and collapses whitespace on both sides, as a computer check does, so `ABC123` finds a page showing `ＡＢＣ１２３`.
- Declare secrets under `secrets:`, pass them in `variables`, and reference them as `%name%`. The browser gets the value, the model only the name. An instruction containing a declared secret value (4+ characters) fails the step; do not write `${SECRET}` inside an instruction. A `%name%` that is not a variable or an earlier `ask.as` fails validation.
- Model requests carry the instruction, the page's elements and visible text, and the extract schema; never variable values, typed field text, or screenshots. Declared secrets shown on the page are masked; plain variables are not.
- "the model (...) answered that no element on the page matches the instruction" means the model chose no element. If the failure screenshot shows the element, the model answers that way for every request (for example `google/gemini-2.5-flash` via OpenRouter); switch models. Otherwise fix the instruction.
- The top-level properties of each `extract` schema become `${steps.<id>.outputs.<name>}`. The same property in two extracts is a validation error.
- A list whose pages a Next button turns is read in one `extract` with `pages: {next: "Click the Next page button"}`: it extracts each page, clicks `next`, and collects the items of the schema's top-level array properties from every page in order, ending where nothing is left to click, the page stops changing (`within`, default `10s`), or `max` pages (default 20). Never write a step or an operation per page. The click is recorded once and replayed on the later pages and runs. A list whose pages have addresses can instead be read by collecting the addresses and running one step per address with `foreach`.
- An answer that breaks the `extract` schema gets one correction, then the next `with.model` entry is tried. When a page may have nothing to find, use a list the model can leave empty, or allow null with `type: [string, "null"]`; a required string has no way to say "nothing". An extract whose values are all null or empty completes: the step log warns `extract found nothing on <url>`, and the page is saved as `NN-found-nothing.png` unless `screenshots` is `never`. List rows whose fields are all null or empty are dropped from the output, so a list can end up shorter than its `minItems`.
- A field that should hold the address a link points to needs `format: uri`, as in `link: {type: string, format: uri}`, and a place in `required`. Without the format the model returns the link's element id, such as `0-11` or `[0-11]`, and the step still succeeds; without `required` some models leave the field out. `dagu validate` warns about a string field named like an address (`url`, `link`, `href`, `detail_url`, ...) that has no `format: uri`.
- The `act` and `upload` operations of a step that succeeded are replayed on later runs on the same host without a model call; `extract` and model-judged conditions still call the model. A replay acts only on an element with the role and name it recorded, in the same row text when the page repeats it (such as a Delete button per row), and on a select offering the recorded option, or else asks the model again. A recording whose actions never use a variable the instruction names, as when the page already showed the value, replays only where that variable has the value it had then; another value asks the model, and fails under `never`. Unnamed elements are told apart by role only, so follow important acts with an `expect`: when a later operation fails on the page, the step's replays are dropped and the next run asks the model again.
- `with.ai` chooses how much the model decides for `act` and for `upload` with `into`, and `ai` on an `act` or an `upload` replaces it for that operation. `on_miss` (default): replay the recording, and let the model act and repair it when a replay fails. `every_run`: the model acts every run; a successful one still records. `never`: replay only; with no recording on the host, or a replay that fails, the step fails and says why, and the recording is kept for a run under `on_miss` to repair. A step whose operations never call the model needs no `llm`. An `extract` and a statement `expect` or `when` need the model, so a step-level `never` refuses them; fixed checks and an `upload` without `into` are allowed. `cache: false` means `every_run`; set `ai` or `cache`, not both. To run a step with no model, record it under `on_miss` first (or export a browser session), then set `ai: never`.
- The browser runtime applies `allowed_domains` to the page's HTTP(S) requests, so list CDN and sign-in hosts too; WebSockets are not covered. `example.com` matches only that host; `*.example.com` matches its subdomains. Dagu also fails the step when the page URL leaves the list. Blocked requests are counted per host in the timeline and appended to a failed step's error, so a missing CDN or sign-in host shows up there.
- For a site that requires a TLS client certificate, set `browser.client_certificates`: entries with `hosts` (a host, `*.example.com`, or `*`) and `pfx_file` with `passphrase: ${CERT_PASSPHRASE}` from a declared secret, or `cert_file` and `key_file` in PEM. The host setting `browser.client_certificates` in the Dagu config applies to every browser on that host, after the step's. Dagu presents the certificate through a local proxy, so the OS never asks for its password. While certificates are presented, other HTTPS requests go through the proxy too, presenting none, so a site that asks for one fails at once with "<host> asks for a TLS client certificate, and none is configured for it" instead of hanging on a system prompt; the host setting `browser.guard_client_certificates` turns that off. Requests follow the OS proxy settings. A rejected certificate fails with the site's reason, and a timed-out operation names the connections still waiting.
- `ask: {prompt, as}` puts the step in Waiting until someone answers in the Web UI; the answer becomes `%<as>%`. Answers are stored in run history, so use it for short-lived codes. On Windows, where the browser cannot outlive the step process, an `ask` cannot run: one without a `when` fails the step before a browser starts, and one guarded by `when` fails only if it runs; the error names the alternative, `dagu browser session open <url> --headed --profile <name>`, which signs the profile in once in a headed session. Each namespace has its own profiles, so the session needs the DAG's namespace in `--namespace`, which the error names, or leaves as `<namespace>` for a run on a worker.
- Downloads started by an act or goto are saved under `browser/<step id>/downloads/` in the run artifacts and awaited, up to the longest act or goto timeout, before the step ends. Every browser step publishes `${steps.<id>.outputs.downloads}`, a JSON array of the absolute paths of the files it saved in the order they finished (empty when none), so pass that to a later `run`, an `upload`'s `files`, or `chat.completion` `files` instead of rebuilding the path; an extract property may not be named `downloads`. Screenshots are saved on failure, and when an extract finds nothing, by default (`screenshots: final` also keeps one of a successful end). Artifacts are not masked.
- JavaScript dialogs are answered automatically and listed in the timeline: `alert` and `beforeunload` are accepted, a `prompt` gets its default text, and a `confirm` gets what `browser.on_confirm` says. `accept` (default) agrees, so an act that raises "Are you sure?" goes through; `dismiss` cancels it; `fail` cancels it and fails the operation with the dialog's message, so a confirm the workflow did not expect stops the step instead of being agreed to.
- Where the browser sandbox cannot start, the host setting `browser.sandbox: false` or `DAGU_BROWSER_SANDBOX=false` turns it off for every browser step; a compromised page then runs with the Dagu process's permissions, so prefer the seccomp profile. DAGs cannot change it. With the sandbox on, a browser step fails when `CI` is set or Dagu runs as root on Linux, because the browser would run without the sandbox there; set `DAGU_BROWSER_SANDBOX=false` to allow it.
- The host setting `browser.max_open` (or `DAGU_BROWSER_MAX_OPEN`) bounds the browsers open at once on the host, across steps, DAG runs, and browser sessions, and across Dagu instances with data directories of their own, which count together in `browser.slots_dir` (default `dagu/browser-slots` in the user's cache directory); a browser past it waits for one to close within the step's timeout. Each browser holds a Chromium process, so set it where memory is tight; `0`, the default, sets no limit.
- Profiles and the replay cache live on the host that runs the step. Pin such steps with `worker_selector` in distributed mode.
- A browser without a window (`headless: true`, the default) sends the user agent the same Chrome sends with one and reports a desktop-sized screen, so showing the window does not change how a site sees the step. A page the site refused, with a bot check such as Cloudflare's or a 403 or 429, is logged as `page refused` and fails the `act`, `upload`, `expect`, or `extract` that would run on it, with the refusal as its error, unless a `when` on it holds (an `extract` never runs there); a `goto`, `wait`, `screenshot`, or `ask` runs, and a step that ends on a refused page fails. A step that fails there for another reason names the refusal at the end of its error; a bot check that passes on its own is waited out for up to 10 seconds.
- After a site redesign, clear recorded acts with `dagu browser cache clear <dag> [--step <id>]` on that host instead of editing the instruction or setting `cache: false`.

## computer.extract / computer.run

Automate desktop applications, such as an ERP client or a legacy Windows program, on the desktop of a macOS, Windows, or Linux worker. The model looks at screenshots and clicks and types; it comes from the DAG-level `llm` block, or `with.llm`, which replaces it entirely. `anthropic`, `openai`, and `gemini` models use their native computer-use tools when they support them (Claude Opus 4.8 or Sonnet 5 and later, Gemini 3.5 and later); other providers, older models, or `mode: generic` use plain function tools with any tool-calling vision model. In generic mode a turn on a window whose elements are read in full goes with the element list alone, the model typing into fields and pressing controls by id, and the model asks for a screenshot when the list is not enough.

The Dagu process that runs the step must run in a logged-in user session: on Windows not as a service, with the screen unlocked, and with a Remote Desktop or child session kept connected so its display draws; on macOS with Screen Recording and Accessibility granted to the app that starts Dagu; on Linux on an X display with a window manager and a D-Bus session. A Linux display may be a virtual one, so a host can run many desktops side by side, one worker on each: `xvfb-run -s "-screen 0 1280x800x24" dbus-run-session -- sh -c 'openbox & exec dagu worker'`. Install `at-spi2-core` there, and start Chromium and Electron applications with `--force-renderer-accessibility`, or their elements cannot be read. Run `dagu computer check` on the host to verify. Route computer DAGs to such workers with a DAG-level `worker_selector`, or route one run with `workerSelector` on the start and enqueue API requests (`--worker-label` on `dagu start` and `dagu enqueue`); other systems fail the step.

```yaml
secrets:
  - name: ERP_PASSWORD
    provider: env
    key: ERP_PASSWORD

params:
  INVOICE_ID: INV-0001

llm:
  provider: anthropic
  model: claude-opus-5

worker_selector:
  desktop: finance

steps:
  - id: post
    action: computer.run
    with:
      variables:
        password: ${ERP_PASSWORD}
      do:
        - launch: C:\Program Files\ERP\client.exe
        - act: Log in as clerk with password %password%
        - act: Open the invoice entry form and post invoice ${params.INVOICE_ID}
        - expect: {statement: A document number is shown, within: 30s}
        - extract:
            instruction: The document number in the status bar
            schema:
              type: object
              properties:
                document_number: {type: string}

  - id: record
    depends: post
    run: echo "${steps.post.outputs.document_number}"
```

Computer behavior:

- Each `do` item sets exactly one of `launch` (a command, or `{command, args}`; on macOS use `{command: open, args: [-a, TextEdit]}`), `act`, `extract`, `expect`, `wait` (a duration), `screenshot`, `outline`, or `ask`, plus optional `when` and `timeout` (default 5m).
- A `launch` waits, up to 5 seconds or its `timeout` if shorter, until what it opened is in front (a window of the app `open -a` (by name or path) or a Windows `.exe` names, or any new window), so the next operation maximizes and reads that window rather than the one in front before. The app it names, or the one a launch naming none brought forward, becomes the one the step works in, which comes back after a person brings another app forward. The app a launch names is the one the step works in even when nothing comes forward in time or another app's window comes forward first, so the windows other apps had open are not operated; name the app as the system names its windows, and follow a launch of a slow app with an exact `expect: {window: ...}` that waits for it. A launch that names no app and brings nothing forward goes on with whatever is in front.
- An `act` is a whole task: the model acts until it reports the task done, up to `max_actions` actions (default 50). It fails when the model reports it cannot finish.
- A combo box or pop-up is set to an option by name through the control itself, by the model (generic mode's `choose_option` tool) and by a pinned `choose` step alike: nothing when it shows the option already, else opening it and pressing the option, typing the option into it once it holds the keyboard focus (never Enter), or stepping down its list, each checked by what the control then shows. A control or option `with.refuse` names is not chosen. A choice is recorded with its option as a placeholder when it is a variable's value, so a loop's replay chooses each row's own.
- `expect` and `when` take a statement the model judges against a screenshot, or an exact check that reads the window's elements without a model: `{text}` (the name or value of a visible element contains it), `{element: {role, name | id | near, in, nth}}` (the selector matches exactly one element; several is a miss), or `{window}` (the title of the window read contains it; `*` wildcards). An exact check reads a window of the app its selector names or the step works in, where that window is, and the window in front only while the step works in no app yet. `{statement, within: 30s}` rechecks a false statement until it holds; an exact `expect` keeps looking until `within` or the operation timeout, and an exact `when` keeps looking for two seconds unless `within` is set. Prefer exact checks for steps that repeat; they give the same result on every run, need no model, and work under `ai: never`. `%name%` placeholders in an exact check are replaced from variables and ask answers. Exact checks need macOS, through the Accessibility permission a step already has, or 64-bit Windows.
- Declare secrets under `secrets:`, pass them in `variables`, and reference them as `%name%`. The model sees only the placeholder, which is replaced when typed. `with.visible` lists variables whose values are not secret and the model may see, such as an item a row chooses from a list: the model is told what each stands for, an element it chose by that value is recorded by the placeholder, so the next row chooses its own, and a visible value that holds a declared secret's value, however short, fails the step. Typed values can appear in later screenshots sent to the model and saved as artifacts. An instruction containing a declared secret value (4+ characters) fails the step.
- The top-level properties of each `extract` schema become `${steps.<id>.outputs.<name>}`.
- `outline: <name>` (a name starting with a letter) reads the window of the app the step works in, or the window in front while it works in none, with no model and takes no screenshot itself (the step's `screenshots` policy still captures its end or failure; `never` turns that off), and publishes its elements as text under `${steps.<id>.outputs.<name>}`: a header line with the window's role, title, and app, then one line per element, indented under the element that contains it, with its role, accessible name, and any `label`, `value`, and `id` that differ from the name, and `disabled` for a grayed-out element. Elements that show nothing and that a person does not act on, such as an unnamed group, are left out, while an unnamed field or button stays for a `near` selector to name; a window with more than 400 elements lists the first 400 and says so. Use it to learn an application's buttons, fields, and labels before writing acts, exact checks, and pinned selectors. Declared secrets in the text are masked. Once the step works in an app (one an act or a passing exact check found), an outline reads only that app's windows, where they are, and it fails rather than read another app's window, or one of an app the system does not name, without a failure screenshot of it. It needs macOS or 64-bit Windows, and fails on a window the step never operates.
- `with.ai` chooses how much the model decides, and `ai` on an `act` or an `extract` replaces it for that operation. `on_miss` (default): the acts of a step that succeeded are replayed on later runs on the same host without a model while every screen still matches what the model saw; when a screen differs, the model continues from there, told what the replay already carried out, and repairs the recording. `every_run`: the model decides every run; a successful act still records. `never`: replay only; when the screen differs or there is no recording on the host, the step fails and says why, and the recording is kept for a run under `on_miss` to repair. A step whose operations never call the model needs no `llm`. A statement `expect` or `when` needs the model, so a step-level `never` refuses it; exact checks are allowed. An `extract` binds each field it reads, a scalar to its element and a table to its grid, so under `never` it reads the bound elements with no model and fails only when a field's element or a column header is missing; an `extract` under `never` whose schema lists a plain object or a free array, which need the model, fails validation. `cache: false` means `every_run`; set `ai` or `cache`, not both. When a later operation fails, the step's replays are dropped and the next run asks the model again. Clear recordings with `dagu computer cache clear <dag> [--step <id>]`.
- A recording keeps the element each action landed on beside its pixels, so a replay finds the button or field where it is now: a moved window, another display, or a screen showing other data still replays, and the model is asked only when an element is missing. An element named by a variable's value is recorded as `%name%`, so one recording serves every row of a loop. A recording that never types, chooses, or finds an element by a variable its instruction names, as one made on a row whose field already showed the value, replays only where that variable has the value it had then; a row with another value is worked by the model, which records afresh, and under `never` the act fails. So name in an instruction only the variables its actions use. `with.find_within` (default `10s`; `act.find_within` for one act; `0` looks once) is how long a replayed action waits for its element before it counts as a miss. Names and labels are compared after folding full-width characters and whitespace, and without a label's trailing colon. `with.input: direct` (or `act.input`) has a replayed element act itself through its automation pattern instead of the pointer and keys: a click invokes a button, toggles a checkbox, selects a list item, or opens a combo box, and a typing sets the field's value at once when the recording showed the typed text became the value; an element without the pattern replays on the screen, and an application that reacts to each key or to the pointer alone sees nothing, so `screen` stays the default. A click the model carried out through the element itself, as it does on a button, replays the same way under either input; a click the model aims at a combo box lands on it as a person's click does, so one that takes typing gets the caret.
- A turn the model ran on the screen, rather than through an element, is recorded on the application window its first click landed on, or the window with the keyboard focus for a turn that only types. A replay compares only that window and clicks relative to its corner, so a window that moved, or a change elsewhere on the screen such as another window, a notification, or the clock, still replays; a window of another size is a miss. Where the system names no window, the replay compares the whole display, which then needs the size it was recorded on.
- `with.maximize` (default `true`; `act.maximize` or `extract.maximize` for one operation) maximizes the window in front before an operation that holds the desktop looks at the screen and whenever a new window comes to the front during an act, so the application is operated at one size every run, the model reads larger text, and recordings replay. On macOS the window fills the screen between the menu bar and the Dock, not full screen, and a window on another display moves to the main display. A dialog, a window of fixed size, and a window already maximized are left as they are, and each window is maximized at most once per run, so one a person resizes stays as they left it. A step never operates or maximizes the windows of applications named in the `DAGU_DESKTOP_PROTECTED_APPS` environment variable (executable names separated by commas), such as the app a person starts automation from, nor windows whose title matches one named in `DAGU_DESKTOP_PROTECTED_TITLES` (separated by commas), such as that app's pages in a browser.
- A successful `extract` binds each scalar field (`string`, `number`, `integer`) to the element its value was read from, when exactly one element in the window gives that value and the model read it from an element, not the screen. A later run reads the bound element and converts its value to the field's type (a string trimmed, a number without grouping or currency, full-width digits folded), so `on_miss` reads it with no model and asks the model only when a field's element is missing, and `never` reads it alone. A boolean field binds to a checkbox's state. A table field, an array of objects of scalars, binds to a grid, table, or list: the model names the container and each column's header, and a later run reads every row by header (up to `with.max_rows`, default 10000; `extract.max_rows` for one extract), so a moved column still reads and a missing header is a miss.
- A learned step can be pinned into the step itself so every device of a system runs it with no first-time learning: an `act` takes `recorded` and an `extract` takes `fields`, keyed by system (`windows`, `macos`, or `linux`). `recorded` lists steps, each one of `click`/`double_click`/`right_click` (a selector), `type` (`{into, text}`), `key` (a chord like `ctrl+s`, with an optional `focus` selector to focus first), `scroll` (`{on, dy}`), `choose` (`{from: <combo box or pop-up>, option: <text>}`), or `wait`; a device of the matching system runs them ahead of its own recording, under `never` failing on a miss and under `on_miss` letting the model finish. `fields` maps each output to a selector, or to `{container, columns}` for a table, read with no model. Pins travel with the step; the per-device cache does not. `dagu computer cache show <dag> --step <id>` prints a device's recordings in this form to copy into the step.
- Once a step works in an app (one it launches, the one the run's previous step worked in, or one an exact check or a replay finds in front), it never operates the windows other apps had on the screen when it began, which are the person's, their menus and status items and the Dock or taskbar included: a click or key that would reach one fails with the reason, naming the app to work in, and when one comes forward with nobody at the desktop the step brings its own app back before the model looks. A window that opens while the step runs, such as a save panel or a page a link opens, is the step's to work in. To work in an app that is already open, launch it by name, which brings it forward.
- Each operation's timeline event carries `via` (`element` for a replay or extract read by the window's elements, `screen` for a replay by pixels, `model` for a model request, `exact` for an exact check), `durationMs`, and `tokens`.
- When a model provider asks for confirmation before sensitive actions, the step fails unless `on_confirmation: allow`. Put an `ask` before such an act instead.
- `with.refuse` lists words the step never presses an element named with, such as `[保存, Save, Submit]` to keep a run from pressing the buttons that save or send. It limits presses only, not a read-only mode: the step still types into fields and sends other keys. A click on such an element or on what it holds, such as its label, whether the model aims it or a replay does, fails with the reason, as do a button press with the pointer on one, a drag that starts on one, and Enter, pressed, held, typed as a line break, or held with a click, while one is in the window in front, since Enter may press it as the default button. A Latin word matches a whole word, ignoring case and character width; any other word matches wherever a name holds it. A host that cannot read elements cannot tell what a click lands on, so the words hold only where elements are read.
- `ask: {prompt, as}` puts the step in Waiting and leaves the desktop as it is; the answer becomes `%<as>%` and the step resumes at the next operation.
- One computer step at a time holds a user's desktop, across Dagu processes with different data directories; others wait. A step holds it only from the look its input is based on to the end of that operation: a launch, a model-driven act, a replayed click, key, or typing, a model-read extract, a statement check, a screenshot, and focusing an element, bringing a window forward, or restoring a minimized one. Element patterns under `input: direct`, exact checks, extracts read from bindings, outlines, and waits run without it, beside a person and beside steps working other apps, in the step's app's window wherever it is, and wait for no person. A model-driven act starts without it too, once the step works in an app whose window is open: the model sees only that app's windows, and elements it names by id act where the window is; the act takes the desktop, after the person pauses, for its first action at a screen position, with keys, choosing an option, focusing a field, or on an element with no pattern, and holds it until the act ends. On macOS the act's left clicks and double clicks inside its window, typing, keys without the command key, and focusing a field go to the window where it is instead, moving neither the pointer nor the app in front, and take the desktop only when the window cannot take them there. Two steps working the same app take turns; the one that waits logs an `app` event. While a step holds the desktop, the display stays awake. A step that starts on a locked screen, or while nobody is logged in, waits for it to be unlocked, up to its timeout or 24 hours; a screen that locks while a step runs fails it. Screenshots are saved under `computer/<step id>/` in the run artifacts on failure by default and are not masked.
- A step that fails in an operation where the application did not confirm an element's action, such as a press that got no answer in time, is not run again by the step's `retry_policy` or `repeat_policy`: the action may have taken effect, and a second attempt could do it twice. The error names the element; check the application before rerunning. The protection ends if that operation completes normally; if the step fails unsettled, a DAG-level `retry_policy` skips the run too until a manual retry runs the step again. A `call`, `parallel`, or `nodes` step whose child run failed that way fails unsettled too, so its run is not retried automatically either.
- `with.screen: ask` makes a step ask before it takes the pointer, the keyboard, and the window in front (default `when_away`: it takes them once the desktop has been idle for `with.idle`). The first operation that needs them puts the step in Waiting with a `computer.screen` permission; allowing it resumes the step at that operation, and refusing it fails the step. A model-driven act that already pressed elements in its window goes on from there and does not repeat them. Any other operation in which an element already acted, such as a replay under `input: direct` on macOS that then needs a click, cannot start over, so it takes them after the idle wait without asking. Work that needs no desktop, such as element patterns on macOS, checks, and reads, runs without asking.
- Before sending input, a step waits until nobody has touched the desktop for `with.idle` (default `5s`). Actions the model chose on a screen a person has since used are not run; the act brings back the application it was working in, never maximizes the window the person left in front, and the model gets the new screen instead. `idle: 0` turns this off, for example on a dedicated host.
- While a step runs on the console, a mark shows a person at the desktop where each action lands, just before it acts: a frame around the element the step presses, toggles, selects, opens, sets, or focuses through the element itself, a square around the point of a click, scroll, or move, a frame from one end of a drag to the other, and for typing and keys a frame around the field the step focused, or else around the window that takes them. Each mark is labelled with the step's name and the action, never the text typed, in a color of the step's own. A mark takes no focus or input, never moves the pointer, and lets clicks through; Windows and macOS leave it out of every screenshot the step takes, so neither the model nor a replay sees it. `with.marks: false` shows none; a remote session shows none unless `with.marks: true`.

## router.route

Conditional routing based on expression value. Routes reference existing step IDs.

```yaml
steps:
  - id: check_status
    run: "curl -s -o /dev/null -w '%{http_code}' https://example.com"
    output: STATUS

  - id: route
    action: router.route
    with:
      value: ${env.STATUS}
      routes:
        "200":
          - handle_ok
        "re:5\\d{2}":
          - handle_error
          - send_alert
    depends: [check_status]

  - id: handle_ok
    run: echo "success"

  - id: handle_error
    run: echo "server error occurred"

  - id: send_alert
    run: echo "alerting on-call"
```

Every pattern is matched on its own, not first-match-wins: the targets of each matching pattern run, and a value that matches nothing skips every target while the run still succeeds.
A step listed under several routes runs once when any of their patterns matches.
