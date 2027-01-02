# Spec 005: Parameters

A parameter is a value that a workflow takes from outside each time it starts, such as the version to deploy. A
workflow is a YAML file, called a DAG. This spec defines how a DAG declares its parameters, and how its steps read
them.

This is the file `release.yaml`:

```yaml
params:
  - name: environment
    enum: [staging, prod]
    default: staging
  - name: message
    required: true

steps:
  - id: deploy
    run: ./deploy.sh ${params.environment}
  - id: announce
    depends: deploy
    run: ./announce.sh "$message"
```

This command starts it. The values for the parameters come after `--`:

```sh
dagu start release.yaml -- environment=prod message="It's done"
```

- `deploy` runs `./deploy.sh prod`. Dagu replaces the reference `${params.environment}` before the command starts.
- `announce` passes `It's done` to the script as one argument. Each parameter is also an environment variable, and here
  the shell reads it.

Without `environment=prod`, `deploy` gets the default `staging`. Without a message, the run does not start.

## Scope

This spec defines:

- how to declare a parameter, and which types it can have
- which value a parameter gets in a run
- the ways to read a parameter, and which one to use
- what a reference gives when the parameter has no value

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| All kinds of references, which fields can hold them, and the notices about references without a value | [Spec 003](003-value-resolution.md) |
| Environment variables | [Spec 006](006-value-resolution-env.md) |
| `eval`, which computes the value of a parameter | [Spec 003](003-value-resolution.md#computed-parameters), [Spec 011](011-dynamic-evaluation.md) |
| How the command line gives values | [Spec 076](076-cli-run-params.md) |
| How a schedule gives values | [Spec 063](063-schedule.md) |
| How a step gives values to a child run | [Spec 003](003-value-resolution.md#params-of-a-child-run) |

## Terms

- **Reference**: text in a field that Dagu replaces with a value, such as `${params.name}`.
- **Caller**: the person or the program that starts a run, such as a user, a schedule or a step of another DAG.
- **Child run**: a run of a DAG that a step of another run starts.

## Declaring a parameter

`params` at the top level of the DAG is a list with one entry for each parameter:

```yaml
params:
  - name: version
    description: The tag to deploy, such as v1.4.2
    pattern: '^v[0-9.]+$'
    required: true
  - name: replicas
    type: integer
    minimum: 1
    maximum: 10
    default: 2
```

| Key | Meaning |
| --- | --- |
| `name` | Required. The name starts with a letter and contains only letters, digits and `_`. Upper and lower case matter. |
| `type` | `string`, `integer`, `number` or `boolean`. Without it, the type is `string`. |
| `default` | The value when the caller gives none: a text, a number or a boolean. With nothing after it, `default:` is an empty text, which fits only a `string`. |
| `eval` | Computes the value when the caller gives none. |
| `required` | `true` refuses a run in which the parameter has no value. An empty text is a value. |
| `enum` | The list of the allowed values. |
| `minimum`, `maximum` | The limits of an `integer` or a `number`. |
| `min_length`, `max_length` | The fewest and the most characters of a `string`. `min_length: 1` refuses an empty text. |
| `pattern` | A regular expression (RE2) for a `string`. It can match a part of the text. To check the whole text, start it with `^` and end it with `$`. |
| `title`, `description` | The label and the help text in the web UI, when a person starts a run. |

These mistakes are errors when Dagu loads the DAG:

- a name that is not valid, or that two parameters have
- an entry with a `name` and no other key
- an unknown key, or a limit that does not fit the type, such as `minimum` for a `string`
- a `default` that does not fit the type or a limit

Do not take a name that programs use for a variable, such as `PATH`. The parameter would replace that variable in the
steps.

Declare the parameters in each DAG. The base config, a file with settings that all DAGs inherit, does not support
`params`, and `dagu validate` warns about it.

### Short form

A parameter that needs only a default can be written as `name: value`:

```yaml
params:
  - environment: staging
  - replicas: 2
```

- The type is always `string`. So a caller can also start this DAG with `replicas=many`.
- A name with no value, such as `- environment:`, has an empty text as its default.
- Dagu also accepts `name=value`, as entries of the list or in one text, such as
  `params: environment=staging replicas=2`. A value with spaces needs double quotes around it.

### Lists and objects

To take a list or an object, write `params` as a JSON Schema:

```yaml
params:
  type: object
  properties:
    environment:
      type: string
      default: staging
    hosts:
      type: array
      items: { type: string }
  required: [hosts]

steps:
  - id: deploy
    run: ./deploy.sh "$environment" "$hosts"
```

After `dagu start deploy.yaml -- 'hosts=["web1","web2"]'`, the script gets the texts `staging` and `["web1","web2"]`.

- The caller gives each value by its name.
- The caller can use only the names in `properties`, unless the schema allows others.
- A schema can also be a file or a URL. `params` then has the key `schema` with the path or the URL, and the key
  `values` with the defaults.
- `${params.limits.cpu}` is not a reference. To read one field of an object, write `${limits.cpu}`
  ([Spec 003](003-value-resolution.md#fields-of-json-variables)).

## Types and their values

The type decides which values are valid. A step always gets the value as text:

| Type | Valid values | Text that a step gets |
| --- | --- | --- |
| `string` | Every text | The text as it is |
| `integer` | Whole numbers | The digits: `7` for `007` |
| `number` | Numbers | The shortest form: `1.5` for `1.50`, and `1000` for `1e3` |
| `boolean` | `true` and `false`, in upper or lower case | `true` or `false` |
| List or object, in a JSON Schema | JSON | The JSON |

`yes` and `1` are not valid for a `boolean`.

YAML changes some values without quotes before Dagu sees them. To keep a `default` such as `"1.50"` exactly, use the
type `string` and put quotes around the value.

## Which value a parameter gets

A parameter gets the first of these that exists:

1. the value from the caller
2. the result of `eval`
3. the `default`

The value from the caller and the `default` are data. Dagu replaces no reference in them, and runs no command.

The run does not start in these cases, and the error names the parameter:

- The caller gives a name that the DAG does not declare.
- A value does not fit the type or a limit.
- A required parameter has no value.

When a step starts a child run with such a mistake, the step fails.

A parameter is not a place for a password or a token, because Dagu stores the values with the run and shows them in
the history. Use `secrets` instead ([Spec 069](069-secrets-providers.md)).

## Reading a parameter

| Written as | Value |
| --- | --- |
| `${params.name}` | The parameter `name` |
| `$name`, `${name}` | The environment variable that Dagu sets for the parameter `name` |
| `${params}`, `$DAG_PARAMS_JSON` | [All parameters, as JSON](#all-parameters-as-json) |
| `$1`, `$2` | [Parameters without a name](#parameters-without-a-name), by their position |

Which one to use depends on the field:

- **In `run`**, write `"$name"`, with the double quotes. `${params.name}` is safe there only for some parameters.
  [The next section](#values-in-a-shell-command) explains why.
- **In all other fields**, write `${params.name}`.

These rules apply to `${params.name}`:

- **Braces.** `$params.name` is not a reference, and Dagu does not replace it. In `run`, the shell reads `$params` as an
  empty variable, so `.name` is left.
- **Own DAG.** A reference reads only the parameters of its own DAG. A child run cannot read the parameters of its
  parent this way. The step that starts it passes them on in `with.params`.
- **Same name in `env`.** When `env` of the DAG sets a variable with the name of the parameter, `$name` gives the value
  from `env`. `${params.name}` still gives the parameter.

[Spec 003](003-value-resolution.md#escaped-dagu-references) defines how to write text that only looks like a reference.

### Values in a shell command

In `"$message"`, the shell reads the variable while the command runs. The value stays one piece of data, whatever
characters it contains.

`${params.message}`, `${params}` and `$1` work differently. Dagu writes the value into the command, and the shell then
reads it as a part of the command. A space can split the value, and the shell runs a command that the value contains.
Quotes around the reference do not prevent this ([Spec 003](003-value-resolution.md#shell-commands)).

So use these forms in a shell command only when the declaration limits the value, by one of these:

- the type `integer`, `number` or `boolean`
- an `enum` in which no value has a space or a special character
- a `pattern` for the whole text that allows no special characters, such as `^[a-z0-9-]+$`

In these places, Dagu writes `$name` into the command too, so limit the value in the same way:

- a command that runs in a container or over SSH
- a script for another interpreter, such as `python3`

[Spec 006](006-value-resolution-env.md#plain-variables-in-run) defines the rules for `run`.

### All parameters as JSON

`${params}` and `$DAG_PARAMS_JSON` give the same text. It is an object with all parameters that have a value, and each
value is a text:

```json
{"environment":"prod","replicas":"2"}
```

There is one exception. When the caller gives all parameters as one JSON text, as the web UI does, `${params}` is that
text without a change:

- Parameters that the caller left out are missing, also when they have a default.
- Values can be numbers, and the whole text can be a list.

`${params.name}` does not depend on how the caller gives the values. Prefer it when a step needs only some of them.

## Parameters without a value

An optional parameter has no value when the caller gives none, and the DAG sets neither a `default` nor an `eval`. This
table shows what a step then gets, and compares it with two similar cases:

| Case | `${params.name}` | `$name` in `run` |
| --- | --- | --- |
| The parameter has no value | The text stays as it is | Empty |
| The value is an empty text | Empty | Empty |
| The DAG does not declare the name | The text stays as it is, and `dagu validate` [warns about it](003-value-resolution.md#undeclared-params) | Empty |

Text that stays can make the step fail. In `run`, most shells refuse it with `bad substitution`.
[Spec 003](003-value-resolution.md#unresolved-references) lists the other cases. To avoid this, give a parameter that
the caller can leave out a default, such as `default: ""`.

In a run without any parameters, `${params}` stays as it is too.

## Parameters without a name

`params` can also be a text that contains only values. The steps then read them by their position:

```yaml
params: orders.csv report.json

steps:
  - id: convert
    env:
      - INPUT: $1
      - OUTPUT: $2
    run: ./convert.sh "$INPUT" "$OUTPUT"
```

The caller gives the values in the same order. After `dagu start convert.yaml -- july.csv`, `$1` is `july.csv`, and `$2`
keeps the default `report.json`.

- `${params.1}` is not a reference. Write `$1` or `${1}`.
- `$1` never reads a parameter with a name.
- A caller can also give values without a name to a DAG whose `params` is a [list with `name`](#declaring-a-parameter).
  They fill the parameters in the order of the list. In the [short form](#short-form), they do not: there, only `$1`
  reads such a value.
- More values than the DAG declares are an error. A DAG without `params` accepts any number of values.
- In `run`, Dagu also replaces the `$1` in a function of the script, which normally is the argument of the function.
  Single quotes keep it, as in `awk '{print $1}'`.

Prefer names in a new DAG. They tell the caller what a value means, and only they can have a type and limits.

## Where a reference does not work

In these places, `${params.name}` and `${params}` stay as text:

- **`consts`**, because constants get their values before the parameters. To build a value from a parameter, use `env`.
- **The declaration of a parameter**, such as its `default`. Only `eval` can hold references, and it reads the
  parameters listed above it.
- **Fields that Dagu keeps as written**, such as `name` and `description`.
  [Spec 003](003-value-resolution.md#fields-that-stay-as-written) lists them.
