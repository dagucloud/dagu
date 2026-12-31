# Spec 119: Waiting for a Service

A step with `wait_for` waits until a service answers, before each of its attempts. A workflow on a laptop then gets
through sleep and lost Wi-Fi without using up the retries of its steps.

## Scope

This spec defines:

- the step field `wait_for`, and which values are errors
- when a step waits, and when a service counts as answering
- how long a step waits at most, and what ends a wait
- what a person sees during a wait, and what a wait costs

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| References such as `${params.API}` | [Spec 003](003-value-resolution.md) |
| `timeout_sec` and `retry_policy` of a step, and the status of a run | [Spec 013](013-step-run.md) |
| Preconditions | [Spec 023](023-preconditions.md) |
| Steps that only wait, such as `wait.http` | [Spec 039](039-wait.md) |
| `repeat_policy` | [Spec 075](075-repeat-policy.md) |
| The key `nodes` | [Spec 089](089-node-targeting.md) |
| Workflow tests | [Spec 101](101-workflow-tests.md) |

## Example

```yaml
steps:
  - id: publish
    run: ./publish.sh
    wait_for: https://api.github.com
    timeout_sec: 300
    retry_policy: {limit: 3, interval_sec: 60}
handler_on:
  failure:
    run: ./notify.sh
    wait_for: {url: https://hooks.slack.com, timeout_sec: 3600}
```

The run starts while the laptop is offline. `publish` waits, and its first attempt starts once `api.github.com`
answers. When the connection drops during the attempt and the script fails, the retry waits for the service again
before it starts. The waits use up neither the `limit` of the retries nor the `timeout_sec` of the step.

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG.
- **Attempt**: one execution of a step: the first, a retry of its `retry_policy`, or a repetition of its
  `repeat_policy`.
- **Service**: what `wait_for` names: a web address, or a host and a port.
- **Wait**: the time before one attempt in which the step checks its service.
- **Check**: one request to the service, or one connection to it.

## The field `wait_for`

`wait_for` is a URL, or an object:

```yaml
wait_for: tcp://db.example.com:5432
```

```yaml
wait_for:
  url: https://api.github.com
  timeout_sec: 300
```

| Key | Type | Meaning |
| --- | --- | --- |
| `url` | string | Required. The address of the service. |
| `timeout_sec` | integer | The longest time of each wait, in seconds, from 1. Without it, a step waits without limit. |

The URL decides the check:

| URL | The service answers when |
| --- | --- |
| `https://host[:port][/path]` | It returns any HTTP response. |
| `http://host[:port][/path]` | It returns any HTTP response. |
| `tcp://host:port` | It accepts a TCP connection. Use this for SSH, databases, mail servers, and so on. |

`url` can hold references, such as `${params.API}/health` ([Spec 003](003-value-resolution.md#step-fields)). They
resolve before each wait.

### Errors

A value without a reference is checked when the DAG loads. When it is invalid, the DAG does not load, and
`dagu validate` fails. A value with a reference is checked before the wait. When the result is invalid, the step
fails. No error repeats the URL, since a URL can hold a token.

| Value | Error |
| --- | --- |
| A URL with another scheme, such as `ftp://` | `wait_for.url`: `must start with http://, https://, or tcp://` |
| A URL without a host | `wait_for.url`: `has no host` |
| A port outside 1 to 65535 | `wait_for.url`: `has a port outside 1 to 65535` |
| `tcp://` without a port | `wait_for.url`: `needs a port after tcp://, such as tcp://db.example.com:5432` |
| `tcp://` with a user, a path, a query or a fragment | `wait_for.url`: `has more than a host and a port after tcp://` |
| An object without `url`, or an empty `url` | `wait_for.url`: `is required` |
| `timeout_sec` that is not a whole number from 1 | `wait_for.timeout_sec`: `must be a whole number greater than 0` |
| Another key in the object | `is not a key of wait_for, which has url and timeout_sec` |
| A list, a number or a boolean | `wait_for`: `must be a URL, or an object with url and timeout_sec` |

## Which steps can wait

- **Any step,** whatever runs in it.
- **A handler of `handler_on`.** It needs `timeout_sec`, because a stop of the run does not end a handler, nor its
  wait. So does a step in the `foreach` of a handler. Without it, the DAG does not load: `wait_for.timeout_sec`:
  `is required in a handler, since a stop does not end a handler`.
- **Not `action: human.task`.** It waits for a person, so the DAG does not load:
  `action human.task does not support wait_for`.
- **A command step with `nodes`** waits in the child run of each node, on the host that runs it. The parent run does
  not wait ([Spec 089](089-node-targeting.md#other-keys-of-the-step)).
- **Not a `dag.run` step with `nodes`.** It runs another DAG on each node, so the DAG does not load: `wait_for`:
  `a dag.run step with nodes runs another DAG on each node; put wait_for on the steps of the called DAG`.

**Where the wait happens.** Dagu itself checks, on the host that executes the run, as for
[`wait.http`](039-wait.md#what-a-waiting-step-costs). This is also true for a step in a container, in a sandbox, or
over SSH. So `localhost` means this host. On a worker, the worker checks.

## When a step waits

A step waits before every attempt: the first, each retry, and each repetition. The order is:

1. The step waits for its dependencies, and Dagu checks its preconditions ([Spec 023](023-preconditions.md)).
2. Before a retry or a repetition, the step waits for its interval.
3. The step waits for its service.
4. The attempt starts. Only now do the `timeout_sec` of the step start to count, and the step get its credentials.

When the first check of a wait succeeds, the attempt starts at once. The step writes no log line, and its status does
not change.

### HTTP checks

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

### TCP checks

Dagu opens a TCP connection to the host and the port, and closes it at once. It sends nothing, and uses no proxy. A
check fails when the connection is refused or does not open within 10 seconds.

### Between checks

After a check fails, the next one starts 5 seconds later. There is no setting for this.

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
| The service answers. | The attempt starts. |
| The wait reaches the `timeout_sec` of `wait_for`. | The step is `failed`. |
| The run is stopped, for example with `dagu stop`, or ends early in another way, such as on an error in a precondition of another step. | The step is `aborted`, at once. |
| The run reaches the `timeout_sec` of the DAG. | The step is `aborted`. |

- **Longest wait.** When a wait reaches its `timeout_sec`, the step has the error
  `wait_for: <host> did not answer within <time>: <reason>`, with the reason of the last check. When the wait ends
  during its first check, the error has no reason. Its `retry_policy` does not run it again, whatever its
  keys, and its `repeat_policy` does not repeat it, also with `repeat: until`. The step then counts as any failed
  step, and `continue_on` applies
  ([Spec 013](013-step-run.md#failed-steps-and-run-status)). The wait is not the step's own `timeout_sec`, so
  `on_timeout` does not retry it either, also after an attempt that the step's own timeout ended.
- **Stop.** A stop ends the wait of a step at once, also for a step with `repeat_policy`, which a stop otherwise lets
  finish its execution in progress. A stop does not end the wait of a handler. Only its `timeout_sec` does.
- **End of the process.** When the process of the run ends during a wait, the wait ends with it. A retry of the run
  waits again.

## What a person sees

**The web UI.** The panel of a waiting step reads **Running · Waiting for api.github.com**, with the host of the
service, and its port when the URL names one. In the graph, the card of the step has the border of a running step, and
its second line reads **Waiting for api.github.com** in place of what the card shows there, such as the command,
whatever kind of card it is. The tooltip of that line keeps what it replaced. A compact card names the service in its
tooltip.

**The API.** In the run details, the entry of the step in `nodes` has the field `waitingFor` while the step waits:

| Field | Meaning |
| --- | --- |
| `waitingFor.host` | The host of the service, with the port when the URL names one |
| `waitingFor.since` | When the wait began, as an RFC 3339 time |

`waitingFor` is absent once the wait ends, and for a step that is not `running`. A secret in the host is masked, as in
the rest of the run details.

**The log of the step.** The step writes a line to its standard error when a wait begins, when the reason of the
failed checks changes, and when the service answers:

```text
wait_for: waiting for api.github.com: dial tcp: lookup api.github.com: no such host
wait_for: waiting for api.github.com: dial tcp 140.82.112.5:443: connect: network is unreachable
wait_for: api.github.com answered after 2m15s
```

A line names only the host and the port of the service, never the rest of its URL. When a check goes through a proxy,
the line names the host and the port of the proxy too, without its credentials. Secrets are masked, as in the rest of
the log.

**`foreach`.** The details of an item of a `foreach` step do not show the wait of a step in its body. The log of that
step does.

## Dry runs and workflow tests

A dry run with `dagu dry` does not wait. Neither does a workflow test ([Spec 101](101-workflow-tests.md)), also for a
real step.

## What a wait costs

- **Network.** One small request or connection every 5 seconds for each waiting step, from the host that runs it. It
  ends with the wait.
- **Status.** Two writes of the run status for each wait, when it begins and when it ends. While it lasts, the status
  holds the host and a time, under 100 bytes besides the host.
- **A service that answers at once.** One check for each attempt, and no write.

## Examples

These cases can become black-box tests:

| Case | Result |
| --- | --- |
| `wait_for` names a server that answers `503`. | The step runs. |
| `wait_for: {url: tcp://127.0.0.1:<closed port>, timeout_sec: 1}`, with a `retry_policy` | The step fails after a second, with `did not answer within 1s`. Its command never runs, and it is not retried. |
| `wait_for: tcp://db.example.com` | The DAG does not load: `needs a port after tcp://`. |
| A handler with `wait_for` and no `timeout_sec` | The DAG does not load: `is required in a handler`. |
| `action: human.task` with `wait_for` | The DAG does not load: `does not support wait_for`. |
| `dagu dry` of a step that waits for a closed port | The dry run succeeds at once. |
