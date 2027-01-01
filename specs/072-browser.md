# Spec 072: Browser Actions

A browser step works a website in Chrome, as a person would: it opens pages, clicks, types, uploads files and
reads data. It is for sites that have no API. The author describes each action in plain words, and an AI model
finds the element that the words mean. Later runs can repeat the recorded actions without a model.

## Scope

This spec defines:

- the actions `browser.run` and `browser.extract`, their operations and their outputs
- when a step asks a model, what the model sees, and when a step replays recorded actions instead
- the options of the browser, and how steps share one
- how a step reacts to dialogs, blocked requests, and sites that refuse it
- client certificates and private certificate authorities
- the write gate, which holds back what a step would save on a site
- the files that a step saves
- how a step asks a person for input

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Working a site one operation at a time, and exporting the result as a step | [Spec 079](079-browser-session.md) |
| Steps that work desktop applications | [Spec 074](074-computer.md) |
| Model providers, their options and their API keys | [Spec 059](059-chat-completion.md#model) |
| `foreach`, which runs steps for each item of a list | [Spec 018](018-parallel-and-foreach.md#foreach) |
| Emails and their attachments | [Spec 073](073-mailbox-actions.md) |
| Runs that reuse unchanged steps. Steps that share a browser then run again together. | [Spec 013](013-step-run.md#reusing-unchanged-steps) |

## Goal

Many sites that a business depends on have only pages: a supplier portal, a bank, a booking tool. A script for
such a site names elements by their place in the page, and breaks when the page changes. A browser step names
them in words. When a recorded action no longer fits the page, the model finds the element again.

This step orders a cart with a coupon and reads the order number:

```yaml
secrets:
  - name: ANTHROPIC_API_KEY
    provider: env
    key: ANTHROPIC_API_KEY
  - name: SHOP_COUPON
    provider: env
    key: SHOP_COUPON

llm:
  provider: anthropic
  model: claude-sonnet-5

steps:
  - id: checkout
    action: browser.run
    with:
      url: https://shop.example.com/cart
      variables:
        coupon: ${SHOP_COUPON}
      do:
        - act: Type %coupon% into the coupon field
        - act: Click the Apply button
        - act: Click the Place order button
        - expect: { text: Order confirmed }
        - extract:
            instruction: The order number
            schema:
              type: object
              properties:
                order_number: { type: string }

  - id: record
    depends: checkout
    run: echo "${steps.checkout.outputs.order_number}"
```

The model sees `%coupon%`, never the coupon itself. `expect` checks the page without a model.

## Terms

- **DAG**: a workflow, written in a YAML file. Each execution of it is a run.
- **Operation**: one entry of `with.do`, such as opening a page or a click.
- **Act**: an operation that describes one action in words, such as "Click the Sign in button".
- **Element**: a part of a page that a person can use, such as a button, a field or a link.
- **Statement**: a sentence about the page that a model judges, such as "The cart shows two items".
- **Fixed check**: a check of the text, the URL or an element of the page. It needs no model.
- **Recording**: what an act or an upload did on the page.
- **Replay**: to repeat a recording without a model.
- **Replay cache**: the place where a host keeps the recordings of a step.
- **Profile**: the cookies and the stored data of a browser, kept on the host under a name.
- **Timeline**: the list of what the step did. The run keeps it, and the step log has the same entries.
- **Worker**: a Dagu process that runs steps on another host.

## Actions

### `browser.run`

`browser.run` runs a list of operations in one browser, in order. Its `with` takes these keys:

| Key | Type | Meaning |
| --- | --- | --- |
| `do` | list | Required. The [operations](#operations), at least one. |
| `url` | string | The page to open before the first operation |
| `variables` | map | Values that an act can type without showing them to the model. See [Variables and secrets](#variables-and-secrets). |
| `ai` | string | When the step asks the model for acts and uploads. See [How much AI decides](#how-much-ai-decides). |
| `cache` | boolean | The old form of `ai`. `false` means `ai: every_run`. |
| `browser` | map | The [browser options](#browser-options) |
| `llm` | map | The model, in place of the `llm` block of the DAG. See [Model](#model). |

### `browser.extract`

`browser.extract` opens one page and reads data from it. It works as a `browser.run` with a single `extract`:

| Key | Type | Meaning |
| --- | --- | --- |
| `url` | string | Required. The page to open. |
| `instruction`, `schema` | string, map | Required. What to read. See [Extracting data](#extracting-data). |
| `timeout` | string | The time limit of the extract, two minutes by default |
| `variables`, `browser`, `llm` | map | As in `browser.run` |

In both actions, an unknown key or a missing required key is a validation error that names the key.

## Operations

An entry of `do` has exactly one of these keys:

| Key | Value | What it does |
| --- | --- | --- |
| `goto` | A URL | Opens the URL. |
| `act` | The instruction, or a map with `instruction` and `ai` | Performs one action. See [Acts](#acts). |
| `upload` | A map with `files`, `into` and `ai` | Gives local files to the page. See [Uploads](#uploads). |
| `extract` | A map with `instruction`, `schema` and `pages` | Reads data from the page. See [Extracting data](#extracting-data). |
| `expect` | A [condition](#conditions) | Fails the step when the condition does not hold. |
| `wait` | `{selector}` or `{duration}` | Waits until an element is visible, or for a time such as `2s`. |
| `screenshot` | A name | Saves the page as a PNG file. See [Artifacts](#artifacts). |
| `ask` | A map with `prompt`, `as` and `timeout` | Waits for the answer of a person. See [Human input](#human-input). |

Each entry can also have:

- `when`: a [condition](#conditions) that Dagu checks before the operation. When it does not hold, the operation
  is skipped and the step goes on.
- `timeout`: the time limit of the operation, such as `30s`. The default is two minutes.

An operation that fails ends the step. A browser that stops responding also fails the step, soon after the
timeout.

### When an operation ends

A `goto`, an act and an upload end when the page has settled, so the next operation sees their result. A page has
settled when it has no request in flight and has not changed for half a second. After five seconds, the step
goes on with the page as it is. For a slower page, use `wait`, or a condition with `within`.

### Acts

An act performs one action, such as a click, a choice in a list, or typing into one field. Write one act for
each field, and one for the button.

An act fails in these cases, among others:

- **The model finds no element.** The error names the model, because some models give this answer to every
  request. When the element is on the page, reword the instruction or try another model.
- **The model picks an option that the list does not have.** The error names the option, with the values of its
  variables, and up to 15 options that the list offers. A variable that holds a secret or an answer from a person
  appears without its value.

A click can load a new page before the browser reports that the click is done. Dagu then looks at the page
before it acts again, because a second click could submit a form twice:

| What Dagu finds | What the step does |
| --- | --- |
| The page has loaded anew. | The act worked, and the step goes on. |
| The page is still the same. | The act runs once more. |
| Only a frame inside the page has loaded anew. | The step fails, since the act may have caused this. |
| The page cannot be read, or the act loses it a second time. | The step fails. |

### Windows that a page opens

When an operation opens a window, the next operations work in that window.

Some sites open a window only for a moment, such as "Searching…", while the page behind it loads the answer. The
step then waits for the window to close, up to the timeout of the operation, and goes on in the page behind it.
When the window stays open after that page has loaded, the next operations work in the window.

When a step fails in a window that a page opened, the error names that page. With
[screenshots on failure](#screenshots), the step also saves a picture of it, `NN-failure-opener.png`.

### Extracting data

`instruction` says what to read, and `schema` describes the result as JSON Schema with `type: object`. The
properties at the top level become [outputs](#outputs) of the step:

```yaml
- extract:
    instruction: The apartments in the list
    schema:
      type: object
      properties:
        apartments:
          type: array
          items:
            type: object
            properties:
              name: { type: string }
              link: { type: string, format: uri }
```

- **Addresses.** A string field with `format: uri` or `format: uri-reference` gets the address of a link. Without
  the format, the field gets an internal ID of the link, such as `0-11`.
- **Warning.** Loading the DAG warns about a string field without this format when its name ends in `url`, `uri`,
  `link` or `href`, or in the plural of one. The DAG still runs.
- **Nothing found.** When the page does not have the data, the step does not fail. The step log has a warning, and
  the outputs have empty values. Use `expect` when the data must be there.

### Lists across pages

`pages` reads a list that continues on further pages behind a button:

```yaml
- extract:
    instruction: The unshipped orders
    schema:
      type: object
      properties:
        orders: { type: array, items: { type: string } }
    pages:
      next: Click the Next page button
```

| Key | Meaning |
| --- | --- |
| `next` | Required. The act that turns to the next page. |
| `max` | The most pages to read, from 2 to 100. The default is 20. |
| `within` | How long the page can take to change after `next`. The default is `10s`. |

The items of each array at the top level of the schema are joined, in the order of the pages. Every other
property keeps its value from the first page. A schema with no array at the top level is a validation error.

The list ends when one of these happens:

- `next` finds nothing to click.
- The page does not change within `within`.
- A page has the same items as the page before.
- The step has read `max` pages. The step log then has a warning.

`next` is recorded and [replayed](#replay-cache) like an act. In one run, the click that turned the first page
also turns the later ones. When its element is gone on a later page, the list ends and no model is asked.

### Uploads

`upload` gives local files to the page. This DAG puts the invoices from an email into the file box of a site:

```yaml
secrets:
  - name: ANTHROPIC_API_KEY
    provider: env
    key: ANTHROPIC_API_KEY

llm:
  provider: anthropic
  model: claude-sonnet-5

steps:
  - id: invoices
    action: mail.search
    with:
      mailbox: billing@example.com
      subject: Invoice
      has_attachments: true
      save_attachments: true

  - id: file_box
    depends: invoices
    action: browser.run
    with:
      url: https://books.example.com/receipts
      browser:
        profile: books
      do:
        - upload:
            files: ${steps.invoices.outputs.messages}
            into: The receipt drop area
        - expect: { text: Uploaded, within: 1m }
```

**`files`** is a text or a list of texts. Each text can be:

- a path. A relative path starts at the working directory of the step, and `~` is the home directory.
- a pattern such as `invoices/*.pdf`. Its files are uploaded in sorted order.
- several paths or patterns, one on each line
- JSON from an earlier step: a list of paths, a list of objects with a `path`, or the emails of `mail.search`,
  whose saved attachments are uploaded. A single object works too.

The files are uploaded in this order, each only once. The operation fails before it touches the page when:

- a file does not exist, or is a directory
- a file is larger than 50 MB
- a pattern matches no file
- an email has an attachment that was not saved. Set `save_attachments: true` on the `mail.search` step.

**`into`** names the target in words: a file field, a drop area, or the button that opens the file picker. The
model finds it, and later runs [replay](#replay-cache) it. Dagu answers the file picker itself, so no window of
the operating system appears. When the target leads to no file field, or to more than one, the operation fails.

Without `into`, the files go to the only file field of the page, and no model is asked. When the page has none
or several, the operation fails and gives their number.

A file field that takes a single file fails the operation when `files` names several. The page then gets none of
them.

### Conditions

`expect` and `when` take a statement or a fixed check. A fixed check has exactly one of the keys `text`, `selector`
and `url`:

| Form | Holds when |
| --- | --- |
| A text, such as `The cart shows two items` | The model judges the statement to be true. |
| `{text: Order confirmed}` | The visible text of the page contains this text. |
| `{selector: "#cookie-banner"}` | At least one element that matches the CSS selector is visible. |
| `{url: /billing}` | The URL of the page contains this text. |

A `text` check treats full-width characters, such as `１２３`, like normal ones, and any run of spaces and line
breaks like one space. A `text` of only spaces is a validation error. A `url` check compares the exact text.

The page may still be loading when Dagu checks it. `within`, a time such as `10s`, lets a fixed check read the
page again and again until it holds:

| Condition | In `when` | In `expect` |
| --- | --- | --- |
| Statement | Asked once | Asked once |
| Fixed check without `within` | Read once | Read until it holds, up to the timeout of the operation |
| Fixed check with `within` | Read until it holds, up to `within` | Read until it holds, up to `within` |

## Model

The step uses the `llm` block of the DAG. `with.llm` replaces the whole block, so nothing of the block applies
then. [Spec 059](059-chat-completion.md#model) defines the providers and the
[rules for API keys](059-chat-completion.md#api-key). A browser step cannot use a model connection.

These operations need a model:

- an act, or an upload with `into`, unless its [`ai`](#how-much-ai-decides) is `never`
- an `extract`
- an `expect` or a `when` that is a statement

A step with such an operation and no model is a validation error that names the operation. Every other step runs
without a model.

**Several models.** When `model` is a list, each request tries the models in order. A failed request is sent again
as in [Spec 059](059-chat-completion.md#when-a-model-fails), and the `timeout` of the operation limits its waits as
the timeout of the step does there.

**Unusable answers.** The model has to answer with JSON of a given form. When it does not, Dagu tells the same
model once what was wrong, and then tries the next model. The step log shows the rejected answer. Choose a model
that follows such forms reliably.

### What the model sees

| A request has | A request never has |
| --- | --- |
| The words of the operation: the instruction, `into`, or the statement | The values of variables, and the answers of a person |
| The elements of the page, with their visible text | The text that the browser typed into fields |
| The schema of an extract | The uploaded files, their names and their paths |
| The names of the variables, for an act | Screenshots |

The visible text of the page can itself show the value of a variable, such as a user name after the sign-in. The
model then sees it, unless Dagu [masks](#variables-and-secrets) it.

## Variables and secrets

`with.variables` maps names to values. An act writes `%name%` where the browser types the value. So can `next` of
a [list across pages](#lists-across-pages).

- An act can also use the [answer of a person](#human-input) from an earlier `ask`, by the name in `as`. When
  that `ask` was skipped, the act fails.
- Any other name between two `%` is a validation error.

**Secrets belong in variables.** The step fails before a browser starts when a text for the model contains the
value of a secret. Dagu checks the words of each `act`, `upload`, `extract` and `ask`, and each statement. It
looks for values of at least four characters that the DAG declares under `secrets:`. A value that comes only from
`env:` is not a secret.

**Masking.** Dagu masks these secrets, and answers of at least four characters, in the text of the page that the
model gets, in the step log and in the timeline. It does not mask other variables.

## Outputs

Each property at the top level of an `extract` schema is an output of the step,
`${steps.<id>.outputs.<name>}`.

- A field that the schema does not list is dropped.
- Two extracts of one step cannot have the same property. This is a validation error.
- When the step succeeds, its stdout is one JSON object with all outputs. The progress of the operations goes to
  stderr.

Every browser step also has the output `downloads`, a JSON array with the absolute paths of the files that it
[downloaded](#downloads). The array is empty when there are none. A later step can give it to a command, to
`files` of an upload, or to `files` of `chat.completion`. An extract cannot use the name `downloads`.

A browser step in the body of a `foreach` has only the downloads of its own item.

## How much AI decides

`with.ai` sets when the model decides what an act does, and which element an upload with `into` uses. `ai` on a
single act or upload replaces it there:

| `ai` | Behavior |
| --- | --- |
| `on_miss` | The default. The step replays the recording. Without a recording that fits the page, the model decides. |
| `every_run` | The model decides in every run. |
| `never` | The step only replays. Without a recording that fits the page, it fails. |

The model always decides in an `extract` and for a statement. So a step with `with.ai: never` cannot have them,
which is a validation error. Fixed checks and uploads without `into` are fine.

`cache: false`, on the step, an act or an upload, is the old form of `ai: every_run`. Both keys in one place are a
validation error.

The timeline shows in `via` how each operation ran:

| `via` | Meaning |
| --- | --- |
| `element` | The step replayed a recording. |
| `model` | The model decided. |
| `exact` | The operation was a fixed check. |
| None | There was nothing to decide, as for `goto`. |

## Replay cache

The step records what each act and each upload with `into` did, whatever its `ai` is. Later runs replay the
recordings, which is faster and costs no tokens. An `extract` and a statement are never recorded.

### What is stored, and where

- **Content.** A recording has the element that the operation used, and the action, such as a click. Where the act
  typed a variable, the recording has the name of the variable, not its value.
- **Place.** The host that ran the step keeps its recordings, for each DAG and step. Hosts do not share them. A
  DAG that relies on recordings has to run on the same worker each time. A DAG of another
  [namespace](102-namespaces.md) with the same name has recordings of its own, and so has a
  [library DAG](102-namespaces.md#runs-of-library-dags) in each namespace where it runs.
- **Time.** Dagu stores new recordings when the whole step succeeds. With a [write gate](#write-gate), it also does
  so when a rehearsal stops at a write, and when a person skips the step there.

A new step has no recordings. [`dagu browser session export`](079-browser-session.md#the-first-run) can store
them before its first run.

### When a recording fits

The step replays a recording when all of these are the same as before:

- **The operation**: its position in `with.do` and its words. An operation that the author inserts moves all
  later ones, so their recordings no longer fit.
- **The page**: its URL, without the query and the fragment. [Record IDs](#record-ids-in-a-url) in the path can
  differ.
- **The element**: it is still at its place on the page, is visible, and has the same role and name. In a list
  with a Delete button in each row, the text of the row must match too. A select must still have the option.
- **An unused variable**: the act names it, but the recorded action did nothing with it, for example because the
  field already had the value. The variable must have the same value as before. Dagu can tell this
  without storing the value.

### What happens without a fitting recording

| Situation | `on_miss` | `never` |
| --- | --- | --- |
| There is no recording for this operation and page. | The model acts. | The step fails. |
| The element is gone, hidden or different. | The model acts, and its action replaces the recording. | The step fails and keeps the recording. |
| An unused variable has another value. | The model acts, and its action replaces the recording. | The step fails and keeps the recording. |

Under `never`, the error gives the reason. The operations before it have already changed the page, and Dagu does
not undo them. To repair the recording, run the step once with `on_miss`.

Some acts leave no recording, for example a click that loads a new page before the browser reports the click. The
model then decides in every run, and with `never` the step fails.

### Record IDs in a URL

Many sites have one page for each record. `/orders/4812/edit` and `/orders/4813/edit` count as the same page, so
a recording from one order works for the next.

A part of the path counts as a record ID when it has only digits, or letters and at least two digits, such as
`C-100231`. A version, such as `v2` or `v10`, does not count.

A recording that typed the ID of its page, such as the order number, works only for that record.

### When Dagu removes a recording

When an operation fails on the page, Dagu removes the recordings that the step replayed in this run. One of them
may have done the wrong thing without an error. The next run asks the model again.

The recordings stay when the failure says nothing about them:

- The model gave no usable answer, or the browser stopped responding.
- A download or an `ask` failed, or the run was stopped.
- The site [refused the page](#refused-pages).
- With `never`, a recording did not fit.

So follow an important act with an `expect`. A replay that clicked the wrong element then fails the step, and the
wrong recording goes away.

This also applies to `never`. The next run then fails, because the recordings are gone. Run the step once with
`on_miss` to record again.

### Clearing the cache

| Way | What it removes |
| --- | --- |
| `dagu browser cache clear <dag>` | The recordings of all steps of the DAG |
| `dagu browser cache clear <dag> --step <id>` | The recordings of one step |
| `DELETE /dags/{fileName}/browser-cache`, with `?step=<id>` for one step | The same. The caller needs the role operator or above. |
| `dagu rm --history <dag>` | The recordings, with the whole history of the DAG. With `--older-than`, they stay. |

Each way clears the cache only on the host where it runs. The API clears the host of the server. The next run asks
the model and records again.

Each way clears the recordings of the DAG in the namespace that it addresses: `--namespace` for a command, and
`?namespace=` for the API. For a library DAG, give a command the path of its file. The API does not clear the
recordings of a library DAG: it answers 404 for a name that only the library holds. On the host of a worker,
`--namespace` also takes a namespace that only the runs there know (see [Workers](102-namespaces.md#workers)).

## Browser options

`with.browser` takes these keys:

| Key | Meaning |
| --- | --- |
| `headless` | Runs without a window. The default is `true`. |
| `executable` | The path of Chrome or Chromium. Without it, Dagu uses `CHROME_PATH`, or an installed Chrome. |
| `viewport` | The size of the page, as `{width, height}` |
| `proxy` | The proxy server of the browser, without a user name and password |
| `allowed_domains` | The hosts that the browser can reach. See [Allowed domains](#allowed-domains). |
| `on_confirm` | The answer to a confirm dialog. See [Dialogs](#dialogs). |
| `screenshots` | When the step saves pictures of the page. See [Screenshots](#screenshots). |
| `profile` | A profile that later runs can use again. See [Profiles](#profiles). |
| `share`, `share_scope` | A browser that several steps use. See [Shared browsers](#shared-browsers). |
| `client_certificates` | See [Client certificates](#client-certificates). |
| `write_gate` | See [Write gate](#write-gate). |

Each run of a step has its own browser, unless the step [shares](#shared-browsers) one. The same holds for each
item of a `foreach`.

A browser without a window looks to a site like the same Chrome with a window. It has the same user agent. It
reports a screen of 1920x1080, or the size of the viewport when that is larger.

### Host configuration

These settings apply to every browser that a host starts, also in [browser sessions](079-browser-session.md). A DAG
cannot weaken them:

| Setting | Environment variable | Meaning |
| --- | --- | --- |
| `browser.sandbox` | `DAGU_BROWSER_SANDBOX` | `false` turns off the sandbox of Chrome. The default is `true`. |
| `browser.max_open` | `DAGU_BROWSER_MAX_OPEN` | The most browsers that can be open at once. The default, 0, sets no limit. |
| `browser.slots_dir` | `DAGU_BROWSER_SLOTS_DIR` | The folder in which Dagu counts the open browsers |
| `browser.client_certificates` | None | See [Client certificates](#client-certificates). |
| `browser.guard_client_certificates` | `DAGU_BROWSER_GUARD_CLIENT_CERTIFICATES` | See [Certificate prompts](#certificate-prompts). |
| `browser.trusted_cas` | None | See [Trusted server authorities](#trusted-server-authorities). |
| `browser.write_gate`, `browser.write_policy` | `DAGU_BROWSER_WRITE_GATE`, `DAGU_BROWSER_WRITE_POLICY` | See [Write gate](#write-gate). |

**Write policy.** `browser.write_policy` applies only to steps. A browser session takes its policy from the option
[`--write-policy`](079-browser-session.md#write-gate).

**Sandbox.** The sandbox of Chrome does not work everywhere, for example in some containers. A browser step never
drops it silently. With the sandbox on, the step fails before a browser starts when `CI` is set, or when Dagu runs
as root on Linux.

**Open browsers.** `browser.max_open` counts the browsers of steps, of steps that wait for a person, and of browser
sessions. One more browser waits until another closes, within the time limit of its step. The step reports that it
waits. `dagu browser session open` also waits, but without a time limit and without a message.

Dagu processes with the same `browser.slots_dir` count together. The default is the folder `dagu/browser-slots`
in the cache directory of the user. So several Dagu instances of one user on one host share the count.

### Profiles

`browser.profile` keeps cookies and stored data on the host under a name. A later run with the same profile on that
host is still signed in.

Each [namespace](102-namespaces.md) has its own profiles. The same name in another namespace is another profile,
with a sign-in of its own. A [library DAG](102-namespaces.md#runs-of-library-dags) uses the profiles of the
namespace where it runs.

Only one browser can use a profile at a time. A second run waits for it. It does not wait, but fails at once,
when the profile is held by:

- a step that waits for the answer of a person
- a [browser session](079-browser-session.md#profiles)
- a [shared browser](#shared-browsers) of the same run

### Shared browsers

Steps of a run with the same name in `browser.share` use one browser, one after the other. A step without a `url`
starts on the page that the step before left. Cookies and stored data stay too. So one step can sign in, and the
next can work:

```yaml
steps:
  - id: sign_in
    action: browser.run
    with:
      url: https://portal.example.com/login
      browser: { share: portal }
      do:
        - act: Click the Sign in button

  - id: orders
    depends: sign_in
    action: browser.run
    with:
      browser: { share: portal }
      do:
        - act: Click the Orders link
```

- **Order.** Only `depends` sets the order of the steps. A step waits while another one uses the browser.
- **Same settings.** The steps need the same `headless`, `executable`, `viewport`, `proxy`, `profile`,
  `client_certificates` and `write_gate`. A step with a different value fails, and the error names the step that
  started the browser. Every other setting can differ.
- **Failure.** A step that fails leaves the browser open. When the browser no longer responds, the next step starts
  a new one.
- **End.** The browser closes when the run ends. It also closes when the run waits for a person between two steps.
- **`ask`.** A step that waits for an answer keeps the browser for itself. Meanwhile, the next step with the name
  starts a new browser.
- **Limit.** Shared browsers count for `browser.max_open` until they close. When they fill the limit, another
  browser of the same run fails at once, because it would wait for its own run.

#### One browser for each lane of a `foreach`

A `foreach` runs up to `max_concurrent` items at the same time. Each of these places is a lane, and a lane runs
its items one after the other. With `share_scope: lane`, each lane has its own shared browser:

```yaml
- id: enter
  foreach:
    items: ${steps.list.outputs.orders}
    max_concurrent: 16
    steps:
      - id: add
        action: browser.run
        with:
          url: https://orders.example.com
          do:
            - act: Add the order
          browser: { share: desk, share_scope: lane }
```

Here, 16 browsers work through the orders, however many there are. With the default, `share_scope: run`, all
items would take turns in one browser.

- The browsers close when the `foreach` ends. Two `foreach` steps never share one.
- When `browser.max_open` is lower than `max_concurrent`, the `foreach` runs only that many items at a time, and
  says so.
- In a nested `foreach`, each lane of the outer one has its own inner lanes. They divide `browser.max_open`.
- `lane` needs `share` and cannot be used with `profile`. Outside a `foreach`, it means the same as `run`.

### Allowed domains

`allowed_domains` limits the hosts that the browser can reach:

- `example.com` allows only this host.
- `*.example.com` allows its subdomains, but not `example.com` itself.
- An entry has at least two parts, and no scheme, port or path. `*` can stand only at the start, before a dot.
  Anything else is a validation error.

**Requests.** The list applies to every HTTP request of a page, also for scripts, images and API calls. So it needs
the other hosts of the site too, such as those for files and for the sign-in. It does not cover WebSocket
connections, and a page can get around it. So do not rely on it against a hostile site.

**Pages.** Dagu also checks the URL of the page. A `goto` or `with.url` to another host fails before the page opens.
The step also fails when a click or a redirect has left the allowed hosts.

A blocked request often breaks a page without a clear error. So the step log and the timeline count the blocked
requests after each operation, and the error of a failed step ends with the total:

```text
allowed_domains blocked 14 requests: cdn.example.com (12), sso.example.com (2)
```

### Dialogs

The step answers each JavaScript dialog of a page at once, so a dialog never blocks it. An `alert`, or the question
whether to leave the page, is accepted. A `prompt` gets its default text. For a `confirm`, `on_confirm` decides:

| `on_confirm` | Answer |
| --- | --- |
| `accept` | The default. OK. |
| `dismiss` | Cancel. The step goes on. |
| `fail` | Cancel. The operation that opened the dialog fails, and the error has the text of the dialog. |

Use `fail` in a step that must never confirm something that the author did not expect. The step log and the
timeline show each dialog and its answer.

## Refused pages

Some sites answer with an error or a check for bots in place of the page. A page counts as refused when the site
answers with HTTP 403 or 429, or when it shows one of these checks:

| Check | Where it appears | Can pass without a person |
| --- | --- | --- |
| Cloudflare check | In place of the page | Yes |
| AWS WAF challenge | In place of the page | Yes |
| AWS WAF CAPTCHA | In place of the page | No |
| Cloudflare Turnstile | In the page | Yes |
| reCAPTCHA | In the page | No |
| hCaptcha | In the page | No |

A hidden check does not count, such as the badge of an invisible reCAPTCHA. Dagu does not see a check that is
inside a frame of another site.

When an operation comes to a check that can pass without a person, it waits up to 10 seconds for that. A check
that is still there refuses the page. The step log and the timeline then say so:

```text
page refused: shop.example.com answered with a Cloudflare bot check (HTTP 403) in place of the page
page refused: portal.example.com shows a reCAPTCHA challenge (HTTP 200)
page refused: portal.example.com refused the page (HTTP 403 Forbidden)
```

What the next operation does depends on its kind:

| Operation | On a refused page |
| --- | --- |
| `extract` | Fails before it runs, so it never returns empty data from a check for bots. |
| `act`, `upload`, `expect` | Fails before it runs. With a `when` that holds, it runs, since the author chose to go on. |
| `goto`, `wait`, `screenshot`, `ask` | Runs. A `goto` leaves the page, and an `ask` gives a person time to pass the check. |

As always, a `when` that does not hold skips the operation.

A step whose last page is refused fails too. When a step fails there for another reason, the error also ends
with the sentence about the refusal.

## Client certificates

Some sites require a TLS client certificate. Chrome normally takes it from the operating system, which can ask for
a password and stop an unattended run. `client_certificates` gives the certificate to the browser instead:

```yaml
browser:
  client_certificates:
    - hosts: [portal.example.com, "*.corp.example.com"]
      pfx_file: certs/portal.p12
      passphrase: ${PORTAL_CERT_PASSPHRASE}
```

| Key | Meaning |
| --- | --- |
| `hosts` | Required. The hosts that get the certificate: a host name, an IP address, `*.example.com` for the subdomains of `example.com`, or `*` for every host. |
| `pfx_file` | A PKCS#12 file with the certificate and its key |
| `passphrase` or `passphrase_file` | The passphrase of `pfx_file` |
| `cert_file` and `key_file` | A certificate and its key as PEM files, in place of `pfx_file`. The key must not be encrypted. |
| `ca_file` | A PEM file with more authorities to trust for the servers of these hosts |

- **Where to set it.** The key works in `with.browser`, and in the host configuration for every browser of the host.
  The entries of the step come first. The first entry that matches a host is used.
- **Files.** A relative path in a step starts at the working directory of the step.
- **Checks.** Dagu reads the files before the browser starts. A file that it cannot read, a wrong passphrase, or a
  key of another certificate fails the step. A certificate that has expired is only a warning.
- **Mistakes in an entry.** An entry without `hosts`, or with both kinds of files, is a validation error in a DAG. In
  the host configuration, it keeps Dagu from starting.
- **Passphrase.** Dagu masks a passphrase in a step, and keeps it from the model, like a secret.

While the browser runs, every process on the host can use its certificates, also a process of another user. Use
client certificates only on hosts where you trust all users.

### Network path

Dagu presents the certificates through a local proxy of its own. This proxy reaches the sites as the device does:
through `browser.proxy`, or else through the proxy settings of the operating system. Some limits follow:

- `browser.proxy` must be `host` or `host:port`, with `http`, `https` or `socks5` as an optional scheme.
- A site that needs a certificate cannot be reached through a proxy that asks for a sign-in.
- `*` in `hosts` does not match `localhost`, loopback and link-local addresses. To use a certificate there, name the
  host. All requests of this browser then go through the proxy of Dagu, so a proxy of the device that asks for a
  sign-in does not work for any site.

### Certificate prompts

A site without an entry can also ask for a certificate. Chrome could then open a prompt that nobody answers. While a
browser has client certificates, Dagu prevents this for all other HTTPS sites: they get no certificate, and no prompt
appears.

- Most public sites still see the connection of Chrome itself. A site that asks for a certificate, uses TLS 1.2 or
  older, or has a certificate of a private authority sees a connection of Dagu instead. For such a site, Dagu trusts
  the authorities of the system and of every `ca_file` in `client_certificates`.
- `browser.guard_client_certificates: false` turns this protection off. `true` turns it on for every browser, also
  without client certificates.
- The protection stops when the proxy of the device asks for a sign-in. The step log says so.

### Errors with certificates

When a page does not load because of a client certificate, the operation that opened it fails. The error says that
the site rejected the certificate, or that the site asks for one and no entry names it. This also works when the
site answers with an error page.

A site that asks for a certificate, but opens without one, is no error. The step log lists the hosts that got a
certificate, the sites that asked for one, and each failure.

## Trusted server authorities

A site inside a company often has a server certificate that Chrome does not trust. `browser.trusted_cas` in the host
configuration adds the authority of the company, for all browsers of the host:

```yaml
browser:
  trusted_cas:
    - hosts: [portal.example.com]
      ca_file: /etc/dagu/certs/company-ca.pem
```

- `hosts` has the same form as for [client certificates](#client-certificates).
- `ca_file` is a PEM file with certificates of authorities, or with the self-signed certificate of a server. A
  private key, a damaged certificate or any other certificate in it is an error.
- An entry only adds trust, and only for its hosts. All entries that match a host apply. A redirect or a part of a
  page from another host needs an entry for that host.
- The host name and the dates of a server certificate are still checked.
- For an HTTPS proxy with a private certificate, name the host of the proxy.
- Dagu reads the files when a browser starts. An open browser keeps what it has.

This setting has nothing to do with client certificates. A site can need both.

## Write gate

The write gate keeps a step from saving anything on a site before a person has approved it. A write is a request
that can change data: any request except `GET`, `HEAD` and `OPTIONS`. `browser.write_gate` sets the mode:

| Mode | Behavior |
| --- | --- |
| `off` | The default. The browser sends all writes. |
| `record` | The browser sends only approved writes. Any other write is blocked, and the step fails with `write_blocked`. |
| `ask` | As for `record`. In every run, the step also waits for a person before each operation with a known write. |
| `rehearse` | The browser sends no write. The step stops at the first one with the status `partially_succeeded`, and reports what it would have sent. |

The modes are in order, from the least strict to the strictest. The host configuration can also set a mode. The
stricter one applies.

### Approving a write

When the gate blocks a write of an act, or of an upload with `into`, Dagu notes the operation and the kind of write.
This is a known write, which a person can approve:

```sh
dagu browser writes list books
dagu browser writes approve books --step enter_deal
dagu browser writes revoke books --step enter_deal
```

- **What an approval covers.** Only this operation can send this kind of write. The approval holds for its position,
  its words and its page, including the [record ID](#record-ids-in-a-url). It does not depend on the values that are
  sent, such as an amount.
- **Several writes.** A step stops at each write that is not approved, so its writes become known one after the other.
- **Other operations.** A write of any other operation, such as a `goto`, cannot be approved.
- **No model.** An approved act repeats the recorded actions that the person approved. When they no longer fit the
  page, the step fails.
- **Copy from a trial.** `approve books --from-dag books-trial` takes the approvals from a copy of the DAG that
  rehearsed the steps.
- **Place.** The host that ran the step keeps the approvals, with the recordings of the DAG in its namespace.
  Clearing the replay cache does not remove them.

With `ask`, the step waits for up to four hours. A later answer has the effect that [Late answers](#late-answers)
describes. The person has these answers:

| Answer | Effect |
| --- | --- |
| `once` | The operation sends its writes this time. |
| `session` | The same. The write is also approved, so a later run with `record` can send it. |
| `skip` | The operation and all later ones do not run. The step is skipped. Only the REST API has this answer. |
| `reject` | The step fails. |

`ask` does not work on Windows, for the same reason as [`ask` operations](#windows).

### What the gate reports and blocks

- The step log lists the writes that the gate sent or blocked. The artifact `write-gate.json` has them in detail,
  without secrets.
- A write that a page sends in the background to another site, such as analytics or an error report, is blocked but
  does not stop the step. To make it stop the step, list its host under `writes`. Beacons of the browser and
  well-known services, such as Google Analytics and Sentry, never stop the step.
- WebSocket connections of a page are blocked in every mode except `off`. A site that needs them does not work
  behind the gate. Dagu cannot block a WebSocket that a service worker or a shared worker of the site opens. The
  step log then says that the site cannot be rehearsed.

### Write policy

`browser.write_policy` names a YAML file with exceptions, for all modes:

| Key | Meaning |
| --- | --- |
| `sign_in` | Requests that the browser always sends, so that the step can sign in. With `secret`, the name of a secret, only a request that contains its value is sent. |
| `writes` | Requests that change data although they use a method such as `GET` |
| `noise_hosts` | Hosts, such as for analytics, whose writes are blocked but do not stop the step |

An entry of `sign_in` and `writes` has `host`, and can have `path`. [Spec 079](079-browser-session.md#write-gate) shows
such a file, and defines the gate in a browser session.

## Artifacts

A browser step saves its files as artifacts of the run, under `browser/<step id>/`. A DAG with a browser step has
artifacts turned on, unless it sets `artifacts.enabled: false`. Without artifacts, the step saves no automatic
screenshot, a `screenshot` operation fails, and the browser refuses downloads.

In a `foreach`, each item has its own folder, `browser/<step id>/items/<item>/`.

Dagu does not mask these files. They can show private data of a page.

### Screenshots

`browser.screenshots` sets when the step saves the page by itself:

| Value | When |
| --- | --- |
| `on_failure` | The default. When the step fails, and when an extract finds nothing. |
| `final` | As `on_failure`, and at the end of a successful step |
| `each` | As `final`, and after every operation |
| `never` | Never. A `screenshot` operation still works. |

### Downloads

Files that a page downloads go to the folder `downloads` beside the screenshots, with the name that the site gives.
When the name is taken, Dagu changes it. The output [`downloads`](#outputs) has their paths.

- **Start.** Only a `goto` or an act can start a download. Before the step ends or asks a person, it waits up to three
  seconds for a download to begin. A download that the page starts later is lost.
- **End.** After each operation, the step waits for the downloads that have begun.
- **Time limit.** A download can take as long as the longest `timeout` of the acts and `goto` operations so far. For a
  large file, give the act a longer `timeout`.
- **Failure.** A download that is canceled or takes too long fails the step.

## Human input

Some sites ask for something that only a person knows, such as a code sent to a phone. `ask` stops the step until a
person answers:

```yaml
- ask:
    prompt: Enter the code that you got by text message
    as: code
    timeout: 15m
  when: { text: Verification code, within: 10s }
- act: Type %code% into the code field
  when: { text: Verification code }
```

| Key | Meaning |
| --- | --- |
| `prompt` | Required. The question. |
| `as` | Required. The name of the answer, for later acts. |
| `timeout` | How long the browser stays open for the answer. The default is one hour. |

The step gets the status `waiting`, and its browser stays open. A person answers in the Web UI or through the REST API,
where the question has its deadline in `expiresAt`. The step then goes on in the same browser, after the `ask`.

- A person can also reject the question. The step then fails.
- The history of the run keeps the answer.
- A step in a child run works in the same way. The runs that wait for the child run resume with it
  ([Spec 114](114-agent-conversations.md#chats-in-child-runs)).
- When a person stops the run, its browsers on the host of the server close within about a minute.

### Late answers

An answer cannot help when the browser is gone, for example after the timeout:

| Where the step waits | Effect of the answer |
| --- | --- |
| On the host of the server | The API refuses it with HTTP 409, and the step keeps waiting. |
| On a worker, while other steps of the run work | The same |
| On a worker, when the run only waits | The step fails. |

A person can restart the session of a step that keeps waiting. The step then runs again from its first operation.

### Windows

On Windows, a browser cannot stay open after the process of its step has ended. So an `ask` cannot run there:

- A step with an `ask` that has no `when` fails before a browser starts.
- An `ask` whose `when` holds fails. One whose `when` does not hold is skipped, as on every host.

Use a [profile](#profiles) instead. Sign in once in a browser session with a window, and let `when` skip the `ask`
while the profile is signed in. `--namespace` names the namespace of the DAG:

```sh
dagu browser session open <url> --headed --profile <name> --namespace <namespace>
```

## Errors

The error of an operation names its index in `with.do`, which starts at 0. So `do[1]` is the second operation. The
step log and the timeline count from 1, and show the same operation as `[2/3]`.

A step that fails has no outputs.
