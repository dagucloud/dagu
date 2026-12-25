# Spec: SSH Run Action

## Status

Partially implemented.

Conformance covers action configuration, the run-start resolution of
credentials, and running a command through a bastion against SSH servers the
test harness starts in its own process. Authentication methods, remote shell
behavior, and cancellation belong in executor unit and integration tests.

## Scope

This spec defines the configuration boundary for `ssh.run`.
It does not define SSH protocol behavior, host-key management, SFTP transfers,
or the lifetime of remote processes after disconnection.

## Goal

Workflow authors can validate an SSH command before connecting to its host.

## Behavior

`ssh.run` accepts connection fields under `with` and requires `with.command`.
The command follows [Spec 014: Step Run Command](014-step-run-command.md).
`dagu validate` accepts a configured SSH action without contacting the host or
requiring its private key to exist locally.
DAG-level `ssh` supplies connection defaults for `ssh.run`. Its string fields
resolve Dagu-owned references as defined by
[Spec 003: Value Resolution](003-value-resolution.md).

### Credentials

These rules apply to `ssh.run`, `sftp.upload`, `sftp.download`, and DAG-level
`ssh`, and to the `bastion` of each.

- `key` is a path, `{ file: <path> }`, or `{ secret: <ref> }`. It holds a
  private key, or the public key of a key that ssh-agent holds.
- A relative `key`, `bastion.key`, or `known_host_file` path under a step's
  `with` names a file under the step working directory. Environment
  variables in the path expand first, so a path that is absolute or starts
  with `~` after expansion is not joined to the working directory.
- `password` and `passphrase` are a string or `{ secret: <ref> }`.
- `<ref>` names a Dagu-managed secret in the registry and follows the ref
  grammar of [Spec 069: Secrets Providers](069-secrets-providers.md). It
  resolves in the run's namespace only ([Spec 102](102-namespaces.md#settings)).
  It is literal: Dagu never resolves references inside it.
- Each hop authenticates with one method. A set `key` is used alone, with
  its `passphrase`. Otherwise a set `password` is used. Otherwise the hop
  offers the default key files (`~/.ssh/id_rsa`, `id_ecdsa`, `id_ed25519`,
  `id_dsa`) that load with the `passphrase`, in that order, then the other
  keys that ssh-agent holds. A default key file that signs through the agent
  but that the agent does not hold is offered last. A hop with no key to
  offer fails.
- A passphrase is used only when the key is encrypted. A public key, and an
  encrypted key in OpenSSH format without a passphrase, sign through
  ssh-agent, which must hold the private key. An encrypted key in the legacy
  PEM format holds no public key to ask the agent for, so without a
  passphrase it fails; its `.pub` file can be given instead.
- When no agent is named, such a `key` fails before Dagu connects, and such
  a default key file is not offered. When the named agent cannot be reached,
  or does not hold the key, the sign-in fails once the server accepts the
  key. Windows always names an agent, as the next rule says.
- The agent is the one that `SSH_AUTH_SOCK` names in the environment of the
  Dagu process that connects: the process of the run, which inherits the
  environment of the process that started it, or the process that tests a
  node. On Windows, an unset `SSH_AUTH_SOCK` names the OpenSSH
  Authentication Agent service. Dagu asks the agent for its keys at every
  connection, so a key added with `ssh-add` during a run is offered from the
  next connection.
- A connection waits for the agent to answer, as when the agent asks a
  person to approve the request, until the step's timeout, a stop, or the
  end of a node test ends it. The error then names the agent.
- Each distinct ref that the auth methods of a DAG use resolves once, at run
  start, next to `secrets:`. Every connection, step, and `foreach` item reads
  that value. A ref that an auth method does not use is not resolved.
- Resolved values are masked wherever Spec 069 masks `secrets:` values. They
  are not exported to step environments.
- A run on a worker resolves its refs through the coordinator, which answers
  only the refs that the DAG declares in `secrets:` or uses for SSH.
- A credential that DAG-level `ssh` or a base config sets replaces the
  inherited one, whatever the form of either. A `key` also replaces the
  inherited `passphrase`. A `password` replaces only the password.
- Connection fields under a step's `with` replace DAG-level `ssh` as a whole.

## Errors

Omitting `with.command` fails validation with a diagnostic naming that field.

A credential object with an unknown field, with both `secret` and `file`, with
a `secret` that does not match the ref grammar, or with `${...}` in `secret`
fails validation with a diagnostic naming the field, such as
`steps.deploy.with.key.secret`.

A ref that fails to resolve fails the run before any step runs, with an error
naming the field and the ref. A key read from a secret that is not a private
key fails the step with an error that names the ref and does not include the
value.

## Examples

```yaml
steps:
  - action: ssh.run
    with:
      host: example.invalid
      user: deploy
      key: ~/.ssh/id_ed25519
      command: echo hello
```

```yaml
ssh:
  host: example.invalid
  user: deploy
  key: { secret: ssh/deploy-key }
  passphrase: { secret: ssh/deploy-passphrase }
  bastion:
    host: jump.example.invalid
    user: deploy
    password: { secret: ssh/jump-password }
steps:
  - action: ssh.run
    with:
      command: echo hello
```
