# Spec: Value Resolution and Field Evaluation

## Status

Implemented.

## Scope

Dagu field evaluation defines what Dagu does to workflow YAML text before the owning field uses it.

It can:

- use the text exactly as written
- resolve Dagu-owned references
- run dynamic evaluation
- leave shell syntax for a later runtime such as `/bin/sh`

Value resolution is the field evaluation mode that resolves Dagu-owned references in workflow YAML before the field is used.

A Dagu-owned reference is a namespaced reference defined by this spec or by
another numbered spec:

```text
${consts.name}
${params.name}
${env.NAME}
${steps.step_id.outputs.name}
${foreach.item}
```

This spec defines field evaluation modes, where Dagu-owned references are allowed, how their text is parsed, and when values are resolved.

Other specs define how each namespace gets its value.
Dynamic evaluation mechanics are defined by [Spec 011: Dynamic Evaluation](011-dynamic-evaluation.md).
Field shape belongs to the YAML schema spec or to the spec that owns that field.

## Goal

A workflow author can tell, for each field covered here, whether Dagu will:

- use the field exactly as written
- resolve Dagu value references
- run a dynamic-evaluated field such as `params[].eval` or precondition `eval`
- leave shell syntax for a later runtime such as `/bin/sh`

## Motivation

Workflows need clear ownership boundaries between:

- Dagu-owned references, such as `${consts.name}` and `${params.name}`.
- Environment variables, such as `$NAME` and `${NAME}`.
- Shell syntax, such as `$()`, backticks, pipes, redirects, and command chaining.

Dagu must be explicit about which syntax it owns and which syntax remains owned by a later runtime.

## Related Specs

- `consts`: [Spec 004: Value Resolution Consts](004-value-resolution-consts.md)
- `params`: [Spec 005: Value Resolution Params](005-value-resolution-params.md)
- `env`: [Spec 006: Value Resolution Env](006-value-resolution-env.md)
- `steps`: [Spec 007: Value Resolution Steps](007-value-resolution-steps.md)
- Step identity: [Spec 009: Step Reference](009-step-reference.md)
- Dynamic evaluation: [Spec 011: Dynamic Evaluation](011-dynamic-evaluation.md)
- Step output publication: [Spec 012: Step Outputs](012-step-outputs.md)
- Parallel and foreach item scopes: [Spec 018: Parallel Fan-Out and Foreach Iteration](018-parallel-and-foreach.md)

## Behavior

### Field Names

These names are easy to confuse, so this spec uses them exactly:

- Step `output` is the singular step field. Its accepted forms are defined by its owning spec.
- Step `stdout.outputs` publishes DAG or action outputs from stdout.
- Step top-level `outputs` is a separate field owned by the step outputs spec.
- `dagu-action.yaml` top-level `outputs` is an action manifest schema. It is not a normal workflow root field.
- A normal workflow root does not have a root `output` or root `outputs` field in this spec.

### Evaluation Types

Dagu uses three evaluation types.

| Type | Meaning |
| --- | --- |
| Literal | Dagu uses the value exactly as written. It does not resolve `${...}` and does not run dynamic evaluation. |
| Value-resolved | Dagu resolves Dagu-owned references such as `${params.name}`. It does not run dynamic evaluation. |
| Dynamic-evaluated | Dagu runs the dynamic evaluation pipeline. In this spec, `params[].eval` and precondition `eval` fields use this type. |

No value-resolved field in this spec set runs Dagu command substitution after
value resolution. Shell-backed fields may still hand `$()` or backtick text to a
later shell or script interpreter.

Unqualified environment expansion is a separate field-level ownership decision.
A value-resolved field always resolves Dagu-owned references defined by this
spec set.
That same field expands `$NAME`, `${NAME}`, or shell-style `${NAME...}` expressions only when Spec 006 says Dagu owns unqualified environment expansion for that field.
When Spec 006 says a later runtime owns unqualified environment syntax, Dagu preserves that syntax after resolving Dagu-owned references.

### Reference Syntax

- Dagu-owned references are only the unescaped supported reference forms
  defined by this spec set.

- An unescaped supported reference form must use `${path}` syntax.

- Base supported reference forms are:

```text
${consts.name}
${params.name}
${env.NAME}
${steps.step_id.outputs.name}
```

- A later numbered spec may add a supported reference namespace. That spec must
  define the namespace path grammar, value source, availability rules,
  validation behavior, missing-value behavior, and examples.
- New Dagu-managed runtime metadata must use a reserved namespace listed in the
  namespace registry below, or the owning spec must update that registry.

- Names in supported reference forms must match `^[A-Za-z][A-Za-z0-9_]*$`.
- This name rule applies to namespace names, `consts` keys, `params` names, step ids, `outputs`, and step output names.

- Environment variable names under `env` must match `^[A-Za-z_][A-Za-z0-9_]*$`.

- Unqualified `${NAME}` is handled by environment expansion in fields that support it.

- Braced text that does not match a supported reference form is not interpreted by Dagu.
- Dagu preserves unsupported braced text as ordinary string content.
- Unsupported braced text does not produce a passive notice, except as "Unknown Step Properties" and "Short Step References" below define.

- Escaped supported-looking text is not a Dagu-owned reference.
- Escape behavior is defined by "Escaped Dagu References" below.

- Namespace-specific specs define validation for supported reference forms.

- Unbraced namespace-looking text such as `$name.path` is not Dagu-owned reference syntax.

- `$consts.name`, `$params.name`, `$env.NAME`, and `$steps.step_id.outputs.name` are ordinary string content.

- Unsupported reference-looking text is preserved silently, except as "Unknown Step Properties" and "Short Step References" below define.

### Namespace Registry

The following top-level namespaces are Dagu-owned value-resolution namespaces.
An owning spec may reserve descendants so that unknown fields preserve at
runtime but produce inspection-only passive notices.

| Namespace | Owner | Path grammar | Missing behavior | Descendants reserved |
| --- | --- | --- | --- | --- |
| `consts` | Spec 004 | `consts.<name>` | Preserve with passive notice. | No |
| `params` | Spec 005 | `params.<name>` | Preserve with passive notice, a defect when no run can pass the name. | No |
| `env` | Spec 006 | `env.<NAME>` | Preserve with passive notice. | No |
| `steps` | Spec 007 | `steps.<step_id>.outputs.<name>` | Preserve with reason-specific passive notice. | No |
| `foreach` | Spec 018 | `foreach.index`, `foreach.key`, `foreach.<as>`, or `foreach.<as>.<field>` | Preserve with passive notice when item scope is unavailable or the item field is missing. | Yes |
| `context` | Spec 017 | `context.<namespace>.<field>` | Preserve with passive notice. | Yes |
| `dates` | Spec 097 | `dates.<name>` | Preserve with passive notice. | No |
| `node` | Spec 089 | `node.<field>`, `node.labels`, `node.labels.<key>`, or `node.labels."<key>"` | Preserve with passive notice outside a run bound to a node, unless a variable named `node` is in scope, which keeps its JSON path reading. In a bound run, a path the namespace does not define, or a label the node lacks, fails the run. | No |

Spec 017 also defines frozen top-level compatibility aliases `dag`, `run`,
`attempt`, `step`, `trigger`, `paths`, `profile`, and `pushback`. Only the
exact aliases listed by Spec 017 are Dagu-owned references. Other text under
those short roots stays unsupported ordinary string content, and new fields
must not be added to those alias roots.

### Escaped Dagu References

- A run of backslashes immediately before `$` controls whether that dollar token is escaped for Dagu field evaluation.
- Path fields are the exception; see "Path Fields" below.

- If the run length is odd, the last backslash in the run is the Dagu escape marker.
- Dagu removes that escape marker before the owning field consumes the value.
- The dollar token is protected from Dagu field evaluation.

- If the run length is even, the dollar token is not escaped for Dagu field evaluation.
- Dagu removes no backslash from an even-length run.

- The escape protects the dollar token through Dagu-owned supported-reference detection, namespace validation, passive-notice collection, and command-substitution handling.

- Unqualified environment expansion has field-specific ownership rules in Spec 006.
- For unqualified `$NAME` and `${NAME}` syntax, this section does not by itself require every field to treat a preceding backslash as an environment-expansion escape marker.

- Escaped Dagu-looking text must not be resolved.

- Escaped Dagu-looking text must not produce a passive notice.

Examples:

```text
\${params.name}
\${steps.build.outputs.image}
```

The owning field receives these literal dollar forms:

```text
${params.name}
${steps.build.outputs.image}
```

Fields whose Spec 006 ownership rule treats backslash as an unqualified environment escape may also use that field-specific escape for `$NAME` and `${NAME}`.

YAML parsing happens before Dagu value resolution.
In a YAML double-quoted scalar, an author writes `\\${params.name}` for Dagu to receive `\${params.name}`.
In plain scalars, single-quoted scalars, and block scalars, `\${params.name}` reaches Dagu as written.

Assuming `${params.name}` resolves to `prod` in a value-resolved field:

| Text received by Dagu | Owning field receives |
| --- | --- |
| `\${params.name}` | `${params.name}` |
| `\\${params.name}` | `\\prod` |
| `\\\${params.name}` | `\\${params.name}` |

Unsupported braced text such as `${step.xxx.foo}` is already ordinary string content.
Escaping unsupported braced text is allowed but not required to avoid Dagu interpretation.

For shell-backed fields, Dagu escaping does not quote or escape for the shell.
After Dagu removes its escape marker, the selected shell or script interpreter may still interpret dollar syntax.
To pass a literal dollar form through a shell-backed field, the authored text must also protect it according to that shell or script language.

### Path Fields

A path field holds a filesystem path.
In a path field, a backslash is path text and never a Dagu escape marker, so a Windows path keeps its separator before a reference.

- Every reference form after a backslash resolves: Dagu-owned references, `$NAME`, and `${NAME}`.
- Dagu removes no backslash from a path field.
- A path field has no Dagu escape for literal dollar text.
- Reference detection for validation, passive notices, and inferred step-output dependencies reads a path field the same way.

Assuming `${params.name}` resolves to `prod` and `NAME` resolves to `order-1.txt`:

| Text received by Dagu in a path field | Owning field receives |
| --- | --- |
| `C:\out\${params.name}.log` | `C:\out\prod.log` |
| `C:\done\${NAME}` | `C:\done\order-1.txt` |
| `C:\out\\${params.name}` | `C:\out\\prod` |

Workflow path fields:

- `dotenv[]`
- Root `working_dir` and `steps[].working_dir`
- `steps[].stdin`, `steps[].stdout`, `steps[].stderr`, `steps[].stdout.artifact`, and `steps[].stderr.artifact`
- `steps[].output.<name>.path`
- `steps[].with.artifacts[]` for `human.task`

Action inputs that are path fields:

| Actions | Path inputs |
| --- | --- |
| `file.*` | `with.path`, `with.source`, `with.destination` |
| `archive.*` | `with.source`, `with.destination` |
| `s3.*` | `with.source`, `with.destination` |
| `wait.file` | `with.path` |
| `template.render` | `with.output` |
| `http.request` | `with.output`, every value under `with.files` |
| `jq.filter` | `with.input` |
| `data.*` | `with.input` |
| `js.run` | `with.input_file` |
| `xlsx.*` | `with.path`, `with.input`, `with.output` |
| `postgres.*` | `with.output_file`, `with.import.input_file` |
| `sqlite.*` | `with.dsn`, `with.output_file`, `with.import.input_file` |
| `clickhouse.query` | `with.file`, `with.tls_ca` |
| `redis.*` | `with.script_file`, `with.tls_cert`, `with.tls_key`, `with.tls_ca` |
| `git.*` | `with.path`, `with.ssh_key_path` |
| `mail.*` | every entry of `with.attachments` |
| `kubernetes.run`, `k8s.run` | `with.kubeconfig` |

Every other field, including `steps[].run`, `env` values, and action inputs not listed here, follows "Escaped Dagu References".
A Windows path in such a field uses `/` or a doubled `\\` before a reference.

### Single-Quoted Environment References

- Single-quoted `$NAME` and `${NAME}` are preserved during Dagu environment expansion.

### Field Evaluation Matrix

Dagu-owned references are supported only in value-resolved fields and dynamic-evaluated fields listed here.

| YAML field | Evaluation type | When it happens | Rule |
| --- | --- | --- | --- |
| `consts` list form | Value-resolved | Workflow load | String values in ordered list entries resolve only earlier `${consts.*}` entries. |
| `params[].default` | Literal | Run start, when needed | Dagu uses the default exactly as written. Declaration metadata is also literal. |
| Runtime parameter overrides | Literal | Caller input | Values from CLI, API, or sub-DAG calls are not evaluated. |
| `params[].eval` | Dynamic-evaluated | Before any step starts | Used only when the caller did not provide that parameter. Dagu resolves Dagu-owned references, then runs dynamic evaluation as defined by Spec 011. |
| `env` | Value-resolved | Run setup before step execution | Root environment values in map form, array-of-map form, or `KEY=value` list form resolve Dagu-owned references. |
| `dotenv[]` | Value-resolved | Before dotenv files are loaded | Each dotenv path string resolves Dagu-owned references. |
| `shell`, `shell_args[]`, `working_dir` | Value-resolved | Before the root field is used | Root shell command, shell args, and working directory resolve Dagu-owned references. |
| `preconditions[].condition` | Value-resolved | Before checking the precondition | Root precondition condition strings resolve Dagu-owned references. Value-match conditions treat `$()` and backtick text as ordinary text. Command-check conditions may hand shell syntax to the selected shell. |
| `preconditions[].eval` | Dynamic-evaluated | Before checking the precondition | Root precondition eval strings are allowed only with `expected`. Dagu resolves Dagu-owned references, then runs dynamic evaluation as defined by Spec 011. |
| `preconditions[].expected` numeric comparison number | Value-resolved | Before checking the precondition | Only the number of a `num:` comparison resolves Dagu-owned references, and it must be exactly one whole reference. Every other form of `expected`, including literal and `re:` patterns, stays literal. Command substitution is never executed. |
| `container` | Value-resolved | Before root container settings are used | Root container string form resolves Dagu-owned references. In object form, `exec`, `image`, `name`, `user`, `working_dir`, `network`, `volumes[]`, `ports[]`, `env` values, `env_file[]`, `command[]`, and `shell[]` resolve Dagu-owned references. |
| `sandbox` | Value-resolved | Before root sandbox settings are used | In object form, `image` and `name` resolve Dagu-owned references. The string form and the other keys stay literal. Spec 117 defines the field. |
| `ssh` | Value-resolved | Before the DAG-level SSH connection is configured | `user`, `host`, `port`, `key`, `password`, `passphrase`, `known_host_file`, `shell`, and the `bastion` `host`, `port`, `user`, `key`, `password`, and `passphrase` strings resolve Dagu-owned references with the `steps[].with` rules, as does the path of a `key` given as `{ file: <path> }`. The `secret` value of a credential, `timeout`, and `strict_host_key` stay literal. |
| `steps[].run` | Value-resolved | Step start | The string `run` value and each array-form `run` entry resolve Dagu-owned references. Dagu leaves shell syntax for the selected shell or script interpreter. |
| `steps[].with` | Value-resolved | Step start | Nested string values under the step `with` object resolve Dagu-owned references unless a more specific row or owning action or executor spec defines another evaluation mode. This includes action inputs and run-step shell settings. Action inputs listed in "Path Fields" are path fields. The `secret` value of an SSH or SFTP credential stays literal, as Spec 042 defines. |
| `steps[].working_dir` | Value-resolved | Step start | Step working directory resolves Dagu-owned references. |
| `steps[].env` | Value-resolved | Step start | Step environment values in map form, array-of-map form, or `KEY=value` list form resolve Dagu-owned references. |
| `steps[].preconditions[].condition` | Value-resolved | Before checking the step precondition | Step precondition condition strings resolve Dagu-owned references. Value-match conditions treat `$()` and backtick text as ordinary text. Command-check conditions may hand shell syntax to the selected shell. |
| `steps[].preconditions[].eval` | Dynamic-evaluated | Before checking the step precondition | Step precondition eval strings are allowed only with `expected`. Dagu resolves Dagu-owned references, then runs dynamic evaluation as defined by Spec 011. |
| `steps[].preconditions[].expected` numeric comparison number | Value-resolved | Before checking the step precondition | Same rule as the root precondition row. Router route patterns reach this field, so a route threshold resolves the same way. |
| `steps[].retry_policy.limit` and `steps[].retry_policy.interval_sec` string forms | Value-resolved | Before the retry policy uses the value | Step retry policy string numeric fields resolve Dagu-owned references. Other retry policy fields remain literal unless an owning spec opts in. |
| `steps[].repeat_policy.condition` | Value-resolved | Before checking the repeat policy | Repeat condition strings resolve Dagu-owned references. |
| `steps[].repeat_policy.limit`, `steps[].repeat_policy.interval_sec`, and `steps[].repeat_policy.max_interval_sec` string forms | Value-resolved | Before the repeat policy uses the value | Step repeat policy string numeric fields resolve Dagu-owned references. Other repeat policy fields remain literal unless an owning spec opts in. |
| Sub-DAG invocation target and params | Value-resolved | Before the sub-DAG run or enqueue request is created | Canonical `dag.run` and `dag.enqueue` `with.dag` resolves Dagu-owned references. Each param of `with.params` resolves individually, in every form. In string form, an item without a name can hold several params, as "String Insertion" defines. Accepted legacy `call` and legacy `params` follow the same target and params rules. |
| `steps[].parallel` | Value-resolved | Before expanding the parallel step | `variable`, `items[]`, `items[].value`, and `items[].params.*` string values resolve Dagu-owned references. |
| `steps[].foreach` | Value-resolved | Before and during the foreach step | `items`, `key`, value-resolved string fields inside `foreach.steps`, and `collect` values resolve Dagu-owned references. Spec 018 defines the scoped `foreach` namespace available to those fields. |
| `steps[].stdin` | Value-resolved | Step start | Standard input file path strings resolve Dagu-owned references as path fields. A path that resolves to an empty value, or that still carries a supported reference, fails the step. |
| `steps[].stdout`, `steps[].stdout.artifact` | Value-resolved | Step start or stdout setup | Stdout file path strings and artifact path strings resolve Dagu-owned references as path fields. Missing parent directories of a file path are created, unless the path still carries a reference, starts with `~`, has a `..` segment, or does not name a file; such a path fails the step. |
| `steps[].stderr`, `steps[].stderr.artifact` | Value-resolved | Step start or stderr setup | Stderr file path strings and artifact path strings resolve Dagu-owned references as path fields. Missing parent directories of a file path are created, unless the path still carries a reference, starts with `~`, has a `..` segment, or does not name a file; such a path fails the step. |
| `steps[].with.artifacts[]` (`human.task`) | Value-resolved | Before the human task opens | Human-task artifact path strings resolve Dagu-owned references as path fields and are then re-checked as artifact-relative paths. Spec 031 defines the path rules and the failure behavior. |
| `steps[].stdout.outputs.fields.*` | Value-resolved | Output publication | Literal string values under field entries resolve Dagu-owned references. Selection and decode metadata remain literal unless an owning spec opts in. |
| `steps[].output.*` | Value-resolved | Output publication | Literal string values and `path` strings under structured step `output` entries resolve Dagu-owned references. |
| `steps[].container` | Value-resolved | Step start | Step container string form resolves Dagu-owned references. In object form, `exec`, `image`, `name`, `user`, `working_dir`, `network`, `volumes[]`, `ports[]`, `env` values, `env_file[]`, `command[]`, and `shell[]` resolve Dagu-owned references. |
| `steps[].sandbox` | Value-resolved | Step start | In object form, `image` and `name` resolve Dagu-owned references. The string form and the other keys stay literal. Spec 117 defines the field. |
| `steps[].messages[].content` | Value-resolved | Step start | Message content strings resolve Dagu-owned references. |
| LLM prompt, selection, and endpoint text fields | Value-resolved | Step start | For LLM-capable steps, `steps[].llm.system`, `steps[].llm.provider`, string-form `steps[].llm.model`, `steps[].llm.base_url`, and array-form `steps[].llm.model[].provider`, `steps[].llm.model[].name`, and `steps[].llm.model[].base_url` resolve Dagu-owned references. A provider name that carries a reference is checked against the supported provider list after resolution, at step start rather than at load time. When a step inherits root LLM settings, the inherited fields follow the same rule. |
| `queue` | Value-resolved | DAG build, after base-config composition | Top-level queue name resolves Dagu-owned references (`params`, `env`, `consts`), including values inherited from base config. A queue override given with the run replaces the field, which then does not resolve. A literal name is checked at load. An empty resolved value, an unresolved `${...}` reference, `.` or `..`, a path separator, or a control character is rejected. A `${params.NAME}` that no run can pass is rejected at load, also when the load resolves no value: the DAG declares named params, or an inline schema that allows no other property, and `NAME` is neither one of them, a name a `patternProperties` pattern matches, a base-config param, nor a param Dagu passes itself, such as `WEBHOOK_PAYLOAD`. An unknown `$NAME` stays as written. |
| `worker_selector` (map form) | Value-resolved | DAG build, after base-config composition | Root worker selector keys and values resolve Dagu-owned references, including references to base-config env entries. The string form `worker_selector: local` stays literal. |
| `steps[].worker_selector` | Value-resolved | Before the sub-DAG run or enqueue request is created | Step worker selector keys and values resolve Dagu-owned references. Parallel children resolve with the item context available as `${ITEM}`. |
| `secrets[]` | Literal | Secret resolution | Secret names, provider names, provider keys, and provider options are literal strings. |

Explicitly literal or excluded field surfaces:

| YAML field or surface | Rule |
| --- | --- |
| Root identity and metadata, such as `name` and `description` | Dagu does not resolve value references in these fields. |
| Root run-control fields, such as `retry_policy`, `timeout_sec`, `delay_sec`, `max_active_steps`, `max_clean_up_time_sec`, and `max_output_size` | Dagu does not resolve value references in these fields unless an owning spec later opts in. |
| Root `outputs` result declarations (Spec 106) | Dagu does not resolve value references in these fields and adds no inferred dependency from them. |
| Step identity, graph, and action-selection fields, such as `steps[].id`, `steps[].name`, `steps[].description`, `steps[].depends`, and `steps[].action` | Dagu does not resolve value references in these fields. A value reference cannot select a step, dependency, or action. |
| `steps[].foreach.as`, `steps[].foreach.max_concurrent`, and body step identity or dependency fields | Dagu does not resolve value references in these fields. A value reference cannot select an item alias, concurrency limit, body step, or body dependency. |
| Step output declaration contracts, such as `steps[].outputs[].name` and `steps[].outputs[].type` | Dagu does not resolve value references in declaration metadata. Published output values are separate runtime data. |
| Step control fields not listed in the value-resolution matrix, such as `steps[].timeout_sec`, `steps[].continue_on`, `steps[].mail_on_error`, and `steps[].signal_on_stop` | Dagu does not resolve value references in these fields unless an owning spec later opts in. |
| LLM API key names, `steps[].llm.api_key_name` and `steps[].llm.model[].api_key_name` | This spec does not opt these fields into value resolution. The LLM step owns their meaning: the field names an environment variable, and the plain, `$`-prefixed, and braced forms all read that variable. A reference that resolves to a name rather than a key is not supported. |
| LLM tool-name lists, such as `steps[].llm.tools[]` | This spec does not opt these fields into value resolution. They remain literal unless an LLM-owning spec explicitly opts in. A value reference cannot select a tool DAG. |
| Template body fields owned by a template action or executor | Dagu does not resolve value references in template body text unless the template-owning spec explicitly opts in. Template data fields that are otherwise covered by `steps[].with` keep the `steps[].with` behavior. |
| Root executor, provider, and tool configuration fields not listed in the value-resolution matrix, such as `kubernetes` and `tools` | This spec does not opt these fields into value resolution. They remain literal unless an owning executor, provider, or tool spec explicitly opts in. |

- The `steps[]` rows also apply to handler steps.
- Handler step surfaces are `handler_on.init`, `handler_on.success`, `handler_on.failure`, `handler_on.abort`, `handler_on.exit`, and `handler_on.wait`.

- For value-resolved fields, Dagu resolves Dagu-owned references.
- Dagu does not run dynamic evaluation in value-resolved fields.
- Dagu does not run command substitution in value-resolved fields.

- For `steps[].run`, unqualified `$NAME` and `${NAME}` are shell syntax.
- Dagu preserves that shell syntax for the selected shell.
- Dagu-owned environment references in `run` must use `${env.NAME}`.

- Defaults, custom `step_types`, and custom `actions` are checked after Dagu expands them into concrete steps.

- For parallel sub-DAG invocations, Dagu resolves parallel item values before resolving the child DAG target and params for that item.

- All other canonical fields are outside this spec unless the field evaluation matrix is updated or an owning spec explicitly opts in.

- The validator and runtime must use the same field list.

- Adding a value-resolution-capable field requires coordinated updates.
- The coordinated update must cover this spec, the DAG JSON schema, validation traversal, runtime traversal, and black-box tests.

### Command Substitution

Dagu command substitution is intentionally narrow.

- The only fields in this spec authorized to execute command substitution as
  dynamic evaluation are `params[].eval`, `preconditions[].eval`, and
  `steps[].preconditions[].eval`.
- In those fields, Dagu executes command substitutions written in backtick form or `$()` form as defined by Spec 011.
- Outside dynamic-evaluated fields, Dagu leaves backtick text and `$()` text
  unchanged during value resolution.
- The presence of `$()` or backticks outside dynamic-evaluated fields is not a validation error by itself.
- A later shell, script interpreter, or command runtime may still interpret
  preserved `$()` or backtick text after Dagu starts that runtime.

For `steps[].run`, Dagu leaves shell syntax in the resolved run text.
Examples are `$NAME`, `${NAME}`, `$()`, and backticks.
After that, the selected shell or script interpreter owns interpretation of that syntax.
That behavior is shell or script interpretation, not Dagu field evaluation.

The same rule applies to each array-form `run` entry.

### Parameter Evaluation

`params[].eval` computes a parameter value only when the caller did not provide that parameter.

Rules:

- Parameter declarations are processed in source order.
- If the caller provides a parameter value, Dagu uses that value and does not evaluate `params[].eval`.
- If the caller does not provide a value and `eval` exists, Dagu evaluates `eval`.
- The evaluated value becomes `params.<name>` for the DAG run.
- If `eval` fails and `default` exists, Dagu uses `default` exactly as written.
- If `eval` fails and no `default` exists, the DAG run fails before any step starts.
- This `default` fallback is the only dynamic-evaluation failure fallback in this spec.
- Caller-provided parameter values are available to later `params[].eval` expressions.
- A parameter value selected from an earlier declaration is available to later `params[].eval` expressions.
- A `params[].eval` expression cannot resolve its own computed value.
- A `params[].eval` expression cannot resolve a later computed or default value that has not been selected yet.
- Dagu evaluates each `params[].eval` once per run: when the run starts, on the host that runs it, after its slot and dates resolve and before root `env`. The expression can read the run's dates (Spec 097) and the context the run has at creation (Spec 017). A retry reuses the values the run recorded. When the run failed before it recorded them, as when an `eval` fails, a retry evaluates every `params[].eval` again.
- A `params[].eval` expression reads the process environment of the run. It reads no root `env` entry and no dotenv value, whatever started the run.
- A run that carries steps of another run takes the values that run recorded for its `params[].eval`, as Computed Parameters in Spec 013 defines.
- What starts, queues, schedules, or dispatches a run evaluates no `params[].eval`, and neither does a load that starts no run, except `dagu dry`, which evaluates them as the run would. Until the run starts, the parameter has no value: a queued run records and shows only the parameters it was given. A positional value keeps its parameter although an earlier one has no value yet. A run that does not wait in a queue gets the parameters as the caller wrote them, so a JSON payload keeps the types of its values.
- A root `env` entry or a `dotenv` path that reads a parameter without a value resolves when the run starts too. No process hands the run an unresolved reference as a value.
- A DAG whose top-level `queue` or map-form `worker_selector` reads a value outside `consts` is the exception, because those fields place the run before it starts. So is a DAG whose `working_dir` does and whose steps name files that Dagu sends to a worker (Spec 035). The process that places the run evaluates the parameters, and the run keeps those values. There too, an expression that references the `dates` or `context` namespace waits for the run, and so does every `params[].eval` after it.
- A run is recorded only after its `queue` and `worker_selector` were resolved with its parameters. A start that did not resolve them fails.
- The `queue` and `worker_selector` of a local sub-DAG resolve when the file loads. One that reads a parameter still to be computed resolves when a step calls the sub-DAG, with the parameters of that call.
- Dagu does not topologically sort parameter declarations and does not retry preserved parameter references after later declarations are processed.
- If parameter declarations form a reference cycle, at least one reference in that cycle cannot resolve under the source-order rule and follows the unresolved-reference rules.

### Precondition Evaluation

`preconditions[].eval` computes the value compared to `expected`.

Rules:

- `eval` is valid only on a precondition entry that also has `expected`.
- `eval` and `condition` are mutually exclusive in the same precondition entry.
- Dagu resolves Dagu-owned references in `eval`, then runs dynamic evaluation.
- The evaluated value is used only for the current precondition comparison.
- The evaluated value is not stored as a parameter, step output, run log, event, or artifact.
- If `eval` fails, checking the precondition is an evaluation error.
- `eval` has no `default` fallback.

### Unresolved Supported References

A supported reference can be valid syntax but have no value when Dagu evaluates the field.
That condition is a passive notice for explicit inspection surfaces.
It is not a validation or execution error by itself.
Dagu must keep the original reference text in the field value.
This rule applies only to unescaped supported reference forms.
Escaped supported-looking text and unsupported braced text must not produce passive notices, except as "Unknown Step Properties" and "Short Step References" below define for unescaped braced text.

The notice must identify the owning field and the original reference text.

Each notice must carry a class.
A notice is a defect when the spec statically cannot resolve the reference. This
includes a reference that names a step, output, context field, or const the spec
does not define, a param that no run can pass, and a reference in a field whose
owning spec does not provide the required lookup scope.
A notice is runtime-only when the reference is well-formed and its availability
depends on runtime values or lifecycle scope.

A runtime-only notice must not be shown as a normal validation warning, because
its availability is a runtime concern rather than a change to the spec.
`dagu validate` must keep runtime-only notices out of its default output and
must report them under `--show-unresolved`.
A defect names something no run can resolve, so `dagu validate` must report it
by default and may present it at warning level.
Neither class changes the exit code: a notice is still not a validation error.
Inspection surfaces that render notices must let a reader tell the two apart.
Current inspection surfaces are `dagu validate`, the DAG spec inspection API response, the Web UI spec editor, and the `warnings` of `dagu_change` ([Spec 022](022-mcp-change-tool.md)), which hold defects only.
Normal run execution must stay silent.
Dagu must not write these notices to run logs, workflow events, status files, history files, artifacts, or DAG-run detail responses.
Other specs that mention passive notices follow this inspection-only behavior.

This rule applies to these misses:

- Unknown const.
- Unknown date.
- Missing param value.
- Undeclared param, as "Undeclared Params" below defines.
- Unavailable env value.
- Missing step output.
- Namespace unavailable in the current phase.
- Step-output reference that cannot resolve because of ordering or ownership.

If a typed field later consumes the preserved text, that field may still fail because the literal text is not valid for that field type.

### Unknown Step Properties

A step property is `stdout`, `stderr`, `exit_code`, `exitCode`, `output`, or `outputs`.
Braced `${<id>.<field>}` text, alone or followed by a longer path, where `<id>` is the id of a top-level step and `<field>` is not a step property, does not read that step.
Dagu preserves it unless the run binds a JSON value named `<id>`.

Inspection reports a runtime-only passive notice with reason `unknown_step_property` for that text when all of these hold:

- Dagu resolves the field and then hands its text to a shell or script interpreter, as for a step `run` string or array entry, or a `condition` that is a command check. A `js` or `template` script, which Dagu passes on as written, gets no notice.
- The field has no `foreach` item scope.
- No param, declared secret, `env` entry in the field's scope, `env` entry of the container the step runs in, or string-form step `output` variable is named `<id>`.

The notice follows the class and visibility rules of "Unresolved Supported References".
It is runtime-only because a value the run supplies, such as a dotenv entry named `<id>`, may still resolve the text.

When step `<id>` is not the owning step and stores captured output through string-form `output`, object-form `output`, or `output_schema`, the notice names `${<id>.output.<field>}`, keeping any longer path, which reads that output.
It names no replacement when the path contains `:`, as in `${<id>.<field>:0:3}` or `${<id>.<field>:-word}`, because a path into captured output supports no such modifier.
It also names none in a DAG-level field or the `init` handler, which resolve before any step runs.

```yaml
steps:
  - id: get_pvc
    run: echo '{"summary":{"succeeded":2}}'
    output: PVC
  - id: read
    depends: get_pvc
    run: echo "${get_pvc.summary.succeeded}"
```

`dagu validate --show-unresolved` reports `${get_pvc.summary.succeeded}` in `steps[1].run` and names `${get_pvc.output.summary.succeeded}`.

### Undeclared Params

A run refuses a param that the DAG does not take, so `${params.NAME}` can be a mistake that validation sees.
Inspection reports it as a defect with reason `unknown_param_name` when the DAG declares at least one named param, in a params list or map or in an inline schema that allows no other property, and `NAME` is none of these:

- a param the DAG declares
- a param its base config declares
- a param Dagu passes itself, such as `WEBHOOK_PAYLOAD`

Otherwise the notice of `${params.NAME}` is runtime-only.
That includes a DAG that declares no named param, an external schema, and an inline schema with `patternProperties` or that composes its properties.
A reference in `params[].eval` keeps its runtime-only notice.

The notice names the declared param that is close to `NAME`, if any.
A `queue` that reads such a param is a load error instead, as the field matrix states.

### Short Step References

`${<id>.<property>}`, alone or followed by a longer path, where `<property>` is a step property, is the short form of a step reference.
It reads the captured output, the published outputs, the exit code, or a log path of a step that the owning step depends on, directly or transitively.
A handler other than `init` reads every step.
Otherwise the text reads the JSON value bound to the name `<id>`, and without one Dagu preserves it.

The short form creates no inferred dependency; [Spec 007](007-value-resolution-steps.md) gives one only to `${steps.<id>.outputs.<name>}`.

Because the text can also belong to a value that only a run supplies, inspection reports it only where a mistake is nearly certain.
Each of these notices is a defect:

| Reason | Reported when |
| --- | --- |
| `unknown_step_id` | No step has the name or id `<id>`, and `<id>` is close to the id of a top-level step other than the owning step. The notice names the reference with that id. |
| `unknown_output_name` | Step `<id>` exists, and the field after `.output` or `.outputs` is not among the fields it publishes. The notice names the close field, if any. |
| `missing_dependency` | Step `<id>` exists, and the owning top-level step does not depend on it. The notice says to add the dependency, or that the step runs later. |

When more than one reason applies, inspection reports the first in table order.

The fields that a step publishes are known in these cases only:

- `.output` of object-form `output`, or of `output_schema` that lists `properties`, sets `additionalProperties: false`, and has no `patternProperties`
- `.outputs` of a step with declared or derived output names, unless only a run reveals its names, as Spec 007 defines

String-form `output` may hold any JSON, so a field of it is never reported.

Inspection reports none of these notices when:

- The field has no owning step, belongs to the `init` handler, or is a `js` or `template` script, which Dagu passes on as written.
- `<id>` is the owning step.
- A param, declared secret, `env` entry in the field's scope, `env` entry of the container the step runs in, or string-form step `output` variable is named `<id>`.

It reports no `unknown_step_id` in a field with `foreach` item scope.
It reports no `missing_dependency` in a handler, in `foreach.key` or `foreach.collect`, in an agent DAG, whose agent picks the order, or in a build DAG, whose matching file paths add dependencies when a run is planned.

A name is close to another when it is within two edits, an adjacent transposition counting as one, and the edits are at most a third of the length of the name as written.

```yaml
type: graph
params:
  - name: env
    type: string
steps:
  - id: build
    run: ./build.sh
    output: IMAGE
  - id: test
    run: ./test.sh "${build.output}"
  - id: deploy
    depends: build
    run: ./deploy.sh "${params.evn}" "${biuld.output}"
```

`dagu validate` warns about three references:

- `${build.output}` in `steps[1].run`, because `test` does not depend on `build`
- `${params.evn}` in `steps[2].run`, naming `${params.env}`
- `${biuld.output}` in `steps[2].run`, naming `${build.output}`

### Resolution Timing

- Dagu must not pre-render the whole workflow file.

- Dagu resolves each supported field when that field is about to be used.

- Root `consts` resolve while loading the workflow.

- Runtime `params` are available after Dagu builds the run input.

- `dotenv[]` paths resolve before dotenv files are loaded.

- Root and step `container.env_file[]` paths resolve before the files are
  loaded. File contents are not value-resolved.

- Root fields resolve before Dagu uses those fields.

- Root `env` resolves before step execution begins.

- Step precondition fields resolve before checking the precondition.

- Step executor fields resolve before starting the executor.

- Step output fields resolve while collecting outputs.

- Step output references resolve only after the referenced step publishes the output.

- For step-owned fields, unresolved supported references must remain literal before the owning step starts.

### String Insertion

- Dagu performs one value-resolution pass for the field being evaluated.
- Inserted values are data.
- Dagu must not recursively scan an inserted value for more Dagu-owned references or dynamic evaluation syntax during the same field evaluation.

- When Dagu inserts a referenced value into a string field, strings are inserted as written.

- When Dagu inserts a referenced value into a string field, booleans are inserted as `true` or `false`.

- When Dagu inserts a referenced value into a string field, integers are inserted in base-10 decimal form.

- When Dagu inserts a referenced value into a string field, non-integer numbers use base-10 decimal text.
- Non-integer decimal text must use the shortest round-trippable representation.

- If a namespace can expose a non-scalar value, that namespace's owning spec must define the string insertion form for that value before it can be inserted by this spec.

- Dagu does not shell-escape, JSON-escape, URL-escape, or otherwise quote inserted values.
- The owning field and any later runtime interpret the resulting text.

- The params of a sub-DAG invocation keep an inserted value whole.
- When a reference stands in a param value, the child receives the inserted value with its quotes, backslashes, and line breaks, as part of that one param.
- A value that a Dagu-owned reference inserts, such as `${params.text}`, does not expand further. In a value that another reference inserts, such as `$TEXT` or `${TEXT}`, environment variable references can expand in turn.
- This holds for a param with a name, and for each item of params given as an array.
- A reference with a space in it, such as `${NAME:-a b}`, resolves as one, also in params given as a string or an array. The result is not defined when it also holds an apostrophe or another `${...}`, as in `${NAME:-by ${USER}}`, or when it stands in an item without a name and holds `=`.
- In params given as a string, an item without a name that holds no space, tab, line break, or double quote is read as params after its references resolve. It can then hold several params. Any other item without a name keeps the value whole.
- Double quotes around an item within that string only delimit it. They are not part of the item.

- In shell-backed fields, inserted whitespace, quotes, command separators, command substitutions, redirects, glob characters, and other shell-significant text remain part of the shell input.
- Workflow authors must use the quoting, escaping, environment passing, files, or direct-argument execution surface appropriate for the later runtime when inserted data must be treated as data.

### Evaluation Outputs

Field evaluation does not write workflow events, run logs, result files, or artifacts by itself.

When field evaluation succeeds, Dagu gives the evaluated value to the field that asked for it.

## Errors

- A supported Dagu-owned reference that cannot resolve must preserve the original reference text.
- Explicit inspection surfaces must report a passive notice for that preserved reference.
- Braced text that does not match a supported Dagu-owned reference form remains ordinary string content.
- Escaped supported-looking text remains ordinary string content and must not produce a passive notice.

- A preserved value-resolution literal may still fail if the owning typed field cannot accept that literal.
- A dynamic-evaluation failure must fail before the owning field is consumed.
- The exception is `params[].eval` with `default`.
- If `eval` fails and `default` exists, Dagu uses the literal `default` value.

## Examples

Valid references from multiple namespaces:

```yaml
consts:
  - deploy_script: ./scripts/deploy.sh
  - service: api
params:
  - name: environment
    type: string
    required: true
steps:
  - name: deploy
    run: ${consts.deploy_script} ${params.environment} ${consts.service}
```

Unbraced namespace-looking text is ordinary content:

```yaml
steps:
  - name: script
    run: |
      php -r '$params.name = "literal"; echo $params.name;'
```

Escaped Dagu-looking text is ordinary content:

```yaml
steps:
  - name: script
    run: |
      cat > script.php <<'PHP'
      <?php
      echo '\${steps.build.outputs.image}', PHP_EOL;
      PHP
      php script.php
```

Dagu passes `${steps.build.outputs.image}` to the later PHP interpreter as code text.
The PHP single-quoted string then treats it as literal text.

A step output reference waits for the producing step:

```yaml
steps:
  - id: build
    run: |
      printf 'image=v1.2.3\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image

  - id: deploy
    depends: build
    env:
      IMAGE: ${steps.build.outputs.image}
    run: ./deploy.sh "$IMAGE"
```

Without `depends: build`, Dagu infers the dependency from the reference, as Spec 007 defines.

Parameter value from dynamic evaluation:

```yaml
params:
  - name: build_date
    type: string
    eval: `date +%Y%m%d`
    default: unknown
steps:
  - name: print
    run: echo ${params.build_date}
```

If the command in `eval` succeeds, `${params.build_date}` uses the command output.
If it fails, `${params.build_date}` is `unknown`.

Shell syntax preserved in `run`:

```yaml
steps:
  - name: print
    run: echo "$HOME ${HOME} $(date)"
```

Dagu leaves `$HOME`, `${HOME}`, and `$(date)` in the resolved run text.
The selected shell owns later expansion or command substitution.

Step object-form `output` value resolution:

```yaml
steps:
  - id: publish
    output:
      label: "release-${params.version}"
```

The string value `"release-${params.version}"` is a string leaf.
Dagu resolves `${params.version}` when publishing the step output.
