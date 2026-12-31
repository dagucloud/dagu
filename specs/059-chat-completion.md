# Spec 059: Chat Completion Action

A `chat.completion` step sends a prompt to an AI model and returns the answer to the workflow. Dagu calls the
API of the model itself, so the step needs no agent program.

## Scope

This spec defines:

- the keys of a `chat.completion` step, and their defaults in the `llm` block of a DAG
- the messages and the files that the model gets
- which model answers, where its API key comes from, and what happens when it fails
- how the step uses tools
- the result, as text or as named values
- the errors of the step

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| Which DAGs, steps and skills a model can use as tools | [Spec 090](090-agent-tools.md) |
| MCP servers as tools | [Spec 095](095-mcp-servers.md) |
| Model connections, and the key `connection` | [Spec 093](093-model-connections.md) |
| The path of a request on a model connection, and why one is refused | [Spec 094](094-ai-gateway.md) |
| Steps that chat with a person or ask a question | [Spec 114](114-agent-conversations.md) |
| `agent.run`, which gives a task to a coding agent | [Spec 091](091-agent-node.md) |
| DAGs with `type: agent`, in which a model chooses the next step | [Spec 032](032-agent-dag.md) |
| Which steps get a secret | [Spec 103](103-step-secrets.md) |
| The form of the step in the editor | [Spec 090](090-agent-tools.md#ui-contract) |

## Goal

A workflow often needs one answer from a model: a summary, a category, or the total of an invoice. The author
writes the question. Dagu sends it, with files if needed, and gives the answer to the later steps:

```yaml
steps:
  - id: summarize
    action: chat.completion
    with:
      provider: local
      model: local-model
      base_url: http://localhost:8080/v1
      prompt: Summarize the release notes in three sentences.
      files: release-notes.md
    output: SUMMARY

  - id: announce
    depends: [summarize]
    run: ./announce.sh "$SUMMARY"
```

The model sees only what the step gives it. It cannot read other files or run anything, unless the step offers
it [tools](#tool-calling).

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Model provider**: the service that runs a model, such as OpenAI, or a server in your own network. The key
  `provider` names it.
- **Model connection**: a model API and its key, stored in Dagu under a name.
- **Token**: the unit in which a model counts text. A short English word is about one token.
- **Message**: one text of a conversation with a model. Its role tells who wrote it: `system` for general
  instructions, `user` for the side that asks, and `assistant` for the model.
- **Request**: one call of the model API. It sends all messages so far and gets the next answer. A step can
  need several.
- **Tool**: a function that the model can call, such as a DAG or a tool of an MCP server.
- **Child run**: a run of a DAG that a step of another run starts.

## Keys

The step takes these keys in `with`:

| Key | Type | Meaning |
| --- | --- | --- |
| `prompt` | string | The question or the task. The step needs `prompt` or `messages`. See [Messages](#messages). |
| `messages` | list | A conversation, in place of a single prompt. See [Messages](#messages). |
| `system` | string | General instructions, such as the style of the answer. See [Messages](#messages). |
| `files` | string or list | Files that the model reads with the prompt. See [Files](#files). |
| `max_file_chars` | integer | The most text that `files` can hold, in characters. The default is 1,000,000. See [Files](#files). |
| `provider` | string | The model provider. See [Model providers](#model-providers). |
| `connection` | string | A model connection, in place of `provider`, `base_url` and `api_key_name`. See [Spec 093](093-model-connections.md#which-connection-a-chat-step-uses). |
| `model` | string or list | The ID of the model, or a [list of models](#list-of-models) to try. |
| `base_url` | string | The URL of another server that has the API of the provider. See [Model providers](#model-providers). |
| `api_key_name` | string | The name of the variable that holds the API key. See [API key](#api-key). |
| `provider_order` | list | The providers that OpenRouter tries first, in this order, such as `[azure/eu]`. |
| `temperature` | number | How much the answers vary, from 0 to 2. |
| `top_p` | number | Another way to control how much the answers vary, from 0 to 1. |
| `max_tokens` | integer | The longest answer, in tokens. See [Options of a model](#options-of-a-model). |
| `thinking` | map | Lets the model think before it answers. See [Options of a model](#options-of-a-model). |
| `web_search` | map | Lets the model search the web. See [Options of a model](#options-of-a-model). |
| `stream` | boolean | Whether the answer appears while the model writes it. The default is `true`. See [Text result](#text-result). |
| `dags` | list | DAGs that the model can call. See [Tool calling](#tool-calling). |
| `mcp_servers` | list | MCP servers whose tools the model can call. See [Tool calling](#tool-calling). |
| `skills` | list | Skills that the model can read. See [Spec 090](090-agent-tools.md#skills). |
| `max_tool_iterations` | integer | The most requests to a model that can call tools. The default is 10. See [Tool calling](#tool-calling). |
| `max_tools`, `tool_result_max_bytes` | integer | Limits for the tools. See [Spec 090](090-agent-tools.md#limits). |
| `tools` | list | The old form of `dags`. See [Spec 090](090-agent-tools.md#the-old-list-form-of-tools). |
| `chat`, `ask_user` | boolean | Let a person answer the model. See [Spec 114](114-agent-conversations.md#chat-steps). |

In `with`, an unknown key, a value of the wrong type or a number out of range is a validation error. Dagu does
not report an unknown key in an entry of a `model` list.

The step key `output_schema` stands beside `with`. It asks for named values instead of text. See
[Structured output](#structured-output).

**References.** These keys can hold value references, such as `${params.TOPIC}`
([Spec 003](003-value-resolution.md)): `prompt`, the `content` of `messages`, `system`, `files`, `provider`,
`model` and `base_url`. `api_key_name` and `connection` take a plain name.

**Secrets.** Dagu masks the secrets of the run in every message before it sends it. So a prompt cannot give a
secret to the model.

### Defaults for a DAG

The block `llm` of a DAG holds common settings, so that a step can have only a prompt:

```yaml
llm:
  provider: local
  model: local-model
  base_url: http://localhost:8080/v1
  temperature: 0.2
steps:
  - id: summarize
    action: chat.completion
    with:
      prompt: Summarize the plan for this week.
```

The block takes the keys of the table above, except those that belong to a single step: `prompt`, `messages`,
`files`, `max_file_chars`, `mcp_servers`, `chat` and `ask_user`.

The block applies only to a step that has nothing but `prompt` or `messages` in `with`. With any other key
there, even `system`, the step ignores the whole block and must name its model itself. A model connection is
the one exception: [Spec 093](093-model-connections.md#which-connection-a-chat-step-uses) defines when a step
still takes `llm.connection` and `llm.model`.

## Messages

`prompt` is one `user` message. `messages` is a list for a longer conversation. It can show the model how to
answer, for example:

```yaml
steps:
  - id: classify
    action: chat.completion
    with:
      provider: local
      model: local-model
      base_url: http://localhost:8080/v1
      system: Answer with one word.
      messages:
        - role: user
          content: My parcel never came.
        - role: assistant
          content: complaint
        - role: user
          content: Please refund my 12.50.
```

- Each message has a `role`, which is `system`, `user` or `assistant`, and a `content`.
- The model gets the messages in the order of the list.
- `system` becomes the system message, which comes first. A `system` message in `messages` replaces it.
- When a step has both `prompt` and `messages`, only `prompt` counts.

### Messages of earlier steps

A step goes on with the conversation of an earlier `chat.completion` step when it directly depends on it. Here,
the model knows the first question and its own answer:

```yaml
llm:
  provider: local
  model: local-model
  base_url: http://localhost:8080/v1
steps:
  - id: ask
    action: chat.completion
    with:
      prompt: Name the three largest risks of a database migration.

  - id: go_on
    depends: [ask]
    action: chat.completion
    with:
      prompt: Which one should we test first?
```

- A step gets all messages of the earlier step, also those that the earlier step got in this way.
- A step directly depends on the steps in its `depends` or, in a DAG with `type: chain`, on the step just before
  it. A reference to an output of a step does not bring its messages.
- With several earlier steps, their messages come in the order of `depends`.
- A request has one system message. The one of the step itself wins, and then the first of the earlier steps.

## Files

`files` gives the model documents and images. This step reads an invoice, which can be a scan:

```yaml
steps:
  - id: read
    action: chat.completion
    with:
      provider: local
      model: local-model
      base_url: http://localhost:8080/v1
      prompt: Read the invoice and give its number, date and total.
      files: ~/Downloads/invoice-1042.pdf
    output_schema:
      type: object
      properties:
        number: { type: string }
        date: { type: string }
        total: { type: number }
      required: [number]
```

### Naming the files

`files` can hold:

- a path
- a pattern, such as `invoices/*.pdf`, for every file that matches, sorted by name
- several paths or patterns, as a list or one on each line
- a list that an earlier step returned, such as `${steps.find.outputs.messages}` of a
  [`mail.search`](073-mailbox-actions.md#mailsearch) step with `save_attachments: true`. The model then gets
  the attachments of the emails.

A path that starts with `~` is in the home directory. A relative path is in the working directory of the step.
Dagu reads the files in the order in which `files` names them, and each file once.

### What the model gets

| File | The model gets |
| --- | --- |
| PDF | The text, page by page. A page without text, such as a scan, becomes an image. |
| Word: `.docx` | The text, with a line for each paragraph and each table row |
| Excel: `.xlsx`, `.xlsm` | The cells of every sheet as text, with a line for each row |
| Text: `.txt`, `.md`, `.csv`, `.tsv`, `.json`, `.jsonl`, `.yaml`, `.yml`, `.xml`, `.html`, `.htm`, `.log` | The text. The file must be in UTF-8 or Shift_JIS. |
| Image: PNG, JPEG, GIF, WebP | The image. When its longer side has more than 1568 pixels, Dagu scales it down to that. |

The files come before the text of the last `user` message. The model sees the name of each file, the number of
each PDF page, and which image belongs where:

```text
<file name="invoice-1042.pdf" pages="2">
--- page 1 ---
Invoice 1042
--- page 2: image 1 ---
</file>

[Image 2 is receipt.png.]

Read the invoice and give its number, date and total.
```

So the prompt can speak of `receipt.png` or of page 2. Dagu does not replace a reference such as `${NAME}` in
the text of a file.

### Limits for files

| What | Limit |
| --- | --- |
| Size of one file | 50 MB |
| Text of all files | `max_file_chars` characters |
| Images, including scanned pages | 50 |
| Pixels of one image | 64 million |

Set `max_file_chars` to what the model can read. 1,000,000 characters are about 250,000 tokens of English, but
500,000 or more of Japanese.

The step fails before it sends a request when:

- the files are over a limit
- a file does not exist, or has a type or an encoding that the table above does not name
- a pattern matches no file
- `files` names no file at all, for example because an earlier step returned an empty list
- `messages` has no `user` message that the files can go with

### Files in later requests

The text of the files stays in the conversation, which Dagu stores with the run. So a
[later step](#messages-of-earlier-steps) that goes on with it can still read the text. Images are not stored, so
that step does not get them.

The same holds when a person [pushes the step back](031-human-task.md#push-back-effects) with feedback. The
model then gets the feedback, but not the files again.

## Model

### Model providers

`provider` names the model provider:

| `provider` | Other names | Service | Variable of the API key |
| --- | --- | --- | --- |
| `openai` | None | OpenAI | `OPENAI_API_KEY` |
| `anthropic` | None | Anthropic | `ANTHROPIC_API_KEY` |
| `gemini` | `google` | Google Gemini | `GOOGLE_API_KEY` |
| `openrouter` | None | OpenRouter | `OPENROUTER_API_KEY` |
| `zai` | `zhipu`, `zhipuai`, `glm` | Z.AI | `ZAI_API_KEY` |
| `opencode` | None | OpenCode | `OPENCODE_API_KEY` |
| `local` | `ollama`, `vllm`, `llama` | A server with the Chat Completions API of OpenAI, such as Ollama or vLLM | None |

`base_url` sends the requests to another server that has the same API, such as a proxy in your own network. It
includes the version of the API, as in `https://models.example.com/v1`, except for `anthropic`. Without
`base_url`, `local` uses Ollama on the host of the step, at `http://localhost:11434/v1`.

### API key

A step on a model connection needs no key of its own. Any other step reads the key from a variable: the one
that `api_key_name` names, or else the one of the table above.

The variable must be in the environment of the step. Dagu does not use a variable that is set only for the Dagu
process. Declare the key as a secret instead:

```yaml
secrets:
  - name: OPENAI_API_KEY
    provider: env
    key: OPENAI_API_KEY
steps:
  - id: ask
    action: chat.completion
    with:
      provider: openai
      model: gpt-4o
      prompt: Suggest a name for a coffee shop.
```

A variable has no key when it is unset or empty, or when its value is only a reference that nothing resolved,
such as `${OPENAI_API_KEY}`. What happens then depends on the server:

| Server | Without a key |
| --- | --- |
| `provider: local` | Dagu sends the request without a key. |
| `base_url` is on another host than the provider's own, and `api_key_name` is not set | Dagu sends the request without a key. |
| Any other server | The model fails before any request. |

When the variable does have a key, Dagu always sends it, also to the server of `base_url`.

The same rules hold for the models of `browser` steps ([Spec 072](072-browser.md)), `computer` steps
([Spec 074](074-computer.md)), `xlsx.extract` ([Spec 077](077-xlsx.md)) and DAGs with `type: agent`
([Spec 032](032-agent-dag.md)). A step that sends no request to its model needs no key.

### Options of a model

**`temperature` and `top_p`.** Without them, the default of the provider applies. Some models refuse these
options, for example while they think. When Dagu knows that, it leaves them out of the request.

**`max_tokens`.** An answer that reaches the limit ends there, and the step does not fail. Without the key, the
default of the provider applies. For `anthropic`, Dagu sets 4096 tokens, or 32768 when `thinking` is on without
`budget_tokens`.

The limit must leave room for the thinking. When the budget for thinking is not below `max_tokens`, Dagu sends
the budget plus 4096 instead, for `anthropic`, `gemini` and `openrouter`. For `gemini` and `openrouter`, it does
so also without `max_tokens`.

**`thinking`** has these keys:

| Key | Meaning |
| --- | --- |
| `enabled` | `true` turns thinking on. Without it, the other keys have no effect. |
| `effort` | How hard the model thinks: `none`, `minimal`, `low`, `medium`, `high`, `xhigh` or `max`. The default is `medium`. When the provider does not have a level, Dagu sends the nearest one. |
| `budget_tokens` | The number of tokens for thinking, in place of `effort`. |
| `include_in_output` | Accepted, but without effect. Dagu does not add the thinking to the result. Only for `zai`, it always comes before the answer. |

**`web_search`** uses the web search of the provider. It has these keys:

| Key | Meaning |
| --- | --- |
| `enabled` | `true` turns the search on. |
| `max_uses` | The most searches in one request. For `openrouter`, it is the most results. |
| `allowed_domains`, `blocked_domains` | Lists of domains: the only ones to search, or the ones to leave out |
| `user_location` | `city`, `region`, `country` and `timezone` of a place whose results the search prefers |

Not every provider has each option. The others ignore it, except for `provider_order`:

| Option | Providers that use it |
| --- | --- |
| `thinking` | All except `local`. `zai` can only turn thinking on or, with `effort: none`, off. |
| `budget_tokens` | `anthropic`, `gemini`, `openrouter` |
| `web_search` | `anthropic`, `gemini`, `openrouter` |
| `max_uses` | `anthropic`, `openrouter` |
| `allowed_domains`, `blocked_domains`, `user_location` | `anthropic` |
| `provider_order` | `openrouter`. With any other provider, it is a validation error. |

On a model connection, the options depend on the
[protocol](093-model-connections.md#choosing-the-protocol) that the step uses. `anthropic-messages` has those of
`anthropic`, and `openai-chat` has those of `openai`.

### List of models

`model` can be a list. When one model fails, the step tries the next:

```yaml
steps:
  - id: summarize
    action: chat.completion
    with:
      model:
        - provider: local
          name: local-model
          base_url: http://localhost:8080/v1
        - connection: openai-main
          name: gpt-4o
      temperature: 0.2
      prompt: Summarize the incident report.
```

An entry has these keys:

| Key | Meaning |
| --- | --- |
| `name` | Required. The ID of the model. |
| `provider` or `connection` | Required, one of the two |
| `temperature`, `max_tokens`, `top_p` | Optional. They replace the same key in `with` for this model. |
| `base_url`, `api_key_name`, `provider_order` | Optional, only beside `provider`. They replace the same key in `with` for this model. |

Dagu tries the models in order, whatever the reason of a failure. The step succeeds with the first model that
answers. When every model fails, the step fails with the error of the last one.

The next model starts from the beginning. It does not see what the failed model wrote or what its tools
returned, so a tool can run a second time.

A problem that is not about a model, such as a missing file, fails the step at once.

### When a model fails

Dagu sends a request again only when waiting can help. How often depends on whether the provider can already
have processed the request, and billed it:

| Situation | Examples | Sends |
| --- | --- | --- |
| The provider refused the request, or the connection was never made | 429, 500, 502, 503, 529 | Up to 6 in all |
| The provider may have processed the request | A timeout, a connection lost after the request was sent, 504, a `timeout_error` of any status, an answer cut off, an empty answer | One more, whatever failed before, so 2 when it fails first |
| Waiting cannot help | 400, 401, 403, 404, an invalid certificate, a 429 for a spent quota or spend limit | None more |

An answer with `x-should-retry: false` is never repeated. An answer with `x-should-retry: true` that waiting
cannot help is repeated as if the provider had refused it, unless it names a spent quota or spend limit. The
header does not change how often Dagu sends a request that the provider may have processed.

Before it sends a request again, Dagu waits as long as the `Retry-After` of the answer asks, and otherwise 1, 2,
4, 8 and 16 seconds. A request waits at most two minutes in all, or 30 seconds when another model of the list
takes over if the request fails. When the next of these waits would pass this limit or the timeout of the step,
the model fails at once, so that the next model or the `retry_policy` of the step takes over. Otherwise Dagu adds
a small random part to the wait, as far as the limit and the timeout allow. It never makes a `Retry-After`
shorter.

Each time, Dagu writes a line to the stderr of the step with the cause, the wait and the number of the next
request. The line never holds the message of the provider:

```text
model request: 429; retrying in 42s (2/6)
```

Dagu never repeats a request after a part of its answer is in the log. The step then fails, and the log keeps
that part.

A request fails with a timeout when it takes more than 1 hour in all, and the error says so. Silence of the
provider does not end a request. An answer that does not stream starts only when it is complete, and a stream can
pause while the model thinks; either can take many minutes. A lost connection ends the request. Dagu pings a
silent HTTP/2 connection, so it finds one that stopped carrying data within about a minute; on HTTP/1.1, which
local servers use, this takes a few minutes. The timeout of the step can end a request sooner.

On a model connection, the [limits of the gateway](094-ai-gateway.md#configuration) apply instead of these. Its
`upstream_error` can follow a connection to the provider that broke after the request was sent, so Dagu sends
such a request at most once more. When the gateway cuts off an answer for a reason that no later request can
pass, such as `response_too_large`, Dagu does not send the request again. Its `relay_unavailable` counts as a
refusal, even when a worker lost the coordinator after the request went up: until the coordinator is back, the
next sends fail before they reach a provider, and the waits of a refusal let the step outlast a restart of the
coordinator.

## Tool calling

The model can call tools before it answers. The author offers them in these ways:

- `dags` lists DAGs ([Spec 090](090-agent-tools.md#the-key-dags)).
- `mcp_servers` lists MCP servers ([Spec 095](095-mcp-servers.md#the-key-mcp_servers)).
- `skills` lists skills, which the model reads through a tool ([Spec 090](090-agent-tools.md#skills)).
- `tool_for` on another step of the DAG makes that step a tool ([Spec 090](090-agent-tools.md#tool-steps)).

In this example, the model can call the DAG `get-weather`:

```yaml
steps:
  - id: ask
    action: chat.completion
    with:
      provider: local
      model: local-model
      base_url: http://localhost:8080/v1
      prompt: Do I need an umbrella in Paris today?
      dags:
        - name: get-weather
---
name: get-weather
description: Get the weather of a city.
params: [CITY]
steps:
  - run: ./fetch-weather.sh "$CITY"
    output: WEATHER
```

1. Dagu sends the messages with the list of tools.
2. The model answers with calls, such as `get-weather` with `CITY` set to `Paris`.
3. Dagu runs the calls one after the other, and sends their results to the model.
4. This goes on until the model answers without a call. That answer is the result of the step.

**A call of a DAG.** Each call starts a child run and waits for its end. The model chooses the params that the
workflow does not fix. Each param gets its value as text, and a list or an object becomes JSON. A value cannot
set another param, whatever quotes or spaces it has. When the step stops, its child runs stop too.

| Case | What the model gets back |
| --- | --- |
| The child run succeeded. | Its outputs, as JSON |
| The child run succeeded without an output. | A text that says so |
| The child run did not succeed, or waits for a person. | An error |
| The call sets an input that the tool does not have. | An error. No child run starts. |

A failed call does not fail the step. The model reads the error and decides what to do.

**Limit.** `max_tool_iterations` is the most requests to one model. When the answer to the last one still has
calls, Dagu runs them but does not ask again. The step then succeeds. Its result is the text that came with that
answer, which can be empty. With [`output_schema`](#structured-output), the model has failed instead.

**Prompt cache.** Each request to a model begins with the request before it. The cache of `anthropic` is opt-in. When
the step has tools and `max_tool_iterations` is above 1, each request asks for it, also with
[`output_schema`](#structured-output) and on a server that `base_url` or a model connection names. The next request
then reads the earlier turns from the cache, for much less than new input. The part that a request adds to the cache
costs more than new input. Another step usually sends one request, which asks for no cache. `ask_user` alone does not
count as a tool here, since its call ends the turn.

## Result

### Text result

The step writes the answer to its stdout, with a newline at the end. A later step reads it as it reads the
stdout of any step, for example through `output`.

By default, the answer streams: its text appears in the log while the model writes it. With `stream: false`, the
text appears when it is complete. These steps never stream, whatever `stream` says:

- a step with more than one model in its list
- a step whose model has [tools](#tool-calling)
- a step with `output_schema`

### Structured output

With `output_schema`, the model answers with a JSON object in the shape of a JSON Schema. Each property becomes
an output of the step:

```yaml
steps:
  - id: classify
    action: chat.completion
    with:
      provider: local
      model: local-model
      base_url: http://localhost:8080/v1
      prompt: "Classify this note and extract the amount: please refund my 12.50"
    output_schema:
      type: object
      properties:
        category: { type: string, enum: [refund, complaint, question] }
        amount: { type: number }
      required: [category]

  - id: record
    depends: [classify]
    env:
      - CATEGORY: ${steps.classify.outputs.category}
    run: ./record.sh "$CATEGORY"
```

The stdout is the whole object on one line, with sorted keys, such as `{"amount":12.5,"category":"refund"}`.

**Rules.** These are validation errors:

- a schema without `type: object` at its top level
- a schema with no property in `properties`
- a name in `required` that `properties` does not list
- `web_search` on the same step

**Extra fields.** Dagu drops each field of the answer that `properties` does not list, even when the schema allows
additional properties. `dagu validate` warns about a reference to such an output.

**How the model answers.** Dagu gives the model one more tool, `respond`, whose inputs are the schema, and asks it
to answer through this tool. Some models answer with text instead. Dagu accepts the text when it is only a JSON
object, alone or in a `json` code block. Thinking that the model wrote before it, up to `</think>`, does not
matter.

**An answer that does not match.** Dagu tells the model what is wrong and asks once more. When that answer cannot
be used either, the model has failed. The step writes each rejected answer and the reason to its stderr.

**With other tools.** The model can call its other tools first. When it calls `respond`, the step has its answer,
and other calls beside it do not run. A model that reaches `max_tool_iterations` without an answer has failed.

When a model has failed, the step tries the next one of its [list](#list-of-models). It fails when no model is
left.

## Errors

### Validation errors

`dagu validate` exits with a nonzero code and names the key when:

- a step has neither `prompt` nor `messages`, or an empty one
- `provider` stands without `model`, or Dagu does not know the provider
- a key of a single step is in the [`llm` block](#defaults-for-a-dag)
- a schema breaks a rule of [Structured output](#structured-output)
- a rule for [connections](093-model-connections.md#combinations-that-fail-validation),
  [tools](090-agent-tools.md#tool-names) or [MCP servers](095-mcp-servers.md#when-dagu-checks-an-entry) is broken

One mistake shows only when the step starts, and fails it: a step that names no model, in a DAG without an `llm`
block.

### No API key

A model without a [key](#api-key) fails with `no API key provided` and a reason that starts like this:

| Reason | What to do |
| --- | --- |
| `the variable <name> is unset or empty for this step` | Declare the key under `secrets` in the DAG. |
| `this step does not get the secret <name>` | Add the secret to the `secrets` of the step ([Spec 103](103-step-secrets.md#the-key)). |
| `the variable <name> is unset or empty` | The DAG declares the secret, but it has no value. Give it one. |
| `api_key_name must be the name of an environment variable, not a key` | Write the name of the variable, and keep the key itself out of the DAG. |

- When `api_key_name` is set and `base_url` is on another host than the provider's own, the error adds what to do
  if that server needs no key: remove `api_key_name`.
- A server that got a request without a key can answer that it needs one, with the status 401. The error then has
  the answer of the server and the reason.
- The error never holds the value of a variable. Someone can also write a key in `api_key_name` by mistake. So
  when the name does not look like one, such as `OPENAI_API_KEY` does, the error says
  `the variable named by api_key_name`.

### Files that are too long

When the files hold more text than `max_file_chars`, the error gives both numbers and names the key.

A text within this limit can still be too long for the model. The error of the provider then ends with the
amount, so that you can split the work across several steps:

```text
; the files held 840000 characters of text
```

### No usable answer

When no model gives an answer that matches `output_schema`, the error names the last model. It holds no part of
the rejected answers. Look for them in the stderr of the step.
