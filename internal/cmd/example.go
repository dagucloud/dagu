// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/spf13/cobra"
)

type exampleEntry struct {
	ID          int
	Name        string
	Description string
	Content     string
	// template is set for a connection's starter DAG, whose content names
	// the connection that --connection gives.
	template *connection.Template
}

const (
	exampleConnectionFlag = "connection"
	// exampleConnection is the connection name that starter DAGs show
	// unless --connection names another.
	exampleConnection = "work"
	// exampleConnectionPrefix starts the names of the starter DAGs.
	exampleConnectionPrefix = "connection-"
)

var examples = []exampleEntry{
	{
		ID:          1,
		Name:        "parallel-steps",
		Description: "Run steps in parallel using depends",
		Content: `type: graph
defaults:
  retry_policy:
    limit: 2
    interval_sec: 5
steps:
  - name: setup
    run: echo "preparing data"
  - name: task-a
    run: echo "processing batch A"
    depends: [setup]
  - name: task-b
    run: echo "processing batch B"
    depends: [setup]
  - name: task-c
    run: echo "processing batch C"
    depends: [setup]
  - name: aggregate
    run: echo "all tasks finished"
    depends: [task-a, task-b, task-c]
`,
	},
	{
		ID:          2,
		Name:        "output-passing",
		Description: "Use publish-only object-form output between steps",
		Content: `type: graph
steps:
  - id: publish_version
    output:
      version: "2.5.0"
  - id: publish_metadata
    output:
      build: abc123
      env: staging
  - id: publish_release
    output:
      version_label: "v${publish_version.output.version}"
      target_env: "${publish_metadata.output.env}"
    depends: [publish_version, publish_metadata]
  - id: deploy
    run: echo "deploying ${publish_release.output.version_label} build ${publish_metadata.output.build} to ${publish_release.output.target_env}"
    depends: [publish_release]
`,
	},
	{
		ID:          3,
		Name:        "schedule-params-env",
		Description: "Schedule a daily DAG with params and env vars",
		Content: `type: graph
schedule: "@daily" # Midnight; equivalent to "0 0 * * *"
catchup_window: "12h"
defaults:
  retry_policy:
    limit: 2
    interval_sec: 5
params:
  - name: ENV
    type: string
    enum: [DEV, STG, PROD]
    description: Target environment for the scheduled batch run
    required: true
    default: STG
  - name: BATCH_SIZE
    type: integer
    minimum: 1
    maximum: 1000
    description: Number of records processed per batch
    required: true
    default: 100
env:
  - LOG_LEVEL: "info"
  - TIMESTAMP: "` + "`date +%Y%m%d`" + `"
steps:
  - name: extract
    run: echo "extracting ${params.BATCH_SIZE} records in ${params.ENV}"
  - name: transform
    run: echo "transforming with LOG_LEVEL=${env.LOG_LEVEL}"
    depends: [extract]
  - name: load
    run: echo "loading batch from ${env.TIMESTAMP}"
    depends: [transform]
`,
	},
	{
		ID:          4,
		Name:        "defaults-and-retry",
		Description: "Set step defaults with retry and continue_on",
		Content: `type: graph
defaults:
  retry_policy:
    limit: 3
    interval_sec: 5
  continue_on: failed
steps:
  - name: fetch-data
    run: "curl -sf https://httpbin.org/status/200 || exit 1"
  - name: process
    run: echo "processing data"
    depends: [fetch-data]
  - name: cleanup
    run: echo "done"
    retry_policy:
      limit: 1
      interval_sec: 1
    depends: [process]
`,
	},
	{
		ID:          5,
		Name:        "preconditions",
		Description: "Guard steps with preconditions",
		Content: `type: graph
defaults:
  retry_policy:
    limit: 2
    interval_sec: 5
params:
  - name: ENV
    type: string
    enum: [DEV, STG, PROD]
    description: Deployment environment; only PROD satisfies the gate
    required: true
    default: STG
steps:
  - name: check-env
    run: echo "verifying environment"
  - name: deploy
    run: echo "deploying application"
    preconditions:
      - condition: "${params.ENV}"
        expected: "PROD"
    depends: [check-env]
  - name: notify
    run: echo "deployment complete"
    depends: [deploy]
`,
	},
	{
		ID:          6,
		Name:        "lifecycle-hooks",
		Description: "Use handler_on for init, success, failure, exit",
		Content: `type: graph
defaults:
  retry_policy:
    limit: 2
    interval_sec: 5
handler_on:
  init:
    run: echo "workflow starting"
  success:
    run: echo "all steps succeeded"
  failure:
    run: echo "a step failed"
  exit:
    run: echo "cleanup complete"
steps:
  - name: step-1
    run: echo "running step 1"
  - name: step-2
    run: echo "running step 2"
    depends: [step-1]
`,
	},
	{
		ID:          7,
		Name:        "http-requests",
		Description: "Make HTTP requests and parse JSON response fields",
		Content: `type: graph
defaults:
  retry_policy:
    limit: 2
    interval_sec: 5
steps:
  - id: get_todo
    action: http.request
    with:
      method: GET
      url: https://jsonplaceholder.typicode.com/todos/1
    output:
      # decode + select act as a lightweight contract check.
      # malformed JSON or a missing selected field fails the step,
      # so the normal retry_policy can retry it.
      title:
        from: stdout
        decode: json
        select: .title
      completed:
        from: stdout
        decode: json
        select: .completed
  - id: show_result
    run: 'echo "Todo: ${get_todo.output.title} (completed=${get_todo.output.completed})"'
    depends: [get_todo]
`,
	},
	{
		ID:          8,
		Name:        "docker-container",
		Description: "Run steps inside a Docker container",
		Content: `type: graph
defaults:
  retry_policy:
    limit: 2
    interval_sec: 5
container:
  image: python:3.13-slim
  volumes:
    - /tmp/dagu-example:/work
steps:
  - name: write-data
    run: >-
      python -c "with open('/work/data.txt', 'w') as f: f.write('Hello from Dagu!')"
  - name: process
    run: >-
      python -c "with open('/work/data.txt') as f: print(f.read().upper())"
    depends: [write-data]
`,
	},
	{
		ID:          9,
		Name:        "sub-dag",
		Description: "Call another DAG as a sub-workflow",
		Content: `type: graph
defaults:
  retry_policy:
    limit: 2
    interval_sec: 5
steps:
  - name: prepare
    run: echo "starting main workflow"
  - name: run-etl
    action: dag.run
    with:
      dag: etl-job
      params:
        SOURCE: /data/input.csv
        TARGET: /data/output.csv
    depends: [prepare]
  - name: done
    run: echo "pipeline complete"
    depends: [run-etl]
---
name: etl-job
params:
  - name: SOURCE
    type: string
    description: Input dataset or file path received from the parent DAG
    required: true
    default: /data/default-input.csv
  - name: TARGET
    type: string
    description: Output dataset or file path produced by the sub-DAG
    required: true
    default: /data/default-output.csv
type: graph
steps:
  - name: extract
    run: echo "extracting from ${params.SOURCE}"
  - name: load
    run: echo "loading into ${params.TARGET}"
    depends: [extract]
`,
	},
	{
		ID:          10,
		Name:        "conditional-routing",
		Description: "Route execution based on step output",
		Content: `type: graph
defaults:
  retry_policy:
    limit: 2
    interval_sec: 5
steps:
  - id: check_status
    output:
      status: success
  - id: route
    action: router.route
    with:
      value: ${check_status.output.status}
      routes:
        success: [on_success]
        "re:.*": [on_failure]
    depends: [check_status]
  - id: on_success
    run: echo "status was success"
  - id: on_failure
    run: echo "status was something else"
`,
	},
	{
		ID:          11,
		Name:        "custom-action",
		Description: "Define a typed reusable action with actions and with",
		Content: `type: graph
actions:
  release.announce:
    description: Print a reusable release announcement
    input_schema:
      type: object
      additionalProperties: false
      required: [channel, version]
      properties:
        channel:
          type: string
          enum: [changelog, email, slack]
        version:
          type: string
        summary:
          type: string
          default: Ready for rollout
    template:
      run: echo {{ json .input.channel }} release {{ json .input.version }} - {{ json .input.summary }}
steps:
  - id: build
    output:
      version: "v1.2.3"
  - id: announce_changelog
    action: release.announce
    with:
      channel: changelog
      version: ${build.output.version}
    depends: [build]
  - id: announce_email
    action: release.announce
    with:
      channel: email
      version: ${build.output.version}
      summary: Sent to subscribers
    depends: [build]
`,
	},
	{
		ID:          12,
		Name:        "template-step",
		Description: "Render a deployment config artifact with structured data",
		Content: `type: graph
params:
  - name: ENV
    type: string
    enum: [DEV, STG, PROD]
    description: Target environment for the rendered config
    required: true
    default: STG
steps:
  - id: build
    output:
      version: "v1.2.3"
  - id: render_config
    action: template.render
    with:
      template: |
        APP_ENV={{ .env }}
        APP_VERSION={{ .version }}
        FEATURE_FLAG=true
      output: ${context.paths.artifacts_dir}/deploy.env
      data:
        env: ${params.ENV}
        version: ${build.output.version}
    depends: [build]
  - id: preview
    run: cat ${context.paths.artifacts_dir}/deploy.env
    depends: [render_config]
`,
	},
	{
		ID:          13,
		Name:        "harness-step",
		Description: "Build a harness prompt with template and write the result as an artifact",
		Content: `type: graph
harness:
  # DAG-level defaults for harness steps.
  provider: claude
  model: sonnet
steps:
  - id: gather_issue
    output:
      issue: "scheduler retries the same task after it already succeeded"
  - id: build_prompt
    action: template.render
    with:
      template: |
        Review this workflow issue and suggest a fix:

        {{ .issue }}
      data:
        issue: ${gather_issue.output.issue}
    output: HARNESS_PROMPT
    depends: [gather_issue]
  - id: analyze
    action: harness.run
    with:
      prompt: ${HARNESS_PROMPT}
      effort: high
    output: ANALYSIS
    depends: [build_prompt]
  - id: report
    action: template.render
    with:
      template: |
        # Harness Review

        ## Issue

        {{ .issue }}

        ## Suggested Fix

        {{ .analysis }}
      output: ${context.paths.artifacts_dir}/harness-report.md
      data:
        issue: ${gather_issue.output.issue}
        analysis: ${ANALYSIS}
    depends: [analyze]
`,
	},
	{
		ID:          14,
		Name:        "named-harnesses",
		Description: "Define a named harness under harnesses and call it from a step",
		Content: `type: graph
harnesses:
  # Named custom harness adapters can override or extend built-ins.
  gemini-custom:
    binary: gemini
    prompt_mode: flag
    prompt_flag: --prompt
    option_flags:
      model: --model
steps:
  - id: gather_task
    output:
      task: "Summarize the deployment checklist for the next engineer"
  - id: build_prompt
    action: template.render
    with:
      template: |
        {{ .task }}

        Return a short handoff note.
      data:
        task: ${gather_task.output.task}
    output: PROMPT
    depends: [gather_task]
  - id: summarize
    action: harness.run
    with:
      prompt: ${PROMPT}
      provider: gemini-custom
      model: gemini-2.5-pro
    output: SUMMARY
    depends: [build_prompt]
  - id: save_summary
    action: template.render
    with:
      template: |
        {{ .summary }}
      output: ${context.paths.artifacts_dir}/handoff.md
      data:
        summary: ${SUMMARY}
    depends: [summarize]
`,
	},
	{
		ID:          15,
		Name:        "js-transform",
		Description: "Extract links from fetched HTML with a sandboxed JavaScript step",
		Content: `type: graph
steps:
  - id: fetch
    action: http.request
    with:
      method: GET
      url: https://example.com
    output: HTML
  - id: links
    action: js.run
    with:
      input: ${HTML}
      script: |
        const urls = new Set();
        for (const m of input.matchAll(/href="([^"]+)"/g)) {
          urls.add(new URL(m[1], "https://example.com").href);
        }
        return [...urls];
    output: LINKS
    depends: [fetch]
  - id: report
    action: js.run
    with:
      input: ${LINKS}
      format: json
      script: |
        return input.length + " links, first: " + (input[0] || "none");
    depends: [links]
`,
	},
}

// exampleList returns the built-in examples, followed by the starter DAGs
// of connections while connections are on.
func exampleList(connections bool) []exampleEntry {
	list := slices.Clone(examples)
	if !connections {
		return list
	}
	for _, tmpl := range connection.Templates() {
		list = append(list, exampleEntry{
			ID:          len(list) + 1,
			Name:        exampleConnectionPrefix + tmpl.ID,
			Description: tmpl.Description,
			template:    &tmpl,
		})
	}
	return list
}

// ExampleCount returns the number of built-in examples. The starter DAGs
// of connections, while connections are on, follow them.
func ExampleCount() int { return len(examples) }

// exampleConnectionsEnabled reports whether the configuration turns the
// experimental connections on. A configuration that fails to load leaves
// them off, so the built-in examples still show.
func exampleConnectionsEnabled(cmd *cobra.Command) bool {
	cfg, _, err := loadCommandConfig(cmd, nil)
	return err == nil && cfg.ConnectionsEnabled
}

// Example creates the 'example' CLI command that displays example DAG definitions.
func Example() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "example [number|name]",
		Short: "Show example DAG definitions",
		Long: `Display example DAG definitions to help you get started.

Run without arguments to list all available examples.
Name an example by its number or its name to show it. Numbers shift as
examples are added; names stay.`,
		Example: `  dagu example                  List all available examples
  dagu example parallel-steps   Show the parallel-steps example
  dagu example 1                Show the first example`,
		ValidArgsFunction: completeExample,
		Args:              cobra.MaximumNArgs(1),
		RunE:              runExample,
		// An example is the definition to start a new workflow from.
		SuggestFor: []string{"init", "new"},
	}
	registerFlag(cmd, configFlag)
	registerFlag(cmd, daguHomeFlag)
	cmd.Flags().String(exampleConnectionFlag, exampleConnection, "Connection name that a connection-* starter DAG names")
	// The flag and the starter DAGs show only while connections are on.
	_ = cmd.Flags().MarkHidden(exampleConnectionFlag)
	help := cmd.HelpFunc()
	cmd.SetHelpFunc(func(c *cobra.Command, args []string) {
		if exampleConnectionsEnabled(c) {
			c.Flags().Lookup(exampleConnectionFlag).Hidden = false
			c.Long += " The connection-* examples\nare starter DAGs for a connection; --connection fills in its name."
			c.Example += "\n  dagu example " + exampleConnectionPrefix + "mcp-call --connection work"
		}
		help(c, args)
	})
	return cmd
}

// completeExample completes the names and numbers that 'dagu example'
// shows, so the starter DAGs complete only while connections are on.
func completeExample(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	list := exampleList(exampleConnectionsEnabled(cmd))
	names := make([]string, 0, 2*len(list))
	for _, e := range list {
		names = append(names, e.Name, strconv.Itoa(e.ID))
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}

func runExample(cmd *cobra.Command, args []string) error {
	w := cmd.OutOrStdout()
	connections := exampleConnectionsEnabled(cmd)
	if !connections && cmd.Flags().Changed(exampleConnectionFlag) {
		return fmt.Errorf("unknown flag: --%s", exampleConnectionFlag)
	}

	if len(args) == 0 {
		if cmd.Flags().Changed(exampleConnectionFlag) {
			return errors.New("--connection needs the number or name of a connection-* example")
		}
		return listExamples(cmd, connections)
	}

	if args[0] == "help" {
		return cmd.Help()
	}

	e, err := findExample(exampleList(connections), args[0])
	if err != nil {
		return err
	}
	content, err := exampleContent(cmd, e)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(w, "# Example %d: %s\n", e.ID, titleCase(e.Name))
	_, _ = fmt.Fprintf(w, "# %s\n\n", e.Description)
	_, _ = fmt.Fprint(w, content)

	return nil
}

// findExample returns the example of list whose number or name is arg.
func findExample(list []exampleEntry, arg string) (exampleEntry, error) {
	if id, err := strconv.Atoi(arg); err == nil && id >= 1 && id <= len(list) {
		return list[id-1], nil
	}
	for _, e := range list {
		if e.Name == arg {
			return e, nil
		}
	}
	return exampleEntry{}, fmt.Errorf("invalid example ID %q: give a number between 1 and %d, or a name that 'dagu example' lists", arg, len(list))
}

// exampleContent returns e's YAML, with the --connection name filled in
// for a starter DAG.
func exampleContent(cmd *cobra.Command, e exampleEntry) (string, error) {
	if e.template == nil {
		if cmd.Flags().Changed(exampleConnectionFlag) {
			return "", errors.New("--connection applies only to the connection-* examples")
		}
		return e.Content, nil
	}
	name, err := cmd.Flags().GetString(exampleConnectionFlag)
	if err != nil {
		return "", err
	}
	return e.template.Spec(name)
}

func listExamples(cmd *cobra.Command, connections bool) error {
	w := cmd.OutOrStdout()

	_, _ = fmt.Fprintln(w, "Available DAG examples:")
	_, _ = fmt.Fprintln(w)

	for _, e := range exampleList(connections) {
		_, _ = fmt.Fprintf(w, "  %-4d %-24s %s\n", e.ID, e.Name, e.Description)
	}

	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintln(w, "Usage: dagu example <number|name>")
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintln(w, `Tip: Use "dagu schema dag" to explore all DAG fields and options.`)

	return nil
}

func titleCase(s string) string {
	words := strings.Split(s, "-")
	for i, w := range words {
		if len(w) > 0 {
			words[i] = stringutil.UpperFirst(w)
		}
	}
	return strings.Join(words, " ")
}
