# Spec 039: Wait Actions

A wait action is a workflow step that does nothing but wait. When the wait is over, the step succeeds and
the workflow goes on. Wait actions replace `sleep` commands, and scripts that check something in a loop.

| Action | Waits |
| --- | --- |
| `wait.duration` | [For a fixed time](#waiting-for-a-fixed-time), such as 30 seconds |
| `wait.until` | [Until a time](#waiting-until-a-time), such as 09:30 |
| `wait.file` | [For a file or folder](#waiting-for-a-file) to exist, or to be gone |
| `wait.http` | [For a web address](#waiting-for-a-web-address) to answer with a certain status code |

## Scope

This spec defines:

- the keys of the four actions, and which values are errors
- when each wait ends, and how often Dagu checks
- how long a step waits at most, and what happens then
- what a waiting step costs

Other features also wait for something or check something. They have their own specs:

| You want to | Use | Spec |
| --- | --- | --- |
| Check a condition once, and skip the step when it is not met | `preconditions` | [Spec 023](023-preconditions.md) |
| Repeat a step until a condition of your own is met | `repeat_policy` | [Spec 075](075-repeat-policy.md) |
| Wait for a person | `action: human.task` | [Spec 031](031-human-task.md) |
| Give a run copies of files that exist when it starts | `dependencies` | [Spec 035](035-file-dependencies.md) |
| Start a run for each file that arrives in a folder | `watch` of the DAG | [Spec 082](082-watch.md) |
| Start a run at certain times | `schedule` of the DAG | [Spec 063](063-schedule.md) |
| Read what a web address returns | `action: http.request` | [Spec 045](045-http-request.md) |
| Start each attempt of a step only once the internet, a service or a file is there | `wait_for` of the step | [Spec 119](119-wait-for.md) |

In a workflow test, a wait step needs a mock ([Spec 101](101-workflow-tests.md#side-effect-free-actions)).

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG.
- **Attempt**: one pass through a run. A retry of the run starts a new attempt.
- **Worker**: a Dagu process that runs steps on another host.
- **Check**: one look at a file, or one request to a web address.
- **Duration**: a text such as `500ms`, `30s`, `5m` or `1h30m`. Each number needs a unit. There is no unit
  for days, so a day is `24h`.

## Waiting for a fixed time

`wait.duration` waits for a time that starts when the step starts.

| Key | Type | Meaning |
| --- | --- | --- |
| `duration` | duration | Required. How long the step waits. |

Here, `test` starts 30 seconds after `deploy` has ended:

```yaml
steps:
  - id: deploy
    run: ./deploy.sh
  - id: settle
    depends: deploy
    action: wait.duration
    with:
      duration: 30s
  - id: test
    depends: settle
    run: ./smoke-test.sh
```

## Waiting until a time

`wait.until` waits until a time of day, or until a certain date and time.

| Key | Type | Meaning |
| --- | --- | --- |
| `until` | string | Required. A time of day, such as `09:30` or `09:30:15`, or a timestamp in RFC 3339 format, such as `2026-10-05T09:30:00+09:00`. |
| `timezone` | string | The time zone of a time of day, such as `America/New_York`. It has no effect on a timestamp. |
| `offset` | duration | Moves the time. It can be negative: `-30m` ends the wait 30 minutes earlier. |
| `if_past` | string | What the step does when it starts too late: `continue`, `fail` or `window`. The default is `continue`. See [Starting too late](#starting-too-late). |
| `window` | duration | How late the step can start. It belongs to `if_past: window`, which needs it. |

In this example, `trade` does not start before 09:30 in New York, however early `prepare` ends:

```yaml
steps:
  - id: prepare
    run: ./prepare.sh
  - id: market_open
    depends: prepare
    action: wait.until
    with:
      until: "09:30"
      timezone: America/New_York
  - id: trade
    depends: market_open
    run: ./trade.sh
```

The step writes the exact time that it waits for, with its date, to its standard error.

### Date and time zone

A time of day has no date. Dagu takes the date from the run:

| Run | Date |
| --- | --- |
| Has a [scheduled time](017-built-in-run-context.md#which-runs-have-a-scheduled-time) | The date of the scheduled time. It stays the same in a retry. |
| Has none, such as most runs that a person starts | The date on which the attempt started. A retry on a later day waits for the time on that day. |

**Time zone.** `timezone` applies to the time and to the date. Without it, Dagu uses the time zone in its
configuration (`tz`), or else the one of the host. It does not use the time zone of the schedule.

**The next day.** A time of day that is already over never moves to the next day. To wait for a time on the
next day, add 24 hours with `offset`:

```yaml
schedule: "0 22 * * *"
steps:
  - id: morning
    action: wait.until
    with:
      until: "06:00"
      offset: 24h
  - id: send
    depends: morning
    run: ./send-report.sh
```

The run of 22:00 sends the report at 06:00 the next morning. Without `offset`, the step would look at 06:00 of
the same day, which is over, and would not wait at all.

**Daylight saving time.** When clocks change, a time of day can be missing or can occur twice:

- On the night when New York changes to summer time, there is no `02:30`. Dagu then waits until `03:30` summer
  time.
- When a time occurs twice, Dagu waits until the first one.
- `offset` adds hours, not days. When the clocks change between the two days, `offset: 24h` gives a time that is
  an hour earlier or later. In the example above, the report then goes out at 05:00 or 07:00.

### Starting too late

The time can be over when the step starts, for example because an earlier step took long. `if_past` decides
what happens then. Dagu applies `offset` first.

| `if_past` | What the step does |
| --- | --- |
| `continue` | Succeeds at once |
| `fail` | Fails |
| `window` | Succeeds at once when it is late by `window` or less. Otherwise it fails. |

With `if_past: window` and `window: 1h`, the step `market_open` from the example above accepts a delay of up to
one hour:

| `market_open` starts | Result |
| --- | --- |
| Before 09:30 | It waits until 09:30 and succeeds. |
| From 09:30 to 10:30 | It succeeds at once. |
| After 10:30 | It fails. |

## Waiting for a file

`wait.file` waits until a path exists, or until it is gone.

| Key | Type | Meaning |
| --- | --- | --- |
| `path` | string | Required. The path of a file or folder. A relative path starts at the [working directory](013-step-run.md#working-directory) of the step. |
| `state` | string | `exists` waits until something is at the path. `missing` waits until nothing is there. The default is `exists`. |
| `poll_interval` | duration | The pause between two checks. The default is `1s`. |

This workflow waits up to one hour for an export of another program:

```yaml
steps:
  - id: wait_for_export
    action: wait.file
    timeout_sec: 3600
    with:
      path: /data/incoming/orders.done
      poll_interval: 5s
  - id: import
    depends: wait_for_export
    run: ./import.sh /data/incoming/orders.csv
```

- **Unfinished files.** The wait ends as soon as the path exists, even when a program still writes to the
  file. In the example, the other program creates `orders.done` after it has finished `orders.csv`.
- **Relative paths.** Without a `working_dir`, a relative path starts in the folder of this run, not in the
  folder of the DAG file.
- **One exact path.** Dagu does not expand `~`, or a pattern such as `*.csv`.
- **No access.** When Dagu is not allowed to look at the path, the step fails at once.

## Waiting for a web address

`wait.http` sends a request again and again, until the answer has the expected status code.

| Key | Type | Meaning |
| --- | --- | --- |
| `url` | string | Required. The full address, with `http://` or `https://`. |
| `status` | integer | The status code that ends the wait, from 100 to 599. The default is `200`. |
| `method` | string | The HTTP method. The default is `GET`. |
| `headers` | map | The headers of the request, such as one with an access token. |
| `body` | string | The body of the request. |
| `poll_interval` | duration | The pause between two requests. The default is `1s`. |
| `request_timeout` | duration | The longest time for one request. The default is `10s`. |
| `skip_tls_verify` | boolean | `true` accepts any certificate of the server, such as a self-signed one. The default is `false`. |

This workflow starts a service and tests it once it is ready:

```yaml
steps:
  - id: start
    run: ./start-service.sh
  - id: ready
    depends: start
    action: wait.http
    timeout_sec: 120
    with:
      url: http://localhost:8080/healthz
  - id: test
    depends: ready
    run: ./smoke-test.sh
```

Only the expected status code ends the wait. After any other result, Dagu tries again:

- another status code
- no connection, or no answer within `request_timeout`
- a certificate that Dagu cannot verify

So a mistake in the address looks like a service that is not ready. The
[log of the step](#log-of-failed-requests) shows the difference.

**Redirects.** Dagu does not follow a redirect. It compares the status code of the redirect itself, so a step
can also wait for `302`.

### Log of failed requests

The step writes a line to its standard error when a request does not end the wait. It writes the next line only
when the result changes:

```text
wait: http GET request failed: dial tcp 127.0.0.1:8080: connect: connection refused
wait: http GET got status 503, want 200
```

- **Secrets.** A line can name the host and the port. It never contains the rest of the URL or text from the
  answer, because these can hold a token.
- **Proxy.** When the request goes through a proxy, the line names the host and the port of the proxy, without
  its credentials. The status code can then come from the proxy or from the server behind it.

## How often Dagu checks

`wait.file` and `wait.http` check for the first time as soon as the step starts. After each check that does not
end the wait, Dagu pauses for `poll_interval`, and then checks again.

## How long a step waits at most

| Action | Longest wait |
| --- | --- |
| `wait.duration` | `duration` |
| `wait.until` | Until its time |
| `wait.file`, `wait.http` | No limit |

`timeout_sec` of the step sets a limit for any of them. These events end a wait early, and at once:

| Event | Status of the step |
| --- | --- |
| The step reaches its `timeout_sec`. | `failed` |
| The run is stopped, for example with `dagu stop`. | `aborted` |
| The run reaches the `timeout_sec` of the DAG. | `aborted` |

The steps that depend on it then do not run. After a failed step, `continue_on` can change this
([Spec 013](013-step-run.md#failed-steps-and-run-status)).

When a retry runs the step again, the wait starts from the beginning. `wait.duration` then waits for its whole
time again. A dry run with `dagu dry` does not wait.

## What a waiting step costs

A waiting step is a running step. The step and its run have the status `running`, not `waiting`.

- The process of the run stays alive. On a worker, the run keeps its place there.
- The run counts toward the limit of its queue, and the step toward the `max_active_steps` of the DAG.
- The wait counts toward the `timeout_sec` of the DAG.
- Steps that do not depend on the waiting step go on.
- `handler_on.wait` does not run, and no mail for waiting runs goes out. Both are for runs that wait for a
  person, as in [Spec 031](031-human-task.md#while-a-task-is-open).

**Where the wait happens.** Dagu itself waits, on the host that executes the run. This is also true in a DAG
with `container`, `sandbox` or `ssh`. So a file must be visible on this host, and `localhost` in a URL means
this host.

## References and invalid values

Every text in `with` can hold references, such as `${params.DELAY}` or `${env.BASE_URL}/health`
([Spec 003](003-value-resolution.md#step-fields)).

A value without a reference is validated before the run starts. When it is invalid, no run starts. A value with a
reference is validated when the step starts. When the result is invalid, the step fails.

| Key | Error |
| --- | --- |
| `duration`, `until`, `path`, `url` | The key is missing or empty in the action that needs it. |
| `duration`, `window`, `poll_interval`, `request_timeout` | The value is not a duration, or is not greater than zero. |
| `offset` | The value is not a duration. |
| `until` | The value is neither a time of day nor a timestamp. A timestamp needs a UTC offset or `Z`. |
| `timezone` | The value is not a name of the IANA time zone database, such as `Asia/Tokyo`. |
| `if_past`, `state` | The value is not one of the words above. |
| `window` | It is set without `if_past: window`, or is missing with it. |
| `offset`, `timezone`, `if_past`, `window` | The action is not `wait.until`. |
| `url` | The value has no host, or does not start with `http://` or `https://`. |
| `status` | The value is not a whole number from 100 to 599. |
| `method` | The value is empty. |

A key that no wait action has is an error too.

**References without a value** stay in the text as written. When this makes a value invalid, the error says
`value holds an unresolved reference`. In `path`, `headers`, `body` and the part of `url` after the host, any text
is valid. So `wait.file` then waits for a path that contains the text of the reference.
