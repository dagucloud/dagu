# Spec 073: Mailbox Actions

Mailbox actions let a workflow work in an existing mailbox. A step can find emails, save their attachments,
mark or move them, and send or reply from the account.

## Scope

This spec defines:

- mail accounts: how a DAG names a mailbox and signs in to it
- `mail.search`, which finds emails
- `mail.organize`, which marks and moves emails
- `mail.send` with the key `mailbox`, which sends and replies from a mail account
- how these actions work with Gmail through the Gmail API

Other specs define these neighbouring topics:

| Topic | Spec |
| --- | --- |
| The other keys of `mail.send`, and the mail server in `smtp` | [Spec 044](044-mail-send.md) |
| Connections, and the sign-in in a browser that they need | [Spec 107](107-connections.md) |
| Where secrets come from, and how Dagu masks them | [Spec 069](069-secrets-providers.md) |
| How a later step reads an output | [Spec 007](007-value-resolution-steps.md) |
| `foreach`, which runs steps for each item of a list | [Spec 018](018-parallel-and-foreach.md) |

An arriving email does not start a run. A workflow looks for new emails on a schedule instead.

## Goal

A workflow can handle each incoming email once. This one creates a ticket for every unread email:

```yaml
schedule: "*/5 * * * *"
secrets:
  - name: SUPPORT_MAIL_PASSWORD
    ref: mail/support
mail_accounts:
  support@example.com:
    imap: { host: mail.example.com }
    password: ${SUPPORT_MAIL_PASSWORD}
steps:
  - id: find
    action: mail.search
    with:
      mailbox: support@example.com
      unread: true

  - id: each
    depends: find
    foreach:
      items: ${steps.find.outputs.messages}
      as: email
      key: ${foreach.email.id}
      steps:
        - id: ticket
          env:
            - SUBJECT: ${foreach.email.subject}
          run: ./create-ticket.sh "$SUBJECT"
        - id: done
          depends: ticket
          action: mail.organize
          with:
            mailbox: support@example.com
            emails: ${foreach.email.id}
            mark: read
```

- `find` returns up to 20 unread emails, the oldest first, and leaves them unread. Later runs take the rest.
- `done` marks an email as read only after its ticket exists. When `ticket` fails, the email stays unread, and
  the next run tries it again.
- The sender chooses the subject. So the script gets it through `env`, and the shell cannot run a part of it
  ([Spec 003](003-value-resolution.md#shell-commands)).

## Terms

- **DAG**: a workflow, written in a YAML file.
- **Mail account**: an entry of `mail_accounts`. It holds the address of a mailbox, its mail servers and its
  sign-in.
- **IMAP** and **SMTP**: the protocols with which Dagu reads a mailbox and sends an email. An account often has
  one server for each.
- **Base config**: a file with settings that all DAGs of a namespace share.
- **Refresh token**: a value that a mail provider gives out after a person signed in. With it, Dagu can sign in
  again without that person.

## The actions

| Action | What it does | Outputs |
| --- | --- | --- |
| `mail.search` | Finds emails in one folder | [`messages`, `count`, `truncated`](#outputs-of-mailsearch) |
| `mail.organize` | Marks emails, moves them, or both | [`changed`, `missing`](#outputs-of-mailorganize) |
| `mail.send` with `mailbox` | Sends an email from the account | None |

Each action has the key `mailbox`, which takes the address of a mail account. Upper and lower case do not matter.

The outputs are fixed. A step with `mail.search` or `mail.organize` cannot have `output`, `outputs` or
`stdout.outputs`.

## Setting up a mail account

The key `mail_accounts` of a DAG lists the accounts by their email address:

| Key | Meaning |
| --- | --- |
| `provider` | `google`, `microsoft` or `imap`. It selects the default [mail servers](#mail-servers). The default is `imap`, which has none. |
| `imap` | The server for reading. An `imap` account needs `imap.host`. |
| `smtp` | The server for sending. An `imap` account needs `smtp.host` to send. |
| `username` | The name for the sign-in. The default is the address. |
| `password`, `connection`, `oauth` | The [sign-in](#authentication). An account has exactly one of them. |

The base config can define accounts for all DAGs of its namespace. An account in the DAG replaces the whole
account with the same address in the base config. The other accounts of the base config stay.

### Authentication

| Key | Use it when |
| --- | --- |
| [`password`](#password) | The mail server accepts a password, or an app password that you create at the provider. |
| [`connection`](#connection) | Someone connected the account in Dagu. |
| [`oauth`](#oauth-refresh-token) | You already have a refresh token from the provider. |

#### Password

Keep the password in a secret, and refer to it as `${NAME}`:

```yaml
secrets:
  - name: BILLING_MAIL_PASSWORD
    ref: mail/billing
mail_accounts:
  billing@example.com:
    imap: { host: imap.example.com }
    smtp: { host: smtp.example.com, security: starttls }
    password: ${BILLING_MAIL_PASSWORD}
```

`${env.BILLING_MAIL_PASSWORD}` means the same. [Spec 003](003-value-resolution.md#dag-level-fields) defines which
references `mail_accounts` takes.

- The variable must belong to the DAG, such as a secret or an entry of its `env`. The `env` of a step does not
  count.
- These values take no reference at all: the address, `provider`, `connection`, `skip_tls_verify`,
  `tls_cert_sha256` and `oauth.provider`.

#### Connection

`connection` names a connection in the namespace of the run. Someone signed in once, and Dagu keeps this sign-in
working:

```yaml
mail_accounts:
  support@example.com:
    imap: { host: mail.example.com }
    smtp: { host: mail.example.com }
    connection: support-mail
```

- Each mail server that the account uses must be a [bound host](107-connections.md#binding) of the connection.
- The account cannot have `skip_tls_verify` or `tls_cert_sha256`. Dagu always verifies the certificate before it
  sends the token.
- A `google` account with a connection uses IMAP and SMTP, not the Gmail API. The service `gmail` of a Google
  connection does not cover these servers. The connection needs the scope `https://mail.google.com/` and the bound
  hosts `imap.gmail.com` and `smtp.gmail.com`, as in the example of an [import](107-connections.md#import).
- Dagu checks the connection when a step uses the account. A run that never uses the account works without the
  connection.
- The run page shows which connection a step used, but only when `mailbox` is written out and is not a reference.

Spec 107 defines what happens when the server [rejects the token](107-connections.md#rejected-tokens), and when
connections are [turned off](107-connections.md#turning-connections-off).

#### OAuth refresh token

`oauth` holds a refresh token and the OAuth client that it belongs to. Getting them happens outside Dagu.

| `oauth.provider` | Required keys | Optional keys |
| --- | --- | --- |
| `google_refresh` | `client_id`, `client_secret`, `refresh_token` | None |
| `microsoft_refresh` | `client_id`, `refresh_token` | `client_secret`, `tenant_id` (default `common`), `scopes` |

```yaml
secrets:
  - name: SUPPORT_MAIL_TOKEN
    ref: mail/support-token
mail_accounts:
  support@example.com:
    provider: microsoft
    oauth:
      provider: microsoft_refresh
      client_id: 00000000-0000-0000-0000-000000000000
      refresh_token: ${SUPPORT_MAIL_TOKEN}
```

- A `google` account with `oauth` uses the [Gmail API](#gmail-through-the-gmail-api).
- By default, Dagu asks Microsoft for all mail permissions that the person granted. `scopes` lists the
  permissions to ask for instead. Dagu adds `offline_access` to them.
- The access tokens that Dagu gets with the refresh token never appear in logs, outputs or the run record.
- Dagu starts with the refresh token of the configuration. When the provider sends a new one, Dagu uses it until the
  process ends, but does not store it. So you must replace the token in the configuration before it ends. A connection
  does not need this, and an [import](107-connections.md#import) turns a refresh token into a connection.

### Mail servers

| `provider` | Server for reading | Server for sending |
| --- | --- | --- |
| `google` | `imap.gmail.com`, port 993, `tls` | `smtp.gmail.com`, port 465, `tls` |
| `microsoft` | `outlook.office365.com`, port 993, `tls` | `smtp.office365.com`, port 587, `starttls` |

The blocks `imap` and `smtp` take the same keys. Each key replaces only its own default:

| Key | Meaning |
| --- | --- |
| `host` | The name of the server. |
| `security` | `tls` encrypts the connection from the start. `starttls` switches to TLS after connecting, and fails when the server does not offer this. The default is the one of the provider, or else `tls`. |
| `port` | The default follows `security`. With `tls`, it is 993 for `imap` and 465 for `smtp`. With `starttls`, it is 143 and 587. |
| `tls_cert_sha256` | The SHA-256 fingerprint of the server's own certificate: 64 hex characters, with or without colons. |
| `skip_tls_verify` | `true` accepts any certificate. |

When `security` is a reference, the block must have a `port`.

**Certificates.** Dagu verifies the certificate of the server. A server with a self-signed certificate fails this
check, so give its fingerprint in `tls_cert_sha256`. Dagu then accepts that certificate and no other. After the
server gets a new certificate, the connection fails until you change the fingerprint. When a block has both keys,
Dagu ignores `skip_tls_verify`.

## Searching for emails

### `mail.search`

`mail.search` looks for emails in one folder. An email must pass every filter of the step. The oldest matches come
first. A search changes nothing in the mailbox, so the emails do not become read.

| Key | Meaning |
| --- | --- |
| `mailbox` | Required. The address of the mail account. |
| `folder` | The folder to search. The default is `INBOX`. |
| `unread` | `true` finds only unread emails. |
| `from` | A part of the sender's name or address. Upper and lower case do not matter. |
| `subject` | A part of the subject. Upper and lower case do not matter. |
| `within` | Finds only emails that arrived in the last `30m`, `24h` or `7d`, for example. |
| `has_attachments` | `true` finds only emails with an attachment. Over IMAP, only files that the email marks as an attachment count. |
| `save_attachments` | `true` saves the attachments as files. See [Downloading attachments](#downloading-attachments). |
| `limit` | The most emails to return, from 1 to 50. The default is 20. |

This step finds the unread invoices of the last week:

```yaml
steps:
  - id: find
    action: mail.search
    with:
      mailbox: billing@example.com
      unread: true
      subject: invoice
      within: 7d
```

### Outputs of `mail.search`

| Output | Meaning |
| --- | --- |
| `messages` | A JSON array with the emails, oldest first. It is empty when no email matches. |
| `count` | The number of emails in `messages`. |
| `truncated` | `true` when the outputs were too large and lost some content, or when a search through the Gmail API [did not reach every email](#large-gmail-folders). |

An email in `messages` looks like this:

```json
{
  "id": "djEAMTcwMDAwMDAwMAA0MgBJTkJPWA",
  "message_id": "a1b2c3@mail.example.org",
  "folder": "INBOX",
  "from_name": "Carol Jones",
  "from_address": "carol@example.org",
  "to": ["billing@example.com"],
  "cc": [],
  "subject": "Invoice 1042",
  "date": "2026-03-02T09:15:00Z",
  "unread": true,
  "flagged": false,
  "text": "Please find the invoice attached.",
  "attachments": [
    { "name": "invoice.pdf", "content_type": "application/pdf", "size": 48213 }
  ]
}
```

- **`id`** is the [email ID](#email-ids), which the other actions take.
- **`message_id`** identifies the email even after a move. It is empty when the email has none.
- **`date`** is the time at which the email was sent, as the email itself says. The format is RFC 3339.
- **`text`** is the plain text of the email. When the email has only HTML, Dagu converts it to text. Dagu keeps at
  most 10,000 characters.
- **`size`** is in bytes. A saved attachment also has `path`. Dagu saves at most 25 MiB of an attachment. It cuts a
  larger one there without an error, and `size` is then the size of the cut file.

**Limit for the outputs.** The emails of one search can take up to 900 KiB, or the `max_output_size` of the DAG less
64 KiB when that is smaller. Over this limit, Dagu first shortens the texts more. If that is not enough, it leaves
out the newest emails. `truncated` is `true` in both cases. It stays `false` when Dagu only cut a text at 10,000
characters.

### Downloading attachments

With `save_attachments: true`, the step saves the attachments of the emails that it finds. The next step can read
them from the [artifacts](051-artifact.md) of the run:

```yaml
steps:
  - id: invoices
    action: mail.search
    with:
      mailbox: billing@example.com
      has_attachments: true
      save_attachments: true

  - id: import
    depends: invoices
    preconditions:
      - condition: ${steps.invoices.outputs.count}
        expected: "num:>0"
    run: ./import-invoices.sh "$DAG_RUN_ARTIFACTS_DIR/mail/invoices"
```

- The files are in the folder `mail/<step name>/` of the artifacts. The folder exists only when the step saved a
  file.
- A file has a number and the name of the attachment, such as `01-invoice.pdf`. The number keeps the names
  different. Dagu replaces characters that are not safe in a file name.
- In `messages`, the `path` of an attachment is the absolute path of its file.

A step in which `save_attachments: true` is written out turns on artifacts for the run. A reference, such as
`${params.SAVE}`, does not. When artifacts are off, for example with `artifacts.enabled: false`, the step fails.

## Marking and moving emails

### `mail.organize`

`mail.organize` marks emails, moves them, or both. It never deletes an email permanently.

| Key | Meaning |
| --- | --- |
| `mailbox` | Required. The address of the mail account. |
| `emails` | Required. The emails to change. See [Choosing the emails](#choosing-the-emails). |
| `mark` | `read`, `unread`, `flagged` or `unflagged`. |
| `move` | `folder`, `archive` or `trash`. See [Where an email goes](#where-an-email-goes). |
| `folder` | The destination of `move: folder`. |
| `dry_run` | `true` changes nothing. The step only counts the emails that it would change. |

The step needs `mark`, `move` or both. With both, Dagu marks an email before it moves it.

This step marks all emails of the search `find` as read, and moves them to the folder `Invoices`:

```yaml
steps:
  - id: file
    depends: find
    action: mail.organize
    with:
      mailbox: billing@example.com
      emails: ${steps.find.outputs.messages}
      mark: read
      move: folder
      folder: Invoices
```

### Choosing the emails

`emails` takes one of these, or a list of them:

- an [email ID](#email-ids)
- an email from `messages`
- an object with `id` and, if needed, `move_to`

It can be a reference to a whole result, as above, or to one email in a loop, such as `${foreach.email}`. When the
result of the search is empty, the step changes nothing and succeeds.

**Different folders.** With `move: folder`, `move_to` sends one email to a folder of its own, in place of `folder`. An
earlier step can decide this for each email and return such a list:

```json
[
  { "id": "djEAMTcwMDAwMDAwMAA0MgBJTkJPWA", "move_to": "Invoices" },
  { "id": "djEAMTcwMDAwMDAwMAA0MwBJTkJPWA", "move_to": "Support" }
]
```

When an email has no `move_to`, the step needs `folder`. The field `folder` of an email from `messages` does not
count. It says where the email is, not where it goes.

### Where an email goes

| `move` | Destination |
| --- | --- |
| `folder` | The folder in `move_to` or `folder`. Dagu creates it when it does not exist. |
| `archive` | The archive folder of the account. An account without one uses its folder for all mail. |
| `trash` | The trash folder of the account. |

The mail server says which folder is the archive or the trash, so their names do not matter. When the server names no
such folder, the step fails.

### Outputs of `mail.organize`

| Output | Meaning |
| --- | --- |
| `changed` | The number of emails that the step changed. With `dry_run`, the number that it would change. |
| `missing` | A JSON array with the IDs of the emails that the step skipped, because they were gone. |

An email is gone when someone moved or deleted it after the search, or deleted its folder. This does not fail the
step. When the server refuses to open the folder for another reason, such as a missing permission, the step fails
with the reason of the server.

A step that fails halfway does not undo its changes.

## Sending and replying from the account

With `mailbox`, `mail.send` sends through the mail account, and not through the `smtp` of the DAG:

```yaml
steps:
  - id: notify
    action: mail.send
    with:
      mailbox: billing@example.com
      to: team@example.com
      subject: Invoices filed
      message: ${steps.find.outputs.count} invoices are in the folder.
```

`from` is optional here. Its default is the address of the account. The other keys work as in
[Spec 044](044-mail-send.md).

### Replying to an email

`in_reply_to` makes the email a reply to one email of the same mailbox. It takes an [email ID](#email-ids), or an
object with `id`, such as an email from `messages`:

```yaml
steps:
  - id: each
    depends: find
    foreach:
      items: ${steps.find.outputs.messages}
      as: email
      steps:
        - id: acknowledge
          action: mail.send
          with:
            mailbox: support@example.com
            in_reply_to: ${foreach.email.id}
            message: Thank you for your email. We will answer within a day.
```

| Key | Default in a reply |
| --- | --- |
| `to` | The address that the email names for replies, or else its sender. |
| `subject` | The subject of the email with `Re: ` before it. A subject that already starts with `Re:` stays as it is. |

- Mail programs show the reply in the conversation of the email. An email without a `message_id` still gets the
  reply, but outside its conversation.
- A reply does not mark the email as read.
- When the email is no longer in its folder, the step fails and sends nothing. So reply before you move an email.

## Email IDs

The `id` of an email is a text without a meaning of its own. It finds the email in one account, as long as the email
stays in its folder. After a move, a new search gives a new ID. A mail server can also renumber a folder, and then the
old IDs of this folder find nothing.

`message_id` does not change when the email moves. A workflow can store it to recognize an email that it has already
handled. The actions do not accept it in place of the `id`.

## Gmail through the Gmail API

A `google` account with `oauth` uses the Gmail API in place of IMAP and SMTP. The steps stay the same, but this
section lists what differs.

### Requirements of the Gmail API

- The refresh token must allow `https://www.googleapis.com/auth/gmail.modify` or `https://mail.google.com/`.
- The Gmail API must be enabled in the Google Cloud project of `client_id`.
- The account cannot have `imap`, `smtp` or `username`.

To use IMAP and SMTP with a refresh token instead, leave out `provider` and name the servers of Gmail in `imap` and
`smtp`. The token must then allow IMAP.

### Folders and labels

Gmail has labels where other mailboxes have folders. In `folder` and `move_to`, write the label as Gmail shows it. An
email can have several labels, so a search can find it in several folders.

The folder names that Gmail uses over IMAP work too:

- `[Gmail]/All Mail`, which is every email outside Spam and Trash
- `[Gmail]/Sent Mail`, `[Gmail]/Drafts`, `[Gmail]/Starred`, `[Gmail]/Important`, `[Gmail]/Spam` and `[Gmail]/Trash`

`[Google Mail]/` works in place of `[Gmail]/`, and `Bin` in place of `Trash`. YAML needs quotes around such a name, as
in `folder: "[Gmail]/Sent Mail"`.

A search in any folder except Spam and Trash leaves out the emails that are in Spam or Trash.

### Marks and moves

`flagged` is the star of Gmail. A move changes the labels of the email:

| `move` | Effect |
| --- | --- |
| `folder` | The email gets the label of the destination, and loses the label under which the search found it. Dagu creates a label that does not exist. |
| `archive` | The email loses the label under which the search found it. So an email from `INBOX` leaves the inbox. |
| `trash` | The email goes to the trash of Gmail. |

Dagu never creates a label that starts with `[Gmail]/` or `[Google Mail]/`. A move to such a name fails the step when
Gmail does not have it.

An email is gone when it lost the label under which the search found it, or when it no longer exists. An email that is
now in Spam or Trash is gone too, unless the search found it there.

### Large Gmail folders

Gmail lists the newest emails first. So a search looks only at the newest 2,000 emails of the folder that pass
`unread`, `within` and `has_attachments`. It returns the oldest matches among these. When the folder has more such
emails, `truncated` is `true`.

The filters `from` and `subject` apply only to these 2,000 emails. In a large folder, add `within` or `unread`, so that
the search reaches every email that you want.

## Errors

`dagu validate` finds a key or a value that breaks a rule of this spec. The error names the account or the key. When the
value comes from a reference, the step fails instead, before it connects to a server.

These errors appear only when a step runs:

| Error | Cause |
| --- | --- |
| `mail account "<address>" is not configured` | Neither the DAG nor the base config has the account in `mailbox`. |
| `mail account "<address>" has no SMTP server` | An `imap` account without `smtp.host` cannot send. |
| `mail account "<address>": sign-in is no longer valid (invalid_grant)` | The provider refused the refresh token in `oauth`. Put a new one into the secret. |
| `mail account "<address>": the sign-in does not grant Gmail access` | The refresh token lacks the [permission for the Gmail API](#requirements-of-the-gmail-api). |
| `save_attachments requires artifact storage` | Artifacts are [off](#downloading-attachments) for the run. |
| `malformed email ID "<id>"` | The value in `emails` or `in_reply_to` is not an `id` from `mail.search`. |
| `move: folder needs with.folder or a move_to on every email` | An email has no destination. |
| `in_reply_to requires mailbox` | A reply needs the mail account that holds the email. |
| `in_reply_to must name exactly one email` | The value is a list with no email or with several. |
| `in_reply_to: the email is no longer in its folder` | Someone moved or deleted the email. |

- Any other refused sign-in fails the step with the account and the reason of the server.
- Any other refusal by the Gmail API fails the step with the message of Google, after `gmail: `. An example is a Gmail
  API that is not enabled.
- A connection that breaks fails the step. So does a connection to the mailbox on which nothing moves for two minutes.
