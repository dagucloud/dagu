# Spec 102: Namespaces

## Status

Implemented.

## Scope

This spec covers:

- namespace names, display names, and IDs
- the registry of namespaces, and how each process learns of changes to it
- the layout of a namespace: its DAG directory, its state directories, and the
  paths that place them
- which state is server-wide and which belongs to a namespace
- which namespace's base config, secrets, profiles, notification routes, and
  incident policies a run uses
- how the CLI, steps, the API, MCP, and webhooks choose a namespace
- access: grants, the role of a user or API key in a namespace, and visibility
- the library, and how `dag.run` resolves its target
- creating a namespace, changing its display name, deleting it, a namespace
  changed on disk, and the default namespace
- scheduling, queues, and distributed execution across namespaces
- the wiki and audit entries of a namespace
- git sync per namespace
- the user interface contracts for namespaces
- migration of a v2 install on the first v3.0 start, its preview, and its
  report

This spec does not define:

- what base config, secrets, profiles, notification routes, and incident
  policies do once chosen. Their owning specs define that; this spec defines
  only which namespace's apply.
- MCP resource URIs and tool parameters beyond the `namespace` parameter and
  the wiki URIs. Specs 020 and 021 define them.
- report protocol 4 and Dagu Cloud project bindings. RFC 002 defines them;
  the registry only holds the binding.
- moving a DAG between namespaces with its history, and the All namespaces
  view. Both ship after v3.0.
- business calendars, which stay server-wide (Spec 084)
- users, authentication methods, and what each role may do
- scheduler high availability (Spec 085), which applies to the scheduler
  process as a whole
- a process per namespace, several scheduler processes that split namespaces
  between them, letting `dag.run` run a DAG of another namespace, and
  namespaces found from a `dagu.json` file

## Goal

Several teams share one Dagu server. Each team's DAGs run with the team's
own settings, and only people with a role in the team's namespace see them. A
DAG belongs to the namespace whose directory holds it, so the boundary does
not depend on labels.

An install without workspaces upgrades with no manual step and keeps its DAG
files, URLs, and commands. An install with workspaces upgrades with no
manual step, and no workflow changes silently which settings or secrets it
runs with.

Some cases need a step, and the preview lists each before the upgrade:

- An install whose paths overlap ([Overlapping Paths](#overlapping-paths))
  sets `paths.namespaces_dir` or moves a path.
- A DAG that migration finds with an [unsettled label](#unsettled-labels)
  on an install with workspaces loads once its label is removed or its
  file moves into a namespace. On an install without workspaces, such a DAG
  loads, and is shown to a user whose only role in the default namespace is
  the [fallback grant](#access-after-migration) once its label is removed
  or its file moves into a namespace.
- A DAG that v2 found through a symbolic link out of `<dags_dir>`, and a
  library DAG that v2 scheduled because `alt_dags_dir` lay inside
  `dags_dir`, are scheduled again once their files move into a DAG
  directory. See [What Moves](#what-moves).

## Decisions

| ID | Closed | Decision |
| --- | --- | --- |
| GI | 2026-11-24 | Incident providers stay server-wide, and only admins change them, as with notification channels. A namespace's incident policies name providers. See [Settings](#settings). |
| GL | 2026-11-24 | The behavior of this spec landed on `main` behind an undocumented switch that was off by default. v3.0 turned namespaces on and removed the switch. |
| GP | 2026-12-09 | A namespace's profile defaults keep v2's default profile, so a migrated DAG runs with the profile it ran with on v2. See [Settings](#settings). |
| GR | 2026-12-09 | The namespace's routes, policies, and profile defaults move to `/notification-routes/namespace`, `/incident-policies/namespace`, and `/profiles/_defaults`. The v2 paths answer `404`, with no aliases. See [API](#api). |

## Related Specs

- [RFC 003: Replace Workspaces with Namespaces](../rfcs/003-projects.md) gives
  the design and its reasons.
- [RFC 002: Dagu Cloud Connector](../rfcs/002-dagu-cloud-connector.md)
  defines report protocol 4 and namespace bindings.
- Step working directory: [Spec 013](013-step-run.md)
- Parallel and foreach: [Spec 018](018-parallel-and-foreach.md)
- Sub-DAG working directory: [Spec 019](019-sub-dag-working-directory.md)
- MCP server: [Spec 020](020-mcp-server.md)
- MCP read tool: [Spec 021](021-mcp-read-tool.md)
- Wiki page format: [Spec 034](034-wiki-page-format.md)
- File dependencies: [Spec 035](035-file-dependencies.md)
- SSH run: [Spec 042](042-ssh-run.md)
- Secrets providers: [Spec 069](069-secrets-providers.md)
- Runtime profiles: [Spec 070](070-runtime-profiles.md)
- Business calendars: [Spec 084](084-business-calendars.md)
- Scheduler high availability: [Spec 085](085-scheduler-ha.md)
- Backfill: [Spec 086](086-backfill.md)
- Node targeting: [Spec 089](089-node-targeting.md)
- Workflow tests: [Spec 101](101-workflow-tests.md)

## Terms

`<data_dir>` is `paths.data_dir`, `<namespaces_dir>` is `paths.namespaces_dir`,
and `<dags_dir>` is `paths.dags_dir`.

A namespace is a set of DAG files with its own runs, logs, base config,
secrets, profiles, notification routes, incident policies, and wiki.

The default namespace is the namespace named `default`. Every install has it.

The registry is the server-wide list of namespaces. See [Registry](#registry).

A namespace's DAG directory is the directory that holds its DAG files. See
[Layout](#layout).

A namespace's state directory is `<data_dir>/namespaces/<name>/`. Its state
directories are that directory and each `namespaces/<name>/` and
`namespaces/<name>.library/` directory under a
[path set apart](#paths-set-apart).

A namespace's library directories are `library/` in its state directory and
each `namespaces/<name>.library/` directory under a path set apart. They hold
the runs of the library DAGs that run in the namespace. See
[Runs of Library DAGs](#runs-of-library-dags).

The library is the directory `paths.alt_dags_dir`. A library DAG is a DAG
file in the library, or a DAG defined in such a file. The library belongs
to no namespace.

A file that runs in place is a DAG file outside a namespace's DAG directory
that the registry records as that namespace's. Only migration records such
files. See [Files That Run in Place](#files-that-run-in-place).

The addressed namespace of a CLI command is the namespace the command acts on.
See [CLI](#cli).

A server-wide role is a role that applies to every namespace. A grant gives a
user, a group, or an API key a role below `admin` in one namespace. The role
of a user or API key in a namespace is the higher of its server-wide role and
its grant on that namespace.

A user or API key can see a namespace when it has a role in the namespace.

A live process is a server, scheduler, or coordinator process that has an
entry in the service registry. Every server, scheduler, and coordinator
process keeps an entry there while it runs.

A missing namespace is a registered namespace whose DAG directory does not exist
and that has no file running in place that exists.

An unattached state directory is a state directory whose recorded namespace ID
the registry lacks.

A run that is not finished is a run that is queued, running, or waiting for
a person.

## Behavior

### Names

A namespace name is a directory name, so it works as one on macOS, Windows,
and Linux.

Rules:

- A name matches `^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`: 1 to 64 ASCII letters,
  digits, `_`, and `-`, starting with a letter or digit.
- A name is not a Windows device name, in any case: `con`, `prn`, `aux`,
  `nul`, `com0` to `com9`, or `lpt0` to `lpt9`.
- `default` is reserved, in any case. Only the default namespace has it.
- Names are unique without regard to case. A namespace named `Weather` cannot
  be created while `weather` exists.
- A name given in another case resolves to the stored spelling. Every path,
  URL, and record then uses that spelling.
- A name never changes. No UI, API, or CLI path renames a namespace.

| Name | Valid | Reason |
| --- | --- | --- |
| `weather` | yes | |
| `day-ahead` | yes | |
| `ETL_2` | yes | |
| `-ops` | no | starts with `-` |
| `_internal` | no | starts with `_` |
| `my.namespace` | no | `.` is not allowed |
| `天気予報` | no | not ASCII letters or digits |
| `Default` | no | reserved |
| `COM1` | no | Windows device name |
| 65 letters | no | longer than 64 characters |

### Display Names

- A namespace has a display name: any text up to 200 characters.
- Until an admin sets one, the display name is the name.
- An admin changes the display name in the UI or API at any time. Only the
  registry changes: no file, directory, URL, or record moves.
- Pages show the display name. Commands, API calls, and links use the name.

### Identity

- Each namespace has an ID, a random UUID assigned when the namespace is
  created.
- A namespace deleted and created again under the same name gets a new ID. Its
  grants, audit entries, and Dagu Cloud history never mix with the old
  namespace's.
- The default namespace gets its ID on the first v3.0 start. Each namespace that
  migration makes gets a new ID.
- Records that outlive a request refer to a namespace by ID: grants, audit
  entries, dispatch tasks, leases, and status reports.
- `--namespace`, `DAGU_NAMESPACE`, the API's `namespace` parameter, and
  `namespace_mappings` take a name and resolve it to an ID. The commands and
  endpoints of named sandboxes also take the ID of a namespace that no longer
  exists ([Spec 117](117-sandbox.md)).
- Namespace IDs never appear in the UI.

### Registry

- The registry is `namespaces.json` in `<data_dir>`.
- For each namespace, it holds the ID, the name, the display name, the
  creation time, the slot seed, the Dagu Cloud binding (RFC 002), and, for a
  namespace that migration made, the v2 workspace name it came from and the
  names of the DAGs migration placed in it, which its v2 webhook URLs reach
  (see [Webhooks](#webhooks)). It also
  records the files that run in place as the namespace's, and whether the
  namespace is marked deleting. Server-wide, it records the DAG files that
  migration found with an [unsettled label](#unsettled-labels).
- A namespace's slot seed goes into the run ID of each slot of its schedules
  (Spec 085). It is `paths.data_dir`, spelled as configured, for the default
  namespace and each namespace that migration made, and the namespace's ID for any
  other. It is set when the namespace is registered and never changes, so it is
  the same after a restart and on every host that shares the storage.
- The registry is the only list of namespaces. Creating a namespace, changing
  its display name, deleting it, and migration change it. Nothing on disk
  adds to it.
- A directory under `<namespaces_dir>` is a namespace's DAG directory only when
  a namespace of that name is registered. A checkout's `scripts/`, `docs/`, or
  `.git/` is never a namespace.
- A `dagu.json` file in a DAG directory changes nothing.
- Every write to the registry holds one lock and checks the
  [name rules](#names) before it stores. A write that breaks them stores
  nothing.
- Each server, scheduler, and coordinator process checks the registry for
  changes every 5 seconds, also on shared storage that sends no notice of
  another host's write. When it changed, the process reads the registry and
  starts or stops using namespaces to match it, without a restart.
- Every write reaches every process, also when two writes land within one
  tick of the file system's modification time.
- A CLI command sees every namespace registered when it starts.

### Layout

```text
$DAGU_HOME/
  config.yaml            server-wide settings
  base.yaml              the default namespace's base config
  dags/                  the default namespace's DAG directory
  logs/admin/            admin and audit logs
  data/                  paths.data_dir
    namespaces.json      the registry
    server/              queues defined in config.yaml
    users/ apikeys/ auth/ ...  other server-wide state
    namespaces/
      default/           the default namespace's state directory
      weather/           the weather namespace's state directory
        runs/ logs/ artifacts/ settings/ state/
        library/         the runs of library DAGs in weather
          runs/ logs/ artifacts/ state/
  namespaces/            paths.namespaces_dir
    weather/             the weather namespace's DAG directory
      base.yaml          its base config
      *.yaml             its DAG files
      wiki/              its wiki
      skills/            its skills
```

#### DAG Directory

- A namespace's DAG directory is `<namespaces_dir>/<name>/`. The default
  namespace's is `<dags_dir>`.
- A namespace's DAG directory holds its DAG files.
- Every namespace other than the default namespace keeps its wiki in `wiki/`
  and its base config in `base.yaml`, at the top of its DAG directory.
  `base.yaml` there is not a DAG, and DAG discovery skips it. The default
  namespace's wiki and base config are described in
  [The Default Namespace](#the-default-namespace).
- Every namespace, the default namespace included, keeps its skills in
  `skills/` at the top of its DAG directory. DAG discovery skips it. See
  [Spec 096](096-skills.md#terms).
- Every namespace other than the default namespace keeps its A2A publishing
  files in `a2a/` at the top of its DAG directory. DAG discovery skips it.
  The default namespace's are in `paths.a2a_dir`. See
  [Spec 111](111-a2a-agents.md#namespaces).
- `paths.namespaces_dir` defaults to `namespaces` in the Dagu home that holds
  the default `dags` directory: the directory given by `--dagu-home`, else
  `$DAGU_HOME`, else `~/.dagu` when it exists. Without a Dagu home, it
  defaults to `namespaces` beside `dags` in the XDG config directory. It is
  set like the other `paths` settings.
- No state is ever written to a DAG directory or anywhere under
  `<namespaces_dir>`.

#### State Directory

- A namespace's state directory, `<data_dir>/namespaces/<name>/`, holds
  everything else the namespace has: `runs/`, `logs/`, `artifacts/`,
  `settings/` for its secrets, profiles, notification routes, and incident
  policies, and `state/` for the rest of its
  [namespace state](#server-wide-and-namespace-state).
- The default namespace's state directory is `<data_dir>/namespaces/default/`.
- `library/` in a state directory holds the runs of the library DAGs that
  run in the namespace, laid out as the namespace's own: `runs/`, `logs/`,
  `artifacts/`, and `state/` for their run work directories, process
  heartbeats, queues, and DAG state.
- The default namespace's is `<data_dir>/namespaces/default/library/`. No v2
  directory and no DAG's directory is there, so it holds the default
  namespace's library runs before and after migration moves the rest of the
  default namespace's state.
- Each of a namespace's state directories records the namespace's ID and name.

#### Paths Set Apart

- When `paths.log_dir`, `paths.artifact_dir`, `paths.dag_runs_dir`, or
  `paths.dag_run_work_dir` is set, by `config.yaml`, the environment, or a
  flag, each namespace's logs, artifacts, runs, or run work directories live
  under that path in `namespaces/<name>/`, instead of in the state directory.
- The logs, artifacts, runs, or run work directories of the library DAGs
  that run in the namespace live under that path in
  `namespaces/<name>.library/`. A namespace name has no `.`, so no namespace
  has that directory.
- Each such `namespaces/<name>/` and `namespaces/<name>.library/` directory
  is one of the namespace's state directories and records the namespace's ID
  and name.

#### Server-Wide State in `paths.data_dir`

Outside `<data_dir>/namespaces/`, Dagu keeps only server-wide state in
`<data_dir>`: the registry, the queues defined in `config.yaml` in
`server/`, and the rest of the Server row of
[Server-Wide and Namespace State](#server-wide-and-namespace-state). A DAG
root may still lie inside `<data_dir>` in a directory that holds no state,
as `paths.dags_dir: /data/dags` does in the Helm chart. See
[Overlapping Paths](#overlapping-paths).

#### Discovery

- `dag_discovery` settings in `config.yaml` apply to every namespace's DAG
  directory.
- Discovery never follows a symbolic link out of a namespace's DAG directory
  or out of the library, whatever `dag_discovery.symlinks` says. A file
  symlink that stays inside them follows `dag_discovery.symlinks`.
- When one of `<dags_dir>`, `<namespaces_dir>`, and `paths.alt_dags_dir` lies
  inside another, discovery in the outer one skips the inner one. Each DAG
  file belongs to one namespace or to the library.
- Discovery in `<dags_dir>` skips the files that run in place as another
  namespace's.

#### Overlapping Paths

A DAG directory never shares a directory with state. The DAG roots are
`<dags_dir>`, `<namespaces_dir>`, and `paths.alt_dags_dir`. The state roots
are `<data_dir>/namespaces/`, each
[path set apart](#paths-set-apart), and the directory of each server-wide
store, such as `<data_dir>/server/` or the one a `paths` setting like
`paths.users_dir` places.

Every server, scheduler, coordinator, and CLI process checks the paths in
effect after `config.yaml`, the environment, and flags. It refuses to
start, and says which paths overlap, when:

- a DAG root is `<data_dir>` or contains it;
- a DAG root is, contains, or lies inside a state root;
- two DAG roots are the same directory;
- a [path set apart](#paths-set-apart) is `<data_dir>`.

Any other directory inside `<data_dir>` may hold a DAG root.

`dagu migrate workspaces` is the one exception. It does not refuse to
start: it lists each overlap as an item that needs attention and goes on
with the rest of the preview.

An install whose `<data_dir>` is its Dagu home, as in the Helm chart, sets
`paths.namespaces_dir`, since the default would be `<data_dir>/namespaces/`.
The v3.0 Helm chart sets it.

#### Paths That Only Migration Reads

`paths.queue_dir`, `paths.suspend_flags_dir`, `paths.proc_dir`,
`paths.dag_state_dir`, `paths.webhooks_dir`, `paths.views_dir`, and
`paths.event_store_dir` place stores that belong to a namespace. They tell
migration where v2 kept that data, and the server does not use them.
When `paths.queue_dir`, `paths.suspend_flags_dir`, `paths.proc_dir`, or
`paths.event_store_dir` is set, the server logs a warning at startup. A Dagu
Desktop profile records `paths.event_store_dir` even when nothing sets it, so
the profile's value causes no warning.

#### File Systems

When `<namespaces_dir>` and `<dags_dir>` are on different file systems, the
server logs a warning at startup, and the namespaces page shows it to admins.
A container that mounts only `dags` would lose every namespace's DAG files
when it is recreated.

### Server-Wide and Namespace State

| Scope | Contents |
| --- | --- |
| Server | `config.yaml`, library DAG files, business calendars, the registry, the v2 webhook URLs that migration kept, users and their grants, API keys, OIDC and proxy authentication, the encryption key, license, upgrade check, the Dagu Cloud connection with its report and remote access state, remote nodes, coordinator and worker state (dispatch tasks, leases, active distributed runs, worker heartbeats, worker nodes), service registry, the scheduler lock, pause flag, and restart backoff, audit log, admin logs, notification channels and notification settings, incident providers, queues defined in `config.yaml` and the runs admitted to them |
| Namespace | DAG files, base config, runs, logs, artifacts, run work directories, git sync settings and clone, process heartbeats, run events, DAG state, suspend flags, DAG settings, pins, views, scheduler state and checkpoints, watch state, slot index, backfills, materializations, agent session cleanups, secrets, profiles, notification routes, incident policies and incidents, wiki, skills, A2A publishing files, per-DAG webhooks and their public URLs, node inventories, trusted host keys, other queues |

Rules:

- State that a later spec adds belongs to a namespace, unless it holds
  identity, authentication, licensing, or the state of the processes and
  workers that serve every namespace.
- A setting a workflow runs with belongs to a namespace. Business calendars
  are the one exception: the server keeps one set.
- A calendar that a DAG of any namespace uses is not deleted (Spec 084).
  A calendar's page and a refused delete name, with their namespace, only
  the DAGs of the namespaces the caller has a role in.

### Settings

A namespace owns its base config, secrets, profiles, notification routes, and
incident policies. It inherits none of them from the server or from another
namespace, except as
[Base Config of Migrated Namespaces](#base-config-of-migrated-namespaces)
states.

| Setting | A namespace's DAG uses |
| --- | --- |
| Base config | The namespace's base config, then the DAG file. See [Base Config](#base-config) |
| Secret | The namespace's secret of that name |
| Profile | The namespace's profile defaults, then the selected profile. A profile named by a run resolves in the namespace |
| Notification routes | The namespace's routes, which send to server-wide channels |
| Incident policies | The DAG's policy, which inherits the namespace's |

Rules:

- No server-wide layer of base config, secrets, profiles, routes, or
  policies applies to any namespace.
- A run reads its base config, secrets, profiles, notification routes, and
  incident policies in its namespace, whether it is started, retried, queued,
  or a sub-DAG run. A DAG's `workspace` label adds no layer of any of them,
  and chooses no default profile for its runs.
- A namespace's profile defaults may select a default profile. A run that
  selects no profile uses its DAG's default profile, else the namespace's.
- A change to one namespace's settings never changes what another namespace's
  DAGs run with, except as
  [Base Config of Migrated Namespaces](#base-config-of-migrated-namespaces)
  states.
- Notification channels and notification settings, such as SMTP, are
  server-wide, and only admins change them. A namespace's routes name
  channels.
- Incident providers, such as PagerDuty, are server-wide, and only admins
  change them. A namespace's incident policies name providers.
- The dedup key that Dagu sends a provider for a DAG's incident names the
  DAG's namespace by ID, unless that is the default namespace, so DAGs of one
  name in two namespaces open two incidents, and renaming a namespace keeps
  its keys. The default namespace's keys are those that the DAG had in v2.
- A namespace's users see a channel's or a provider's name and type, never its
  URL, secret, or credentials. Of the notification settings they see whether
  SMTP and its secrets are set and the OAuth provider, never the SMTP host,
  account, or sender, or an OAuth tenant or client ID.
- A notification of a run in a namespace other than the default namespace names
  the namespace by its display name at the time it is sent: its default title,
  such as an email's subject, reads `<display name> / <title>`, its default
  text starts with `Namespace: <display name>`, and each run of a webhook's
  default payload has `namespace`, the namespace's name. A subject or message
  template that places no namespace token is led the same way. Templates
  read `{{namespace.name}}` and `{{namespace.displayName}}` of every namespace,
  and a command channel reads `NAMESPACE_NAME` and `NAMESPACE_DISPLAY_NAME`.
  The default namespace's notifications read as on v2.
- Changing a namespace's settings needs the role in that namespace that
  [Roles](#roles) lists.
- A credential that every namespace uses belongs in a secret provider
  (Spec 069), which each namespace's DAGs reference. A model API key that no
  DAG reads is a shared key of
  [Spec 093](093-model-connections.md#shared-keys) instead.

#### Base Config

- A DAG's base config is its namespace's base config, then the DAG file.
- The default namespace's base config is the file at `paths.base_config`.
- Every other namespace's base config is `base.yaml` in its DAG directory. A
  namespace without that file has no base config, unless migration made it.
  See [Base Config of Migrated Namespaces](#base-config-of-migrated-namespaces).
- A child started with `dag.run` runs in its caller's namespace and gets that
  namespace's base config. This holds whether the child is in the caller's
  file, in its own file, or in the library.

#### Encryption

- Every namespace encrypts its secrets with the server's key:
  `DAGU_ENCRYPTION_KEY`, or `auth/encryption_key` in `<data_dir>`.
- No namespace creates or holds a key of its own. A namespace's state directory
  copied to another server decrypts there only with the same key.

#### Roles

| Setting | Role in the namespace that changes it |
| --- | --- |
| Base config | `developer` or higher |
| Secrets | `manager` or higher |
| Profiles | `manager` or higher. A protected profile needs `admin` |
| Profile defaults | `developer` or higher. The default namespace's need `admin` |
| Notification routes | `developer` or higher |
| Incident policies | `developer` or higher |

### Choosing a Namespace

#### CLI

A command addresses the namespace named by `--namespace`, else by
`DAGU_NAMESPACE`, else the namespace whose DAG directory holds the current
directory, else the default namespace.

Rules:

- A directory under a namespace's DAG directory belongs to that namespace, also
  when `<namespaces_dir>` lies inside `<dags_dir>`.
- A current directory under `<namespaces_dir>` that no registered namespace
  uses addresses the default namespace.
- A name in `--namespace` or `DAGU_NAMESPACE` resolves without regard to case.
- A command that names a namespace that does not exist fails and changes
  nothing.
- A DAG file given by path must belong to the addressed namespace, in its DAG
  directory or running in place as its, or be in the library. A file of
  another namespace is refused, and the error names the namespace the file
  belongs to. A file that belongs to no namespace and lies outside the
  library, such as one in a temporary directory, runs in the addressed
  namespace.
- Every command that takes a DAG accepts each file that `dagu start`
  accepts and resolves it to the same namespace and DAG name, so `dagu
  status`, `dagu retry`, and `dagu stop` given that file find its runs.
- A DAG name resolves in the addressed namespace: in its DAG directory, then
  among its files that run in place. A name never resolves to a library
  DAG, which a command reaches by path.
- A command given a DAG name that the addressed namespace lacks fails, when
  other namespaces or the library have a DAG of that name, with the text of
  the API's `404`: it names those namespaces, and the error says to pass
  `--namespace` with one of them, or names the library DAG's file.
- `dagu validate` reports a `dag.run` target given by the path of another
  namespace's DAG file, with the load error that the run fails with.
- A local run starts its child process with `--namespace`. `DAGU_HOME` stays
  the server's, so the child reads the same `config.yaml`.
- `dagu server`, `dagu scheduler`, `dagu coordinator`, `dagu start-all`,
  and `dagu worker` serve every namespace and refuse `--namespace`.
- `dagu sync` works on the default namespace's git sync only. When it
  addresses another namespace, it fails and changes nothing.
- `dagu ps` lists the runs in progress on the host: those of every namespace
  and of the library DAGs that run in each, with each run's namespace, and a
  library DAG's run marked as one. `--namespace` or `DAGU_NAMESPACE` narrows it
  to that namespace and the library DAGs that run in it. The current
  directory does not narrow it.
- The control socket of a run is addressed by `<data_dir>`, its namespace,
  its DAG name, and its run ID, so runs of DAGs of the same name in two
  namespaces, or in two installs on one host, never share one. A lookup for a
  run that `<data_dir>` holds as running also tries the addresses that
  earlier versions used, which name no `<data_dir>`, so a run that such a
  version started stays reachable.
- `dagu namespace create <name>` creates a namespace, `dagu namespace delete
  <name>` deletes one, and `dagu namespace list` lists the registered
  namespaces with each one's display name, DAG directory, and state:
  `active`, `missing`, or `deleting`. See [Lifecycle](#lifecycle).
  `dagu ns` is the same command.
- `dagu namespace delete` names what it removes and asks before it removes
  anything. `--yes` deletes without asking. Without a terminal and without
  `--yes`, it fails, says to pass `--yes`, and changes nothing.
- `dagu test` with no argument selects the addressed namespace's DAG files,
  in its DAG directory and running in place as its, and the test files that
  test them, under its DAG directory and beside its files that run in
  place. A test file runs in the namespace of the DAG it tests, also when
  given by path. A test file whose DAG belongs to no namespace, or is gone,
  belongs to the namespace whose DAG directory holds it. Spec 101 defines the
  rest of `dagu test`.

#### Steps

- Every step that runs on the server runs with `DAGU_NAMESPACE` set to the name
  of its run's namespace. A `dagu` command in the step addresses that namespace
  from any working directory.
- Every step that runs on the server gets `DAG_WIKI_DIR` set to the folder
  named after its DAG in its run's namespace's wiki: `wiki/` in the
  namespace's DAG directory, or for a namespace that migration made, `<wiki>/X/`
  until that `wiki/` exists (see
  [Wiki of Migrated Namespaces](#wiki-of-migrated-namespaces)). A step of the
  default namespace gets the folder v2 gave it.
- A step on a worker does not get `DAGU_NAMESPACE`. Its `dagu` commands read
  the worker's own Dagu home, and its `DAG_WIKI_DIR` is under the worker's
  own wiki directory.

#### API

- API paths that address DAGs, runs, queues, secrets, profiles,
  notification routes, incident policies, base config, wiki pages, skills,
  git sync, saved views, node inventories, or trusted host keys take a
  `namespace` parameter. It takes a name and resolves it without regard to
  case.
- Without `namespace`, a request addresses the default namespace.
- A request that names a namespace the caller cannot see gets `404`, as for a
  namespace that does not exist.
- A request for a DAG the namespace lacks gets `404`. The error names the
  namespaces the caller can see that have a DAG of that name.
- A request that names a namespace on a path that takes no `namespace`
  parameter gets `400`, so it never reads or writes another namespace's
  data.
- A run that a request starts, queues, retries, or resumes belongs to the
  namespace the request names. A queued run waits in that namespace's queue,
  in the default namespace and in every other one.
- Every path that reads or writes base config, secrets, profiles,
  notification routes, or incident policies addresses one namespace. No path
  addresses them outside a namespace, so a client that writes v2's global
  entries gets an error and writes nothing.
- A namespace's notification routes are at `/notification-routes/namespace`,
  its incident policies at `/incident-policies/namespace`, and its profile
  defaults at `/profiles/_defaults`. They replace
  `/notification-routes/global`, `/incident-policies/global`, and
  `/profiles/_global`. These v2 paths, `/workspaces*`,
  `/settings/workspaces/*`, `/notification-routes/workspaces/*`,
  `/incident-policies/workspaces/*`, and `/profiles/_workspaces/*` answer
  `404`, and the `workspace` parameter is not read.
- `/namespaces` lists the namespaces the caller can see, the default namespace
  first, then by name, each with the caller's role in it and its state:
  `active`, `missing`, or `deleting`. For an admin, it also lists the
  [unattached state directories](#changed-on-disk). See
  [Lifecycle](#lifecycle) for create, display name changes, and delete,
  which only admins make.
- `/namespaces/migration-report` returns the [migration report](#report) to
  admins, and `404` when the install has none.

#### MCP

- MCP tools that address DAGs, runs, secrets, profiles, notification routes,
  incident policies, base config, or wiki pages take `namespace`, with the
  default namespace as the default, as the API does. A call that names a
  namespace the caller cannot see is not found, and a call for a DAG the
  namespace lacks names the namespaces the caller can see that have one.
- `library` beside `namespace` addresses the library DAGs that run in the
  namespace and their runs there, where the API takes it.
- A DAG or Wiki search that names no namespace covers every namespace the
  caller can see, as [Search](#search) states.
- DAG and run URIs name their namespace with `?namespace=<name>`, and every URI
  a result returns names the namespace it reads back.
- Wiki URIs are `dagu://wiki/{namespace}` and `dagu://wiki/{namespace}/{path}`.
- Specs 020, 021, 022, and 036 define the rest of each tool and URI.

#### Live Updates

- The event stream `/events/stream` takes `namespace`, as the API does, with
  the default namespace as the default. Every topic of a stream belongs to
  its namespace, but `dagrunnotices:allnamespaces`. That topic tells of the
  latest changes of the runs of every namespace the caller can see, the
  newest 100, and each change names its namespace. A stream admits it, and
  ends it, as it does its namespace topics.
- `/events/stream/topics` adds and removes topics in the namespace of the
  session's stream. A request that names another namespace gets `400`.
- A stream whose namespace the caller cannot see, or that does not exist,
  refuses each namespace topic with code `invalid_namespace` and the error the
  API would answer, such as `namespace "infra" not found`, in its control
  event or the mutation's response. A namespace whose stores are not open
  gets the API's `unavailable` text. The stream itself opens, since an
  event stream client cannot read the body of a refused request.
- A topic reads what the API reads in the stream's namespace, with the
  caller's role there. A caller without access to the default namespace
  reads none of its topics.
- When a namespace is deleted, or its stores close, each of its topics ends
  with a `topic_error` event whose data is
  `{"topic": "...", "code": "invalid_namespace", "message": "..."}`, and the
  stream stops sending that topic.
- The stream does not take `library`: a request that names it refuses its
  namespace topics.
- A namespace's file changes and run events wake only that namespace's topics,
  and its run events also wake `dagrunnotices:allnamespaces`. The server
  watches a namespace's files only while a stream has a topic of it, and
  reads its run events only while a stream has a topic of it or the
  `dagrunnotices:allnamespaces` topic.
- A change of a queue defined in `config.yaml` wakes the queue topics of
  every namespace a stream has a topic of, since each namespace's queue pages
  show that queue. A queue topic is also read again at least every 30
  seconds, since the runs of other namespaces that it lists, such as a run
  a worker starts, change without waking it.
- When the server cannot watch a namespace's files or read its run events,
  each topic of the namespace ends with a `topic_error` event, code
  `invalid_namespace`, whose message says that its live updates stopped and
  why.
- The run events of the time no stream had a topic of a namespace are never
  read. When a stream watches the namespace again, its change feed starts
  again with a `since` after every row a list read before, so the list
  reads each row once more.
- At each heartbeat of a stream, every 10 seconds by default, the server
  authenticates the stream's credentials again and checks the caller's
  access to the stream's namespace. The heartbeats sent while the first
  snapshots are read check nothing, so first snapshots that took longer
  than a heartbeat to read are checked so before any is sent.
  - When the caller lost that access, no snapshot that the check held back
    is sent, and each namespace topic ends with a `topic_error` event, code
    `invalid_namespace`, whose message says that access ended and how to
    regain it: a grant from an administrator, or another account.
    Server-wide topics stay.
  - When the credentials no longer authenticate, such as a deleted API key
    or an expired session, the stream closes. A client that reopens it gets
    the server's refusal of the credentials. Credentials that come to
    authenticate another user count as such. A stream proxied to a remote
    node closes too.

#### Webhooks

- A per-DAG webhook URL is `/webhooks/{namespace}/{name}`. The URL selects the
  DAG, and the webhook's token or signature authenticates the request.
- `{namespace}` matches a registered namespace's name without regard to case.
  A URL that names no registered namespace gets `404`.
- `/webhooks/{name}` reaches the DAG that migration placed in a namespace
  under that name while that DAG exists, and otherwise the default
  namespace's DAG of that name.
- Neither URL reaches a library DAG: a request for one gets `404`.
- The API paths that list webhooks, create and change a DAG's webhook, and
  manage its public URL take `namespace` and address that namespace's
  webhooks.
- A namespace's webhooks, public ones included, belong to that namespace. Each
  is the webhook of one DAG name in that namespace, so two namespaces may each
  have a webhook for a DAG of the same name, each with its own token.
- A run that a webhook starts belongs to the namespace the URL reached. It
  waits in that namespace's queue, and the request gets `200` once it is
  queued, in the default namespace and in every other one.
- The scheduler holds one Dagu Cloud relay connection for the public
  webhook URLs of every namespace it schedules. A delivery to a public URL
  queues its run in the namespace of the webhook that has the URL. A
  deleted namespace has its public URLs left out of the relay's set. A
  registered namespace that is not scheduled for now, as while it is
  missing or marked deleting, keeps those the scheduler last read, and
  their deliveries wait at Dagu Cloud. Until it has read the webhooks of every
  registered namespace that is not missing, the scheduler leaves the
  relay's set as it was.
- The plan's limit on public URLs counts those of every namespace, since the
  one relay connection holds them all. A new public URL past the limit is
  refused, whichever namespace asks for it. The count leaves out a namespace
  whose webhooks cannot be read, as one missing for now; when its URLs
  still take their place, the relay leaves out the newest.
- A webhook request to a namespace marked deleting is refused and queues
  nothing. A missing namespace has no DAG to start, so a request to it gets
  `404`.

#### Search

- Search reads the index of each namespace the caller can see, a few at a
  time, and merges the results.
- A search of DAGs or wiki pages that names no namespace covers every
  namespace the caller can see, in the order of their names, and each result
  names its namespace. A search that names a namespace covers that namespace
  alone. A page of results may end inside a namespace; its cursor resumes
  there. A cursor resumes only the search that made it.
- A DAG search with `library=true` covers the library's DAGs alone, through
  the namespace it names, and marks each result as a library DAG.
- Search runs only when a caller asks. No server-wide index copies the
  namespaces' indexes.

### DAG Names

- A DAG is identified by its namespace and its name. Names are unique within
  a namespace, and two namespaces may each have a DAG of the same name.
- A DAG in a subdirectory of its namespace's DAG directory, such as
  `etl/daily.yaml`, is named `daily` when `dag_discovery.recursive` finds
  it.
- A DAG file moved by hand to another namespace's DAG directory starts over
  there with no runs. Its runs stay in the old namespace.

### Run Records

- The logs, step output, and artifacts of a run open from its namespace
  wherever that namespace's state directories are.
- After migration moves a run, its logs, step output, and artifacts open as
  before. No run record is rewritten.
- A path that a DAG sets outside its namespace's directories stays as the DAG
  set it and does not move.

### Access

- A grant is a user, group, or API key, a namespace, and a role below
  `admin`. Grants limit an API key to their namespaces, as they limit a user.
- A server-wide role applies to every namespace. A user or API key may have
  none.
- `admin` is server-wide only.
- A user or API key with no role in a namespace gets `404` for the namespace's
  DAGs, runs, logs, and wiki pages. The namespace appears in no list and no
  search result for it.
- Only admins grant users and groups roles in a namespace.
- API keys are server-wide. [Spec 112](112-api-keys-and-service-accounts.md)
  defines API keys and service accounts: the access a key carries, who
  manages keys and service accounts, and what a namespace delete removes
  from them. Where this spec gives an API key a role or grant, a
  service-account key has its service account's.
- OIDC and proxy authentication read `namespace_mappings` and
  `default_namespace_access`, which have the shape of `workspace_mappings` and
  `default_workspace_access`. Until v3.1, they also read
  `workspace_mappings` and `default_workspace_access` as those keys, with a
  warning.
- Namespaces separate people who work through the UI, API, MCP, and CLI. They
  do not separate people who can write DAG files: whoever can change a
  namespace's DAG directory runs code with that namespace's secrets, and
  whoever can change the library runs code with the secrets of every
  namespace that calls it.

### Library

```text
namespaces/intraday    intraday DAG  ──dag.run──┐
                                                ├──▶ library: ABC
namespaces/day-ahead   day-ahead DAG ──dag.run──┘
                       each run is recorded in its caller's namespace
                       and uses that namespace's base config
```

#### Resolution

- `dag.run` resolves a name among the DAGs defined in the caller's file,
  then in the caller's namespace, then in the library. In the caller's
  namespace, a name resolves in its DAG directory, then among its files that
  run in place.
- A path target must lie inside the caller's namespace DAG directory or the
  library once symbolic links resolve, or be a file that runs in place as
  the caller's namespace's.
- A target in another namespace is a load error that names both namespaces. A
  target found in neither the caller's namespace nor the library is a load
  error that names the caller's namespace and the library.
- A `dag.run` inside a library DAG resolves in the same namespace, then the
  library.
- A `dag.run` inside a DAG file that belongs to no namespace, such as one in
  a temporary directory, also resolves in that file's directory, as in v2.
  The child runs in the caller's namespace.
- A namespace DAG shadows a library DAG of the same name: `dag.run` finds the
  namespace's DAG. A DAG defined in the caller's file shadows both.
- Every namespace can call the library. A library call is not a call across
  namespaces.

#### Runs of Library DAGs

- A library DAG runs in the namespace that starts it: the caller's namespace for
  `dag.run`, or the namespace given to an explicit start. Its run is recorded
  there, and it uses that namespace's base config, secrets, profiles, and
  skills.
- A namespace keeps a library DAG's runs and DAG state apart from its own
  DAGs', in its [library directories](#terms). A namespace DAG added later
  under the same name starts with no runs and no DAG state, and the library
  DAG's runs in that namespace stay reachable.
- An explicit start of a library DAG records the whole run in the
  namespace's library directories: its run record, logs, artifacts, run work
  directory, process heartbeat, and queue item. A child of that run is
  recorded under it.
- A library DAG that `dag.run` starts is recorded under its caller's run,
  as every child is.
- A CLI command given a library DAG's file by path, such as `dagu status`,
  `dagu retry`, or `dagu stop`, reads and changes that library DAG's runs
  in the addressed namespace. Given a name, it addresses the namespace's DAG.
- DAG state (Spec 068) keeps the meaning of each scope within the namespace.
  A library DAG's name keeps its state apart from a namespace DAG of the
  same name:

  | Scope | Store named by | Kept in |
  | --- | --- | --- |
  | `dag` | the DAG of the step | the library directories when that DAG is a library DAG, else the namespace's state |
  | `root_dag` | the DAG of the root run | the library directories when that DAG is a library DAG, else the namespace's state |
  | `global` | `with.store` | the namespace's state |
  | `custom` | `with.store` | the namespace's state |

  So a library DAG that `dag.run` starts shares `root_dag`, `global`, and
  `custom` state with its caller, and keeps its `dag` state apart from a
  namespace DAG of its name.
- API paths, URLs, and CLI commands address a library DAG in a namespace with
  `library` beside `namespace`.
- Through the API, `library=true` reads the library's DAGs and the runs of
  library DAGs in the namespace, and retries and stops those runs, even
  where the namespace has a DAG of the same name. It also starts a library
  DAG, which the next rule refuses in a namespace with a DAG of the same
  name. A path that queues runs or changes runs or DAGs takes no
  `library` and refuses it with `400`, except a save of a DAG's spec: with
  `library=true` it saves the library DAG, which only an admin may, even
  where the namespace has a DAG of that name. A library run that would go to a
  worker or through a queue is refused with `400`, since library runs run
  only on the server that starts them.
- While no library is configured, `library=true` gets `404`, and the error
  names `paths.alt_dags_dir`. A request that sets `library` and names a
  remote node gets `400`.
- An explicit start of a library DAG is refused in a namespace that has a DAG
  of the same name.
- A library DAG that sets no `working_dir` has its file's directory as its
  DAG working directory (Specs 013 and 035), whichever namespace starts it.
- A library DAG's run is visible only to users with a role in the namespace
  that ran it.

#### Library Definitions

- Library DAGs are not listed among a namespace's DAGs and are not scheduled.
  `dagu validate` and `dagu_change` warn when a library DAG has a `schedule`.
- Every user can read library DAG definitions, through every namespace.
  Through the API, the request names a namespace the caller can see, since
  a namespace the caller cannot see gets `404` on every path.
- Only admins change library DAGs through Dagu.

### Lifecycle

#### Create

- An admin creates a namespace in the UI or API, or with
  `dagu namespace create <name>`.
- The registry assigns the namespace's ID. Every process starts using the
  namespace without a restart, and the scheduler starts scheduling it.
- Dagu uses `<namespaces_dir>/<name>/` as the namespace's DAG directory, and
  creates it when it does not exist.
- A directory that already exists, such as one a git checkout at
  `<namespaces_dir>` brought, becomes a namespace only when an admin creates a
  namespace of its name. Its DAG files and its `base.yaml` then belong to the
  namespace.
- A new namespace has no secrets, profiles, notification routes, or incident
  policies, and the base config its directory holds, if any.
- Reading a namespace's DAG files, as every command that takes a DAG does,
  never makes the namespace's DAG directory or puts example DAGs in it.
  Example DAGs go only into the default namespace's DAG directory, as in v2.
- Create is refused when the name breaks the [name rules](#names), when a
  namespace of that name exists in any case, and while a state directory of
  that name records another ID. The last refusal lasts until an admin
  restores or deletes that state directory on the namespaces page.
- Create is refused when the namespace's DAG directory would be, or contain,
  a [protected path](#protected-paths).

#### Protected Paths

The protected paths are each directory or file that another `paths`
setting names, whether set or defaulted, the default namespace's wiki
directory, `paths.base_config`, and `config.yaml`. No namespace's DAG
directory is or contains a protected path, and a delete is refused while a
state directory does, so deleting a namespace never removes another
namespace's, the library's, or the server's files.

#### Display Name

An admin changes a namespace's display name in the UI or API at any time. See
[Display Names](#display-names).

#### Delete

An admin deletes a namespace in the UI or API, or with
`dagu namespace delete <name>`.

```text
admin: delete X
  │
  ├─ registry: mark X deleting
  │
  ├─ each live server, scheduler, and coordinator process:
  │    stop starting, admitting, and dispatching X's runs,
  │    close X's stores, record the release in its service registry entry
  │
  ├─ once every live process has recorded the release:
  │    X has a run that is not finished ──▶ refuse, remove the mark
  │    otherwise ──▶ remove X's DAG directory, its state directories,
  │                  its grants, each API key left with no role, and its
  │                  Dagu Cloud binding, then its registry entry
  │
  └─ a process that starts while X is marked deleting finishes the delete
```

Rules:

- While a namespace is marked deleting, no run of it starts.
- Delete removes nothing while a live process still uses the namespace's
  stores.
- A run that is not finished includes one queued in the namespace's own
  queues or in a queue defined in `config.yaml`, an ephemeral run, and a
  run dispatched to a worker that has not finished it.
- Delete is refused for the default namespace.
- Delete is refused while a git checkout tracks files in the namespace's DAG
  directory: a checkout that the directory lies in, also through a symbolic
  link, or one that the directory holds. The checkout owns those files, so
  they are removed there first. A checkout above the directory that tracks
  nothing there, such as a dotfiles repository in the home directory, does
  not refuse the delete. A checkout that the directory is or holds refuses
  it whatever it tracks, since the delete would remove its history. A worktree or submodule, whose `.git` is a file, a bare
  repository, and a checkout whose index cannot be read count as tracking,
  and the refusal names the repository.
- Delete is refused while the registry records a file that runs in place as
  the namespace's, whether or not the file exists now.
- Delete is refused while the namespace's DAG directory or one of its state
  directories is or contains a [protected path](#protected-paths).
- Delete is refused while `<wiki>/X/`, the wiki folder of the v2 workspace
  that a migrated namespace came from, holds pages, whether or not
  `<namespaces_dir>/<name>/wiki/` exists, and while a folder whose name
  matches `X` in another case does, unless another migrated namespace's
  workspace name matches it too. The default namespace's wiki leaves
  that folder out only while the namespace is registered, so a delete would
  show its pages to users with no role in the namespace. The admin moves the
  pages to `<namespaces_dir>/<name>/wiki/` or removes them first.
- Delete is refused when a live process has not released the namespace
  within 45 seconds. A process that ended without leaving the service
  registry stops counting as live within 30 seconds.
- Each server, scheduler, and coordinator process is listed in the service
  registry, where it records the namespaces it has released. One that cannot
  be listed does not start. Each mark is new, so a release recorded for an
  earlier delete does not count.
- The checks above run again once every process has released the namespace,
  right before anything is removed.
- One create or delete of a namespace runs at a time, across every process
  that shares `<data_dir>`. Another one waits up to 10 seconds, and is then
  refused, changing nothing. A delete that stalls until another process
  takes its turn over stops before its next removal and keeps the mark.
- Delete removes, in this order: the DAG directory, the state directories,
  the grants, each API key left with no role, and last the registry entry,
  which holds the Dagu Cloud binding. A state directory that records
  another namespace is kept.
- Deleting a migrated namespace first moves the attachments, revisions, and
  page metadata kept with the default namespace's for pages under
  `<wiki>/X/` into its state directory, so the delete removes them all.
  `<wiki>/X/` follows the rule in
  [Wiki of Migrated Namespaces](#wiki-of-migrated-namespaces).
- A refused delete changes nothing. A mark it set is removed, as is a
  mark that a delete left when it ended before it removed anything. A
  delete that fails while removing keeps the mark, and a later delete of
  the namespace finishes it.

#### Changed on Disk

- A missing namespace is listed as missing and is not scheduled. It keeps its
  registry entry, grants, binding, and state until its DAG directory returns
  or an admin deletes it.
- A missing namespace has no DAGs, and a wiki kept in its DAG directory has
  no pages. Those lists and searches answer empty, also when the directory
  goes away while the server runs, and a search of every namespace still
  covers the others. Creating a wiki page there fails and makes no
  directory.
- A namespace whose DAG directory is gone but which has a file running in
  place that exists is not missing, and keeps running that file.
- A DAG directory renamed outside Dagu is not a namespace until an admin
  creates a namespace of its new name. The old namespace is missing.
- An unattached state directory, one in `<data_dir>/namespaces/` or in the
  `namespaces/` folder of a path set apart that records a namespace the
  registry lacks, is listed for admins to restore or delete.
  It is never attached to a namespace by its name.
- A restore registers the namespace again under the ID its state directories
  record, with its name as display name, so its runs, settings, and the
  grants made to it return. What migration recorded only in the lost
  registry entry does not return: a restored migrated namespace has no v2
  workspace, so neither its files that ran in place nor grants that name
  that workspace apply to it. While another namespace has the name, the
  restore is refused and names that namespace.

#### The Default Namespace

- The default namespace cannot be deleted.
- An admin can change its display name.
- Its DAG directory is `<dags_dir>`, and its base config is the file at
  `paths.base_config`.
- Its wiki directory is the one v2 used: `paths.wiki_dir` when set, else
  the deprecated `paths.docs_dir` when set, else `<dags_dir>/docs` when
  that exists and `<dags_dir>/wiki` does not, else `<dags_dir>/wiki`.
- Its DAG files, DAG names, and URLs are those of the v2 install it came
  from.

### Scheduling

- One scheduler process schedules every namespace.
- Each namespace's scheduled runs, and the runs waiting in its own queues,
  start in that namespace.
- A namespace created through any process starts scheduling without a
  restart. A namespace deleted, marked deleting, or missing is not
  scheduled.
- A namespace's DAGs miss no slot before the namespace was created, so
  `catchup_window` replays none of them, also for DAG files that were in
  its DAG directory before the create. A namespace that migration made
  keeps the window its DAGs had on v2.
- Pausing the scheduler pauses every namespace.
- Spec 085 applies to the scheduler process as a whole: one lock covers
  every namespace.
- A file that runs in place is scheduled in its namespace and in no other.
- Library DAGs are not scheduled.

### Queues

- A queue defined in `config.yaml` is server-wide. Runs from every namespace
  that use it wait in one store in `<data_dir>/server/`, and are admitted
  oldest first under the queue's one limit.
- An admitted run holds one of the queue's slots, recorded in the same
  store, until it ends. A run of the default namespace and a run of a
  migrated namespace with the same DAG name and run ID are two runs: each
  waits, is admitted, and is dequeued apart from the other.
- A run that starts without waiting in the queue, such as `dagu start` or
  a start from the API that skips the queue, takes no slot of a queue
  defined in `config.yaml`, and the queue's limit does not hold it back.
- When the scheduler starts, each run already in progress in a queue
  defined in `config.yaml` holds one of its slots until it ends, so a run
  that an earlier scheduler started, or that started before its queue was
  added to `config.yaml`, counts against the limit. When the scheduler
  cannot read them, it logs that the queue may run more than its limit
  until they end.
- A run admitted while its namespace is not scheduled, because the namespace
  is missing or its scheduler unit is not running, keeps its slot until it
  ends; its namespace's runs that wait are admitted once the namespace is
  scheduled again.
- After the scheduler restarts or another scheduler takes over, each
  admitted run keeps its slot until the scheduler reads it as ended from
  its namespace. A slot whose run cannot be read is logged with the run and
  how to free it.
- Every other queue belongs to a namespace. Two namespaces that use a queue of
  the same name have two queues, each with its own limit.
- When a queue is added to `config.yaml` or removed from it, the runs that
  wait in it keep their order and move to where the queue now lives when
  the scheduler next starts.
- A queue page for a queue defined in `config.yaml` lists the runs of the
  namespaces the user can see. It counts the runs of the other namespaces
  without naming their namespaces or DAGs.
- In the API, the queue list, a queue, and its page of waiting runs take
  `namespace`. They answer the queues of the namespace the request addresses
  and the queues defined in `config.yaml`.
- A queue defined in `config.yaml` lists the runs of the namespaces the
  caller can see that wait in it or hold its slots, each with the name of
  its namespace. `hiddenQueuedCount` and `hiddenRunningCount` count the
  other namespaces' runs that wait and that hold slots, and no field names
  their namespaces, DAGs, or runs. `hiddenQueuedCount` is the whole queue's,
  the same on every page and on the queue list. A run admitted to a slot
  no longer waits.
- For a queue defined in `config.yaml`, a page of waiting runs resumes
  after the last run the page before scanned, even once that run has left
  the queue. Its cursor names only a run the caller can see.
- The utilization of the queue list counts every run that holds a slot,
  those of namespaces the caller cannot see included.
- A stream's queue topic lists the runs of a queue defined in
  `config.yaml` by the caller's access as the stream last checked it. A
  revoked grant to another namespace takes effect within one heartbeat,
  including a fetch already in flight: an update whose read began before
  the stream's next heartbeat may still name that namespace's runs, and the
  updates read after it count them without naming them.
- No limit caps concurrent runs across every namespace. A queue defined in
  `config.yaml` limits the DAGs of every namespace that use it, and each
  worker's `max_active_runs` limits what it runs.

### Distributed Execution

- Dispatch tasks, leases, and status reports carry the namespace ID. A
  distributed run of a namespace DAG records its status in that namespace.
- A dispatch task of a library DAG's run, or of a child of one, says so, and
  the coordinator records the run among the namespace's library runs (Runs of
  Library DAGs).
- A migrated namespace shares the default namespace's run IDs, so the
  coordinator tells two runs of the same DAG name and run ID apart by their
  namespace.
- Base config content, profile values, and secret values in a task come from
  the task's namespace.
- Every coordinator call that reads or writes a namespace's state carries the
  namespace ID: fetching a DAG, resolving a secret or profile, DAG state, run
  status and cancel requests, log and artifact streams, and agent session
  cleanups.
- A call without a namespace ID addresses the default namespace. The
  coordinator refuses such a call for a task of another namespace.
- A worker's calls for another namespace's DAG state, DAG definitions, and
  run statuses name the attempt they act for, and the coordinator serves
  them only while that worker holds the attempt's lease in that namespace. A
  call with a worker certificate counts only for an attempt that the
  certificate accepted ([Spec 108](108-peer-transport.md#runs-of-a-certificate)).
  A run status call on the peer token that names no attempt, as the
  scheduler's and the CLI's, reads any run of the namespace. On the peer
  token this check routes calls to the right namespace; it does not
  authenticate them. The attempt a call names is the caller's own claim,
  and every worker on the peer token shares one credential.
- Namespaces separate what users can see and change through the API and the
  UI. They do not isolate workflow code: a step, run locally or on a shared
  worker, runs with that process's permissions and coordinator credential,
  which reach every namespace's runs, state, and secrets. Groups that must not
  reach each other's workflows run separate Dagu instances.
- A `dag.run` inside a distributed run resolves only in the task's namespace,
  then the library.
- A worker reads no namespace directory. It sees a namespace's files only through
  a step's `dependencies` (Spec 035).
- A worker's own `dags_dir` and `alt_dags_dir` serve only default-namespace
  tasks.
- A v3.0 coordinator gives a worker that does not serve namespaces only
  default-namespace tasks; it logs why, and the workers page marks the
  worker. A v3.0 worker takes no task from a coordinator that does not serve
  namespaces; it logs why, and once it has its credential,
  [`dagu worker --check`](108-peer-transport.md#dagu-worker---check)
  reports it. Before v3.0, only v2.29 and later serve namespaces, and only
  with the switch on.
- The workers page names the namespace of each run a worker runs, and opens
  the run in that namespace. It leaves out the runs of the namespaces the
  caller cannot see.
- A namespace's runs wait in their queues until a worker that can take them
  connects. Default-namespace runs keep running on older workers.
- Every coordinator that shares a data directory is v3.0 or later. A
  coordinator older than v3.0 sharing the data directory of a v3.0 one is
  not supported: migration waits for such coordinators to stop, and
  afterwards they read a layout that no longer exists.
- The scheduler sends a namespace's scheduled and queued runs to workers as
  that namespace's. Queue limits count the runs on workers of each namespace's
  queue apart from another namespace's queue of the same name.

### Wiki

- A namespace's wiki is `wiki/` in its DAG directory. The default namespace's
  wiki is the directory [The Default Namespace](#the-default-namespace) names.
- A page's attachments are kept with the pages. A namespace other than the
  default namespace keeps its page revisions and page metadata in `wiki/` of
  its `state/` directory, so its DAG directory holds only pages and
  attachments. The default namespace keeps them where v2 did.
- A wiki link resolves in the page's namespace. Backlinks of a page list only
  pages of its namespace.
- A user without a role in a namespace gets `404` for its wiki pages.
- A role in a namespace covers its whole wiki. No request takes
  `workspace`: the pages of a v2 workspace belong to the namespace that
  migration made of it.
- A namespace that migration made reads its wiki from its v2 directory until
  `<namespaces_dir>/<name>/wiki/` exists. See
  [Wiki of Migrated Namespaces](#wiki-of-migrated-namespaces).

### Audit

- An audit entry for an action in a namespace records the namespace's ID in
  `namespace_id` and its name at the time in `namespace`. `GET /api/v1/audit`
  returns them as `namespaceId` and `namespace`.
- An entry for a server-wide action records neither.
- Entries written before v3.0 keep their `workspace`.

### Git Sync

- The default namespace's git sync, `git_sync` below, syncs `<dags_dir>`,
  the default namespace's DAG directory. Every other namespace may have a git
  sync of its own, with the same pull, push, auto sync, and conflict
  handling.
- `git_sync` in `config.yaml`, or its environment variables, sets the
  default namespace's git sync when it turns it on or names a repository.
  The settings then say so, and a change of them through the API is
  refused with `409`: the error says to change them there, or to remove
  them to set the settings in the UI.
- Otherwise, as for every other namespace, only an admin sets the namespace's
  repository, branch, path in the repository, and credentials, a token or
  an SSH key, in the UI or API.
- Instead of credentials, a namespace's git sync may name one of the
  namespace's GitHub connections, [Spec 107](107-connections.md#providers),
  with `auth.type` `connection` and a repository at
  `https://github.com/owner/name`. Each pull and push asks the connection
  for a token of that repository and sends it as HTTPS basic
  authentication with the user `x-access-token`. No error, status, or log
  shows the token. A save is refused with `400` unless the connection is
  a GitHub connection of the namespace and, while push is on, its `repos`
  service writes. `git_sync` in `config.yaml` takes a token or an SSH key
  only.
- An admin reads the GitHub accounts that Dagu Cloud holds for the
  server's workspace, `GET /sync/github-accounts`, each with the namespace's
  connection to it and, when Dagu Cloud names a page of GitHub,
  `configureUrl`, where the account's owner chooses the repositories that
  the app reaches. The answer also gives `consoleUrl`, Dagu Console's page
  of the workspace's GitHub accounts, and `installUrl`, which starts
  linking one on GitHub. Both name the server's workspace, so Dagu Console
  asks a person signed in to another workspace to switch first. An admin also reads the repositories an account reaches,
  `GET /sync/github-accounts/{accountId}/repositories`, up to 1,000.
  `POST /sync/github-accounts/{accountId}/connection` adds an account to
  the namespace as the connection `github-<login>`, with a number added when
  the name is taken. The connection reads repositories, or writes when
  the request asks. A later request to write raises the namespace's
  connection to the account, and nothing lowers it. Each change is
  audited. These paths answer `503` on a server without connections.
- The settings dialog starts from where the repository is: GitHub, first
  on a server connected to Dagu Cloud, or a Git URL with a token or an SSH
  key. For GitHub the admin picks an account, then one of its
  repositories, whose default branch becomes the branch. The list links
  to `configureUrl`, or else to Dagu Console, to choose the repositories
  the app reaches. Without a Dagu Cloud connection the dialog names the
  settings page that makes one. It links a GitHub account through
  `installUrl`, with a button when the workspace has none, and reads the
  accounts and the repositories again when the window regains focus.
- A first setup publishes edits unless the admin turns that off, folds
  the folder, commit author, auto-sync, and node inventory options, and
  shows no switch that turns the sync off.
- Settings set in the UI or API are kept with the namespace's settings. The
  credentials are encrypted with the server's key, and no response returns
  them. A server that cannot resolve its key still starts: it saves
  settings without credentials, and refuses a change of settings that hold
  credentials, so none is lost.
- Settings set in the UI or API take the SSH key itself, never a key file
  on the server, and a repository URL without credentials.
- No response, audit entry, or log shows the credentials that the
  repository URL of `git_sync` may carry. An update that sends the URL
  back as shown keeps them.
- Users who may edit the namespace's DAGs pull and push its files.
- API paths for git sync take `namespace`. Every user with a role in the
  namespace reads its sync status and settings. The settings say whether
  each credential is set and never return its value, and whether
  `config.yaml` sets them.
- The server that saves a namespace's settings applies them at once, with
  no restart. Another server applies them at its next start.
  An update changes only the fields it gives, on the settings as stored,
  so what another server sharing the data directory saved, such as a new
  token, is kept.
  A change of repository or branch removes the namespace's clone, which the
  next pull makes again. The namespace's DAG files and sync state stay.
  A save that fails keeps the clone.
- After a change of path in the repository, the next pull reads each file
  of the new path, as a pull reads a file the remote changed. A file that
  only the old path has is handled as one the remote deleted: removed
  when not edited locally, a conflict when edited. This holds for
  `git_sync` too, also for a file whose new path another namespace syncs.
  Such an edited file then stays, and `git_sync`'s sync status names it
  until it is deleted.
- A change of path starts that pull at once. Publish, delete, and move
  never run on the new path before a pull of it finishes. One that comes
  while the pull runs waits for it, as any sync call waits for a running
  pull, and then runs. One that comes before the pull starts, or after
  it failed, is refused with `409`: the error names the new path and says
  to retry once a pull finishes, and the sync status names the new path.
  A sync state written before it recorded the synced path counts as
  synced at the configured path.
- A namespace whose git sync is on with push off is read-only, as `git_sync`
  makes the default namespace: DAG edits in it are refused. `git_sync`'s
  mode applies to the default namespace alone. A user who may edit the
  namespace's DAGs still pulls its sync by hand, since a pull is how its
  files change in that mode; publish, delete, and move are refused.
- An audit entry records each change of git sync settings, with the
  repository, branch, path, and the names of the credentials that changed,
  never their values.
- A namespace's git sync keeps its clone in the namespace's state directory and
  copies files to and from the namespace's DAG directory. The DAG directory
  never holds `.git`.
- Several namespaces may sync one repository, each from its own path. Each
  keeps its own clone.
- Each file has at most one sync. When a namespace syncs a path of the
  repository that `git_sync` syncs, `git_sync` leaves that path out. When
  `<namespaces_dir>` lies inside `<dags_dir>`, `git_sync` leaves
  `<namespaces_dir>` out.
- A save that gives a namespace a path `git_sync` syncs hands the path's
  files to the namespace. Before the namespace's first pull, `git_sync`
  removes from the default namespace its copies under the path that have no
  local edits, so no DAG is in both namespaces at once. The namespace's pull
  then starts at once, whatever its auto sync settings. An audit entry
  records each removed file. Files `git_sync` never synced stay. A server
  stopped during the handoff removes the copies when it runs again.
  `git_sync` also leaves out the namespace's inventory file when it lies
  outside the namespace's path, but keeps its copy there, which holds no
  DAG. A later save that keeps the path, such as one that rotates a
  token, hands nothing over again.
- Such a save is refused with `409`, and changes nothing, while a copy
  under the path has edits not yet published. The error names each file
  and says to publish or discard the edits, then save. It is also refused
  with `409` while a change of `git_sync`'s own path waits for a pull,
  since which copies lie under the path is not known until then, and with
  `400` when the path names files `git_sync` syncs in another case than
  the repository spells them, or is itself a DAG or page `git_sync` syncs,
  since the namespace's pull would read none of them.
- A copy that cannot be removed does not undo the save. The response
  answers `200` with a warning that names the file and says to delete it
  or retry. The server logs it, and `git_sync`'s sync status reports it as
  an error until a later `git_sync` pass removes it. A copy edited while
  the save runs is never removed: it is named the same way until it is
  deleted.
- A namespace's pull, `git_sync`'s included, keeps a local file of any kind
  that its sync never tracked, such as a DAG written before the sync was
  turned on or a file left from another path or branch. When the remote has other
  content at its path, the file becomes a conflict. A local DAG whose
  extension, `.yaml` or `.yml`, differs from the remote's counts as at
  its path: it takes the remote's extension rather than stand beside it.
- A namespace's auto sync fetches its repository once per interval. An
  update of git sync settings takes an interval from 0, which fetches on
  no schedule, to one year; another value is refused with `400`.
- The server runs each namespace's git sync. It stops a namespace's git sync
  before it releases the namespace for a delete. A namespace's own git sync
  does not refuse its delete: its clone is in the state directory, which
  the delete removes.

### User Interface

- The namespace selector lists the namespaces the user can see by display name.
  It appears when the user can see more than one namespace. An admin always
  sees it, and it also offers them New namespace, which selects the namespace
  it creates, and Manage namespaces, which opens the namespaces page.
- The browser keeps the selected namespace for the next visit. A link with
  `?namespace=<name>` selects that namespace. A link to a namespace the user
  cannot see keeps the selection and says the namespace was not found.
- Switching namespaces keeps the page when the other namespace has it: a list
  page keeps its filters, and a DAG or wiki page stays when the namespace has
  a DAG or page of that name, without the run it showed. Otherwise the list
  page opens. A run page opens the run list. A page with unsaved changes
  asks before the switch.
- Every page and live update reads the selected namespace. A run started
  from the run progress stack opens in the namespace it started in.
- While the selected namespace is missing, every page but the namespaces page
  says that its DAG directory is missing. For an admin, the notice links
  to the namespaces page.
- The name of a namespace appears only where people type it: CLI hints,
  `namespace_mappings`, and links.
- Creating a namespace asks for a display name and suggests a name from it,
  which the admin can change. When the display name has no ASCII letters or
  digits, the admin types the name. The dialog says that the name cannot
  change later.
- When a create, a change of display name, or a delete fails, its dialog
  shows the server's error and stays open.
- The access editor, the base config page, and the pages for secrets,
  profiles, notification routes, and incident policies work on one namespace.
  The base config page, the pages for secrets, profiles, and notification
  routes, and the secret dialog name it.
- A user who is `manager` in a namespace and not an admin finds API Keys in
  the navigation. The page lists the keys that user manages, and its
  dialog offers roles only in the namespaces where the user is `manager`,
  with no server-wide role.
- The users and API keys lists show a user or key with no server-wide role
  as having namespace roles only.
- The namespaces page shows admins:
  - missing namespaces
  - unattached state directories, to restore or delete
  - the migration report: what moved, then each group that needs
    attention, with its title, what to do, and its items
  - each file that runs in place, with a note that moving it changes its
    working directory
  - the warning that `<namespaces_dir>` and `<dags_dir>` are on different file
    systems
  - for a migrated namespace that has a `base.yaml` of its own, the global
    base config settings to add to it
- The Library page lists the library DAGs. Every user can read them; only
  admins change them. A library DAG that sets a schedule carries the
  warning `dagu validate` gives: the schedule never starts a run.
- The git sync page of every namespace, the default one included, sets up
  and changes its git sync. When `git_sync` in `config.yaml` sets the
  default namespace's, the page shows its settings without letting them
  change, and names `config.yaml`.

### Releases That Named It Project

Releases before the rename called a namespace a project. An install that
turned them on under that name keeps working, and each old name below is
read as its new one. A config key, flag, variable, or command read under its
old name logs a warning that it is read so until v3.1. A config key set
under both names is an error, except `paths.namespaces_dir`: there the
source of higher precedence wins (a flag, Dagu Desktop's profile, a
variable, then a config file), and both names from the same kind of source
are an error.

- `paths.projects_dir`, `DAGU_PROJECTS_DIR`, and `--projects-dir` are read
  as `paths.namespaces_dir`. While `paths.namespaces_dir` is not set and its
  default folder does not exist, an existing `projects` folder beside it is
  `<namespaces_dir>`, with a warning, unless it is the `projects` state
  folder of `paths.data_dir`.
- `project_mappings` and `default_project_access` of OIDC and proxy
  authentication are read as `namespace_mappings` and
  `default_namespace_access`, and the `project` field of a grant as
  `namespace`. So are `DAGU_AUTH_OIDC_PROJECT_MAPPINGS`,
  `DAGU_AUTH_OIDC_DEFAULT_PROJECT_ACCESS`,
  `DAGU_AUTH_PROXY_PROJECT_MAPPINGS`, and
  `DAGU_AUTH_PROXY_DEFAULT_PROJECT_ACCESS`.
- `--project` is read as `--namespace`, `DAGU_PROJECT` as `DAGU_NAMESPACE`
  when that is not set, and `dagu project` as `dagu namespace`. When
  `DAGU_NAMESPACE` and `DAGU_PROJECT` name different namespaces, a command
  without `--namespace` fails. A step gets `DAGU_PROJECT` beside `DAGU_NAMESPACE`, with one value.
- The API, `/events/stream` included, reads `?project=` as `?namespace=`
  and a path under `/projects` as the same path under `/namespaces`. A
  request whose `project` and `namespace` name different namespaces gets
  `400`. User, API key, and service account requests read `projectGrants`
  as `namespaceGrants`, each grant's `project` as `namespace`. A shared
  key's share request reads `projects` as `namespaces`, and the share
  responses repeat the list under `projects`. A request that gives both
  names with different values gets `400`.
- MCP tools read a `project` field, a resource URI's `?project=`, and a
  prompt's `project` argument as `namespace`. A tool call whose `project`
  and `namespace` differ is refused; a prompt given both uses `namespace`.
- Notification templates read `{{project.name}}` and
  `{{project.displayName}}`, a command channel gets `PROJECT_NAME` and
  `PROJECT_DISPLAY_NAME`, and each run of a webhook's default payload has
  `project` beside `namespace`.
- The user interface opens links with `?project=<name>` and pages under
  `/projects`, and keeps the namespace that the browser kept selected as a
  project.
- The first start renames the state that a release with projects kept:
  `<data_dir>/projects.json`, `<data_dir>/projects/`, each `project.json`
  in it, `<data_dir>/projects-removing/`, and `.projects/` under each path
  set apart become `namespaces.json`, `namespaces/`, `namespace.json`,
  `namespaces-removing/`, and `namespaces/`. The DAG directories of
  namespaces stay where they are.
- A worker keeps using the `@project-<id>` directory of a namespace's runs
  that a release with projects made, until it is renamed `@namespace-<id>`.
- Audit entries written with `project_id` and `project` are read as
  `namespace_id` and `namespace`. Users, API keys, and service accounts
  stored with `project_grants`, each grant with `project_id`, are read as
  `namespace_grants` and `namespace_id`.
- Records that a release with projects stored are read under their old
  keys too: the namespace registry, the migration report and workspace
  moves, queue items and indexes, admission records, restart backoff
  records, and the released stores of a service instance
  (`releasedProjects`).
- Names that stored state or other systems keep do not change: the report
  kind `cross-project-call`, the incident dedup keys, the slot keys of
  queues in distributed admission, the `project` and `projects` keys of
  distributed dispatch records and worker heartbeats, the `project` key of
  a browser session record, the `project` and `projects` keys of Dagu Cloud
  report state, and the lock file `project-git-sync.lock`.

The switch and the external authorization names are not read.
`experimental_projects` and `DAGU_EXPERIMENTAL_PROJECTS`, like
`experimental_namespaces`, are ignored, as namespaces are always on. The
external authorization hook sends only the new names: the resource type
`namespace`, the resource property `namespace`, and the actions
`namespaces.read` and `namespaces.write`. A policy written for the names of
releases with projects, `project`, `projects.read`, and `projects.write`,
must be renamed for v3.0.

### Migration

v3.0 migrates a v2 install on its first start, before it schedules or
serves anything. Every install migrates, with or without workspaces, since
the default namespace's state moves too.

#### First Start

- Every v2 server, scheduler, and coordinator is stopped before the first
  v3.0 start. Workers may keep running.
- The first v3.0 process to start for a `DAGU_HOME` migrates under a lock
  in `<data_dir>`. Other v3.0 processes wait for it. A worker, which keeps
  no state of its own, and a command that reads no state, such as
  `dagu version`, `dagu upgrade`, or a command group such as `dagu nodes`
  run without a subcommand, which prints its help, neither migrate nor
  wait.
- Migration waits while a v2 scheduler or coordinator is in the service
  registry, and logs what it waits for. A v2 server has no service registry
  entry, so migration cannot detect one; stopping it is the operator's
  step.
- It then cancels every run whose process is still live, as `dagu stop`
  does, and moves a run's files only after its process exits. Until every
  such process exits, it moves nothing, and the health endpoint names each
  run it waits for. A run on a worker is marked cancelled, and the
  coordinator stops it when the worker next connects.
- A process killed during migration resumes it on its next start.
- Migration logs at info level only when it moves something, so the first
  command on a new install prints its own output alone.
- While migration waits or runs, the health endpoint of every v3.0 process,
  one that waits for another to migrate included, answers `200` and reports
  progress. Every other request gets `503`.
- Before it copies a state directory to another file system, migration
  checks free space there. When there is not enough, it moves nothing and
  waits: the health endpoint names the path and the space it needs, and
  migration starts once there is room. The process does not exit.
- The embedded engine of the root Go package has no namespaces and does not
  migrate. It refuses a data directory whose migration has finished, since
  a server would not see the runs it records there.
- Downgrading after migration is not supported. Going back to v2 means
  restoring `<data_dir>` and the DAG directories from a backup taken before
  the upgrade.

#### What Moves

| v2 | v3.0 |
| --- | --- |
| Workspace `X` | Namespace `X` in the registry, with a new ID |
| DAG labelled `workspace=X`, where `X` is a v2 workspace | Namespace `X`'s DAG. Its file stays where it is and runs in place. Its runs, logs, artifacts, DAG state, suspend flags, and DAG settings move to `X`'s state directories |
| DAG without a `workspace` label | The default namespace's DAG. Its file stays in `<dags_dir>`. Its runs, logs, and state move to the default namespace's state directories |
| On an install with workspaces, DAG whose `workspace` label is not a valid workspace name, has two values, or names no v2 workspace | Recorded, and does not load. Its file stays in `<dags_dir>`, and its runs and state move to the default namespace's state directories. See [Unsettled Labels](#unsettled-labels) |
| On an install without workspaces, DAG with a `workspace` label | Recorded. The default namespace's DAG, which loads and is scheduled, hidden from a user whose only role there is the fallback grant. See [Unsettled Labels](#unsettled-labels) |
| File with several documents | The first document decides the file's namespace. See [Files With Several Documents](#files-with-several-documents) |
| DAG under `paths.alt_dags_dir` | A library DAG, in place |
| Global base config (`paths.base_config`) | The default namespace's base config, at the same path |
| `<dags_dir>/workspaces/X/base.yaml` | Stays where it is. See [Base Config of Migrated Namespaces](#base-config-of-migrated-namespaces) |
| `<dags_dir>/skills/` | The default namespace's skills, in place |
| Secrets and profile entries of `X` | Namespace `X`'s secrets and profiles, still encrypted with the server's key |
| Notification routes and incident policies of `X` | Namespace `X`'s routes and policies |
| Global secrets, profiles, profile defaults, notification routes, and incident policies | The default namespace's. See [Settings of Migrated Namespaces](#settings-of-migrated-namespaces) |
| Notification channels, notification settings, and incident providers | Server-wide |
| Connections of `X`, and of DAGs without a `workspace` label, with their token state and tool catalogs | Namespace `X`'s connections, and the default namespace's, in its `settings/`. OAuth apps and the notification connection stay server-wide. See [Spec 107](107-connections.md#v30) |
| Per-DAG wiki directory `<wiki>/X/<dag>`, and pages under `<wiki>/X/` | Namespace `X`'s wiki, read and written where it is |
| User or API key with roles in `X` | Grants on namespace `X` |
| User or API key with `workspace_access.all: false` | No server-wide role, and `viewer` on the default namespace |
| `workspace_mappings`, `default_workspace_access` | Read as `namespace_mappings` and `default_namespace_access` until v3.1 |
| `workspace` label | An ordinary label, apart from the two rules in [`workspace` Labels After Migration](#workspace-labels-after-migration) |

`<wiki>` is the default namespace's wiki directory.

Rules:

- Migration moves no DAG file, base config file, wiki page, or skill, and
  edits none. It writes the registry and moves state, and makes each
  namespace's DAG directory, `<namespaces_dir>/<name>/`, as
  [Create](#create) does. The directory starts empty, so a workspace with
  no DAG files becomes an active namespace, not a missing one. When the
  directory cannot be made, as in a read-only `<namespaces_dir>`, the
  upgrade goes on: the server logs a warning that names the directory, and
  the namespace's files still run in place.
- A DAG outside the library that ran on v2 runs on v3.0 from the same file,
  in the same working directory, under the same name, with the same base
  config, secrets, profile, notification routes, and incident policies.
- One exception is a DAG that v2 found through a symbolic link out of
  `<dags_dir>`. Discovery does not follow that link, so the DAG is not
  listed or scheduled until its file moves into a DAG directory. The
  preview and the report list it.
- The other exceptions are a DAG with an
  [unsettled label](#unsettled-labels), a later document of a
  [file with several documents](#files-with-several-documents), and a
  workspace DAG whose name a DAG in `<namespaces_dir>/X/` already has when
  migration runs. In the last case, the DAG in `<namespaces_dir>/X/` runs, as
  [Files That Run in Place](#files-that-run-in-place) says, and the preview
  and the report list the pair before and after the upgrade.
- A DAG under `paths.alt_dags_dir` that v2 scheduled because
  `alt_dags_dir` lay inside `dags_dir` is a library DAG and is not
  scheduled. Moving its file into a namespace schedules it again. The preview
  and the report list it.
- A DAG of a namespace other than the default namespace that names a skill
  fails validation until its namespace has that skill, since the skills of
  `<dags_dir>/skills/` stay the default namespace's. The preview and the
  report list such a DAG.
- The default namespace's runs, DAG state, queues, suspend flags, DAG
  settings, and the rest of its state move from v2's directories in
  `<data_dir>`, and its logs from the default log directory, into its state
  directories.
- v2 keeps a DAG's runs, logs, artifacts, DAG state, slot index, and own
  queue by the DAG's name. When DAGs of more than one namespace have the same
  name, each run of that name moves with its logs, artifacts, and queue
  item to the namespace of the workspace that the run's labels name, or
  stays in the default namespace when they name none, as v2 showed the run
  to that workspace's users. The rest of the name's state stays in the
  default namespace, and the report lists the name.
- The runs of a name that a DAG file that fails to load has, or a file
  recorded for an unsettled `workspace` label, move by their labels in the
  same way, since such a file's label may not be the one its runs had.
  The rest of the name's state goes as for any other name.
- v2 keeps a DAG's suspend flag, DAG settings, notification routes,
  incident policies, scheduler record, and webhook by its file's name, so
  they move with the file to its namespace.
  When files of more than one namespace have the same name, they stay in the
  default namespace when it has such a file, else move to the namespace of the
  one whose path sorts first, so v2's webhook URL of the name keeps reaching a DAG
  that holds its webhook. A suspend flag is copied to each namespace with
  such a file, so no suspended DAG resumes. The report lists the name.
- A sub-DAG run's record stays in its root run, which moves to the root
  DAG's namespace. The sub-DAG run's logs and artifacts move with that
  record, also when the sub-DAG is another namespace's DAG.
- State moves by rename. A directory on another file system, such as one
  that `paths.queue_dir` placed, is copied.
- A v2 directory that is a symbolic link or a junction moves as a link.
  The state stays where the link leads, and the namespace's stores reach it
  through the link. When such a directory also holds state that stays, as
  the log directory holds the admin logs, the namespace's state moves within
  the link's target into `namespaces/default/`, and the namespace's directory
  is a link to it.
- In a [path set apart](#paths-set-apart), a DAG named `namespaces` shares
  its v2 folder with the namespaces' directories. What the DAG keeps there
  moves into `namespaces/default/namespaces/`, and the directories stay.
- Server-wide state that v2 keeps beside namespace state stays where it is:
  the admin logs in the log directory, and the notification channels,
  incident providers, and the scheduler's lock, pause flag, and restart
  backoff beside the default namespace's routes, policies, and scheduler
  state.
- Runs waiting in a queue keep their order. Those in a queue not defined
  in `config.yaml` move to their DAG's namespace's queue. Those in a queue
  defined in `config.yaml` move to `<data_dir>/server/` as runs of the
  namespace that holds their run, also on a data directory that an earlier
  v3.0 start migrated. An item whose run no namespace holds is logged
  with its file and does not run; the scheduler drops it as it drops any
  queued item whose run is gone.
- A schedule slot gets the same run ID on v3.0 as on v2, so a slot that ran
  before the upgrade does not run again after it.
- A DAG's scheduler watermark and its saved catch-up slots move with its
  state, and each namespace that migration makes gets v2's last scheduler
  tick. Its schedules, `catchup_window` included, go on from where v2 left
  them, as the default namespace's do, instead of replaying the whole window.
- Per-DAG webhook URLs keep their paths and tokens and reach the DAG in its
  namespace. See [Webhooks](#webhooks).

#### Files That Run in Place

- Each workspace DAG file runs in place. The registry records its path as
  namespace `X`'s. `X` lists, schedules, and runs it under the same name, with
  `X`'s settings, runs, and state. No other namespace reads it.
- Migration records only the files it finds. A file added later belongs to
  the DAG directory that holds it.
- The operator may move a file that runs in place to `<namespaces_dir>/X/` at
  any time, by hand or in git. The file then belongs to `X` by its
  directory, keeps its name and run history, and its record ends.
- While both files exist, the file in `<namespaces_dir>/X/` wins and the
  record ends. This also holds when the file in `<namespaces_dir>/X/` exists
  before migration runs.
- A DAG of the same name is a DAG file that discovery finds anywhere in
  `X`'s DAG directory with the recorded file's name, or a DAG with the
  recorded DAG's name.
- A record stays while its file is absent, as during a `git pull` or an
  editor's save that replaces the file. While the file is absent, the DAG
  is not listed or scheduled. When the file returns to the recorded path,
  it runs in place as `X`'s again.
- The namespaces page lists each record whose file is absent, and an admin
  can end it there. A record ends only when `X`'s DAG directory gets a DAG
  of the same name, or when an admin ends it.
- A DAG that sets no `working_dir` has its file's directory as its DAG
  working directory (Specs 013 and 035), so moving its file changes where
  it runs.
- `git_sync` keeps syncing `<dags_dir>`, the files that run in place
  included.

#### Base Config of Migrated Namespaces

- While namespace `X` has no `<namespaces_dir>/X/base.yaml`, it reads its base
  config in v2's order: the file at `paths.base_config`, then
  `<dags_dir>/workspaces/X/base.yaml`, then the DAG file. A change to the
  default namespace's base config then still reaches `X`.
- Once `<namespaces_dir>/X/base.yaml` exists, it alone is `X`'s base config.
- Only `<namespaces_dir>/X/base.yaml` is watched for `X`. The scheduler sees
  an edit to the other two files within five minutes; runs started by
  hand, the CLI, and the API see it at once.

#### Settings of Migrated Namespaces

- v2's global secrets, profiles, profile defaults, notification routes, and
  incident policies become the default namespace's.
- Namespace `X` also gets a copy of each global entry it inherited on v2:
  every global secret, profile, and profile default; the global routes when
  `X`'s route set has `inheritGlobal`; and the global policies when `X`'s
  policy set has `inheritParent`.
- An entry of `X`'s own with the same name stays as it is: a secret of the
  same ref, a profile of the same name, or a profile default of the same
  key.
- `X`'s profile defaults select the default profile that workspace `X`
  selected on v2.
- v2 chose a whole route set and a whole policy set. When `X`'s set
  inherited the global one, or `X` had none, `X` gets the global routes or
  policies; `X`'s own routes and policies, which v2 never applied, are
  dropped. When `X`'s set did not inherit, `X` gets its own set alone.
- Both inheritance flags are then dropped.
- The routes and incident policies of a single DAG move with its DAG
  settings, as [What Moves](#what-moves) says.
- A saved view of `X` moves to namespace `X`, where it serves the whole
  namespace. A view of every workspace, or of the DAGs without one, stays in
  the default namespace.
- A later change to a default-namespace entry does not reach its copies.
- `X`'s settings leave the default namespace's stores.

#### Wiki of Migrated Namespaces

- Namespace `X`'s wiki is `<wiki>/X/` until `<namespaces_dir>/X/wiki/` exists.
  Its pages keep their attachments, revisions, and page metadata.
- `<wiki>/X/` is the directory spelled exactly as `X`'s workspace name, as
  v2 matched it. On a file system that ignores case, it is the directory
  whose name matches without regard to case, unless another migrated
  namespace's workspace name differs from `X`'s only in case. `X`'s wiki is
  empty until that directory exists. The move and the warning below follow
  the same rule.
- The default namespace's wiki leaves `<wiki>/X/` out, compared without regard
  to case. Its lists, search, and reads show no page there, and a write
  there, including a rename into or out of it, is refused as a conflict.
- Once `<namespaces_dir>/X/wiki/` exists, `X` uses it alone. The default
  namespace's wiki still leaves `<wiki>/X/` out.
- To move `X`'s wiki, an admin moves the pages in `<wiki>/X/` to
  `<namespaces_dir>/X/wiki/` with any tool. No other step is needed.
- While `X` reads `<wiki>/X/`, its pages' attachments, revisions, and page
  metadata are kept with the default namespace's, under `X/`. The first time
  the server opens `X`'s wiki after `<namespaces_dir>/X/wiki/` exists, it
  moves them into `X`'s wiki: attachments to `.attachments/` in
  `<namespaces_dir>/X/wiki/`, and revisions and page metadata to `wiki/` in
  `X`'s `state/` directory. Each keeps its page's path under `<wiki>/X/`.
  - It moves them for every page under `<wiki>/X/`, including pages still
    there, so a page moved later keeps its history.
  - An attachment is renamed, or copied when the rename crosses file
    systems or mounts.
  - The revisions `X`'s wiki already has for a page stay, and the newest
    moved ones fill the rest of its 20; the others are dropped. A creation
    time `X`'s wiki already has for a page stays. An attachment of the same
    name with other content stays where it is, and the server logs a
    warning that names it.
  - When the move fails, `X`'s wiki request fails with the reason, and the
    next one tries again. An interrupted move finishes then.
- Pages left in `<wiki>/X/` once `<namespaces_dir>/X/wiki/` exists show in
  neither wiki. When the server first opens `X`'s wiki after each start, it
  logs a warning that names `<wiki>/X/` and the number of pages there.

#### Access After Migration

- Each user and API key can see and do what it could on v2, and no more,
  with four exceptions: every user can read a library DAG that carried a
  `workspace` label; a user limited to workspaces can read default-namespace
  DAGs through MCP, as through the UI on v2; a user with a role in the
  default namespace can read the runs of a DAG with an
  [unsettled label](#unsettled-labels), those made before migration and,
  for a file that still loads, those made after; and a user with a role
  in a root run's namespace can read the logs and artifacts of that run's
  sub-DAG runs made before migration, which move with the run's record,
  also when the sub-DAG is another namespace's. The report lists each of
  these.
- A user or API key limited to workspaces gets, for each workspace it had
  a role in, a grant with that role on the workspace's namespace, and a
  `viewer` grant on the default namespace. It keeps no server-wide role.
- The fallback grant is the `viewer` grant on the default namespace that
  stands for v2's view of the DAGs without a workspace: the one migration
  gives a user or API key limited to workspaces, and the one that
  `workspace_mappings` or `default_workspace_access: none` gives. It is
  stored as such, and a change to an API key that leaves the grant as it
  is keeps it so. Any other grant on the default namespace, and any
  server-wide role, is a real role there.
- A workspace name that migration changed reads, in `workspace_mappings`,
  as its namespace's name. A name in `workspace_mappings` names the namespace
  made from the v2 workspace of exactly that name, else the namespace of
  exactly that name, since v2 told workspace names apart by case. A name in
  `namespace_mappings` names the namespace of exactly that name, else the
  namespace of that name without regard to case.
- Each group in `workspace_mappings` also gives `viewer` on the default
  namespace, as v2 showed DAGs without a workspace to its users. `default`
  always names the default namespace.
- `default_workspace_access: none` gives a user no mapping matches `viewer`
  on the default namespace, as on v2. `default_namespace_access: none` gives
  that user no role.
- When neither default access key is set, the built-in default of proxy
  authentication keeps v2's meaning, `viewer` on the default namespace,
  beside `workspace_mappings`, and, when no mappings are set, on a data
  directory migrated from v2. Beside `namespace_mappings`, and on a data
  directory created by v3.0 or later, it gives no role. OIDC
  authentication's built-in default is `all` either way.
- The server warns at startup for each workspace key it reads, and names
  the namespace key and value to use instead. It does not suggest renaming
  `default_workspace_access: none`, which has no namespace key equivalent.
- While `workspace_mappings` is read, a matched global role applies in
  every namespace in place of the mapped grants, as on v2.

#### Names of Migrated Namespaces

- A workspace whose name breaks the [name rules](#names), `default` and two
  names that differ only in case included, becomes a namespace with a valid
  name made from the workspace name. The namespace keeps the workspace name as
  its display name.
- When that name is taken, a number is added to it.
- The name is made by dropping the characters before the first ASCII
  letter or digit and keeping the first 64 characters. A name is taken
  when a namespace has it, in any case, or a state directory of that name
  records a namespace. The number is added as `-2`, then `-3`, and so on.
- Workspaces whose names keep the rules and are free keep them before any
  other workspace gets a name, so `-ops` becomes `ops-2` while a workspace
  `ops` exists.
- No DAG name changes.

#### `workspace` Labels After Migration

- A `workspace` label places nothing. Apart from the two rules below, it is
  an ordinary label.
- A default-namespace DAG whose `workspace` label names a migrated namespace,
  by its name or by the v2 workspace name it came from, does not load, and
  the error names the namespace. Moving the file to `<namespaces_dir>/X/` or
  removing the label fixes it.
- A file that migration recorded for an
  [unsettled label](#unsettled-labels) on an install with workspaces does
  not load. One recorded on an install without workspaces loads, hidden
  as that section says.
- Both rules read the first document of a file. A later document's
  `workspace` label is an ordinary label.

#### Unsettled Labels

A `workspace` label is unsettled when its value is not a valid v2 workspace
name, when it has two different values, or when it names neither a v2
workspace nor a namespace that migration makes, as after a typo. On v2, only
users with access to every workspace saw such a DAG.

- On an install that had at least one workspace, migration records in the
  registry each DAG file in `<dags_dir>` whose first document has an
  unsettled label. A recorded file does not load, and the error names the
  label. Loaded in the default namespace, the DAG would be visible to every
  user with a role there.
- On an install that had no workspace, as when every workspace was
  deleted, every `workspace` label is unsettled, and
  migration records each DAG file in `<dags_dir>` whose first document
  has one. A recorded file loads and is scheduled in the default namespace,
  as on v2. A user or API key whose only role in the default namespace is
  the [fallback grant](#access-after-migration) does not see it: listings
  and searches, through the UI, the API, and MCP, leave it out, and a
  request for it gets `404`, as for a DAG that does not exist. Admins and
  every other role there see it as before.
- Only v2's default access keys and migration give the fallback grant, so
  such a record changes nothing on an install that never ran v2.
- Migration also records each DAG file in `<dags_dir>` that discovery
  leaves out, in a subdirectory while discovery is not recursive or in a
  hidden directory or one of `dag_discovery.skip_dirs`, whose first
  document has a `workspace` label, whatever its value, as on an install
  without workspaces. A link that discovery leaves out counts as the file
  in `<dags_dir>` it leads to, whatever that file's name. No DAG
  is listed or scheduled from such a file, but a lookup by path, as of a
  `dag.run` step, still reaches it, and a fallback-only caller gets `404`.
- Only migration records such files. A file added or labelled later is an
  ordinary default-namespace DAG, unless its label names a migrated namespace.
- A record ends when the file's first document has no `workspace` label,
  when the file moves into a namespace's DAG directory, or when an admin
  ends it on the namespaces page. The DAG then loads where its file is. The
  record stays while the file is absent.
- A later document of a file is never recorded, and its label is ordinary.
- The preview and the report list each recorded file, and how to settle
  it.

#### Files With Several Documents

On v2, a later document of a file loaded with its own `workspace` label's
base config. A file belongs to one namespace, so on v3.0:

- The first document decides the file's namespace: a migrated namespace when it
  carries that namespace's label, else the default namespace.
- A later document runs, as a child, in its caller's namespace with that
  namespace's base config, like any child in its caller's file.
- The preview and the report list each later document whose `workspace`
  label differs from the first document's, since its base config changes.

#### Report

Migration records a report before its first move, so the report describes
the install as v2 left it. When migration finishes, the server logs the
report, and the namespaces page shows it to admins. The report lists what
moved and each item that needs attention:

- each run that migration cancelled
- each namespace's files that run in place, and whether the namespace reads its
  base config in v2's order
- the number of each kind of setting that moved into each namespace from its
  workspace: secrets, profile defaults, notification routes, incident
  policies, and saved views
- each global entry copied into a workspace's namespace
- each workspace whose name broke the name rules, with its namespace's name
- each `dag.run` target that lands in another namespace
- each queue not defined in `config.yaml` that DAGs in different namespaces
  share
- each library DAG and its static callers, since a library DAG gets the
  caller's namespace base config
- each DAG under `paths.alt_dags_dir` that v2 scheduled because
  `alt_dags_dir` lay inside `dags_dir`, and that is no longer scheduled
- each DAG that v2 found through a symbolic link out of `<dags_dir>`, and
  that is no longer listed or scheduled
- each library DAG with a `workspace` label, which every user can now read
- each `dag.run` target that contains a variable, which migration cannot
  resolve
- each DAG file recorded for an unsettled `workspace` label, which does not
  load, or, on an install without workspaces, which users whose only role
  in the default namespace is the fallback grant do not see
- each later document of a file whose `workspace` label differs from the
  first document's
- each workspace DAG whose name a DAG in `<namespaces_dir>/X/` already has,
  so the file in `<namespaces_dir>/X/` runs in its place
- each DAG name that DAGs of more than one namespace share, whose state
  other than its runs stays in the default namespace
- each DAG file name that files of more than one namespace share

The report groups the items that need attention by kind. A kind does not
change between releases; the title and the text of what to do may. The
kinds are, in the order the report lists them:

| Kind | Items |
|------|-------|
| `path-overlap` | overlaps of paths that stop v3.0 from starting |
| `cancelled-run` | runs that migration cancelled |
| `renamed-workspace` | workspaces whose namespace has another name |
| `file-in-place` | files that run in place |
| `copied-global-setting` | global secrets, profiles, profile defaults, notification routes, and incident policies copied into the namespaces of workspaces |
| `library-in-dags-dir` | DAG files under `paths.alt_dags_dir` that v2 listed because it lay inside `<dags_dir>` |
| `link-out-of-dags-dir` | DAG files that v2 found through a symbolic link out of `<dags_dir>` |
| `labelled-library-dag` | library DAG files with a `workspace` label, in subdirectories too |
| `unsettled-label` | files recorded for an unsettled label, which do not load |
| `hidden-label` | files recorded for an unsettled label, which some users do not see |
| `later-document` | later documents with a `workspace` label that differs from the first document's |
| `shadowed-in-place` | workspace DAG files that a DAG in `<namespaces_dir>/X/` replaces |
| `missing-skill` | skills that a DAG of a migrated namespace names and the namespace lacks |
| `cross-project-call` | calls, such as `dag.run`, whose target lands in another namespace |
| `variable-call-target` | calls whose target contains a variable |
| `library-base-config` | library DAGs that a namespace other than the one whose base config they read on v2 calls, with those callers |
| `shared-dag-name` | DAG names that DAGs of more than one namespace share |
| `shared-dag-file-name` | DAG file names that files of more than one namespace share |
| `shared-queue` | queues not defined in `config.yaml` that DAGs of more than one namespace share |

The text of the report is not part of this contract. For example:

```text
dagu: made 2 workspaces into namespaces
  billing        12 DAGs, base config, 3 secrets, 1 incident policy
  ops            4 DAGs; workspace "-ops", which is not a valid name
needs attention:
  dag.run        billing/report calls sim/score in another namespace
  global copy    secret DB_PASS copied into billing and ops
  cancelled      2 runs that were still running
```

#### Preview

- `dagu migrate workspaces` prints what the first start would do and
  changes nothing on disk: it takes no lock and creates no file or
  directory. It can run against a live v2 install, or a copy of one.
- It decides the names, the files that run in place, and the records of
  unsettled labels with the same planning as the first start, so it shows
  what the first start makes of the install as it is when it runs.
- It exits `0` whether or not items need attention, and non-zero only when
  it cannot read the install.
- Once migration has finished, it prints the report that migration
  recorded, or says that the install is migrated when it has none, and
  changes nothing. While a migration that has moved state has not
  finished, it refuses, since the next start finishes that migration.
- Like every local command, it refuses a context other than the local one,
  whether `--context` or the current context selects it.
- It shows the names and display names of the namespaces, the moves, each
  path that moves, and every item the report would list as needing
  attention. In place of cancelled runs, it lists the runs that are live
  when it runs.
- It also lists each [overlap of paths](#overlapping-paths) that would stop
  v3.0 from starting, and does not refuse to run because of one.

## Constraints

- Each server, scheduler, and coordinator process stats the registry once
  every 5 seconds, whatever the number of namespaces, and reads it only when
  it changed.
- A namespace with no restart policy runs no restart scanner, a namespace with
  no open backfill runs no backfill dispatcher, and a namespace with no DAG
  that watches a folder runs no folder watcher.
- The scheduler writes a namespace's watermarks only when one changed.
- One file watcher covers `<namespaces_dir>`, whatever the number of namespaces.
- Admitting a run to a queue defined in `config.yaml` reads that queue's
  store in `<data_dir>/server/` and no namespace's process heartbeats.
- Search reads one index per namespace the caller can see, only when a caller
  asks.
- A page subscribes only to the live updates of the namespace it shows. Live
  update topics of DAGs with the same name in two namespaces never mix.
- A namespace without git sync does no git work. A namespace with auto sync
  fetches its repository once per interval.
- Each namespace's caches keyed by DAG or run keep the bounds the default
  namespace's caches have.
- The namespace ID adds 36 bytes to each dispatch task, lease, status report,
  and audit entry. A run record gains nothing.
- Migration costs one rename per moved directory, not one write per stored
  run.

## Errors

### Names and Create

- Create with a name that breaks the [name rules](#names) is refused and
  changes nothing.
- Create with the name of an existing namespace, in any case, is refused.
- Create while a state directory of that name records another ID is
  refused until an admin restores or deletes that state directory.
- Create is refused when the namespace's DAG directory would be, or contain,
  a [protected path](#protected-paths).

### Delete

Delete is refused, and changes nothing, when:

- the namespace is the default namespace;
- the namespace has a run that is not finished;
- a git checkout tracks files in the namespace's DAG directory;
- the registry records a file that runs in place as the namespace's;
- the namespace's DAG directory or one of its state directories is or
  contains a [protected path](#protected-paths);
- the namespace was made by migration and `<wiki>/X/`, the wiki folder of its
  v2 workspace, holds pages;
- a live server, scheduler, or coordinator has not released the namespace
  within 45 seconds;
- another create or delete of a namespace runs for more than 10 seconds.

Create is also refused, and changes nothing, while another create or
delete of a namespace runs for more than 10 seconds.

### Choosing a Namespace

- A CLI command whose `--namespace` or `DAGU_NAMESPACE` names no registered
  namespace fails and changes nothing. The error says which of the two named
  it and that `dagu namespace list` lists the namespaces.
- A CLI command given by path a DAG file of a namespace other than the
  addressed one refuses it, and the error names the file's namespace.
- A command that serves every namespace fails when given `--namespace`.
- A command or request that would start a run in a namespace marked deleting
  is refused.
- An API request that names a namespace the caller cannot see, or one that
  does not exist, gets `404`.
- An API request for a DAG the namespace lacks gets `404`, and the error
  names the namespaces the caller can see that have a DAG of that name.
- An API request that names a namespace on a path that takes no `namespace`
  parameter gets `400`.
- An API request for a namespace the caller can see whose stores the server
  cannot open gets `503`.

### Loading

- A `dag.run` target in another namespace is a load error that names both
  namespaces. The step fails.
- A `dag.run` target found in neither the caller's namespace nor the library
  is a load error that names the caller's namespace and the library. The step
  fails.
- A default-namespace DAG whose `workspace` label names a migrated namespace,
  by its name or by the v2 workspace name it came from, does not load, and
  the error names the namespace.
- A DAG file that migration recorded for an unsettled `workspace` label,
  on an install with workspaces, does not load, and the error names the
  label.
- An explicit start of a library DAG in a namespace that has a DAG of the
  same name is refused.
- A library DAG with a `schedule` loads with a validation warning and is
  not scheduled.

### Distributed Execution

- The coordinator refuses a call without a namespace ID for a task of a
  namespace other than the default namespace.
- A v3.0 coordinator gives a worker that does not serve namespaces no task
  of a namespace other than the default namespace. The coordinator logs
  why, and the workers page shows it.
- A v3.0 worker takes no task from a coordinator that does not serve
  namespaces. It logs why, and once it has its credential,
  `dagu worker --check` reports it.

### Git Sync

A change of a namespace's git sync settings is refused with `400`, and
changes nothing, when:

- its path or inventory file is not inside the repository: it starts
  with `/` or a drive, or `..` leads out of the repository's root;
- its path or inventory file holds `\`: folders are separated with `/`,
  so the path reads the same on every server;
- its path or inventory file lies in a `.git` folder, in any case, where
  a clone keeps Git's own files;
- its inventory file is the repository's root;
- its path or inventory file names files that `git_sync` syncs in another
  case than the repository spells them;
- its path is itself a DAG or page that `git_sync` syncs, not a folder;
- its path is, holds, or lies in the `wiki/` or legacy `docs/` folder that
  `git_sync` syncs for the default namespace from the same repository;
- its repository is `git_sync`'s named with another host name or port,
  such as `ssh.github.com` for `github.com` or a host alias of the SSH
  config, which `git_sync` would not leave out;
- its path is, holds, or lies in the path that another namespace syncs from
  the same branch of the same repository, as this server knows it or as
  another server sharing the data directory saved it;
- its inventory file lies in the path that another namespace syncs from the
  same branch of the same repository, or its path holds the inventory file
  of such a namespace, so one namespace's users could change the other's node
  inventories;
- its repository URL carries a token or password.

The error names the conflict and how to fix it.

- A change of `git_sync`'s settings through the API is refused with `400`
  when a namespace's git sync, other than one already stopped by a
  conflict, would conflict with it in the same ways.
- When `git_sync` conflicts with a namespace's saved git sync in those
  ways, as when `git_sync` is turned on in `config.yaml` after the
  namespace's settings were saved, the namespace's git sync does not run. The
  server logs the conflict once. `git_sync` keeps running and keeps the
  namespace's path. The namespace's sync status reports the conflict and how
  to fix it, and each pull or push of the namespace answers `409` with the
  same text.
- When two namespaces' saved git syncs conflict in those ways, as when
  servers sharing the data directory saved them at once, the namespace
  first by name runs and the other is handled as one in conflict with
  `git_sync`.
- A sync status and error never show the credentials that the repository
  URL carries; a URL that does not parse is named without all that may be
  them. A last error saved with a repository URL that has since changed
  shows no credentials of that URL either. Neither shows the token, also
  where the server's error response repeats it.
- A pull or push of a namespace whose git sync is off answers `503`, and the
  error says that an admin turns it on in the namespace's settings.

### Startup

- When a DAG root overlaps state or another DAG root, as
  [Overlapping Paths](#overlapping-paths) lists, the process refuses to
  start and names the paths.
- When `<namespaces_dir>` and `<dags_dir>` are on different file systems, the
  server logs a warning.
- When `paths.queue_dir`, `paths.suspend_flags_dir`, `paths.proc_dir`, or
  `paths.event_store_dir` is set, the server logs a warning. It uses no path
  that only migration reads. See
  [Paths That Only Migration Reads](#paths-that-only-migration-reads).

### Migration

- While migration waits or runs, the health endpoint answers `200` with
  progress, and every other request gets `503`.
- When free space is short, migration moves nothing and waits, and the
  health endpoint names the path and the space it needs.
- A killed migration resumes on the next start.

## Examples

Each example starts from `DAGU_HOME=/srv/dagu`, with the default paths,
`paths.alt_dags_dir: /srv/dagu/library`, and these namespaces registered:
`default`, `intraday`, and `day-ahead`.

```text
/srv/dagu/
  base.yaml
  dags/
    cleanup.yaml
  namespaces/
    intraday/
      base.yaml
      forecast.yaml
    day-ahead/
      auction.yaml
  library/
    ABC.yaml
```

### Layout

The state directories are `/srv/dagu/data/namespaces/default/`,
`/srv/dagu/data/namespaces/intraday/`, and
`/srv/dagu/data/namespaces/day-ahead/`. Each records its namespace's ID and
name. Nothing is written under `/srv/dagu/namespaces/`.

With `paths.log_dir: /var/log/dagu`, the logs of `intraday` are under
`/var/log/dagu/namespaces/intraday/`, and that directory records the ID and
name of `intraday`.

The library DAGs that run in `intraday` keep their runs in
`/srv/dagu/data/namespaces/intraday/library/`, and, with
`paths.log_dir: /var/log/dagu`, their logs in
`/var/log/dagu/namespaces/intraday.library/`.

`forecast` runs with `/srv/dagu/namespaces/intraday/base.yaml`, then
`forecast.yaml`. `auction` runs with no base config. `cleanup` runs with
`/srv/dagu/base.yaml`, then `cleanup.yaml`.

### Choosing a Namespace in the CLI

| Current directory | Command | Addressed namespace |
| --- | --- | --- |
| `/srv/dagu/namespaces/intraday` | `dagu start forecast` | `intraday` |
| `/srv/dagu/namespaces/intraday` | `dagu start --namespace day-ahead auction` | `day-ahead` |
| `/tmp` | `DAGU_NAMESPACE=Intraday dagu start forecast` | `intraday` |
| `/tmp` | `dagu start cleanup` | `default` |
| `/srv/dagu/namespaces` | `dagu start cleanup` | `default` |

`dagu start --namespace day-ahead /srv/dagu/namespaces/intraday/forecast.yaml`
fails, and the error names `intraday`.

`dagu start --namespace nowhere cleanup` fails and starts no run.

### A Library DAG Called From Two Namespaces

```yaml
# /srv/dagu/namespaces/intraday/forecast.yaml
steps:
  - id: facility
    action: dag.run
    with:
      dag: ABC
```

```yaml
# /srv/dagu/namespaces/day-ahead/auction.yaml
steps:
  - id: facility
    action: dag.run
    with:
      dag: ABC
```

A run of `forecast` records a child run of `ABC` in `intraday`, which uses
`/srv/dagu/namespaces/intraday/base.yaml` and the secrets of `intraday`. A
state step of `ABC` with `scope: dag` keeps its value in the library
directories of `intraday`; one with `scope: root_dag` shares the value of
`forecast`'s run. A
run of `auction` records a child run of `ABC` in `day-ahead`. A user with a
role only in `day-ahead` sees the second child run and gets `404` for the
first.

`ABC` is not listed among the DAGs of `intraday` or `day-ahead`, and is not
scheduled.

### A Namespace DAG Shadows a Library DAG

After the operator adds `/srv/dagu/namespaces/intraday/ABC.yaml`:

- `forecast`'s `dag.run` of `ABC` runs the namespace's `ABC`, which has no
  runs and no DAG state.
- The runs of the library `ABC` in `intraday` stay reachable with `library`
  beside `namespace`.
- An explicit start of the library `ABC` in `intraday` is refused.
- `auction`'s `dag.run` of `ABC` still runs the library `ABC` in
  `day-ahead`.

### `dag.run` Across Namespaces

```yaml
# /srv/dagu/namespaces/day-ahead/auction.yaml
steps:
  - id: forecast
    action: dag.run
    with:
      dag: forecast
```

`forecast` is in neither `day-ahead` nor the library. The step fails with a
load error that names `day-ahead` and the library. The same target given as
`/srv/dagu/namespaces/intraday/forecast.yaml` fails with a load error that
names `day-ahead` and `intraday`.

### Names

- `dagu namespace create weather` creates `weather` with display name
  `weather`, and creates `/srv/dagu/namespaces/weather/`.
- Then `dagu namespace create Weather` is refused.
- `dagu namespace create -- -ops`, `dagu namespace create default`, and
  `dagu namespace create con` are refused by the name rules, and create no
  directory. Without `--`, the CLI reads `-ops` as flags.

### Overlapping Paths

- With `DAGU_HOME=/data`, `paths.data_dir: /data`, and no
  `paths.namespaces_dir`, `<namespaces_dir>` is `/data/namespaces`, which is
  `<data_dir>/namespaces/`. Every process refuses to start and names both
  paths.
- Adding `paths.namespaces_dir: /data/dag-namespaces` lets it start.

### Delete

- With a run of `auction` queued, deleting `day-ahead` is refused. The
  namespace keeps its directory, state, and grants, and is no longer marked
  deleting.
- When every run of `auction` has finished, deleting `day-ahead` removes
  `/srv/dagu/namespaces/day-ahead/`, `/srv/dagu/data/namespaces/day-ahead/`,
  the grants on `day-ahead`, and its registry entry. Each API key whose
  only role was a grant on `day-ahead` is removed.
- Deleting `default` is refused.

### Migrating a Workspace

A v2 install has workspace `billing` and these files:

```text
/srv/dagu/dags/
  cleanup.yaml               no workspace label
  invoices.yaml
  workspaces/billing/base.yaml
```

```yaml
# /srv/dagu/dags/invoices.yaml
labels:
  - workspace: billing
steps:
  - run: ./send-invoices.sh
```

After the first v3.0 start:

- The registry holds `default` and `billing`, each with a new ID.
  `billing`'s record names its v2 workspace and records
  `/srv/dagu/dags/invoices.yaml` as a file that runs in place.
- `invoices` is listed, scheduled, and run only in `billing`, under the
  name `invoices`, from `/srv/dagu/dags/invoices.yaml`. It runs with
  `/srv/dagu/base.yaml`, then `/srv/dagu/dags/workspaces/billing/base.yaml`,
  then `invoices.yaml`.
- The past runs of `invoices` are in `/srv/dagu/data/namespaces/billing/`, and
  their logs open as before. The past runs of `cleanup` are in
  `/srv/dagu/data/namespaces/default/`.
- No file under `/srv/dagu/dags/` changed.
- After the operator moves `invoices.yaml` to
  `/srv/dagu/namespaces/billing/invoices.yaml`, `invoices` keeps its name and
  runs in `billing`, and its record ends.
- After the operator adds `/srv/dagu/namespaces/billing/base.yaml`,
  `invoices` runs with that file, then its DAG file.
- A new file `/srv/dagu/dags/payroll.yaml` with the label
  `workspace: billing` does not load, and the error names `billing`.

### A Workspace Name That Breaks the Rules

A v2 workspace `-ops` becomes namespace `ops` with display name `-ops`. The
report and the preview both list it. `workspace_mappings` that name `-ops`
grant the same access on `ops` until v3.1.
