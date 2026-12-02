---
name: dagu
description: Authors, validates and troubleshoots Dagu workflow DAGs written in YAML, and operates Dagu through its CLI. Use when you create or debug a DAG file, choose a step action, write an agent or chat step with tools and skills, build a remote action package, run or inspect DAGs and runs with the dagu command, or set up a build workflow or an external agent harness. Also covers operating a running Dagu server (MCP, REST, remote CLI context).
---

# Dagu

Dagu runs workflows that are YAML DAGs. This skill gives short defaults and routes each task to one reference file.

## Procedure

1. Read the defaults below.
2. Open the reference file that matches the task (see the routes below).
3. Write or change the DAG.
4. Run `dagu validate <file>` and fix each error. Use `dagu schema dag` to read the fields and their shapes. Do not guess a field name.
5. Run `dagu example` to see DAG patterns.

## Defaults

- Use `type: graph` for a new DAG. It supports sequential flow with `depends:` and parallel flow.
- Use `type: agent` only when an LLM must choose the step order at run time. Use `type: build` only for local file pipelines with reuse.
- Give every step an `id`. Add `name` only when the display label must differ from the `id`.
- Prefer an action to a shell command. Examples: `file.*`, `js.run`, `router.route`, `template.render`, `state.*`, `artifact.*`, `xlsx.*`.
- Use scoped references for named values: `${params.NAME}`, `${env.NAME}`, `${consts.NAME}` and `${context.*}`.
- Treat `${step_id.stdout}` as a log file path, not as the content of stdout.
- Do not assume that `bash` exists. Set `with.shell` or a shebang only after you check the target host.
- For requests against a running Dagu server (list, create, run, stop, schedule), follow `references/server-operations.md`: detect whether a server exists without asking, then prefer MCP, then REST, then a CLI remote context, and use the local CLI or file edits only as a stated last resort. With no server detected, work locally as usual. A local CLI pointed at the server's data directory is not a server request.

## Routes

- Rules, defaults, output forms and worked examples: `references/authoring.md`.
- Choose a step action or check its keys, such as `run`, `dag.run`, `parallel`, `human.task`, `chat.completion`, `agent.run`, `browser.*`: `references/steptypes.md`.
- Agent skills for `chat.completion` and `agent.run` (folder layout, front matter, `load_skill`, `read_skill_file`, the skills API): the section `Skills` of `references/steptypes.md`.
- Run, inspect, enqueue and clean DAGs from the command line: `references/cli.md`.
- A running Dagu server (read or change DAGs, start, stop or retry runs, check run status and logs through MCP, REST or a remote context): `references/server-operations.md`.
- Run metadata with `${context.*}` and declared step `outputs:`: `references/context.md`.
- A reusable `dagu-action.yaml` package: `references/dagu-action.md`.
- A `type: build` workflow, path references and reuse: `references/build.md`.
- Files of the working directory in a step: `references/file-dependencies.md`.
- External CLI agents with `harness.run`: `references/harnesses.md`.

## Example of Params, template step, and artifacts

```yaml
params:
  type: object
  properties:
    name:
      type: string
      maxLength: 50
    age:
      type: integer
      minimum: 0
      maximum: 120
    favorite_color:
      type: string
  required: [name, age]

steps:
  - id: render
    action: template.render
    with:
      data:
        name: ${params.name}
        age: ${params.age}
        favorite_color: ${params.favorite_color}
      template: |
        Hello, {{ .name }}!
        You are {{ .age }} years old.
        {{- if .favorite_color }}
        Your favorite color is {{ .favorite_color }}.
        {{- end }}
    stdout:
      artifact: greeting.txt
```

## Example of Large Command Output as Artifact

```yaml
steps:
  - id: report
    run: ./generate-report --format markdown
    stdout:
      artifact: reports/report.md
```

## Example of Reproducible External CLI

```yaml
tools:
  - jqlang/jq@jq-1.7.1

steps:
  - id: inspect
    run: jq --version
```

## Example of Object-Form Output

```yaml
steps:
  - id: inspect_build
    run: echo '{"version":"v1.2.3","artifact":{"url":"https://example.test/app.tgz"}}'
    output:
      # decode + select act as a lightweight contract check:
      # malformed JSON or a missing selected field fails the step.
      version:
        from: stdout
        decode: json
        select: .version
      artifact:
        from: stdout
        decode: json
        select: .artifact

  - id: publish
    depends: [inspect_build]
    output:
      versionLabel: "ver - ${inspect_build.output.version}"
      artifactUrl: "${inspect_build.output.artifact.url}"
```

## Example of Action Outputs

```yaml
steps:
  - id: classify
    run: ./classify.sh "${params.INPUT}"
    stdout:
      outputs:
        fields:
          label:
            decode: json
            select: .label
          confidence:
            decode: json
            select: .confidence

  - id: publish
    depends: [classify]
    action: outputs.write
    with:
      values:
        label: ${classify.outputs.label}
        reviewed: false
```

## Example of Human Input

```yaml
steps:
  - id: review
    action: human.task
    with:
      prompt: Choose the deployment target
      form:
        type: object
        properties:
          environment:
            type: string
            enum: [staging, production]
          note:
            type: string
            default: ""
        required: [environment]

  - id: deploy
    depends: [review]
    run: ./deploy --environment '${steps.review.outputs.environment}' --note '${steps.review.outputs.note}'
```

Complete the task from a local CLI context with `dagu human-task complete --run-id=<run-id> --step=review --input environment=production <dag-name>`. A form is optional for acknowledgement-only tasks. Human tasks cannot be used in sub-DAGs; a distributed root run is re-queued through the scheduler after completion.

## Reference Guide

Load only the file you need:

- `references/steptypes.md` when choosing an action or checking action-specific behavior such as `human.task`, `dag.run`, `parallel`, `git.worktree.*`, `jq.filter`, `js.run`, `router.route`, `file.*`, `xlsx.*`, `state.*`, `template.render`, `chat.completion`, `browser.*`, or `computer.*`
- `references/dagu-action.md` when creating a reusable `dagu-action.yaml` package or checking action input/output schema behavior
- `references/cli.md` when choosing or using Dagu CLI commands, including workflow inspection, execution, and cleanup operations, writing or running workflow tests (`*.test.yaml` files and `dagu test`), and browser sessions for building a browser step on a site you have not seen
- `references/server-operations.md` when the task targets a running Dagu server: reading or changing DAGs, starting, stopping or retrying runs, or checking run status and logs through MCP, REST, or a remote context
- `references/context.md` when using `${context.*}` metadata references or declared step `outputs:`
- `references/build.md` when creating or troubleshooting a `type: build` file workflow, path references, reuse decisions, or `--no-reuse`
- `references/file-dependencies.md` when a DAG needs scripts, configuration, or other files from its working directory
- `references/harnesses.md` only when the DAG invokes external CLI harnesses through `harness.run`
- `references/coming-from-rundeck.md` when moving Rundeck nodes, node filters, or jobs that dispatch to nodes to Dagu inventories and steps with `nodes`
- `references/coming-from-ansible.md` when moving Ansible inventories, plays, `serial`, `forks`, or `--limit` to Dagu inventories and steps with `nodes`
