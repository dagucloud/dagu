# Spec 084: Business Calendars

A business calendar is a file that says which days are business days. A schedule that names a calendar starts runs only
on these days. The holidays are then written down once, for every DAG that uses the calendar.

## Example: no runs on weekends and holidays

The file `us-office.yaml` lies in the calendars directory of the server:

```yaml
description: Office days in the United States
holidays:
  - date: 2027-01-01
    name: New Year's Day
  - date: 2027-01-18
    name: Martin Luther King Jr. Day
  # and the other holidays of 2027
through: 2027-12-31
```

A DAG names the calendar:

```yaml
calendar: us-office
schedule: "0 18 * * *"
steps:
  - run: ./report.sh
```

The schedule alone would start a run every day at 18:00. The calendar takes some of these days away:

| Date | Run at 18:00 | Reason |
| --- | --- | --- |
| Thursday, 2026-12-31 | Yes | Business day |
| Friday, 2027-01-01 | No | New Year's Day |
| Saturday and Sunday, 2027-01-02 and 2027-01-03 | No | Weekend |
| Monday, 2027-01-04 | Yes | Business day |
| Monday, 2027-01-18 | No | Martin Luther King Jr. Day |
| Tuesday, 2027-01-19 | Yes | Business day |

## Scope

This spec defines:

- the calendar file, where it lies and who can change it
- which day is a business day
- the schedule keys `calendar` and `business_days`
- when a schedule with a calendar starts runs, and how to see these times
- what happens when the holidays of a calendar end, and when it changes, is missing or is not valid
- the UI and the API for calendars

Other specs define these neighbouring topics. Where they speak of business days, the rules of this spec apply:

| Topic | Spec |
| --- | --- |
| Expressions such as `@daily`, time zones in an expression, and params of a schedule entry | [Spec 063](063-schedule.md) |
| Dates that a run computes by counting business days, such as the one before its scheduled time | [Spec 097](097-derived-dates.md#business-days) |
| The scheduled time and the window of a run | [Spec 017](017-built-in-run-context.md#schedule) |
| Runs for past times of a schedule | [Spec 086](086-backfill.md#which-slots-a-backfill-runs) |
| Namespaces, and what they share | [Spec 102](102-namespaces.md#own-and-shared) |
| Git sync, and its MCP tool | [Spec 102](102-namespaces.md#git-sync), [Spec 115](115-mcp-sync-tool.md) |
| The roles of users, API keys and service accounts | [Spec 102](102-namespaces.md#roles), [Spec 112](112-api-keys-and-service-accounts.md#roles) |
| Comparing dates in the rows of a file | [Spec 049](049-data.md#how-a-value-is-read) |

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Run**: one execution of a DAG.
- **Start schedule**: a schedule that starts runs. A DAG can also have schedules that stop or restart a run.
- **Scheduler**: the Dagu process that starts the runs of schedules.
- **Fire time**: a time at which a start schedule starts a run. [Spec 086](086-backfill.md#terms) calls it a slot.
- **Catch-up**: the runs that the scheduler starts later for [fire times that it missed](085-scheduler-ha.md#missed-slots).
- **Base config**: settings that many DAGs share.
- **Namespace**: a part of a server with its own DAGs. In Dagu v2, a **workspace** groups DAGs instead
  ([Spec 102](102-namespaces.md#terms)).

## Choosing days in a schedule

### Only on business days: `calendar`

The key `calendar` takes the name of one calendar, in one of two places:

| Place | Applies to |
| --- | --- |
| The root of the DAG | Every entry of the start schedule that names no calendar itself. The base config can set the key too. A DAG that sets it replaces the value of the base config. |
| An entry of the start schedule | This entry only |

`calendar: none` means no calendar, and lets the schedule run on every day.

```yaml
calendar: us-office
schedule:
  - "0 9 * * *"             # business days of us-office
  - expression: "0 10 * * *"
    calendar: weekdays      # Monday to Friday, also on holidays
  - expression: "0 3 * * *"
    calendar: none          # every day
steps:
  - run: ./sync.sh
```

`weekdays` is a built-in calendar that needs no file: Monday to Friday, without holidays.

Calendars work only with repeating start schedules. A single time with `at`, and a schedule that stops or restarts a
run, ignore the `calendar` of the DAG. It is a validation error when such an entry sets `calendar` or `business_days`
itself.

### On certain business days of the month: `business_days`

`business_days` lists the business days of the month that an entry keeps. `1` is the first one, and `-1` is the last:

```yaml
schedule:
  - expression: "0 23 * * *"
    calendar: us-office
    business_days: [3, -1]
steps:
  - run: ./close-books.sh
```

In January 2027, this starts runs on Wednesday the 6th, the third business day, and on Friday the 29th, the last one.

- The numbers go from 1 to 23, or from -23 to -1. Each one can appear only once.
- The entry needs a calendar, its own or that of the DAG.
- The day of the month and the day of the week in `expression` must both be `*`, since `business_days` chooses the day.
  So `@daily` works, but `@monthly` and `@every` do not.

An entry that breaks one of these rules is a validation error. A month with fewer business days than a number has no
run for this number.

### On the next business day instead of a holiday

Dagu never moves a run to another day. A workflow can get the same effect when it runs on every business day and
compares dates. This one pays on the 15th or, when that is not a business day, on the next one:

```yaml
calendar: us-office
schedule: "0 9 * * *"
dates:
  today: { format: date }
  payday: [month_start, +14d, bd_or_next]
steps:
  - id: pay
    preconditions:
      - condition: test "${dates.today}" = "${dates.payday}"
    run: ./pay.sh
```

May 15, 2027 is a Saturday, so `pay` runs on Monday the 17th. On the other business days of May, a run starts too, but
skips the step. [Spec 097](097-derived-dates.md#shift-operations) defines `dates`, and
[Spec 023](023-preconditions.md#command-check-conditions) defines the condition.

## Writing a calendar file

### Name and place

A calendar is a file `<name>.yaml` directly in the calendars directory. The configuration key `paths.calendars_dir` or
the variable `DAGU_CALENDARS_DIR` sets this directory. The default is `calendars` in the
[Dagu home](102-namespaces.md#terms) or, without one, `~/.config/dagu/calendars`.

- The name has letters, digits, `-` and `_`.
- `weekdays` and `none` are reserved. A file with one of these names is not valid.
- Dagu does not find a file that ends in `.yml` or that lies in a subfolder.

### Keys of the file

Every key is optional:

| Key | Meaning | Default |
| --- | --- | --- |
| `description` | Text for lists of calendars | None |
| `weekdays` | The usual business days: a list of `MON`, `TUE`, `WED`, `THU`, `FRI`, `SAT` and `SUN`, in upper or lower case | Monday to Friday |
| `holidays` | Days that are not business days. See [Holidays](#holidays). | None |
| `extra_business_days` | Dates that are business days in any case | None |
| `include` | Names of calendars whose holidays count too. See [Several calendars](#several-calendars). | None |
| `through` | The last date for which the holidays are complete. See [When the holidays end](#when-the-holidays-end). | None |

All dates have the form `YYYY-MM-DD`.

For editors, `dagu schema calendar` prints a JSON Schema of the file. The server has the same schema at
`/assets/calendar.schema.json`. A file that fits the schema can still have [mistakes](#mistakes-in-a-calendar-file),
such as a date that does not exist.

### Holidays

An entry of `holidays` has one of three forms:

```yaml
holidays:
  - 2027-05-31
  - date: 2027-07-05
    name: Independence Day (observed)
  - from: 2027-12-24
    to: 2027-12-31
    name: Year-end closure
```

A range includes both ends, and has at most 366 days. `name` is optional. Dagu shows it where it explains why a day has
no run.

### Which day is a business day

The first row that fits a date decides:

| Date | Business day |
| --- | --- |
| It is in `extra_business_days`. | Yes, also on a weekend and on a holiday |
| It is in `holidays`, or a holiday of an included calendar. | No |
| Its day of the week is in `weekdays`. | Yes |
| Any other date | No |

### Several calendars

An entry of a schedule uses one calendar. To combine calendars, write one that includes the others:

```yaml
# shop.yaml
description: Days on which the shop is open
weekdays: [TUE, WED, THU, FRI, SAT]
include: [us-office]
holidays:
  - from: 2027-01-05
    to: 2027-01-09
    name: Inventory
extra_business_days:
  - 2027-01-18
```

The shop has its own working days and holidays, and is also closed on the holidays of `us-office`. It opens on
Monday, January 18, although that is a holiday there.

`include` adds only holidays, also those that the included calendar gets from its own `include`. The other keys of the
included calendar have no effect. The built-in calendar `weekdays` cannot be included.

### When the holidays end

`through` reminds people to add the holidays of the next year. It changes no fire time. Later days follow `weekdays`,
apart from the holidays that the file already lists. So a run can start on a holiday that nobody added.

Dagu warns from 30 days before the date on, whenever it loads a DAG that uses the calendar, for example in
`dagu validate`. The warning names the calendar and the date. The page [Calendars](#calendars-in-the-ui) shows it too.

The `through` of an included calendar gives no warning to the DAG. Set the key in the calendar that includes it too.

### Mistakes in a calendar file

`dagu calendar check` checks every calendar of the calendars directory. With file names, it checks only these files,
and looks for included calendars in the folder of each file:

```sh
dagu calendar check
dagu calendar check calendars/shop.yaml
```

Each valid calendar gets a line, and each problem of another one gets a line with its place in the file:

```text
FAIL shop: [6:9] field 'holidays[0]': range ends on 2027-01-03, before it starts on 2027-01-05
ok   us-office: 2 holidays, through 2027-12-31
```

The command exits with a code other than 0 when a calendar is not valid. Besides values that break a rule above, these
are mistakes:

- an unknown key
- a date that does not exist, such as `2027-02-30`
- an empty list in `weekdays`
- an included calendar that is missing or not valid, and calendars that include each other

## Who can change calendars

A calendar belongs to the server. All namespaces share it, or all workspaces while namespaces are off.

| Way | Who |
| --- | --- |
| The file on the server | Whoever can write to the calendars directory |
| The UI and the API | Users and keys with the server-wide role `developer` or higher. The server must have the permission `write_dags`. |
| Git sync of the default namespace | Whoever can change the repository. The calendars are the files `calendars/<name>.yaml` in the synced folder. |

- A role in only some namespaces or workspaces is not enough to change a calendar. Everyone who can sign in can read
  the calendars.
- While publishing is turned off for this Git sync, the UI and the API refuse every change of a calendar.
- The Git sync of any other namespace brings no calendars.
- The audit log records each calendar that somebody creates, changes or deletes in the UI or the API.

**Deleting.** The UI and the API do not delete a calendar that is in use:

- A start schedule of any DAG on the server uses it, directly or through a calendar that includes it.
- Another calendar includes it.

The error names up to five of the DAGs that the caller can see, and gives only the number of the others.

## Fire times

A schedule with a calendar keeps each time of its `expression` whose date is a business day. With `business_days`, the
date must also be one of the listed business days of its month. All other times are dropped.

The scheduler, catch-up, backfills and every list of future runs use these fire times. A calendar does not limit other
starts: a person or an API client can start a run on any day.

### The time zone of the date

The date of a fire time is the date in the time zone of the schedule. This is the zone that `expression` names with
`CRON_TZ=` or `TZ=`, or else the zone of the server, `tz`.

For example, a server in New York has the schedule `CRON_TZ=UTC 0 2 * * *` with the calendar `us-office`. A run starts
on Tuesday, 2027-01-19 at 02:00 UTC. In New York, it is still the evening of Monday, the holiday.

### Seeing the next fire times

`dagu calendar fires <DAG>` lists the next ten fire times of a DAG. This is the DAG of the first example:

```sh
dagu calendar fires report --from 2027-01-14T00:00:00-05:00 --count 3
```

```text
TIME                         SCHEDULE    NOTE
Thu 2027-01-14 18:00 -05:00  0 18 * * *
Fri 2027-01-15 18:00 -05:00  0 18 * * *
Tue 2027-01-19 18:00 -05:00  0 18 * * *  skips Mon 2027-01-18 (Martin Luther King Jr. Day)
```

| Option | Meaning | Default |
| --- | --- | --- |
| `--from` | List the fire times after this RFC 3339 time. Its offset does not change the time zone of a schedule. | Now |
| `--count` | The number of fire times | `10` |

The note says why the run falls on this day:

| Note | Field in the API | Meaning |
| --- | --- | --- |
| `skips <date> (<name>)` | `skippedHolidays`, a list with `date` and `name` | These holidays since the previous fire time had no run. An entry with `business_days` does not get this note. |
| `3rd business day`, `last business day` | `businessDay`, such as `3` or `-1` | The number in `business_days` that fits |
| `extra business day` | `extraBusinessDay`, which is `true` | The date is a business day only because of `extra_business_days`. |

For a DAG with `dates`, the list also has the [dates of each run](097-derived-dates.md#previews).

Future runs also appear here:

- `dagu ls -n` shows the next fire time of each DAG.
- The editor of a DAG lists the next runs under Upcoming runs, with notes like these.
- `GET /api/v1/dags/{fileName}` returns them in `upcomingRuns`, with the fields of the table above.
- MCP clients get them from [`dagu_read`](021-mcp-read-tool.md#dag-one-dag).

### A schedule that never starts a run

An expression and a calendar can exclude each other, such as `0 9 * * 6`, which means Saturdays, and `weekdays`. When
there is no fire time in the next five years, Dagu warns when it loads the DAG. The warning names the expression and
the calendar.

## When a calendar changes

The scheduler follows a changed calendar within seconds, without a restart. What a change does to a run depends on how
far the run is:

| Run | Effect of the change |
| --- | --- |
| Its fire time is in the future | It starts only when the new calendar has this fire time. |
| Catch-up has not queued it yet | It is dropped when its date is no longer a business day. |
| It is queued or running | None. It goes on, even when its date is now a holiday. |
| It belongs to a backfill that has started | None. The backfill keeps its slots. |
| It has ended | None. It keeps its [scheduled time and window](017-built-in-run-context.md#which-runs-have-a-scheduled-time), also in a retry. |

A new backfill uses the new calendar, also for past days.

## When a calendar is missing or not valid

A DAG is not valid when its start schedule uses a calendar that is missing or has
[mistakes](#mistakes-in-a-calendar-file). The UI and the API save no calendar with mistakes, but a change on disk or a
pull from Git can still cause this.

- **Schedule.** The scheduler starts no run of the DAG at all, not even for an entry with `calendar: none`.
- **`dagu validate`.** It fails with the problem. For a missing calendar, the error lists the existing ones:

  ```text
  field 'calendar': unknown calendar "us-ofice"; available: shop, us-office, weekdays
  ```

- **Starts by hand.** The UI and the API refuse them. `dagu start` works, since it needs no calendar, unless the DAG
  has `dates` that count business days.
- **Queued and running runs** go on.

Once the calendar is valid again, the schedule goes on. The scheduler does not make up for the fire times that passed
meanwhile. A [backfill](086-backfill.md) can run them.

## Calendars in the UI

The page Calendars lists every calendar with the number of DAGs that use it. It marks a calendar that is not valid, and
one whose holidays run out.

The page of a calendar has the file in an editor, and beside it a year with its business days and holidays. The year
follows the text as it changes, and marks each date that a save would change. The page also names the DAGs that use the
calendar.

## API for calendars

### Requests

All paths are under `/api/v1`:

| Request | Purpose | Answer |
| --- | --- | --- |
| `GET /calendars` | List the calendars by name, with the built-in one. `includeUsage=true` adds `dagCount`. | `200` with `calendars` |
| `POST /calendars` | Create a calendar. Required: `name`. Without `spec`, the file starts as Monday to Friday, without holidays and with `through` at the end of the year. | `201` with `name` |
| `GET /calendars/{name}` | Read a calendar, its problems, and what uses it | `200` with the [fields](#fields-of-a-calendar) below |
| `PUT /calendars/{name}` | Replace the file. Required: `spec` | `200` with `errors` and `warnings` |
| `DELETE /calendars/{name}` | Delete a calendar | `204` |
| `POST /calendars/{name}/preview` | Show the days of a year as an unsaved text defines them. Required: `spec` and `year` | `200` with the [preview](#preview-of-a-year) |

`spec` is the text of the calendar file.

**A `PUT` can answer `200` and save nothing.** When `spec` has mistakes, `errors` lists them. The calendar is saved only
when `errors` is empty.

### Fields of a calendar

| Field | Where | Meaning |
| --- | --- | --- |
| `name`, `description`, `through` | Both | As in the file |
| `includes` | Both | The names in `include` |
| `builtin` | Both | `true` for `weekdays` |
| `error`, `warning` | List | Why the calendar is not valid, and that its holidays run out |
| `dagCount` | List | The number of DAGs that use it, as far as the caller can see them |
| `spec` | One calendar | The text of the file. It is empty for `weekdays`. |
| `errors`, `warnings` | One calendar | Lists of the problems and the warnings. A problem starts with its place in the file, such as `[6:9]`. |
| `includedBy` | One calendar | The calendars that include it, directly or through others |
| `usedBy` | One calendar | The DAGs that use it and that the caller can see. Each has `fileName` and `name`, its `namespace` or, while namespaces are off, its `workspace`, and in `via` the calendar that it names instead of this one. |

### Preview of a year

| Field | Meaning |
| --- | --- |
| `errors`, `warnings`, `through` | As for a calendar. With `errors`, the days follow the valid parts of the text. |
| `year`, `today` | The year of the request, and the date of today on the server |
| `days` | Each day of the year, with `date` and `status`: `business`, `nonBusiness`, `holiday` or `extraBusinessDay`. A holiday can have `holidayName`. |
| `days[].ordinal`, `days[].ordinalFromEnd` | For a business day, its two numbers for `business_days`, such as `3` and `-17` |
| `days[].changed` | `true` when the saved calendar has something else for this day |
| `changes` | What a save would change: `weekdaysAdded`, `weekdaysRemoved`, and `dates`. Each date has its status `before` and `after`, with `beforeHolidayName` and `afterHolidayName`. |

### Errors of the API

An error has a `code` and a `message`:

| Status | `code` | Cause |
| --- | --- | --- |
| `400` | `bad_request` | The name is reserved or has other characters, or the `spec` of a new calendar has mistakes |
| `400` | `bad_request` | A change or a delete of `weekdays` |
| `400` | `bad_request` | A preview of a year that is not from 1 to 9999 |
| `403` | `forbidden` | The caller [cannot change calendars](#who-can-change-calendars), or Git sync does not publish |
| `404` | `not_found` | The calendar does not exist |
| `409` | `already_exists` | A new calendar has the name of an existing one |
| `409` | `conflict` | The calendar to delete is in use |
| `503` | `internal_error` | A delete cannot read the DAGs of a namespace. Try again in a few seconds. |
