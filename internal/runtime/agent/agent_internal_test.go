// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"errors"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/mailer/oauthconfig"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/sshconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAttemptStopBeforeCleanup(t *testing.T) {
	dag := &ir.DAG{Name: "stop", Steps: []ir.Step{{Name: "B"}}}
	p, err := runtime.NewPlan(dag.Steps...)
	require.NoError(t, err)
	r := runtime.New(&runtime.Config{})
	a := &Agent{dag: dag, runner: r, plan: p, dagRunID: "run", dagRunAttemptID: "attempt"}
	// Delay the cleanup path completely. A request that already captured
	// the runner must see the stop even before process signaling starts.
	startup, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.startupCancel = cancel
	a.requestStop(t.Context(), syscall.SIGTERM, true)
	require.ErrorIs(t, startup.Err(), context.Canceled)
	require.Equal(t, ir.Aborted, r.Status(t.Context(), p))
}

func TestMailerConfigFromSMTP(t *testing.T) {
	t.Parallel()

	config, err := mailerConfigFromSMTP(&ir.SMTPConfig{
		Username: "sender@example.com",
		OAuth: &oauthconfig.Config{
			Provider: oauthconfig.ProviderMicrosoft, TenantID: "tenant",
			ClientID: "client", ClientSecret: "secret",
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "smtp.office365.com", config.Host)
	assert.Equal(t, "587", config.Port)
	assert.Equal(t, "sender@example.com", config.Username)
	assert.NotNil(t, config.Token)
}

func TestEvaluateRegistryAuths(t *testing.T) {
	t.Parallel()

	// The value of a secret can hold text that looks like a reference.
	const token = "t$DAG_NAME-${DAG_NAME}"
	a := &Agent{dag: &ir.DAG{Name: "pull", RegistryAuths: map[string]*ir.AuthConfig{
		"ghcr.io":              {Username: "puller", PasswordSecret: "ci/ghcr"},
		"registry.example.com": {AuthSecret: "ci/example"},
	}}}
	ctx := runtime.NewContext(context.Background(), a.dag, "run-1", "")
	require.NoError(t, a.evaluateRegistryAuths(ctx, map[string]string{"ci/ghcr": token, "ci/example": "encoded"}))
	assert.Equal(t, map[string]*ir.AuthConfig{
		"ghcr.io":              {Username: "puller", Password: token},
		"registry.example.com": {Auth: "encoded"},
	}, a.evaluatedRegistryAuths)
}

func TestErrorString(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		expected string
	}{
		{
			name:     "NilError",
			err:      nil,
			expected: "",
		},
		{
			name:     "SimpleError",
			err:      errors.New("test error"),
			expected: "test error",
		},
		{
			name:     "WrappedError",
			err:      errors.New("outer: inner error"),
			expected: "outer: inner error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := errorString(tt.err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestPanicToError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		panicObj    any
		expectedMsg string
	}{
		{
			name:        "WithError",
			panicObj:    errors.New("panic error"),
			expectedMsg: "panic error",
		},
		{
			name:        "WithString",
			panicObj:    "string panic",
			expectedMsg: "panic: string panic",
		},
		{
			name:        "WithInt",
			panicObj:    42,
			expectedMsg: "panic: 42",
		},
		{
			name:        "WithNil",
			panicObj:    nil,
			expectedMsg: "panic: <nil>",
		},
		{
			name:        "WithStruct",
			panicObj:    struct{ msg string }{msg: "test"},
			expectedMsg: "panic: {test}",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := panicToError(tt.panicObj)
			assert.Equal(t, tt.expectedMsg, result.Error())
		})
	}
}

// DAG-level ssh fields resolve Dagu-owned references with the steps[].with
// rules, alongside unqualified environment syntax such as ${fqdn}. An
// unresolved reference stays literal.
func TestEvalSSHConfig(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
name: ssh-config
consts:
  - user: deploy
params:
  - name: fqdn
    type: string
steps:
  - name: ok
    run: "true"
`), spec.WithParams("fqdn=node.internal"))
	require.NoError(t, err)
	ctx := runtime.NewContext(context.Background(), dag, "test-run",
		filepath.Join(t.TempDir(), "run.log"),
		runtime.WithParams([]string{"fqdn=node.internal"}),
	)
	vars := runtime.GetEnv(ctx).UserEnvsMap()

	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "Param", raw: "${params.fqdn}", want: "node.internal"},
		{name: "EnvShorthand", raw: "/keys/${fqdn}/id_rsa", want: "/keys/node.internal/id_rsa"},
		{name: "Const", raw: "${consts.user}", want: "deploy"},
		{name: "BuiltinContext", raw: "${context.dag.name}", want: "ssh-config"},
		{name: "UnknownParam", raw: "${params.missing}", want: "${params.missing}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := evalSSHConfig(ctx, sshconn.Config{
				Host:    tt.raw,
				Bastion: &sshconn.BastionConfig{Host: tt.raw},
			}, vars)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Host)
			require.NotNil(t, got.Bastion)
			assert.Equal(t, tt.want, got.Bastion.Host)
		})
	}
}

// Spec 103, "Step scope": in a DAG with step scope, the DAG container, the
// working directory and the remote shell of the DAG ssh reach every step, so
// they resolve with no secret. The SSH login is for Dagu alone and keeps
// every secret.
func TestDAGSharedValuesWithoutSecrets(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dag := &ir.DAG{
		Name:               "shared",
		SecretStepScope:    true,
		WorkingDir:         filepath.Join(dir, "${GIT_TOKEN}"),
		WorkingDirExplicit: true,
		Container:          &ir.Container{Image: "alpine", Env: []string{"TOKEN=${GIT_TOKEN}"}},
		Steps:              []ir.Step{{Name: "push", Secrets: []string{"GIT_TOKEN"}}},
	}
	ctx := runtime.NewContext(context.Background(), dag, "test-run",
		filepath.Join(dir, "run.log"),
		runtime.WithSecrets([]string{"GIT_TOKEN=git-value"}),
	)
	a := &Agent{dag: dag}

	container, err := a.evalDAGContainer(ctx)
	require.NoError(t, err)
	assert.NotContains(t, container.Env, "TOKEN=git-value")

	require.NoError(t, a.evaluateWorkingDir(ctx))
	assert.NotContains(t, a.evaluatedWorkingDir, "git-value")

	ssh, err := evalDAGSSHConfig(ctx, sshconn.Config{
		Host:    "example.com",
		SSHAuth: ir.SSHAuth{Password: "${GIT_TOKEN}"},
		Shell:   "/bin/${GIT_TOKEN}",
	})
	require.NoError(t, err)
	assert.Equal(t, "git-value", ssh.Password)
	assert.NotContains(t, ssh.Shell, "git-value")
}

// A run reads the dates its run recorded, so a retry needs neither the
// calendar nor the clock that resolved them.
func TestResolveDatesReusesRecordedDates(t *testing.T) {
	t.Parallel()

	recorded := []ir.DateValue{{Name: "last_open_day", Value: "2026-11-06"}}
	a := &Agent{
		dag: &ir.DAG{
			Calendar: "missing",
			Dates:    []ir.DateSpec{{Name: "last_open_day", Shift: []string{"-1bd"}}},
		},
		retryTarget: &ir.DAGRunStatus{ScheduleTime: "2026-11-09T02:00:00Z", Dates: recorded},
	}

	require.NoError(t, a.resolveDates(context.Background()))
	assert.Equal(t, recorded, a.dates)
}

// A run started without dates resolves them from its slot as it starts.
func TestResolveDatesAtStart(t *testing.T) {
	t.Parallel()

	a := &Agent{
		dag:            &ir.DAG{Dates: []ir.DateSpec{{Name: "target_day", Shift: []string{"-1d"}}}},
		scheduleTime:   "2026-11-10T02:00:00Z",
		scheduleWindow: ir.ScheduleWindow{Timezone: "UTC"},
	}

	require.NoError(t, a.resolveDates(context.Background()))
	assert.Equal(t, []ir.DateValue{{Name: "target_day", Value: "2026-11-09"}}, a.dates)
}

// A param whose eval reads the run's dates or context gets its value once
// the dates resolve, and so does the env that reads it.
func TestEvaluateDeferredParams(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
dates:
  target_day: -1d
params:
  - name: day
    eval: "${dates.target_day}"
  - name: run
    eval: "${context.run.id}"
env:
  - DAY: ${params.day}
steps:
  - run: echo ${params.day}
`))
	require.NoError(t, err)
	a := &Agent{
		dag:            dag,
		dagRunID:       "run-1",
		scheduleTime:   "2026-11-10T02:00:00Z",
		scheduleWindow: ir.ScheduleWindow{Timezone: "UTC"},
	}

	require.NoError(t, a.resolveDates(context.Background()))
	require.NoError(t, a.evaluateDeferredParams(context.Background()))
	assert.Equal(t, []string{"day=2026-11-09", "run=run-1"}, a.dag.Params)
	assert.Contains(t, a.dag.Env, "DAY=2026-11-09")
}

// A queued run of a DAG with dates that names no slot, such as a webhook
// run, takes the default slot of its creation, not of its start.
func TestResolveDatesTakesDefaultSlot(t *testing.T) {
	t.Parallel()

	monthly, err := ir.NewCronSchedule("CRON_TZ=UTC 0 2 1 * *")
	require.NoError(t, err)
	created := time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	a := &Agent{
		dag: &ir.DAG{
			Schedule: []ir.Schedule{monthly},
			Dates:    []ir.DateSpec{{Name: "target_day", Shift: []string{"-1d"}}},
		},
		retryTarget: &ir.DAGRunStatus{CreatedAt: created.UnixMilli()},
	}

	require.NoError(t, a.resolveDates(context.Background()))
	assert.True(t, a.defaultSlot)
	slot, err := time.Parse(time.RFC3339, a.scheduleTime)
	require.NoError(t, err)
	assert.True(t, slot.Equal(time.Date(2026, 11, 1, 2, 0, 0, 0, time.UTC)), a.scheduleTime)
	assert.Equal(t, []ir.DateValue{{Name: "target_day", Value: "2026-10-31"}}, a.dates)
}

// A sub-DAG of a parent with no slot takes the default slot of its own
// schedule, so business days follow that schedule's calendar, not the DAG's.
func TestResolveDatesOwnDefaultSlotCalendar(t *testing.T) {
	t.Parallel()

	daily, err := ir.NewCronSchedule("CRON_TZ=UTC 0 2 * * *")
	require.NoError(t, err)
	daily.Calendar = ir.CalendarWeekdays
	weekdays, _ := ir.BuiltinCalendar(ir.CalendarWeekdays)
	require.NoError(t, daily.BindCalendar(weekdays))
	monday := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	a := &Agent{
		dag: &ir.DAG{
			Schedule: []ir.Schedule{daily},
			Calendar: "missing",
			Dates:    []ir.DateSpec{{Name: "last_open_day", Shift: []string{"-1bd"}}},
		},
		parentDAGRun: ir.NewDAGRunRef("parent", "run-1"),
		retryTarget:  &ir.DAGRunStatus{CreatedAt: monday.UnixMilli()},
	}

	require.NoError(t, a.resolveDates(context.Background()))
	assert.True(t, a.defaultSlot)
	assert.Equal(t, []ir.DateValue{{Name: "last_open_day", Value: "2026-11-06"}}, a.dates)
}

// A secret that a child run declares but could not resolve never takes the
// value of its caller's secret of the same name.
func TestWithDeclaredValuesUnresolvedSecret(t *testing.T) {
	t.Parallel()

	caller := runtime.NewContext(context.Background(), &ir.DAG{Name: "parent"}, "parent-run", "",
		runtime.WithSecrets([]string{"PASSWORD=parent-password"}))
	inherited := runtime.GetDAGContext(caller).InheritedEnvs()
	caller = runtime.WithEnv(caller, runtime.NewEnv(caller, ir.Step{Name: "call"}))
	child := &ir.DAG{Name: "child", Env: []string{"PASSWORD=${PASSWORD}"}, Secrets: []secretref.Ref{{Name: "PASSWORD"}}}
	ctx := runtime.NewContext(caller, child, "child-run", "", runtime.WithInheritedEnvs(inherited))

	got, err := runtime.ResolveString(withDeclaredValues(ctx, nil, nil, nil), "${PASSWORD}", cmnvalue.ExecutorConfigField("ssh"))
	require.NoError(t, err)
	require.Equal(t, "${PASSWORD}", got)
}

// A value given to a child run outranks its env entry, so no field reads the
// caller's value of that name.
func TestWithDeclaredValuesGiven(t *testing.T) {
	t.Parallel()

	caller := runtime.NewContext(context.Background(), &ir.DAG{Name: "parent"}, "parent-run", "",
		runtime.WithSecrets([]string{"TOKEN=caller"}))
	caller = runtime.WithEnv(caller, runtime.NewEnv(caller, ir.Step{Name: "call"}))
	child := &ir.DAG{Name: "child", Env: []string{"TOKEN=${TOKEN}", "AUTH=bearer-${TOKEN}"}}
	given := []string{"TOKEN=given"}
	ctx := runtime.NewContext(caller, child, "child-run", "", runtime.WithEnvVars(given...))

	got, err := runtime.ResolveString(withDeclaredValues(ctx, nil, given, nil), "${AUTH}", cmnvalue.ExecutorConfigField("ssh"))
	require.NoError(t, err)
	require.Equal(t, "bearer-given", got)
}

// A value of the caller that refers to a name of the child, and an env entry
// that reads its own name, keep the backslash that they hold as text.
func TestWithDeclaredValuesKeepsEscapes(t *testing.T) {
	t.Parallel()

	caller := runtime.NewContext(context.Background(), &ir.DAG{Name: "parent"}, "parent-run", "")
	env := runtime.NewEnv(caller, ir.Step{Name: "call"})
	env.Scope = env.Scope.WithStepOutputs(map[string]string{
		"SCRIPT": `echo \$x ${REGION}`, "REGION": "us", "OWN": "caller",
	}, "login")
	caller = runtime.WithEnv(caller, env)
	// The span marks the entries as resolved by the load.
	child := &ir.DAG{Name: "child", Env: []string{"REGION=eu", `OWN=echo \$y ${OWN}`}, RootEnvSpan: ir.EnvSpan{End: 2}}
	ctx := withDeclaredValues(runtime.NewContext(caller, child, "child-run", ""), nil, nil, nil)

	values := runtime.GetEnv(ctx).Scope.ToMap()
	require.Equal(t, `echo \$x us`, values["SCRIPT"])
	require.Equal(t, `echo \$y caller`, values["OWN"])
}

// An env entry of a child run that takes over an output of its caller which was
// restored masked does not hide that from the field that reads the entry.
func TestWithDeclaredValuesMaskedOutput(t *testing.T) {
	t.Parallel()

	caller := runtime.NewContext(context.Background(), &ir.DAG{Name: "parent"}, "parent-run", "")
	env := runtime.NewEnv(caller, ir.Step{Name: "call"})
	env.Scope = env.Scope.WithStepOutputs(map[string]string{"LOGIN": "*******"}, "login", "LOGIN")
	caller = runtime.WithEnv(caller, env)
	child := &ir.DAG{Name: "child", Env: []string{"LOGIN=${LOGIN}"}}
	ctx := runtime.NewContext(caller, child, "child-run", "")

	ctx = cmnvalue.TrackMaskedReads(withDeclaredValues(ctx, nil, nil, nil))
	_, err := runtime.ResolveString(ctx, "${LOGIN}", cmnvalue.ExecutorConfigField("ssh"))
	require.NoError(t, err)
	require.Error(t, cmnvalue.MaskedRead(ctx))
}
