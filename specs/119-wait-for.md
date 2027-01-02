# Spec 119: Waiting Before an Attempt

A step with `wait_for` waits until what it needs is there, before each of its attempts: the internet, a service, or a
file. A workflow on a laptop then gets through sleep, lost Wi-Fi and missing network drives without using up the retries
of its steps.

## Scope

This spec defines:

- the step fields `wait_for`, `wait_timeout_sec` and `on_wait_timeout`, their place in `defaults`, and which values are
  errors
- when a step waits, and when each condition is met
- how long a step waits at most, and what ends a wait
- what a wait means for the schedule of the DAG
- what a person sees during a wait, and what a wait costs

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| References such as `${params.API}` | [Spec 003](003-value-resolution.md) |
| `timeout_sec` and `retry_policy` of a step, and the status of a run | [Spec 013](013-step-run.md) |
| Preconditions, which Dagu checks once, and which skip a step | [Spec 023](023-preconditions.md) |
| Steps that only wait, such as `wait.file` and `wait.http` | [Spec 039](039-wait.md) |
| `repeat_policy` | [Spec 075](075-repeat-policy.md) |
| Slots of a schedule that count as missed | [Spec 086](086-backfill.md#slots-that-a-wait-held-back) |
| The key `nodes` | [Spec 089](089-node-targeting.md) |
| Workflow tests | [Spec 101](101-workflow-tests.md) |

## Example

```yaml
schedule: "*/10 * * * *"
steps:
  - id: backup
    run: ./backup.sh
  - id: upload
    depends: backup
    run: ./upload.sh
    timeout_sec: 300
    retry_policy: {limit: 3, interval_sec: 60}
    wait_for: internet
    wait_timeout_sec: 60
    on_wait_timeout: skip
handler_on:
  failure:
    run: ./notify.sh
    wait_for: https://hooks.slack.com
    wait_timeout_sec: 120
```

- **Online,** each step starts at once, and `wait_for` has no effect that a person sees.
- **Offline,** `backup` runs every ten minutes as usual. `upload` waits for a minute, and is then skipped. The run
  succeeds, and the next one tries again.
- **When the connection drops during `upload`** and the script fails, the retry waits for the internet before it starts.
  The waits use up neither the `limit` of the retries nor the `timeout_sec` of the step.
- **The handler** waits for its service for two minutes at most.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG.
- **Attempt**: one execution of a step: the first, a retry of its `retry_policy`, or a repetition of its
  `repeat_policy`.
- **Handler**: a step under `handler_on`.
- **Condition**: one thing that `wait_for` names: the internet, a service, or a file.
- **Service**: a web address, or a host and a port.
- **Wait**: the time before one attempt in which the step checks its conditions.
- **Check**: one look at one condition.

## The fields

| Field | Type | Meaning |
| --- | --- | --- |
| `wait_for` | string or list of strings | The [conditions](#conditions) that must be met before each attempt |
| `wait_timeout_sec` | integer | The longest time of each wait, in seconds. Without it, or with `0`, a step waits without limit, and a handler for an hour at most. |
| `on_wait_timeout` | string | What the step does when a wait reaches this time: `fail` or `skip`. The default is `fail`. See [Longest wait](#longest-wait). |

### Conditions

| Text | The step waits until |
| --- | --- |
| `internet` | The [internet](#the-internet) can be reached |
| A URL that starts with `https://`, `http://` or `tcp://` | The [service](#a-service) at this address answers |
| A path that starts with `/`, `~/`, `./` or `../` | The [file or folder](#a-file) exists |
| `none` | It does not wait. This turns off a [default](#defaults-for-all-steps). |

On Windows, a path can also start with a drive, such as `C:\` or `C:/`, and `\` can take the place of `/`. The same
texts are paths on every system, so a DAG can load on Linux and run on a Windows worker. On another system, such a path
cannot exist, so the step fails:
`wait_for`: `names a path of Windows, and this host runs linux; run the step on Windows`.

Any other text is an error. A typing mistake such as `internt` then does not become a file that never exists.

**Several conditions.** In a list, all conditions must be met. The list can hold several of the same kind:

```yaml
wait_for:
  - internet
  - tcp://db.example.com:5432
  - /Volumes/nas/reports
wait_timeout_sec: 3600
```

**References.** A condition can hold references, such as `${params.API}/health`
([Spec 003](003-value-resolution.md#step-fields)). They resolve before each wait, and the result decides which kind of
condition it is. A reference without a value fails the step, since the text left with it can still be a valid path,
such as `/data/${params.TYPO}/in`, that never exists. A plain variable without a value, such as `$INBOX`, fails only a
path: a URL can hold a `$` as text, such as `?$top=1`, and the check of a service names its host. A condition is a
[path field](003-value-resolution.md#path-fields), so a `\` before a reference stays in the path.
`wait_timeout_sec` and `on_wait_timeout` take no references.

### Defaults for all steps

The three fields can stand under `defaults`. Each one applies to every step of the DAG that does not set the same field
itself:

```yaml
defaults:
  wait_for: internet
  wait_timeout_sec: 3600
steps:
  - id: build
    run: ./build.sh
    wait_for: none
  - id: archive
    run: cp report.pdf /Volumes/nas/reports/
    wait_for: /Volumes/nas/reports
```

- `build` does not wait.
- `archive` waits for the drive and not for the internet, since its `wait_for` replaces the one of `defaults`. It still
  waits for an hour at most.
- **Handlers and bodies.** The defaults apply to handlers, and to the steps in the body of a `foreach` step.
- **Base config.** A field in `defaults` of the DAG replaces the same field of the
  [base config](102-namespaces.md#base-config), also with `none` or `0`.
- **Steps that cannot wait.** A step that [cannot have `wait_for`](#which-steps-can-wait) ignores the defaults.

### Errors

A value without a reference is checked when the DAG loads. When it is invalid, the DAG does not load, and
`dagu validate` fails. A value with a reference is checked before the wait. When the result is invalid, the step
fails. No error repeats a condition, since a URL can hold a token.

| Value | Error |
| --- | --- |
| A text that is none of the [conditions above](#conditions) | `wait_for`: `must be internet, none, a URL, or a path that starts with /, ~/, ./, or ../` |
| A URL with another scheme, such as `ftp://` | `wait_for`: `must start with http://, https://, or tcp://` |
| A URL without a host | `wait_for`: `has no host` |
| A port outside 1 to 65535 | `wait_for`: `has a port outside 1 to 65535` |
| `tcp://` without a port | `wait_for`: `needs a port after tcp://, such as tcp://db.example.com:5432` |
| `tcp://` with a user, a path, a query or a fragment | `wait_for`: `has more than a host and a port after tcp://` |
| Before a wait, a reference without a value, such as `${params.TYPO}`, or in a path a plain variable without one, such as `$INBOX` | `wait_for`: `${params.TYPO} has no value; give it one, or correct the reference` |
| An empty list | `wait_for`: `names nothing to wait for; use none to turn off the default` |
| `none` in a list with other conditions | `wait_for`: `cannot have none beside other conditions` |
| Anything else than a text or a list of texts, such as an object | `wait_for`: `must be a text or a list of texts; set the longest wait with wait_timeout_sec` |
| `wait_timeout_sec` that is not a whole number from 0 | `wait_timeout_sec`: `must be a whole number of seconds, or 0 for no limit` |
| Another value of `on_wait_timeout` | `on_wait_timeout`: `must be fail or skip` |
| A step sets `wait_timeout_sec` or `on_wait_timeout`, and waits for nothing | The field: `needs wait_for` |
| A step sets `on_wait_timeout`, and waits without limit | `on_wait_timeout`: `needs wait_timeout_sec` |

- In a list, an error names the entry too, such as `wait_for[1]`.
- An error in `defaults` names the field with `defaults.` before it.
- The last two rows count what the step takes from `defaults`. They do not apply to the fields of `defaults` themselves.
- **No silent `skip`.** For an `on_wait_timeout` that the step takes from `defaults`, the last row applies only when
  nothing sets `wait_timeout_sec`: not the step, not `defaults`, not the base config. So a `skip` of `defaults` cannot
  go without effect unnoticed, and `wait_timeout_sec: 0` says that a wait without limit is intended.

### Warning about a schedule

A wait without limit can keep the schedule of a DAG from starting it, for example after a mistake in an address. No step
fails, so no handler runs and no mail goes out. `dagu validate` and the editor warn about it when all of this is true:

- The DAG has a `schedule` that starts runs.
- The DAG has no `timeout_sec`.
- A step waits without limit, and neither the step nor `defaults` says so with `wait_timeout_sec: 0`.

One warning names all these steps:

```text
the steps fetch and upload can wait without limit, and the schedule starts no other run meanwhile; set wait_timeout_sec, or 0 when this is intended
```

Handlers do not count, since they wait for an hour at most.

## Which steps can wait

- **Any step,** whatever runs in it.
- **A handler of `handler_on`.** Without a longest time, it waits for an hour at most, so that it does not keep a run
  from ending for days. `wait_timeout_sec` can make this time shorter or longer. After a stop of the run, a handler
  [does not wait](#a-handler-after-a-stop). All this is also true for a step in the `foreach` of a handler.
- **Not `action: human.task`.** It waits for a person, so each of the three fields on the step is an error, and the DAG
  does not load: `action human.task does not support wait_for`.
- **A command step with `nodes`** waits in the child run of each node, on the host that runs it. The parent run does
  not wait ([Spec 089](089-node-targeting.md#other-keys-of-the-step)).
- **Not a `dag.run` step with `nodes`.** It runs another DAG on each node, so each of the three fields on the step is an
  error, and the DAG does not load: `wait_for`:
  `a dag.run step with nodes runs another DAG on each node; put wait_for on the steps of the called DAG`.

**Where the wait happens.** Dagu itself checks, on the host that executes the run, as for
[wait actions](039-wait.md#what-a-waiting-step-costs). This is also true for a step in a container, in a sandbox, or
over SSH. So `localhost` means this host, and a file must be visible on this host. On a worker, the worker checks.

## When a step waits

A step waits before every attempt: the first, each retry, and each repetition. The order is:

1. The step waits for its dependencies, and Dagu checks its preconditions ([Spec 023](023-preconditions.md)).
2. Before a retry or a repetition, the step waits for its interval.
3. The step waits for its conditions.
4. The attempt starts. Only now do the `timeout_sec` of the step start to count, and the step get its credentials.

**Several conditions.** Dagu checks them one after the other, in the order of the list. The first one that is not met
ends the round, and the next round starts from the beginning. The attempt starts after a round in which all conditions
are met.

**Nothing to wait for.** When the first round finds all conditions met, the attempt starts at once. The step writes no
log line, and its status does not change.

**Between checks.** After a check fails, the next round starts 5 seconds later. There is no setting for this.

### The internet

Dagu asks well-known web addresses, and one answer is enough:

1. `https://cp.cloudflare.com/generate_204`
2. `https://www.gstatic.com/generate_204`

- **Order.** Dagu asks the first address. It asks the next one when an address fails or has not answered within 2
  seconds, and still accepts a later answer of the earlier one. So a network that blocks one address does not look
  offline, and a check normally sends one request.
- **Answer.** An address answers under the same rules as an `https://` [service](#a-service). So the login page of a
  Wi-Fi network does not count as the internet. A network that lets one of these addresses through before the login
  does.
- **Failure.** The check fails when all addresses fail, or when none has answered within 10 seconds.
- **What it does not show.** The service that a step uses can still be down, or need a VPN. For such a step, name the
  service.

**Other addresses.** `internet_check_urls` in the config file replaces the list, for example in a network that blocks
these addresses:

```yaml
internet_check_urls:
  - https://intranet.example.com
```

The environment variable `DAGU_INTERNET_CHECK_URLS`, with commas between the addresses, comes before the config file. An
empty list means the default. The setting of the host that executes the run counts. Each address must start with
`https://` and have a host. Otherwise each command of Dagu fails at its start, and names the key. When addresses hang, a
check gets to the first five of the list before its 10 seconds end, so put the ones that answer most often first.

Dagu asks these addresses only for a step that waits for the internet.

### A service

The URL decides the check:

| URL | The service answers when |
| --- | --- |
| `https://host[:port][/path]` | It returns an HTTP response with any status but `502`, `503` and `504`. |
| `http://host[:port][/path]` | The same |
| `tcp://host:port` | It accepts a TCP connection. Use this for SSH, databases, mail servers, and so on. |

**HTTP checks:**

- **Request.** Dagu sends a `HEAD` request to the URL. It carries no credentials of the URL, such as
  `https://user:password@host`, since a response such as `401` or `404` counts too.
- **`502`, `503` and `504`** do not count. A load balancer or a proxy sends them when it cannot reach the service behind
  it, and a service sends `503` while it starts or has too much to do. The reason is then `got status 503`. To wait for
  one certain status, use [`wait.http`](039-wait.md#waiting-for-a-web-address).
- **Redirects.** Dagu does not follow a redirect. The redirect is a response, and so it counts, also when its
  `Location` is not a valid URL.
- **No response.** A check also fails when no response comes: the name does not resolve, the connection is refused or
  breaks, the certificate cannot be verified, or nothing comes within 10 seconds. There is no setting to skip the
  certificate check.
- **Proxy.** A check uses the proxy that the variables `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY` of the Dagu process
  name.

Only `https://` tells the service from something that answers in its place: the login page of a Wi-Fi network, or a
proxy. These can answer an `http://` request themselves, but cannot show the certificate of the service. With
`http://`, a wait can end while the service is still out of reach.

**TCP checks.** Dagu opens a TCP connection to the host and the port, and closes it at once. It sends nothing, and uses
no proxy. A check fails when the connection is refused or does not open within 10 seconds.

### A file

The condition is met when a file or a folder exists at the path.

- **Path.** A relative path starts at the [working directory](013-step-run.md#working-directory) of the step. The system
  reads the path as it does for the command of the step. So on Linux and macOS, `..` after a symbolic link leaves the
  folder that the link points to, and a `/` at the end needs a folder. A `~` at the start is the home folder of the user
  that runs Dagu. Dagu does not expand a pattern such as `*.csv`.
- **Network drives.** Name a file or a folder on the drive, not the folder at which the drive is mounted. On many
  systems, that folder also exists while the drive is missing.
- **Drives that hang.** When the system does not answer within 10 seconds, as for a network drive that is gone, the
  check fails. Dagu does not look at the path again until the system has answered.
- **No access.** When Dagu is not allowed to look at the path, the step fails at once, as with
  [`wait.file`](039-wait.md#waiting-for-a-file). Its `retry_policy` applies. Any other error, such as a drive that is
  not reachable, is a failed check.
- **Unfinished files.** The condition is met as soon as the path exists, even when a program still writes to the file.

Use `wait.file` when the wait is a step of its own, such as for the export of another program, or to wait until a file
is gone. Use `wait_for` when each attempt of a step needs the file.

## While a step waits

The step is a running step:

- Its status, and that of its run, is `running`.
- It keeps its place: the run counts toward the limit of its queue, and the step toward the `max_active_steps` of the
  DAG.
- The `timeout_sec` of the DAG goes on.
- Steps that do not depend on it go on.

## What ends a wait

| Event | Then |
| --- | --- |
| All conditions are met. | The attempt starts. |
| The wait reaches its [longest time](#longest-wait). | The step is `failed` or `skipped`. |
| Dagu is not allowed to look at the path of a file. | The step is `failed`. |
| The run is stopped, for example with `dagu stop`, or ends early in another way, such as on an error in a precondition of another step. | The step is `aborted`, at once. |
| The run is stopped while a handler waits. | The handler is `failed` or `skipped` once its first round of checks is over. See [A handler after a stop](#a-handler-after-a-stop). |
| The run reaches the `timeout_sec` of the DAG. | The step is `aborted`, also when it has a `timeout_sec` of its own. |

- **Stop.** A stop ends the wait of a step at once, also for a step with `repeat_policy`, which a stop otherwise lets
  finish its execution in progress.
- **End of the process.** When the process of the run ends during a wait, the wait ends with it. A retry of the run
  waits again.

### Longest wait

When a wait reaches `wait_timeout_sec`, or the hour of a handler, `on_wait_timeout` decides:

| `on_wait_timeout` | Before the first attempt | After an attempt |
| --- | --- | --- |
| `fail` | The step is `failed`. | The step is `failed`. |
| `skip` | The step is `skipped`. | The step keeps the result of its last attempt. |

- **Failed.** The step counts as any failed step, and `continue_on` applies
  ([Spec 013](013-step-run.md#failed-steps-and-run-status)).
- **Skipped.** The step counts as one whose [precondition is not met](023-preconditions.md#step-level-status-effects).
  The run can still be `succeeded`, and the steps after it are skipped too, unless the step has `continue_on: skipped`.
  A skipped handler does not change the status of the run.
- **After an attempt.** `skip` never hides a failure: a step whose attempt failed stays `failed` when the wait before
  its retry takes too long. A step that repeats keeps the result of its last execution.
- **In a chat.** A wait before a turn that answers a message or a push-back counts as a failed turn, also with `skip`:
  the [chat waits again](114-agent-conversations.md#time-limit-failure-and-retry) with the error.
- **No further attempt.** The `retry_policy` of the step does not run it again, whatever its keys, and its
  `repeat_policy` does not repeat it, also with `repeat: until`. The wait is not the step's own `timeout_sec`, so
  `on_timeout` does not retry it either.

The step names the condition that was not met, with the reason of the last check. It does so for a skipped step too:

| Condition | Text |
| --- | --- |
| The internet | `wait_for: the internet was not reachable within <time>: <reason>` |
| A service | `wait_for: <host> was not available within <time>: <reason>` |
| A file | `wait_for: <path> did not exist within <time>: <reason>` |

When the wait ends during its first check, the text has no reason.

### A handler after a stop

A stop of the run does not end a handler ([Spec 013](013-step-run.md#retries-of-a-handler)), but it ends its wait. So a
stopped run does not go on for an hour because a handler waits:

- **One full round.** Each attempt of a handler gets one full round of checks, whenever the stop comes, also in
  `handler_on.init`, `handler_on.abort` and `handler_on.exit`. The stop does not cut this round off: each check has its
  usual longest time. When all conditions are met, the attempt starts.
- **After it,** the stop ends the wait at once, also during a later round or the pause between two rounds.

When a condition is not met, the wait counts as one that has reached its longest time. So `on_wait_timeout` decides, and
there is no further attempt. The text of the handler then has `when the run was stopped` in place of `within <time>`.

## Schedules and other runs

A run in which a step waits is `running`, also for the schedule and the queue:

- **Later slots are skipped.** While the run is active, the schedule starts no other run of the DAG, as during any run.
  Dagu does not make up for these slots by itself, whatever `overlap_policy` says.
- **A backfill can run them.** For a DAG that [reads its slot](086-backfill.md#dags-that-read-their-slot), such as one
  with `dates`, the slots that pass while the run [waits](#what-a-person-sees) count as missed. Once the wait is over,
  Dagu offers to backfill them. For any other DAG, the next run does the same work.
- **One run goes on.** After an outage, only the run that waited goes on, not one for each skipped slot. The next slot
  then starts as usual.
- **Local steps stop too.** The steps of the skipped runs do not run either, also those that need no network. This is
  true for the wait of a handler as well. For a DAG that runs often, set a `wait_timeout_sec` shorter than the time
  between two slots. Use `on_wait_timeout: skip` when the next run can do the work, as in the [example](#example).
- **Different DAGs** that wait for the same condition go on within about 5 seconds of each other. To limit how many run
  at once, give them a shared queue.

## What a person sees

Each place names the condition that is not met:

| Condition | Text |
| --- | --- |
| The internet | **Waiting for the internet** |
| A service | **Waiting for api.github.com**, with the host of the service, and its port when the URL names one |
| A file | **Waiting for /Volumes/nas/reports**, with the path |

A long path is cut on the screen. Its tooltip and a screen reader have all of it.

**The panel of the step** reads **Running · Waiting for the internet**. Below, it shows the reason of the last check
and how long the step has waited. So a mistake in an address, such as `api.githb.com`, does not look like a missing
connection. The time counts on while the page is open, and stops when the wait ends.

**The graph.** The card of the step has the border of a running step, and its second line names the condition in place
of what the card shows there, such as the command, whatever kind of card it is. The tooltip of that line keeps what it
replaced, and has the whole path when the card shortens it. A compact card names the condition in its tooltip.

**Lists of runs, and the header of a run.** A run waits when every step of it that works now waits. Its status then
reads **Running · Waiting for the internet**, with the condition of the step that has waited longest. When another step
still works, it reads **Running**. A wait comes before **Healthy**: a service DAG whose steps all wait reads
**Running · Waiting for …** too. The wait of a child run shows in the child run, not in its parent.

**`dagu status`** shows the condition and the reason behind the status of the step, also for a run of a remote
context:

```text
[running, waiting for the internet: dial tcp: lookup cp.cloudflare.com: no such host]
```

**The API and MCP.** In the run details, the entry of the step in `nodes` has the field `waitingFor` while the step
waits. [`dagu_read`](021-mcp-read-tool.md#steps-of-a-run) has it in `steps`:

| Field | Meaning |
| --- | --- |
| `waitingFor.kind` | `internet`, `service` or `file` |
| `waitingFor.target` | For `service`, the host, with the port when the URL names one. For `file`, the path, with references and `~` replaced. Absent for `internet`. |
| `waitingFor.reason` | Why the last check failed, as in the log of the step, and at most 200 characters long. A longer reason is cut, and ends with `…`. |
| `waitingFor.since` | When the wait began, as an RFC 3339 time |

- With several conditions, `kind`, `target` and `reason` belong to the one that is not met, and change with it. `since`
  stays the same.
- `waitingFor` is absent once the wait ends, and for a step that is not `running`.
- A run that waits has the same field in lists of runs and in the run details, for the step that has waited longest.

**The log of the step.** The step writes a line to its standard error when a wait begins, when the condition that is not
met or the reason changes, and when the conditions are met:

```text
wait_for: waiting for the internet: dial tcp: lookup cp.cloudflare.com: no such host
wait_for: waiting for /Volumes/nas/reports: does not exist
wait_for: /Volumes/nas/reports exists after 2m15s
```

The last line names the condition that was met last: `the internet is reachable after 2m15s`,
`api.github.com answered after 2m15s`, or `<path> exists after 2m15s`.

**What a reason can hold,** in every place:

- **The internet.** The reason is the one of the first address in the list.
- **URLs.** It names only the host and the port of a service, never the rest of its URL. When a check goes through a
  proxy, it names the host and the port of the proxy too, without its credentials.
- **Secrets** are masked in reasons and in targets. A reason is masked before it is cut, so a cut never leaves a part
  of a secret.

**`foreach`.** The details of an item of a `foreach` step do not show the wait of a step in its body. The log of that
step does.

## Dry runs and workflow tests

A dry run with `dagu dry` does not wait. Neither does a workflow test ([Spec 101](101-workflow-tests.md)), also for a
real step.

## What a wait costs

- **Checks.** One round every 5 seconds for each waiting step, from the host that runs it. A round is at most one check
  of each condition. A check of the internet is at most one small request for each of its addresses. The checks end with
  the wait.
- **Status.** The run status is written when a wait begins, when it ends, and when the condition that is not met or the
  reason changes, so at most once every 5 seconds. While the wait lasts, the status holds the condition, the reason and
  a time, under 1 KB besides the host or path.
- **Conditions that are met at once.** One round for each attempt, and no write. A default applies to every step, so a
  DAG with `defaults.wait_for: internet` sends one request for each attempt of each step that does not turn it off.

## Examples

These cases can become black-box tests:

| Case | Result |
| --- | --- |
| `wait_for` names a server that answers `404`. | The step runs. |
| `wait_for` names a server that answers `503`, and `wait_timeout_sec: 1` | The step fails with `was not available within 1s: got status 503`. |
| `wait_for: tcp://127.0.0.1:<closed port>` and `wait_timeout_sec: 1`, with a `retry_policy` | The step fails after a second, with `was not available within 1s`. Its command never runs, and it is not retried. |
| The same with `on_wait_timeout: skip` | The step is `skipped`, and the run succeeds. |
| `on_wait_timeout: skip`, a `retry_policy`, and a service that goes away during the first attempt, which fails | The step is `failed`. |
| `wait_for: internet`, with a server of the test in `DAGU_INTERNET_CHECK_URLS` whose certificate the host does not trust, and a `wait_timeout_sec` | The step fails with `the internet was not reachable within`. |
| `wait_for: ./ready`, and another step that creates `ready` in the same folder after a second | The step runs after the file exists. |
| `wait_for: ./missing` and `wait_timeout_sec: 1` | The step fails with `did not exist within 1s`. |
| `wait_for` with a list of a file that exists and a service with a closed port, and `wait_timeout_sec: 1` | The step fails, and its error names the service. |
| `dagu stop` while a `handler_on.exit` waits for a closed port | The handler fails with `was not available when the run was stopped`, and the run ends. |
| `dagu stop` during a step, with a `handler_on.abort` that waits for a closed port | The handler checks once and fails, and the run ends. |
| A DAG with `timeout_sec: 1`, and a step with `timeout_sec: 60` that waits for a closed port | The step is `aborted`. |
| A DAG with a `schedule`, and a step with `wait_for: internet` and no longest wait | `dagu validate` succeeds, with a warning that names the step. |
| The same with `wait_timeout_sec: 0` on the step | `dagu validate` gives no warning. |
| `defaults.wait_for` names a closed port. One step has `wait_for: none`. | That step runs. The others wait. |
| `wait_for: internt` | The DAG does not load: `must be internet, none, a URL, or a path`. |
| `wait_for: tcp://db.example.com` | The DAG does not load: `needs a port after tcp://`. |
| `wait_for: []` | The DAG does not load: `names nothing to wait for`. |
| `wait_for: {url: https://example.com}` | The DAG does not load: `must be a text or a list of texts`. |
| `on_wait_timeout: skip` with `wait_for: internet` and no `wait_timeout_sec`, on a step | The DAG does not load: `needs wait_timeout_sec`. |
| `action: human.task` with `wait_for` | The DAG does not load: `does not support wait_for`. |
| `action: human.task` without `wait_for`, in a DAG with `defaults.wait_for` | The DAG loads, and the task does not wait. |
| `dagu dry` of a step that waits for a closed port | The dry run succeeds at once. |
