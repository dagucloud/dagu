// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/buildenv"
	"github.com/dagucloud/dagu/v2/internal/cmn/mailer/oauthconfig"
	"github.com/dagucloud/dagu/v2/internal/ir"
	_ "github.com/dagucloud/dagu/v2/internal/runtime/builtin/harness"
	"github.com/dagucloud/dagu/v2/internal/runtimeenv/transport"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHarnessWorkingDirWarnings(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		root        string
		step        string
		opts        []spec.LoadOption
		wantWarning bool
	}{
		{name: "Missing", wantWarning: true},
		{name: "Step", step: "    working_dir: ./repo\n"},
		{name: "Root", root: "working_dir: ./repo\n"},
		{name: "Expression", step: "    working_dir: ${params.repo}\n", root: "params:\n  repo: ./repo\n"},
		{name: "Base", opts: []spec.LoadOption{spec.WithBaseConfigContent([]byte("working_dir: ./repo\n"))}},
		{name: "Default", opts: []spec.LoadOption{spec.WithDefaultWorkingDir("./repo")}},
		{name: "StepContainer", step: "    container: {image: alpine, working_dir: /repo}\n"},
		{name: "RootContainer", root: "container: {image: alpine, working_dir: /repo}\n"},
		{name: "ContainerMissing", step: "    container: {image: alpine}\n", wantWarning: true},
		{name: "ContainerHostDir", root: "working_dir: ./repo\n", step: "    container: {image: alpine}\n", wantWarning: true},
		{name: "ContainerDefault", step: "    container: {image: alpine}\n", opts: []spec.LoadOption{spec.WithDefaultWorkingDir("./repo")}, wantWarning: true},
		{name: "ContainerOverride", root: "container: {image: alpine, working_dir: /repo}\n", step: "    container: {image: alpine}\n", wantWarning: true},
		{name: "ContainerExec", step: "    container: {exec: agent, working_dir: /repo}\n"},
		{name: "BaseContainer", opts: []spec.LoadOption{spec.WithBaseConfigContent([]byte("container: {image: alpine, working_dir: /repo}\n"))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data := []byte("name: workspace-check\n" + tc.root + `steps:
  - id: review
    action: harness.run
    with:
      provider: claude
      prompt: Review this repository.
` + tc.step)
			for _, fromFile := range []bool{false, true} {
				var dag *ir.DAG
				var err error
				if fromFile {
					dag, err = spec.Load(context.Background(), createTempYAMLFile(t, string(data)), tc.opts...)
				} else {
					dag, err = spec.LoadYAML(context.Background(), data, tc.opts...)
				}
				require.NoError(t, err)
				if tc.wantWarning {
					require.Len(t, dag.BuildWarnings, 1)
					assert.Contains(t, dag.BuildWarnings[0], "workspace-check")
					assert.Contains(t, dag.BuildWarnings[0], "review")
					assert.Contains(t, dag.BuildWarnings[0], "working_dir")
				} else {
					assert.Empty(t, dag.BuildWarnings)
				}
			}
		})
	}
}

func TestHarnessWarningsInLocalDAG(t *testing.T) {
	t.Parallel()
	dag, err := spec.LoadYAML(context.Background(), []byte(`name: parent
working_dir: /parent
steps:
  - run: echo parent
---
name: child
steps:
  - id: review
    action: harness.run
    with:
      provider: claude
      prompt: Review this repository.
handler_on:
  success:
    action: harness.run
    with:
      provider: claude
      prompt: Summarize changes.
`))
	require.NoError(t, err)
	require.Len(t, dag.BuildWarnings, 2)
	for _, warning := range dag.BuildWarnings {
		assert.Contains(t, warning, "child")
	}
	assert.Contains(t, dag.BuildWarnings[0], "review")
	assert.Contains(t, dag.BuildWarnings[1], "success")
}

func TestHarnessWarningsInForeach(t *testing.T) {
	t.Parallel()
	data := []byte(`name: nested
steps:
  - id: loop
    foreach:
      items: [one]
      steps:
        - id: review
          action: harness.run
          with:
            provider: claude
            prompt: Review this repository.
`)
	dag, err := spec.LoadYAML(context.Background(), data)
	require.NoError(t, err)
	require.Len(t, dag.BuildWarnings, 1)
	assert.Contains(t, dag.BuildWarnings[0], "steps.loop.foreach.steps.review")

	dag, err = spec.LoadYAML(context.Background(), data, spec.WithDefaultWorkingDir(t.TempDir()))
	require.NoError(t, err)
	assert.Empty(t, dag.BuildWarnings)
}

func TestHarnessWarningsAfterBaseMerge(t *testing.T) {
	t.Parallel()
	base := []byte(`handler_on:
  success:
    action: harness.run
    with:
      provider: claude
      prompt: Summarize changes.
`)
	dag, err := spec.LoadYAML(context.Background(), []byte("working_dir: ./repo\nsteps:\n  - run: echo done\n"), spec.WithBaseConfigContent(base))
	require.NoError(t, err)
	assert.Empty(t, dag.BuildWarnings)
}

func TestBaseConfigParamsWarning(t *testing.T) {
	t.Parallel()
	data := []byte("name: parent\nsteps:\n  - run: echo parent\n---\nname: child\nsteps:\n  - run: echo child\n")

	dag, err := spec.LoadYAML(context.Background(), data, spec.WithBaseConfigContent([]byte("params:\n  - DAY_OF_WEEK: 3\n")))
	require.NoError(t, err)
	require.Len(t, dag.BuildWarnings, 1)
	assert.Contains(t, dag.BuildWarnings[0], "params in the base config are not supported")

	dag, err = spec.LoadYAML(context.Background(), data, spec.WithBaseConfigContent([]byte("consts:\n  - DAY_OF_WEEK: 3\n")))
	require.NoError(t, err)
	assert.Empty(t, dag.BuildWarnings)
}

func TestLoad(t *testing.T) {
	t.Parallel()

	t.Run("WithName", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `steps:
  - name: "1"
    run: "true"
`)
		dag, err := spec.Load(context.Background(), testDAG, spec.WithName("testDAG"))
		require.NoError(t, err)
		require.Equal(t, "testDAG", dag.Name)
	})

	// Error cases
	errorTests := []struct {
		name        string
		content     string
		useFile     bool
		errContains string
	}{
		{
			name:    "InvalidPath",
			useFile: false,
		},
		{
			name:        "UnknownField",
			content:     "invalidKey: test\n",
			useFile:     true,
			errContains: `DAG: unknown field "invalidKey".`,
		},
		{
			name:        "InvalidYAML",
			content:     "invalidyaml",
			useFile:     true,
			errContains: "invalidyaml",
		},
		{
			name:        "RemovedExecutorKeyHint",
			content:     "steps:\n  - name: a\n    executor: docker\n",
			useFile:     true,
			errContains: `Step "a": unknown field "executor". It has been removed; use "action"`,
		},
		{
			name:        "LegacyCamelCaseKeyHint",
			content:     "steps:\n  - name: a\n    run: \"true\"\n    retryPolicy:\n      limit: 2\n",
			useFile:     true,
			errContains: `Step "a": unknown field "retryPolicy". Did you mean "retry_policy"?`,
		},
		{
			name:        "RenamedPreconditionKeyHint",
			content:     "steps:\n  - name: a\n    run: \"true\"\n    precondition: \"test -f /tmp/x\"\n",
			useFile:     true,
			errContains: `use "preconditions"`,
		},
	}

	for _, tt := range errorTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var testDAG string
			if tt.useFile {
				testDAG = createTempYAMLFile(t, tt.content)
			} else {
				testDAG = "/tmp/non_existing_file_" + t.Name() + ".yaml"
			}
			_, err := spec.Load(context.Background(), testDAG)
			require.Error(t, err)
			if tt.errContains != "" {
				require.Contains(t, err.Error(), tt.errContains)
			}
		})
	}

	t.Run("MetadataOnly", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `
log_dir: /var/log/dagu
hist_retention_days: 90
max_clean_up_time_sec: 60
mail_on:
  failure: true
steps:
  - name: "1"
    run: "true"
`)
		dag, err := spec.Load(context.Background(), testDAG, spec.OnlyMetadata())
		require.NoError(t, err)
		// Steps should not be loaded in metadata-only mode
		require.Empty(t, dag.Steps)
		// Non-metadata fields from YAML should NOT be populated in metadata-only mode
		assert.Empty(t, dag.LogDir, "LogDir should be empty in metadata-only mode")
		assert.Nil(t, dag.MailOn, "MailOn should be nil in metadata-only mode")
		// The scheduler reads the retention to remove the runs past it.
		assert.Equal(t, 90, dag.HistRetentionDays)
		// Defaults are still applied by InitializeDefaults (not from YAML)
		assert.Equal(t, 5*time.Second, dag.MaxCleanUpTime, "MaxCleanUpTime should be default (5s), not YAML value (60s)")
	})
	t.Run("MetadataOnlyRetentionOverBase", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, "hist_retention_days: 30\n")
		opts := []spec.LoadOption{spec.WithBaseConfig(base), spec.OnlyMetadata(), spec.WithoutEval(), spec.SkipSchemaValidation()}

		inherited, err := spec.Load(context.Background(), createTempYAMLFile(t, "steps:\n  - run: \"true\"\n"), opts...)
		require.NoError(t, err)
		assert.Equal(t, 30, inherited.HistRetentionDays)

		days, err := spec.Load(context.Background(), createTempYAMLFile(t, "hist_retention_days: 365\nsteps:\n  - run: \"true\"\n"), opts...)
		require.NoError(t, err)
		assert.Equal(t, 365, days.HistRetentionDays)

		runs, err := spec.Load(context.Background(), createTempYAMLFile(t, "hist_retention_runs: 3\nsteps:\n  - run: \"true\"\n"), opts...)
		require.NoError(t, err)
		assert.Zero(t, runs.HistRetentionDays)
		assert.Equal(t, 3, runs.HistRetentionRuns)
	})
	t.Run("MetadataOnlySkipsExecutionValidation", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `
name: metadata-only-validation
env:
  - SERVICE=$consts.service
steps:
  - name: "1"
    run: "true"
`)
		dag, err := spec.Load(
			context.Background(),
			testDAG,
			spec.OnlyMetadata(),
			spec.WithoutEval(),
			spec.SkipSchemaValidation(),
		)
		require.NoError(t, err)
		require.Equal(t, "metadata-only-validation", dag.Name)
		require.Empty(t, dag.Steps)
	})
	t.Run("DefaultConfig", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `steps:
  - name: "1"
    run: "true"
`)
		dag, err := spec.Load(context.Background(), testDAG)

		require.NoError(t, err)

		// DAG level
		assert.Equal(t, "", dag.LogDir)
		assert.Equal(t, testDAG, dag.Location)
		assert.Equal(t, time.Second*5, dag.MaxCleanUpTime)
		assert.Equal(t, 30, dag.HistRetentionDays)
		assert.Equal(t, 0, dag.HistRetentionRuns)
		assert.Equal(t, 730, dag.SlotRetentionDays)

		// Step level
		require.Len(t, dag.Steps, 1)
		assert.Equal(t, "1", dag.Steps[0].Name, "1")
		require.Len(t, dag.Steps[0].Commands, 1)
		assert.Equal(t, "true", dag.Steps[0].Commands[0].Command)
	})
	t.Run("HistoryRetentionRuns", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `hist_retention_runs: 3
steps:
  - name: "1"
    run: "true"
`)
		dag, err := spec.Load(context.Background(), testDAG)
		require.NoError(t, err)

		assert.Equal(t, 0, dag.HistRetentionDays)
		assert.Equal(t, 3, dag.HistRetentionRuns)
	})
	t.Run("SlotRetentionDays", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `slot_retention_days: 90
steps:
  - run: "true"
`)
		dag, err := spec.Load(context.Background(), testDAG)
		require.NoError(t, err)
		assert.Equal(t, 90, dag.SlotRetentionDays)

		testDAG = createTempYAMLFile(t, `slot_retention_days: 0
steps:
  - run: "true"
`)
		_, err = spec.Load(context.Background(), testDAG)
		require.ErrorContains(t, err, "slot_retention_days must be > 0")
	})
	t.Run("RejectBothHistoryRetentionModesInSameDocument", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `hist_retention_days: 7
hist_retention_runs: 3
steps:
  - name: "1"
    run: "true"
`)
		_, err := spec.Load(context.Background(), testDAG)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "hist_retention_days and hist_retention_runs cannot both be specified")
	})
	t.Run("OverrideConfig", func(t *testing.T) {
		t.Parallel()

		// Base config has the following values:
		// MailOn: {Failure: true, Success: false}
		base := createTempYAMLFile(t, `env:
  LOG_DIR: "${HOME}/logs"
log_dir: "${LOG_DIR}"
smtp:
  host: "smtp.host"
  port: "25"
error_mail:
  from: "system@mail.com"
  to: "error@mail.com"
  prefix: "[ERROR]"
info_mail:
  from: "system@mail.com"
  to: "info@mail.com"
  prefix: "[INFO]"
mail_on:
  failure: true
`)
		// Overwrite the base config with the following values:
		// MailOn: {Failure: false, Success: true}
		testDAG := createTempYAMLFile(t, `mail_on:
  failure: false
  success: true

hist_retention_days: 7

steps:
  - name: "1"
    run: "true"
`)
		dag, err := spec.Load(context.Background(), testDAG, spec.WithBaseConfig(base))
		require.NoError(t, err)

		// Check if the MailOn values are overwritten
		assert.False(t, dag.MailOn.Failure)
		assert.True(t, dag.MailOn.Success)
	})
	t.Run("OverrideErrorMailPrefixOnly", func(t *testing.T) {
		t.Parallel()

		// Base config has error_mail with all fields set
		base := createTempYAMLFile(t, `error_mail:
  from: "base@example.com"
  to: "error@example.com"
  prefix: "[BASE-ERROR]"
  attach_logs: true
info_mail:
  from: "base@example.com"
  to: "info@example.com"
  prefix: "[BASE-INFO]"
wait_mail:
  from: "base@example.com"
  to: "wait@example.com"
  prefix: "[BASE-WAIT]"
`)
		// Child DAG only overrides prefix - this should work without
		// requiring other fields to be specified (GitHub issue #1512)
		testDAG := createTempYAMLFile(t, `error_mail:
  prefix: "[OVERRIDE-ERROR]"
info_mail:
  prefix: "[OVERRIDE-INFO]"
wait_mail:
  prefix: "[OVERRIDE-WAIT]"

steps:
  - name: "1"
    run: "true"
`)
		dag, err := spec.Load(context.Background(), testDAG, spec.WithBaseConfig(base))
		require.NoError(t, err)

		// Check if error_mail prefix is overridden
		require.NotNil(t, dag.ErrorMail)
		assert.Equal(t, "[OVERRIDE-ERROR]", dag.ErrorMail.Prefix, "error_mail prefix should be overridden")
		// Other fields should be inherited from base
		assert.Equal(t, "base@example.com", dag.ErrorMail.From, "error_mail from should be inherited from base")
		assert.Equal(t, []string{"error@example.com"}, dag.ErrorMail.To, "error_mail to should be inherited from base")
		assert.True(t, dag.ErrorMail.AttachLogs, "error_mail attach_logs should be inherited from base")

		// Check if info_mail prefix is overridden
		require.NotNil(t, dag.InfoMail)
		assert.Equal(t, "[OVERRIDE-INFO]", dag.InfoMail.Prefix, "info_mail prefix should be overridden")
		// Other fields should be inherited from base
		assert.Equal(t, "base@example.com", dag.InfoMail.From, "info_mail from should be inherited from base")
		assert.Equal(t, []string{"info@example.com"}, dag.InfoMail.To, "info_mail to should be inherited from base")

		// Check if wait_mail prefix is overridden
		require.NotNil(t, dag.WaitMail)
		assert.Equal(t, "[OVERRIDE-WAIT]", dag.WaitMail.Prefix, "wait_mail prefix should be overridden")
		// Other fields should be inherited from base
		assert.Equal(t, "base@example.com", dag.WaitMail.From, "wait_mail from should be inherited from base")
		assert.Equal(t, []string{"wait@example.com"}, dag.WaitMail.To, "wait_mail to should be inherited from base")
	})
	t.Run("OverrideSMTPCredentialsOnly", func(t *testing.T) {
		t.Parallel()

		// Base config has smtp with host and port set
		base := createTempYAMLFile(t, `smtp:
  host: "smtp.base.com"
  port: "587"
`)
		// Child DAG only overrides username and password
		// This should work and inherit host/port from base
		testDAG := createTempYAMLFile(t, `smtp:
  username: "override-user"
  password: "override-pass"

steps:
  - name: "1"
    run: "true"
`)
		dag, err := spec.Load(context.Background(), testDAG, spec.WithBaseConfig(base))
		require.NoError(t, err)

		// Check if SMTP username and password are set (from child)
		require.NotNil(t, dag.SMTP)
		assert.Equal(t, "override-user", dag.SMTP.Username, "smtp username should be set")
		assert.Equal(t, "override-pass", dag.SMTP.Password, "smtp password should be set")
		// Host and port should be inherited from base
		assert.Equal(t, "smtp.base.com", dag.SMTP.Host, "smtp host should be inherited from base")
		assert.Equal(t, "587", dag.SMTP.Port, "smtp port should be inherited from base")
	})
	t.Run("OAuthSMTPInheritanceIsAtomic", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `smtp:
  username: base@example.com
  oauth:
    provider: microsoft
    tenant_id: tenant
    client_id: client
    client_secret: secret
`)

		t.Run("InheritedUnchanged", func(t *testing.T) {
			dagFile := createTempYAMLFile(t, "steps:\n  - name: one\n    run: 'true'\n")
			dag, err := spec.Load(context.Background(), dagFile, spec.WithBaseConfig(base))
			require.NoError(t, err)
			require.NotNil(t, dag.SMTP)
			require.NotNil(t, dag.SMTP.OAuth)
			assert.Equal(t, oauthconfig.ProviderMicrosoft, dag.SMTP.OAuth.Provider)
		})

		t.Run("ChildPasswordReplacesOAuth", func(t *testing.T) {
			dagFile := createTempYAMLFile(t, `smtp:
  host: smtp.example.com
  port: 587
  username: child
  password: password
steps:
  - name: one
    run: "true"
`)
			dag, err := spec.Load(context.Background(), dagFile, spec.WithBaseConfig(base))
			require.NoError(t, err)
			require.NotNil(t, dag.SMTP)
			assert.Nil(t, dag.SMTP.OAuth)
			assert.Equal(t, "smtp.example.com", dag.SMTP.Host)
			assert.Equal(t, "password", dag.SMTP.Password)
		})

		t.Run("UsernameOnlyDoesNotReuseOAuth", func(t *testing.T) {
			dagFile := createTempYAMLFile(t, `smtp:
  username: child@example.com
steps:
  - name: one
    run: "true"
`)
			dag, err := spec.Load(context.Background(), dagFile, spec.WithBaseConfig(base))
			require.NoError(t, err)
			require.NotNil(t, dag.SMTP)
			assert.Nil(t, dag.SMTP.OAuth)
			assert.Empty(t, dag.SMTP.Host)
		})
	})
	t.Run("ChildOAuthReplacesPasswordSMTP", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `smtp:
  host: smtp.example.com
  port: 587
  username: base
  password: password
`)
		dagFile := createTempYAMLFile(t, `smtp:
  username: child@example.com
  oauth:
    provider: google_refresh
    client_id: client
    client_secret: secret
    refresh_token: refresh
steps:
  - name: one
    run: "true"
`)
		dag, err := spec.Load(context.Background(), dagFile, spec.WithBaseConfig(base))
		require.NoError(t, err)
		require.NotNil(t, dag.SMTP)
		require.NotNil(t, dag.SMTP.OAuth)
		assert.Equal(t, oauthconfig.ProviderGoogleRefresh, dag.SMTP.OAuth.Provider)
		assert.Empty(t, dag.SMTP.Host)
		assert.Empty(t, dag.SMTP.Password)
	})
	t.Run("WaitMailConfig", func(t *testing.T) {
		t.Parallel()

		// Test wait_mail loading independently with all fields
		dagFile := createTempYAMLFile(t, `
wait_mail:
  from: "wait@example.com"
  to:
    - "approvers@example.com"
    - "managers@example.com"
  prefix: "[APPROVAL REQUIRED]"
  attach_logs: false

mail_on:
  wait: true

steps:
  - name: "1"
    run: "true"
`)
		dag, err := spec.Load(context.Background(), dagFile)
		require.NoError(t, err)

		require.NotNil(t, dag.WaitMail)
		assert.Equal(t, "wait@example.com", dag.WaitMail.From)
		assert.Equal(t, []string{"approvers@example.com", "managers@example.com"}, dag.WaitMail.To)
		assert.Equal(t, "[APPROVAL REQUIRED]", dag.WaitMail.Prefix)
		assert.False(t, dag.WaitMail.AttachLogs)

		require.NotNil(t, dag.MailOn)
		assert.True(t, dag.MailOn.Wait)
	})
	t.Run("WaitMailSingleRecipient", func(t *testing.T) {
		t.Parallel()

		// Test wait_mail with single recipient (string format)
		dagFile := createTempYAMLFile(t, `
wait_mail:
  from: "wait@example.com"
  to: "single@example.com"
  prefix: "[WAIT]"

steps:
  - name: "1"
    run: "true"
`)
		dag, err := spec.Load(context.Background(), dagFile)
		require.NoError(t, err)

		require.NotNil(t, dag.WaitMail)
		assert.Equal(t, "wait@example.com", dag.WaitMail.From)
		assert.Equal(t, []string{"single@example.com"}, dag.WaitMail.To)
		assert.Equal(t, "[WAIT]", dag.WaitMail.Prefix)
		assert.False(t, dag.WaitMail.AttachLogs)
	})
}

func TestLoad_WorkerSelectorFromBaseConfig(t *testing.T) {
	t.Parallel()

	const step = `
steps:
  - name: "1"
    run: "true"
`
	tests := []struct {
		name string
		base string
		dag  string
		want map[string]string
	}{
		{
			name: "DAGSelectorUsesBaseEnv",
			base: `
env:
  WORKLOAD: batch-eu
`,
			dag: `
worker_selector:
  workload: "${WORKLOAD}"
`,
			want: map[string]string{"workload": "batch-eu"},
		},
		{
			name: "BaseSelectorUsesDAGEnvOverride",
			base: `
env:
  WORKLOAD: base-pool
worker_selector:
  workload: "${WORKLOAD}"
`,
			dag: `
env:
  WORKLOAD: child-pool
`,
			want: map[string]string{"workload": "child-pool"},
		},
		{
			name: "BaseSelectorUsesDAGParamOverride",
			base: `
params:
  - REGION: us
worker_selector:
  region: "${params.REGION}"
`,
			dag: `
params:
  - REGION: eu
`,
			want: map[string]string{"region": "eu"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			base := createTempYAMLFile(t, tt.base)
			dagFile := createTempYAMLFile(t, tt.dag+step)
			dag, err := spec.Load(context.Background(), dagFile, spec.WithBaseConfig(base))
			require.NoError(t, err)
			assert.Equal(t, tt.want, dag.WorkerSelector)
		})
	}
}

// worker_selector is one setting, whether it names labels or is local, so
// the one of a DAG replaces the other form in its base config.
func TestWorkerSelectorReplacesBaseForm(t *testing.T) {
	t.Parallel()

	const (
		local  = "worker_selector: local\n"
		labels = "worker_selector:\n  gpu: \"true\"\n"
		run    = "steps:\n  - run: \"true\"\n"
		// A DAG with approval steps cannot have labels.
		approval = "steps:\n  - run: \"true\"\n    approval:\n      prompt: Deploy?\n"
	)
	gpu := map[string]string{"gpu": "true"}
	for _, tc := range []struct {
		name, base, dag string
		selector        map[string]string
		forceLocal      bool
	}{
		{name: "LabelsOverLocal", base: local, dag: labels + run, selector: gpu},
		{name: "LocalOverLabels", base: labels, dag: local + run, forceLocal: true},
		{name: "LocalOverLabelsWithApproval", base: labels, dag: local + approval, forceLocal: true},
		{name: "InheritLocal", base: local, dag: run, forceLocal: true},
		{name: "InheritLabels", base: labels, dag: run, selector: gpu},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := createTempYAMLFile(t, tc.base)
			dag, err := spec.Load(t.Context(), createTempYAMLFile(t, tc.dag), spec.WithBaseConfig(base))
			require.NoError(t, err)
			assert.Equal(t, tc.selector, dag.WorkerSelector)
			assert.Equal(t, tc.forceLocal, dag.ForceLocal)
		})
	}
}

func TestLoad_HarnessDefinitionsBaseConfigMerge(t *testing.T) {
	t.Parallel()

	t.Run("SameNameOverrideReplacesWholeDefinition", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `
harnesses:
  gemini:
    binary: gemini
    prefix_args: ["run"]
    prompt_mode: flag
    prompt_flag: --prompt
    option_flags:
      model: --model
steps:
  - run: echo base
`)
		child := createTempYAMLFile(t, `
harnesses:
  gemini:
    binary: aider
    prompt_mode: stdin
steps:
  - action: harness.run
    with:
      prompt: Review this repository
      provider: gemini
`)

		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		require.Contains(t, dag.Harnesses, "gemini")

		def := dag.Harnesses["gemini"]
		require.NotNil(t, def)
		assert.Equal(t, "aider", def.Binary)
		assert.Nil(t, def.PrefixArgs)
		assert.Equal(t, ir.HarnessPromptModeStdin, def.PromptMode)
		assert.Empty(t, def.PromptFlag)
		assert.Nil(t, def.OptionFlags)
	})

	t.Run("NullEntryDeletesInheritedDefinition", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `
harnesses:
  gemini:
    binary: gemini
    prompt_mode: flag
    prompt_flag: --prompt
steps:
  - run: echo base
`)
		child := createTempYAMLFile(t, `
harnesses:
  gemini: null
steps:
  - run: echo child
`)

		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		assert.Nil(t, dag.Harnesses)
	})

	t.Run("NullDeletionRevealsBuiltin", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `
harnesses:
  gemini:
    binary: gemini
    prompt_mode: flag
    prompt_flag: --prompt
steps:
  - run: echo base
`)
		child := createTempYAMLFile(t, `
harnesses:
  gemini: null
steps:
  - action: harness.run
    with:
      prompt: Review this repository
      provider: gemini
`)

		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		assert.Nil(t, dag.Harnesses)
		require.Len(t, dag.Steps, 1)
		assert.Equal(t, "gemini", dag.Steps[0].ExecutorConfig.Config["provider"])
	})
}

func TestLoad_BaseHarnessConfigBuildsChildSteps(t *testing.T) {
	t.Parallel()

	t.Run("InheritsBaseHarnessDefaults", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `
harnesses:
  passthrough:
    binary: cat
    prompt_mode: stdin
harness:
  provider: passthrough
`)
		child := createTempYAMLFile(t, `
steps:
  - action: harness.run
    with:
      prompt: Review the repository
      stdin: |
        summarize the current branch
`)

		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		step := dag.Steps[0]
		assert.Equal(t, "harness", step.ExecutorConfig.Type)
		assert.Equal(t, "passthrough", step.ExecutorConfig.Config["provider"])
		assert.Equal(t, "summarize the current branch", step.Script)
	})

	t.Run("ChildStepCanReferenceBaseHarnessDefinition", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `
harnesses:
  passthrough:
    binary: cat
    prompt_mode: stdin
`)
		child := createTempYAMLFile(t, `
steps:
  - action: harness.run
    with:
      prompt: Review the repository
      provider: passthrough
`)

		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		step := dag.Steps[0]
		assert.Equal(t, "harness", step.ExecutorConfig.Type)
		assert.Equal(t, "passthrough", step.ExecutorConfig.Config["provider"])
	})
}

func TestSchedulingInheritance(t *testing.T) {
	t.Parallel()

	base := "overlap_policy: all\ncatchup_window: 24h\nskip_if_successful: true\nmax_active_runs: 3\nqueue: pool\n"
	for _, source := range []string{"file", "workspace", "embedded"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			basePath := filepath.Join(root, "base.yaml")
			require.NoError(t, os.WriteFile(basePath, []byte(base), 0600))
			opts := []spec.LoadOption{spec.WithoutEval()}
			switch source {
			case "file":
				opts = append(opts, spec.WithBaseConfig(basePath))
			case "workspace":
				workspaceDir := filepath.Join(root, "workspaces")
				require.NoError(t, os.MkdirAll(filepath.Join(workspaceDir, "ops"), 0750))
				require.NoError(t, os.WriteFile(filepath.Join(workspaceDir, "ops", "base.yaml"), []byte(base), 0600))
				require.NoError(t, os.WriteFile(basePath, []byte("overlap_policy: latest\ncatchup_window: 1h\nqueue: global\nmax_active_runs: 2\n"), 0600))
				opts = append(opts, spec.WithBaseConfig(basePath), spec.WithWorkspaceBaseConfigDir(workspaceDir))
			case "embedded":
				// Transported content must take precedence over local base files.
				require.NoError(t, os.WriteFile(basePath, []byte("overlap_policy: invalid\n"), 0600))
				opts = append(opts, spec.WithBaseConfig(basePath), spec.WithBaseConfigContent([]byte(base)))
			}

			for _, tc := range []struct {
				name, authored string
				policy         ir.OverlapPolicy
				window         time.Duration
				skip           bool
				runs           int
				queue          string
			}{
				{name: "Inherit", policy: ir.OverlapPolicyAll, window: 24 * time.Hour, skip: true, runs: 3, queue: "pool"},
				{name: "Override", authored: "overlap_policy: latest\ncatchup_window: 2h\nmax_active_runs: 2\nqueue: child\n", policy: ir.OverlapPolicyLatest, window: 2 * time.Hour, skip: true, runs: 2, queue: "child"},
				{name: "Disable", authored: "overlap_policy: skip\ncatchup_window: \"\"\nskip_if_successful: false\nmax_active_runs: 0\nqueue: \"\"\n", policy: ir.OverlapPolicySkip, runs: 1},
				{name: "EmptyPolicy", authored: "overlap_policy: \"\"\n", policy: ir.OverlapPolicySkip, window: 24 * time.Hour, skip: true, runs: 3, queue: "pool"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					path := createTempYAMLFile(t, "name: inherited\nlabels: [workspace=ops]\n"+tc.authored+"steps:\n  - run: echo tick\n")
					for _, metadata := range []bool{false, true} {
						t.Run(fmt.Sprintf("Metadata=%t", metadata), func(t *testing.T) {
							loadOpts := append([]spec.LoadOption{}, opts...)
							if metadata {
								loadOpts = append(loadOpts, spec.OnlyMetadata(), spec.SkipSchemaValidation())
							}
							dag, err := spec.Load(t.Context(), path, loadOpts...)
							require.NoError(t, err)
							assert.Equal(t, tc.policy, dag.OverlapPolicy)
							assert.Equal(t, tc.window, dag.CatchupWindow)
							assert.Equal(t, tc.skip, dag.SkipIfSuccessful)
							assert.Equal(t, tc.runs, dag.MaxActiveRuns)
							assert.Equal(t, tc.queue, dag.Queue)
							group := tc.queue
							if group == "" {
								group = dag.Name
							}
							assert.Equal(t, group, dag.ProcGroup())
						})
					}
				})
			}
		})
	}
}

// disabled: true disables a DAG, also when it comes from the base config,
// and a DAG file can enable itself again. A later document of the file runs
// only within a run of the first, so it is never disabled by itself.
// Metadata loads, which the scheduler uses, read it too.
func TestDisabled(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, base, authored string
		disabled             bool
	}{
		{name: "Default"},
		{name: "True", authored: "disabled: true\n", disabled: true},
		{name: "False", authored: "disabled: false\n"},
		{name: "Inherit", base: "disabled: true\n", disabled: true},
		{name: "Override", base: "disabled: true\n", authored: "disabled: false\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			basePath := filepath.Join(t.TempDir(), "base.yaml")
			require.NoError(t, os.WriteFile(basePath, []byte(tc.base), 0600))
			path := createTempYAMLFile(t, tc.authored+"steps:\n  - call: child\n---\nname: child\nsteps:\n  - run: echo tick\n")
			for _, metadata := range []bool{false, true} {
				opts := []spec.LoadOption{spec.WithoutEval(), spec.WithBaseConfig(basePath)}
				if metadata {
					opts = append(opts, spec.OnlyMetadata())
				}
				dag, err := spec.Load(t.Context(), path, opts...)
				require.NoError(t, err)
				assert.Equal(t, tc.disabled, dag.Disabled, "metadata=%t", metadata)
				require.Contains(t, dag.LocalDAGs, "child")
				assert.False(t, dag.LocalDAGs["child"].Disabled, "local DAG, metadata=%t", metadata)
			}
		})
	}
}

// A run's DAG reads from the file the run came from, with the base configs,
// whatever name the file gives it. A run of a local DAG reads its own
// document, and a run that records no file reads none.
func TestLoadRunMetadata(t *testing.T) {
	t.Parallel()

	basePath := filepath.Join(t.TempDir(), "base.yaml")
	require.NoError(t, os.WriteFile(basePath, []byte("disabled: true\n"), 0600))
	path := createTempYAMLFile(t, "name: release\nsteps:\n  - run: echo tick\n---\nname: cleanup\nsteps:\n  - run: echo local\n")
	load := func(snapshot *ir.DAG) (*ir.DAG, error) {
		return spec.LoadRunMetadata(t.Context(), snapshot, spec.WithBaseConfig(basePath))
	}

	main, err := load(&ir.DAG{Name: "release", SourceFile: path})
	require.NoError(t, err)
	assert.Equal(t, "release", main.Name)
	assert.True(t, main.Disabled, "the base config applies")

	local, err := load(&ir.DAG{Name: "cleanup", SourceFile: path})
	require.NoError(t, err)
	assert.Equal(t, "cleanup", local.Name)
	assert.False(t, local.Disabled)

	_, err = load(&ir.DAG{Name: "inline"})
	require.ErrorIs(t, err, spec.ErrNameOrPathRequired)
}

func TestSchedulingDefaults(t *testing.T) {
	t.Parallel()
	path := createTempYAMLFile(t, "steps:\n  - run: echo tick\n")
	dag, err := spec.Load(t.Context(), path)
	require.NoError(t, err)
	assert.Equal(t, ir.OverlapPolicySkip, dag.OverlapPolicy)
	assert.Equal(t, 1, dag.MaxActiveRuns)
	assert.Zero(t, dag.CatchupWindow)
	assert.False(t, dag.SkipIfSuccessful)
	assert.Equal(t, dag.Name, dag.ProcGroup())
}

// A run variable in the process belongs to another run, so root env loads as
// if the process did not have it.
func TestLoadRootEnvRunVariables(t *testing.T) {
	t.Setenv("PWD", "/shell-dir")
	for _, tc := range []struct {
		key string
		ref string
	}{
		{"DAG_RUN_WORK_DIR", "${DAG_RUN_WORK_DIR}"},
		{"DAG_RUN_ID", "$DAG_RUN_ID"},
		{"DAG_RUN_LOG_FILE", "log=${DAG_RUN_LOG_FILE}"},
		{"DAGU_OUTPUT_FILE", "${DAGU_OUTPUT_FILE}"},
		{"DAG_WAITING_STEPS", "${DAG_WAITING_STEPS.name}"},
		{"DAG_RUN_STATUS", "${env.DAG_RUN_STATUS}"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, "")
			require.NoError(t, os.Unsetenv(tc.key))
			base := spec.WithBaseConfigContent(fmt.Appendf(nil, "env: {BASE_OUT: %q}\n", tc.ref))
			dagYAML := fmt.Appendf(nil, "env: {OUT: %q, SHELL_DIR: '$PWD'}\nsteps: [{run: echo done}]\n", tc.ref)
			clean, err := spec.LoadYAML(t.Context(), dagYAML, base)
			require.NoError(t, err)
			require.ElementsMatch(t, []string{"OUT=" + tc.ref, "BASE_OUT=" + tc.ref, "SHELL_DIR=/shell-dir"}, clean.Env)

			t.Setenv(tc.key, `{"name":"outer-run"}`)
			inherited, err := spec.LoadYAML(t.Context(), dagYAML, base)
			require.NoError(t, err)
			assert.ElementsMatch(t, clean.Env, inherited.Env)
		})
	}
}

func TestLoadRootEnvAuthoredRunNames(t *testing.T) {
	t.Setenv("DAGU_OUTPUT_FILE", "from-process")
	t.Setenv("DAG_WAITING_STEPS", "from-process")
	t.Setenv("DAG_FAILED_STEPS", "from-process")
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte("DAG_FAILED_STEPS=from-dotenv\n"), 0600))
	path := filepath.Join(dir, "dag.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`dotenv: .env
params: {DAG_WAITING_STEPS: from-param}
env:
  - DAGU_OUTPUT_FILE: from-root-env
  - FROM_ROOT: ${DAGU_OUTPUT_FILE}
  - FROM_PARAM: ${DAG_WAITING_STEPS}
  - FROM_DOTENV: ${DAG_FAILED_STEPS}
steps: [{run: echo done}]
`), 0600))
	dag, err := spec.Load(t.Context(), path, spec.WithoutEval())
	require.NoError(t, err)
	resolved, err := transport.Resolve(t.Context(), dag, nil, transport.Options{})
	require.NoError(t, err)
	child, err := spec.Load(t.Context(), path, spec.WithBuildEnvSnapshot(buildenv.NewSnapshot(resolved.Env, resolved.Complete)))
	require.NoError(t, err)
	assert.Contains(t, child.Env, "FROM_ROOT=from-root-env")
	assert.Contains(t, child.Env, "FROM_PARAM=from-param")
	assert.Contains(t, child.Env, "FROM_DOTENV=from-dotenv")
}

func TestLoadBaseConfig(t *testing.T) {
	t.Parallel()

	t.Run("LoadBaseConfigFile", func(t *testing.T) {
		t.Parallel()

		baseDAG := createTempYAMLFile(t, `env:
  LOG_DIR: "${HOME}/logs"
log_dir: "${LOG_DIR}"
smtp:
  host: "smtp.host"
  port: "25"
error_mail:
  from: "system@mail.com"
  to: "error@mail.com"
  prefix: "[ERROR]"
info_mail:
  from: "system@mail.com"
  to: "info@mail.com"
  prefix: "[INFO]"
mail_on:
  failure: true
`)
		childDAG := createTempYAMLFile(t, `
steps:
  - name: "step1"
    run: echo "step1"
`)

		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)
		require.NotNil(t, dag)

		require.NotNil(t, dag.SMTP)
		assert.Equal(t, "smtp.host", dag.SMTP.Host)
		assert.Equal(t, "25", dag.SMTP.Port)

		require.NotNil(t, dag.ErrorMail)
		assert.Equal(t, "error@mail.com", dag.ErrorMail.To[0])
		assert.Equal(t, "[ERROR]", dag.ErrorMail.Prefix)

		require.NotNil(t, dag.MailOn)
		assert.True(t, dag.MailOn.Failure)
	})
	t.Run("InheritBaseConfig", func(t *testing.T) {
		t.Parallel()

		// Base config with multiple inheritable fields
		baseDAG := createTempYAMLFile(t, `
env:
  BASE_ENV: "base_value"
  OVERWRITE_ENV: "base_overwrite_value"

log_dir: "/base/logs"
log_output: merged
hist_retention_days: 90
max_clean_up_time_sec: 120

llm:
  provider: openai
  model: gpt-4o
  system: "Base system prompt"
`)

		// Child DAG inherits all base config fields
		childDAG := createTempYAMLFile(t, `
env:
  SUB_ENV: "sub_value"
  OVERWRITE_ENV: "sub_overwrite_value"

steps:
  - name: "step1"
    run: echo "step1"
`)
		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)
		require.NotNil(t, dag)

		// Env inheritance: base + child merged, child overrides base
		assert.Contains(t, dag.Env, "BASE_ENV=base_value")
		assert.Contains(t, dag.Env, "SUB_ENV=sub_value")
		assert.Contains(t, dag.Env, "OVERWRITE_ENV=sub_overwrite_value")

		// LogDir inherited from base
		assert.Equal(t, "/base/logs", dag.LogDir)

		// LogOutput inherited from base
		assert.Equal(t, ir.LogOutputMerged, dag.LogOutput)

		// HistRetentionDays inherited from base
		assert.Equal(t, 90, dag.HistRetentionDays)

		// MaxCleanUpTime inherited from base
		assert.Equal(t, 120*time.Second, dag.MaxCleanUpTime)

		// LLM inherited from base
		require.NotNil(t, dag.LLM)
		assert.Equal(t, "openai", dag.LLM.Provider)
		assert.Equal(t, "gpt-4o", dag.LLM.Model)
		assert.Equal(t, "Base system prompt", dag.LLM.System)
	})

	t.Run("HistoryRetentionRunsOverrideBaseDays", func(t *testing.T) {
		t.Parallel()

		baseDAG := createTempYAMLFile(t, `hist_retention_days: 90
`)
		childDAG := createTempYAMLFile(t, `hist_retention_runs: 3
steps:
  - name: "step1"
    run: echo "step1"
`)
		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)

		assert.Equal(t, 0, dag.HistRetentionDays)
		assert.Equal(t, 3, dag.HistRetentionRuns)
	})

	t.Run("HistoryRetentionDaysOverrideBaseRuns", func(t *testing.T) {
		t.Parallel()

		baseDAG := createTempYAMLFile(t, `hist_retention_runs: 5
`)
		childDAG := createTempYAMLFile(t, `hist_retention_days: 7
steps:
  - name: "step1"
    run: echo "step1"
`)
		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)

		assert.Equal(t, 7, dag.HistRetentionDays)
		assert.Equal(t, 0, dag.HistRetentionRuns)
	})

	t.Run("HistoryRetentionDaysZeroOverrideBaseRuns", func(t *testing.T) {
		t.Parallel()

		baseDAG := createTempYAMLFile(t, `hist_retention_runs: 5
`)
		childDAG := createTempYAMLFile(t, `hist_retention_days: 0
steps:
  - name: "step1"
    run: echo "step1"
`)
		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)

		assert.Equal(t, 0, dag.HistRetentionRuns)
	})

	t.Run("WithBaseConfigContent_MergesEnvVars", func(t *testing.T) {
		t.Parallel()

		// Simulate embedded base config content (as used in distributed mode)
		baseContent := []byte(`
env:
  BASE_ENV: "base_value"
  OVERWRITE_ENV: "base_overwrite_value"

log_dir: "/base/logs"
hist_retention_days: 90
`)

		childDAG := createTempYAMLFile(t, `
env:
  SUB_ENV: "sub_value"
  OVERWRITE_ENV: "sub_overwrite_value"

steps:
  - name: "step1"
    run: echo "step1"
`)
		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfigContent(baseContent))
		require.NoError(t, err)
		require.NotNil(t, dag)

		// Env vars from embedded base config should be merged
		assert.Contains(t, dag.Env, "BASE_ENV=base_value")
		assert.Contains(t, dag.Env, "SUB_ENV=sub_value")
		assert.Contains(t, dag.Env, "OVERWRITE_ENV=sub_overwrite_value")

		// The root env span covers the child's own entries, not the base ones.
		span := dag.RootEnvSpan
		assert.ElementsMatch(t, []string{"SUB_ENV=sub_value", "OVERWRITE_ENV=sub_overwrite_value"}, dag.Env[span.Start:span.End])

		// Other fields should be inherited
		assert.Equal(t, "/base/logs", dag.LogDir)
		assert.Equal(t, 90, dag.HistRetentionDays)

		// BaseConfigData should be populated for propagation
		assert.NotEmpty(t, dag.BaseConfigData)
	})

	t.Run("WithBaseConfigContent_MatchesWithBaseConfig", func(t *testing.T) {
		t.Parallel()

		// Both WithBaseConfig (file) and WithBaseConfigContent (bytes) should
		// produce identical DAGs when given the same base config content.
		baseYAML := `
env:
  MY_VAR: "hello"

log_dir: "/shared/logs"
hist_retention_days: 30
`
		baseFile := createTempYAMLFile(t, baseYAML)
		childDAG := createTempYAMLFile(t, `
steps:
  - name: "step1"
    run: echo "${MY_VAR}"
`)

		dagFromFile, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseFile))
		require.NoError(t, err)

		dagFromContent, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfigContent([]byte(baseYAML)))
		require.NoError(t, err)

		// Env, LogDir, HistRetentionDays should match
		assert.Equal(t, dagFromFile.Env, dagFromContent.Env)
		assert.Equal(t, dagFromFile.LogDir, dagFromContent.LogDir)
		assert.Equal(t, dagFromFile.HistRetentionDays, dagFromContent.HistRetentionDays)

		// Both should have BaseConfigData populated
		assert.NotEmpty(t, dagFromFile.BaseConfigData)
		assert.NotEmpty(t, dagFromContent.BaseConfigData)
	})

	t.Run("WithBaseConfigContent_PrecedenceOverFile", func(t *testing.T) {
		t.Parallel()

		// When both WithBaseConfig and WithBaseConfigContent are set,
		// embedded content should take precedence.
		fileBase := createTempYAMLFile(t, `
env:
  SOURCE: "file"
`)
		embeddedContent := []byte(`
env:
  SOURCE: "embedded"
`)

		childDAG := createTempYAMLFile(t, `
steps:
  - name: "step1"
    run: echo "test"
`)
		dag, err := spec.Load(context.Background(), childDAG,
			spec.WithBaseConfig(fileBase),
			spec.WithBaseConfigContent(embeddedContent),
		)
		require.NoError(t, err)
		assert.Contains(t, dag.Env, "SOURCE=embedded")
	})

	t.Run("WithWorkspaceBaseConfigDir_MergesNamedWorkspaceConfig", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		globalBase := filepath.Join(root, "base.yaml")
		require.NoError(t, os.WriteFile(globalBase, []byte(`
env:
  GLOBAL_ONLY: "global"
  SHARED: "global"
log_dir: "/global/logs"
hist_retention_days: 30
`), 0600))

		workspaceConfigDir := filepath.Join(root, "workspaces")
		require.NoError(t, os.MkdirAll(filepath.Join(workspaceConfigDir, "ops"), 0750))
		require.NoError(t, os.WriteFile(filepath.Join(workspaceConfigDir, "ops", "base.yaml"), []byte(`
env:
  WORKSPACE_ONLY: "ops"
  SHARED: "workspace"
log_dir: "/workspace/logs"
max_active_steps: 7
`), 0600))

		childDAG := createTempYAMLFile(t, `
labels:
  - workspace=ops
env:
  DAG_ONLY: "dag"
steps:
  - name: "step1"
    run: echo "step1"
`)

		dag, err := spec.Load(context.Background(), childDAG,
			spec.WithBaseConfig(globalBase),
			spec.WithWorkspaceBaseConfigDir(workspaceConfigDir),
		)
		require.NoError(t, err)

		assert.Contains(t, dag.Env, "GLOBAL_ONLY=global")
		assert.Contains(t, dag.Env, "WORKSPACE_ONLY=ops")
		assert.Contains(t, dag.Env, "DAG_ONLY=dag")
		assert.Contains(t, dag.Env, "SHARED=workspace")
		assert.Equal(t, "/workspace/logs", dag.LogDir)
		assert.Equal(t, 30, dag.HistRetentionDays)
		assert.Equal(t, 7, dag.MaxActiveSteps)
		assert.Contains(t, string(dag.BaseConfigData), "WORKSPACE_ONLY")
	})

	t.Run("WithWorkspaceBaseConfigDir_MergesListSyntaxEnv", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		globalBase := filepath.Join(root, "base.yaml")
		require.NoError(t, os.WriteFile(globalBase, []byte(`
env:
  - GLOBAL_ONLY=global
  - SHARED=global
`), 0600))

		workspaceConfigDir := filepath.Join(root, "workspaces")
		require.NoError(t, os.MkdirAll(filepath.Join(workspaceConfigDir, "ops"), 0750))
		require.NoError(t, os.WriteFile(filepath.Join(workspaceConfigDir, "ops", "base.yaml"), []byte(`
env:
  - WORKSPACE_ONLY=ops
  - SHARED=workspace
`), 0600))

		childDAG := createTempYAMLFile(t, `
labels:
  - workspace=ops
steps:
  - name: "step1"
    run: echo "step1"
`)

		dag, err := spec.Load(context.Background(), childDAG,
			spec.WithBaseConfig(globalBase),
			spec.WithWorkspaceBaseConfigDir(workspaceConfigDir),
		)
		require.NoError(t, err)

		assert.Contains(t, dag.Env, "GLOBAL_ONLY=global")
		assert.Contains(t, dag.Env, "WORKSPACE_ONLY=ops")
		assert.Contains(t, dag.Env, "SHARED=workspace")
	})

	t.Run("WithWorkspaceBaseConfigDir_ReplacesOAuthSMTPAtomically", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		globalBase := filepath.Join(root, "base.yaml")
		require.NoError(t, os.WriteFile(globalBase, []byte(`
smtp:
  username: base@example.com
  oauth:
    provider: microsoft
    tenant_id: tenant
    client_id: client
    client_secret: secret
`), 0600))

		workspaceConfigDir := filepath.Join(root, "workspaces")
		require.NoError(t, os.MkdirAll(filepath.Join(workspaceConfigDir, "ops"), 0750))
		require.NoError(t, os.WriteFile(filepath.Join(workspaceConfigDir, "ops", "base.yaml"), []byte(`
smtp:
  host: smtp.example.com
  port: 587
  username: workspace
  password: password
`), 0600))

		childDAG := createTempYAMLFile(t, `
labels:
  - workspace=ops
steps:
  - name: step1
    run: "true"
`)
		dag, err := spec.Load(context.Background(), childDAG,
			spec.WithBaseConfig(globalBase),
			spec.WithWorkspaceBaseConfigDir(workspaceConfigDir),
		)
		require.NoError(t, err)
		require.NotNil(t, dag.SMTP)
		assert.Nil(t, dag.SMTP.OAuth)
		assert.Equal(t, "smtp.example.com", dag.SMTP.Host)
		assert.Equal(t, "workspace", dag.SMTP.Username)
	})

	// A workspace base's smtp replaces a global smtp that names a
	// connection whole, so its password never sits beside the connection.
	t.Run("WithWorkspaceBaseConfigDir_ReplacesConnectionSMTPAtomically", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		globalBase := filepath.Join(root, "base.yaml")
		require.NoError(t, os.WriteFile(globalBase, []byte(`
smtp:
  host: smtp.global.example.com
  username: base@example.com
  connection: ops-mail
`), 0600))

		workspaceConfigDir := filepath.Join(root, "workspaces")
		require.NoError(t, os.MkdirAll(filepath.Join(workspaceConfigDir, "ops"), 0750))
		require.NoError(t, os.WriteFile(filepath.Join(workspaceConfigDir, "ops", "base.yaml"), []byte(`
smtp:
  host: smtp.example.com
  port: 587
  username: workspace
  password: password
`), 0600))

		childDAG := createTempYAMLFile(t, `
labels:
  - workspace=ops
steps:
  - name: step1
    run: "true"
`)
		dag, err := spec.Load(context.Background(), childDAG,
			spec.WithBaseConfig(globalBase),
			spec.WithWorkspaceBaseConfigDir(workspaceConfigDir),
		)
		require.NoError(t, err)
		assert.Equal(t, &ir.SMTPConfig{Host: "smtp.example.com", Port: "587", Username: "workspace", Password: "password"}, dag.SMTP)
		assert.Empty(t, dag.Connections)
	})

	t.Run("WithWorkspaceBaseConfigDir_IgnoresDefaultWorkspace", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		globalBase := filepath.Join(root, "base.yaml")
		require.NoError(t, os.WriteFile(globalBase, []byte(`
env:
  GLOBAL_ONLY: "global"
log_dir: "/global/logs"
`), 0600))

		workspaceConfigDir := filepath.Join(root, "workspaces")
		require.NoError(t, os.MkdirAll(filepath.Join(workspaceConfigDir, "default"), 0750))
		require.NoError(t, os.WriteFile(filepath.Join(workspaceConfigDir, "default", "base.yaml"), []byte(`
env:
  SHOULD_NOT_APPLY: "default"
log_dir: "/default/logs"
`), 0600))

		childDAG := createTempYAMLFile(t, `
steps:
  - name: "step1"
    run: echo "step1"
`)

		dag, err := spec.Load(context.Background(), childDAG,
			spec.WithBaseConfig(globalBase),
			spec.WithWorkspaceBaseConfigDir(workspaceConfigDir),
		)
		require.NoError(t, err)

		assert.Contains(t, dag.Env, "GLOBAL_ONLY=global")
		assert.NotContains(t, dag.Env, "SHOULD_NOT_APPLY=default")
		assert.Equal(t, "/global/logs", dag.LogDir)
	})

	t.Run("OverrideBaseConfig", func(t *testing.T) {
		t.Parallel()

		// Base config with multiple inheritable fields
		baseDAG := createTempYAMLFile(t, `
env:
  BASE_ENV: "base_value"

log_dir: "/base/logs"
log_output: merged
hist_retention_days: 90
max_clean_up_time_sec: 120

llm:
  provider: openai
  model: gpt-4o
  system: "Base system prompt"
`)

		// Child DAG overrides specific fields
		overrideDAG := createTempYAMLFile(t, `
log_dir: "/override/logs"
log_output: separate
hist_retention_days: 7
max_clean_up_time_sec: 30

llm:
  provider: anthropic
  model: claude-sonnet-4-6
  system: "Override system prompt"

steps:
  - name: "step1"
    run: echo "step1"
`)
		dag, err := spec.Load(context.Background(), overrideDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)
		require.NotNil(t, dag)

		// LogDir overridden
		assert.Equal(t, "/override/logs", dag.LogDir)

		// LogOutput overridden
		assert.Equal(t, ir.LogOutputSeparate, dag.LogOutput)

		// HistRetentionDays overridden
		assert.Equal(t, 7, dag.HistRetentionDays)

		// MaxCleanUpTime overridden
		assert.Equal(t, 30*time.Second, dag.MaxCleanUpTime)

		// LLM overridden
		require.NotNil(t, dag.LLM)
		assert.Equal(t, "anthropic", dag.LLM.Provider)
		assert.Equal(t, "claude-sonnet-4-6", dag.LLM.Model)
		assert.Equal(t, "Override system prompt", dag.LLM.System)

		// Env still inherited from base (since not specified in override DAG)
		assert.Contains(t, dag.Env, "BASE_ENV=base_value")
	})

	t.Run("InheritBaseArtifactsConfig", func(t *testing.T) {
		t.Parallel()

		baseDAG := createTempYAMLFile(t, `
artifacts:
  enabled: true
  dir: "/base/artifacts"
`)

		childDAG := createTempYAMLFile(t, `
steps:
  - name: "step1"
    run: echo "test"
`)

		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)
		require.NotNil(t, dag)
		require.NotNil(t, dag.Artifacts)
		assert.True(t, dag.Artifacts.Enabled)
		assert.Equal(t, "/base/artifacts", dag.Artifacts.Dir)
	})

	t.Run("OverrideBaseArtifactsConfig", func(t *testing.T) {
		t.Parallel()

		baseDAG := createTempYAMLFile(t, `
artifacts:
  enabled: true
  dir: "/base/artifacts"
`)

		childDAG := createTempYAMLFile(t, `
artifacts:
  enabled: true
  dir: "/override/artifacts"
steps:
  - name: "step1"
    run: echo "test"
`)

		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)
		require.NotNil(t, dag)
		require.NotNil(t, dag.Artifacts)
		assert.True(t, dag.Artifacts.Enabled)
		assert.Equal(t, "/override/artifacts", dag.Artifacts.Dir)
	})

	t.Run("InheritBaseWebhookForwardHeaders", func(t *testing.T) {
		t.Parallel()

		baseDAG := createTempYAMLFile(t, `
webhook:
  forward_headers:
    - X-GitHub-Event
    - X-GitHub-Delivery
`)

		childDAG := createTempYAMLFile(t, `
steps:
  - name: "step1"
    run: echo "test"
`)

		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)
		require.NotNil(t, dag)
		require.NotNil(t, dag.Webhook)
		assert.Equal(t, []string{"x-github-event", "x-github-delivery"}, dag.Webhook.ForwardHeaders)
	})

	t.Run("OverrideBaseWebhookForwardHeaders", func(t *testing.T) {
		t.Parallel()

		baseDAG := createTempYAMLFile(t, `
webhook:
  forward_headers:
    - X-GitHub-Event
    - X-GitHub-Delivery
`)

		childDAG := createTempYAMLFile(t, `
webhook:
  forward_headers:
    - Stripe-Idempotency-Key
steps:
  - name: "step1"
    run: echo "test"
`)

		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)
		require.NotNil(t, dag)
		require.NotNil(t, dag.Webhook)
		assert.Equal(t, []string{"stripe-idempotency-key"}, dag.Webhook.ForwardHeaders)
	})

	t.Run("ClearInheritedWebhookForwardHeaders", func(t *testing.T) {
		t.Parallel()

		baseDAG := createTempYAMLFile(t, `
webhook:
  forward_headers:
    - X-GitHub-Event
`)

		childDAG := createTempYAMLFile(t, `
webhook:
  forward_headers: []
steps:
  - name: "step1"
    run: echo "test"
`)

		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)
		require.NotNil(t, dag)
		require.NotNil(t, dag.Webhook)
		assert.Empty(t, dag.Webhook.ForwardHeaders)
	})

	t.Run("EmptyWebhookObjectClearsInheritedWebhookConfig", func(t *testing.T) {
		t.Parallel()

		baseDAG := createTempYAMLFile(t, `
webhook:
  forward_headers:
    - X-GitHub-Event
`)

		childDAG := createTempYAMLFile(t, `
webhook: {}
steps:
  - name: "step1"
    run: echo "test"
`)

		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)
		require.NotNil(t, dag)
		require.NotNil(t, dag.Webhook)
		assert.Empty(t, dag.Webhook.ForwardHeaders)
	})

	t.Run("RejectAuthorizationInWebhookForwardHeaders", func(t *testing.T) {
		t.Parallel()

		dagPath := createTempYAMLFile(t, `
webhook:
  forward_headers:
    - Authorization
steps:
  - name: "step1"
    run: echo "test"
`)

		_, err := spec.Load(context.Background(), dagPath)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "authorization")
	})

	t.Run("InheritBaseWorkingDir", func(t *testing.T) {
		t.Parallel()

		baseDAG := createTempYAMLFile(t, `
working_dir: /shared/workspace
`)

		childDAG := createTempYAMLFile(t, `
steps:
  - name: "step1"
    run: echo "test"
`)

		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)

		// Child should inherit base's working_dir
		expected := "/shared/workspace"
		if runtime.GOOS == "windows" {
			expected = filepath.Join(filepath.Dir(baseDAG), filepath.FromSlash("/shared/workspace"))
		}
		assert.Equal(t, expected, dag.WorkingDir)
	})

	t.Run("OverrideBaseWorkingDir", func(t *testing.T) {
		t.Parallel()

		baseDAG := createTempYAMLFile(t, `
working_dir: /shared/workspace
`)

		childDAG := createTempYAMLFile(t, `
working_dir: /my/custom/dir
steps:
  - name: "step1"
    run: echo "test"
`)

		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)

		// Child's explicit working_dir should override base
		expected := "/my/custom/dir"
		if runtime.GOOS == "windows" {
			expected = filepath.Join(filepath.Dir(childDAG), filepath.FromSlash("/my/custom/dir"))
		}
		assert.Equal(t, expected, dag.WorkingDir)
	})
}

func TestWorkingDirExplicit(t *testing.T) {
	t.Parallel()

	t.Run("ExplicitlySet", func(t *testing.T) {
		t.Parallel()

		dagFile := createTempYAMLFile(t, `
working_dir: /custom
steps:
  - name: a
    run: echo hi
`)
		dag, err := spec.Load(context.Background(), dagFile)
		require.NoError(t, err)
		assert.True(t, dag.WorkingDirExplicit)
	})

	t.Run("DefaultedToFileDir", func(t *testing.T) {
		t.Parallel()

		dagFile := createTempYAMLFile(t, `steps:
  - name: a
    run: echo hi
`)
		dag, err := spec.Load(context.Background(), dagFile)
		require.NoError(t, err)
		assert.False(t, dag.WorkingDirExplicit)
	})

	t.Run("FromBaseConfig", func(t *testing.T) {
		t.Parallel()

		baseDAG := createTempYAMLFile(t, `working_dir: /shared/workspace`)
		childDAG := createTempYAMLFile(t, `steps:
  - name: a
    run: echo hi
`)
		dag, err := spec.Load(context.Background(), childDAG, spec.WithBaseConfig(baseDAG))
		require.NoError(t, err)
		assert.True(t, dag.WorkingDirExplicit)
	})

	t.Run("FromDefaultWorkingDir", func(t *testing.T) {
		t.Parallel()

		dagFile := createTempYAMLFile(t, `steps:
  - name: a
    run: echo hi
`)
		dag, err := spec.Load(context.Background(), dagFile, spec.WithDefaultWorkingDir("/default"))
		require.NoError(t, err)
		assert.True(t, dag.WorkingDirExplicit)
	})
}

func TestLoadYAML(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		input       string
		wantErr     bool
		wantName    string
		wantCommand string
	}{
		{
			name: "ValidYAMLData",
			input: `steps:
  - name: "1"
    run: "true"
`,
			wantName:    "1",
			wantCommand: "true",
		},
		{
			// Notepad and PowerShell 5 start a UTF-8 file with a byte order mark.
			name:        "ByteOrderMark",
			input:       "\ufeffsteps:\n  - name: \"1\"\n    run: \"true\"\n",
			wantName:    "1",
			wantCommand: "true",
		},
		{
			name:    "InvalidYAMLData",
			input:   "invalid",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ret, err := spec.LoadYAML(context.Background(), []byte(tt.input))
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Len(t, ret.Steps, 1)
			assert.Equal(t, tt.wantName, ret.Steps[0].Name)
			require.Len(t, ret.Steps[0].Commands, 1)
			assert.Equal(t, tt.wantCommand, ret.Steps[0].Commands[0].Command)
			assert.Empty(t, ret.SourceFile)
		})
	}
}

// A DAG file and its base config written by a Windows editor start with a
// byte order mark, which must not become part of their first key.
func TestLoadFilesWithByteOrderMark(t *testing.T) {
	t.Parallel()

	const bom = "\ufeff"
	base := createTempYAMLFile(t, bom+"env:\n  - FROM_BASE: base\n")
	dagFile := createTempYAMLFile(t, bom+"steps:\n  - name: a\n    run: echo hi\n---\nname: child\nsteps:\n  - name: b\n    run: echo child\n")

	dag, err := spec.Load(context.Background(), dagFile, spec.WithBaseConfig(base))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)
	assert.Equal(t, "a", dag.Steps[0].Name)
	assert.Contains(t, dag.Env, "FROM_BASE=base")
}

func TestLoadPreservesSourceFileForFileBasedDAG(t *testing.T) {
	t.Parallel()

	dagFile := createTempYAMLFile(t, `steps:
  - name: a
    run: echo hi
`)

	dag, err := spec.Load(context.Background(), dagFile)
	require.NoError(t, err)
	assert.Equal(t, dagFile, dag.Location)
	assert.Equal(t, dagFile, dag.SourceFile)
}

func TestLoadYAMLAtPreservesAuthoredFileSemantics(t *testing.T) {
	t.Parallel()

	sourcePath := filepath.Join(t.TempDir(), "authored.yaml")
	source := []byte(`steps:
  - name: a
    run: echo hi
`)

	dag, err := spec.LoadYAMLAt(context.Background(), source, sourcePath)
	require.NoError(t, err)
	assert.Equal(t, "authored", dag.Name)
	assert.Equal(t, sourcePath, dag.Location)
	assert.Equal(t, sourcePath, dag.SourceFile)
	assert.Equal(t, filepath.Dir(sourcePath), dag.WorkingDir)
	assert.Equal(t, source, dag.YamlData)
}

func TestLoadYAMLWithOpts_MarksConfiguredWorkingDirExplicit(t *testing.T) {
	t.Parallel()

	t.Run("FromYAML", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		dag, err := spec.LoadYAML(context.Background(), fmt.Appendf(nil, `
working_dir: %q
steps:
  - name: step1
    run: echo hello
`, workDir))
		require.NoError(t, err)
		assert.Equal(t, workDir, dag.WorkingDir)
		assert.True(t, dag.WorkingDirExplicit)
	})

	t.Run("FromBaseConfigContent", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		dag, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - name: step1
    run: echo hello
`), spec.WithBaseConfigContent(fmt.Appendf(nil, "working_dir: %q", workDir)))
		require.NoError(t, err)
		assert.Equal(t, workDir, dag.WorkingDir)
		assert.True(t, dag.WorkingDirExplicit)
	})

	t.Run("FromDefaultWorkingDir", func(t *testing.T) {
		t.Parallel()

		workDir := t.TempDir()
		dag, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - name: step1
    run: echo hello
`), spec.WithDefaultWorkingDir(workDir))
		require.NoError(t, err)
		assert.Equal(t, workDir, dag.WorkingDir)
		assert.True(t, dag.WorkingDirExplicit)
	})
}

func TestLoadYAMLWithOpts_PreservesLegacyContract(t *testing.T) {
	t.Parallel()

	t.Run("DoesNotInitializeDefaults", func(t *testing.T) {
		t.Parallel()

		dag, err := spec.LoadYAML(context.Background(), []byte(`
name: test-dag
steps:
  - name: step1
    run: echo hello
`))
		require.NoError(t, err)
		assert.Equal(t, ir.LogOutputMode(""), dag.LogOutput)
	})

	t.Run("DoesNotSynthesizeWorkingDirWithoutContext", func(t *testing.T) {
		t.Parallel()

		dag, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - name: step1
    run: echo hello
`))
		require.NoError(t, err)
		assert.Empty(t, dag.WorkingDir)
		assert.False(t, dag.WorkingDirExplicit)
	})

	t.Run("WithoutBaseConfigDefaultsTypeToGraph", func(t *testing.T) {
		t.Parallel()

		dag, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - name: step1
    run: echo one
  - name: step2
    run: echo two
`))
		require.NoError(t, err)
		assert.Equal(t, ir.TypeGraph, dag.Type)
		require.Len(t, dag.Steps, 2)
		assert.Empty(t, dag.Steps[1].Depends)
	})
}

func TestLoad_TypeInheritanceFromBaseConfig(t *testing.T) {
	t.Parallel()

	t.Run("InheritsGraphTypeWhenChildOmitsType", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, "type: graph\n")
		child := createTempYAMLFile(t, `
steps:
  - name: first
    run: echo first
  - name: second
    run: echo second
`)

		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		assert.Equal(t, ir.TypeGraph, dag.Type)
		require.Len(t, dag.Steps, 2)
		assert.Empty(t, dag.Steps[1].Depends)
	})

	t.Run("ExplicitChildTypeOverridesBaseType", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, "type: graph\n")
		child := createTempYAMLFile(t, `
type: chain
steps:
  - name: first
    run: echo first
  - name: second
    run: echo second
`)

		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		assert.Equal(t, ir.TypeChain, dag.Type)
		require.Len(t, dag.Steps, 2)
		assert.Equal(t, []string{"first"}, dag.Steps[1].Depends)
	})

	t.Run("InheritsChainTypeBeforeBuildToInjectDependencies", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, "type: chain\n")
		child := createTempYAMLFile(t, `
steps:
  - name: first
    run: echo first
  - name: second
    run: echo second
`)

		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		assert.Equal(t, ir.TypeChain, dag.Type)
		require.Len(t, dag.Steps, 2)
		assert.Equal(t, []string{"first"}, dag.Steps[1].Depends)
	})
}

// A DAG that chooses no shell takes the shell of the base config, not the
// default shell of the host. A DAG that chooses a shell does not get the
// arguments that the base config gives its own.
func TestBaseConfigShell(t *testing.T) {
	const hostShell = "/usr/local/bin/zsh"
	t.Setenv("DAGU_DEFAULT_SHELL", hostShell)

	for _, tc := range []struct {
		name, base, dag string
		noHostShell     bool
		shell           string
		args            []string
		defaulted       bool
	}{
		{name: "Inherited", base: "shell: bash", shell: "bash"},
		{name: "InheritedWithArgs", base: "shell: bash -eo pipefail", shell: "bash", args: []string{"-eo", "pipefail"}},
		{name: "InheritedArray", base: "shell: [bash, -e]", shell: "bash", args: []string{"-e"}},
		{name: "InheritedWithShellArgs", base: "shell: bash\nshell_args: [-e]", shell: "bash", args: []string{"-e"}},
		{name: "OwnArgsExtendInheritedShell", base: "shell: bash -e", dag: "shell_args: [-x]", shell: "bash", args: []string{"-e", "-x"}},
		{name: "OwnShell", base: "shell: bash -eo pipefail", dag: "shell: sh", shell: "sh"},
		{name: "OwnShellWithArgs", base: "shell: bash -eo pipefail", dag: "shell: sh -u", shell: "sh", args: []string{"-u"}},
		{name: "OwnShellEmpty", base: "shell: bash -e", dag: `shell: ""`, shell: hostShell, defaulted: true},
		// The default shell of a host without one is none, so the DAG has no
		// shell rather than the one of the base config.
		{name: "OwnShellEmptyWithoutHostShell", base: "shell: bash -e", dag: `shell: ""`, noHostShell: true, defaulted: true},
		{name: "BaseHasOnlyArgs", base: "shell_args: [-e]", shell: hostShell, args: []string{"-e"}, defaulted: true},
		{name: "OwnShellAndBaseHasOnlyArgs", base: "shell_args: [-e]", dag: "shell: bash", shell: "bash", args: []string{"-e"}},
		{name: "NoShell", base: "env: [{A: b}]", shell: hostShell, defaulted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.noHostShell {
				t.Setenv("DAGU_DEFAULT_SHELL", "")
				t.Setenv("SHELL", "")
				t.Setenv("PATH", t.TempDir())
			}
			dag, err := spec.LoadYAML(t.Context(), []byte(tc.dag+"\nsteps:\n  - run: echo ok\n"),
				spec.WithBaseConfigContent([]byte(tc.base+"\n")))
			require.NoError(t, err)
			assert.Equal(t, tc.shell, dag.Shell)
			if tc.args == nil {
				assert.Empty(t, dag.ShellArgs)
			} else {
				assert.Equal(t, tc.args, dag.ShellArgs)
			}
			assert.Equal(t, tc.defaulted, dag.ShellDefaulted)
		})
	}
}

func TestLoadYAMLWithNameOption(t *testing.T) {
	t.Parallel()
	const testDAG = `
steps:
  - name: "1"
    run: "true"
`

	ret, err := spec.LoadYAML(context.Background(), []byte(testDAG), spec.WithName("testDAG"))
	require.NoError(t, err)
	require.Equal(t, "testDAG", ret.Name)

	step := ret.Steps[0]
	require.Equal(t, "1", step.Name)
	require.Len(t, step.Commands, 1)
	require.Equal(t, "true", step.Commands[0].Command)
}

func TestLoadYAMLWithOpts_PreservesLocalDAGsFromMultiDocumentYAML(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - name: call-child
    action: dag.run
    with:
      dag: child-task

---
name: child-task
steps:
  - name: work
    run: echo "child"
`), spec.WithName("parent-task"))
	require.NoError(t, err)

	require.NotNil(t, dag.LocalDAGs)
	require.Len(t, dag.LocalDAGs, 1)
	assert.Equal(t, "parent-task", dag.Name)

	childDAG, ok := dag.LocalDAGs["child-task"]
	require.True(t, ok)
	assert.Equal(t, "child-task", childDAG.Name)
	require.Len(t, childDAG.Steps, 1)
	assert.Equal(t, "work", childDAG.Steps[0].Name)
	assert.Equal(t, ir.TypeGraph, childDAG.Type)
}

func TestLoadYAMLBuildLocalDAGUsesParentWorkingDirAsStableBase(t *testing.T) {
	t.Parallel()

	parentWorkingDir := t.TempDir()
	dag, err := spec.LoadYAML(context.Background(), fmt.Appendf(nil, `
type: build
working_dir: %q
steps:
  - name: call-child
    action: dag.run
    with:
      dag: child-task

---
name: child-task
type: build
steps:
  - id: build
    run: echo build
    inputs:
      - name: source
        path: source.txt
    outputs:
      - name: artifact
        path: artifact.txt
`, parentWorkingDir), spec.WithName("parent-task"), spec.WithoutEval())
	require.NoError(t, err)
	childDAG, ok := dag.LocalDAGs["child-task"]
	require.True(t, ok)
	assert.Equal(t, parentWorkingDir, childDAG.WorkingDir)
	assert.False(t, childDAG.WorkingDirExplicit)
}

func TestLoad_MultiDocumentFilePreservesDocumentProvenance(t *testing.T) {
	t.Parallel()

	dagFile := createTempYAMLFile(t, `
steps:
  - name: call-child
    action: dag.run
    with:
      dag: child-task

---
name: child-task
steps:
  - name: work
    run: echo "child"
`)

	dag, err := spec.Load(context.Background(), dagFile)
	require.NoError(t, err)
	require.NotNil(t, dag.LocalDAGs)

	childDAG, ok := dag.LocalDAGs["child-task"]
	require.True(t, ok)

	assert.Equal(t, dagFile, dag.Location)
	assert.Equal(t, dagFile, dag.SourceFile)
	assert.Contains(t, string(dag.YamlData), "action: dag.run")
	assert.Contains(t, string(dag.YamlData), "name: child-task")

	assert.Equal(t, dagFile, childDAG.Location)
	assert.Equal(t, dagFile, childDAG.SourceFile)
	assert.Contains(t, string(childDAG.YamlData), "name: child-task")
	assert.NotContains(t, string(childDAG.YamlData), "action: dag.run")
}

func TestLoad_MultiDocumentFileWithLeadingSeparatorPreservesMainDocumentProvenance(t *testing.T) {
	t.Parallel()

	dagFile := createTempYAMLFile(t, `---
steps:
  - name: call-child
    action: dag.run
    with:
      dag: child-task

---
name: child-task
steps:
  - name: work
    run: echo "child"
`)

	dag, err := spec.Load(context.Background(), dagFile)
	require.NoError(t, err)
	require.NotNil(t, dag.LocalDAGs)

	childDAG, ok := dag.LocalDAGs["child-task"]
	require.True(t, ok)

	assert.Equal(t, dagFile, dag.Location)
	assert.Equal(t, dagFile, dag.SourceFile)
	assert.Contains(t, string(dag.YamlData), "action: dag.run")
	assert.Contains(t, string(dag.YamlData), "name: child-task")

	assert.Equal(t, dagFile, childDAG.Location)
	assert.Equal(t, dagFile, childDAG.SourceFile)
	assert.Contains(t, string(childDAG.YamlData), "name: child-task")
	assert.NotContains(t, string(childDAG.YamlData), "action: dag.run")
}

func TestLoad_MultiDocumentFilePropagatesWorkspaceBaseConfig(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	globalBase := filepath.Join(root, "base.yaml")
	require.NoError(t, os.WriteFile(globalBase, []byte(`
env:
  GLOBAL_ONLY: "global"
  SHARED: "global"
`), 0600))

	workspaceConfigDir := workspace.BaseConfigDir(root)
	require.NoError(t, os.MkdirAll(filepath.Join(workspaceConfigDir, "ops"), 0750))
	require.NoError(t, os.WriteFile(workspace.BaseConfigPath(root, "ops"), []byte(`
env:
  WORKSPACE_ONLY: "ops"
  SHARED: "workspace"
`), 0600))

	dagFile := filepath.Join(root, "parent.yaml")
	require.NoError(t, os.WriteFile(dagFile, []byte(`
labels:
  - workspace=ops
steps:
  - name: call-child
    action: dag.run
    with:
      dag: child-task

---
name: child-task
steps:
  - name: work
    run: echo "child"
`), 0600))

	for _, metadata := range []bool{false, true} {
		t.Run(fmt.Sprintf("Metadata=%t", metadata), func(t *testing.T) {
			loadMode := spec.WithoutEval()
			if metadata {
				loadMode = spec.OnlyMetadata()
			}
			dag, err := spec.Load(context.Background(), dagFile,
				spec.WithBaseConfig(globalBase),
				spec.WithWorkspaceBaseConfigDir(workspaceConfigDir),
				loadMode,
			)
			require.NoError(t, err)

			childDAG, ok := dag.LocalDAGs["child-task"]
			require.True(t, ok)

			assert.Contains(t, dag.Env, "WORKSPACE_ONLY=ops")
			assert.Contains(t, dag.Env, "SHARED=workspace")
			assert.Contains(t, childDAG.Env, "GLOBAL_ONLY=global")
			assert.Contains(t, childDAG.Env, "WORKSPACE_ONLY=ops")
			assert.Contains(t, childDAG.Env, "SHARED=workspace")
			assert.Contains(t, string(childDAG.BaseConfigData), "WORKSPACE_ONLY")
			require.NotNil(t, childDAG.BaseConfigWorkspace)
			assert.Equal(t, "ops", *childDAG.BaseConfigWorkspace)
		})
	}
}

func TestLoadYAMLWithOpts_TypeInheritanceInMultiDocumentYAML(t *testing.T) {
	t.Parallel()

	t.Run("InheritsBaseTypeForParentAndSubDAGWhenOmitted", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, "type: graph\n")
		dag, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - name: call-child
    action: dag.run
    with:
      dag: child-task
  - name: after-child
    run: echo parent

---
name: child-task
steps:
  - name: work
    run: echo child
  - name: finish
    run: echo done
`), spec.WithName("parent-task"), spec.WithBaseConfig(base))
		require.NoError(t, err)

		assert.Equal(t, ir.TypeGraph, dag.Type)
		require.Len(t, dag.Steps, 2)
		assert.Empty(t, dag.Steps[1].Depends)

		childDAG, ok := dag.LocalDAGs["child-task"]
		require.True(t, ok)
		assert.Equal(t, ir.TypeGraph, childDAG.Type)
		require.Len(t, childDAG.Steps, 2)
		assert.Empty(t, childDAG.Steps[1].Depends)
	})

	t.Run("ExplicitSubDAGTypeOverridesInheritedBaseType", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, "type: graph\n")
		dag, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - name: call-child
    action: dag.run
    with:
      dag: child-task

---
name: child-task
type: chain
steps:
  - name: work
    run: echo child
  - name: finish
    run: echo done
`), spec.WithName("parent-task"), spec.WithBaseConfig(base))
		require.NoError(t, err)

		assert.Equal(t, ir.TypeGraph, dag.Type)

		childDAG, ok := dag.LocalDAGs["child-task"]
		require.True(t, ok)
		assert.Equal(t, ir.TypeChain, childDAG.Type)
		require.Len(t, childDAG.Steps, 2)
		assert.Equal(t, []string{"work"}, childDAG.Steps[1].Depends)
	})
}

// createTempYAMLFile creates a temporary YAML file with the given content
func createTempYAMLFile(t *testing.T, content string) string {
	t.Helper()
	tmpFile, err := os.CreateTemp("", "*.yaml")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.Remove(tmpFile.Name()) })

	_, err = tmpFile.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, tmpFile.Close())

	return tmpFile.Name()
}

func TestMultiDAGFile(t *testing.T) {
	t.Parallel()

	t.Run("LoadMultipleDAGs", func(t *testing.T) {
		t.Parallel()

		// Create a temporary multi-DAG YAML file
		multiDAGContent := `steps:
  - name: process
    action: dag.run
    with:
      dag: transform-data
  - name: archive
    action: dag.run
    with:
      dag: archive-results

---
name: transform-data
steps:
  - name: transform
    run: transform.py

---
name: archive-results
steps:
  - name: archive
    run: archive.sh
`
		// Create temporary file
		tmpFile := createTempYAMLFile(t, multiDAGContent)

		// Load the multi-DAG file
		dag, err := spec.Load(context.Background(), tmpFile)
		require.NoError(t, err)

		// Verify main DAG
		assert.Len(t, dag.Steps, 2)
		assert.Equal(t, "process", dag.Steps[0].Name)
		assert.Equal(t, "transform-data", dag.Steps[0].SubDAG.Name)
		assert.Equal(t, "archive", dag.Steps[1].Name)
		assert.Equal(t, "archive-results", dag.Steps[1].SubDAG.Name)

		// Verify sub DAGs
		require.NotNil(t, dag.LocalDAGs)
		assert.Len(t, dag.LocalDAGs, 2)

		// Check transform-data sub DAG
		_, exists := dag.LocalDAGs["transform-data"]
		require.True(t, exists)
		transformDAG := dag.LocalDAGs["transform-data"]
		assert.Equal(t, "transform-data", transformDAG.Name)
		assert.Len(t, transformDAG.Steps, 1)
		assert.Equal(t, "transform", transformDAG.Steps[0].Name)
		require.Len(t, transformDAG.Steps[0].Commands, 1)
		assert.Equal(t, "transform.py", transformDAG.Steps[0].Commands[0].Command)

		// Check archive-results sub DAG
		_, exists = dag.LocalDAGs["archive-results"]
		require.True(t, exists)
		archiveDAG := dag.LocalDAGs["archive-results"]
		assert.Equal(t, "archive-results", archiveDAG.Name)
		assert.Len(t, archiveDAG.Steps, 1)
		assert.Equal(t, "archive", archiveDAG.Steps[0].Name)
		require.Len(t, archiveDAG.Steps[0].Commands, 1)
		assert.Equal(t, "archive.sh", archiveDAG.Steps[0].Commands[0].Command)
	})

	t.Run("WithNamePreservesSubDAGNames", func(t *testing.T) {
		t.Parallel()

		// Multi-document YAML with parent + inline sub-DAG
		multiDAGContent := `steps:
  - name: call-child
    action: dag.run
    with:
      dag: child-task

---
name: child-task
steps:
  - name: do-work
    run: echo "child executed"
`
		tmpFile := createTempYAMLFile(t, multiDAGContent)

		// Load with WithName — simulates what the worker does when
		// receiving a task from the coordinator
		dag, err := spec.Load(context.Background(), tmpFile,
			spec.WithName("custom-parent-name"))
		require.NoError(t, err)

		// Main DAG should use the overridden name
		assert.Equal(t, "custom-parent-name", dag.Name)

		// Sub-DAG must keep its own name, not the overridden name
		require.NotNil(t, dag.LocalDAGs)
		assert.Len(t, dag.LocalDAGs, 1)

		_, wrongKey := dag.LocalDAGs["custom-parent-name"]
		assert.False(t, wrongKey, "sub-DAG should NOT be stored under the parent's overridden name")

		childDAG, exists := dag.LocalDAGs["child-task"]
		require.True(t, exists, "sub-DAG should be stored under its own name 'child-task'")
		assert.Equal(t, "child-task", childDAG.Name)
	})

	t.Run("MultiDAGWithBaseConfig", func(t *testing.T) {
		t.Parallel()

		// Create base config
		baseConfig := `env:
  - ENV: production
  - API_KEY: secret123
log_dir: /base/logs
smtp:
  host: smtp.example.com
  port: "587"
`
		baseFile := createTempYAMLFile(t, baseConfig)

		// Create multi-DAG file
		multiDAGContent := `env:
  - APP: myapp
steps:
  - name: process
    run: echo "main"

---
name: sub-dag
env:
  - SERVICE: worker
steps:
  - name: work
    run: echo "child"
`
		tmpFile := createTempYAMLFile(t, multiDAGContent)

		// Load with base config
		dag, err := spec.Load(context.Background(), tmpFile,
			spec.WithBaseConfig(baseFile))
		require.NoError(t, err)

		// Verify main DAG inherits base config
		assert.Equal(t, "/base/logs", dag.LogDir)
		assert.NotNil(t, dag.SMTP)
		assert.Equal(t, "smtp.example.com", dag.SMTP.Host)

		// Verify main DAG has merged env vars
		assert.Contains(t, dag.Env, "ENV=production")
		assert.Contains(t, dag.Env, "API_KEY=secret123")
		assert.Contains(t, dag.Env, "APP=myapp")

		// Verify sub DAG also inherits base config
		subDAG := dag.LocalDAGs["sub-dag"]
		require.NotNil(t, subDAG)
		assert.Equal(t, "/base/logs", subDAG.LogDir)
		assert.NotNil(t, subDAG.SMTP)
		assert.Equal(t, "smtp.example.com", subDAG.SMTP.Host)

		// Verify sub DAG has merged env vars
		assert.Contains(t, subDAG.Env, "ENV=production")
		assert.Contains(t, subDAG.Env, "API_KEY=secret123")
		assert.Contains(t, subDAG.Env, "SERVICE=worker")
	})

	t.Run("SingleDAGFileCompatibility", func(t *testing.T) {
		t.Parallel()

		// Single DAG file (no document separator)
		singleDAGContent := `steps:
  - name: step1
    run: echo "hello"
`
		tmpFile := createTempYAMLFile(t, singleDAGContent)

		// Load single DAG file
		dag, err := spec.Load(context.Background(), tmpFile)
		require.NoError(t, err)

		// Verify it loads correctly without sub DAGs
		assert.Len(t, dag.Steps, 1)
		assert.Nil(t, dag.LocalDAGs) // No sub DAGs for single DAG file
	})

	// MultiDAG error cases
	multiDAGErrorTests := []struct {
		name        string
		content     string
		errContains string
	}{
		{
			name: "DuplicateSubDAGNames",
			content: `steps:
  - name: step1
    run: echo "main"

---
name: duplicate-name
steps:
  - name: step1
    run: echo "first"

---
name: duplicate-name
steps:
  - name: step1
    run: echo "second"
`,
			errContains: "duplicate DAG name",
		},
		{
			name: "DuplicateMainAndSubDAGNames",
			content: `name: duplicate-name
steps:
  - name: step1
    run: echo "main"

---
name: duplicate-name
steps:
  - name: step1
    run: echo "child"
`,
			errContains: "duplicate DAG name",
		},
		{
			name: "SubDAGWithoutName",
			content: `steps:
  - name: step1
    run: echo "main"

---
steps:
  - name: step1
    run: echo "unnamed"
`,
			errContains: "must have a name",
		},
	}

	for _, tt := range multiDAGErrorTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tmpFile := createTempYAMLFile(t, tt.content)
			_, err := spec.Load(context.Background(), tmpFile)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.errContains)
		})
	}

	// Empty documents (bare `---` separators) and comment-only documents are
	// skipped; every real document in the stream must still be loaded.
	emptyDocTests := []struct {
		name      string
		content   string
		wantLocal string
	}{
		{
			name: "EmptyDocumentBetweenDAGs",
			content: `steps:
  - name: step1
    run: echo "main"

---

---
name: child
steps:
  - name: step1
    run: echo "child"
`,
			wantLocal: "child",
		},
		{
			name: "CommentOnlyDocumentBetweenDAGs",
			content: `steps:
  - name: step1
    run: echo "main"

---
# this document only contains a comment
---
name: child
steps:
  - name: step1
    run: echo "child"
`,
			wantLocal: "child",
		},
		{
			name: "LeadingEmptyDocuments",
			content: `---
---
steps:
  - name: step1
    run: echo "main"
`,
		},
		{
			name: "TrailingEmptyDocuments",
			content: `steps:
  - name: step1
    run: echo "main"
---
name: child
steps:
  - name: step1
    run: echo "child"
---
---
`,
			wantLocal: "child",
		},
	}

	for _, tt := range emptyDocTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tmpFile := createTempYAMLFile(t, tt.content)
			dag, err := spec.Load(context.Background(), tmpFile)
			require.NoError(t, err)
			assert.Len(t, dag.Steps, 1)
			if tt.wantLocal == "" {
				assert.Empty(t, dag.LocalDAGs)
				return
			}
			local, ok := dag.LocalDAGs[tt.wantLocal]
			require.True(t, ok, "document after an empty document must be loaded")
			assert.Equal(t, tt.wantLocal, local.Name)
		})
	}

	// A stream without a single real document is an error.
	emptyStreamTests := []struct {
		name    string
		content string
	}{
		{name: "EmptyFile", content: ``},
		{name: "OnlySeparator", content: "---\n"},
		{name: "OnlySeparators", content: "---\n---\n"},
		{name: "OnlyComment", content: "# just a comment\n"},
		{name: "OnlySeparatorAndComment", content: "---\n# just a comment\n"},
	}

	for _, tt := range emptyStreamTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tmpFile := createTempYAMLFile(t, tt.content)
			_, err := spec.Load(context.Background(), tmpFile)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "no DAGs found")
		})
	}

	t.Run("ComplexMultiDAGWithParameters", func(t *testing.T) {
		t.Parallel()

		// Complex multi-DAG with parameters
		// Using type: graph for sub-DAG that needs explicit dependencies
		multiDAGContent := `params:
  - ENVIRONMENT: dev
schedule: "0 2 * * *"
steps:
  - name: extract
    action: dag.run
    with:
      dag: extract-module
      params: "SOURCE=customers TABLE=users"
  - name: transform
    action: dag.run
    with:
      dag: transform-module

---
name: extract-module
type: graph
params:
  - SOURCE: default_source
  - TABLE: default_table
steps:
  - name: validate
    run: test -f data/${SOURCE}/${TABLE}
  - name: extract
    run: extract.py --source=${SOURCE} --table=${TABLE}
    depends: validate

---
name: transform-module
steps:
  - name: transform
    run: transform.py
`
		tmpFile := createTempYAMLFile(t, multiDAGContent)

		dag, err := spec.Load(context.Background(), tmpFile)
		require.NoError(t, err)

		// Verify main DAG
		assert.Len(t, dag.Schedule, 1)
		assert.Equal(t, "0 2 * * *", dag.Schedule[0].Expression)
		assert.Contains(t, dag.Params, "ENVIRONMENT=dev")

		// Verify sub DAG references and parameters
		assert.Equal(t, "extract-module", dag.Steps[0].SubDAG.Name)
		assert.Equal(t, `SOURCE="customers" TABLE="users"`, dag.Steps[0].SubDAG.Params)
		assert.Equal(t, "transform-module", dag.Steps[1].SubDAG.Name)

		// Verify extract-module sub DAG
		extractDAG := dag.LocalDAGs["extract-module"]
		require.NotNil(t, extractDAG)
		assert.Contains(t, extractDAG.Params, "SOURCE=default_source")
		assert.Contains(t, extractDAG.Params, "TABLE=default_table")
		assert.Len(t, extractDAG.Steps, 2)

		// Verify dependencies in sub DAG
		assert.Contains(t, extractDAG.Steps[1].Depends, "validate")
	})

	t.Run("WorkerSelector", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `description: Test DAG with worker selector
worker_selector:
  gpu: "true"
  memory: "64G"
steps:
  - name: gpu-task
    run: echo "Running on GPU worker"
`)
		dag, err := spec.Load(context.Background(), testDAG)
		require.NoError(t, err)

		// Verify DAG loaded successfully
		assert.Equal(t, "Test DAG with worker selector", dag.Description)
		assert.Len(t, dag.Steps, 1)

		// Verify the step with GPU selector
		assert.NotNil(t, dag.WorkerSelector)
		assert.Equal(t, "true", dag.WorkerSelector["gpu"])
		assert.Equal(t, "64G", dag.WorkerSelector["memory"])
	})
}

func TestWithDefaultWorkingDir(t *testing.T) {
	t.Parallel()

	t.Run("DefaultUsedWhenNoFileContext", func(t *testing.T) {
		t.Parallel()

		// Create a temporary directory to use as default working dir
		tmpDir := t.TempDir()

		// Load from YAML data (no file context) with WithDefaultWorkingDir option
		dag, err := spec.LoadYAML(context.Background(), []byte(`steps:
  - name: test
    run: echo hello
`), spec.WithDefaultWorkingDir(tmpDir))
		require.NoError(t, err)

		// The WorkingDir should be set to the provided default value
		assert.Equal(t, tmpDir, dag.WorkingDir)
	})

	t.Run("DefaultTakesPrecedenceOverFileContext", func(t *testing.T) {
		t.Parallel()

		// Create a temporary directory for default
		defaultDir := t.TempDir()

		// Create a DAG file without explicit working_dir
		testDAG := createTempYAMLFile(t, `steps:
  - name: test
    run: echo hello
`)
		fileDir := filepath.Dir(testDAG)

		// First, verify that without the option, file's directory is used
		dagWithoutOption, err := spec.Load(context.Background(), testDAG)
		require.NoError(t, err)
		assert.Equal(t, fileDir, dagWithoutOption.WorkingDir, "Without option, should use file's directory")

		// Now load with WithDefaultWorkingDir option
		// The default should take precedence over the file's directory
		dag, err := spec.Load(context.Background(), testDAG, spec.WithDefaultWorkingDir(defaultDir))
		require.NoError(t, err)

		// The WorkingDir should be the default, not the DAG file's directory
		assert.Equal(t, defaultDir, dag.WorkingDir)
		assert.NotEqual(t, fileDir, dag.WorkingDir, "Default should take precedence over file's directory")
	})

	t.Run("ExplicitWorkingDirTakesPrecedence", func(t *testing.T) {
		t.Parallel()

		// Create temporary directories
		explicitDir := t.TempDir()
		defaultDir := t.TempDir()

		// Create a DAG file with explicit working_dir
		testDAG := createTempYAMLFile(t, `working_dir: `+explicitDir+`
steps:
  - name: test
    run: echo hello
`)
		// Load with WithDefaultWorkingDir option (should be ignored since DAG has explicit working_dir)
		dag, err := spec.Load(context.Background(), testDAG, spec.WithDefaultWorkingDir(defaultDir))
		require.NoError(t, err)

		// The explicit working_dir from the DAG should take precedence
		assert.Equal(t, explicitDir, dag.WorkingDir)
	})
}

func TestLoadStepFileDependencies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		yaml string
		want []string
	}{
		{
			name: "Scalar",
			yaml: `
steps:
  - name: backup
    run: echo backup
    dependencies: ./scripts/backup.sh
`,
			want: []string{"./scripts/backup.sh"},
		},
		{
			name: "Array",
			yaml: `
steps:
  - name: backup
    run: echo backup
    dependencies:
      - ./scripts/**
      - ./config/app.yaml
`,
			want: []string{"./scripts/**", "./config/app.yaml"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dag, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)
			assert.Equal(t, tt.want, dag.Steps[0].Dependencies)
		})
	}
}

func TestLoadStepFileDependenciesRejectsValueReferences(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		yaml string
	}{
		{
			name: "Step",
			yaml: `
params:
  script: backup.sh
steps:
  - name: backup
    run: echo backup
    dependencies: ./scripts/${params.script}
`,
		},
		{
			name: "LifecycleHandler",
			yaml: `
params:
  script: cleanup.sh
handler_on:
  success:
    run: echo success
    dependencies: ./scripts/${params.script}
steps:
  - name: backup
    run: echo backup
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "dependencies")
		})
	}
}

func TestLoadWithLoaderOptions(t *testing.T) {
	t.Parallel()

	t.Run("WithDAGsDir", func(t *testing.T) {
		t.Parallel()

		// Create a DAGs directory
		dagsDir := t.TempDir()

		// Create a sub-DAG file
		subDAGPath := filepath.Join(dagsDir, "subdag.yaml")
		require.NoError(t, os.WriteFile(subDAGPath, []byte(`
steps:
  - name: sub-step
    run: echo sub
`), 0644))

		// Create main DAG that calls the sub-DAG
		mainDAG := createTempYAMLFile(t, `
steps:
  - name: main-step
    run: echo main
`)
		// Load with WithDAGsDir
		dag, err := spec.Load(context.Background(), mainDAG, spec.WithDAGsDir(dagsDir))
		require.NoError(t, err)
		require.NotNil(t, dag)
	})

	t.Run("WithAllowBuildErrors", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `
steps:
  - name: test
    run: echo test
    depends:
      - nonexistent-step
`)
		// Without AllowBuildErrors, this would fail
		_, err := spec.Load(context.Background(), testDAG)
		require.Error(t, err)

		// With AllowBuildErrors, it should succeed but capture errors
		dag, err := spec.Load(context.Background(), testDAG, spec.WithAllowBuildErrors())
		require.NoError(t, err)
		require.NotNil(t, dag)
		assert.NotEmpty(t, dag.BuildErrors)
	})

	t.Run("WithAllowBuildErrors_YAMLSyntaxError", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `
this is not valid yaml: [unterminated
  - broken: {nope
`)
		// Without AllowBuildErrors, this should fail
		_, err := spec.Load(context.Background(), testDAG)
		require.Error(t, err)

		// With AllowBuildErrors, it should return a DAG with errors captured
		dag, err := spec.Load(
			context.Background(),
			testDAG,
			spec.WithAllowBuildErrors(),
			spec.WithDefaultName("  entry-name  "),
		)
		require.NoError(t, err)
		require.NotNil(t, dag)
		assert.NotEmpty(t, dag.BuildErrors)
		assert.Equal(t, "entry-name", dag.Name)
		assert.Equal(t, testDAG, dag.Location)
	})

	t.Run("WithAllowBuildErrors_EmptyFile", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, ``)

		// Without AllowBuildErrors, this should fail
		_, err := spec.Load(context.Background(), testDAG)
		require.Error(t, err)

		// With AllowBuildErrors, it should return a DAG with errors captured
		dag, err := spec.Load(context.Background(), testDAG, spec.WithAllowBuildErrors())
		require.NoError(t, err)
		require.NotNil(t, dag)
		assert.NotEmpty(t, dag.BuildErrors)
		assert.Equal(t, testDAG, dag.Location)
	})

	t.Run("SkipSchemaValidation", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `
params:
  schema: "nonexistent-schema.json"
  values:
    foo: bar
steps:
  - name: test
    run: echo test
`)
		// Without SkipSchemaValidation, this would fail due to missing schema
		_, err := spec.Load(context.Background(), testDAG)
		require.Error(t, err)

		// With SkipSchemaValidation, it should succeed
		dag, err := spec.Load(context.Background(), testDAG, spec.SkipSchemaValidation())
		require.NoError(t, err)
		require.NotNil(t, dag)
	})

	t.Run("WithSkipBaseHandlers", func(t *testing.T) {
		t.Parallel()

		// Create base config with handlers
		baseDir := t.TempDir()
		baseConfig := filepath.Join(baseDir, "base.yaml")
		require.NoError(t, os.WriteFile(baseConfig, []byte(`
handler_on:
  success:
    run: echo base-success
`), 0644))

		testDAG := createTempYAMLFile(t, `
steps:
  - name: test
    run: echo test
`)
		// Load with base config but skip base handlers
		dag, err := spec.Load(context.Background(), testDAG,
			spec.WithBaseConfig(baseConfig),
			spec.WithSkipBaseHandlers())
		require.NoError(t, err)
		require.NotNil(t, dag)
		// The base success handler should not be present
		assert.Nil(t, dag.HandlerOn.Success)
	})

	t.Run("WithParamsAsList", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `
params: KEY1 KEY2
steps:
  - name: test
    run: echo $KEY1 $KEY2
`)
		// Load with params as list
		dag, err := spec.Load(context.Background(), testDAG,
			spec.WithParams([]string{"KEY1=value1", "KEY2=value2"}))
		require.NoError(t, err)
		require.NotNil(t, dag)

		// Check that params were applied
		found := 0
		for _, p := range dag.Params {
			if p == "KEY1=value1" || p == "KEY2=value2" {
				found++
			}
		}
		assert.Equal(t, 2, found, "Both params should be applied")
	})
}

// TestLoadYAMLCase verifies configured DAG directory lookup preserves mixed-case YAML filenames.
func TestLoadYAMLCase(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		file string
		dag  string
	}{
		{name: "YAML", file: "FLOW.YAML", dag: "authored-yaml"},
		{name: "Yml", file: "flow.Yml", dag: "authored-yml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dagsDir := t.TempDir()
			path := filepath.Join(dagsDir, tc.file)
			require.NoError(t, os.WriteFile(path, []byte(fmt.Sprintf("name: %s\nsteps: []\n", tc.dag)), 0600))

			dag, err := spec.Load(context.Background(), tc.file, spec.WithDAGsDir(dagsDir))
			require.NoError(t, err)
			require.NotNil(t, dag)
			assert.Equal(t, tc.dag, dag.Name)
			assert.Equal(t, path, dag.Location)
		})
	}
}

// A name never resolves to a test file, even one that holds a DAG. An
// absolute path loads as given, since the server starts runs from temporary
// files named after the DAG, and a DAG name may end in .test. A real test
// file at such a path fails the DAG schema, and the error names dagu test.
func TestLoadTestFileName(t *testing.T) {
	t.Parallel()

	dagsDir := t.TempDir()
	path := filepath.Join(dagsDir, "release.test.yaml")
	require.NoError(t, os.WriteFile(path, []byte("steps:\n  - run: \"true\"\n"), 0600))

	for _, name := range []string{"release.test", "release.test.yaml"} {
		_, err := spec.Load(context.Background(), name, spec.WithDAGsDir(dagsDir))
		require.ErrorIs(t, err, spec.ErrTestFile, name)
	}

	dag, err := spec.Load(context.Background(), path)
	require.NoError(t, err)
	assert.Equal(t, "release.test", dag.Name)

	testFile := filepath.Join(dagsDir, "deploy.test.yml")
	require.NoError(t, os.WriteFile(testFile, []byte("cases:\n  - name: deploys\n"), 0600))
	_, err = spec.Load(context.Background(), testFile)
	require.ErrorIs(t, err, spec.ErrTestFile)
}

// TestLoadWithoutEval tests the WithoutEval loader option
// This test cannot be parallel because it uses t.Setenv
func TestLoadWithoutEval(t *testing.T) {
	t.Setenv("TEST_VAR", "should-not-expand")

	testDAG := createTempYAMLFile(t, `
env:
  - MY_VAR: "${TEST_VAR}"
steps:
  - name: test
    run: echo test
`)
	dag, err := spec.Load(context.Background(), testDAG, spec.WithoutEval())
	require.NoError(t, err)

	// With NoEval, environment variables should not be expanded
	assert.Contains(t, dag.Env, "MY_VAR=${TEST_VAR}")
}

func TestDefaults_LoadDAG(t *testing.T) {
	t.Parallel()

	t.Run("StepsInheritDefaults", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `
defaults:
  retry_policy:
    limit: 3
    interval_sec: 5
  timeout_sec: 600
  mail_on_error: true

steps:
  - name: step1
    run: echo "hello"
  - name: step2
    run: echo "world"
`)
		dag, err := spec.Load(context.Background(), testDAG)
		require.NoError(t, err)
		require.Len(t, dag.Steps, 2)

		for _, step := range dag.Steps {
			require.Equal(t, 3, step.RetryPolicy.Limit, "step %s should inherit retry limit", step.Name)
			require.Equal(t, 5*time.Second, step.RetryPolicy.Interval, "step %s should inherit retry interval", step.Name)
			require.Equal(t, 600*time.Second, step.Timeout, "step %s should inherit timeout", step.Name)
			require.True(t, step.MailOnError, "step %s should inherit mail_on_error", step.Name)
		}
	})

	t.Run("StepOverridesDefault", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `
defaults:
  retry_policy:
    limit: 3
    interval_sec: 5
  timeout_sec: 600

steps:
  - name: step1
    run: echo "inherits"
  - name: step2
    run: echo "overrides"
    retry_policy:
      limit: 10
      interval_sec: 30
    timeout_sec: 300
`)
		dag, err := spec.Load(context.Background(), testDAG)
		require.NoError(t, err)
		require.Len(t, dag.Steps, 2)

		// step1 inherits defaults
		require.Equal(t, 3, dag.Steps[0].RetryPolicy.Limit)
		require.Equal(t, 600*time.Second, dag.Steps[0].Timeout)

		// step2 overrides defaults
		require.Equal(t, 10, dag.Steps[1].RetryPolicy.Limit)
		require.Equal(t, 30*time.Second, dag.Steps[1].RetryPolicy.Interval)
		require.Equal(t, 300*time.Second, dag.Steps[1].Timeout)
	})

	t.Run("AdditiveEnvAndPreconditions", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `
defaults:
  env:
    - DEFAULT_VAR: default_value
  preconditions:
    - condition: "true"

steps:
  - name: step1
    run: echo "only defaults"
  - name: step2
    run: echo "both"
    env:
      - STEP_VAR: step_value
    preconditions:
      - condition: "test -d /tmp"
`)
		dag, err := spec.Load(context.Background(), testDAG)
		require.NoError(t, err)
		require.Len(t, dag.Steps, 2)

		// step1 gets only defaults
		require.Contains(t, dag.Steps[0].Env, "DEFAULT_VAR=default_value")
		require.Len(t, dag.Steps[0].Preconditions, 1)

		// step2 gets both defaults + step-level (additive)
		require.Contains(t, dag.Steps[1].Env, "DEFAULT_VAR=default_value")
		require.Contains(t, dag.Steps[1].Env, "STEP_VAR=step_value")
		require.Len(t, dag.Steps[1].Preconditions, 2)
	})

	t.Run("HandlersInheritDefaults", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `
defaults:
  timeout_sec: 300

handler_on:
  failure:
    run: echo "failure handler"
  exit:
    run: echo "exit handler"
    timeout_sec: 60

steps:
  - name: step1
    run: echo "test"
`)
		dag, err := spec.Load(context.Background(), testDAG)
		require.NoError(t, err)

		// failure handler inherits default timeout
		require.NotNil(t, dag.HandlerOn.Failure)
		require.Equal(t, 300*time.Second, dag.HandlerOn.Failure.Timeout)

		// exit handler overrides default timeout
		require.NotNil(t, dag.HandlerOn.Exit)
		require.Equal(t, 60*time.Second, dag.HandlerOn.Exit.Timeout)
	})

	t.Run("BaseConfigDefaults", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `
defaults:
  timeout_sec: 300
`)
		child := createTempYAMLFile(t, `
defaults:
  timeout_sec: 600

steps:
  - name: step1
    run: echo "test"
`)
		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		// DAG-level defaults should override base config defaults
		require.Equal(t, 600*time.Second, dag.Steps[0].Timeout)
	})

	t.Run("BaseConfigStepsInheritedWhenChildOmitsSteps", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `
steps:
  - name: base-step
    run: echo "base"
`)
		child := createTempYAMLFile(t, `
description: child DAG
`)
		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		require.Equal(t, "base-step", dag.Steps[0].Name)
		require.Equal(t, "echo \"base\"", dag.Steps[0].Commands[0].CmdWithArgs)
	})

	t.Run("BaseConfigHandlerPartialOverrideKeepsInheritedFields", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `
handler_on:
  failure:
    run: echo "base failure"
    timeout_sec: 300
    env:
      - BASE_ONLY: base
`)
		child := createTempYAMLFile(t, `
handler_on:
  failure:
    run: echo "child failure"

steps:
  - name: step1
    run: echo "test"
`)
		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		require.NotNil(t, dag.HandlerOn.Failure)
		require.Equal(t, "echo \"child failure\"", dag.HandlerOn.Failure.Commands[0].CmdWithArgs)
		require.Equal(t, 300*time.Second, dag.HandlerOn.Failure.Timeout)
		require.Contains(t, dag.HandlerOn.Failure.Env, "BASE_ONLY=base")
	})

	t.Run("BaseConfigScheduleWarningsCollectedOnce", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `
schedule: "*/33 * * * *"
`)
		child := createTempYAMLFile(t, `
steps:
  - name: step1
    run: echo "test"
`)
		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		require.Len(t, dag.BuildWarnings, 1)
		require.Contains(t, dag.BuildWarnings[0], "not every 33 minutes")
	})

	t.Run("BaseConfigDefaultsAllowExplicitClears", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `
defaults:
  timeout_sec: 300
  env:
    - BASE_ONLY: base-only
  preconditions:
    - condition: "test -f /base"
`)
		child := createTempYAMLFile(t, `
defaults:
  timeout_sec: 0
  env: []
  preconditions: []

steps:
  - name: step1
    run: echo "test"
`)
		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		require.Zero(t, dag.Steps[0].Timeout)
		require.Empty(t, dag.Steps[0].Env)
		require.Empty(t, dag.Steps[0].Preconditions)
	})

	t.Run("BaseConfigDAGRetryPolicy", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `
retry_policy:
  limit: 1
  interval_sec: 60
`)
		child := createTempYAMLFile(t, `
steps:
  - name: step1
    run: echo "test"
`)
		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		require.NotNil(t, dag.RetryPolicy)
		require.Equal(t, 1, dag.RetryPolicy.Limit)
		require.Equal(t, 60*time.Second, dag.RetryPolicy.Interval)
	})

	t.Run("BaseConfigDAGRetryPolicyCanBeDisabledByChild", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `
retry_policy:
  limit: 3
  interval_sec: 30
  max_interval_sec: 300
`)
		child := createTempYAMLFile(t, `
retry_policy:
  limit: 0
steps:
  - name: step1
    run: echo "test"
`)
		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		require.NotNil(t, dag.RetryPolicy)
		require.Equal(t, 0, dag.RetryPolicy.Limit)
		require.Equal(t, 60*time.Second, dag.RetryPolicy.Interval)
		require.Equal(t, time.Hour, dag.RetryPolicy.MaxInterval)
	})

	t.Run("DAGRetryPolicyNormalization", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name        string
			spec        string
			wantPolicy  *ir.DAGRetryPolicy
			errContains string
		}{
			{
				name: "NumericStringsAndBackoffTrue",
				spec: `
name: retryable
retry_policy:
  limit: "3"
  interval_sec: "60"
  backoff: true
  max_interval_sec: "300"
steps:
  - run: echo hi
`,
				wantPolicy: &ir.DAGRetryPolicy{
					Limit:          3,
					Interval:       60 * time.Second,
					IntervalSecStr: "60",
					Backoff:        2.0,
					MaxInterval:    300 * time.Second,
				},
			},
			{
				name: "LimitZeroDefaultsRetryIntervals",
				spec: `
name: retryable
retry_policy:
  limit: 0
steps:
  - run: echo hi
`,
				wantPolicy: &ir.DAGRetryPolicy{
					Limit:       0,
					Interval:    60 * time.Second,
					Backoff:     0,
					MaxInterval: time.Hour,
				},
			},
			{
				name: "StringLimitZeroDefaultsRetryIntervals",
				spec: `
name: retryable
retry_policy:
  limit: "0"
steps:
  - run: echo hi
`,
				wantPolicy: &ir.DAGRetryPolicy{
					Limit:       0,
					Interval:    60 * time.Second,
					Backoff:     0,
					MaxInterval: time.Hour,
				},
			},
			{
				name: "BackoffFalseUsesFixedInterval",
				spec: `
name: retryable
retry_policy:
  limit: 2
  interval_sec: "5"
  backoff: false
steps:
  - run: echo hi
`,
				wantPolicy: &ir.DAGRetryPolicy{
					Limit:          2,
					Interval:       5 * time.Second,
					IntervalSecStr: "5",
					Backoff:        0,
					MaxInterval:    time.Hour,
				},
			},
			{
				name: "RejectsNonNumericStringLimit",
				spec: `
name: retryable
retry_policy:
  limit: three
steps:
  - run: echo hi
`,
				errContains: "retry_policy.limit",
			},
			{
				name: "RejectsNegativeLimit",
				spec: `
name: retryable
retry_policy:
  limit: -1
steps:
  - run: echo hi
`,
				errContains: "retry_policy.limit",
			},
			{
				name: "RejectsNegativeStringLimit",
				spec: `
name: retryable
retry_policy:
  limit: "-1"
steps:
  - run: echo hi
`,
				errContains: "retry_policy.limit",
			},
			{
				name: "RejectsNonNumericStringInterval",
				spec: `
name: retryable
retry_policy:
  limit: 3
  interval_sec: later
steps:
  - run: echo hi
`,
				errContains: "retry_policy.interval_sec",
			},
			{
				name: "RejectsZeroInterval",
				spec: `
name: retryable
retry_policy:
  limit: 1
  interval_sec: 0
steps:
  - run: echo hi
`,
				errContains: "retry_policy.interval_sec",
			},
			{
				name: "RejectsNegativeInterval",
				spec: `
name: retryable
retry_policy:
  limit: 1
  interval_sec: -1
steps:
  - run: echo hi
`,
				errContains: "retry_policy.interval_sec",
			},
			{
				name: "RejectsIntervalPastMaxDuration",
				spec: `
name: retryable
retry_policy:
  limit: 1
  interval_sec: 10000000000
steps:
  - run: echo hi
`,
				errContains: "field 'retry_policy.interval_sec': exceeds the maximum of 9223372036 seconds",
			},
			{
				name: "RejectsBackoffOnePointZero",
				spec: `
name: retryable
retry_policy:
  limit: 3
  interval_sec: 10
  backoff: 1.0
steps:
  - run: echo hi
`,
				errContains: "retry_policy.backoff",
			},
			{
				name: "RejectsZeroMaxInterval",
				spec: `
name: retryable
retry_policy:
  limit: 1
  max_interval_sec: 0
steps:
  - run: echo hi
`,
				errContains: "retry_policy.max_interval_sec",
			},
			{
				name: "RejectsNegativeMaxInterval",
				spec: `
name: retryable
retry_policy:
  limit: 1
  max_interval_sec: -1
steps:
  - run: echo hi
`,
				errContains: "retry_policy.max_interval_sec",
			},
			{
				name: "RejectsMaxIntervalPastMaxDuration",
				spec: `
name: retryable
retry_policy:
  limit: 1
  max_interval_sec: 10000000000
steps:
  - run: echo hi
`,
				errContains: "field 'retry_policy.max_interval_sec': exceeds the maximum of 9223372036 seconds",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				dag, err := spec.LoadYAML(context.Background(), []byte(tt.spec))
				if tt.errContains != "" {
					require.Error(t, err)
					require.Contains(t, err.Error(), tt.errContains)
					return
				}

				require.NoError(t, err)
				require.Equal(t, tt.wantPolicy, dag.RetryPolicy)
			})
		}
	})

	t.Run("UnknownKeyInDefaults", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `
defaults:
  timeout_sec: 600
  unknown_field: value

steps:
  - name: step1
    run: echo "test"
`)
		_, err := spec.Load(context.Background(), testDAG)
		require.Error(t, err)
		require.Contains(t, err.Error(), "defaults")
	})

	t.Run("ForeachBodyStepsInheritDefaults", func(t *testing.T) {
		t.Parallel()

		dag, err := spec.LoadYAML(context.Background(), []byte(`
defaults:
  timeout_sec: 300
  env:
    - DEFAULT_VAR: default_value
steps:
  - id: each
    foreach:
      items: [a]
      steps:
        - id: inherits
          run: echo inherits
        - id: overrides
          run: echo overrides
          timeout_sec: 60
`))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		require.NotNil(t, dag.Steps[0].Foreach)
		body := dag.Steps[0].Foreach.Steps
		require.Len(t, body, 2)
		require.Equal(t, 300*time.Second, body[0].Timeout)
		require.Contains(t, body[0].Env, "DEFAULT_VAR=default_value")
		require.Equal(t, 60*time.Second, body[1].Timeout)
	})

	// The decoder matches keys case-insensitively, so precedence must treat
	// a key written in another case as set.
	t.Run("KeyCaseFollowsDecoder", func(t *testing.T) {
		t.Parallel()

		base := createTempYAMLFile(t, `
defaults:
  timeout_sec: 300
  max_concurrent: 50
`)
		child := createTempYAMLFile(t, `
defaults:
  MAX_CONCURRENT: 20
steps:
  - id: own_timeout
    run: echo own
    TIMEOUT_SEC: 5
  - id: fanout
    action: dag.run
    with: {dag: child}
    parallel: [a]

---

name: child
steps:
  - run: echo child
`)
		dag, err := spec.Load(context.Background(), child, spec.WithBaseConfig(base))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 2)
		require.Equal(t, 5*time.Second, dag.Steps[0].Timeout)
		require.NotNil(t, dag.Steps[1].Parallel)
		require.Equal(t, 20, dag.Steps[1].Parallel.MaxConcurrent)
	})

	t.Run("InvalidDefaultsReportedOnce", func(t *testing.T) {
		t.Parallel()

		_, err := spec.LoadYAML(context.Background(), []byte(`
defaults:
  unknown_field: value
handler_on:
  exit:
    run: echo exit
steps:
  - run: echo ok
`), spec.SkipSchemaValidation())
		require.Error(t, err)
		require.Equal(t, 1, strings.Count(err.Error(), `defaults: unknown field "unknown_field".`), err.Error())
		require.NotContains(t, err.Error(), "field 'handlers'")
	})

	t.Run("ContinueOnDefault", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `
defaults:
  continue_on: failed

steps:
  - name: step1
    run: echo "test"
`)
		dag, err := spec.Load(context.Background(), testDAG)
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		require.True(t, dag.Steps[0].ContinueOn.Failure)
	})

	t.Run("SignalOnStopDefault", func(t *testing.T) {
		t.Parallel()

		testDAG := createTempYAMLFile(t, `
defaults:
  signal_on_stop: SIGTERM

steps:
  - name: step1
    run: echo "test"
`)
		dag, err := spec.Load(context.Background(), testDAG)
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)
		require.Equal(t, "SIGTERM", dag.Steps[0].SignalOnStop)
	})
}

// TestDefaultMaxConcurrent covers the limit that parallel and foreach steps,
// including those nested in a foreach body, inherit when
// defaults.max_concurrent is layered across the global base, the workspace
// base, and the DAG.
func TestDefaultMaxConcurrent(t *testing.T) {
	t.Parallel()

	const steps = `
steps:
  - id: plain
    run: echo plain
  - id: variable
    action: dag.run
    with: {dag: child}
    parallel: ${ITEMS}
  - id: array
    action: dag.run
    with: {dag: child}
    parallel: [a, b]
  - id: object
    action: dag.run
    with: {dag: child}
    parallel:
      items: [a]
  - id: each
    foreach:
      items: [a]
      steps:
        - id: nested_parallel
          action: dag.run
          with: {dag: child}
          parallel: [x]
        - id: nested_each
          foreach:
            items: [x]
            steps:
              - run: echo item
  - id: explicit_parallel
    action: dag.run
    with: {dag: child}
    parallel:
      items: [a]
      max_concurrent: 3
  - id: explicit_foreach
    foreach:
      items: [a]
      max_concurrent: 4
      steps:
        - run: echo item

---

name: child
steps:
  - run: echo child
`
	const (
		globalDefault    = "defaults:\n  max_concurrent: 50\n"
		workspaceDefault = "defaults:\n  max_concurrent: 30\n"
	)

	tests := []struct {
		name          string
		globalBase    string
		workspaceBase string
		dagDefaults   string
		want          int
	}{
		{name: "BuiltIn", want: ir.DefaultMaxConcurrent},
		{name: "GlobalBase", globalBase: globalDefault, want: 50},
		{name: "WorkspaceBase", globalBase: globalDefault, workspaceBase: workspaceDefault, want: 30},
		{name: "DAG", globalBase: globalDefault, workspaceBase: workspaceDefault, dagDefaults: "defaults:\n  max_concurrent: 20\n", want: 20},
		{name: "UnrelatedDAGDefaults", globalBase: globalDefault, dagDefaults: "defaults:\n  continue_on: failed\n", want: 50},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			globalBase := filepath.Join(root, "base.yaml")
			require.NoError(t, os.WriteFile(globalBase, []byte(tt.globalBase), 0600))
			workspaceDir := filepath.Join(root, "workspaces")
			require.NoError(t, os.MkdirAll(filepath.Join(workspaceDir, "ops"), 0750))
			require.NoError(t, os.WriteFile(filepath.Join(workspaceDir, "ops", "base.yaml"), []byte(tt.workspaceBase), 0600))
			path := createTempYAMLFile(t, "labels: [workspace=ops]\n"+tt.dagDefaults+steps)

			dag, err := spec.Load(context.Background(), path,
				spec.WithBaseConfig(globalBase),
				spec.WithWorkspaceBaseConfigDir(workspaceDir),
			)
			require.NoError(t, err)

			byID := make(map[string]ir.Step, len(dag.Steps))
			for _, step := range dag.Steps {
				byID[step.ID] = step
			}
			for _, id := range []string{"variable", "array", "object"} {
				require.NotNil(t, byID[id].Parallel, id)
				assert.Equal(t, tt.want, byID[id].Parallel.MaxConcurrent, id)
			}
			require.NotNil(t, byID["each"].Foreach)
			assert.Equal(t, tt.want, byID["each"].Foreach.MaxConcurrent)
			body := make(map[string]ir.Step, len(byID["each"].Foreach.Steps))
			for _, step := range byID["each"].Foreach.Steps {
				body[step.ID] = step
			}
			require.NotNil(t, body["nested_parallel"].Parallel)
			assert.Equal(t, tt.want, body["nested_parallel"].Parallel.MaxConcurrent)
			require.NotNil(t, body["nested_each"].Foreach)
			assert.Equal(t, tt.want, body["nested_each"].Foreach.MaxConcurrent)
			assert.Equal(t, 3, byID["explicit_parallel"].Parallel.MaxConcurrent)
			assert.Equal(t, 4, byID["explicit_foreach"].Foreach.MaxConcurrent)
			// The default sets a limit; it never turns a step into a fan-out.
			assert.Nil(t, byID["plain"].Parallel)
			assert.Nil(t, byID["plain"].Foreach)
		})
	}
}

func TestDefaultMaxConcurrentValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		key      string
		value    string
		wantPart string
	}{
		{name: "Zero", value: "0", wantPart: "1 through 1000"},
		{name: "AboveLimit", value: "1001", wantPart: "1 through 1000"},
		{name: "Fraction", value: "1.5", wantPart: "must be an integer"},
		{name: "Variable", value: `"${MC}"`, wantPart: "must be an integer"},
		{name: "UpperCaseKey", key: "MAX_CONCURRENT", value: "1.5", wantPart: "must be an integer"},
	}

	for _, tt := range tests {
		key := tt.key
		if key == "" {
			key = "max_concurrent"
		}
		defaults := "defaults:\n  " + key + ": " + tt.value + "\n"
		for _, source := range []string{"DAG", "Base"} {
			t.Run(tt.name+"/"+source, func(t *testing.T) {
				t.Parallel()

				doc := "steps:\n  - run: echo ok\n"
				opts := []spec.LoadOption{spec.SkipSchemaValidation()}
				if source == "DAG" {
					doc = defaults + doc
				} else {
					opts = append(opts, spec.WithBaseConfigContent([]byte(defaults)))
				}

				_, err := spec.LoadYAML(context.Background(), []byte(doc), opts...)
				require.Error(t, err)
				assert.Contains(t, err.Error(), "defaults.max_concurrent")
				assert.Contains(t, err.Error(), tt.wantPart)
			})
		}
	}
}

func TestMetadataBaseSkipsRuntimeFields(t *testing.T) {
	t.Parallel()
	base := createTempYAMLFile(t, `
catchup_window: 6h
env:
  DYNAMIC: "`+"`exit 7`"+`"
params:
  schema: missing-schema.json
  values:
    region: tokyo
defaults:
  timeout_sec: invalid
handler_on:
  success:
    run: echo success
`)
	path := createTempYAMLFile(t, "steps:\n  - run: echo tick\n")
	dag, err := spec.Load(t.Context(), path, spec.WithBaseConfig(base), spec.OnlyMetadata(), spec.WithoutEval(), spec.SkipSchemaValidation())
	require.NoError(t, err)
	assert.Equal(t, 6*time.Hour, dag.CatchupWindow)
	assert.Contains(t, dag.Env, "DYNAMIC=`exit 7`")
	assert.Empty(t, dag.Steps)
	assert.Nil(t, dag.HandlerOn.Success)
}

func TestMetadataBaseValidation(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"overlap_policy: invalid", "catchup_window: 0s", "catchup_window: -1h", "schedule: invalid"} {
		t.Run(base, func(t *testing.T) {
			basePath := createTempYAMLFile(t, base)
			path := createTempYAMLFile(t, "steps:\n  - run: echo tick\n")
			opts := []spec.LoadOption{spec.WithBaseConfig(basePath), spec.OnlyMetadata(), spec.WithoutEval()}
			_, err := spec.Load(t.Context(), path, opts...)
			require.Error(t, err)
			dag, err := spec.Load(t.Context(), path, append(opts, spec.WithAllowBuildErrors())...)
			require.NoError(t, err)
			require.NotEmpty(t, dag.BuildErrors)
		})
	}
}

func TestLoadYAML_ExponentFloatsInDecimalForm(t *testing.T) {
	t.Parallel()

	const definition = `
env:
  - RATE: 0.00001
  - BUDGET: 1000000.0
labels:
  rate: 0.00001
  budget: 1000000.0
params:
  - LIMIT: 0.00001
steps:
  - name: step
    env:
      RATE: 0.00001
    run: echo
`
	assertDecimal := func(t *testing.T, dag *ir.DAG) {
		t.Helper()
		assert.Contains(t, dag.Env, "RATE=0.00001")
		assert.Contains(t, dag.Env, "BUDGET=1000000")
		assert.ElementsMatch(t, []string{"rate=0.00001", "budget=1000000"}, dag.Labels.Strings())
		assert.Equal(t, []string{"LIMIT=0.00001"}, dag.Params)
		require.Len(t, dag.Steps, 1)
		assert.Contains(t, dag.Steps[0].Env, "RATE=0.00001")
	}

	dag, err := spec.LoadYAML(t.Context(), []byte("name: main"+definition+"---\nname: child"+definition))
	require.NoError(t, err)
	assertDecimal(t, dag)

	// The stored YAML of a later document is loaded again when it runs.
	require.Contains(t, dag.LocalDAGs, "child")
	child, err := spec.LoadYAML(t.Context(), dag.LocalDAGs["child"].YamlData)
	require.NoError(t, err)
	assertDecimal(t, child)
}
