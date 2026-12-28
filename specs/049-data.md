# Spec 049: Data Actions

The data actions read structured data, such as JSON or CSV, and write the part or the format that a workflow
needs:

- `data.convert` changes the format of the data.
- `data.pick` takes one value out of it.
- `data.filter` keeps the rows of a list that meet conditions. It can also sort them and limit their number.

## Scope

This spec defines the keys, the results and the errors of the three actions. It does not define the language of
`select`, which is [jq](https://jqlang.org).

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| `jq.filter`, for jq programs that give several results | [Spec 058](058-jq-filter.md) |
| `js.run`, for logic that these actions do not offer | [Spec 078](078-js-run.md) |
| Excel workbooks | [Spec 077](077-xlsx.md) |
| Reading rows from a web page | [Spec 072](072-browser.md#extracting-data) |
| References such as `${params.MAX_PRICE}` | [Spec 003](003-value-resolution.md) |

## Goal

A workflow often needs to change a format, read one field, or drop rows. The data actions do this without a script
and without another program on the host.

`data.filter` also understands values as people write them. It can compare the price `4,280万円` with a number, so
the workflow needs no code that parses the price.

## Input

These keys say what an action reads. They are the same for all three actions:

| Key | Type | Meaning |
| --- | --- | --- |
| `from` | string | Required. The format of the input: `json`, `yaml`, `csv`, `tsv` or `text`. |
| `data` | any | The input itself. |
| `input` | string | The path of a file that holds the input. A relative path starts at the working directory of the step. |
| `has_header` | boolean | Whether the first row of `csv` or `tsv` input holds the names of the columns. The default is `true`. |
| `columns` | list | The names of the columns, for `csv` or `tsv` input without a header row. |
| `delimiter` | string | The character between the cells of `csv` and `tsv`. The default is a comma for `csv` and a tab for `tsv`. |

A step has either `data` or `input`. Both, or neither, is a validation error.

A string in `data` is text in the format `from`. So with `from: json`, the string `'{"age":30}'` is an object with
the field `age`. With `json` and `yaml`, `data` can also be a YAML list or map, which the action takes as it is.

With `from: text`, the whole input is one text.

### Rows of CSV and TSV input

The input becomes a list of rows. Each row is an object that has the names of the columns as its fields. The names
come from the header row, or from `columns` when `has_header` is `false`. Without any names, each row is a list of
its cells.

Every cell is text, also one that looks like a number. All rows need the same number of cells. Otherwise the
step fails.

## Output

An action writes its result to the stdout of the step. A later step reads it as it reads the stdout of any step,
for example through `output`.

These keys say how the result is written. They are the same for all three actions:

| Key | Type | Meaning |
| --- | --- | --- |
| `to` | string | The format of the result, one of those that `from` takes. Required for `data.convert`. The default of the other actions is `json`. |
| `columns` | list | The columns of `csv` or `tsv` output, in order. By default, the output has every column, sorted by name. |
| `headers` | boolean | Whether `csv` or `tsv` output starts with the names of the columns. The default is `true`. |
| `delimiter` | string | As for the input. One value applies to both. |

The fields of an object are sorted by name in every format.

| Format | What the action writes |
| --- | --- |
| `json` | Indented JSON, with a newline at the end |
| `yaml` | YAML |
| `csv`, `tsv` | One line for each entry of a list. The entries are all objects, or all lists of cells. |
| `text` | A string as it is, null as nothing, and any other value as JSON on one line. No newline is added. |

In a cell of `csv` or `tsv`, null is empty, and a list or an object is JSON. When the entries are lists, their
cells keep their order, and `columns` only adds the header row.

## References

`from`, `to`, `limit`, `delimiter`, and the keys that are `true` or `false`, must be written in the DAG file. A
reference in one of them is a validation error. The other keys can hold references, which Dagu replaces when the
step starts.

## Errors of every data action

These mistakes are validation errors. The error names the key:

- `from` is missing.
- `from` or `to` is not a known format.
- `delimiter` is not a single character.
- `with` has a key that no data action defines.

Dagu reads the input only when the step runs. These problems then fail the step:

- The file of `input` cannot be read.
- The input is not valid in the format `from`, such as malformed JSON. The error names the format.
- `from` is `csv` or `tsv`, and `data` is not a string.
- `to` is `csv` or `tsv`, and the result is not a list of objects or a list of lists.

## `data.convert`

`data.convert` writes its whole input in another format. This step turns CSV into JSON:

```yaml
steps:
  - id: users
    action: data.convert
    with:
      from: csv
      to: json
      data: |
        name,age
        alice,30
        bob,25
```

The step writes:

```json
[
  {
    "age": "30",
    "name": "alice"
  },
  {
    "age": "25",
    "name": "bob"
  }
]
```

**Keys.** `to` is required. The other keys are those of [Input](#input) and [Output](#output).

**Result.** The stdout is the input in the format `to`.

**Errors.** A missing `to` is a validation error that names the key.

## `data.pick`

`data.pick` writes one value of its input. This example reads the name of a user, and the next step uses it:

```yaml
steps:
  - id: user
    action: data.pick
    with:
      from: json
      data: '{"user": {"name": "alice", "age": 30}}'
      select: .user.name
      raw: true
    output: USER_NAME

  - depends: [user]
    run: echo "Hello $USER_NAME"
```

The first step writes `alice`.

**Keys.** The action has two keys besides those of [Input](#input) and [Output](#output):

| Key | Type | Meaning |
| --- | --- | --- |
| `select` | string | Required. A jq expression that finds the value, such as `.user.name` or `.items[0].id`. When it gives several results, the action uses the first. |
| `raw` | boolean | Whether to write the plain value, without the quotes of JSON. The default is `false`. |

**Result.** The stdout is the value, as JSON or in the format `to`. With `raw: true`, it is the plain value:

| Value | With `raw: true` | As JSON |
| --- | --- | --- |
| The text `alice` | `alice` | `"alice"` |
| A number or a boolean | `30` | `30` |
| Null | Only the newline | `null` |
| A list or an object | JSON on one line | Indented JSON |

Both forms end with one newline. A path to a field that does not exist gives null, as in jq, and the step succeeds.

**Errors.** A missing `select` is a validation error that names the key. So is `raw: true` together with `to`. An
expression that is not valid jq, or that gives no result, fails the step when it runs.

## `data.filter`

`data.filter` reads a list of rows and keeps those that meet every condition. A row is an object, such as an entry
of a JSON list or a line of a CSV file with a header.

This step looks for homes that cost at most 70 million yen and were built in June 1981 or later. The prices use
the Japanese units 万, which is ten thousand, and 億, which is a hundred million:

```yaml
params:
  - MAX_PRICE: 70000000

steps:
  - id: homes
    action: data.filter
    with:
      from: json
      data:
        - { name: Tenma, price: "4,280万円", built: "1983年5月" }
        - { name: Honmachi, price: "6,800万円", built: "1990-10" }
        - { name: Umeda, price: "1億2,000万円", built: "2008年1月" }
        - { name: Juso, price: "3,200万円", built: "1979/3" }
        - { name: Tenroku, price: "not decided", built: "1985年4月" }
      where:
        price: { max: "${params.MAX_PRICE}" }
        built: { from: "1981-06" }
      sort: -price
```

Umeda costs too much, Juso is too old, and Tenroku has no price to compare. The step writes the other two, with
the highest price first:

```json
[
  {
    "built": "1990-10",
    "name": "Honmachi",
    "price": "6,800万円"
  },
  {
    "built": "1983年5月",
    "name": "Tenma",
    "price": "4,280万円"
  }
]
```

### Keys of `data.filter`

The action has these keys besides those of [Input](#input) and [Output](#output):

| Key | Type | Meaning |
| --- | --- | --- |
| `where` | map | Required. The [conditions](#conditions). |
| `select` | string | A jq expression that finds the list of rows, such as `.items`. Without it, the input itself is the list. When the expression gives several results, the action uses the first. |
| `sort` | string or list | The fields to [sort](#sorting) by. Without it, the rows keep the order of the input. |
| `limit` | integer | The most rows to keep, after sorting. The default, 0, keeps every row. |

### Conditions

`where` maps a field of the rows to its condition. A row is kept when the conditions of all these fields hold.

A condition has one or more operators, each with a bound. In `{ max: 70000000 }`, the operator is `max` and the
bound is `70000000`. The operator decides whether the value of the field is read as a number, a date or text:

| Operator | Reads the value as | Holds when |
| --- | --- | --- |
| `min` | A number | The number is the bound or more. |
| `max` | A number | The number is the bound or less. |
| `from` | A date | The date is the bound or later. |
| `to` | A date | The date is the bound or earlier. |
| `within` | A date | The date is at most this many days before the day on which the step runs. The bound is `7d` or `7` for days, or `2w` for weeks. A date after that day holds too. |
| `is` | Text | The text equals the bound. |
| `any` | Text | The text contains at least one of the words in the bound. |
| `none` | Text | The text contains none of the words in the bound. |

One field can have several operators that read the same kind of value, such as `min` and `max`. All of them must
hold. Operators that read different kinds are a validation error.

The operators `from` and `to` compare dates. They have nothing to do with the keys `from` and `to` of the step,
which name formats.

### How a value is read

**Numbers.** The first number in the value counts:

- Commas that group digits are dropped, and full-width digits count as normal digits.
- The units 千 (thousand), 万 and 億 multiply the number, so `1億2,000万円` is 120000000. No other unit counts:
  `1.5M` is 1.5.
- Other text is ignored, so `徒歩4分` ("4 minutes on foot") is 4.

**Dates.** One date in the value counts: the first one of a Japanese era, or else the first one with a month, or
else the first year alone. It can have these forms:

| Date | Forms |
| --- | --- |
| A day | `2026/11/12`, `2026-11-12`, `2026.11.12`, `2026年11月12日` |
| A month | `2026/11`, `2026-11`, `2026年11月` |
| A year | `2026年`, or `2026` when the value has no other text |
| A date of a Japanese era | `昭和58年5月`, which is May 1983 |

A date that does not start with the year, such as `11/12/2026`, is not read. Nor is a day that does not exist. A
value that names only a month or a year counts as its first day.

**Text.** The whole value counts. Full-width letters and digits equal the normal ones. Spaces at both ends are
ignored, and several spaces count as one. Upper case and lower case differ.

`any` and `none` find a word anywhere in the text, also inside a longer word. A field that the row does not have
is an empty text, so `none` holds for it.

**Values that cannot be read.** When a condition needs a number or a date and the value has none, the row is left
out. The same holds for a row without the field. The [stderr](#result-of-datafilter) reports such rows.

### Bounds

The bound of `min`, `max`, `from` and `to` is read like a value, so `max: 7,000万` works too.

- **Dates.** The bound of `to` includes the whole month or year that it names: `to: 1990-10` ends on October 31.
- **Words.** The bound of `any` and `none` is a list of words, or a text with a comma between the words, such as
  `any: Kita, Chuo`. The Japanese comma `、` works too.
- **No limit.** A bound that is an empty text, null or an empty list sets no limit. A field with no other bounds
  has no condition.

An empty text inside a list is no empty bound. It is a word that every text contains, so `none: [""]` drops every
row. Write a reference that can be empty without a list, such as `none: ${params.AREAS}`.

The rule about an empty bound lets a parameter turn a condition on. Here, every address passes until a run sets
`AREAS`:

```yaml
params:
  - AREAS: ""

steps:
  - id: homes
    action: data.filter
    with:
      from: json
      input: homes.json
      where:
        address: { any: "${params.AREAS}" }
```

### Sorting

`sort` is a field or a list of fields. The lowest number, the earliest date or the first text in the alphabet comes
first. A `-` before a field reverses this order. In `sort: [area, -price]`, the price decides the order of rows
with the same area. Rows that are equal in all these fields keep the order of the input.

A field with a condition is compared as its condition reads it. Any other field is compared as dates, numbers or
text, whichever most of its values are. A value that does not read as that kind comes last, in both directions.

### Result of `data.filter`

The stdout is the list of the kept rows, in the format `to`. The values stay as they are in the input. When no row
is kept, the list is empty and the step succeeds.

The stderr says how many rows were kept, after `limit`. For each field with values that could not be
read, it also gives the number of rows and one such value. The example above writes:

```text
data.filter: kept 2 of 5 rows
data.filter: left out 1 rows whose price did not read as a number, such as "not decided"
```

A row counts for only one field, and not at all when another condition left it out first.

### Errors of `data.filter`

These mistakes are validation errors. The error names the key or the field:

- `where` is missing or empty.
- A field in `where` has an unknown operator, or none.
- A field has operators that read different kinds of value.
- A bound does not read as a number, a date or a number of days, as its operator needs.
- `limit` is negative.

These problems fail the step when it runs:

- A bound with a reference does not read as its operator needs, once the reference is replaced.
- `select` is not valid jq, or gives no result.
- The input, or what `select` finds, is not a list of objects.
