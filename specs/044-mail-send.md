# Spec: Mail Send Action

## Status

Partially implemented.

Conformance covers one local delivery and configuration errors, and Spec 107's
suite covers `smtp.connection` failing at send. SMTP authentication, including
the `XOAUTH2` sign-in through a connection, MIME encoding, HTML conversion, and
attachments belong in mailer unit and integration tests.

## Scope

This spec defines the `mail.send` action boundary. It does not define SMTP
protocol internals or message encoding.

## Goal

Workflow authors can send a notification using the DAG's SMTP configuration.

## Behavior

`mail.send` uses the DAG-level `smtp` configuration. The action accepts sender,
recipient, subject, and message fields under `with`. Successful execution delivers
a message with the configured subject and recipient. A relative path in
`with.attachments` names a file under the step working directory.

With `with.mailbox`, `mail.send` sends through that mail account instead, as
[Spec 073](073-mailbox-actions.md) defines. Such an account may sign in through a
connection (`mail_accounts.<address>.connection`, [Spec 107](107-connections.md)),
whose token goes only to an SMTP server on the connection's bound hosts.

`smtp.connection` names a
connection in the run's workspace ([Spec 107](107-connections.md)) in place of
`password` or `oauth`. It needs `host` and `username`, and `port` defaults to
587. The connection's token signs in with SASL `XOAUTH2`, over TLS on port 465
and STARTTLS on any other, and goes only to a `host` on the connection's bound
hosts with a verified certificate. A base config may define it; a DAG's own
`smtp` then replaces it whole. The connection is checked when mail is sent
through `smtp`, by `mail.send` without `with.mailbox` or by the DAG's
`mail_on` notifications, so a DAG that sends none runs even when its workspace
lacks the connection. A server that refuses the token gets one refreshed token
when the refused token is the stored one. With the switch off, a send through
such an `smtp` fails, and the run's other steps run.

## Errors

An empty recipient fails before connecting to SMTP. An attachment that does not
exist or cannot be read fails the step before connecting, with an error naming
the attachment. An empty attachment file is attached as an empty file. SMTP OAuth configuration
requires a username and cannot be combined with a password; invalid combinations
fail `dagu validate` with a diagnostic identifying the conflict. So does
`smtp.connection` with `password` or `oauth`
(`smtp connection cannot be combined with password or oauth`), without `host`
or `username`, or as a value reference. A send through `smtp.connection` whose
connection is missing from the run's workspace, or whose `host` is not one of
its bound hosts, fails before connecting, naming the connection.

## Examples

```yaml
smtp:
  host: localhost
  port: 2525
steps:
  - action: mail.send
    with:
      from: sender@example.com
      to: recipient@example.com
      subject: Test Subject
      message: hello world
```
