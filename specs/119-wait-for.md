# Spec 119: Waiting Before an Attempt

A step with `wait_for` waits until what it needs is there, before each of its attempts: the internet, a service, or a
file. A workflow on a laptop then gets through sleep, lost Wi-Fi and missing network drives without using up the retries
of its steps.

## Scope

This spec defines:

- the step field `wait_for`, its place in `defaults`, and which values are errors
- when a step waits, and when each condition is met
- how long a step waits at most, and what ends a wait
- what a person sees during a wait, and what a wait costs

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| References such as `${params.API}` | [Spec 003](003-value-resolution.md) |
| `timeout_sec` and `retry_policy` of a step, and the status of a run | [Spec 013](013-step-run.md) |
| Preconditions, which Dagu checks once, and which skip a step | [Spec 023](023-preconditions.md) |
| Steps that only wait, such as `wait.file` and `wait.http` | [Spec 039](039-wait.md) |
| `repeat_policy` | [Spec 075](075-repeat-policy.md) |
| The key `nodes` | [Spec 089](089-node-targeting.md) |
| Workflow tests | [Spec 101](101-workflow-tests.md) |

## Example

```yaml
defaults:
  wait_for: internet
steps:
  - id: build
    run: ./build.sh
    wait_for: none
  - id: publish
    depends: build
    run: ./publish.sh
    timeout_sec: 300
    retry_policy: {limit: 3, interval_sec: 60}
  - id: archive
    depends: publish
    run: cp report.pdf /Volumes/nas/reports/
    wait_for: /Volumes/nas/reports
handler_on:
  failure:
    run: ./notify.sh
```

The run starts while the laptop is offline.

- `build` needs no network, and starts at once.
- `publish` waits, and its first attempt starts once the laptop is online. When the connection drops during the attempt
  and the script fails, the retry waits for the internet again before it starts. The waits use up neither the `limit` of
  the retries nor the `timeout_sec` of the step.
- `archive` waits until the network drive is there. It does not wait for the internet, since its own `wait_for` replaces
  the default.
- The handler waits for the internet, for an hour at most.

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

## The field `wait_for`

`wait_for` is a text with one condition, or an object.

### As a text

| Text | The step waits until |
| --- | --- |
| `internet` | The [internet](#the-internet) can be reached |
| A URL that starts with `https://`, `http://` or `tcp://` | The [service](#a-service) at this address answers |
| A path that starts with `/`, `~/`, `./` or `../` | The [file or folder](#a-file) exists |
| `none` | It does not wait. This turns off a [default](#a-default-for-all-steps). |

```yaml
wait_for: tcp://db.example.com:5432
```

On Windows, a path can also start with a drive, such as `C:\` or `C:/`, and `\` can take the place of `/`. The same
texts are paths on every system, so a DAG loads on Linux and runs on a Windows worker.

Any other text is an error. A typing mistake such as `internt` then does not become a file that never exists.

### As an object

An object can name several conditions, and a longest wait:

```yaml
wait_for:
  internet: true
  file: /Volumes/nas/reports
  timeout_sec: 3600
```

| Key | Type | Meaning |
| --- | --- | --- |
| `internet` | boolean | `true` waits for the internet. `false` is the same as no key. |
| `url` | string | The address of a service. |
| `file` | string | The path of a file or folder. It can also be a relative path without `./`, such as `data/ready`. |
| `timeout_sec` | integer | The longest time of each wait, in seconds, from 1. Without it, a step waits without limit, and a handler for an hour at most. |

An object names at least one condition. When it names several, all of them must be met.

### References

A text, `url` and `file` can hold references, such as `${params.API}/health`
([Spec 003](003-value-resolution.md#step-fields)). They resolve before each wait. For a text, the result then decides
which condition it is.

### A default for all steps

`wait_for` under `defaults` applies to every step of the DAG that has no `wait_for` of its own. It takes the same
values.

- **Replacing it.** The `wait_for` of a step replaces the whole default. The two are not combined, so a step does not
  take over the `timeout_sec` of the default either.
- **Turning it off.** A step with `wait_for: none` does not wait.
- **Handlers and bodies.** The default applies to handlers, and to the steps in the body of a `foreach` step.
- **Base config.** `defaults.wait_for` of the DAG replaces the one of the
  [base config](102-namespaces.md#base-config), also with `none`.
- **Steps that cannot wait.** A step that [cannot have `wait_for`](#which-steps-can-wait) ignores the default.

### Errors

A value without a reference is checked when the DAG loads. When it is invalid, the DAG does not load, and
`dagu validate` fails. A value with a reference is checked before the wait. When the result is invalid, the step
fails. No error repeats the value, since a URL can hold a token.

| Value | Error |
| --- | --- |
| A text that is none of the [forms above](#as-a-text) | `wait_for`: `must be internet, none, a URL, or a path that starts with /, ~/, ./, or ../` |
| A URL with another scheme, such as `ftp://` | `wait_for.url`: `must start with http://, https://, or tcp://` |
| A URL without a host | `wait_for.url`: `has no host` |
| A port outside 1 to 65535 | `wait_for.url`: `has a port outside 1 to 65535` |
| `tcp://` without a port | `wait_for.url`: `needs a port after tcp://, such as tcp://db.example.com:5432` |
| `tcp://` with a user, a path, a query or a fragment | `wait_for.url`: `has more than a host and a port after tcp://` |
| An object without a condition | `wait_for`: `names nothing to wait for; set internet, url, or file` |
| `internet` that is not `true` or `false` | `wait_for.internet`: `must be true or false` |
| An empty `url` or `file` | `wait_for.url` or `wait_for.file`: `is empty` |
| `timeout_sec` that is not a whole number from 1 | `wait_for.timeout_sec`: `must be a whole number greater than 0` |
| Another key in the object | `is not a key of wait_for, which has internet, url, file, and timeout_sec` |
| A list, a number or a boolean | `wait_for`: `must be a text, or an object with internet, url, file, and timeout_sec` |

An error in the default names `defaults.wait_for` in place of `wait_for`.

## Which steps can wait

- **Any step,** whatever runs in it.
- **A handler of `handler_on`.** Without `timeout_sec`, it waits for an hour at most, because a stop of the run does not
  end a handler, nor its wait. The same is true for a step in the `foreach` of a handler. A `timeout_sec` can make this
  time shorter or longer.
- **Not `action: human.task`.** It waits for a person, so a `wait_for` of its own is an error, and the DAG does not
  load: `action human.task does not support wait_for`.
- **A command step with `nodes`** waits in the child run of each node, on the host that runs it. The parent run does
  not wait ([Spec 089](089-node-targeting.md#other-keys-of-the-step)).
- **Not a `dag.run` step with `nodes`.** It runs another DAG on each node, so a `wait_for` of its own is an error, and
  the DAG does not load: `wait_for`:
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

**Several conditions.** Dagu checks them one after the other: the internet, then the service, then the file. The first
one that is not met ends the round, and the next round starts from the beginning. The attempt starts after a round in
which all conditions are met.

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
`https://` and have a host. Otherwise each command of Dagu fails at its start, and names the key.

Dagu asks these addresses only for a step that waits for the internet.

### A service

The URL decides the check:

| URL | The service answers when |
| --- | --- |
| `https://host[:port][/path]` | It returns any HTTP response. |
| `http://host[:port][/path]` | It returns any HTTP response. |
| `tcp://host:port` | It accepts a TCP connection. Use this for SSH, databases, mail servers, and so on. |

**HTTP checks:**

- **Request.** Dagu sends a `HEAD` request to the URL. Any response counts, whatever its status, also `404` or `503`.
  So the request carries no credentials of the URL, such as `https://user:password@host`.
- **Redirects.** Dagu does not follow a redirect. The redirect is a response, and so it counts, also when its
  `Location` is not a valid URL.
- **Failures.** A check fails when no response comes: the name does not resolve, the connection is refused or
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

- **Path.** A relative path starts at the [working directory](013-step-run.md#working-directory) of the step. A `~` at
  the start is the home folder of the user that runs Dagu. Dagu does not expand a pattern such as `*.csv`.
- **Network drives.** Name a file or a folder on the drive, not the folder at which the drive is mounted. On many
  systems, that folder also exists while the drive is missing.
- **Drives that hang.** When the system does not answer within 10 seconds, as for a network drive that is gone, the
  check fails. Dagu does not look at the path again until the system has answered. That answer then counts.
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
| The wait reaches the `timeout_sec` of `wait_for`, or the hour of a handler. | The step is `failed`. |
| Dagu is not allowed to look at the path of a file. | The step is `failed`. |
| The run is stopped, for example with `dagu stop`, or ends early in another way, such as on an error in a precondition of another step. | The step is `aborted`, at once. |
| The run reaches the `timeout_sec` of the DAG. | The step is `aborted`. |

- **Longest wait.** When a wait reaches its longest time, the error of the step names the condition that was not met,
  with the reason of the last check:

  | Condition | Error |
  | --- | --- |
  | The internet | `wait_for: the internet was not reachable within <time>: <reason>` |
  | A service | `wait_for: <host> did not answer within <time>: <reason>` |
  | A file | `wait_for: <path> did not exist within <time>: <reason>` |

  When the wait ends during its first check, the error has no reason. The `retry_policy` of the step does not run it
  again, whatever its keys, and its `repeat_policy` does not repeat it, also with `repeat: until`. The step then counts
  as any failed step, and `continue_on` applies ([Spec 013](013-step-run.md#failed-steps-and-run-status)). The wait is
  not the step's own `timeout_sec`, so `on_timeout` does not retry it either, also after an attempt that the step's own
  timeout ended.
- **Stop.** A stop ends the wait of a step at once, also for a step with `repeat_policy`, which a stop otherwise lets
  finish its execution in progress. A stop does not end the wait of a handler. Only its longest time does.
- **End of the process.** When the process of the run ends during a wait, the wait ends with it. A retry of the run
  waits again.

## What a person sees

**The web UI.** The panel of a waiting step names the condition that is not met:

| Condition | Text |
| --- | --- |
| The internet | **Running · Waiting for the internet** |
| A service | **Running · Waiting for api.github.com**, with the host of the service, and its port when the URL names one |
| A file | **Running · Waiting for /Volumes/nas/reports**, with the path |

In the graph, the card of the step has the border of a running step, and its second line reads **Waiting for** and the
condition, in place of what the card shows there, such as the command, whatever kind of card it is. The tooltip of that
line keeps what it replaced, and has the whole path when the card shortens it. A compact card names the condition in its
tooltip.

**The API.** In the run details, the entry of the step in `nodes` has the field `waitingFor` while the step waits:

| Field | Meaning |
| --- | --- |
| `waitingFor.kind` | `internet`, `url` or `file` |
| `waitingFor.target` | For `url`, the host of the service, with the port when the URL names one. For `file`, the path, with references and `~` replaced. Absent for `internet`. |
| `waitingFor.since` | When the wait began, as an RFC 3339 time |

With several conditions, `kind` and `target` name the one that is not met, and change with it. `since` stays the same.
`waitingFor` is absent once the wait ends, and for a step that is not `running`. A secret in the target is masked, as in
the rest of the run details.

**The log of the step.** The step writes a line to its standard error when a wait begins, when the condition that is not
met or the reason changes, and when the wait is over:

```text
wait_for: waiting for the internet: dial tcp: lookup cp.cloudflare.com: no such host
wait_for: waiting for /Volumes/nas/reports: does not exist
wait_for: /Volumes/nas/reports exists after 2m15s
```

The last line names the condition that was met last, with the time since the wait began. For a service, it reads
`api.github.com answered after 2m15s`, and for the internet, `the internet is reachable after 2m15s`.

- **The internet.** The reason is the one of the first address in the list.
- **URLs.** A line names only the host and the port of a service, never the rest of its URL. When a check goes through a
  proxy, the line names the host and the port of the proxy too, without its credentials.
- **Secrets** are masked, as in the rest of the log.

**`foreach`.** The details of an item of a `foreach` step do not show the wait of a step in its body. The log of that
step does.

## Dry runs and workflow tests

A dry run with `dagu dry` does not wait. Neither does a workflow test ([Spec 101](101-workflow-tests.md)), also for a
real step.

## What a wait costs

- **Checks.** One round every 5 seconds for each waiting step, from the host that runs it. A round is at most one small
  request for each address of the internet check, one request or connection to the service, and one look at the file. It
  ends with the wait.
- **Status.** The run status is written when a wait begins, when it ends, and when another condition is the one that is
  not met. While the wait lasts, the status holds the condition and a time, under 100 bytes besides the host or path.
- **Conditions that are met at once.** One round for each attempt, and no write. A default applies to every step, so a
  DAG with `defaults.wait_for: internet` sends one request for each attempt of each step that does not turn it off.

## Examples

These cases can become black-box tests:

| Case | Result |
| --- | --- |
| `wait_for` names a server that answers `503`. | The step runs. |
| `wait_for: {url: tcp://127.0.0.1:<closed port>, timeout_sec: 1}`, with a `retry_policy` | The step fails after a second, with `did not answer within 1s`. Its command never runs, and it is not retried. |
| `wait_for: internet`, with a server of the test in `DAGU_INTERNET_CHECK_URLS` whose certificate the host does not trust, and a `timeout_sec` | The step fails with `the internet was not reachable within`. |
| `wait_for: ./ready`, and another step that creates `ready` in the same folder after a second | The step runs after the file exists. |
| `wait_for: {file: missing, timeout_sec: 1}` | The step fails with `did not exist within 1s`. |
| `wait_for` with a `file` that exists and a `url` with a closed port, and `timeout_sec: 1` | The step fails, and its error names the service. |
| `defaults.wait_for` names a closed port. One step has `wait_for: none`. | That step runs. The others wait. |
| `wait_for: internt` | The DAG does not load: `must be internet, none, a URL, or a path`. |
| `wait_for: tcp://db.example.com` | The DAG does not load: `needs a port after tcp://`. |
| `wait_for: {timeout_sec: 60}` | The DAG does not load: `names nothing to wait for`. |
| `action: human.task` with `wait_for` | The DAG does not load: `does not support wait_for`. |
| `action: human.task` without `wait_for`, in a DAG with `defaults.wait_for` | The DAG loads, and the task does not wait. |
| `dagu dry` of a step that waits for a closed port | The dry run succeeds at once. |
