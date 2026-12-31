# Sandboxed Steps

A sandbox is a Linux environment on the host that runs the DAG, with its own files, processes, and network. Of the host's files, a command in it sees and changes only the working directory and the run folders of its own step. A process that the command leaves running, such as a daemon, can keep a folder or file of them that it holds, such as its working directory, until the sandbox stops, with what the host adds there later. A program of another step in the same sandbox reaches them through the command's processes, also after the command ends, so steps that must not reach each other's folders need different sandboxes. A coding agent can run any command in it without asking. Dagu never runs a sandboxed step on the host instead: a host that cannot start a sandbox fails the step and says what it lacks.

Sandboxes are in beta: the field `sandbox` and the commands of `dagu sandbox` can still change.

## Write One

```yaml
working_dir: ~/src/shop
secrets:
  - name: CODEX_API_KEY
    provider: env
    key: CODEX_API_KEY
sandbox: { name: dev }   # the default of every run and harness.run step
steps:
  - id: fix
    secrets: [CODEX_API_KEY]
    action: harness.run
    with:
      provider: codex
      prompt: Fix the failing tests.
  - id: test
    depends: fix
    run: npm ci && npm test
  - id: report
    depends: test
    sandbox: false                       # runs on the host
    run: uptime
```

`sandbox` on a DAG or a step takes an object, `true` (an object without keys), the name of a sandbox that an object in the same DAG describes, or, on a step only, `false`. A step's own `sandbox` replaces the DAG's whole.

| Key | Default | Meaning |
| --- | --- | --- |
| `image` | The default of the host, `node:26` unless set, with Node.js, Python, git, and a C compiler | The OCI image of the sandbox's files. No container runtime is needed |
| `name` | None | Steps of every DAG of the namespace that give the name share the sandbox |
| `setup` | None | A script that [installs tools](#install-tools) in the sandbox once |
| `network` | Every public address | The only destinations that it reaches |
| `exclude` | `[node_modules, .venv]` on macOS, none on Linux | Folders of the working directory that the sandbox keeps apart from the host's |
| `cpus` | The default of the host, `2` unless set | CPUs that it can use |
| `memory` | The default of the host, `4GiB` unless set | Memory, at least `64MiB` |
| `disk` | The default of the host, `20GiB` unless set | Space for what it writes outside the working directory |

- A name has 1 to 63 lowercase letters, digits, and `-`, and starts with a letter or a digit. `image` and `name` take `${...}` references; the other keys are literal.
- An entry of `exclude` without a slash, such as `node_modules`, names each folder of that name at any depth of the working directory, and the one at its top; `node_modules` also the one beside each `pnpm-workspace.yaml` and each `package.json` that declares dependencies or workspaces, as at the root and in each package of a workspace. Dagu makes the top one, and those beside such files, on the host when missing, and fails the step when one is a file or a symbolic link. A command can empty an excluded folder. On macOS, a command that runs as root can also remove one, or a folder that holds one, as `rm -rf node_modules` and `git worktree remove` do, unless the host's folder there holds files, which then stay; on Linux, it cannot. Once the host's folder that holds an excluded path is gone, the sandbox deletes its own as it starts next. An entry with a slash, such as `./node_modules` or `web/build`, names that folder only, and needs no look through the working directory before each command. The sandbox has its own, empty at first, at each one; the host keeps its own, so a Mac and the sandbox each install programs for their own system. A checked-in `node_modules`, such as test fixtures, looks empty in the sandbox: list `./node_modules` instead.
- Run `dagu validate` after adding `sandbox`: it names each step that cannot have one, but not the steps that the DAG's `sandbox` leaves out (below).
- The visual editor gives a new `harness.run` step a sandbox named after the DAG, such as `sandbox: { name: daily-report }` in the DAG `Daily_Report`, or the name alone where another part of the DAG describes it with other settings, when the step can have one, Dagu can add the program of each of its providers to the sandbox, the DAG has no `sandbox`, and a host where its runs go can run one. Otherwise it writes no field, and the step takes the DAG's `sandbox` or runs on the host.

## Which Sandbox A Step Uses

- With a `name`, a step uses the sandbox of that name. It stops after one idle minute and keeps its files, installed tools included, across steps, runs, and stops. Dagu never deletes it by itself, unless the host sets `sandbox.keep_unused`: then once no step and no shell used it for that long, as a sandbox of the host starts or stops.
- Without a `name`, a step uses a sandbox of its run, which Dagu deletes when the run ends. Steps of the run whose sandbox objects are equal share it. What they leave out is the default of the host when Dagu makes the sandbox.
- A named sandbox keeps the image that it was made from. A step without `image` uses it as it is. A step with another `image` fails and names `dagu sandbox rm NAME`.
- A step without `cpus`, `memory`, or `disk` takes a named sandbox with the one that it has; only a new sandbox gets the default of the host. A step that writes another restarts the sandbox with it once the sandbox is idle. In one DAG, a size that one description of a name leaves out agrees with any other; sizes that are written must be equal.
- Steps that share a sandbox can run at once, and see each other's processes and files.
- For an image of a private registry, set the DAG-level `registry_auths: {ghcr.io: {username: my-user, password: {secret: ci/registry-token}}}`, where `secret` names a Dagu registry secret. The value is masked, and no step gets it. A value from another provider takes an entry in `secrets` and `password: ${env.NAME}`, and every step then gets the variable unless a step lists its `secrets`. A shell has no DAG and takes the login of `DOCKER_AUTH_CONFIG` in the environment of Dagu.
- Dagu pulls the image as it makes the sandbox, one image at a time on a host; the log of a step whose pull waits for another says so. A registry, or the server of an agent CLI that Dagu downloads, that sends nothing for a minute fails the step, and the error names it, or the proxy that Dagu reaches it through.

## Install Tools

```yaml
sandbox:
  name: dev
  setup: |
    apt-get update
    apt-get install -y ripgrep
```

- Before a step's command, Dagu runs `setup` in the sandbox as root with `/bin/sh -e`, which stops at the first command that fails, unless the sandbox ran the same text before. A changed text runs on top of what is there. DAGs that share a name can have different texts, which add to each other.
- It starts in `/root` with the variables of the image alone: it sees no folder of the host, no secret, and no variable of the DAG or the step. It is literal: a `$` is for its shell. An empty `setup` is an error; remove the key instead.
- One setup runs in a sandbox at a time. The step's log has its output, says how long it took, and says when a step waits for another's. Its time, and the wait, count toward the step's `timeout_sec`; the error of a step that times out then names the setup.
- A setup that fails fails the step before its command, with the end of its output, and runs again at the next step. After `dagu sandbox rm`, or when a sandbox comes back without its last changes, it runs again. A sandbox without a name runs it in each run.
- Install the packages of a project, such as `npm ci`, in a step: it sees the working directory, and runs again when the lockfile changes.

## Which Steps Run In One

- `run` steps and `harness.run` steps take `sandbox`. The DAG's `sandbox` is their default, lifecycle handlers and the steps of `foreach` included.
- In a DAG with `sandbox`, `dagu validate` refuses a step with `container`, and a step of a coding agent that cannot have a sandbox, unless the step sets `sandbox: false`, so that none runs on the host unnoticed. An action that runs neither a command nor a coding agent, such as `http.request`, runs as without it.
- The DAG's `sandbox` leaves out, without an error, the steps that run on another host: steps with `nodes`; `run` steps of a DAG with `ssh` or `node: required`, and of a run bound to an SSH node; and `harness.run` steps whose providers are all remote agents. They run there, outside any sandbox. `sandbox` on such a step itself is an error.
- `sandbox` and `container` do not go together on a step or on a DAG, and a DAG with `container` has no sandboxed step.
- A `harness.run` step cannot have a sandbox with an ACP agent or `managed: true`.
- A run with a sandboxed step goes only to a worker whose host can run a sandbox, and its sandboxes are on that host. `dagu sandbox check` on the worker's host says what it lacks.
- Preconditions, `repeat_policy` conditions, command substitution, and `params[].eval` run on the host. A child DAG does not take the sandbox of its parent.

## What The Command Gets

- It starts in the working directory at the host's path, and its changes there are on the host at once. Outputs (`DAGU_OUTPUT_FILE`), artifacts, and `stdout`/`stderr` work as on the host.
- The folder of the DAG file is not shared. A sandboxed step that reads `DAG_DIR`, in its own text or through the DAG's root `env`, fails the run before its first step, unless a step has `dependencies` (then `DAG_DIR` holds their copies) or the step's working directory is the DAG's folder or a folder above it, such as `working_dir: .` in the DAG's root. In a step, a relative `working_dir` does not start from the DAG's folder.
- For a person to review the changes, a step before them records the commit (`run: git rev-parse HEAD` with `output: BASE`), and a sandboxed step after them saves a diff from it: `git add -N . && git diff "$BASE" > "$DAG_RUN_ARTIFACTS_DIR/changes.diff"`. It holds what was committed or staged as well. `git add -N` puts new files in it, and writes to the index of the working directory: it marks new files and stages deleted ones. A `human.task` lists `changes.diff` in `with.artifacts`. The UI shows an artifact named `*.diff` or `*.patch` as a diff; Dagu makes none itself. The diff is what git reports. The command can change what git reads, and the sandbox when git runs in the same one, so it can make the diff leave changes out or show any text. Run git in the sandbox, not on the host: the configuration of `.git` that the command could change can run programs.
- Variables: those of the image, then the step's `env`, `dotenv`, `secrets`, and params, the built-in variables, and `IS_SANDBOX=1`. No other variable of the Dagu process, and no program of `tools`. Install tools in the image or with `setup`.
- It runs as root of the sandbox, in the shell that the step chooses or `/bin/sh`, which the image must have.
- Network: without `network`, TCP to every public address; private addresses are refused. An entry is a host name, `*.example.com`, or an IP address, with port 443 unless one is written. `"*"` is every public address. `host.internal:5432` is port 5432 of the host's loopback, such as a local database: `network: ["*", "host.internal:5432"]`. The step's log names up to 100 refused destinations and why; the details of the step in the UI add the entry that allows one to the YAML in the editor, which saves nothing.
- Git: every command of a step, of its `setup`, or of a shell has the `user.name` and `user.email` of git on the host, below every configuration of git in the sandbox, through a file that `/etc/gitconfig` includes; `git config --system` works as usual. Only git that reads `/etc/gitconfig` gets them, as git from the packages of the image does. Git built from source into `/usr/local` reads `/usr/local/etc/gitconfig` instead, and `GIT_CONFIG_NOSYSTEM=1` or `GIT_CONFIG_SYSTEM` naming another file skips them; set `user.name` and `user.email` in the image or the step for such git. When the working directory is a linked worktree, the sandbox also sees its repository and can write there, and the step's log names it; agents in several worktrees of one repository can commit at once. A `.git` file whose repository does not list the worktree, in a file that no sandbox could have written without having had the repository, shares nothing, and the log says why. The sandbox sees no other worktree, so `git worktree prune` there removes their records; `git worktree lock` keeps them. A repository whose worktrees use relative paths (`worktree.useRelativePaths`) needs git 2.48 or later in the image.
- `harness.run` runs the CLI of its provider in the sandbox, never the host's. Dagu downloads Claude Code, Codex, Copilot CLI, goose, and OpenCode when the sandbox lacks them, also for an entry of `harnesses` whose `binary` is `claude`, `codex`, `copilot`, `goose`, or `opencode`; install any other CLI with `setup` or in the image; on Linux, a downloaded CLI needs Linux 5.12 or later. For a CLI that asks before it acts, Dagu adds the options with which it does not, unless the step sets such an option itself; for `amp`, `deepseek`, `goose`, and `omp` it adds none. The CLI reaches its model through the first of these: a model connection, its API key in the step's variables, or its own sign-in. A model connection and `mcp_servers` keep their credentials on the host, and work with any `network`. `skills`, `chat`, `ask_user`, and `conversation` work as on the host. A person signs Claude Code or Codex in once for each namespace and host with `dagu sandbox sign-in CLI`, such as `dagu sandbox sign-in --namespace shop codex`, or on the page Sandboxes. A step without a model connection, its key, or a credential of its own then gets the credential alone, and the CLI keeps its settings and sessions in the sandbox. Every agent that uses the sign-in can read it and use it. Without one, the CLI uses a sign-in in the sandbox, which a person makes in a named sandbox with `dagu sandbox shell NAME -- CLI`, such as `dagu sandbox shell dev -- copilot`; that downloads the CLI as a step does, also before a step used the sandbox. A step that failed for want of a sign-in names the command, and its details in the UI offer Sign in and retry. Before a run, the page of the DAG names each of Claude Code and Codex that a sandboxed step runs on the host of the server without a model connection, a credential of its own, or a sign-in, and `GET /dags/{fileName}/sign-ins` gives the same. It names none on a server where sandboxes never run, as in a container, and none for a run on a worker or with `node: required`, a sandbox of another image than `node:26`, the default of the host included, a named sandbox made from another image, or a `.env` file whose path only the run resolves; a profile or param chosen at the start does not change it. For a team, or steps on several workers, use a model connection. Without `network`, the agent can send what it reads to any public address, its sign-in included.

## Keep The Host Safe

A later step on the host that runs a file of the working directory, or of the repository of a worktree that the sandbox saw, does what the sandboxed command wrote there. This includes a script, a `Makefile`, the scripts of `package.json`, and the hooks and configuration of the repository that `git commit`, `git push`, `git.worktree.add`, and `git.worktree.remove` run. Give such a step a sandbox of its own, and make the worktrees of agents with `git worktree add` in a sandboxed step. Here an agent changes a project, and another sandbox pushes it:

```yaml
working_dir: ~/src/shop
secrets:
  - name: CODEX_API_KEY
    provider: env
    key: CODEX_API_KEY
  - name: SHOP_TOKEN
    provider: env
    key: SHOP_TOKEN
steps:
  - id: fix
    sandbox: { name: dev }
    secrets: [CODEX_API_KEY]
    action: harness.run
    with:
      provider: codex
      prompt: Fix the failing tests and commit the fix.
  - id: push
    depends: fix
    sandbox: { network: [github.com] }   # a sandbox that no other step uses
    secrets: [SHOP_TOKEN]
    run: git push "https://x-access-token:$SHOP_TOKEN@github.com/acme/shop.git" HEAD
```

The sandbox protects the host, not the secrets of the step. The hooks and the configuration of `.git` that the agent wrote run in `push` and can read `SHOP_TOKEN`, so the token must give access to this repository alone. `network` lets them send it to `github.com` only.

## Hosts And Commands

- Linux on x86-64 or ARM64 with unprivileged user namespaces, and macOS on Apple silicon with the ARM64 build of Dagu and hardware virtualization, which a Mac that is itself a VM can lack. Other hosts, and a Dagu that runs in a container, such as the Docker image or a Kubernetes pod, cannot run a sandbox.
- `dagu sandbox check` says whether the host can, and how to add what it lacks.
- `dagu sandbox ls`, `shell NAME [-- COMMAND]`, `stop NAME`, and `rm NAME` list, open, stop, and delete named sandboxes. `sign-in [CLI]` and `sign-out CLI` list, add, and delete the sign-ins of Claude Code and Codex. The page Sandboxes of the UI does the same, and over MCP, `dagu_read` `target=sandboxes` lists them and `dagu_execute` `stop_sandbox` and `delete_sandbox` act on one. With built-in authentication, an admin opens a shell on that page without `terminal.enabled`, which turns on only a shell on the host of the server. That page also shows, for each host, what its sandboxes use of its limits, and an admin sets there the limits, the defaults of a new sandbox, and `keep_unused` that the configuration of the host does not set (`GET` and `PUT /sandboxes/settings`).
- A stop saves the files first, which can take minutes. The sandbox is `stopping` meanwhile, and a step that needs it waits and then starts it again. `stop_sandbox` and `delete_sandbox` return with `ended` false while it goes on. A stopped sandbox whose kept files may lack changes, as after a save that failed, shows why in `ls` and `target=sandboxes` (`unsaved`).
- The settings of each host, in its configuration (`DAGU_SANDBOX_<KEY>`, then the config file) or else on the page Sandboxes: `sandbox.max_memory` and `max_cpus` bound the memory and CPUs of the running sandboxes together (by default half the host's memory, and no CPU limit), `max_disk` the space of images, builds of CLIs, and sandboxes (`60GiB`), and `keep_unused` when an unused named sandbox goes (never by default). `default_image`, `default_cpus`, `default_memory`, and `default_disk` are what a new sandbox gets for a key that it leaves out; the default `cpus` and `memory` never pass the limits. `deny_network`, in the configuration only, lists destinations that no sandbox reaches.
- A sandbox that does not fit stops idle sandboxes, or waits in turn, and its log says what it needs, what is in use, and the limit. One whose `cpus` or `memory` alone is over a limit fails before its command and names the key. Before Dagu makes a sandbox or adds an image or a build of a CLI, it brings the space in use below `max_disk` by deleting unused images and builds of CLIs, never a sandbox. When that is not enough, the step fails, and its error names the unused sandboxes of the namespace, largest first, and `dagu sandbox rm`.
- `dagu sandbox cache ls` lists the images and builds of CLIs that the host keeps for all namespaces, with the sandboxes that need each image. `dagu sandbox cache rm ID` deletes one by its ID or a unique start of it, and `--unused` all that nothing needs and what stopped downloads and deletions left; neither deletes an image that a sandbox needs, also a stopped one or one of a run, nor a build that a step or a shell uses. Dagu deletes them by itself only after 14 days unused, checked when a sandbox of the host starts or stops, or for space. A stored image stays in use after its tag moves in the registry, also for a new sandbox; once no sandbox needs it, `cache rm` makes the next new sandbox pull the tag again. An admin does the same for the host of the server or of a worker on the page Sandboxes, from the disk of the host, and over REST: `GET /sandboxes/cache`, and `DELETE /sandboxes/cache` with `id=<whole ID>` or `unused=true`.
