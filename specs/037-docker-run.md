# Spec 037: Docker Run Action

## Scope

This spec defines the configuration boundary for `docker.run`, and the
[output file](#output-file) of a program that Dagu runs in a container.
It does not define Docker Engine behavior, registry authentication, container
cleanup, or other behavior of the DAG-level `container` field.

## Goal

Workflow authors can validate container action configuration before running
workloads against a daemon.

## Behavior

- `with.image` selects an image for a new container.
- `with.container_name` can select an existing container. When supplied with
  `with.image`, it names the new container.
- At least one target is required, unless the step sets no other `with` field
  than `command` and the step or the DAG has a `container`. The step then runs
  in that container.
- `with.exec` requires `with.container_name`.
- `with.command` accepts the command shapes defined by
  [Spec 014: Step Run Command](014-step-run-command.md).
- `dagu validate` accepts a valid image-based action without contacting a daemon.
- A `with` field the action does not define is ignored. `dagu validate` accepts
  the step with a warning that names the field and, when a defined field is a
  likely misspelling of it, suggests that field. The keys inside `container`,
  `host`, `network`, and `exec` are not checked.

## Output file

A program in a container writes its [outputs](012-step-outputs.md) to
`DAGU_OUTPUT_FILE`, as a program on the host does. This holds for `docker.run`,
a step with `container`, a step in the container of the DAG, and `harness.run`
in a container.

- `DAGU_OUTPUT_FILE` and `${context.paths.step_output_file}` name a file in the
  container, in the folder `/__dagu_output`. The program gets
  `DAGU_OUTPUT_FILE` in its environment.
- Each attempt of a step gets a file of its own, so steps that run in one
  container at the same time do not share a file.
- Before the program starts, Dagu creates the file empty. Any user can write
  it, so a container that runs as another user or with remapped users can too.
- After the program succeeds, Dagu copies the file to the host. With a list of
  commands, the copy comes after the last one. Dagu removes a new container
  only after the copy.
- `max_output_size` applies to the file as on the host.
- Dagu creates and copies the file through the API of the daemon. So it works
  with a remote daemon, with Podman, and in a container that already runs, and
  the image needs no shell and no tools.
- A new container with a read-only root filesystem gets a volume of its own
  for the folder. When Dagu removes the container, it removes that volume and
  no other. A container that Dagu keeps keeps the volume.
- A container that Dagu does not remove after the step keeps no file. Dagu
  removes the file with `rm`, run as the user of the step. When that fails, as
  in a stopped container, an image without `rm`, or the volume of a read-only
  root filesystem, Dagu empties the file instead.
- When Dagu cannot create the file, or cannot copy all of it, the rule of
  [Spec 012](012-step-outputs.md#output-file-lifecycle) applies, and Dagu
  writes nothing to the output file on the host. An existing container with a
  read-only root filesystem is such a case.

## Errors

Missing target configuration fails validation or execution before a container
starts. The diagnostic identifies the missing target or required configuration.
A step that sets no other `with` field than `command` and has no `container` to
run in still loads. `dagu validate` accepts it with a warning that names the
step and the missing target, and the step fails when it runs.
Exec options without a container name fail validation with a diagnostic naming
`container_name`.

## Examples

```yaml
steps:
  - action: docker.run
    with:
      image: alpine:3
      command: echo hello
```

A step publishes the version that its container writes:

```yaml
steps:
  - id: build
    action: docker.run
    with:
      image: alpine:3
      command: sh -c 'echo version=1.2.3 > "$DAGU_OUTPUT_FILE"'
    outputs:
      - name: version

  - id: deploy
    run: ./deploy.sh "${steps.build.outputs.version}"
```
