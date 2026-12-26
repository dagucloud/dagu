# Spec: Chat Completion Action

## Status

Partially implemented. A step with `with.mcp_servers` of
[Tool calling](#tool-calling) calls its MCP tools in a local run and on a
worker, as [Spec 095](095-mcp-servers.md#status) states.

## Scope

This spec covers `chat.completion` request construction, response output,
stream selection, model fallback, the `with.dags` agentic tool-calling
loop, and structured output through `output_schema`, using a local
OpenAI-compatible endpoint. No external model service is required.

Provider-specific parameters, timeout, abort, and UI-facing tool sub-DAG
drill-down tracking belong to executor and lifecycle coverage.

A step with `with.chat: true` is a chat step, which waits for a person
after each turn. [Spec 114](114-agent-conversations.md) defines it.

## Goal

Workflow authors can send a prompt or message history to a model and use
its response as step output.

## Behavior

A nonempty `with.prompt` becomes a user message. When both `with.prompt`
and `with.messages` are present, the prompt takes precedence. Otherwise,
`with.messages` provides the ordered message history. `with.system`, when
set, precedes the user messages.

Streaming is enabled by default. `with.stream: false` selects a
non-streaming request. Both modes write the response text to stdout,
followed by a newline.

A `with.model` array with multiple entries tries the models in order until
one succeeds. Requests for these fallback models disable streaming. A
single model does not activate fallback.

### API key

The key of a model is in the variable that `api_key_name` names, or else in
the default variable of the provider, read from the step's environment. A
variable has no key when it is unset or empty, or when its whole value is a
reference, `${NAME}` or `$NAME`, that nothing resolved. Dagu never sends such a reference as a key,
and never takes the key from the environment of the Dagu process in its
place. A model whose variable has no key fails before any request, and the
next `with.model` entry is tried.

A server that may need no key gets the request without a key instead:

- any server of the provider `local`
- a `base_url` on another host than the provider's own, when `api_key_name` is
  not set

A model on a [model connection](093-model-connections.md) reads no variable.

The models of browser and computer steps, of `xlsx.extract`, and of a DAG of
`type: agent` follow the same rules. A step that sends its model no request
needs no key.

### Tool calling

`with.dags` names other DAGs as callable functions. Each entry has the key
`name`, the name of a DAG. Each named DAG's declared parameters become the
tool's JSON Schema (offered to the model as `tools` on every request). The
tool name is the name of the entry, with each character outside
`[A-Za-z0-9_-]` replaced by `_`. The tools are offered in the order
`with.dags` lists them. A DAG with no description is offered with the
description `Run the DAG <name>.`. A tool-calling request always uses a
non-streaming call, regardless of `with.stream`.

The list form of `with.tools`, a list of DAG names, is deprecated. Each
name is an entry of `dags`, and the tool name is the name of the loaded
DAG. The list form and `with.dags` in one step are an error.
[Spec 090](090-agent-tools.md#the-key-dags) defines the key `dags` and the
list form.

A tool name has at most 64 characters, and no two tools of a step share
one. Two loaded DAGs of the list form with the same name fail the step
when it starts, with an error that names both entries.

When the model's response includes tool calls, each one runs the
corresponding DAG as a sub-DAG-run, passing the model's JSON arguments as
DAG params. The sub-DAG's declared outputs (`output:`) are JSON-encoded and
returned to the model as the tool result content, in a `tool` role message
addressed to the tool call's ID. The loop then sends another request
including that tool result, repeating until a response has no tool calls.
The sub-DAG-run gets the arguments as one JSON object of strings, so a quote
or a space in a value cannot add or change a param.

A tool call naming a tool outside the catalog of the step, passing an argument that the
tool's schema does not list, or whose sub-DAG-run itself fails, is not fatal
to the step: the result content reports the problem to the model
(`tool "<name>" not found`, `tool "<name>" has no input "<argument>"`, or the
execution error), and the loop continues to request another response. An
argument that the schema does not list starts no sub-DAG-run.

`with.mcp_servers` names MCP servers, as
[Spec 095](095-mcp-servers.md#the-key-mcp_servers) states. The tools that the MCP
gateway of the step offers join the catalog in the order of
[Spec 090](090-agent-tools.md#the-effective-catalog), and a call of one
goes through the gateway. Its result content is the text and
the structured content of the server's answer. A call that the gateway
refuses, or that fails, gets an error result with the gateway's error,
and the loop continues. [Spec 095](095-mcp-servers.md#mcp-gateway)
states the gateway's checks when the step starts, its limits, and its
errors.

`with.max_tool_iterations` bounds how many such request/tool-call rounds
run, default 10. Reaching the limit does not fail the step: it is a second,
equally successful termination path alongside the model responding with no
further tool calls. A step with `output_schema` is the exception; see
below.

### Structured output

A step-level `output_schema` makes the model answer in that shape. The
schema must declare `type: object`, list at least one property under
`properties`, and list every `required` name under `properties`.

Each request offers a `respond` tool whose parameters are the schema and
requires a tool call (`tool_choice: required`). The first system message
gains an instruction to answer through `respond`; when there is none, the
instruction becomes the first message. The instruction is not part of the
saved session. Structured requests never stream, regardless of
`with.stream`.

The answer is the arguments of the model's `respond` call. A reply without
that call is accepted when its text is a JSON object, optionally inside a
`json` code fence. Text through a closing `</think>` tag, in any letter
case, is ignored when the rest is valid JSON; the earliest such tag counts.
Properties the schema does not list are dropped, and the
remaining object is validated against the schema. The step writes the
object to stdout as one line of JSON with keys in sorted order, and each
listed property becomes `${steps.<id>.outputs.<name>}`. Because only listed
properties are published, a reference to any other output of the step is
reported as unknown, even when the schema allows additional properties.

An answer that is not a JSON object or does not match the schema gets one
correction: the next request carries the rejected answer as an assistant
message without tool calls, followed by a user message stating why it was
rejected. When the corrected answer is also unusable, that model has
failed and the next `with.model` entry is tried.

With `with.dags`, the tool DAGs are offered next to `respond`. A response
that calls `respond` ends the loop; other tool calls in that response do
not run. Reaching `with.max_tool_iterations` without an answer fails that
model, like an unusable answer: the next `with.model` entry starts over,
and the step fails when no model is left.

### Files

`with.files` names the files the model reads with the prompt: one path or
glob pattern, several of them as a list or one per line, or a list an
earlier step published, such as the emails `mail.search` found with
`save_attachments: true`. A leading `~` is the home directory, and a
relative path is under the step's working directory. Each file is read
once, in the order named, before any request.

A text file (`.txt`, `.md`, `.csv`, `.tsv`, `.json`, `.jsonl`, `.yaml`,
`.yml`, `.xml`, `.html`, `.htm`, `.log`), a Word document (`.docx`) and an
Excel workbook (`.xlsx`, `.xlsm`) are given as text, a paragraph or row a
line; a text file in Shift_JIS is decoded, a UTF-8 byte order mark is
dropped, and one that is neither UTF-8 nor Shift_JIS fails as `the text
file could not be read`. A PDF is given page by page, and a page without
text of its own, such as a scan, is rendered to an image. An image file
(PNG, JPEG, GIF, WebP) is given as an image, scaled down to a long edge of
1568 pixels when larger. Files of other kinds, a file over 50 MB, a
missing file, and a pattern matching nothing fail the step before any
request.

The text goes ahead of the step's last user message, each file in a
`<file name="…">` block, a PDF's pages set apart by `--- page N ---`
lines; the images go with that message, in the order they are named, and
the text names each by its place: `[Image 1 is receipt.png.]`, or
`--- page 2: image 1 ---` for a scanned page. Together the files may hold
up to `with.max_file_chars` characters of text, 1,000,000 by default, and
50 images. `max_file_chars` is a positive integer; set it to what the
model's context window holds, as 1,000,000 characters is about 250K
tokens of English but 500K or more of Japanese. More text than that fails
the step before any request, naming both counts and `max_file_chars`.

When a provider refuses the request for its length, the step fails with
the provider's error followed by `; the files held N characters of text`,
so the work can be split across steps. The step does not retry such a
refusal.

The session keeps the text, so a later step of the session still reads it;
the images go with the one request and are not kept. A push-back resends
the feedback without the files. `files` and `max_file_chars` are refused in
a DAG-level `llm` block, since they belong with the prompt they go with.

## Errors

`dagu validate` rejects missing prompt/message input and a configured
provider without a model. It exits nonzero with an error identifying the
invalid configuration.

`dagu validate` also rejects an empty name in `with.dags` or `with.tools`,
a name above 64 characters, and two names that are the same once each
character outside `[A-Za-z0-9_-]` becomes `_`. The error names the path of
the entry, such as `llm.dags[1]`, and the path of the entry it repeats.

An error of `with.mcp_servers` is reported, or fails the step when it
starts, as [Spec 095](095-mcp-servers.md#errors) states.

With `output_schema`, `dagu validate` also rejects a schema without
`type: object`, a schema that lists no properties, a `required` name that
`properties` does not list, `with.web_search`, and a tool named `respond`.

A model whose variable has no key fails with `no API key provided`. The error
names the variable and says to declare it under `secrets` in the DAG, or, when
the step does not get a declared secret ([Spec 103](103-step-secrets.md)), to
add it to the secrets of the step. When `api_key_name` is set and `base_url` is
on another host than the provider's own, the error also says to remove
`api_key_name` if the server needs no key. When a server that got a request without a
key answers 401, the step's error has the same text after the server's
answer.

The error never holds the value of a variable. An `api_key_name` can be a key
written in the wrong place, also one that is a valid variable name, so the
error shows the name only when the DAG declares a secret of that name, or when
it is in capitals, with digits only if the name also has an underscore. For
another name it says `the variable named by api_key_name`.

When no model gives a usable structured answer, the step fails with an
error naming the last model and stating that no answer matched
`output_schema`. The error contains no part of the rejected answers; the
step's stderr receives each rejected answer with the reason.

When the first fallback model rejects a request and the next succeeds,
the step succeeds and writes the successful response. Exhausted fallback,
provider-specific errors, and lifecycle failures are outside this
conformance scope.

## Example

```yaml
steps:
  - action: chat.completion
    with:
      provider: local
      model: local-model
      base_url: http://localhost:8080
      prompt: Summarize the supplied text.
      stream: false
```

Reading an invoice, PDF or photographed, into typed values:

```yaml
steps:
  - id: read
    action: chat.completion
    with:
      provider: local
      model: local-model
      base_url: http://localhost:8080
      prompt: Read the invoice and give its number, date, and total.
      files: ~/Downloads/invoice-*.pdf
    output_schema:
      type: object
      properties:
        number: {type: string}
        date: {type: string}
        total: {type: number}
      required: [number]
```

Structured output, published as step outputs:

```yaml
steps:
  - id: classify
    action: chat.completion
    with:
      provider: local
      model: local-model
      base_url: http://localhost:8080
      prompt: "Classify this note and extract the amount: please refund my 12.50"
    output_schema:
      type: object
      properties:
        category:
          type: string
          enum: [refund, complaint, question]
        amount:
          type: number
      required: [category]

  - id: record
    depends: classify
    run: echo "${steps.classify.outputs.category}"
```

Tool calling, using another DAG in the same file as a tool:

```yaml
steps:
  - action: chat.completion
    with:
      provider: local
      model: local-model
      base_url: http://localhost:8080
      prompt: What is the weather in Paris?
      dags:
        - name: get-weather
      max_tool_iterations: 5
---
name: get-weather
params: CITY
steps:
  - command: fetch-weather.sh "$CITY"
    output: WEATHER_JSON
```
