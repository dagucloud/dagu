# Spec 077: XLSX Actions

An xlsx step reads or writes an Excel workbook, without Excel and without a script. It can read the rows of a
sheet, write results back into those rows, fill in a template, or find the fields of a form.

## Scope

This spec defines:

- the actions `xlsx.*`, with their keys, results and errors
- which rows and columns a step reads, and how cells become values
- how values become cells, and what a write leaves as it was
- what happens when another program or another step uses the same workbook
- what a model sees when a step looks for the fields of a form
- the commands `dagu xlsx`
- what `dagu dry` checks for an xlsx step

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The MCP read target `workbook`, with which a client looks at a workbook on the server | [Spec 021](021-mcp-read-tool.md#workbooks) |
| `foreach`, which runs steps for each row | [Spec 018](018-parallel-and-foreach.md#foreach) |
| Model providers, their options and their API keys | [Spec 059](059-chat-completion.md#model) |
| `dagu dry` for every kind of step | [Spec 064](064-dry-run-step-checks.md) |
| Artifacts, the files that Dagu keeps with a run | [Spec 051](051-artifact.md) |
| Steps that work a desktop application, such as Excel itself | [Spec 074](074-computer.md) |

These are out of scope:

- the formats `.xls` and `.ods`, and Google Sheets
- macros, charts, images, pivot tables, conditional formatting, and the data validation rules of the workbook. A
  write keeps charts, images and the formatting that it does not touch.
- file locks in folders that a service synchronizes between computers
- a sheet that does not fit into memory

## Goal

Many teams keep their work in a workbook: orders to submit, invoices to check, expenses to report. A workflow can
take such a workbook as its input, act on each row, and write the result back into the same row.

A second run is safe. It skips the rows that are done. When someone moved the rows in the meantime, the step fails
instead of writing into the wrong ones.

This workflow submits each order whose Status is empty, and writes the answer into the Status column:

```yaml
steps:
  - id: read
    action: xlsx.read
    with:
      path: ~/Inbox/orders.xlsx
      sheet: Orders
      where: { Status: "" }

  - id: each
    depends: read
    foreach:
      items: ${steps.read.outputs.rows}
      key: ${foreach.item.order_id}
      steps:
        - id: submit
          action: http.request
          with:
            method: POST
            url: https://erp.example.com/orders
            body: ${foreach.item}
            format: json
      collect:
        order_id: ${foreach.item.order_id}
        status: ${steps.submit.outputs.status_code}
    output: RESULTS

  - id: mark
    depends: each
    action: xlsx.update_rows
    with:
      path: ~/Inbox/orders.xlsx
      sheet: Orders
      key: order_id
      rows: ${RESULTS}
      set:
        Status: status
      wait_for_unlock: 5m
```

`mark` finds each row by its `order_id`. When the server rejects an order, the run ends as partially succeeded. The
order is then not in the results that `mark` writes, so its Status stays empty and the next run submits it again.

`wait_for_unlock` gives a person who has the workbook open five minutes to close it.

## Terms

- **DAG**: a workflow, written in a YAML file. Each execution of it is a run.
- **Workbook**: an Excel file. It has one or more sheets.
- **Header row**: the row whose cells name the columns. Each of these names is a **header**.
- **Data rows**: the rows below the header row.
- **Named range**: a name that the workbook gives to a cell or to a block of cells.
- **Table**: a block of cells that someone turned into an Excel table. It has a name.
- **Cached value**: the last result of a formula, as the workbook stores it.
- **Pinned type**: the type that a step requires for a column or a field, for example with `types`.
- **Writer**: an action that changes a workbook: `xlsx.write`, `xlsx.append`, `xlsx.update_rows`,
  `xlsx.write_cells` or `xlsx.sheet`.

## Actions

Each action has its own section, which shows an example, the keys, the result and the errors:

| Task | Action |
| --- | --- |
| Read the rows of a sheet | [`xlsx.read`](#reading-rows) |
| List the names of the sheets | [`xlsx.list_sheets`](#listing-sheets) |
| Learn which sheets, columns and values a workbook has | [`xlsx.info`](#describing-a-workbook) |
| Check the rows of a sheet against rules | [`xlsx.validate`](#validating-rows) |
| Export a sheet to a CSV or JSON file | [`xlsx.convert`](#converting-to-csv-or-json) |
| Find the fields of a form, such as a quote, whatever its layout | [`xlsx.extract`](#extracting-fields-from-a-form) |
| Create a workbook, or replace the content of a sheet | [`xlsx.write`](#writing-a-sheet) |
| Add rows at the end of a sheet | [`xlsx.append`](#appending-rows) |
| Write results into existing rows | [`xlsx.update_rows`](#updating-rows) |
| Fill in a template, cell by cell | [`xlsx.write_cells`](#writing-cells) |
| Add, copy, rename or delete a sheet | [`xlsx.sheet`](#changing-sheets) |

### The workbook file

Every action takes these two keys:

| Key | Meaning |
| --- | --- |
| `path` | Required. The workbook, a file that ends in `.xlsx` or `.xlsm`. A path that starts with `~` is in the home directory. A relative path is in the working directory of the step. |
| `password` | The password of a protected workbook. A write keeps the protection. |

Every action fails when it cannot open its workbook, with one of these messages. The section of an action lists its
other errors.

| Case | Message |
| --- | --- |
| The file does not exist. | `<name>: workbook not found` |
| The file has another ending. | `<name>: only .xlsx and .xlsm workbooks are supported; save as .xlsx` |
| The path is a folder. | `<name>: is a directory` |
| The file is not a workbook. | `<name>: not a valid .xlsx workbook: <reason>` |
| The password is missing or wrong. | `<name>: workbook password is missing or incorrect` |
| The file is protected in another way than the agile or the standard encryption of ECMA-376. | `<name>: workbook encryption is not supported` |

### Results and messages

Each action has a fixed set of outputs. A later step reads one as `${steps.<id>.outputs.<name>}`. A step that
declares outputs of its own, with `output`, `outputs` or `stdout.outputs`, fails validation.

The step also writes for people:

- One line on stdout sums up what it did, such as `Read 3 rows from orders.xlsx Orders!A1:F4`.
- Each warning is a line on stderr that starts with `warning: `. The output `warnings` has the same texts.

A step that fails publishes no outputs. An error about a cell names the workbook, the sheet and the cell:

```text
orders.xlsx Orders!D17: expected number, found "N/A"
```

### Validation errors

`dagu validate` reports these mistakes, and a run with one of them does not start:

- a missing required key
- an unknown key, or a key of another action, such as `range` on `xlsx.info`
- a value that the key does not accept

When a key holds a reference such as `${params.MODE}`, Dagu checks its value when the step starts.

## Reading workbooks

### Reading rows

`xlsx.read` returns the rows of a sheet as a list, with one object for each row:

```yaml
steps:
  - id: read
    action: xlsx.read
    with:
      path: orders.xlsx
      sheet: Orders
      columns: [{ Invoice No: invoice }, { Amount: amount }, { Status: status }]
      types: { Amount: number }
      where: { Status: { in: [Open, Late] } }
```

A row of the result looks like this. `_row` is the number of the row in the sheet:

```json
{"_row": 2, "invoice": "INV-1", "amount": 1200, "status": "Open"}
```

**Keys**

| Key | Meaning |
| --- | --- |
| `sheet`, `range`, `header`, `columns`, `merged`, `skip_hidden` | Which cells to read. See [Choosing rows and columns](#choosing-rows-and-columns). |
| `types`, `on_type_error`, `trim`, `formulas` | How a cell becomes a value. See [Values of cells](#values-of-cells). |
| `where` | Which rows to keep. See [Filtering rows](#filtering-rows). |
| `stop_at_blank` | `true` stops at the first empty row. |
| `keep_empty_rows` | `true` keeps the empty rows at the end. |
| `max_rows` | The most rows to read, 5000 by default |

**Empty rows.** A row is empty when all its cells are empty. The step drops empty rows at the end of the sheet. An
empty row between two others stays in the list, with null values.

**Limits.** Two limits can shorten the list. Each one sets `truncated` and adds a warning:

- **Rows.** `max_rows` counts the rows in the result, without the empty ones. With `keep_empty_rows`, it counts all.
- **Size.** The rows must fit into 900 KiB of JSON, or into `max_output_size` of the DAG less 64 KiB when that is
  smaller. The step leaves out rows from the end.

**Result**

| Output | Meaning |
| --- | --- |
| `rows` | The rows. Each maps the names of the columns to values, and has `_row`. |
| `count` | The number of rows in `rows` |
| `headers` | The names of the columns, in order |
| `sheet` | The sheet that the step read |
| `range` | The block that the step read, with its header row, such as `Orders!A1:F120` |
| `warnings` | The warnings |
| `truncated` | `true` when a limit left out rows |

**Errors.** The step fails when the sheet, the range or a column does not exist, and when a cell does not fit its
pinned type.

#### Filtering rows

`where` maps a column to a condition. A row must meet all of them:

| Condition | Keeps a row when the cell |
| --- | --- |
| `Open`, or `{ eq: Open }` | has this value |
| `""` | is empty |
| `{ ne: Done }` | has another value, or is empty |
| `{ in: [Open, Late] }` | has one of these values |

Two values that both read as numbers are compared as numbers, so `7` matches the text `"7"`. Here `1,000`, `¥1,000`,
`1,000円` and full-width digits read as numbers too, but no other [Japanese form](#japanese-text-under-a-pinned-type).
All other values are compared as text, without the spaces around it.

### Listing sheets

`xlsx.list_sheets` returns the names of the sheets. It has no keys except `path` and `password`:

```yaml
steps:
  - id: sheets
    action: xlsx.list_sheets
    with:
      path: orders.xlsx
```

**Result**

| Output | Meaning |
| --- | --- |
| `sheets` | The names, in the order of the workbook |
| `count` | The number of sheets |

### Describing a workbook

`xlsx.info` tells what a workbook contains: its sheets, their columns, and what kind of values each column holds. It
has no keys except `path` and `password`:

```yaml
steps:
  - id: info
    action: xlsx.info
    with:
      path: orders.xlsx
```

**Result**

| Output | Meaning |
| --- | --- |
| `path` | The full path of the workbook |
| `date_system` | `1900` or `1904`: the year from which the workbook counts its days. Dagu reads the dates of both correctly. |
| `sheets` | One entry for each sheet |
| `named_ranges` | The named ranges, each with `name`, `refers_to` and `scope` |
| `warnings` | The warnings. For each sheet, the first 20 and the number of the others. |

An entry of `sheets` looks like this:

```json
{
  "name": "Orders",
  "used_range": "Orders!A1:C4",
  "range": "Orders!A1:C4",
  "header_row": 1,
  "headers": ["Invoice No", "Amount", "Status"],
  "types": {"Invoice No": "string", "Amount": "integer", "Status": "string"},
  "row_count": 3,
  "columns": [
    {"name": "Invoice No", "type": "string", "filled": 3, "blank": 0, "distinct": 3},
    {"name": "Amount", "type": "integer", "filled": 3, "blank": 0, "distinct": 3,
     "min": 500, "max": 1200, "odd": 1, "odd_cells": [{"cell": "B4", "text": "n/a"}]},
    {"name": "Status", "type": "string", "filled": 3, "blank": 0, "distinct": 2,
     "values": ["Open", "Done"]}
  ],
  "tables": []
}
```

| Field of a sheet | Meaning |
| --- | --- |
| `name` | The name of the sheet |
| `hidden` | `true` when the workbook hides the sheet |
| `used_range` | From A1 to the last cell that holds something |
| `range` | The block of data that `xlsx.read` would [find](#the-range) |
| `header_row` | The row number of the header row, or 0 for an empty sheet |
| `headers` | The headers |
| `types` | The type of each column: the one that most of its cells have. An empty column is `string`. |
| `row_count` | The number of rows below the header row in `range` |
| `hidden_rows` | The number of data rows that are hidden, by a filter or by hand |
| `columns` | More about each column |
| `profile_truncated` | `true` when the sheet has more than 5000 data rows. `types`, `hidden_rows` and `columns` then cover the first 5000. |
| `tables` | The tables of the sheet, each with `name` and `range` |

A column with both whole numbers and decimals is `number`, and one with both dates and date-times is `datetime`.

| Field of a column | Meaning |
| --- | --- |
| `name`, `type` | The header, and its entry in `types` |
| `filled` | The number of cells that hold a value |
| `blank` | The number of cells that are empty or hold only spaces |
| `distinct` | The number of different values, counted up to 1000 |
| `values` | The different values, when there are at most 12 and one of them repeats. A value over 40 characters is cut and ends in `…`. |
| `min`, `max` | The lowest and the highest number or date |
| `odd` | The number of cells that do not fit the type of the column, even as a [pinned type](#pinned-types). An example is `n/a` in a column of numbers. |
| `odd_cells` | The first three of these cells, each with `cell` and `text` |

`hidden`, `hidden_rows`, `profile_truncated`, `values`, `min`, `max`, `odd` and `odd_cells` are absent when they have
nothing to report.

### Validating rows

`xlsx.validate` checks the rows of a sheet against rules, and lists every problem:

```yaml
steps:
  - id: check
    action: xlsx.validate
    with:
      path: orders.xlsx
      required: [Invoice No, Amount]
      unique: [Invoice No]
      types: { Amount: number }
      allowed: { Status: [Open, Done] }

  - id: review
    depends: check
    action: human.task
    preconditions:
      - condition: ${steps.check.outputs.count}
        expected: "num:>0"
    continue_on:
      skipped: true
    with:
      prompt: Fix the problems in orders.xlsx and continue
```

When `check` finds a problem, the run waits until a person completes `review`
([Spec 031](031-human-task.md)). Without a problem, Dagu skips `review` and the run goes on.

**Rules.** The step needs at least one:

| Key | Rule |
| --- | --- |
| `required` | The header row has these columns. |
| `not_blank` | No row leaves these columns empty. |
| `unique` | No value repeats in these columns. |
| `types` | Each cell of the column fits the [pinned type](#pinned-types). |
| `allowed` | Each cell of the column has one of these values. |

Only `not_blank` complains about an empty cell. The step does not check empty rows.

**Other keys**

| Key | Meaning |
| --- | --- |
| `sheet`, `range`, `header`, `columns`, `merged`, `skip_hidden` | Which cells to check. See [Choosing rows and columns](#choosing-rows-and-columns). |
| `trim`, `formulas` | How a cell becomes a value. See [Values of cells](#values-of-cells). |
| `on_problem` | `warn`, the default: the step succeeds and publishes the problems. `fail`: the step lists the problems on stderr and fails, so it publishes no outputs. |
| `max_problems` | The most problems to list, 1000 by default |

**Result**

| Output | Meaning |
| --- | --- |
| `ok` | `true` when there is no problem |
| `problems` | The problems: first the missing columns, then row by row. They must fit into the [size limit](#reading-rows) of `xlsx.read`. |
| `count` | The number of all problems, also of those that `problems` leaves out |
| `rows` | The number of rows that the step checked |
| `headers`, `sheet`, `range`, `warnings` | As for [`xlsx.read`](#reading-rows) |
| `truncated` | `true` when `problems` leaves out some |

A problem has `code`, `sheet`, `cell`, `row`, `column` and `message`:

| `code` | Example of `message` |
| --- | --- |
| `missing_column` | `column "Amount" not found; headers present: Invoice No, Status` |
| `blank` | `Status is blank` |
| `type` | `expected number, found "N/A"` |
| `duplicate` | `duplicate value "INV-1"; first at row 5` |
| `not_allowed` | `value "Pending" is not one of Open, Done` |

A `missing_column` problem has no `cell` and no `row`. The step skips the other rules for that column.

Each problem is also a line on stderr, such as `problem: Orders!D17: expected number, found "N/A"`.

### Converting to CSV or JSON

`xlsx.convert` writes the rows of a sheet to a file:

```yaml
steps:
  - id: export
    action: xlsx.convert
    with:
      path: orders.xlsx
      sheet: Orders
      output: out/orders.csv
      encoding: shift_jis
      columns: [品名, 数量, 金額]
```

**Keys**

| Key | Meaning |
| --- | --- |
| `output` | Required. The file to write. Its folder must exist. |
| `format` | `csv`, `json` or `jsonl`. Without it, the ending of `output` decides. `.ndjson` counts as `jsonl`. |
| `sheet`, `range`, `header`, `columns`, `merged`, `skip_hidden` | Which cells to export. See [Choosing rows and columns](#choosing-rows-and-columns). |
| `types`, `trim`, `formulas` | How a cell becomes a value. See [Values of cells](#values-of-cells). |
| `encoding`, `delimiter` | Only for CSV. See below. |
| `atomic`, `artifact` | As for a [writer](#rules-for-writers) |

**Files.** The file has every row, without a limit, and has no `_row`:

| Format | Content |
| --- | --- |
| `csv` | A line with the headers, and a line for each row. Dates are ISO text, and booleans are `true` and `false`. |
| `json` | A list of objects. Numbers and booleans keep their type. |
| `jsonl` | One such object on each line |

**CSV.** `delimiter` is one character, a comma by default. `encoding` is one of these:

| `encoding` | File |
| --- | --- |
| `utf-8-bom` | The default. UTF-8 with a byte order mark, a hidden mark at the start. Excel needs it to open the file as UTF-8. |
| `utf-8` | UTF-8 without the mark |
| `shift_jis` | Shift_JIS as Windows uses it. `cp932`, `windows-31j`, `sjis` and `ms932` mean the same. |

**Result**

| Output | Meaning |
| --- | --- |
| `path`, `format` | The file, and its format |
| `count` | The number of rows |
| `sheet`, `range`, `warnings` | As for [`xlsx.read`](#reading-rows) |
| `artifact` | The copy of the file, with `artifact: true` |

**Errors.** The step fails like `xlsx.read`, and when it cannot write the file. A cell that does not fit its pinned
type always fails the step, since there is no `on_type_error` here.

To turn a CSV or JSON file into a workbook, use [`xlsx.write`](#writing-a-sheet) with `input`.

## Extracting fields from a form

`xlsx.extract` reads a sheet that is a form rather than a list, such as a quote, an order or an application whose
layout differs from sender to sender. The author names the fields. A model says which cell holds each field, and the
step reads the value from that cell. So the model can pick a wrong cell, but it can never make up a value.

```yaml
secrets:
  - name: ANTHROPIC_API_KEY
    provider: env
    key: ANTHROPIC_API_KEY

llm:
  provider: anthropic
  model: claude-sonnet-5

steps:
  - id: fields
    action: xlsx.extract
    with:
      path: inbox/quote.xlsx
      instruction: A supplier's quote. Find the quote number, the delivery date and the total amount.
      schema:
        type: object
        properties:
          quote_no: { type: string, description: 見積番号 }
          delivery: { type: string, format: date, description: 納期 }
          total: { type: number, description: 合計金額 }
```

The outputs of this step could be:

```json
{
  "quote_no": "Q-2026-001",
  "delivery": "2026-10-15",
  "total": 123000,
  "cells": {"quote_no": "Sheet1!B2", "delivery": "Sheet1!B3", "total": "Sheet1!B4"},
  "sheet": "Sheet1",
  "warnings": [],
  "source": "model"
}
```

**Keys**

| Key | Meaning |
| --- | --- |
| `instruction` | Required. What to find, in plain words. |
| `schema` | Required. The fields: a JSON Schema with `type: object`, whose `properties` name them. See [Fields](#fields). |
| `sheet`, `range` | The part of the workbook to search: by default, all of the first sheet. See [Choosing rows and columns](#choosing-rows-and-columns). |
| `trim`, `formulas` | How a cell becomes a value. See [Values of cells](#values-of-cells). |
| `send_values` | `false` keeps numbers, dates and booleans away from the model. See [What the model gets](#what-the-model-gets). |
| `cache` | `false` asks the model in every run. See [Replay cache](#replay-cache). |
| `llm` | The model, in place of the `llm` block of the DAG. See [Model](#model). |

**Result**

| Output | Meaning |
| --- | --- |
| One output for each field | The value of the cell, or null when the form does not have the field or its cell is empty |
| `cells` | The cell of each field, or an empty text when the form does not have the field |
| `sheet`, `warnings` | As for [`xlsx.read`](#reading-rows) |
| `source` | `model` when the step asked a model, or `cache` when it used the [replay cache](#replay-cache) |

The line on stdout also gives the number of tokens of all requests:

```text
Extracted 3 fields from quote.xlsx Sheet1 (model, 1234 tokens)
```

**Errors.** These cases fail the step, besides a sheet or a range that does not exist:

| Case | Example of the message |
| --- | --- |
| A cell does not fit the type of its field. | `quote.xlsx Sheet1!B7: expected number, found "n/a"` |
| The part to search is over a [limit](#what-the-model-gets). | `quote.xlsx Sheet1: 2415 cells in Sheet1!A1:H600 is more than 2000; set range to the part of the sheet that holds the fields` |
| A text for the model holds a secret. | `xlsx: with.instruction contains the value of secret SHOP_TOKEN, which would be sent to the model` |
| Every model failed. | `model request failed: anthropic/claude-sonnet-5: ...`, with the reason for each model |

### Fields

The `type` of a property is the [pinned type](#pinned-types) of its cell. The `description` helps the model to find
the field. A property can have one of these types:

| In the property | Pinned type |
| --- | --- |
| `type: string` | `string` |
| `type: string` with `format: date` | `date` |
| `type: string` with `format: date-time` | `datetime` |
| `type: number`, `integer` or `boolean` | The same |
| No `type` | None. The cell keeps [its own type](#types-of-values). |

The names `cells`, `sheet`, `warnings`, `source` and `labels` are reserved. A field with such a name, or with another
type, is a validation error.

### Model

The step uses the `llm` block of the DAG. `with.llm` replaces the whole block. A step with neither is a validation
error. [Spec 059](059-chat-completion.md#model) defines the providers and the
[rules for API keys](059-chat-completion.md#api-key). An xlsx step cannot use a model connection.

**Several models.** When `model` is a list, the step tries the models in order, until one gives an answer that it can
use. A model that cannot start, for example without its API key, counts as failed.

**Unusable answers.** An answer must name one cell for each field, inside the part to search, or say that the form
does not have the field. When the answer is not in the required form at all, Dagu tells the same model once what was
wrong, and the step log shows the answer. When that does not help, or when the answer is unusable in another way, the
step tries the next model. It fails when no model is left.

### What the model gets

| The model gets | The model never gets |
| --- | --- |
| The `instruction`, and the names and descriptions of the fields | Other sheets, and cells outside `range` |
| The name of the sheet, and the range that is in use | Variables of the run |
| The address of each cell that holds something, and whether it is text, a number, a date, a time or a boolean | |
| Whether the cell is bold or has a fill color, and which cells are merged | Screenshots |
| The text of each cell, up to 200 characters | |

With `send_values: false`, the model sees that a cell holds a number, a date or a boolean, but not its value. It still
gets the text of every text cell.

**Limits.** The step fails before it asks a model when the part to search is too large. Set `range` to the part of the
sheet that holds the fields:

| What | Limit |
| --- | --- |
| Cells that hold something | 2000 |
| Size of the text for the model | 200 KB |
| Cells of the searched block, empty ones included | 1,000,000 |

**Secrets.** The step also fails before it asks a model when the `instruction` or a `description` contains the value of
a secret of the DAG with at least four characters. In the text of the cells, Dagu masks such values.

### Replay cache

A supplier sends the same form again and again. With `cache: true`, the default, the step remembers which cells the
model chose, and reads the next form of this layout without a model. The cache has the addresses of the cells and
checksums of labels, but no value or text of the form.

The **layout** is the name of the sheet, the range in use, which cells hold something, their kinds, their bold and fill,
and the merged cells. A **label** is a cell whose text names a field, such as "Total". The step uses the cache when all
of these are true:

- `instruction` and `schema` are the same as before.
- The form has a layout that the step has seen. A form of the same sheet and range also counts when it fills no cell
  that was empty in the seen one. Kinds, bold, fill and merged cells can then differ. A field whose cell is empty is
  null.
- Each label still has the same text at the same place. The step checks every label that the model named, and the
  nearest text to the left of each field or above it.

Otherwise, the step asks the model and remembers the new answer. It does so only when the step succeeds.

A step that uses the cache needs no API key.

**Place.** The host that ran the step keeps the cache, for each DAG and step. Hosts do not share it. A DAG of
another [namespace](102-namespaces.md) with the same name has a cache of its own, and so has a
[library DAG](102-namespaces.md#runs-of-library-dags) in each namespace where it runs.

**Clearing the cache.** These commands clear it on the host where they run. When a worker ran the step, run the command
on the worker:

| Command | What it removes |
| --- | --- |
| `dagu xlsx cache clear <dag>` | The cells of all steps of the DAG |
| `dagu xlsx cache clear <dag> --step <id>` | The cells of one step |
| `dagu rm --history <dag>` | The cells, with the whole history of the DAG. With `--older-than`, they stay. |

Each command clears the cache of the DAG in the namespace that `--namespace` names. For a library DAG, give the
path of its file. On the host of a worker, `--namespace` also takes a namespace that only the runs there know
(see [Workers](102-namespaces.md#workers)).

## Writing workbooks

All writers share the [rules for writers](#rules-for-writers), for example how a value becomes a cell, what they
return, and how `output`, `dry_run` and `wait_for_unlock` work.

### Writing a sheet

`xlsx.write` creates a workbook, or replaces the content of one sheet. This step turns the result of a query into a
report and keeps a copy with the run:

```yaml
steps:
  - id: totals
    action: postgres.query
    with:
      dsn: ${env.REPORTING_DSN}
      query: select customer, sum(amount) as total from orders group by customer

  - id: report
    depends: totals
    action: xlsx.write
    with:
      path: reports/totals.xlsx
      sheet: Totals
      rows: ${steps.totals.outputs.rows}
      columns: [customer, total]
      types: { total: number }
      artifact: true
```

**Keys**

| Key | Meaning |
| --- | --- |
| `rows`, `input` | Required, one of the two. The rows, or a file that has them. See [Rows to write](#rows-to-write). |
| `columns` | The fields to write, in order |
| `format`, `encoding`, `delimiter` | How to read the file `input`. See [Rows to write](#rows-to-write). |
| `sheet` | The sheet to write. The default is the first sheet, or `Sheet1` in a new workbook. A sheet that does not exist is added. |
| `mode` | `replace`, the default, or `append`, which works as [`xlsx.append`](#appending-rows) |
| `header` | `false` writes no header row. The default is `true`. |
| `types` | The type of a column. See [How values become cells](#how-values-become-cells). |
| `style`, `formats` | How the sheet looks. See below. |
| `dry_run`, `atomic`, `wait_for_unlock`, `artifact` | See [Rules for writers](#rules-for-writers). |

**What it replaces.** The step creates a workbook that does not exist, with its folders. In an existing workbook, it
empties the sheet first:

| Goes away | Stays |
| --- | --- |
| Values, formulas, styles and links of the cells | Every other sheet |
| Merged cells | The place of the sheet in the workbook |
| Tables of the sheet | Named ranges, and formulas on other sheets that read this one |
| | A filter on the sheet |

To fill a sheet and keep its look, use `xlsx.write_cells`, `xlsx.update_rows` or `xlsx.append` instead.

**Look.** `style: table`, the default, makes a sheet that is ready to read:

- The header row is bold on a light fill, and stays in view when a person scrolls.
- Each column is as wide as its content, between 8 and 60 characters.
- Each column has a number format that fits its type. Decimals have two places, and dates read `2026-10-01`.

`style: none` writes plain cells. With either style, `formats` sets the Excel number format of a column, such as
`formats: { total: "#,##0", rate: "0.0%" }`.

**Result.** The [outputs of a writer](#result-of-a-writer).

**Errors.** The step fails when Excel does not accept the name of the sheet, and when a value does not fit the type of
its column.

### Appending rows

`xlsx.append` adds rows below the last row of a sheet that holds something:

```yaml
steps:
  - id: log
    action: xlsx.append
    with:
      path: log.xlsx
      sheet: Deliveries
      columns: [date, item, boxes]
      rows:
        - { date: "2026-10-01", item: Paper, boxes: 12 }
        - { date: "2026-10-01", item: Toner, boxes: 2 }
```

When the workbook or the sheet does not exist, or the sheet is empty, the step starts it with a header row, in the look
of `style: table`.

**Keys.** The step takes the keys of [`xlsx.write`](#writing-a-sheet) except `mode` and `style`. It also takes
[`output`](#writing-to-another-workbook).

**Which column a field goes to.** The step compares the name of the field with the header row, the one that `xlsx.read`
would [find](#the-range):

| The header row | The step |
| --- | --- |
| has exactly this name | writes the value in that column. |
| has the name with other capitals or spaces | fails: `column "amount" not found in header row 1; did you mean "Amount"?` |
| does not have the name | adds a column at the right, in the look of the last header. |
| has a name that no field has | leaves the cell empty. |

Rows without names go by position, from column A. These are lists without `columns`, and all rows with
`header: false`. Set `header: false` for a sheet that has no header row. Otherwise the step takes its first row for the
header row.

**Look.** Each new cell takes the style of the cell above it, so a column of dates stays a column of dates. The first
row below the header row gets no style.

**Result.** The [outputs of a writer](#result-of-a-writer).

**Errors.** Besides a name that differs only in capitals or spaces, two fields with the same name fail the step. So
does a [merged cell](#merged-cells) in the way.

### Updating rows

`xlsx.update_rows` writes values into rows that a sheet already has:

```yaml
steps:
  - id: mark
    action: xlsx.update_rows
    with:
      path: orders.xlsx
      sheet: Orders
      key: Invoice No
      rows:
        - { Invoice No: INV-1, result: Done }
        - { Invoice No: INV-2, result: Rejected }
      set:
        Status: result                 # the field "result" of each row
        Reviewed: { value: "yes" }     # the same value for every row
```

**Keys**

| Key | Meaning |
| --- | --- |
| `rows` | Required. A list of objects, in one of the forms of [Rows to write](#rows-to-write). An empty list changes nothing, and the step succeeds. |
| `key` | Required. The column that identifies a row, or `_row` to use only row numbers |
| `key_field` | The field of `rows` that has the key, when it is not named like the column |
| `set` | What to write in which column. See below. |
| `missing` | What to do with a row whose key is not in the sheet: `fail`, `skip` or `append`. The default is `fail`. |
| `sheet`, `header` | The sheet and its header row. See [Choosing rows and columns](#choosing-rows-and-columns). `header: false` is not valid here. |
| `output`, `dry_run`, `atomic`, `wait_for_unlock`, `artifact` | See [Rules for writers](#rules-for-writers). |

**Finding the row.** Each row of `xlsx.read` has its number in `_row`. When an input row has `_row`, the step takes that
row of the sheet and checks that it still has the same key. Without `_row`, it searches the key column. It compares
keys as text without the spaces around them, so 7 and `"7"` are the same key.

| Case | The step |
| --- | --- |
| The row at `_row` has another key. | fails: `orders.xlsx Orders!A17: expected key "INV-17", found "INV-18"; the sheet changed since it was read` |
| Two rows of the sheet have the key. | fails: `key "INV-1" appears at rows 5 and 9` |
| No row has the key, with `missing: fail`. | fails: `key "INV-99" not found` |
| No row has the key, with `missing: skip`. | leaves out the row, with a warning. |
| No row has the key, with `missing: append`. | adds the row at the end with its key, in the look of the row above. |
| Two input rows mean the same row of the sheet. | fails: `rows[0] and rows[2] both address row 17` |

With `key: _row`, the step cannot notice that someone moved the rows. `missing` must then be `fail`, and `key_field` is
not valid.

**`key_field`.** After a read with `columns: [{ Invoice No: invoice }]`, the rows have the field `invoice`. Then set
`key: Invoice No` and `key_field: invoice`. Every input row must have this field, also a row with `_row`.

**`set`.** Each entry maps a column to a field of the row, or to `{ value: <value> }`. Without `set`, each field goes to
the column with the same name, except the key and `_row`. These rules apply:

- The names of the columns must match the headers exactly. A name with other capitals or spaces fails the step.
- A column that does not exist is added at the right.
- An input row without the field leaves its cell as it is. A null empties the cell.
- A field that no input row has fails the step. So does the key column in `set`.
- `{ value: "007", type: string }` also sets the type of the value. See
  [How values become cells](#how-values-become-cells).

**Result.** The [outputs of a writer](#result-of-a-writer). A cell that already has the value does not count as changed.
The number 7 and the text `7` are different values.

### Writing cells

`xlsx.write_cells` writes single cells of an existing workbook. With `output`, it fills in a template and leaves the
template as it was. This step writes one invoice for each order:

```yaml
steps:
  - id: orders
    action: xlsx.read
    with:
      path: orders.xlsx
      columns: [{ Invoice No: invoice }, { Customer: customer }, { Amount: amount }]

  - id: each
    depends: orders
    foreach:
      items: ${steps.orders.outputs.rows}
      steps:
        - id: fill
          action: xlsx.write_cells
          with:
            path: templates/invoice.xlsx
            output: out/invoice-${foreach.item.invoice}.xlsx
            cells:
              Customer: ${foreach.item.customer}
              B7: ${foreach.item.amount}
              B9: { formula: "=B7*1.1" }
            artifact: true
```

**Keys**

| Key | Meaning |
| --- | --- |
| `cells` | Required. A map from addresses to values |
| `sheet` | The sheet of the addresses that do not name one, by default the first |
| `merge` | Ranges to merge before the step writes, such as `[A1:D1, B10:D10]` |
| `output`, `dry_run`, `atomic`, `wait_for_unlock`, `artifact` | See [Rules for writers](#rules-for-writers). |

**Addresses.** An address is a cell, such as `B2`, `Sheet1!B2` or `'My Sheet'!B2`, or a named range that means one cell.
In the example, `Customer` is a named range of the template. A range is an address only when it is exactly one merged
cell.

**Values**

| Value | The cell |
| --- | --- |
| `100`, `true`, `Acme`, `"2026-10-01"` | has the value, as in [How values become cells](#how-values-become-cells). |
| `{ value: "007", type: string }` | has the value in this type. |
| `{ formula: "=B7*1.1" }` | has the formula. The `=` is optional. |
| `null` | is empty. |

Each cell keeps its style.

**Merging.** A range that is already merged stays as it is. The step does not merge over a value, because Excel would
drop it. Empty the cell in an earlier step.

**Result.** The [outputs of a writer](#result-of-a-writer).

**Errors**

| Case | Example of the message |
| --- | --- |
| An address means more than one cell. | `template.xlsx: "A1:B2" is not a single cell` |
| Two addresses mean the same cell. | `template.xlsx: "$B$3" and "B3" name the same cell Sheet1!B3` |
| A range of `merge` overlaps another merged cell. | `template.xlsx: merge A1:D1 overlaps merged cell Sheet1!B1:E1` |
| A range of `merge` covers a value outside its top-left cell. | `template.xlsx: merge B10:D10 would discard the value of Sheet1!C10; clear it first` |

An item of `merge` that is a single cell, has no end or is a named range is a validation error.

### Changing sheets

`xlsx.sheet` adds, copies, renames or deletes one sheet of an existing workbook. This workflow copies a template
sheet for a new month and adds rows to the copy. When the sheet of the month already exists, it only adds the rows:

```yaml
steps:
  - id: month
    action: xlsx.sheet
    with:
      path: report.xlsx
      operation: copy
      sheet: Template
      to: ${params.MONTH}
      if_exists: skip

  - id: fill
    depends: month
    action: xlsx.append
    with:
      path: report.xlsx
      sheet: ${params.MONTH}
      input: expenses.csv
```

**Keys**

| `operation` | What it does | Other keys |
| --- | --- | --- |
| `add` | Adds an empty sheet with the name `sheet`, at the end | `if_exists`, `position` |
| `copy` | Copies `sheet` to a new sheet `to`, right after `sheet` | `to`, `if_exists`, `missing`, `position` |
| `rename` | Gives `sheet` the name `to` | `to`, `if_exists`, `missing` |
| `delete` | Deletes `sheet` | `missing` |

`operation`, `sheet` and, where the table has it, `to` are required. `position` is the place of the new sheet, counted
from 1. Every operation also takes `dry_run`, `atomic`, `wait_for_unlock` and `artifact`, as in
[Rules for writers](#rules-for-writers).

**A sheet that already exists.** `if_exists` decides what happens when the name of the new sheet is taken:

| `if_exists` | The step |
| --- | --- |
| `fail`, the default | fails. |
| `skip` | changes nothing and succeeds with a warning. |
| `replace` | replaces the other sheet. `add` empties it, `copy` copies over it, and `rename` deletes it first. |

**A sheet that is missing.** `missing` decides what happens when there is no `sheet` to copy, rename or delete. `fail`,
the default, fails the step. `skip` changes nothing and succeeds with a warning.

A rename to the same name also changes nothing and adds a warning. A rename that only changes capitals works.

**What does not follow the sheet**

| `operation` | Limit |
| --- | --- |
| `copy` | The copy has the cells, styles, column widths, merged cells and validation rules. It has no tables, images, charts or page setup. |
| `rename` | Formulas on other sheets still use the old name, so they break. Named ranges follow the new name. |
| `delete` | Formulas that read the sheet break. The named ranges that belong to the sheet go away. |

**Result.** The [outputs of a writer](#result-of-a-writer), and `sheets`, the names of all sheets afterwards. `sheet` is
the sheet that the step made, changed or deleted.

**Errors.** The step also fails when it would delete the only sheet, copy a sheet onto itself, put a sheet past the end,
or use a name that Excel does not accept.

## Choosing rows and columns

These keys decide which cells a step reads. Each action lists the keys that it takes.

### The sheet

`sheet` is the name of a sheet. Without it, the step uses the first one. Capitals matter only when two sheets differ in
nothing else. A name that does not exist fails the step, and the error lists the sheets:

```text
orders.xlsx: sheet "Order" not found; sheets present: Orders, Summary
```

### The range

`range` is the block of cells to read, with its header row:

| `range` | Cells |
| --- | --- |
| `A2:F200` | This block |
| `A2:F`, `A:F` | These columns, down to the last row that holds something |
| `B3` | One cell |
| `Sheet1!A2:F`, `'My Sheet'!A2:F` | The block on this sheet, whatever `sheet` says |
| The name of a named range | Its cells. A name that belongs to the sheet comes before one of the whole workbook. |
| The name of a table | The cells of the table |

**Without `range`**, the step finds the block itself, so a title above the list does no harm:

1. The header row is the first row with at least two filled cells. When no row has two, it is the first filled row.
2. The block goes from the first to the last filled column, and down to the last filled row.

The output `range` tells which block the step chose, such as `Orders!A3:F120`. When `header` is `false` or gives row
numbers, the block always starts in column A.

### The header row

`header` tells where the names of the columns come from:

| `header` | Names of the columns |
| --- | --- |
| `true`, the default | The first row of the block |
| `false` | The letters of the columns: `A`, `B`, `C`. Every row is then a data row. |
| A number, such as `3` | Row 3 of the sheet. The data starts below it. |
| A list, such as `[3, 4]` | Both rows, joined with a space. `Amount` above `Net` and `Tax` gives `Amount Net` and `Amount Tax`. A cell that is merged across both rows counts once. |

The step cleans the names. The last two cases add a warning:

- Spaces around a name go away, and a line break becomes a space.
- A column without a header gets the letter of the column as its name, such as `C`.
- A second column with the header `Amount` becomes `Amount_2`.

### The columns

`columns` lists the columns to keep, in order. Without it, the step keeps all of them. An entry can also give a column
another name, its alias: `{ Invoice No: invoice }` or `"Invoice No: invoice"`.

When a key of a reading action names a column, capitals and extra spaces make no difference. `where` and the rules of
`xlsx.validate` also accept an alias. `types` of `xlsx.read` and `xlsx.convert` accepts only the header.

A name that the header row does not have fails the step. The error names the key and lists the headers. Only
`xlsx.validate` reports it as a [problem](#validating-rows) instead, when the name is in a rule.

### Merged and hidden cells

- **Merged cells.** With `merged: fill`, the default, each cell of a merged block has the value of the block. With
  `merged: first`, only the top-left cell has it, and the others are empty.
- **Hidden rows.** The step reads rows that are hidden, by a filter or by hand, like all others. With
  `skip_hidden: true`, it leaves them out as if they did not exist.

## Values of cells

### Types of values

Without other keys, the type of a cell decides its value:

| Cell | Value |
| --- | --- |
| Number | A number |
| Number that Excel shows as a date or a time | ISO text: `2026-10-01`, `2026-10-01T14:30:00` or `15:04:05` |
| Number that Excel shows as elapsed time, with a format such as `[h]:mm` | A number |
| Text | The text. A code that is stored as text, such as `007`, keeps its zeros. |
| Boolean | `true` or `false` |
| Formula | Its cached value. See [Formulas](#formulas). |
| Error, such as `#N/A` | Null, with a warning |
| Empty | Null |

A date cell that also holds a time of day becomes a date-time, even when its format shows only the date.

`trim: true` removes the spaces around each text, also the full-width space of Japanese text.

### Formulas

`formulas` decides what a formula cell gives:

| `formulas` | Value |
| --- | --- |
| `cached`, the default | The cached value |
| `calculate` | The value that Dagu calculates from the current cells |
| `text` | The formula itself, such as `=B7*1.1` |

With `cached`, Dagu warns about two cases:

- **No cached value.** A formula that another program wrote may have none. Dagu then calculates it.
- **A stale value.** The cached value does not match the current cells. The step still returns the cached value, and the
  warning advises `formulas: calculate`. `xlsx.validate` does not give this warning.

Dagu cannot calculate every function of Excel. Such a formula gives its cached value, also with `calculate`, and without
a warning. When it has no cached value, it gives null, with a warning.

### Pinned types

`types` maps a column to the type that its cells must have:

| Type | Value |
| --- | --- |
| `string` | The value as text |
| `number` | A number |
| `integer` | A whole number |
| `boolean` | `true` or `false`. The numbers 1 and 0 count too. |
| `date` | A date such as `2026-10-01`. A time of day is dropped. |
| `datetime` | A date with a time, such as `2026-10-01T14:30:00` |

A text cell can fit too: `"1,200"` is a number, and `"2026/10/1"` is a date. An empty cell is null and fits every type.

`on_type_error` decides what happens to a cell that does not fit:

| `on_type_error` | The step |
| --- | --- |
| `fail`, the default | fails, and names the cell. |
| `warn`, or `"null"` in quotes | returns null, with a warning. |
| `keep` | returns the value that the cell has without a pinned type, with a warning. |

### Japanese text under a pinned type

Under a pinned type, a text cell can have the forms that Japanese documents use. Full-width digits, letters and signs
count as normal ones, and spaces around the text do not matter.

This applies to `types` of every action and to the [fields of a form](#fields). Without a pinned type, the text stays as
it is. A text that has none of these forms does not fit its type. The error quotes it as the cell has it:
`expected number, found "約1,000"`.

**Numbers**, for `number` and `integer`:

| Form | Examples | Value |
| --- | --- | --- |
| Separators between groups of three digits, `,` or `、` | `１２３，４５６`, `1,234,567.89`, `1、000` | 123456, 1234567.89, 1000 |
| Yen, before or after the number | `¥1,500`, `￥123,000`, `JPY 1,000`, `123,000円`, `1,000 JPY` | 1500, 123000, 1000, 123000, 1000 |
| Amount on a receipt | `金1,000円`, `金壱万円也`, `1,000円也` | 1000, 10000, 1000 |
| Dash after an amount | `¥123,000-`, `123,000円-`, `¥1,000ー` | 123000, 123000, 1000 |
| Negative sign, before or after the yen sign | `-5`, `▲1,000`, `△1,000`, `¥-1,000`, `▲1,000円` | -5, then -1000 |
| Parentheses for a negative amount | `(1,000)`, `（1,000）`, `(¥1,000)` | -1000 |
| Percent: the number before the sign | `10%`, `１０％`, `10.5%` | 10, 10, 10.5 |
| Price label before the number, or in parentheses at either end | `税込1,000`, `合計金額：￥123,000`, `1,000（税込）` | 1000, 123000, 1000 |
| Kanji numerals, also the formal ones | `千`, `三千五百`, `一万二千`, `壱拾弐万参千` | 1000, 3500, 12000, 123000 |
| Kanji digits without a unit | `二〇二六`, `〇`, `零` | 2026, 0, 0 |
| Digits with kanji units | `12万3,500円`, `1.5億`, `1,200千円`, `3百万円` | 123500, 150000000, 1200000, 3000000 |

- **Price labels** are `消費税込`, `消費税抜`, `消費税別`, `消費税`, `税込`, `税抜`, `税別`, `内税`, `外税`, `本体価格`, `合計金額`,
  `合計`, `小計`, `総計`, `総額`, `金額`, `単価` and `概算`.
- **Units** are `十`, `百`, `千`, `万`, `億` and `兆`, with their formal variants `拾`, `佰`, `阡`, `仟` and `萬`. They must go
  from large to small.
- **Not read as numbers** are other text in parentheses, such as `1,000(USD)` or `1,000（千円）`, the sign `▼`, and
  separators in other places, such as `1,2,3`.

**Dates**, for `date` and `datetime`:

| Form | Examples | Value |
| --- | --- | --- |
| Kanji date | `2026年10月3日`, `２０２６年１０月３日`, `二〇二六年十月三日` | `2026-10-03` |
| Numbers with the same separator | `2026/10/3`, `2026.10.3`, `2026-10-3` | `2026-10-03` |
| Month without a day: the first of the month | `2026年10月`, `2026/10`, `令和8年10月`, `R8.10` | `2026-10-01` |
| Japanese era | `令和8年10月3日`, `令和八年十月三日`, `㋿8年10月3日`, `R8.10.3`, `令8.10.3` | `2026-10-03` |
| First year of an era | `令和元年5月1日` | `2019-05-01` |
| No year: the current year of the host | `10月3日`, `十月三日`, `10/3` | `2026-10-03` in 2026 |
| Weekday after the date, which is ignored | `2026年10月3日（金）`, `2026/10/3 (Fri)`, `2026年10月3日 金曜日` | `2026-10-03` |
| Time after the date | `2026/10/3 14:30`, `2026年10月3日14時`, `令和8年10月3日 14時30分15秒` | `2026-10-03T14:30:00`, … |
| Morning and afternoon | `2026年10月3日 午前9時`, `2026年10月3日 午後2時30分` | 09:00, 14:30 |

- **Eras** are 明治 (M), 大正 (T), 昭和 (S), 平成 (H) and 令和 (R). Each starts on its first day, so `令和元年4月30日` is not a date.
- **Noon and midnight.** `午後0時` and `午後12時` are 12:00. `午前0時` and `午前12時` are 00:00.
- **Not read as dates** are days and times that do not exist, such as `24:00`, times with kanji digits, `2:30 PM`, and
  `10.3`.

**Booleans**, in capitals or small letters:

| Value | Text |
| --- | --- |
| `true` | `true`, `yes`, `y`, `on`, `ok`, `1`, `はい`, `有`, `有り`, `あり`, `済`, `済み`, `完了`, `完`, `了`, `可`, `要`, `必要`, `対象`, `該当`, `真`, `○`, `〇`, `◯`, `◎`, `●`, `✓`, `✔`, `✅`, `☑`, `レ` |
| `false` | `false`, `no`, `n`, `off`, `ng`, `0`, `いいえ`, `無`, `無し`, `なし`, `未`, `未済`, `未了`, `未完`, `未完了`, `不可`, `否`, `不要`, `対象外`, `非該当`, `偽`, `×`, `✕`, `✗`, `✘`, `❌`, `☐`, `-`, `ー`, `―`, `—` |

No other text is a boolean. For example, `△`, `☒`, `未定`, `保留` and `対応済み` do not fit.

## Rules for writers

These keys work the same for every writer that has them:

| Key | Meaning |
| --- | --- |
| `output` | Saves the result to another workbook. See [Writing to another workbook](#writing-to-another-workbook). |
| `dry_run` | `true` saves nothing, but returns the result that the step would have. |
| `wait_for_unlock` | How long to try again while another program has the workbook open, such as `30s` or `5m`. See [Workbooks in use](#workbooks-in-use). |
| `atomic` | `true`, the default, replaces the file in one move, so a crash never leaves half a workbook. `false` writes into the file itself. |
| `artifact` | `true` keeps a copy with the run. See [Keeping a copy](#keeping-a-copy). |

A step that fails before it saves leaves the workbook as it was.

### Rows to write

`rows` is a list of objects, or for `xlsx.write` and `xlsx.append` also a list of lists. It is usually a reference to
the output of an earlier step.

- **Result of a `foreach` step.** `rows` can be the whole output of such a step. The writer then takes what the items
  [collected](018-parallel-and-foreach.md#collect).
- **Order of the columns.** Rows from the outputs of a step, such as `xlsx.read`, and rows that are written as YAML in
  the DAG get their columns in alphabetical order. For another order, set `columns`, such as
  `columns: ${steps.read.outputs.headers}`. Rows from JSON text, such as the variable of `output: ROWS`, and rows from
  `input` keep the order of their fields.
- **`_row`.** This field is never written to the sheet.

`input` of `xlsx.write` and `xlsx.append` reads the rows from a file instead:

| File | Content |
| --- | --- |
| `.json` | A list of rows |
| `.jsonl`, `.ndjson` | One row on each line |
| `.csv` | A line with the names of the fields, then a line for each row. Every value is text, unless `types` sets another type. |

`format` names the format when the ending of the file does not: `json`, `jsonl` or `csv`.

**CSV.** `delimiter` is one character, a comma by default. `encoding` takes the names of
[`xlsx.convert`](#converting-to-csv-or-json). Without it, Dagu recognizes UTF-8 and Shift_JIS, the encoding in
which Excel on Japanese Windows saves a CSV file. A file in another encoding fails the step.

### How values become cells

| Value | Cell |
| --- | --- |
| Number, boolean | The same |
| Text such as `2026-10-01` or `2026-10-01T14:30:00` | A date |
| Other text | Text |
| Null | An empty cell |

A pinned type changes this. `string` keeps `2026-10-01` as text, and `number` turns the text `"1200"` into a number. A
pinned type also reads the [Japanese forms](#japanese-text-under-a-pinned-type). A value that does not fit fails the step.

**Numbers in references.** A reference inside `cells` or inside `{ value: ... }` of `set` always arrives as text. So
there, a text that is written like a number, such as `100` or `-12.5`, becomes a number. `007`, `1,234` and `1e3` stay
text. To keep `100` as text, write `{ value: "100", type: string }`.

**Look.** A date in a cell without a date format gets one. Apart from that, a cell keeps its style.

### Result of a writer

| Output | Meaning |
| --- | --- |
| `path` | The workbook that the step saved |
| `sheet` | The sheet that the step wrote |
| `changes` | What changed. See below. |
| `dry_run` | `true` when the step saved nothing because of `dry_run` |
| `warnings` | The warnings |
| `artifact` | The path of the copy in the artifacts of the run, with `artifact: true` |

`changes` looks like this:

```json
{"sheet": "Orders", "range": "Orders!A2:F148", "rows_updated": 147,
 "rows_appended": 0, "columns_added": 1, "cells_changed": 294}
```

| Field | Meaning |
| --- | --- |
| `sheet`, `range` | The smallest block that holds all written cells, with the header row when the step wrote it. For `xlsx.update_rows`, it is the block of all data rows. For `xlsx.write_cells`, it covers only the changed cells on the default sheet. |
| `rows_updated`, `rows_appended` | The number of rows that the step changed, and that it added |
| `columns_added` | The number of new columns |
| `cells_changed` | The number of cells with a new value |
| `merged` | Only for `xlsx.write_cells`: the number of ranges that the step merged |

### Merged cells

A merged cell is one cell, and its value is in its top-left corner. A write to any of its addresses goes there. The step
fails when this would put a value in the wrong place:

| Action | Case that fails |
| --- | --- |
| `xlsx.append` | A new row lies in a merged cell. |
| `xlsx.append`, `xlsx.update_rows` | The header of a new column lies in a merged cell. |
| `xlsx.update_rows` | The merged cell also covers another column, the header row, or rows below the data. |
| `xlsx.update_rows` | Several rows share the merged cell, and the input has different values for it. |
| `xlsx.write_cells` | Two addresses are in the same merged cell. |

The error names the merged cell, for example:

```text
orders.xlsx Orders!A3: cannot append into merged cell A3:B4; unmerge it to write this cell
```

Rows that share a merged cell and write the same value are fine. The cell counts once in `cells_changed`.

### Formulas after a write

Dagu does not start Excel, so it cannot update every cached value. When a writer changes cells, it removes the cached
values of the formulas that may depend on them. Excel calculates these formulas when a person opens the workbook.

Until then, a step that reads such a formula gets the value that Dagu [calculates](#formulas), or null with a warning. A
cell that an array formula fills reads as empty.

### Writing to another workbook

`xlsx.append`, `xlsx.update_rows` and `xlsx.write_cells` take `output`. The step reads the workbook at `path`, and saves
the result at `output`. The workbook at `path` stays as it was.

- `output` must end in `.xlsx` or `.xlsm`, and must be another file than `path`. Missing folders are created.
- An existing file at `output` is replaced. So an `xlsx.append` with the same `output` for every item of a `foreach`
  keeps only the rows of the last item.
- When there is no workbook at `path`, `xlsx.append` starts a new one at `output`. The other two actions fail.

### Workbooks in use

**Another program has the workbook open.** Excel marks an open workbook with a lock file, `~$orders.xlsx`. What the step
can find out depends on the system:

| System | The step |
| --- | --- |
| Windows | fails: `orders.xlsx is open in another program; close it and retry` |
| macOS | fails in the same way when it sees that Excel has the workbook open. It cannot always see this. |
| Linux | writes the workbook. |

On Windows, the step also fails when it only reads the workbook at `path` and saves to `output`.

When there is a lock file but no sign of a program that uses it, the step writes the workbook and adds a warning.

With `wait_for_unlock`, the step tries again until the workbook is free or the time is over. The step log shows each
wait.

**Several steps write the same workbook.** Within one Dagu process, the writes run one after another, so items of a
`foreach` that update the same workbook keep all changes. This wait has no limit, and `wait_for_unlock` does not apply to
it. The step log shows it:

```text
orders.xlsx is being written by another step; waiting for it to finish
```

Writes of other processes, such as a second `dagu start` or another worker, are not coordinated. The last one to save
wins.

### Keeping a copy

With `artifact: true`, the step copies the saved file into the [artifacts](051-artifact.md) of the run, under
`xlsx/<step>/`. The output `artifact` has the path of the copy.

- The key turns on artifacts for the DAG. When the DAG turns them off itself, the step fails:
  `artifact requires artifact storage`.
- When the workbook is saved but the copy fails, the step succeeds with a warning. So a retry does not write the same
  rows twice.
- A dry run makes no copy.

## Command line

These commands read a workbook in the terminal, without a workflow:

| Command | What it prints |
| --- | --- |
| `dagu xlsx inspect <path>` | What [`xlsx.info`](#describing-a-workbook) returns, and some rows of each sheet |
| `dagu xlsx read <path>` | What [`xlsx.read`](#reading-rows) returns |

They create no run. With `-` as the path, they read the workbook from standard input, up to 64 MiB. On an error, they
print it on stderr and exit with a code other than 0. A third command, `dagu xlsx cache clear`, is described in
[Replay cache](#replay-cache).

Both commands have these options:

| Option | Meaning |
| --- | --- |
| `--sheet` | The sheet. Without it, `inspect` shows all sheets, and `read` uses the first one. |
| `--format`, `-f` | `text`, the default, or `json` |
| `--password` | The password of the workbook |

The environment variable `DAGU_XLSX_PASSWORD` can hold the password instead. It is safer, because other users can see
the options of a command, and the shell keeps them in its history. `--password` wins when both are set.

`inspect` also has `--rows`, or `-n`: the number of rows to show for each sheet, 5 by default. `read` also has these
options, which work like the keys of `xlsx.read`:

| Option | Example |
| --- | --- |
| `--range` | `--range A2:F` |
| `--header` | `--header false`, or `--header 3,4` |
| `--columns` | `--columns "Invoice No:invoice,Amount"` |
| `--types` | `--types "Amount:number,Due:date"`, or a JSON object when a name has a comma |
| `--on-type-error` | `--on-type-error keep` |
| `--max-rows` | `--max-rows 100` |
| `--skip-hidden` | `--skip-hidden` |

The text of `inspect` shows the columns of each sheet with their types and values:

```text
orders.xlsx: 2 sheets, 1900 date system
Sheet "Orders": used A1:C301, table Orders!A1:C301, header row 1, 300 rows
  Columns: Invoice No (string), 状態 (string: 済, 未; 40 blank), 数量 (number; 1..250; 1 odd: D300 "未定")
```

The text of `read` is a table with tabs between the columns, and `_row` as the first column.

## Checks of `dagu dry`

`dagu dry` checks the xlsx steps of a workflow without running them ([Spec 064](064-dry-run-step-checks.md)). It warns
about each problem that it finds, and does not fail:

| Action | What it checks |
| --- | --- |
| All except `xlsx.write` and `xlsx.append` | The workbook exists. |
| All of these except `xlsx.info` and `xlsx.list_sheets` | The sheet exists, unless the step would add or skip it. |
| `xlsx.read`, `xlsx.validate`, `xlsx.convert` | The header row has the columns of `columns`, `types`, `where` and the rules. |
| `xlsx.update_rows` | The header row has the columns of `key` and `set`. A column of `set` that the run would add gives a warning too. |
| `xlsx.write`, `xlsx.append` | The file `input` exists. |

A warning names the key:

```text
field 'with.sheet': orders.xlsx: sheet "Nope" not found; sheets present: Orders
```

`dagu dry` skips a key with a reference to the output of a step, because no step has run. It also skips a workbook that it
cannot open. For `xlsx.extract`, it does not ask the model.
