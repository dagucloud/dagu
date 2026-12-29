# Spec 042: SSH Run Action

## Scope

This spec defines the configuration boundary for `ssh.run`, and how its
command returns the output file of its step.
It does not define SSH protocol behavior, host-key management, SFTP transfers,
or the lifetime of remote processes after disconnection.

## Goal

Workflow authors can validate an SSH command before connecting to its host.
A program on the server publishes outputs as a program on the Dagu host does.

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

### Output file

These rules apply to a step that declares `outputs` and runs `ssh.run`, or
runs without an action on the host of DAG-level `ssh`. They give the step the
output file of [Spec 012: Step Outputs](012-step-outputs.md) on the server. A
step without `outputs` runs its command in one session, with no file on the
server. Outputs do not work with a forced command (`command=` in
`authorized_keys`, or `ForceCommand`), which the server runs in each session.

- Before the command, the shell on the server creates the file as
  `/tmp/dagu-output-` and a random name, with mode `0600`. Nobody can guess
  the name to place a file or a link there first.
- The shell exports `DAGU_OUTPUT_FILE` with that path to the command.
  `$DAGU_OUTPUT_FILE` and `${context.paths.step_output_file}` in the command
  resolve to it too.
- After the command succeeds, Dagu opens a second session on the same
  connection. It removes the file from the server and sends its content,
  which Dagu writes to the output file on the host and parses there.
- The shell prints the path of the file on a line of its own before the
  content. Dagu skips everything up to that line, such as what startup files
  of the shell print.
- Dagu reads at most one byte more than `max_output_size` of the content. It
  writes the file on the host only after the session ends without an error,
  so a connection that drops leaves no part of the content there.
- After the command fails, the second session only removes the file.
- A stop or a timeout while the command runs closes the connection, and the
  file stays on the server, since the command can still write to it there.
- Both sessions run the shell of the step, so a shell that runs as another
  user, such as through `sudo`, can read the file.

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

When the server cannot create the output file, the step fails before its
command runs, and the shell writes the reason to the stderr of the step. When
Dagu cannot read the file after the command succeeds, the step fails with the
reason.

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

```yaml
steps:
  - id: build
    action: ssh.run
    with:
      host: example.invalid
      user: deploy
      command: sh -c 'printf "version=1.2.3\n" > "$DAGU_OUTPUT_FILE"'
    outputs:
      - name: version
  - id: deploy
    run: ./deploy.sh "${steps.build.outputs.version}"
```
