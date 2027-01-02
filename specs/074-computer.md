# Spec 074: Computer Actions

A computer step works in the desktop applications of a host as a person does: it looks at the screen, clicks and
types. An AI model decides what to do. Later runs can repeat the same actions without the model.

## Scope

This spec defines:

- the actions `computer.run` and `computer.extract`: their keys, their operations and their outputs
- what a step may touch on a desktop, and how it shares the desktop with a person and with other steps
- which data a step sends to a model, and how it works without one
- how a step names a button, a field or another element of a window
- what a host needs to run computer steps
- the commands `dagu computer check`, `dagu computer elements`, `dagu computer watch` and `dagu computer cache`

It does not define the prompts for the model, or how a model chooses its actions.

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Browser steps, which work on websites | [Spec 072](072-browser.md) |
| The keys of `llm`, model providers and their API keys | [Spec 059](059-chat-completion.md#model) |
| References such as `${params.INVOICE_ID}` | [Spec 003](003-value-resolution.md) |
| How a waiting run takes an answer, also in a child run | [Spec 114](114-agent-conversations.md#when-a-run-takes-an-action) |
| Steps that run once for each item of a list | [Spec 018](018-parallel-and-foreach.md#foreach) |

## Goal

Many applications have no API, such as ERP clients and old Windows programs. A computer step automates them
through their windows. It starts an application, completes tasks that are described in words, reads values from
the screen into outputs, and can stop to ask a person.

This workflow posts an invoice in an ERP client and prints the number of the new document:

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

# Sends the run to a worker with this label.
worker_selector:
  desktop: finance

steps:
  - id: post
    action: computer.run
    with:
      variables:
        password: ${ERP_PASSWORD}
        invoice: ${params.INVOICE_ID}
      do:
        - launch: C:\Program Files\ERP\client.exe
        - act: Log in as clerk with password %password%
        - act: Open the invoice entry form and post invoice %invoice%
        - expect: {statement: A document number is shown, within: 30s}
        - extract:
            instruction: The document number in the status bar
            schema:
              type: object
              properties:
                document_number: { type: string }

  - id: record
    depends: post
    run: echo "${steps.post.outputs.document_number}"
```

In the first run, the model looks at the screen and chooses each click. When the step succeeds, the host keeps
what the model did. The next run repeats the acts and the `extract` without the model, also for another invoice, as
long as the windows look as expected. Only the condition in words after `expect` needs the model in every run.

## Terms

- **DAG**: a workflow, written in a YAML file. Each execution of it is a run.
- **Desktop**: the screen, the pointer and the keyboard of a user who is signed in to a host.
- **Operation**: one thing to do on the desktop, such as starting an application. A step runs its operations in
  order.
- **Act**: an operation that describes a task in words, such as "Log in as clerk". The task can take many clicks
  and key presses.
- **Turn**: the actions that the model sends in one answer. An act has one or more turns.
- **Element**: a part of a window that a person can use or read, such as a button, a field or a label. A host can
  only read the elements that the application describes to the system. Some windows have none, because the
  application draws its own controls.
- **Selector**: the description of an element by its role and its name, for example, such as the button "Save".
- **Statement**: a condition in words, such as "A document number is shown". The model judges it.
- **Exact check**: a condition that Dagu decides itself, from the elements of a window. It needs no model, like the
  fixed check of a browser step.
- **Recording**: what an act did, or where an extract found its values. A step can replay it without a model.
- **Replay cache**: the place where a host keeps the recordings of a step.
- **Miss**: a replay does not find the element or the screen that it needs.
- **Timeline**: the list of what the step did, which the page of the run shows.
- **Worker**: a Dagu process that runs steps on another host.

## What a step can touch

A step works on the main display, with all the rights of the user who is signed in. It can use the pointer and
the keyboard, move windows and resize them. These settings and rules limit it:

| To control | Use |
| --- | --- |
| Which windows the step can operate | A `launch` as the first operation. See [Applications the step works in](#applications-the-step-works-in). |
| Which applications it never operates | [Protected windows](#windows-a-step-never-operates) |
| Which buttons it never presses | [`refuse`](#buttons-a-step-never-presses) |
| How much one act can do | [`max_actions` and `timeout`](#limits-of-an-act) |
| When it takes the pointer and the keyboard | [`idle`](#waiting-until-the-person-pauses) and [`screen`](#asking-the-person-first) |
| What needs the consent of a person | An [`ask`](#asking-a-question) before the operation |
| Whether a model decides anything | [`ai: never`](#how-much-ai-decides) |
| Which values the model can see | [Variables and secrets](#variables-and-secrets) |

An action that a rule below forbids fails before anything reaches the desktop. The model gets the reason and can
try another way. In a replay, the action is a miss.

### Applications the step works in

A step works in these applications:

- each application that it launches
- the application that the previous computer step of the run worked in
- the application in which an exact check holds, or a replay finds an element

Once the step works in an application, these rules hold for all windows that are not
[protected](#windows-a-step-never-operates):

| Window | Can the step operate it? |
| --- | --- |
| A window of an application that the step works in | Yes |
| A window of another application that opened after the step began, such as a page that a link opened | Yes |
| A window of another application that was open when the step began | No. It belongs to the person. |

When such a window of the person comes to the front while nobody uses the desktop, the step brings its own
application back.

Until the step works in an application, it can operate every window that is not protected. So let a step begin
with a `launch`. A `launch` by name also brings an application to the front that is already open.

### Windows a step never operates

A step never operates or maximizes these windows, even when an instruction says so:

| Window | How Dagu knows it |
| --- | --- |
| The windows of Dagu itself and of the programs that started it, such as a terminal | Without a setting |
| The windows of a protected application | `DAGU_DESKTOP_PROTECTED_APPS`: the names of the programs, separated by commas. Upper and lower case make no difference. |
| A window with a protected title | `DAGU_DESKTOP_PROTECTED_TITLES`: titles, separated by commas. Each matches as in a [`window` check](#exact-checks). |

Both settings are environment variables of the Dagu process:

- Protect the application from which a person starts the automation. Dagu cannot find it by itself when a service
  manager starts Dagu, as on macOS.
- Protect the title of a page in a browser when a click on the page could start the automation again.

Every window that an action reaches counts: the one under the pointer, each one that a drag crosses, and for keys
the one with the keyboard focus.

On Windows, a step also cannot operate an application that runs with higher rights than Dagu, for example as
administrator, or whose rights Dagu cannot read. It can still take screenshots of the application. To operate it,
start the application without these rights, or give Dagu the same rights.

### Buttons a step never presses

`refuse` lists words. The step never presses an element whose name has one of them, whether the model or a replay
tries it:

```yaml
with:
  refuse: [Save, Submit]
  do:
    - act: Fill in the order form without saving it
```

| Case | Rule |
| --- | --- |
| Press | The step does not click the element or anything in it, does not begin a drag on it, and does not choose it as an option. |
| Enter key | The step does not press Enter while the window in front has a button with such a name, because Enter can press the default button of a window. This includes a line break in typed text. |
| Word in Latin letters | It matches a whole word, in upper or lower case. `Save` does not match `Unsaved`. |
| Any other word | It matches anywhere in the name. |

This is not a read-only mode. The step still types into fields and presses other keys. It also cannot know what a
click hits in a window without elements.

## A person at the desktop

A person can use the desktop while a step runs. This is what the person notices:

- The step does not use the pointer or the keyboard while the person does. With `screen: ask`, it first asks to use
  them.
- A frame or a square with the name of the step [marks](#marks) each place where the step acts.
- When the step takes the desktop, the pointer moves, windows come to the front, and a window can be
  [maximized](#window-size).
- The display and the system stay awake while a step holds the desktop.
- An application that the step launched stays open after the step.

### When a step takes the desktop

An operation takes the desktop when it needs the pointer, the keyboard or the window in front. It then waits for
the person, and for [other steps](#steps-that-share-a-desktop).

| Operation | Does it take the desktop? |
| --- | --- |
| `launch`, `screenshot` | Yes |
| `act` by the model | Only from the first action that needs the desktop. See below. |
| `act` by a replay | Yes, except for an element that [acts itself](#direct-input) |
| `extract` | Only when the model reads the screen |
| `expect`, `when` | Only for a statement |
| `outline`, `wait`, `ask` | No |

An operation without the desktop works beside the person. It reads the window of its application where this
window is, also behind other windows. It never reads a window of another application that the person has in front.
When the step works in no application, or the window of its application is closed or minimized, the operation does
take the desktop.

An act by the model begins without the desktop when its application has an open window with elements. Otherwise, it
takes the desktop at once. Without the desktop, the act can do the following:

| System | What the act does beside the person |
| --- | --- |
| All | In [`generic` mode](#mode), it presses a button or sets the value of a field, when the element can do this itself. |
| macOS | In every mode, it also clicks and double-clicks in its window, sets the focus, types, and presses keys without the command key. |

For any other action, the act takes the desktop, brings its window to the front, and keeps the desktop until it
ends.

### Waiting until the person pauses

Before a step takes the desktop, it waits until nobody has used the pointer or the keyboard for the time in
`idle`, which is 5 seconds by default. The input of computer steps does not count.

The person can also use the desktop while the model decides, or in the middle of a replay. The step then waits
again. After the wait:

- A replay brings its application back and goes on.
- An act by the model runs the actions only when their window still looks as the model saw it and has the same
  focus. Otherwise the step skips them, brings its application back, and shows the model the new screen. Skipped
  actions do not count for `max_actions`.

These rules also apply:

- The step never maximizes a window that the person left in front.
- The wait does not count for the `timeout` of the operation. After one hour of waiting, the operation fails.
- `idle: 0` turns off the waiting. The step still skips actions when their window has changed.
- In a Remote Desktop session on Windows, the step does not wait unless `idle` is set, since the connection itself
  looks like a person.

### Asking the person first

With `screen: ask`, the step takes the desktop only after a person allows it. The first operation that needs the
desktop puts the step in the status `waiting`. The page of the run then asks to use the screen.

| Answer | Effect |
| --- | --- |
| Allow | The step goes on with this operation. The answer holds for the rest of this attempt of the step. |
| Refuse | The step fails. |
| None for 24 hours | The step can no longer go on. The rules are those of an [`ask`](#late-answers). |

While the step waits, it holds no desktop and no application, and it takes no screenshot.

An act by the model can already have done a part of its work beside the person. It then goes on from there. Any
other operation that already used an element cannot begin again. It takes the desktop without the question, as
soon as the person pauses.

The API has the question as a permission with the name `computer.screen`.

### Marks

A mark shows the person where the step acts, just before each action. It is a frame around the element, or a
square around the point of a click. Its label has the name of the step and the action, but never the text that
the step types.

- The color depends on the name of the step. A mark stays until the next one, for at most two seconds.
- A mark does not take the focus or stop a click. It is in no screenshot of the step.
- Marks work on macOS, and on 64-bit Windows 10 version 2004 or later.
- By default, a step shows marks, except in a Remote Desktop session on Windows. `marks: true` or `marks: false`
  changes this.

When the host cannot draw the marks, the step runs without them. With `marks: true`, its log says so.

## Actions and keys

### `computer.run`

`computer.run` runs a list of operations on one desktop. Only `do` is required:

| Key | Meaning |
| --- | --- |
| `do` | The list of [operations](#operations) |
| `llm`, `mode` | The [model](#model) and how an act talks to it |
| `ai` | [How much the model decides](#how-much-ai-decides): `on_miss` (default), `every_run` or `never` |
| `cache` | An older key. `false` means `ai: every_run`. It cannot be used beside `ai`. |
| `variables`, `visible` | [Values for the words of an act](#variables-and-secrets) |
| `max_actions` | The [most actions of one act](#limits-of-an-act). The default is 50. |
| `on_confirmation` | What happens when the model provider wants a person to [confirm an action](#limits-of-an-act): `fail` (default) or `allow` |
| `find_within` | How long a replay looks for an element or a screen. The default is `10s`, and `0` looks once. |
| `input` | How a replay operates an element: `screen` (default) or [`direct`](#direct-input) |
| `max_rows` | The most rows that an `extract` reads from a table without the model. The default is 10000. |
| `handle` | [Screens that come up sometimes](#screens-that-come-up-sometimes), with the steps that close them |
| `refuse` | [Buttons that the step never presses](#buttons-a-step-never-presses) |
| `idle` | How long the person must [pause](#waiting-until-the-person-pauses). The default is `5s`. |
| `screen` | When the step takes the desktop: `when_away` (default), after a pause of the person, or [`ask`](#asking-the-person-first) |
| `marks` | Whether the step [shows where it acts](#marks) |
| `maximize` | Whether the step [maximizes windows](#window-size). The default is `true`. |
| `screenshots` | [Which screenshots the run keeps](#saved-screenshots). The default is `on_failure`. |

### `computer.extract`

`computer.extract` reads values from the screen. It works as `computer.run` with one `extract` operation.
`instruction` and `schema` are required. `timeout`, `mode`, `screenshots` and `llm` are optional.

```yaml
steps:
  - id: balance
    action: computer.extract
    with:
      instruction: The account balance in the banking application
      schema:
        type: object
        properties:
          balance: { type: number }
          currency: { type: string }
```

## Operations

Each entry of `do` has exactly one of these operations:

| Operation | Value | Effect |
| --- | --- | --- |
| `launch` | A program, or `{command, args}` | [Starts an application](#launching-an-application). |
| `act` | An instruction, or an object with the [keys of an act](#acts) | Completes a task that is described in words. |
| `extract` | An object with the [keys of an extract](#extracts-and-outputs) | Reads values from the screen into outputs. |
| `expect` | A [condition](#conditions) | Fails the step, with the reason, when the condition does not hold. |
| `wait` | A duration, such as `2s` | Pauses. |
| `screenshot` | A name of letters, digits, `.`, `_` and `-` | Saves a [screenshot](#saved-screenshots) with this name. |
| `outline` | The name of an output | Publishes [the window as text](#outline). |
| `ask` | `{prompt, as, timeout}` | [Asks a person](#asking-a-question) and waits for the answer. |

An entry can also have these keys:

| Key | Meaning |
| --- | --- |
| `when` | A [condition](#conditions). The step skips the operation when it does not hold. |
| `timeout` | The most time for the operation. The default is `5m`. |

### Launching an application

`launch` starts a program in the working directory of the step, without a shell. A path with spaces needs no
quotes. Arguments go in `args`. On macOS, use `open`:

```yaml
- launch: {command: open, args: [-a, TextEdit]}
- expect: {window: Untitled, within: 20s}
```

The step fails when the program cannot start. It does not wait for the program to end. It waits up to 5 seconds, or
for a shorter `timeout`, until the window is in front. Then it goes on, also without a window. So for a slow
application, add an `expect` that waits for the window.

### Outline

An outline describes a window as text, without a model and without a screenshot. Use it to find the names for
[selectors](#selectors). It has one line for the window and one for each element:

```text
window "Invoice entry" app="ERP"
  text_field label="Customer" id="customer"
  group "Payment" id="paymentGroup"
    combo_box "Method" value="Card" id="methodBox"
    button "Save" id="saveButton" disabled
```

- The outline shows the first 400 elements, and says so when there are more.
- The values of declared secrets are masked.
- Once the step works in an application, the outline never reads the window of another one. It fails instead.
- The name of the output begins with a letter. It can have letters, digits and `_`.

### Asking a question

`ask` stops the step until a person answers:

```yaml
- ask:
    prompt: Enter the code that was sent to the phone of the clerk
    as: otp
    timeout: 15m
  when: {text: Verification code, within: 10s}
- act: Type %otp% into the verification code field and continue
  when: {text: Verification code}
```

The step gets the status `waiting`. A person answers in the web UI or through the REST API.

| Answer | Effect |
| --- | --- |
| A text | The step goes on after the `ask`, on the same host. Later operations can use the answer as `%otp%`. Outputs from before the question are kept. |
| A rejection | The step fails. |

- The desktop stays as it is. Other computer steps can use it during the wait.
- The model sees only `%otp%`, never the answer. It can type the answer, but it cannot decide by it.
- The run keeps the answer in its history. Do not ask for a long-term password.
- The name in `as` cannot be the name of a variable or of an earlier `ask`.
- Each run has its own question, also when parallel child runs have the same step.

#### Late answers

`timeout` is one hour by default. The API shows the end of this time as `expiresAt`. A later answer has one of
these effects:

| Where the step waits | Effect of a late answer |
| --- | --- |
| On the host of the server, or in a run that still runs other steps | The answer is refused with the status 409. The step keeps waiting. |
| On a worker, in a run that waits | The step fails. |

A person can restart the session of a step that keeps waiting. The step then runs again from its first operation.

## Conditions

`expect` and `when` take a condition in one of these forms:

| Form | Holds when | Decided by |
| --- | --- | --- |
| A text, or `{statement: ...}` | The statement is true for the screen. | The model, from a screenshot |
| `{text: ...}` | The name or the value of a visible element contains the text. | Dagu, from the elements |
| `{element: ...}` | Exactly one visible element matches the [selector](#selectors). | Dagu, from the elements |
| `{window: ...}` | The title of the window contains the text. `*` stands for any characters. | Dagu, from the title |
| `{value: ..., equals: ...}` | The two texts are the same. | Dagu, without the screen |
| `{value: ..., not_equals: ...}` | The two texts differ. | Dagu, without the screen |

`text`, `element` and `window` are exact checks. They give the same result in every run and use no tokens.
A statement is a request to the model, and its result can vary.

### Waiting for a condition

`within` says how long the step looks for the condition:

| Condition | Without `within` | With `within` |
| --- | --- | --- |
| Statement | The model judges it once. | The model judges it again every few seconds. |
| Exact check in `expect` | The step looks until the `timeout` of the operation. | The step looks for this time. |
| Exact check in `when` | The step looks for 2 seconds. | The step looks for this time. |
| `value` | Dagu decides at once. | `within` is not valid. |

### Exact checks

- **Window.** The check reads a window of the application that the selector names with `app`, or else of the one
  that the step works in. Without such an application, it reads the window in front.
- **No elements.** The check does not hold for a window without elements. Use a statement there.
- **Dialogs.** When the check fails while a dialog is open, the error names the dialog.
- **Systems.** Exact checks need macOS, 64-bit Windows or Linux. On other hosts, the step fails at the first one.

### Checks of a value

A check with `value` is for a part of the task that only some runs need. Here, the act runs only when the run has
a second contact:

```yaml
with:
  variables:
    contact: ${params.SECOND_CONTACT}
  do:
    - act: Enter %contact% as the second contact
      when: {value: "%contact%", not_equals: ""}
```

### Variables in conditions

In an exact check and in a check of a value, Dagu replaces `%name%` with the value of the variable. The
exceptions are `id` and `app` of a selector. In a statement, the model gets `%name%` as it is written.

A check fails when the `ask` that sets its variable was skipped. An exact check also fails when the variable is
empty.

## Model

The model comes from the `llm` block of the DAG. `with.llm` replaces this block entirely for one step.
[Spec 059](059-chat-completion.md#model) defines the providers and the
[rules for API keys](059-chat-completion.md#api-key). A computer step cannot use a model connection. The model must
accept images and call tools.

A step needs a model when at least one of its operations can ask it:

- an `act` or an `extract`, unless its `ai` is `never`
- an `expect` or a `when` with a statement

Without a model, such a step fails validation. Any other step needs no `llm`.

### Mode

`mode` chooses how an act talks to the model:

| `mode` | Meaning |
| --- | --- |
| `auto` | The default. Uses the computer-use tool of the provider when `anthropic`, `openai` or `gemini` has one for the model. Otherwise, it works as `generic`. |
| `native` | Always uses the tool of the provider. A provider without one fails validation, and a model without one fails the step. |
| `generic` | Works with any model that accepts images and calls tools. |

### Several models

When `llm` lists several models, an act changes to the next model only when a model fails before the first
action. So no model gets a half-finished task. An `extract` or a statement tries the models in order in every
request.

When the answer to an `extract` or a statement has the wrong form, the same model gets one chance to correct it.
The log shows the wrong answer and the reason. If the second answer is also wrong, the next model gets the
request. The tokens of all these requests count.

### What the model receives

| Request | Data |
| --- | --- |
| Each turn of an `act` | The instruction, a screenshot, the results of the last actions, the names of the variables, and the values of those in `visible` |
| `extract` | The instruction, the schema, a screenshot, and up to 400 elements of the window with their names and values |
| Statement | The statement and a screenshot |

- **Generic mode.** A turn also has up to 80 elements of the window. When these are all of them, the turn has no
  screenshot, unless the model asks for one.
- **Masks.** Declared secrets with four or more characters are masked in the elements. In the values of the
  elements of a turn, the values of variables appear as `%name%`. In their names and other texts, only declared
  secrets are masked. Screenshots are not masked, and neither are other values in the elements of an `extract`.
- **Nothing is sent** by a replay, an exact check, a check of a value, an outline, or an `extract` that reads
  without the model.

[Screenshots](#what-a-screenshot-shows) tells which windows the model can see.

### Variables and secrets

`variables` gives names to values. A name has letters, digits and `_`, and does not begin with a digit. An act uses
a value as `%name%`, and in the same way the answer to an earlier `ask`. Any other name in an act fails validation.

- **What the model sees.** In an act, the model sees only `%name%`. When it types this text, the step types the
  value.
- **`visible`.** This list names the variables whose values the model can see. The model needs the value to find
  or choose it on the screen, for example an item of a list. Never list a secret.
- **Fields that show their text.** A value in such a field appears in later screenshots. These go to the model,
  and the run can keep them.

To protect secrets, the step checks its texts before it touches the desktop. It fails in these cases:

| Text | Fails when it contains |
| --- | --- |
| An act, an `extract`, an `ask` or a statement | The value of a declared secret with four or more characters |
| The value of a variable in `visible` | The value of any declared secret |

Declared secrets, and answers to an `ask`, are masked in the log, the timeline and the errors when they have four
or more characters.

## Acts

An act has these keys. A text alone is the `instruction`:

| Key | Meaning |
| --- | --- |
| `instruction` | Required. The task, in words. |
| `ai`, `cache`, `max_actions`, `find_within`, `input`, `maximize` | Replace the [key of the step](#computerrun) with the same name for this act. |
| `recorded` | [Pinned steps](#pinned-steps), which the act runs first |

An act by the model works in turns:

1. The step shows the model the screen.
2. The model answers with actions, such as clicks and typing. The step runs them in order. When one fails, the
   step skips the rest of the turn.
3. The step waits until the screen stops changing, and shows the model the result.
4. The act ends when the model has seen the last result and reports that the task is done.

In `generic` mode, these rules also apply:

- When the model types into a field that it chose from the elements, the step checks the field afterwards. If the
  field shows another text, the action fails, so the rest of the turn cannot save the wrong value. A field that
  hides its text, such as a password field, is not checked.
- The model is told not to save when a dialog asks about it, unless the instruction says to save.

### Limits of an act

`max_actions` is the most actions of one act. A turn that would go over it does not run. The model is told how
many actions are left, and can send a smaller turn or report that the task is done.

An act fails in these cases:

| Case | Error |
| --- | --- |
| The model reports that it cannot do the task. | `the model could not complete the task: ...` |
| The model answers three times in a row without an action or a report. Dagu reminds it each time. | `the model stopped without reporting the task done: ...` |
| The model repeats earlier actions in three turns while the screen stays the same. | `the model kept acting for 4 rounds without changing the screen` |
| The model acts again after the last action was used. | `the task needed more than max_actions (50) actions` |
| Two turns in a row have more actions than are left. | `the model kept sending batches larger than the actions left (max_actions 50)` |
| The provider wants a person to confirm an action, and `on_confirmation` is `fail`. | `the model provider asks a person to confirm the next actions (...); ...` |
| The time is over. | `act did not finish within 5m0s` |

With `on_confirmation: allow`, the step runs such actions and tells the provider that they are approved. To let a
person decide, put an `ask` before the act.

## Extracts and outputs

An extract has these keys:

| Key | Meaning |
| --- | --- |
| `instruction` | Required. What to read, in words. |
| `schema` | Required. A JSON Schema with `type: object`. |
| `ai`, `max_rows`, `maximize` | Replace the [key of the step](#computerrun) with the same name for this extract. |
| `fields` | [Pinned fields](#pinned-fields), which the step reads without the model |

Each top-level property of the schema becomes an output of the step, such as
`${steps.post.outputs.document_number}`. Dagu knows these names when the DAG loads. A value that the schema does
not list is dropped.

Two operations of a step cannot publish the same output. This fails validation, also for an `outline`. A step
that succeeds with outputs prints them as one JSON object on its standard output.

### Reading without the model

When the model reads a value from an element, the step records the element. Later runs read the same element
without the model:

| Field in the schema | What the step records |
| --- | --- |
| `string`, `number`, `integer` | The one element that shows the value |
| `boolean` | The state of a checkbox |
| An array of objects with simple values | A table or a list. The step finds its columns by their headers, and reads up to `max_rows` rows. |
| Any other object or array | Nothing. The model reads the whole extract in every run. |

- The step records nothing for a value that two elements show, or that the model read only from the picture.
- A number is read without grouping and currency symbols.
- When one field is a miss, the model reads the whole extract again. With `ai: never`, the step fails and names
  the field.

## How much AI decides

`ai` applies to the acts and extracts of a step. An `act` or an `extract` can have its own:

| `ai` | `act` | `extract` |
| --- | --- | --- |
| `on_miss` | The default. Replays the recording. On a miss, the model takes over and repairs the recording. | Reads the recorded elements. On a miss, the model reads again. |
| `every_run` | The model decides in every run. | The model reads in every run. |
| `never` | Replays the recording. A miss fails the step. | Reads the recorded elements. A miss fails the step. |

With `never`:

- An act or an extract sends nothing to a model, so no screenshot leaves the host.
- The turns before a miss have already run. The desktop stays as it is.
- The recording is kept, so a later run with `on_miss` can repair it.
- A step with `ai: never` cannot have a statement, and an extract with `ai: never` cannot have a field that only
  the model can read. Both fail validation.

Use `on_miss` until the step succeeds once. Then use `never` for runs that must not improvise. Use `every_run`
for an act that must not be repeated without a look at the screen.

## Replay

### When an act is replayed

The step replays an act without the model when all of this is true:

- The recording is on this host. A host keeps recordings only when the whole step succeeds.
- The namespace, the DAG, the step, the position of the act in `do` and the `instruction` are the same.
- `ai` is not `every_run`.
- The recording fits the values of the variables.

An act that was replayed to the end has the status `cache-hit` in the timeline.

### Recordings and variables

A recording has `%name%` in place of the value of a variable or an answer, both in typed text and in the name of
an element. So one recording works for every value, and it never stores what the step typed for `%name%`. A value
of one character is replaced in the name of an element only when the variable is in `visible`.

An instruction with the value itself, such as `Post invoice ${params.INVOICE_ID}`, is a different instruction for
each value. Each then needs its own recording.

An act can name a variable that its actions did not use, for example because the field already showed the value.
The recording then works only for the same value. For another value, the model does the act again, or with `never`
the act fails:

```text
its recording does nothing with %item%, so it fits only the value %item% had when it was recorded
```

So name only the variables that the actions of an act need.

### How a replay finds its place

A replay repeats a turn by its elements when it can, and otherwise by the look of the window:

| | By elements | By the look of the window |
| --- | --- | --- |
| Used when | Each click of the turn landed on an element with a name or an ID. | Any other turn |
| What must match | The same element, in the same application | A window of the same size that looks the same, as a whole and around each click |
| What can change | The place and the title of the window, and the other data in it | The place of the window, and the screen outside of it |
| Event in the timeline | `via: element` | `via: screen` |

- The step looks for the element or the window for the time in `find_within`. Then it is a miss.
- When the window of the application is not in front, the replay brings it to the front.
- An open dialog of the application can block the window. The replay then stops with a miss that quotes the
  dialog, unless a [handler](#screens-that-come-up-sometimes) closes it.
- After the last turn, a replay by elements checks that the application is in front, and that the elements which
  the act used last are still there. It checks up to three of them. Any other replay checks that the window looks
  as it did at the end of the recording.

A turn that was recorded on the [whole screen](#what-a-screenshot-shows) cannot be replayed by its look when the
step now sees only the windows of its applications. The model then does the act again.

### When a replay stops

With `on_miss`, the model goes on from the current screen. It is told what the replay already did, and why the
replay stopped. It does only the rest, or nothing when the task is already done. The act then has the status
`healed`.

With `never`, the act fails. The error names the turn and the reason, for example:

```text
button "Save" was not found within 10s at turn 2 of 5: 3 elements match
```

A replay follows the current settings of the step. It stops before a turn that would go over `max_actions`, and
before one that the provider wanted to have confirmed, unless `on_confirmation` is `allow`. Replayed actions
count for `max_actions`.

### When recordings change

| What happens | Effect on the recordings |
| --- | --- |
| The step succeeds. | New recordings replace the old ones. For a healed act, the new one has the replayed turns and the new actions. |
| An operation fails after a replay. | The host drops the recordings that this step replayed, because one may have done the wrong thing. The next run asks the model. |
| The step fails for a reason that says nothing about them: a miss with `never`, a model that cannot be reached, a failed screenshot, `launch` or `ask`, a person who keeps using the desktop, or a stopped run | The host keeps them as they were. |
| [`dagu computer cache clear`](#dagu-computer-cache), or `dagu rm --history` for the DAG | The host deletes them. |

### Direct input

By default, a replay uses the pointer and the keyboard. With `input: direct`, an element acts itself. The pointer
does not move, and the window can stay behind others:

| Action in the recording | With `input: direct` |
| --- | --- |
| Click on a `button`, `menu_item`, `link` or `other` | Presses it. |
| Click on a `checkbox` | Changes its state. |
| Click on a `radio`, `list_item`, `tab` or `cell` | Selects it. |
| Click on a `combo_box` | Opens it. |
| Click on a `text_field` | Sets the focus. |
| Typing into a field | Sets the whole value at once, when the recording showed that this gives the same text. |
| Any other action | Uses the pointer or the keyboard. |

- Setting the focus still takes the desktop, and choosing an item of a list can take it.
- An element that cannot act itself gets the pointer and the keyboard as usual.
- An application that waits for single keys or for the pointer does not notice a direct action. So `screen` is
  the default.
- The setting is only for replays and [pinned steps](#pinned-steps). A click that the model itself made through
  the element is always replayed in this way.

## Pinned steps

A recording stays on its host. Pinned steps are written into the DAG, so they work on every host, also in its
first run. An act has them in `recorded`, for each system:

```yaml
- act:
    instruction: Log in as clerk with password %password%
    recorded:
      windows:
        - type: {into: {role: text_field, name: User}, text: clerk}
        - type: {into: {role: text_field, name: Password}, text: "%password%"}
        - click: {role: button, name: Log in}
      macos:
        - type: {into: {role: text_field, name: User}, text: clerk}
        - type: {into: {role: text_field, name: Password}, text: "%password%"}
        - key: return
- expect: {window: ERP main menu}
```

The systems are `windows`, `macos` and `linux`. Each has its own steps, because an application describes its
elements differently on each system. A host ignores the steps of other systems.

Each step is one of these:

| Step | Effect |
| --- | --- |
| `click`, `double_click`, `right_click` | Clicks the center of the element that the [selector](#selectors) names. |
| `check`, `uncheck` | Sets a checkbox, and checks the result. Does nothing when the checkbox already has the state. |
| `type: {into, text}` | Types a text into a field. The text can have `%name%`. |
| `key` | Presses keys together, such as `ctrl+s`. A selector in `focus`, beside `key`, gets the focus first. |
| `choose: {from, option}` | Sets a combo box to the option with this text. Does nothing when it already shows the option. Never presses Enter. |
| `scroll: {on, dy}` | Scrolls an element by this many steps of a mouse wheel. A positive number scrolls down. |
| `wait` | Pauses for a time, such as `1s`. |

- Pinned steps replace the recording of the host for this act. With `ai: every_run`, they do not run.
- Each step looks for its element for the time in `find_within`. `input: direct` also applies.
- When all steps run, the act is complete without a model. Dagu does not check the screen afterwards, so add an
  `expect`.
- On a miss, `on_miss` lets the model finish the act, and `never` fails and names the step. A host that cannot
  read elements always has a miss.

[`dagu computer cache show`](#dagu-computer-cache) prints the recordings of a host as pinned steps, ready to copy.

### Pinned fields

An extract has pinned fields in `fields`. Each output gets a selector, or for a table a `container` and the
header of each column:

```yaml
- extract:
    instruction: The customer and the open orders
    schema:
      type: object
      properties:
        phone: { type: string }
        orders:
          type: array
          items:
            type: object
            properties:
              number: { type: string }
              total: { type: number }
    fields:
      windows:
        phone: {role: text_field, near: {label: Phone, side: right}}
        orders:
          container: {role: list, name: Orders}
          columns: {number: Order No., total: Amount}
```

A pinned field replaces what the host recorded for it. A field without a pin uses the recording.

## Screens that come up sometimes

Some screens appear only in some runs, such as a question about unsaved data. `handle` lists such screens with
the pinned steps that close them:

```yaml
with:
  handle:
    - name: Discard confirmation
      when: {text: "Discard the entered data?"}
      recorded:
        windows:
          - click: {role: button, name: Discard}
        macos:
          - click: {role: button, name: Discard}
  do:
    - act: Press Reset
    - expect: {element: {role: text_field, name: Customer}, within: 10s}
```

`when` is an exact check without `within`. `name` is optional, and the log shows it.

- The step looks for these screens before each action of a replay, while it waits for an element, a check or a
  screen, and before the model looks or acts.
- The first entry that matches runs its steps. The operation then goes on where it was.
- `%name%` in an entry can only be one of `variables`.
- An entry without steps for the system of the host has no effect.
- The step fails when it needs the same entry more than 20 times. So write a check that matches only this screen.

## Screenshots

### What a screenshot shows

A step takes screenshots of the main display only.

| When | What the screenshot shows |
| --- | --- |
| The step [works in an application](#applications-the-step-works-in). | The windows of its applications, with their menus and dialogs, and an application in front that the step can operate. Everything else is black. |
| The step works in no application, or its windows cannot be captured. | The whole main display, with everything that the person has open there |

The timeline says which of the two the step captures, and why, each time this changes.

On a screenshot of windows, the model cannot act on the black parts. When another application covers a window, the
step brings the window to the front before it clicks there.

### Saved screenshots

A DAG with a computer step stores artifacts, unless it sets `artifacts.enabled: false`. The run then keeps the
screenshots as PNG files in the folder `computer/<step id>/` of its artifacts. They are at most 1920 pixels long
or wide, and they are not masked.

| `screenshots` | What the run keeps |
| --- | --- |
| `on_failure` | The default. The screen when the step fails |
| `final` | The screen when the step fails or ends |
| `each` | The screen after every operation except `outline`, `ask` and skipped ones, and as for `final` |
| `never` | Only the screenshots of `screenshot` operations |

- A step that fails takes no screenshot while another step holds the desktop, or before a person has allowed it
  with `screen: ask`.
- Without artifacts, a `screenshot` operation fails.
- In a `foreach`, all items use the same folder. The timeline of each item names its own screenshots.

## Window size

A step maximizes the window in front before it shows it to the model, takes a screenshot, or compares it with a
recording. So an application has the same size in every run. On macOS, the window fills the space between the menu
bar and the Dock, and does not become full screen.

- `maximize: false` turns this off. An act and an extract can have their own `maximize`.
- Each window is maximized once. When a person makes it smaller, it stays so.
- A window on another display moves to the main display.
- Dialogs, and windows with a fixed size, stay as they are. So do the windows that the step cannot operate.
- An operation [without the desktop](#when-a-step-takes-the-desktop) changes no window.

The log names each window that the step maximized.

## Steps that share a desktop

One computer step at a time holds the desktop of a user. This is true for all Dagu processes of the user on the
host. A step that needs the desktop waits until the other step releases it. On Linux, each X display is a desktop
of its own.

A step holds the desktop only during the operations that [need it](#when-a-step-takes-the-desktop). So steps in
different applications can run at the same time. Two steps in the same application take turns: a step holds the
application until it ends or works in another one. An `ask` holds neither.

### Actions without a confirmation

When an element acts itself, the application can fail to answer. The action may still have happened. If the step
fails after this, its error names the element:

```text
The application did not confirm the action on button "Post", which may have taken effect, so the step is not
retried; check the application before running it again
```

Dagu does not repeat such a step, because the action could then happen twice. `retry_policy` and `repeat_policy`
of the step have no effect, and neither has `retry_policy` of the DAG. In a child run, the same is true for the
step that started it. After a look at the application, a person can still retry the step.

## Elements

Dagu reads the elements of a window from the accessibility interface of the system. An element has these fields:

| Field | Meaning |
| --- | --- |
| `role` | What kind of element it is: `button`, `text_field`, `text`, `checkbox`, `radio`, `combo_box`, `list_item`, `menu_item`, `tab`, `link`, `cell`, `list`, `group`, `window` or `other`. `list` also stands for a table or a tree. |
| `name` | The name, which is often the text on it |
| `id` | The ID that the application gives it |
| `value` | What it holds, such as the text of a field. A password field has none. |
| `label` | The label that belongs to it |

A window of an application that draws its own controls has no elements. For such a window, use acts and
statements.

### Selectors

A selector names one element. It has a `role` and at least one of `name`, `id` and `near`:

```yaml
- expect:
    element: {role: button, name: Save, in: {role: group, name: Payment}, enabled: true}
```

| Key | Meaning |
| --- | --- |
| `role` | Required. One of the roles above |
| `name` | The whole name. `*` stands for any characters. |
| `id` | The ID, exactly as written |
| `near` | `{label, side}`: the element that the application connects to this label, or else the nearest one on this side of it. `side` is `right`, `below`, `left` or `above`. |
| `in` | A selector for the element that contains it, such as a group. It must match exactly one element. |
| `enabled` | `true` for an element that takes input, `false` for one that is grayed out |
| `nth` | Which one of several matches, from 0, in the order of reading |
| `app` | The application: the name of its program without the extension, or on Linux the class of the window. Upper and lower case make no difference. |
| `window` | A text in the title of the window. `*` stands for any characters. |

- When several elements still match, the selector matches none. Dagu never guesses.
- With both `id` and `name`, the ID decides. The name only chooses between elements with the same ID.
- In names, labels, titles and the texts of a check, a full-width character is the same as a half-width one, and
  several spaces are the same as one. A colon at the end of a label makes no difference.

## Host requirements

A computer step runs on macOS, Windows or Linux. On any other system, it fails. In a deployment with workers, send
the DAG to a suitable host with `worker_selector`.

| System | What the host needs |
| --- | --- |
| macOS | The permissions Screen Recording and Accessibility, for the application that starts Dagu or for the `dagu` program itself |
| Windows | Dagu in the session of a signed-in user, not as a service. A Remote Desktop session must stay connected. Elements need 64-bit Windows. |
| Linux | An X display in `DISPLAY`, with a window manager. The display can be virtual, so one host can have several desktops, each with its own worker. Elements need `at-spi2-core`, and one D-Bus session for Dagu and the applications. |

- **Wayland.** A step cannot use a Wayland session.
- **Direct input on Linux.** Only setting the text of a GTK field works without the pointer and the keyboard.
- **Typing on macOS.** While the keyboard is set to an input method such as Japanese, the step changes to a Latin
  keyboard for its typing, and back afterwards. Typing fails when no such keyboard is enabled.

### When the desktop is not ready

| When the step begins | What happens |
| --- | --- |
| The screen is locked, nobody is signed in, or another user has the display. | The step waits, at most for its own timeout, or 24 hours without one. |
| Anything else is missing, such as a permission. | The step fails and names what is missing. |

When the screen locks during a step, or a Remote Desktop session disconnects, the next operation that looks at the
screen fails.

On Linux, Dagu does not notice a locked screen, and a missing display fails the step at once.

## Commands

Run these commands on the host of the computer steps, as the same user and in the same session.

### `dagu computer check`

`check` says whether computer steps can run here. It exits with an error when they cannot. On macOS, it also makes
the system ask for the missing permissions.

`--format json` prints `os`, `width`, `height`, `ready` and `problems`. The size is 0 when it is unknown. Each
problem has a `message` and a `code`:

| `code` | Problem |
| --- | --- |
| `unsupported` | The system cannot run computer steps, or the session is a Wayland session. |
| `load_failed` | Dagu could not load what it needs from the system. |
| `no_session`, `service_session` | Dagu does not run in the session of a signed-in user. |
| `other_session` | Another user has the display. |
| `session_disconnected` | The Remote Desktop session has no client. |
| `no_display` | There is no display. |
| `screen_locked` | The screen is locked. |
| `screen_recording`, `accessibility` | The macOS permission is missing. |
| `no_window_manager` | The X display has no window manager. |

### `dagu computer elements`

`elements` lists the elements of the window in front. Use it to write selectors. It does not wait for a computer
step. On macOS, the list and `--match` work without the permission Screen Recording.

| Option | Effect |
| --- | --- |
| `--limit` | The most elements to list. The default is 400. |
| `--at-pointer` | Shows only the element under the pointer. `--after 3s` first gives time to move the pointer. |
| `--watch` | Shows the element under the pointer each time it changes, until the command is stopped or its standard input closes. With `--format json`, each change is one line. |
| `--match` | Shows the elements that a selector matches. The selector is JSON, and `-` reads it from the standard input. The command succeeds only when exactly one element matches. |
| `--format json` | Prints JSON. |

The JSON of an element has the [fields above](#elements). It also has `bounds`, the title of its `window`, its
`path` in the window, `disabled`, `placeholder` for the hint in an empty field, and for a window the `app`. A list
has `window`, `elements`, `count` and `truncated`. The result of `--match` has `window`, `matches` and `count`.

A command that fails exits with 1. With `--format json`, it prints `error`, with a `code` and a `message`.
`--match` also prints the matches. The code is one of `dagu computer check`, or one of these:

| `code` | Meaning |
| --- | --- |
| `invalid_input` | An option or the selector is not valid. |
| `no_elements` | The window has no elements that Dagu can read. |
| `not_found` | No element matches. |
| `ambiguous` | Several elements match. |
| `failed` | Another error |

### `dagu computer watch`

`dagu computer watch <DAG-run ID> <step name>` shows the windows that a running computer step works in. It shows only
the windows of the applications of the step, also when other windows cover them. It sends no input, and it does not
wait for the desktop. `--width` is the width of the widest picture. The default is 1280.

Each change is one line of JSON:

| Field | Meaning |
| --- | --- |
| `width`, `height` | The size of the part of the display that the windows cover |
| `pointerX`, `pointerY` | The position of the pointer in this part. It can be outside. |
| `image` | A JPEG picture in base64. Absent when only the pointer moved. |

The command ends when the step ends or pauses, when its standard input closes, or when it is stopped. It exits with
an error when the step does not work in an application at the start.

### `dagu computer cache`

| Command | Effect |
| --- | --- |
| `dagu computer cache show <DAG>` | Prints the recordings of this host as [pinned steps](#pinned-steps) and pinned fields. |
| `dagu computer cache clear <DAG>` | Deletes the recordings on this host. The next run asks the model again. |

Both take `--step <id>` for one step, and with it `--op <n>` for one operation. The first operation in `do` is 1.
Both act on the DAG in the namespace that `--namespace` names. For a
[library DAG](102-namespaces.md#runs-of-library-dags), give the path of its file. On the host of a worker,
`--namespace` also takes a namespace that only the runs there know (see [Workers](102-namespaces.md#workers)).

`show` prints the newest recording of an operation first. When an act has an action without a pinned form, `show`
names the action and the reason in place of steps, because steps with a gap would not do the task. When an act did
not [use a variable](#recordings-and-variables) that its instruction names, a comment says so. Pinned, such steps
would leave the field as it is.

`show --format json` prints `operations`. Each has these fields:

| Field | Meaning |
| --- | --- |
| `step`, `op`, `kind` | The step, the position in `do`, and `act` or `extract` |
| `system`, `saved_at` | The system and the time of the recording |
| `recorded`, `fields` | The pinned steps or the pinned fields |
| `assumes` | The variables that the act did not use |
| `assumes_unknown` | `true` for an old recording, which does not say which variables the act used |
| `unpinnable` | In place of `recorded`: the actions without a pinned form, each with `turn`, `action`, `code` and `reason` |

An action has no pinned form in these cases:

| `code` | Action |
| --- | --- |
| `no_element`, `no_field` | A click, a scroll or typing where Dagu could not read an element |
| `edge_click`, `edge_scroll` | A click or a scroll far from the center of the element. A pinned step uses the center. |
| `click`, `click_with_keys` | A click other than a left click, a double-click or a right click, or one with a key held down |
| `scroll` | A scroll to the side, or with a key held down |
| `keys` | Keys that cannot be written as in `ctrl+s` |
| `move`, `drag`, `hold_key`, `button` | Moving the pointer alone, a drag, a key held down, or a mouse button pressed or released alone |
| `unsupported` | Any other action |

## Timeline

The timeline has one event for each operation. The log of the step also lists each action.

| Field | Meaning |
| --- | --- |
| `position` | The place of the operation in `do`, from 1 |
| `status` | `completed`, `failed`, `skipped`, `waiting`, `cache-hit` for a full replay, or `healed` for a replay that the model finished |
| `via` | How the operation ran: `element` or `screen` for a replay, `model`, or `exact` for an exact check, a check of a value or an `outline`. Absent for an operation that decides nothing, such as `launch`. |
| `durationMs`, `tokens` | The time and the tokens that the operation used |

While a step waits, the timeline has an event with the status `waiting`. Its name says why:

| Name | The step waits |
| --- | --- |
| `person` | until the person pauses |
| `desktop` | for another step that holds the desktop |
| `app` | for another step in the same application |
| `screen` | until the desktop can be used, for example after it is unlocked |

An event with the status `running` ends the wait.

## Errors

A DAG with a missing key, an unknown key, or an operation or a condition with several forms fails validation. In a
place such as `do[2]` in an error, the first operation is 0. In the timeline and the commands, it is 1.

These messages need an action of the author or the person at the host:

| Error contains | What to do |
| --- | --- |
| `computer actions need a model for do[0] act` | Set `llm`, or use `ai: never`. |
| `has no native computer use; set mode to "generic"` | Change `mode`. |
| `is judged by AI, which ai: never on the step does not allow` | Use an exact check in place of the statement. |
| `contains the value of secret ERP_PASSWORD, which would be sent to the model` | Put the secret in `variables`, and write `%name%`. |
| `the act cannot run without AI: ...`, `the extract cannot run without AI: ...` | The text after it names the miss. Run the step once with `on_miss`. |
| `a person kept using the desktop for 1h 0m, so the step gave up waiting` | Run the step at another time, or set `idle: 0` on a host without a person. |
| `the step was not let use the screen` | A person refused `screen: ask`. |
| `was open before this step and is not an app it works in` | Launch the application in the step. |
| `runs elevated, so Windows drops input sent to it` | Give the application and Dagu the [same rights](#windows-a-step-never-operates). |
| `the screen was still there after 20 times` | Correct the entry of [`handle`](#screens-that-come-up-sometimes). |
| `desktop automation is supported on macOS, Windows, and Linux only` | Send the DAG to another host. |
