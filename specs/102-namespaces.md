# Spec 102: Namespaces

A namespace is a part of a Dagu server with its own DAGs, runs, settings and wiki. Several teams can share one
server: each team works in its own namespace, and people see only the namespaces in which they have a role.

Every server has a namespace named `default`. A server that needs only one namespace never has to name it.

## Scope

This spec defines:

- what a namespace separates, and what all namespaces of a server share
- the DAG directory, the settings and the queues of a namespace
- the library, whose DAGs every namespace can call
- how a command, a step, a request, a webhook and the UI choose a namespace
- roles in a namespace
- how admins create, delete and restore a namespace
- git sync of a namespace
- the migration of a v2 server, whose workspaces become namespaces

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Connections of a namespace | [Spec 107](107-connections.md#ownership) |
| Model API keys that several namespaces share | [Spec 093](093-model-connections.md#shared-keys) |
| Workload identities | [Spec 116](116-workload-identity.md) |
| Secret providers | [Spec 069](069-secrets-providers.md) |
| Profiles | [Spec 070](070-runtime-profiles.md) |
| Skills | [Spec 096](096-skills.md) |
| A2A agents | [Spec 111](111-a2a-agents.md#namespaces) |
| Node inventories and trusted host keys | [Spec 088](088-node-inventory.md#namespaces) |
| Named sandboxes | [Spec 117](117-sandbox.md) |
| API keys and service accounts | [Spec 112](112-api-keys-and-service-accounts.md) |
| Workers and how they connect | [Spec 108](108-peer-transport.md) |
| Business calendars | [Spec 084](084-business-calendars.md) |
| Several schedulers for one server | [Spec 085](085-scheduler-ha.md) |
| Backfills | [Spec 086](086-backfill.md) |
| Workflow tests | [Spec 101](101-workflow-tests.md) |
| MCP server and tools | [Specs that MCP links to](#mcp) |

Dagu has no way to call a DAG of another namespace with `dag.run`, to move a DAG to another namespace together
with its runs, or to list the DAGs of all namespaces on one page.

The [design document](../rfcs/003-projects.md) gives the reasons behind namespaces.

## Which part to read

| You want to | Read |
| --- | --- |
| Know what a namespace keeps apart, and what it does not | [What a namespace separates](#what-a-namespace-separates) |
| Write and run a DAG in a namespace | [For authors](#for-authors) |
| Share a DAG between namespaces | [Library](#library) |
| Create namespaces, or give people access | [For admins](#for-admins) |
| Keep the DAGs of a namespace in a repository | [Git sync](#git-sync) |
| Upgrade a v2 server | [Migration from v2](#migration-from-v2) |
| Call the API | [For clients](#for-clients) |
| Read or write a script or another file of the DAG directory | [Files of the DAG directory](#files-of-the-dag-directory) |

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Child run**: a run of a DAG that a step of another run starts, such as with `dag.run`.
- **Base config**: settings that all DAGs of a namespace share.
- **Default namespace**: the namespace named `default`.
- **DAG directory**: the folder that holds the DAG files of a namespace.
- **Library**: a folder of DAGs that every namespace can call. The setting `paths.alt_dags_dir` names it.
- **Server-wide role**: a role that counts in every namespace.
- **Grant**: a role in one namespace. It belongs to a user, a group, an API key or a service account.
- **Worker** and **coordinator**: a worker is a Dagu process that runs steps on another host. The coordinator
  is the Dagu process that sends runs to the workers.
- **Workspace**: in Dagu v2, the DAGs with the same `workspace` label, with their settings and their users.
  Namespaces replace workspaces.
- **To run in place**: a DAG file runs in place when it belongs to a namespace but lies outside its DAG
  directory. Only the [migration](#files-that-run-in-place) makes such files.

Three settings appear in paths. The Dagu home is the folder that `DAGU_HOME` or `--dagu-home` names, or else
`~/.dagu`:

| Written as | Setting | Default |
| --- | --- | --- |
| `<dags_dir>` | `paths.dags_dir` | `dags` in the Dagu home |
| `<namespaces_dir>` | `paths.namespaces_dir` | `namespaces` in the Dagu home |
| `<data_dir>` | `paths.data_dir` | `data` in the Dagu home |

Without a Dagu home, `<namespaces_dir>` is the folder `dagu/namespaces` in the XDG config directory, such as
`~/.config/dagu/namespaces`.

## What a namespace separates

### Example: one server, two teams

```text
/srv/dagu/                      the Dagu home
  base.yaml                     base config of the default namespace
  dags/                         DAG directory of the default namespace
    cleanup.yaml
  namespaces/
    intraday/                   DAG directory of the namespace intraday
      base.yaml
      forecast.yaml
    day-ahead/                  DAG directory of the namespace day-ahead
      auction.yaml
  library/                      the library, set with paths.alt_dags_dir
    ABC.yaml
```

- `forecast` belongs to `intraday`, because its file lies there. No setting or label in the file decides it.
- `forecast` runs with the base config and the secrets of `intraday`. `auction` runs with those of
  `day-ahead`, which has no base config.
- A person with a role only in `day-ahead` sees `auction` and its runs. For this person, `intraday` does not
  exist.
- Both teams can call `ABC`. Each team sees only the runs of `ABC` that its own namespace started.

The other examples in this spec use this server.

### Own and shared

| | Each namespace has its own | All namespaces share |
| --- | --- | --- |
| DAGs | DAG files, DAG settings, suspended DAGs, pins, saved views | The library |
| Runs | Runs, run events, logs, artifacts, DAG state, recordings of steps, browser profiles, backfills, incidents | |
| Settings | Base config, secrets, profiles, notification routes, incident policies, connections | Notification channels, notification settings, incident providers, OAuth apps, business calendars |
| Queues | Every queue that `config.yaml` does not define | The queues that `config.yaml` defines |
| Content | Wiki, skills, A2A publishing files | |
| Git | Git sync settings and sync state | |
| Hosts | Node inventories, trusted host keys | Workers, coordinators, remote nodes, the scheduler and its pause |
| Access | Grants, webhooks with their URLs and tokens | Users, API keys, service accounts, sign-in methods |
| Server | | `config.yaml`, encryption key, license, audit log, connection to Dagu Cloud |

Namespaces do not inherit settings from the server or from each other. A change in one namespace never changes
what the DAGs of another namespace run with.

A setting that a DAG runs with belongs to a namespace. Business calendars are the one exception. A calendar
that a DAG of any namespace uses cannot be deleted. The error names only the DAGs that the caller can see.

### What namespaces do not protect against

Namespaces separate the people who work through the UI, the API and MCP. They do not separate the code that
runs in DAGs.

- **DAG files.** Whoever can change the DAG directory of a namespace runs code with the secrets of that
  namespace.
- **The library.** Whoever can change the library runs code with the secrets of every namespace that calls it.
- **Steps.** A step runs with the permissions of the Dagu process that starts it. On the server and on a
  worker, these permissions reach the runs, the data and the secrets of every namespace.
- **Workers.** All workers that connect with the shared peer token have the same credential. Dagu trusts such
  a worker when it says for which run it asks. A worker with its own certificate is limited to the runs that
  the certificate accepted ([Spec 108](108-peer-transport.md)).
- **The server's host.** A local `dagu` command checks no role. Whoever can run it on the files of the server
  reaches every namespace.

Teams that must not reach each other's DAGs, data or secrets need separate Dagu servers.

## Names

The name of a namespace is also the name of a folder, so it works on macOS, Windows and Linux:

- It has 1 to 64 characters: ASCII letters, digits, `_` and `-`. It starts with a letter or a digit.
- It is not `default`, and not a device name of Windows: `con`, `prn`, `aux`, `nul`, `com0` to `com9`, or
  `lpt0` to `lpt9`.
- It is unique. Upper and lower case make no difference, also for the names above.
- It never changes.

| Name | Valid | Reason |
| --- | --- | --- |
| `day-ahead`, `ETL_2` | Yes | |
| `-ops`, `_internal` | No | Starts with neither a letter nor a digit |
| `my.namespace` | No | `.` is not allowed |
| `天気予報` | No | Only ASCII letters and digits are allowed |
| `Weather`, while `weather` exists | No | The names differ only in case |

Where you type a name, upper and lower case make no difference. Dagu then uses the spelling with which the
namespace was created.

**Display name.** Each namespace has a display name: any text of up to 200 characters. It is the name until an
admin changes it. The pages of the UI show the display name. Commands, requests, links and folders use the
name.

**A name used again.** A namespace that was deleted and created again is a new namespace. It gets none of the
grants, runs, audit entries or Dagu Cloud history of the old one, because Dagu gives each namespace an ID of
its own. The UI never shows this ID.

## For authors

### DAG directory

| | Default namespace | Any other namespace |
| --- | --- | --- |
| DAG files | `<dags_dir>` | `<namespaces_dir>/<name>/` |
| Base config | The file at `paths.base_config` | `base.yaml` at the top of the DAG directory |
| Wiki | [The wiki folder of v2](#the-default-namespace) | `wiki/` at the top of the DAG directory |
| Skills | `skills/` at the top of the DAG directory | `skills/` at the top of the DAG directory |
| A2A publishing files | `paths.a2a_dir` | `a2a/` at the top of the DAG directory |

- Dagu finds DAG files in every namespace by the same `dag_discovery` settings. It looks for no DAG in the
  files and folders of the other rows.
- Dagu never follows a symbolic link out of a DAG directory or out of the library. For a link that stays
  inside, the setting `dag_discovery.symlinks` decides.
- When the DAG directory of one namespace lies inside that of another, each file belongs only to the inner
  one. The same holds for the library.
- Dagu keeps no runs, logs or other data in a DAG directory. So the folder can be a git checkout.

### DAG names

A DAG name is unique in its namespace. Two namespaces can each have a DAG of the same name, with its own runs.

The name of a file in a subfolder does not include the folder: `etl/daily.yaml` is `daily`. Dagu finds it when
`dag_discovery.recursive` is on. A command that loads the file, such as `dagu start`, needs the path without
the ending: `etl/daily`. A command that reads runs, such as `dagu status`, needs the name `daily`.

A DAG file that you move to the directory of another namespace starts there without runs. Its earlier runs
stay in the old namespace.

### Settings

A run uses the settings of its namespace. It does not matter whether a person, a schedule, a retry, a queue or
another DAG started it.

| Setting | What a run uses |
| --- | --- |
| Base config | The [base config](#base-config) of the namespace, then the DAG file |
| Secret | The secret of that name in the namespace |
| Profile | The profile defaults of the namespace, then the selected profile of the namespace. A run that selects none uses the default profile of its DAG, or else the one that the profile defaults select |
| Connection | The connection of that name in the namespace |
| Notification routes | The routes of the namespace. They send to server-wide channels |
| Incident policies | The policy of the DAG, which inherits that of the namespace. Policies name server-wide providers |

A credential for several namespaces belongs in an external secret provider, to which the DAGs of each
namespace refer. A model API key that no DAG reads is a [shared key](093-model-connections.md#shared-keys).

**Notifications name the namespace.** This holds for every namespace except the default one:

| Part of a notification | Content |
| --- | --- |
| Default title, such as the subject of an email | `<display name> / <title>` |
| Default text | Starts with `Namespace: <display name>` |
| Default payload of a webhook channel | Each run has `namespace`, the name of the namespace |
| Your own template for a subject or message | Starts in the same way as the default, unless the template uses one of the fields below. A message that is a whole HTML document stays as you wrote it |

Templates can use `{{namespace.name}}` and `{{namespace.displayName}}`, also in the default namespace. A
command channel gets `NAMESPACE_NAME` and `NAMESPACE_DISPLAY_NAME`.

**Incidents stay apart.** DAGs of the same name in two namespaces open two incidents at the provider.

#### Base config

- A DAG gets the base config of its namespace, and then its own file.
- A namespace without a `base.yaml` has no base config. The base config of the default namespace does not
  apply to it.
- A child run gets the base config of the namespace of its caller. This holds wherever the child DAG is: in
  the caller's file, in its own file or in the library.

### Steps

A step that runs on the server gets these variables:

| Variable | Value |
| --- | --- |
| `DAGU_NAMESPACE` | The name of the namespace of the run |
| `DAG_WIKI_DIR` | The folder of the DAG in the wiki of the namespace |

So a `dagu` command in a step works on the namespace of the run, from any working directory.

A step on a worker does not get `DAGU_NAMESPACE`. A `dagu` command there uses the Dagu home of the worker, and
`DAG_WIKI_DIR` is a folder of the worker.

### Library

The library holds DAGs that several namespaces call. It belongs to no namespace.

```yaml
# /srv/dagu/namespaces/intraday/forecast.yaml
steps:
  - id: facility
    action: dag.run
    with:
      dag: ABC
```

`ABC` lies in the library. The step runs it in `intraday`: with the base config and the secrets of `intraday`,
and as a child run that only people with a role in `intraday` see. When `auction` in `day-ahead` has the same
step, `ABC` runs there with the settings of `day-ahead`.

#### Resolution of `dag.run` targets

Dagu looks for the name in `dag` in this order, and takes the first match:

1. the DAGs in the file of the caller
2. the namespace of the caller
3. the library

- So a DAG of the namespace replaces a library DAG of the same name.
- A step of a library DAG looks in the same places. Its namespace is the one in which the library DAG runs.
- A path must lead to a file of the caller's namespace or of the library, also after symbolic links resolve.
- A caller whose file belongs to no namespace, such as a file in a temporary folder, also finds DAGs in its
  own folder.
- The same rules hold for a run on a worker.

The step fails when the target is in another namespace:

| Target | The error names |
| --- | --- |
| A name that neither the namespace nor the library has | The namespace of the caller, and the library |
| A path to a file of another namespace | Both namespaces |

`dagu validate` finds the second case before a run does.

#### Runs of library DAGs

A library DAG runs in the namespace that starts it. For `dag.run`, this is the namespace of the caller. For a
start by a person, it is the namespace that the person chose.

**Runs.** A namespace keeps the runs of a library DAG apart from the runs of its own DAGs. When you add a DAG
of the same name to the namespace, the new DAG starts without runs. The earlier runs of the library DAG stay
readable. A child run appears under the run that started it, as for any DAG.

**DAG state.** The [scopes of state](068-state.md) work inside the namespace:

| Scope | For a library DAG that `dag.run` starts |
| --- | --- |
| `dag` | State of its own in each namespace, apart from a DAG of the namespace with the same name |
| `root_dag` | Shared with the caller |
| `global`, `custom` | Shared with the other DAGs of the namespace |

**Recordings.** The [replay cache](072-browser.md#replay-cache) of a library DAG is its own in each namespace,
apart from that of a DAG of the namespace with the same name.

**Browser profiles.** A library DAG uses the [browser profiles](072-browser.md#profiles) of the namespace where it
runs, as a DAG of the namespace does. `dagu browser session open --profile` with `--namespace` signs one in.

**Starts by a person.** You can start a library DAG directly, with these limits:

- In a namespace with a DAG of the same name, the start is refused.
- The run stays on the server that starts it. A start that needs a queue or a worker is refused.
- `dagu` commands take the path of the file, since a name always means a DAG of the namespace. With the path,
  `dagu status`, `dagu retry` and `dagu stop` work on the runs of the library DAG in the namespace, and the
  `cache` and `browser writes` commands work on its recordings there.
- In the API, `library=true` beside `namespace` [selects library DAGs](#library-dags-in-the-api).

**Files beside the DAG.** Without `working_dir`, a library DAG finds the files that it names by a relative path,
such as its `dotenv` files and [`dependencies`](035-file-dependencies.md), in the folder of its own file. This
holds in every namespace that starts it.

#### Library definitions

- The DAG list of a namespace does not show library DAGs. The UI has a Library page for them.
- Dagu never schedules a library DAG. `dagu validate` warns when one has a `schedule`.
- Every user can read the definitions in the library. Only admins can change them through Dagu.

### Scheduling

- One scheduler starts the runs of all namespaces. Pausing the scheduler pauses all of them.
- A new namespace is scheduled without a restart. A namespace that is being deleted, or whose DAG directory is
  missing, is not scheduled.
- `catchup_window` never replays a time from before the namespace was created. A namespace from a migration
  keeps the window that its DAGs had in v2.
- A slot is one planned start of a schedule. [Spec 085](085-scheduler-ha.md) builds the run ID of a slot from
  a slot seed. The seed is `paths.data_dir` for the default namespace and for namespaces from a migration, and
  the ID of the namespace for others. So no slot runs a second time after a migration.

### Queues

| Queue | Belongs to | Limit |
| --- | --- | --- |
| Defined in `config.yaml` | The server | One limit for the runs of all namespaces. The oldest run starts first |
| Any other | One namespace | Its own. Two namespaces that use the same queue name have two queues |

For a queue in `config.yaml`:

- A run that starts without waiting, such as with `dagu start`, does not count against the limit. After a
  restart of the scheduler, each run in progress in the queue counts until it ends.
- People see the waiting and the active runs of the namespaces in which they have a role. For the other
  namespaces, they see only how many runs there are.
- When you add a queue to `config.yaml` or remove it, the waiting runs move to the new place in the same
  order. This happens at the next start of the scheduler.
- `dagu dequeue` without `--dag-run` dequeues the first waiting run of the namespace that the command
  addresses, also with a remote context. A remote context looks no further than the first 101 waiting runs,
  and past them asks for `--dag-run`.

No setting limits the runs of all namespaces together. A queue in `config.yaml` and the `max_active_runs` of
each worker come closest.

### Wiki

- A link in a wiki page leads to a page of the same namespace. The list of pages that link to a page also
  names only pages of that namespace.
- A role in the namespace covers its whole wiki. People without a role there get `404` for its pages.
- Attachments lie beside the pages. Earlier versions of a page do not lie in the DAG directory.

### Files page

The Files page shows the files of the DAG directory and edits them. The old address `/git-sync` leads there,
with its query.

- **Changes** lists what differs from the repository of the [git sync](#git-sync), and publishes it. It
  reads the status every 30 seconds.
- **All** shows the DAG directory folder by folder. A folder is read when it opens, and never polled. Files
  that a `.gitignore` ignores are grey. While git sync is on, All also shows the other files that it syncs,
  such as calendars, under their folder in the repository.
- While git sync is off, the page shows only All and reads no status again. An admin can set git sync up
  from it.
- **Edit** opens a text file up to 1 MB. Another file shows only its size. **Diff** shows how a file that
  git sync tracks differs from the repository.
- A DAG, Wiki page, skill, calendar and base config have a page of their own, which checks them. The Files
  page shows their difference and links there. A YAML file that Dagu does not load as a DAG, such as
  `scripts/config.yaml`, is edited on the Files page.
- **Add file** makes an empty file, and the folders above it. **Delete** removes a file from the DAG
  directory. A file that git sync tracks is then missing under Changes, and the repository keeps it until its
  deletion is ticked and published.
- A save or delete names the version that the page read. When someone else saved or deleted the file since,
  nothing changes: the page shows both versions, and you keep yours or take theirs. Closing that choice
  decides nothing, and the next save asks again.
- An open file stays open until you leave it: a new status, a file deleted meanwhile, or a narrower window
  does not close or swap it. A pull, a discard and the other actions of git sync read the open folders and
  the open file again, and text that is not saved stays.
- **Ignore** saves the `.gitignore` as the editor does, so the open folders and file are read again, and a
  draft of the `.gitignore` stays on the version that it was typed on. The ignored file leaves Changes, which
  closes it there and asks first about text that is not saved. Under All it stays open.
- Text that is not saved stays in the browser, and the file offers it back when it opens again. The page asks
  before it is left with such text.
- The text of a file and every change need the right to edit DAGs. Without it, or while git sync only pulls,
  the page is read-only.
- A step on the DAG and run pages links each file that its command or script in the DAG file names through
  `DAG_DIR`, such as `"$DAG_DIR/scripts/load.sh"` or `${context.paths.dag_dir}/sql/daily.sql`. The link
  opens the file in this editor beside the graph, and only then reads it; the file closes when the page
  shows another DAG. A run shows its command as it ran; the link follows the DAG file and opens the file as
  they are now. A path outside the DAG directory, in single quotes, or with another reference or a glob has
  no link, and no step has one when its DAG gives `DAG_DIR` a value of its own. A one-line `run` reaches
  the page with the quotes taken off each whole argument, so `sh '$DAG_DIR/x'` there has a link.

### CLI

A command that takes a DAG, reads runs or uses a [browser profile](072-browser.md#profiles) works on one
namespace. Dagu takes the first of these:

1. the option `--namespace`
2. the environment variable `DAGU_NAMESPACE`
3. the namespace whose DAG directory holds the current directory
4. the default namespace

| Current directory | Command | Namespace |
| --- | --- | --- |
| `/srv/dagu/namespaces/intraday` | `dagu start forecast` | `intraday` |
| `/srv/dagu/namespaces/intraday` | `dagu start --namespace day-ahead auction` | `day-ahead` |
| `/tmp` | `DAGU_NAMESPACE=intraday dagu start forecast` | `intraday` |
| `/tmp` | `dagu start cleanup` | `default` |

**A DAG by name** is a DAG of the chosen namespace. When the namespace has none, the command fails. The error
names the other namespaces that have one, or the file of a library DAG with that name.

**A DAG by path** must belong to the chosen namespace or to the library:

- The command refuses a file of another namespace, and the error names that namespace.
- A file that belongs to no namespace, such as one in `/tmp`, runs in the chosen namespace.
- `dagu status`, `dagu retry`, `dagu stop` and other commands find the runs of a file when you give them the
  same path as `dagu start`.

**A namespace that does not exist** makes the command fail before it changes anything:

```text
namespace "nowhere" does not exist; --namespace names it. Run "dagu namespace list" to see the namespaces
```

These commands manage namespaces. `dagu ns` is short for `dagu namespace`:

| Command | Effect |
| --- | --- |
| `dagu namespace list` | Lists each namespace with its display name, its [state](#changed-on-disk) and its DAG directory |
| `dagu namespace create <name>` | [Creates](#create) a namespace |
| `dagu namespace delete <name>` | [Deletes](#delete) a namespace, after it names what it removes and asks. `--yes` skips the question. Without a terminal, `--yes` is required |

Some commands treat namespaces in their own way:

| Command | Behavior |
| --- | --- |
| `dagu server`, `scheduler`, `coordinator`, `start-all`, `worker` | Serve all namespaces, and refuse `--namespace` |
| `dagu ps` | Lists the active runs of all namespaces on the host. `--namespace` or `DAGU_NAMESPACE` limits the list. The current directory does not |
| `dagu sync` | Works on the default namespace. It fails when the chosen namespace is another one |
| Any command with a [remote context](#remote-context) | Works on the namespace of the server that `--namespace` or `DAGU_NAMESPACE` names, else on `default`. The current directory does not choose |

**Tests.** `dagu test` without a file runs the test files in the DAG directory of the chosen namespace, and
those beside its files that run in place. Each test runs in the namespace of the DAG that it tests, also when
you give the path of the test file.

#### Remote context

A command with a remote context, such as `dagu --context prod start forecast`, works on the namespace of the
server. A step of `intraday` has `DAGU_NAMESPACE` set to `intraday`, so this command in the step starts
`forecast` of `intraday` on `prod`. To reach `default`, the step passes `--namespace default`.

Before the first request in a namespace other than `default`, the command asks the server for the namespaces
that the context's API key can see. When the namespace is not among them, the command fails before it changes
anything:

```text
namespace "nowhere" does not exist on context prod, or the context's API key cannot see it; --namespace names it
```

A server without namespaces ignores the namespace of a request and would act on its default namespace. The
command fails there too, unless the namespace is `default`:

```text
the server of context prod has no namespaces, and DAGU_NAMESPACE names "intraday"; pass --namespace default only if you mean the DAGs of that server
```

A command of the whole server, such as `dagu connection providers` or `dagu identity show`, names no
namespace.

## For admins

### Before you upgrade from v2

From v3.0, namespaces are always on. Dagu ignores the switch of v2, `experimental_namespaces` and
`DAGU_EXPERIMENTAL_NAMESPACES`.

The first start of v3.0 moves the data of a v2 server to a new layout. This holds for every server, also for
one without workspaces. Before you upgrade:

1. Read the [preview](#preview).
2. Stop every server, scheduler and coordinator that uses the data.
3. Back up `<data_dir>` and the DAG directories. Without a backup, the only way back is
   [`dagu migrate undo`](#going-back-to-v2), for 30 days.

All servers, schedulers and coordinators that share a data directory must be v3.0 or later.

### Access

#### Roles

A user, an API key or a service account can have one server-wide role, any number of grants, or both. In a
namespace, the higher of the two counts.

- `admin` is always server-wide. A grant gives a role below `admin`.
- Only admins give roles to users and groups. [Spec 112](112-api-keys-and-service-accounts.md) says who
  manages API keys and service accounts.
- For people without a role in a namespace, it does not exist. Requests for its DAGs, runs, logs and wiki
  pages get `404`, and no list or search names it.
- The Prometheus metrics name the DAGs of every namespace. Unless they are public, reading them needs a
  server-wide role, and any role is enough. A caller with grants alone gets `403`.
- When sign-in is turned off, every caller counts as an admin.
- With external authorization, a request sees what the policy allowed it. One allowed on a namespace, or on a
  DAG or run of it, sees that namespace alone. One allowed on the server, and MCP, sees every namespace.

To change these settings of a namespace, a person needs this role in it, or a higher one:

| Setting | Role |
| --- | --- |
| Base config | `developer` |
| Secrets | `manager` |
| Profiles | `manager`. `admin` for a protected profile |
| Profile defaults | `developer`. `admin` in the default namespace |
| Notification routes | `developer` |
| Incident policies | `developer` |
| Git sync settings | `admin` |

Only admins change notification channels, notification settings and incident providers, since these belong to
the server. Other people see the name and the type of a channel or a provider, but no address, account or
secret. They also see whether email is set up, but not its host, account or sender.

#### Roles from groups

With OIDC or proxy sign-in, groups can give grants:

```yaml
auth:
  oidc:
    role_mapping:
      group_mappings:
        dagu-admins: admin
      namespace_mappings:
        trading-team:
          - namespace: intraday
            role: developer
          - namespace: day-ahead
            role: viewer
      default_namespace_access: none
```

The keys are the same below `auth.proxy.role_mapping`. `group_mappings` gives server-wide roles.
`default_namespace_access` decides for a person whom no mapping matches:

| Value | The person gets |
| --- | --- |
| `all` | The default role, in every namespace |
| `none` | No role |

- With OIDC, the key is required beside `namespace_mappings`. Without mappings, it is `all`.
- With proxy sign-in, it is `none`. A server from v2 without any mappings
  [keeps the meaning of v2](#access-after-migration).

### Lifecycle

Admins create, change and delete namespaces on the Namespaces page, with the [API](#routes-for-namespaces) or
with the [CLI](#cli). Every Dagu process follows a change within about 5 seconds, without a restart.

#### Create

Dagu makes the DAG directory `<namespaces_dir>/<name>/`. When the folder exists, such as from a git checkout,
its DAG files and its `base.yaml` belong to the new namespace. Until an admin creates a namespace with its
name, a folder in `<namespaces_dir>` is not a namespace.

A new namespace has no secrets, profiles, notification routes or incident policies. It gets connections for
the [shared keys](093-model-connections.md#shared-keys) that go to all namespaces.

Its [data folders](#where-a-namespace-keeps-its-data) start empty: Dagu removes any files left there, such as
those a command wrote during the delete of a namespace with the same name.

Dagu refuses to create a namespace when:

- the name breaks the [rules](#names) or is taken
- Dagu still has [data of a lost namespace](#changed-on-disk) with this name. Restore or delete that data
  first
- its DAG directory or one of its data folders would be, or contain, a path of another setting, such as
  `paths.log_dir`
- a [browser session](079-browser-session.md) on the server's host keeps its browser open on a
  [profile](072-browser.md#profiles) left in its data folders. The error names the session. Close it with
  `dagu browser session close <id>`

#### Delete

A delete removes the DAG directory with all its files, all runs, logs, artifacts and settings, the grants, and
the API keys and service accounts that have no other role. **Dagu cannot undo it.**

From the start of the delete, no run of the namespace starts. The delete is refused, and changes nothing, in
these cases:

| Case | What to do |
| --- | --- |
| It is the default namespace | You cannot delete this one |
| A run is queued, active or waiting for a person. This includes runs of library DAGs and runs on workers | Wait for the run, or stop it |
| A git checkout tracks files in the DAG directory, or the DAG directory is a checkout itself. The error names the repository | Remove the files from the checkout first |
| The namespace owns [connections](107-connections.md#ownership) | Remove them |
| A [browser session](079-browser-session.md) on the server's host keeps its browser open on a [profile](072-browser.md#profiles) of the namespace. The error names the session | Close it with `dagu browser session close <id>` |
| A file [runs in place](#files-that-run-in-place) for it, or did until the file was removed | Move the file into the DAG directory, or end its record on the Namespaces page |
| The wiki folder of its [v2 workspace](#wiki-of-migrated-namespaces) holds pages | Move or remove the pages. Otherwise, people without a role would see them in the wiki of the default namespace |
| The DAG directory or a data folder is, or contains, a path of another setting | Change the setting |
| After 45 seconds, a server, scheduler or coordinator still uses the namespace | Try again. A process that crashed counts for up to 30 seconds |

The repository of a namespace's own [git sync](#git-sync) does not prevent a delete.

A delete that fails halfway leaves the namespace in the state `deleting`. Delete it again to finish.

Only one create or delete runs at a time. Another one waits for up to 10 seconds, and is then refused.

#### Changed on disk

A namespace has one of these states:

| State | Meaning |
| --- | --- |
| `active` | It works |
| `missing` | Its DAG directory is gone. It has no DAGs and is not scheduled. Its runs, settings and grants stay until the folder returns or an admin deletes the namespace |
| `deleting` | A delete runs, or did not finish |

- When you rename a DAG directory, the namespace is `missing`. The folder with the new name is not a namespace
  until an admin creates one with that name.
- Dagu does not make a missing DAG directory again.
- A namespace is not `missing` while a file that [runs in place](#files-that-run-in-place) for it exists.

**Data without a namespace.** The data directory can hold data of a namespace that is no longer in Dagu's list
of namespaces. The Namespaces page shows this data to admins. An admin can delete it, or restore the namespace
with its runs, settings and grants:

- The display name is the name again.
- Files that ran in place for the namespace no longer do.
- When another namespace has the name, the restore is refused.

#### The default namespace

- It cannot be deleted. Its display name can change.
- Its DAG directory is `<dags_dir>`, and its base config is the file at `paths.base_config`. So a server from
  v2 keeps its DAG files, DAG names and links.
- Its wiki folder is the first of these that applies:

  1. `paths.wiki_dir`
  2. `paths.docs_dir`, which is deprecated
  3. `<dags_dir>/docs`, when it exists and `<dags_dir>/wiki` does not
  4. `<dags_dir>/wiki`

### Directories

#### Where a namespace keeps its data

| Folder | Holds |
| --- | --- |
| `<data_dir>/namespaces/<name>/` | The data of the namespace, such as its runs, logs, artifacts and settings |
| `namespaces/<name>/` in a folder of your own | One kind of data of the namespace, when you set `paths.log_dir`, `paths.artifact_dir`, `paths.dag_runs_dir` or `paths.dag_run_work_dir` |
| `namespaces/<name>.library/` in the same folder | The same kind of data, for the runs of library DAGs in the namespace |

With `paths.log_dir: /var/log/dagu`, the logs of `intraday` are in `/var/log/dagu/namespaces/intraday/`.

All namespaces encrypt their secrets with the key of the server: `DAGU_ENCRYPTION_KEY`, or else the file
`auth/encryption_key` in `<data_dir>`. A copy of the data of a namespace opens on another server only with the
same key.

#### Overlapping paths

A DAG directory must not share a folder with data of Dagu. Dagu refuses to start, and names the paths, when
`<dags_dir>`, `<namespaces_dir>` or the library:

- is `<data_dir>`, or contains it
- is, contains or lies inside a folder in which Dagu keeps data, such as `<data_dir>/namespaces/` or
  `paths.log_dir`
- is the same folder as another of the three

Another folder inside `<data_dir>` is allowed, such as `/data/dags`.

Dagu also refuses to start when a folder of your own, such as `paths.log_dir`, is `<data_dir>`.

**Example.** When the Dagu home and `<data_dir>` are the same folder `/data`, the default `<namespaces_dir>`
is `/data/namespaces`, where Dagu keeps its data. Dagu refuses to start until you set another folder:

```yaml
paths:
  data_dir: /data
  namespaces_dir: /data/dag-namespaces
```

The Helm chart uses this layout. From version 3.0, the chart sets `<namespaces_dir>` to `/data/dag-namespaces`.
With an older chart, set the variable `DAGU_NAMESPACES_DIR` to this path in `extraEnv` before you upgrade the
server to v3.0.

#### Warnings at startup

| Warning | Reason |
| --- | --- |
| `<namespaces_dir>` and `<dags_dir>` are on different file systems | A container that mounts only `dags` loses the DAG files of all other namespaces when it is recreated. The Namespaces page also shows this warning |
| `paths.queue_dir`, `paths.suspend_flags_dir`, `paths.proc_dir` or `paths.event_store_dir` is set | Dagu does not use these paths |

A Dagu Desktop profile records `paths.event_store_dir` even when nothing sets it, so the value of the profile
causes no warning.

`paths.dag_state_dir`, `paths.webhooks_dir` and `paths.views_dir` have no use either. All seven only tell the
migration where v2 kept the data.

### Git sync

Each namespace can have its own git sync. It copies the files of a repository, or of one folder in it, to the
DAG directory, and publishes edits back. [Spec 115](115-mcp-sync-tool.md) defines the MCP tool for it.

- Everyone with a role in the namespace can read the settings and the status. No answer, log or audit entry
  holds a credential, only whether it is set. The [fallback grant](#access-after-migration) is not enough: the
  folders that the default namespace syncs can still hold the DAGs and the Wiki of migrated namespaces.
- Whoever can edit the DAGs of the namespace can pull and publish.
- Only admins change the settings, on the [Files page](#files-page) or through the API. The audit log records each change.
- The file `base.yaml` at the top of the folder is the [base config](#base-config) of the namespace. It syncs
  like a DAG file. The default namespace has its base config outside its DAG directory, so its git sync
  leaves out a `base.yaml` in the repository.
- A base config can hold credentials, so its text on the Files page needs the role `developer`, as on the
  Base config page.

Several namespaces can use one repository, each with a folder of its own.

#### Settings of a git sync

The namespace has a repository, a branch, a folder in the repository and one kind of access:

| Access | Meaning |
| --- | --- |
| Token | An access token for an HTTPS URL |
| SSH key | The key itself. A path to a key file on the server is refused |
| GitHub connection | A [connection](107-connections.md#providers) with the provider `github`, for a repository at `https://github.com/owner/name`. To publish, it needs write access |

- Dagu encrypts the credentials with the key of the server. The URL of the repository must not contain any.
- The server that saves the settings uses them at once. Another server that shares the data directory uses
  them after its next start.
- An update changes only the fields that it has.
- **Auto sync** pulls once per interval. The interval is up to one year. 0 means no schedule.
- **Read-only.** With publishing turned off, nobody can edit the DAGs of the namespace in Dagu, or the base
  config that its git sync copies. They change only with a pull.

**The default namespace** can also get its settings from `git_sync` in `config.yaml` or from its environment
variables. Then nobody can change them in the UI or the API. `git_sync` accepts a token or an SSH key, which
can be a key file.

#### GitHub accounts from Dagu Cloud

On a server that is connected to Dagu Cloud, an admin can pick a GitHub account and one of its repositories.
Clients of admins can use these routes. They answer `503` on a server without connections:

| Route | Answer |
| --- | --- |
| `GET /sync/github-accounts` | The GitHub accounts of the Dagu Cloud workspace, each with the namespace's connection to it. `configureUrl` is the GitHub page that selects the repositories. `installUrl` adds an account, and `consoleUrl` is the page of the accounts in Dagu Console |
| `GET /sync/github-accounts/{accountId}/repositories` | Up to 1,000 repositories of the account |
| `POST /sync/github-accounts/{accountId}/connection` | Adds the account to the namespace as the connection `github-<login>`, or returns the existing connection. With `write`, the connection can publish. A later request never removes the write access |

#### What a pull does

- A file that only the repository has is added. A file that the repository changed or deleted changes in the
  same way, unless someone edited it in Dagu.
- A changed file is replaced whole. A program that has it open, such as the shell of a running step, reads
  the old version to its end, and the next start reads the new one. On NFS, a program on another host may
  get a read error instead. When Dagu cannot replace a file, as when Windows keeps it open, the file stays as
  it was and the pull fails with an error that names it.
- An edited file becomes a conflict when the repository changed or deleted it too.
- A file that the sync did not bring stays. It becomes a conflict when the repository has another file at its
  path. `daily.yml` and `daily.yaml` count as the same path.

**Another folder.** After a change of the folder, Dagu pulls at once. With `git_sync` in `config.yaml` and
`auto_sync` off, it does not, and someone has to pull. Files that only the old folder has count as deleted in
the repository. Until a pull of the new folder finishes, publish, delete and move are refused with `409`. When
the pull is already running, they wait for it.

**Another repository or branch.** The DAG files stay as they are until the next pull.

#### New files

Git sync lists each file in the DAG directory and its subfolders that Git does not have, with the status
`untracked`. **Publish all** and `dagu sync publish --all` publish these new files with the other changes. A new
file gets its [item ID](115-mcp-sync-tool.md#items-and-revisions) as a file in Git does. A file that Git already
has stays synced, also when a `.gitignore` names it.

A new file is not listed when:

- **a `.gitignore` ignores it.** As in Git, every `.gitignore` from the top of the repository down to the folder
  of the file counts, also when only a folder of the repository is synced. Dagu does not open an ignored folder.
- **it is [hidden](#files-of-the-dag-directory),** such as a `.env`, which often holds a secret. To commit one on
  purpose, use Git.
- **it belongs to others:** the files and folders of other namespaces and of the library, such as a DAG that
  [runs in place](#files-that-run-in-place) for another namespace; the folders of the Wiki, the calendars and the
  A2A agents, whose files are items of their own kinds; and the hidden folders of `skills/`.
- **another file has its name.** The DAG `scripts/deploy.yaml` and the script `scripts/deploy` both have the
  ID `scripts/deploy`, and a pull fails on a branch that has both. IDs that differ only in case count as the
  same. Neither new file is listed, and the status names the files of that name. Dagu also refuses, with `400`,
  to publish a new file whose name the branch has at another path. Rename one of them.
- **its folder cannot be read.** The status names the folder. A new file that cannot be read is listed, since
  Dagu reads a new file only to show or publish it, and a publish of it fails and names it.

Git sync decides the same way, at that moment, whether it lists a new file for the status, for the items that a
change returns, and for each publish. A publish that names a new file that Git sync does not list fails and says
why. Over REST it fails with `400`, and the next status looks for new files again.

The status names these files in `newFiles`: `sameName` holds the groups of files of one name, and `unreadable`
the folders, each ending in `/`, and the files that cannot be read. `dagu sync status` and
`dagu sync publish --all` print them, and the publish goes on with the other items.

**Limits.** Dagu looks for new files when it answers a request for the status, and when a publish of one item names
an item that it does not know yet, as `dagu sync publish report` right after a pull. A look reads the names and the
details of files, and no file. One look serves the namespace for 30 seconds after it ends, unless a pull changed
files, a file was saved or deleted through the [requests for files](#files-of-the-dag-directory), or a file was
added to or removed from the top of the DAG directory. A look stops at 1,000 new files or 2,000 folders, and
`newFiles.limit` is then `files` or `folders`: add the folders that do not belong in Git to `.gitignore`.

**Text.** Everyone with a role in the namespace sees the name of a new file. Its text needs the right to edit
DAGs until it is synced once, since it may hold a password: also while publishing is off, and while it is in
conflict with a file that a pull brought to its path. With external authorization, it also needs
`workflows.write`.

**Executable.** A file keeps its execute bit in Git, and a pull on another server sets it. On Windows, which keeps
no execute bit, a new file that starts with `#!` is published as executable.

**After an upgrade** from a version that did not list them, the files that Git does not have are new files too,
and the next `dagu sync publish --all` publishes them, also when a cron job runs it. Add what does not belong in
Git, such as a `credentials.json`, to `.gitignore` first.

#### Deleted files

A synced file is `missing` when it does not exist, also when a file has taken the place of its folder. A file
that Dagu fails to look up or read keeps the status it had, and the sync status names it.

**Delete all missing** (`dagu sync delete --all-missing`) deletes from the branch only the files that are still
gone when it runs. When Dagu finds none of the synced files of a directory, its disk may not be mounted, so the
deletion is refused with an error that names the directory. A pull then [restores the
files](115-mcp-sync-tool.md#files-deleted-in-dagu). Deleting files by name still works, but not for a file that
Dagu cannot look up.

**A deletion with other changes.** On the Files page, a missing file can be ticked, and its deletion goes into
the commit of the other ticked files. So a renamed file is one commit. The page never ticks a deletion by itself,
since a disk that is not mounted looks the same: a ticked file that goes missing loses its tick. It names each
ticked deletion above **Publish**.

`POST /sync/publish-all` takes the deletions in `deleteItemIds`, apart from the files to copy in `itemIds`, which
refuses a missing file. So a list read before a file went missing never deletes it. With only `deleteItemIds`,
only those deletions are published. Without both, and with `dagu sync publish --all`, every deletion is left out.
Nothing is published, and the error names the file, when a file of `deleteItemIds` is back, cannot be looked up,
has a conflict, or is in `itemIds` too, or when a file of `itemIds` cannot be copied in a commit that deletes one.

#### Ignored files

**Ignore** on a new DAG or other new file of the Files page, or on its folder, adds a line to the `.gitignore`
at the top of the DAG directory, and creates that file when there is none. The line starts with `/` and matches
only that path as Git reads it: `*`, `?`, `[`, `\`, and a space at the end are quoted with `\`. The rest of the
`.gitignore` stays as it was, with its line endings. A file or folder that the
[list of files](#files-of-the-dag-directory) marks `ignored` already gets no line, and the page says so.

The page saves the `.gitignore` with the hash of the text that it read. When someone else saved it in between,
the page reads it again and adds the line to their text. A server that only pulls offers no **Ignore**, and
neither do Wiki pages, skills, calendars, and A2A files, which have pages of their own.

#### One sync for each file

Two git syncs never copy the same file. The git sync of the default namespace gives way to the others:

- It leaves out the folder that another namespace syncs from the same repository.
- It leaves out `<namespaces_dir>` when that lies in `<dags_dir>`.

So a namespace can take over a folder of the default namespace. When you save its settings, Dagu removes the
copies of those files from the default namespace and starts the first pull of the namespace. The audit log
records each removed file.

| Case | Result |
| --- | --- |
| A file in the folder has edits that are not published | The save is refused with `409`, and the error names the files. Publish or discard the edits first |
| The default namespace waits for a pull of a new folder | The save is refused with `409` |
| Dagu cannot remove a copy | The save works. The answer and the sync status name the file to delete |

#### Refused settings

A save is refused with `400`, and the error says how to fix it, when:

- the folder or the inventory file leads out of the repository, contains `\`, or lies in a `.git` folder
- the inventory file is the top folder of the repository
- the URL of the repository contains a token or a password
- the folder is, contains or lies in the folder that another namespace syncs from the same branch
- the inventory file lies in the folder of another namespace, or the folder contains the inventory file of
  one. Otherwise, one team could change the [nodes](088-node-inventory.md) of another
- the folder is a single DAG or page that the default namespace syncs
- the folder is, contains or lies in the wiki folder that the default namespace syncs
- a path differs only in case from a path that the default namespace syncs
- the URL names the repository of the default namespace by another host name or port, such as `ssh.github.com`
  instead of `github.com`
- the connection is not a GitHub connection of the namespace, or lacks the write access to publish

A change of the default namespace's settings is refused in the same way when it conflicts with another
namespace.

Two saved settings can still conflict, such as after a change of `git_sync` in `config.yaml`. Then the git
sync of the default namespace runs and the other one stops. Of two other namespaces, the first by name runs.
The sync status of the stopped one names the conflict, and its pulls and publishes get `409`. While git sync
is off, they get `503`.

### Workers

Workers belong to the server, and run steps of every namespace.

- A worker reads no DAG directory of the server. A step on a worker gets files of its namespace only through
  [`dependencies`](035-file-dependencies.md).
- The DAG files that a worker has in its own `dags_dir` and `alt_dags_dir` count only for runs of the default
  namespace.
- A run waits in its queue until a worker that can take it connects.
- The Workers page names the namespace of each run, and leaves out the runs that the person cannot see.
- A worker keeps the recordings of steps and the browser profiles of each namespace apart. When its host knows
  the namespace, as when the worker shares the data directory of the server, it keeps them where the server
  does. Otherwise, `--namespace` and `DAGU_NAMESPACE` of the `cache`, `browser writes` and `browser session`
  commands on that host take the name or the ID of the namespace. They take only the ID when the coordinator did
  not give the name, or the worker could not keep it. An ID comes before a name. A name that several namespaces
  there have is refused, and the error lists their IDs. Such a command takes the DAG by its name, or a library
  DAG by the path of its file; it refuses the path of any other file.

**Different versions.** A worker or coordinator older than v2.29, and one of v2 with namespaces off, does not
know namespaces:

| Worker | Coordinator | Result |
| --- | --- | --- |
| Knows namespaces | Knows namespaces | The worker gets runs of every namespace |
| Does not | Knows namespaces | The worker gets only runs of the default namespace. The Workers page marks it |
| Knows namespaces | Does not | The worker gets no runs. Its log and `dagu worker --check` say why |

All coordinators that share a data directory must be v3.0 or later.

### Audit log

An audit entry for an action in a namespace has the ID of the namespace and its name at that time.
`GET /audit` returns them as `namespaceId` and `namespace`. An entry for a server-wide action has neither.
Entries from before the migration keep their `workspace`.

## Migration from v2

The first start of v3.0 turns a v2 server into one with namespaces. Each workspace becomes a namespace. DAGs without a `workspace` label belong to the default namespace.

The migration moves runs, logs and settings. **It changes and moves no DAG file, base config, wiki page or
skill.** A DAG runs from the same file as before, with the same relative paths, under the same name, with the
same settings, apart from the cases in the [report](#report).

Before you start, read [what to do first](#before-you-upgrade-from-v2). For 30 days, you can
[go back to v2](#going-back-to-v2).

### Preview

```sh
dagu migrate workspaces
```

This command of v3.0 shows what the migration would do, and changes nothing. You can run it while v2 runs, or
on a copy of the data. It prints the new namespaces, the data that moves, and everything that
[needs attention](#report), with what to do.

- It exits with 0, also when something needs attention. It fails only when it cannot read the data.
- It lists [overlapping paths](#overlapping-paths) that would stop the first start.
- After the migration, it prints the report of the migration.

### First start

Stop every v2 server, scheduler and coordinator first. Workers can keep running. A server, scheduler or
coordinator waits for a v2 scheduler or coordinator that still runs, but **it cannot detect a v2 server**.

The first Dagu process that reads the data then migrates it. Other processes wait for it. A worker does not
migrate and does not wait, and neither does `dagu mcp`, which reads no data. The embedded engine of the Go
module has no namespaces and does not migrate either. It refuses data that was migrated, since a server would
not see the runs that it records there.

A server, scheduler or coordinator migrates in four steps:

1. Dagu cancels every active run, and waits until its processes have ended. Waiting runs stay in their queues,
   in the same order. A run on a worker is marked as cancelled, and stops when the worker connects again.
2. Dagu saves a [copy of the settings](#the-copy-for-going-back) that the migration rewrites.
3. Dagu moves the data. When it has to copy to another file system without enough free space, it moves nothing
   and waits for space.
4. Dagu logs the [report](#report), and starts to work.

When there is nothing to migrate, as on a new install, Dagu logs nothing about it.

**Commands.** Any other command that reads the data, such as `dagu status`, cancels no run and waits for no v2
process. While a v2 run, a run on a worker, a v2 scheduler or coordinator, or a run in a v2 namespace is active,
it exits with 1 and migrates nothing. So does a step of a v2 run that calls `dagu`, and the run goes on. The
message names what is active, three at most and the count of the rest, and what to do:

```text
The data in /srv/dagu/data still belongs to Dagu v2, which is active: etl:0193f1c2.
Wait until the run finishes, or start the Dagu server, which cancels active runs and updates the data.
```

A server only waits for a v2 scheduler or coordinator, so the message says to stop it, and for a run in a v2
namespace, so the message says to wait until it finishes. A command does not wait, so for it a run whose process
was killed stays active until its heartbeat is stale. With nothing of v2 active, the command migrates.

While another process migrates, a command waits for it. After a second, it says on stderr what that process
does, such as `Updating data: stopping runs (etl:0193f1c2)`. On a terminal, one line updates in place and is
erased when the wait ends. Elsewhere, a line is printed whenever the phase changes. With `--quiet`, nothing is
printed.

A migration that was interrupted continues at the next start. Ctrl+C or a stop ends it between two moves, and the next
start goes on at once. After a crash, the next start first waits about 30 seconds, until it is sure that no other
process migrates. Under Dagu Desktop, step 1 differs: the migration cancels no run until the user asks, and none on a
worker ([Spec 110](110-desktop-mode.md#migration-wait)).

**Active runs.** A run is active while its process writes its heartbeat, every `proc.heartbeat_interval` (5 seconds
by default), and until the last one is older than `proc.stale_threshold` (90 seconds by default). Dagu stops waiting
sooner for a run whose process was killed, once all of these hold:

- Its heartbeat has not changed for 20 seconds while Dagu waited, or for four heartbeat intervals when that is
  longer.
- The heartbeats are on a local disk: `<data_dir>/proc`, unless `paths.proc_dir` names another folder. On a
  network file system, a new heartbeat can stay unseen for up to a minute.
- No process on this computer has the process ID and start time that the run recorded. The process ID alone is
  no proof, since the run may be active in another container or on another host.

Otherwise, as for a run whose record names no process, Dagu waits until the heartbeat is older than
`proc.stale_threshold`.

**Health.** During the migration, the health endpoint answers `200` with the progress, and with what the
migration waits for: a run, a v2 process or free space. Every other request gets `503`, except the one by which the
user of Dagu Desktop stops the runs ([Spec 110](110-desktop-mode.md#migration-wait)).

| `migration.phase` | What happens | Other fields |
| --- | --- | --- |
| `starting` | The migration has not reported yet | |
| `waiting-for-v2` | It waits until no v2 scheduler or coordinator runs | `waitingFor` |
| `stopping-runs` | It cancels the active runs, and waits until their processes end | `waitingFor` |
| `waiting-for-runs` | It waits, cancelling nothing, until no run is active | `waitingFor` |
| `waiting-for-legacy-runs` | It waits until no run in a v2 namespace is active, since it cannot cancel those | `waitingFor` |
| `planning` | The waits are over. It saves the copy of the settings, and plans the moves | |
| `moving` | It moves the data. `moved` counts the moves of the current step, out of `total` | |
| `waiting-for-space` | A copy to another file system lacks free space | `space` with `path`, `neededBytes` and `freeBytes` |
| `done` | The data is migrated | |

**In a browser.** A request for a page, whose `Accept` ranks `text/html` above `text/plain`, gets a page with the same
`503`. Other requests, such as those of `curl` or of the API, get a line of text. The page says what the migration does
and whether you have to act, such as to stop the v2 processes that it names or to free space on a disk. While the data
moves, it shows how many items the current step has moved and how many the step has, but no percentage and no total,
since each step plans its own moves. While it is visible, it reads the health endpoint every 2 seconds. Once that
answers `200` with the `status` `healthy`, the page loads its address again, and if that gets the page once
more, it offers a button instead. Any other answer, such as a proxy's error page, counts as none; after 15 seconds of
none, the page says so, offers the same button, and goes on asking. It speaks the language picked in the web UI, else
the first language of the browser that the web UI has, else English. As in Dagu Desktop, Traditional Chinese, such as
`zh-TW`, is not the Simplified Chinese that the web UI has. Closing the page does not stop the migration. The page
also says that `dagu migrate undo` can give the data back to v2 for 30 days after the update.

**Schedules** go on where v2 left them. A slot that ran in v2 does not run again.

### What moves

`X` is the name of a workspace, and `<wiki>` is the
[wiki folder of the default namespace](#the-default-namespace).

| In v2 | With namespaces |
| --- | --- |
| Workspace `X` | Namespace `X`. An invalid name [changes](#names-of-migrated-namespaces) |
| DAG with the label `workspace: X` | A DAG of `X`. Its file stays and [runs in place](#files-that-run-in-place) |
| DAG without the label | A DAG of the default namespace, in the same file |
| DAG with a label that names no workspace | See [Unsettled labels](#unsettled-labels) |
| DAG file that the migration cannot read | See [Unsettled labels](#unsettled-labels) |
| DAG in `paths.alt_dags_dir` | A DAG of the [library](#library), in the same file |
| Run with the label `workspace: X`, with its logs and artifacts | A run of `X`, whatever the file of its DAG says, and also when the file is gone |
| Other runs, with their logs and artifacts | Those of the namespace of their DAG. Without a DAG file, or with one that does not build, those of the default namespace. For a name that several namespaces have, see below |
| DAG state and DAG settings | Those of the namespace of the DAG |
| Suspended DAG | Suspended |
| Base config | See [Base config of migrated namespaces](#base-config-of-migrated-namespaces) |
| Secrets, profiles, notification routes and incident policies | See [Settings of migrated namespaces](#settings-of-migrated-namespaces) |
| Saved views of `X` | Saved views of `X`. Those of all workspaces, and of DAGs without one, stay in the default namespace |
| Notification channels, notification settings, incident providers | Server-wide |
| Connections of `X` | [Connections](107-connections.md#ownership) of `X` |
| Connections of DAGs without a workspace | Connections of the default namespace |
| OAuth apps, and the connection for notifications | Server-wide |
| Wiki pages in `<wiki>/X/` | The [wiki](#wiki-of-migrated-namespaces) of `X`, in the same folder |
| `<dags_dir>/skills/` | The skills of the default namespace |
| Webhook URLs and tokens | They keep working, and reach the DAG in its namespace |
| Roles, and mappings of groups | See [Access after migration](#access-after-migration) |

The migration also creates the DAG directory of each new namespace. When it cannot, such as below a read-only
folder, and the namespace gets no [base config](#base-config-of-migrated-namespaces), it logs a warning and
goes on. The DAGs still run from their files.

**A DAG named `namespaces`.** In a folder of your own, such as `paths.log_dir`, v2 kept the data of such a DAG
in `namespaces/`, where the data of the namespaces now goes. The migration moves the data of the DAG into
`namespaces/default/namespaces/` in the same folder.

**The same name in several namespaces.** v2 kept the data of a DAG by its name. When DAGs of several
namespaces have the same name, or their files do, the data goes here:

| Data | Goes to |
| --- | --- |
| Runs, with their logs and artifacts | The namespace of the workspace in the labels of the run. Without such a label, the default namespace |
| DAG state | The default namespace |
| Suspension | Every namespace with such a file |
| DAG settings, routes and incident policy of the DAG, webhook | The default namespace, when it has such a file. Otherwise, the namespace whose file path sorts first |

Files in the log directory that are not logs of runs, such as those of the Windows service, stay there.

### Files that run in place

A DAG file of workspace `X` stays in `<dags_dir>`, and belongs to namespace `X`. It is listed, scheduled and
run only there, with the settings of `X`.

- You can move the file to `<namespaces_dir>/X/` at any time. The DAG keeps its name and its runs.
- Without `working_dir`, a DAG finds the files that it names by a relative path, such as its `dotenv` files, in
  the folder of its file. So move those files too.
- When `<namespaces_dir>/X/` has a DAG with the same name or the same file name, that DAG is used, and the
  other file no longer runs.
- While the file is gone, such as during a `git pull`, the DAG does not run. When the file comes back, it runs
  in place again. An admin can end the record of a file that will not come back, on the Namespaces page.
- A file that you add to `<dags_dir>` after the migration belongs to the default namespace.

### Base config of migrated namespaces

In v2, the DAGs of workspace `X` got two base configs, the second over the first:

1. the global one, at `paths.base_config`
2. `<dags_dir>/workspaces/X/base.yaml`

Namespaces inherit nothing, so the migration writes the result to `<namespaces_dir>/X/base.yaml`. The DAGs of
`X` keep the settings that they had.

- From then on, this file is the only base config of `X`. A change to one of the two v2 files does not reach
  `X`.
- The migration does not change the v2 files. The one at `paths.base_config` is now the base config of the
  default namespace. Nothing reads the other one any more.
- The new file also has the credentials of the v2 files. Only the user that runs Dagu can read it.
- A comment at the top names the v2 files. When both had settings, their own comments are not in the new file.
- When `<namespaces_dir>/X/base.yaml` already exists, the migration leaves it as it is.
- When a v2 file is not valid, such as with broken YAML, `X` gets a copy of that file alone. So its DAGs do not
  load, as in v2, until someone corrects the copy. A comment in it names the file whose settings it lacks.
- When Dagu cannot write the file, it does not start, and the error names the folder. Otherwise the DAGs would
  run without their settings.

### Settings of migrated namespaces

In v2, a workspace inherited the global settings. Namespaces inherit nothing, so `X` gets copies:

| v2 setting | Namespace `X` gets |
| --- | --- |
| Secrets, profiles and profile defaults | Its own, and a copy of each global one. When both have the same name, its own stays. The profile defaults select the default profile that `X` had |
| Notification routes and incident policies | Its own, when `X` did not inherit the global ones. Otherwise a copy of the global ones |

The global settings themselves go to the default namespace. A later change there does not reach the copies.

### Wiki of migrated namespaces

The wiki of `X` stays in `<wiki>/X/` until the folder `<namespaces_dir>/X/wiki/` exists. The wiki of the
default namespace does not show these pages, and refuses to create a page in that folder.

To move the wiki, move the pages to `<namespaces_dir>/X/wiki/` with any tool. Dagu then moves their
attachments and earlier versions itself. Move all pages: those that stay in `<wiki>/X/` show in no wiki, and
Dagu logs a warning.

### Access after migration

A person or an API key can do the same as in v2:

| In v2 | With namespaces |
| --- | --- |
| Access to all workspaces, with a role | The same role, server-wide |
| Access to some workspaces | A grant with the same role in each of their namespaces, and the fallback grant. No server-wide role |

The **fallback grant** is `viewer` in the default namespace. It stands for the DAGs without a workspace, which
every v2 user could see.

People can see more than in v2 in these cases. The report lists the DAGs:

- Every user can read a library DAG, also one with a `workspace` label.
- Everyone with a role in the namespace of a workspace whose name has an upper case letter, such as `Fin`, can
  read the DAGs whose `workspace` label [names it](#unsettled-labels). v2 read the label in lower case, so only
  people with access to all workspaces saw them.
- Everyone with a role in the default namespace can read a run whose `workspace` label is
  [unsettled](#unsettled-labels) and that stays in the default namespace, such as a run of a DAG whose label is
  unsettled too, or of a DAG without a file.
- Everyone who can see a run can read the logs and artifacts of its child runs from before the migration, also
  when the child DAG belongs to another namespace.
- A user limited to workspaces can read the DAGs of the default namespace through MCP. In v2, only the UI
  showed them.

**Mappings of groups.** Until v3.1, Dagu reads the v2 keys and logs a warning that names the new key:

| v2 key | Effect |
| --- | --- |
| `workspace_mappings` | As `namespace_mappings`. Each group also gets the fallback grant. A server-wide role from `group_mappings` replaces the grants |
| `default_workspace_access: all` | As `default_namespace_access: all` |
| `default_workspace_access: none` | The person gets the fallback grant. `default_namespace_access: none` gives nothing |

A v2 key together with its new key is an error. With proxy sign-in, when neither access key is set, the person
gets the fallback grant beside `workspace_mappings`, and on a migrated server without any mappings.

### Names of migrated namespaces

A workspace name that breaks the [rules](#names) changes, and stays as the display name. Dagu drops everything
before the first ASCII letter or digit, and keeps at most 64 characters. When the name is taken, it gets a
number:

| Workspace | Namespace |
| --- | --- |
| `ops` | `ops` |
| `-ops` | `ops`, or `ops-2` when a workspace `ops` exists |
| `Billing` and `billing` | One keeps its name, the other gets a number |

`workspace_mappings` take only the name of the v2 workspace. The changed name, and a namespace that you made
after the migration, work only in `namespace_mappings`.

### `workspace` labels after migration

A `workspace` label no longer decides anything. It is an ordinary label, with one exception: a DAG of the
default namespace does not load when its label names a migrated namespace. The error names the namespace. This
catches a DAG that someone adds with a label out of habit, and that would run with the wrong settings.

To fix it, move the file to `<namespaces_dir>/X/`, or remove the label.

### Unsettled labels

A `workspace` label names the workspace of its value. v2 read the value in lower case, so when no workspace has
that very name, the label names the workspace whose name differs from it in case alone, such as `Fin`. A label is
unsettled when it names no workspace, such as after a typo, when several workspaces differ from it in case alone,
such as `Ops` and `OPS`, or when it has two different values. In v2, only people with access to all workspaces saw
such a DAG. To keep it hidden, the migration records its file:

| v2 server | What happens to the DAG |
| --- | --- |
| Had at least one workspace | It does not load. The error names the label |
| Had no workspace | It loads and is scheduled in the default namespace. People whose only role there is the [fallback grant](#access-after-migration) do not see it |

The migration also records a labelled file that Dagu does not list, such as one in a hidden folder. A
`dag.run` with its path still works.

The migration also records a DAG file that it cannot read, such as one with broken YAML, because the file may have
such a label. The error and the report say that the file could not be read. Once the file reads without a
`workspace` label, it loads. A label that it keeps is unsettled.

To settle the label, remove it, move the file into the DAG directory of a namespace, or end the record on the
Namespaces page. A label that someone adds after the migration is never unsettled.

### Files with several documents

A file belongs to one namespace. The label of its first document decides which one. The other DAGs in the file
run as child runs, with the namespace and the base config of their caller. In v2, such a DAG got the base
config of its own label.

### Report

The preview and the migration make the same report. After the migration, admins see it on the Namespaces page
and in the log, and get it with `GET /namespaces/migration-report`. It lists the new namespaces, what moved,
and what needs attention, in groups:

| Kind | What the group lists |
| --- | --- |
| `path-overlap` | [Overlapping paths](#overlapping-paths) that stop Dagu from starting |
| `live-run` | Active runs, which the migration will cancel. Only the preview has this group |
| `cancelled-run` | Runs that the migration cancelled |
| `renamed-workspace` | Workspaces whose namespace has another name |
| `file-in-place` | Files that [run in place](#files-that-run-in-place) |
| `copied-base-config` | The [base config](#base-config-of-migrated-namespaces) that each namespace got, with the v2 files that it was made from |
| `copied-global-setting` | Global settings that were copied into the namespaces of workspaces |
| `library-in-dags-dir` | DAGs of a library inside `<dags_dir>`. v2 scheduled them, and Dagu now does not. To schedule one again, move its file into a DAG directory |
| `link-out-of-dags-dir` | DAGs behind a symbolic link that leads out of `<dags_dir>`. Dagu no longer finds them. To get one back, move its file into a DAG directory |
| `labelled-library-dag` | Library DAGs with a `workspace` label, which every user can now read |
| `unsettled-label` | DAGs with an [unsettled label](#unsettled-labels), or whose file could not be read, that do not load |
| `hidden-label` | DAGs with an unsettled label, or whose file could not be read, that some people do not see |
| `unsettled-run-label` | On a server with workspaces, DAGs with runs whose `workspace` label is [unsettled](#unsettled-labels) and that stay in the default namespace, with the number of such runs |
| `later-document` | DAGs in [files with several documents](#files-with-several-documents) whose base config changes |
| `shadowed-in-place` | Workspace DAGs that a DAG in `<namespaces_dir>/X/` replaces |
| `missing-skill` | Skills that a DAG names and its new namespace lacks. The DAG fails until the namespace has the skill |
| `cross-project-call` | Calls such as `dag.run` whose target is now in another namespace. They fail |
| `variable-call-target` | Calls whose target contains a variable, so that Dagu cannot check it |
| `library-base-config` | Library DAGs that now get another base config, with their callers |
| `shared-dag-name` | DAG names that several namespaces have |
| `shared-dag-file-name` | DAG file names that several namespaces have |
| `shared-queue` | Queues that DAGs of several namespaces used together, and that are now separate. A queue in `config.yaml` stays shared |

The kinds never change. The titles and the texts that say what to do can change.

### The copy for going back

Before it changes any data, the migration of a v2 install saves a copy of the settings that it rewrites, for
`dagu migrate undo`. The copy is in `<data_dir>/migration/before-v3/`, with the times of the originals and
permissions no wider than theirs:

- secrets and profiles
- notification routes, those of the server and those of each DAG
- incident policies
- saved views

The copy holds no accounts, notification channels, notification settings, incident providers, open incidents or
`monitor-state.json`, since the migration does not rewrite them. A setting behind a symbolic link is copied from
where the link leads. `before-v3/restore.json`, written last, has `createdAt`, and in `stores` the path of each of
these settings, with its `copy` in `before-v3/`, or no `copy` when the setting did not exist. Without
`restore.json`, there is no copy.

- A start that stopped while it copied makes the copy again. A start that finds a copy keeps it.
- A new install gets no copy. Nor does data that an earlier release, or v2 with `experimental_namespaces`,
  migrated in part or in full, since the copy would not hold the settings of v2.
- When the copy cannot be written, the migration stops before it changes any data, and the error names the path.
- After the report, the log of the first start and `dagu migrate workspaces` say until when `dagu migrate undo`
  can give the data back: 30 days after `createdAt`.
- After the 30 days, the daily cleanup of the scheduler removes the copy, `restore.json` first.

### Data that went back to v2

While `dagu migrate undo` gives the data back to v2, and after it did, `<data_dir>/migration/status.json` has the
`phase` `undoing` or `undone`. Every process that would migrate the data then leaves it as it is and exits with 1: a
command, a server, scheduler or coordinator, the preview, and the service of
[Dagu Desktop](110-desktop-mode.md#starting-the-desktop-service). The embedded engine, which never migrates, refuses
the data during the undo, and uses it after the undo as it did before the update. After the undo, the message has the
day of `undoneAt` in `status.json`, and no day when that is missing:

```text
The data in /srv/dagu/data went back to Dagu v2 on 2027-01-12, so this version leaves it alone.
Install the latest v2 release to use it. To update it to v3 again, run: dagu migrate redo
```

During the undo:

```text
The data in /srv/dagu/data is going back to Dagu v2, so this version leaves it alone.
To finish going back, run: dagu migrate undo
```

### Going back to v2

```sh
dagu migrate undo
```

For 30 days after the migration, this command gives the data back to v2, with what v3 made of it since. It also gives
back the data of a migration that stopped before it finished. After 30 days, the copy of the v2 settings that the
migration saved is gone, and the command says so and changes nothing.

It shows what goes back and what does not, then asks. `--dry-run` only shows it, and `--yes` does not ask. Without a
terminal, it needs one of the two. An answer other than `y`, the end of the input, or Ctrl+C changes nothing.

Stop Dagu first. The command refuses, naming them, while a server, scheduler, coordinator or run on this computer
uses the data. In [Dagu Desktop](110-desktop-mode.md#migration-wait), stop Dagu in the app. A server on another
computer cannot be seen, so the question asks you to stop those.

| Data | After the command |
| --- | --- |
| Runs, logs, artifacts, DAG state, suspend flags, DAG settings, webhooks, connections | Go back with what v3 changed. Runs of namespaces whose DAGs share a name are joined one by one. v2 shows a run of a DAG without a workspace label to every account, also one from a namespace made from a workspace. Runs of library DAGs are set aside |
| What was notified, open incidents | Go back. Run events go back from the default namespace only, so v2 sends nothing twice |
| Secrets, profiles, notification routes, incident policies, views | Come back from the copy. The current ones are set aside. The question names each secret whose value changed since the migration |
| Users, API keys, service accounts | Stay. A role in a namespace made from a workspace becomes the same role in that workspace. Grants in other namespaces go. An account with a server-wide role keeps that role alone, as v2 has no place for both. An account with no role in the default namespace is disabled, and such an API key expires, since v2 shows the DAGs without a workspace to every account. The question names them |
| Queued runs | A run that still waits goes back to its v2 queue. A run that v3 started does not |
| Schedules | The v2 scheduler goes on from the last tick of v3. A slot that v3 ran or skipped does not run again |
| Namespaces created since, namespaces being deleted | Set aside |
| DAG files | Not touched. v2 does not load the files in the DAG directory of a namespace. The question names those directories |

What is set aside goes to `<data_dir>/migration/undone-<time>/`, under the path where it was, and is never deleted.
Where v2 holds something already, for example because v2 started on the migrated data, that stays, and the data of v3
is set aside.

The command takes the migration lock. If it stops, run it again: it goes on where it stopped. After a command was
killed, the next one first waits about 30 seconds, until the lock that the killed one left is stale. After a second,
it says on stderr that it waits, as in `Going back to v2: waiting for lock`, and Ctrl+C ends the wait. When another
process holds the lock, the command changes nothing and says to try again once that process is done, after 35 seconds
at the latest. While it runs and after it is done, v3 changes nothing in the data and says why. Then install the
latest v2 release; releases before v2.28.0 do not find the logs of the runs that v3 made.

To migrate the data again, run `dagu migrate redo`. It waits for the migration lock as `dagu migrate undo` does. The
next start of v3 migrates it as the first start did, and saves a new copy.

## For clients

### API

The routes are under `/api/v1`. The query parameter `namespace` takes the name of a namespace. Without it, a
request addresses the default namespace.

| Requests about | Take `namespace` |
| --- | --- |
| DAGs, runs, artifacts, search, saved views, backfills, incidents | Yes |
| Queues | Yes. They answer the queues of the namespace and those in `config.yaml` |
| Base config, secrets, profiles, connections, notification routes, incident policies | Yes |
| Wiki, skills, git sync, files of the DAG directory, webhooks of DAGs | Yes |
| Nodes, node inventories, trusted host keys | Yes |
| Users, API keys, service accounts, sign-in | No |
| Workers, calendars, license, upgrades, remote nodes, OAuth apps, audit log | No |
| Changes of notification channels, notification settings and incident providers | No |

A run that a request starts, queues or retries belongs to the namespace of the request.

No request reads or changes base config, secrets, profiles, notification routes or incident policies outside a
namespace. Three of these settings have other routes than in v2:

| Settings of a namespace | Route | Route in v2 |
| --- | --- | --- |
| Notification routes | `/notification-routes/namespace` | `/notification-routes/global` |
| Incident policies | `/incident-policies/namespace` | `/incident-policies/global` |
| Profile defaults | `/profiles/_defaults` | `/profiles/_global` |

The routes of v2 answer `404`. So do its routes for workspaces: `/workspaces`, `/settings/workspaces/*`,
`/notification-routes/workspaces/*`, `/incident-policies/workspaces/*` and `/profiles/_workspaces/*`. Dagu does
not read the parameter `workspace`.

| Case | Status |
| --- | --- |
| The namespace does not exist, or the caller has no role in it. Both get the same answer | `404` |
| The namespace has no DAG of this name. The error and its field `details.namespaces` name the namespaces that have one, as far as the caller can see them. With external authorization, they name none | `404` |
| The route does not take `namespace`, or the request has it twice | `400` |
| The server has not opened the data of the namespace. Try again in a few seconds | `503` |

#### Library DAGs in the API

`library=true` beside `namespace` selects the DAGs of the [library](#library) and their runs in that
namespace, also when the namespace has a DAG of the same name. These requests take it:

- reads of DAGs, runs, logs and artifacts
- the search of DAGs, which then covers only the library
- a direct start of a DAG, and the retry and the stop of a run
- the save of the spec of a DAG, for admins
- the setup and the test of a [workload identity](116-workload-identity.md)

| Case | Status |
| --- | --- |
| Another request has `library` | `400` |
| The run would need a worker or a queue | `400` |
| The request also names a remote node | `400` |
| The server has no library. The error names `paths.alt_dags_dir` | `404` |

#### Queues in the API

A queue in `config.yaml` lists the runs of the namespaces that the caller can see, each with its namespace.
`hiddenQueuedCount` and `hiddenRunningCount` count the waiting and the active runs of the others. No field
says to which namespaces or DAGs these belong. With external authorization, a queue lists the runs of the
namespace that the request or the event stream names, and counts the others.

#### Routes for namespaces

| Route | Who | Effect |
| --- | --- | --- |
| `GET /namespaces` | Everyone | Lists the namespaces that the caller can see, the default namespace first. Each has `name`, `displayName`, `createdAt`, `role` and `state` |
| `POST /namespaces` | Admin | [Creates](#create) a namespace from `name` and the optional `displayName` |
| `PATCH /namespaces/{name}` | Admin | Changes `displayName`. An empty text sets it back to the name |
| `DELETE /namespaces/{name}` | Admin | [Deletes](#delete) the namespace |
| `GET /namespaces/migration-report` | Admin | Returns the [report](#report) of the migration, in `namespaces`, `moves` and `attention` |
| `POST /namespaces/unattached/{name}/restore` | Admin | Restores a namespace from [data without a namespace](#changed-on-disk) |
| `DELETE /namespaces/unattached/{name}` | Admin | Deletes that data |

For an admin, `GET /namespaces` also has `inPlaceFiles` in each namespace, `unattachedStateDirs` for data
without a namespace, and `warnings` about paths.

| Case | Status |
| --- | --- |
| The name or the display name is invalid | `400` |
| The caller is not an admin | `403` |
| The namespace or the report does not exist | `404` |
| The name is taken, or the request is refused for another reason. The error names it | `409` |

### Files of the DAG directory

Any file of the DAG directory of a namespace, such as a script beside a DAG, can be listed, read, saved and
deleted through the API, whether git sync is on or off. `path` is relative to the DAG directory, with `/`.

| Request | Answer |
| --- | --- |
| `GET /files?path=scripts` | The `entries` of one folder, folders first: `name`, `type` (`file` or `dir`), the `size` of a file, `ignored`, and `dag`, the name of the DAG whose file it is. Without `path`, the top of the DAG directory |
| `GET /files/content?path=…` | `hash`, `size`, `dag`, and `content`, the text of a UTF-8 file of up to 1 MiB |
| `PUT /files/content?path=…` with `{ content, hash }` | Saves the file, and makes the folders above it. Answers the new `hash`, and `created` for a file that was not there |
| `DELETE /files/content?path=…&hash=…` | Deletes one file. Answers `204` |

- `hash` is the lowercase hex SHA-256 of the file. To replace or delete a file, a client sends the hash of the
  file that it read. Dagu checks it and writes under the lock that saves of DAGs take, so no other save lands
  in between. A git sync pull or discard writes the file under the same lock, and keeps a save that lands
  first as a conflict. Without the hash, or when the file has changed since, the answer is `409` and nothing
  changes.
- A new file needs no hash. A save with the hash of a file that was deleted since gets `409`, so that it does
  not bring the file back, and makes no folder. Without the hash, it creates the file again.
- A delete takes one file, never a folder, and leaves a folder that it empties. A path where nothing is gets
  `404`.
- A save replaces the file whole, as a pull does. A reader sees the old file or the new one, also after a
  crash. A file that is no DAG keeps its mode, and one that starts with `#!` becomes executable where it is
  readable. A new file can be read and written by its owner alone, as a pulled file can, and so can a DAG file
  once saved, as the DAG editor saves it.
- The body of a save is checked also while `server.strict_validation` is off: one that is not sent as
  `application/json`, lacks `content` or has `null` for it, or has another field gets `400`, and one over
  8 MiB gets `413`.
- A file is the file of a DAG when the lookup of the DAG by its name finds that very file. Such a file is saved
  and deleted as a DAG is. A save that is no valid DAG gets `400`, and so does a new DAG file whose name another
  DAG has, also when the other one is made at the same time. With external authorization, each request for
  the file of a DAG, and the save of a new one, also asks for `workflows.write` on that DAG, as the requests of
  the DAG do.
- `400` also for a path that leads out of the DAG directory, through a symbolic link or to one, a path with
  `\` on Windows, a path that spells an existing file or folder otherwise than it is on disk, where the file
  system ignores case (the error names the spelling on disk), a hidden file, a file or folder of another
  namespace or of the library, such as a DAG that migration recorded to run in place as another namespace's,
  and a file that has a page of its own: a Wiki page, skill, calendar, A2A agent, or the base config. The list
  leaves out hidden files, and the files and folders of other namespaces.
- A file that migration recorded for its unsettled workspace label is hidden, as the requests of DAGs hide it,
  from a caller whose role in the default namespace is a Fallback grant alone: the list leaves it out, and a
  request for it gets `404`.
- **Hidden files** are never shown or written: `.env` and `.env.*`, except `.env.example`, `.env.sample` and
  `.env.template`; `*.pem`, `*.key`, `*.p12`, `*.pfx`, the private keys that OpenSSH names by
  default (`id_rsa`, `id_dsa`, `id_ecdsa`, `id_ecdsa_sk`, `id_ed25519`, `id_ed25519_sk`), `.netrc` and
  `.git-credentials`; `.git` and `.DS_Store`; symbolic links; and the files that Dagu keeps for itself, such
  as the temporary file of a write. Names match without regard to case.
- `ignored` marks a file that a `.gitignore` ignores, by the rules of Git. While git sync is on, the
  `.gitignore` files of the repository above the synced folder count too, and every file is ignored when the
  synced folder lies in an ignored folder. A `.gitignore` that is a symbolic link is not read, as Git does not
  read one.
- Everyone who can read the git sync of the namespace can list. The text and every change need the right to
  edit the DAGs of the namespace. While git sync does not publish, the text can still be read, and a change
  gets `403`.
- The [audit log](#audit-log) records each save and deletion with its path, never the text. That of a DAG file
  is recorded as the change of its DAG.

### Search

A search of DAGs or wiki pages without `namespace` covers every namespace that the caller can see. Each result
names its namespace. With `namespace`, it covers only that one. The cursor for the next page works only for
the search that returned it.

### Live updates

The event stream `GET /events/stream` takes `namespace`. All topics of a stream belong to this namespace,
except `dagrunnotices:allnamespaces`. A client that needs two namespaces opens two streams.

The topic `dagrunnotices:allnamespaces` gives the latest changes of runs in every namespace that the caller can
see, up to 100. Each change names its namespace. With external authorization, the topic needs `stream.read` on the
server. Without it, the topic fails with the code `unauthorized`, and `dagrunnotices:all` still gives the changes of
the stream's namespace.

A stream always opens, since a browser cannot read the error of a refused one. When it cannot serve its
namespace, the topics fail with the code `invalid_namespace`, and `message` gives the reason:

```json
{"topic": "...", "code": "invalid_namespace", "message": "namespace \"infra\" not found"}
```

| Case | What the client gets |
| --- | --- |
| The namespace does not exist, or the caller has no role in it | The error above, when it adds topics |
| The caller loses the role, or the namespace is deleted | A `topic_error` event with the error above for each topic |
| The credentials of the caller stop working | The stream closes |
| The external policy stops allowing `stream.read` on the server | A `topic_error` event with the code `unauthorized` for `dagrunnotices:allnamespaces` |
| A request to `/events/stream/topics` names another namespace than the stream | `400` |
| The stream has `library` | The error above. The library has no live updates |

Dagu checks the role, the credentials and the external policy with each heartbeat of the stream, every 10 seconds by
default.

### Webhooks

| URL | Reaches |
| --- | --- |
| `/webhooks/{namespace}/{name}` | The DAG in this namespace |
| `/webhooks/{name}` | The DAG that had this URL in v2, wherever the migration put it. Otherwise, the DAG in the default namespace |

- Each webhook belongs to one DAG in one namespace, and has its own token.
- The run waits in the queues of its namespace. The request gets `200` as soon as the run is queued.
- Library DAGs have no webhooks. A URL that leads to one, or to an unknown namespace, gets `404`.
- A namespace that is being deleted refuses its webhooks.

**Public URLs.** The limit of the plan counts the public URLs of all namespaces together. Dagu refuses a new
one above the limit. While a namespace is `missing`, Dagu Cloud keeps the requests to its public URLs until
the namespace is back, but for 7 days at most. It keeps up to 1,000 requests for each URL.

### MCP

The tools take `namespace`. `dagu_read` and `dagu_execute` also take `library`. A URI of a DAG or a run has
`?namespace=<name>`, and a wiki page is `dagu://wiki/{namespace}/{path}`. These specs have the details:

| Topic | Spec |
| --- | --- |
| Resources and URIs | [Spec 020](020-mcp-server.md#namespaces) |
| `dagu_read` | [Spec 021](021-mcp-read-tool.md#namespaces) |
| `dagu_change` | [Spec 022](022-mcp-change-tool.md#namespaces) |
| `dagu_execute` | [Spec 036](036-mcp-execute-tool.md#namespaces) |
| `dagu_watch` | [Spec 113](113-mcp-watch-tool.md#namespaces) |
| Git sync | [Spec 115](115-mcp-sync-tool.md#namespaces) |

## User interface

**Selector.** People who can see more than one namespace select one of them. Every page then shows this
namespace. The browser remembers it. Admins always have the selector, with the entries New namespace and
Manage namespaces.

**Switch.** The page stays when the other namespace has it too, such as a DAG of the same name. Otherwise, the
list opens. A page with unsaved changes asks first.

**Links.** A link with `?namespace=<name>` selects that namespace. For a namespace that the person cannot see,
the page says that it was not found, and the selection stays.

**New namespace.** The dialog asks for a display name and suggests a name. It says that the name cannot change
later.

| Page | What it shows |
| --- | --- |
| Namespaces, for admins | All namespaces with their state, files that run in place, data without a namespace, warnings about paths, and the migration report |
| Library | The library DAGs, with a warning on each one that has a schedule. Only admins can edit |
| Files | The files of the DAG directory and the git sync of the namespace. Settings from `config.yaml` are read-only |
| API keys, for managers of a namespace | The keys that they manage. They can give roles only in the namespaces where they are `manager` |

While the DAG directory of the namespace is missing, every page says so.

## Old names from before the rename

Earlier v2 releases called a namespace a project. Until v3.1, Dagu accepts the old names. An old setting,
option, variable or command logs a warning.

| Old name | New name |
| --- | --- |
| `paths.projects_dir`, `DAGU_PROJECTS_DIR`, `--projects-dir` | `paths.namespaces_dir`, `DAGU_NAMESPACES_DIR`, `--namespaces-dir` |
| `project_mappings`, `default_project_access`, and their variables such as `DAGU_AUTH_OIDC_PROJECT_MAPPINGS` | `namespace_mappings`, `default_namespace_access`, and variables such as `DAGU_AUTH_OIDC_NAMESPACE_MAPPINGS` |
| `project` in a mapping | `namespace` |
| `--project`, `DAGU_PROJECT`, `dagu project` | `--namespace`, `DAGU_NAMESPACE`, `dagu namespace` |
| `?project=`, `/projects` in the API and in links | `?namespace=`, `/namespaces` |
| `projectGrants`, and `project` in a grant | `namespaceGrants`, `namespace` |
| `projects` in the request that shares a key | `namespaces` |
| `project` in MCP tools, URIs and prompts | `namespace` |

- Both names together are an error for an option, for a setting in `config.yaml` and for the variable of such
  a setting. For `DAGU_NAMESPACE`, the API and MCP, they are an error only with different values.
- For the namespaces folder, the source decides first: an option wins over a variable, and a variable over
  `config.yaml`.
- An existing folder `projects` is still used when `paths.namespaces_dir` is not set and the folder
  `namespaces` does not exist.

Dagu also still gives the old names, beside the new ones:

- `DAGU_PROJECT` in a step
- `{{project.name}}` and `{{project.displayName}}` in templates
- `PROJECT_NAME` and `PROJECT_DISPLAY_NAME` in a command channel
- `project` in the default payload of a webhook channel
- `projects` in the answers about a shared key

Dagu ignores the old switch, `experimental_projects` and `DAGU_EXPERIMENTAL_PROJECTS`, as it does the new one.

The hook for external authorization gets only the new names: the resource type and property `namespace`, and
the actions `namespaces.read` and `namespaces.write`. Before you upgrade to v3.0, rename `project`,
`projects.read` and `projects.write` in your policy.
