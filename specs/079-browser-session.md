# Spec 079: Browser Sessions

A browser session is a browser that stays open between commands. In it, a person or an AI agent works a real
website one operation at a time and sees the page after each one. What worked can then be exported as a
`browser.run` step.

## Scope

This spec defines:

- the `dagu browser session` commands, their options and their results
- how a session runs an operation, with a model or without one
- the outline, which describes a page as text
- how a session becomes a step
- when a session ends, and what it holds until then
- how the write gate works in a session

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Browser steps: their operations, browser options, certificates, refused pages and replay cache | [Spec 072](072-browser.md) |
| Model providers and their API keys | [Spec 059](059-chat-completion.md#model) |

A session belongs to the host that runs the commands. There is no REST API and no MCP tool for sessions.

## Goal

A browser step is hard to write without seeing the site. In a session, the author tries each operation on the
real page and sees at once what it did. The exported step leaves out what failed, and its first run can repeat
the clicks and the typing without a model.

This session signs in to a portal:

```sh
dagu browser session open https://portal.example.com/login \
  --provider openai --model gpt-5-mini

# The result of open has the ID of the session, here ab2cd3ef4g.
echo '{"act": "Type %user% into the Username field",
       "variables": {"user": "alice"}}' | dagu browser session do ab2cd3ef4g
echo '{"act": "Type %password% into the Password field",
       "variables": {"password": {"env": "PORTAL_PASSWORD"}}}' | dagu browser session do ab2cd3ef4g
echo '{"act": "Click the Sign in button"}' | dagu browser session do ab2cd3ef4g

dagu browser session describe ab2cd3ef4g --find Orders
dagu browser session export ab2cd3ef4g --dag orders --step fetch --format yaml
dagu browser session close ab2cd3ef4g
```

`export` prints this step, after some comments for the author:

```yaml
- id: fetch
  action: browser.run
  with:
    url: https://portal.example.com/login
    variables:
      password: ${PORTAL_PASSWORD}
      user: ${user}
    do:
      - act: Type %user% into the Username field
      - act: Type %password% into the Password field
      - act: Click the Sign in button
```

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Operation**: one thing to do in the browser, such as opening a page. It has the form of an entry of
  `with.do` in a browser step.
- **Act**: an operation that describes one action in words, such as "Click the Sign in button". An AI model
  finds the element that the words mean.
- **Element**: a part of a page that a person can use, such as a button, a field or a link.
- **Recording**: what an act or an upload did on the page. A step can replay it without a model.
- **Replay cache**: the place where a host keeps the recordings of a step.
- **History**: the operations that a session has run, in order. Each has an index, which starts at 0.
- **Profile**: the cookies and the stored data of a browser, kept on the host under a name, for each
  [namespace](102-namespaces.md).

## Commands

All commands start with `dagu browser session`:

| Command | Purpose |
| --- | --- |
| [`open [URL]`](#opening-a-session) | Starts a browser, opens the URL and waits for commands. |
| [`do <ID>`](#running-an-operation) | Runs one operation, which it reads from the standard input. |
| [`describe <ID>`](#describe) | Reports what the page shows. |
| [`export <ID>`](#exporting-a-step) | Builds a `browser.run` step from the history. |
| [`close <ID>`](#lifetime) | Closes the browser and deletes the session. With `--keep`, the history stays. |
| [`list`](#list) | Lists the sessions of the host. |
| [`gate <ID>`](#a-person-in-a-gated-session) | Tells the write gate that a person works in the browser. |

- `open` returns the ID of the new session. All other commands except `list` take this ID.
- Every command prints one JSON object, except `describe --format text` and `export --format yaml`, which print
  text.
- A command that fails exits with 1. Its object then has the field `error`, with a [`code`](#errors) and a
  `message`. Only a wrong or missing option gives a plain message without JSON.

### `list`

The result has `sessions`, from the oldest to the newest. Each has its `id`, its page, its settings and a
`state`:

| `state` | Meaning |
| --- | --- |
| `idle` | The session waits for a command. |
| `busy` | A command runs in it. |
| `ended` | Its browser is closed. Its history can still be exported. |

The result also has `capabilities`, the names of features that a program can check for before it uses them.
`trusted_cas` stands for the setting `browser.trusted_cas`, and `write_gate` for the [write gate](#write-gate).

## Opening a session

`open` takes these options:

| Option | Meaning |
| --- | --- |
| `--profile` | The profile that the browser uses. Browser steps of the namespace can use the same one. See [Profiles](#profiles). |
| `--headed` | Shows the browser window, so that a person can also work in it. |
| `--viewport` | The size of the page, such as `1280x800` |
| `--executable` | The path of the Chrome or Chromium to start. Without it, Dagu looks for Chrome as for a browser step. |
| `--proxy` | The proxy server of the browser |
| `--allowed-domain` | Keeps the browser on this host, or on the subdomains of `*.example.com`. It can repeat. The rules are those of [Spec 072](072-browser.md#allowed-domains). |
| `--idle-timeout` | How long the session waits for the next command. The default is `30m`, and the most is `24h`. |
| `--provider`, `--model`, `--base-url`, `--api-key-name`, `--llm` | The model. See [Model](#model). |
| `--outline-chars` | The most characters of the outline. The default is 4000, and 0 leaves the outline out. |
| `--write-gate`, `--write-policy` | See [Write gate](#write-gate). |

The result has these fields:

| Field | Meaning |
| --- | --- |
| `id` | The ID of the session |
| `url`, `title`, `outline` | The page, with its [outline](#page-outline) |
| `cdp_url` | The address of the developer tools of the browser. An application can use it to show the page and to let a person work in it. |
| `headless`, `profile`, `model` | The settings that the session uses |
| `tls_verified` | See [Certificates](#certificates). |
| `refused` | Only when the site [refused the page](#refused-pages) |
| `idle_deadline` | When the session ends if no command comes |
| `warnings` | A list of texts, which can be empty |

When the URL cannot be opened, the command fails and leaves no session.

### Certificates

A session uses the certificate settings of the host configuration, as a browser step does
([Spec 072](072-browser.md#client-certificates)): `browser.client_certificates`,
`browser.guard_client_certificates` and `browser.trusted_cas`.

- The session keeps the settings and the certificates that it started with. A change applies to sessions that
  open later.
- Until the session ends, other processes on the host can use its client certificates, also between commands.
- When a site rejects a certificate during a command, `warnings` or `error` says so.

`tls_verified` is `true` when Dagu itself verified the certificate of the site that `open` ended on. `false`
means that Dagu has no such proof. It does not mean that the certificate is bad. The field says nothing about
the sign-in, or about whether the site needed an authority of `browser.trusted_cas`.

## Running an operation

`do` reads one operation, as JSON or YAML:

```json
{"act": "Click the Apply button", "when": {"text": "Filter"}, "timeout": "30s"}
```

The operation is `goto`, `act`, `upload`, `extract`, `expect`, `wait` or `screenshot`. It can have `when` and
`timeout`. [Spec 072](072-browser.md) defines them all, and they work as in a step, with these differences:

- `ask` is not valid.
- An act, and an upload into an element that `into` describes in words, never replay a recording. They always
  ask the model, and they record what they did.
- A relative path in `upload` starts from the working directory of the command.

`do` also takes `--outline-chars`, with the same meaning and default as for `open`.

### Elements by ID

The outline shows an ID before each element that `do` can use, such as `[0-131] button "Sign in"`. An operation
that names the ID needs no model:

| Action | Operation |
| --- | --- |
| Click | `{"click": "0-131"}` |
| Type text into a field | `{"type": {"into": "0-229", "text": "%user%"}}` |
| Pick an option | `{"select": {"in": "0-106", "option": "Shipped"}}` |
| Upload files | `{"upload": {"into": "0-57", "files": "invoice.pdf"}}` |

`when` and `timeout` work here too. The element must meet these conditions:

- It is still on the page.
- It has a name, such as the label of a field. Otherwise, a step could not find it again.
- It fits the operation. `type` needs a field, and `select` needs a list of options.

The history keeps the operation in words, as a step has it. The result shows these words: `act` has, for
example, `Click the "Sign in" button`, and `into` has the target of an upload, such as
`the "Receipt" file input`.

The recording has the exact action. So an exported step first repeats this action. When the page has changed,
a model finds the element by the words.

### Variables

The words of an act can hold `%name%` in place of a value, and so can `text` of `type`. The value comes with the
operation, in `variables`. No command-line option takes one.

```json
{"act": "Type %password% into the Password field",
 "variables": {"password": {"env": "PORTAL_PASSWORD"}}}
```

A value has one of two forms:

| | A text, such as `"alice"` | `{"env": "PORTAL_PASSWORD"}` |
| --- | --- | --- |
| Where the value comes from | The operation | The environment of the command |
| How long the variable lasts | Only for this command | For this command, and for each later `do` and `describe`. They fail when the environment does not have the value. |
| In results | Visible | Masked, when it has at least four characters |

- **Storage.** The session never stores the value of a variable. But it does store the text of the operation
  itself, such as `text` of `type`. So give a password as a variable.
- **Secrets in words.** Words that hold the value of an `env` variable are refused, since the model would see
  the value. Write `%name%` instead.

### Model

These operations need a model:

- an act in words
- an upload into an element that `into` describes in words
- an `extract`
- an `expect` or a `when` that is a statement, not a fixed check of the text, the URL or an element

`open` takes the model in one of two ways:

- `--provider` and `--model`, with `--base-url` and `--api-key-name` when needed
- `--llm`, with the same content as the key `llm` of a step, such as `'{provider: openai, model: gpt-5-mini}'`

In a session without a model, these operations fail with `model_required`. All others work.

The API key comes from an environment variable ([Spec 059](059-chat-completion.md#api-key)). Each command reads
it again, so the variable must be set for each `do` that asks the model. The model settings can use only this
variable and those that the base URL names, such as `${LLM_BASE_URL}`.

### Result of an operation

| Field | Meaning |
| --- | --- |
| `index`, `kind` | The index of the operation in the history, and its kind, such as `act` |
| `status` | `done`, `failed`, or `skipped` when its `when` does not hold |
| `error` | Only for a failed operation: its `code` and `message` |
| `detail` | More about the outcome, such as why the operation was skipped |
| `actions` | What an act or an upload did on the page |
| `recorded` | `true` when an exported step can replay these actions |
| `act`, `into` | Only for an operation on an [element by its ID](#elements-by-id): its words |
| `outputs` | The values that an `extract` read |
| `screenshot`, `downloads` | The paths of the files that the operation saved |
| `dialogs` | The JavaScript dialogs that the browser accepted |
| `blocked` | How many requests `--allowed-domain` blocked, for each host |
| `tokens` | The tokens that the model used |
| `url`, `title`, `outline` | The page after the operation |
| `refused`, `idle_deadline`, `warnings` | As for [`open`](#opening-a-session) |

- **Failure.** A failed operation makes the command exit with 1. It stays in the history, and the session stays
  open.
- **Files.** Dagu deletes the screenshots and the downloads when the session ends. Copy the ones to keep.
- **No recording.** For an act, `recorded` is `false` when its actions hold the value of a variable instead of
  the name. The exported step then asks the model for this act in every run.
- **Warnings.** `do` warns when the page has changed since the last command, for example because a person opened
  another one. An `extract` warns about a field whose name suggests a link, such as `order_url`, but which does
  not ask for an address. A DAG with such a field gives the same warning when it loads.

### Refused pages

Some sites answer with an error or a check for bots in place of the page.
[Spec 072](072-browser.md#refused-pages) defines when a page counts as refused. `open`, `do` and `describe`
then return `refused`:

| Field | Meaning |
| --- | --- |
| `host` | The host that refused the page |
| `status` | The HTTP status of the answer |
| `bot_check` | Only for a check for bots: its name, such as `cloudflare` |
| `message` | A sentence that says what happened |

`open` still opens the session. The error message of an operation that fails on such a page ends with the
sentence of `message`.

## Page outline

The outline describes a page as text. No model is needed for it. `open`, `do` and `describe` return it:

```text
heading: Orders
[0-14] select "Status" = All; options: All, Open, Shipped
[0-20] button "Apply"
table: 12 rows; columns: Order | Status
  row: A-100 | Open
    [0-31] link "A-100" -> /orders/A-100
  row: A-101 | Shipped
    [0-37] link "A-101" -> /orders/A-101
  row: A-102 | Shipped
    [0-43] link "A-102" -> /orders/A-102
  … 9 more rows like these
navigation
  [0-5] link "Invoices" -> /invoices
  [0-6] link "Help" -> https://help.example.com/
```

### What the outline shows

| Part of the page | What the outline has |
| --- | --- |
| Heading | Its text, and the links and buttons in it |
| Field, file input | Its label |
| Select | Its label, the current choice and the options |
| Checkbox | Its label, and whether it is checked |
| Button | Its label |
| Link | Its text and its address. For a link on the same site, the address is only the path. |
| Message, such as an error | Its text |
| Table | The number of rows, the columns, and the rows with their links and buttons |
| List | Its entries, with their links and buttons |
| Other text | The text |

- An element that `do` can use has its ID in brackets.
- A heading or a list entry that is only a link appears as this link.
- The text that someone typed into a field never appears.

### What comes first, and what is left out

- The content of the page comes first. The header, the menus, the sidebars and the footer of the site follow. So
  an outline that is too long loses the menus before the content.
- When more than five similar rows follow each other, the outline shows three and counts the rest.
- An outline over its limit is cut, and the result has `outline_truncated: true`. The options `--outline-chars`
  and `--max-chars` set the limit.

### `describe`

`describe` returns the outline of the current page. These options change what it returns:

| Option | Effect |
| --- | --- |
| `--find` | Shows only the entries that contain this text, and the entries around them. Upper and lower case make no difference. It also finds rows that the outline only counts. `matches` is the number of entries found. |
| `--max-chars` | The most characters of the outline. The default is 8000. |
| `--tree` | Returns the page as the model sees it, in `tree`, in place of the outline. |
| `--screenshot` | Also saves a screenshot under this name. The result has its path in `screenshot`. |
| `--format text` | Prints text in place of JSON. |

## Exporting a step

`export` builds a step for one DAG. It does not change the file of the DAG: the author copies the step into it.

| Option | Meaning |
| --- | --- |
| `--dag` | Required. The name or the file of the DAG that gets the step. |
| `--step` | Required. The ID of the step. |
| `--skip` | Leaves out the operation with this index. It can repeat. |
| `--dry-run` | Does not store the recordings. |
| `--close` | Closes the session after the export. |
| `--format yaml` | Prints only the step, as YAML, with notes and warnings as comments. |

The JSON result has the step in `step`. `recordings` is the number of operations that the first run can replay.

### What the step contains

The step has the operations of the history that worked, in the order in which they ran. It also has those that
were skipped because their `when` did not hold, since it can hold in a later run. Failed operations and
screenshots are left out.

The other parts of the session become:

| In the session | In the step |
| --- | --- |
| The URL of `open` | `with.url` |
| The browser options of `open`, except `--headed` | `with.browser` |
| A variable from the environment | A reference such as `${PORTAL_PASSWORD}`, to a secret of the DAG |
| A variable given as text | A reference such as `${user}`, to a parameter with the name of the variable |
| The model | Nothing. The JSON result has it in `llm`, for the `llm` block of the DAG. |

The author declares the secrets and the parameters. The result names them in `variables`. The DAG of the first
example needs:

```yaml
params:
  - user: alice
secrets:
  - name: PORTAL_PASSWORD
    provider: env
    key: PORTAL_PASSWORD
llm:
  provider: openai
  model: gpt-5-mini
```

### The first run

`export` stores the recordings of the acts and uploads in the [replay cache](072-browser.md#replay-cache) of
the DAG and step, on this host, in the namespace that `--namespace` names. For a library DAG, give `--dag` the
path of its file. On the host of a worker, `--namespace` also takes a namespace that only the runs there know
(see [Workers](102-namespaces.md#workers)). The first run there replays them without a model when it meets the
same pages. Where a page differs, the step asks the model, as in any later run.

- A recording belongs to one place in `with.do`. An act that the author moves to another place has no recording
  there.
- An act can name a variable that its actions did not use, for example because the field already had the value.
  Its recording works only while the variable has the same value as in the session.

### Checks and warnings

`export` runs the checks that a browser step gets when its DAG loads. It fails with `export_invalid` when the
step does not pass, or when the session has no operation to export.

It warns about these cases:

- An act or an upload has no recording, so the step asks the model for it.
- The browser came to a page in another way than through the exported operations, for example because a person
  opened it.
- The step has an upload. Its files are those of the session, until the author names the files that each run
  uploads.
- An operation other than an act or an upload with `into` sent a write. Nobody can approve this write, so the
  mode `record` blocks it in the step.
- An instruction contains `$`, or an old recording does not note a variable. The first run may then ask the
  model.

## Lifetime

A session waits for the next command until its idle time is over. Each `do`, `describe` and `gate`
starts this time again. Dagu closes an idle session also when no Dagu server runs.

| What ends the session | What happens to its history |
| --- | --- |
| The idle time is over. | Dagu keeps it for 24 hours. |
| The browser is gone, for example because someone closed its window. | Dagu keeps it for 24 hours. |
| `close --keep` | Dagu keeps it for 24 hours. |
| `close` | Dagu deletes it at once. |

While the history of an ended session exists, `export` and `list` still work. `do` and `describe` fail with
`session_ended`.

A session runs one command at a time. A second command does not wait: it fails with `session_busy`.
`close --force` closes the session even while another command runs in it.

A session can run 1,000 operations. After that, `do` fails with `invalid_input`. Export the session or close it.

### Profiles

`--profile` names a profile of the namespace that `--namespace` names, as for a command that takes a DAG (see
[CLI](102-namespaces.md#cli)). On the host of a worker, `--namespace` also takes a namespace that only the runs
there know (see [Workers](102-namespaces.md#workers)). So to sign in for the DAGs of a namespace, its library DAGs
included:

```sh
dagu browser session open https://portal.example.com/login --headed --profile portal --namespace weather
```

A session holds its profile until it ends. During this time:

- A browser step of the namespace with the same profile fails at once. The error names the session and says how
  to close it.
- `open` with the same profile in the namespace fails with `profile_in_use`. It also fails in this way while a
  browser step uses the profile.

### Windows

Sessions work on Linux, macOS and Windows. Some programs on Windows end every process that they started when
they close themselves. When `open` runs in such a program, the browser of the session closes with the program.
`open` warns about this.

## Write gate

With the write gate, an author can try a form without saving anything on the site. The gate decides which writes
the browser sends. A write is a request that can change data: any request except `GET`, `HEAD` and `OPTIONS`.
The option `--write-gate` of `open` sets the mode:

| Mode | Which writes the browser sends |
| --- | --- |
| `off` | All of them |
| `record` | Only the ones that `do` allows. Any other write fails the operation with `write_blocked`. |
| `ask` | As for `record` |
| `rehearse` | None. A blocked write gives a warning and does not fail the operation. |

The modes are in order, from the least strict to the strictest. The host configuration can set a mode in
`browser.write_gate`. The session uses the stricter one of the two.

**Reported writes.** `open` and `do` return in `writes` what the gate decided since the last command. Each entry
has the `method` and the `url` of the request, its `outcome`, `sent` or `blocked`, and its `signature`. The
signature names the kind of write without its values, such as
`POST https://books.example.com/api/deals? {amount}`.

**Allowing a write.** `do --allow-write <signature>` lets this one operation send the writes with this
signature, in the modes `record` and `ask`. The option can repeat.

**Signing in.** `--write-policy` names a YAML file with the sign-in addresses. In every mode, the browser sends
the writes to them:

```yaml
sign_in:
  - host: login.example.com
    path: /session
```

**Export.** The exported step does not have the mode. `export` keeps the writes of the acts and uploads for a
person to approve, so that the step can later send them in the mode `record`.

### A person in a gated session

When a person works in the browser of a session, the gate would block their writes too. `gate` changes that:

- `gate --person <page> <ID>` lets the browser send the writes of this page, and still reports them. Writes of a
  frame inside the page stay blocked. The page is its ID in the list that the browser serves under `/json/list`
  at `cdp_url`.
- `gate --guard <ID>` goes back to the mode of the session.

## Errors

| Code | Meaning |
| --- | --- |
| `invalid_input` | An option, the operation or a variable is wrong. Nothing happened on the page. |
| `session_not_found` | The host has no session with this ID. |
| `session_busy` | Another command runs in the session. |
| `session_ended` | The browser of the session is closed. |
| `model_required` | The operation needs a model, and the session has none. |
| `profile_in_use` | A step or another session holds the profile. |
| `launch_failed` | The browser could not start. |
| `operation_failed` | The operation failed. The session stays open, except after `open`. |
| `write_blocked` | The write gate blocked a write of the operation. The session stays open. |
| `write_gate_lost` | The write gate stopped working, so Dagu closed the browser. |
| `export_invalid` | The exported step would not be valid in its DAG. |
| `failed` | Any other failure |
