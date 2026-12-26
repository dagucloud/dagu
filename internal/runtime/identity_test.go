// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	runtimeexec "github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/dagucloud/dagu/v2/internal/runtime/stepmock"
	"github.com/dagucloud/dagu/v2/internal/runtime/transform"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

const (
	identityLifetime = 15 * time.Minute
	identityVault    = "hvs.vault-session"
	identityRoleARN  = "arn:aws:iam::123456789012:role/etl"
)

var (
	awsTarget   = ir.IdentityTarget{Provider: ir.IdentityProviderAWS, AWS: &ir.AWSIdentity{RoleARN: identityRoleARN}}
	azureTarget = ir.IdentityTarget{Provider: ir.IdentityProviderAzure, Azure: &ir.AzureIdentity{TenantID: "tenant", ClientID: "client"}}
	oidcTarget  = ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "https://api.example.com"}
)

// fakeSource mints unsigned tokens for the identities of a step.
type fakeSource struct {
	targets []ir.IdentityTarget
	// cloudLacksKey is that of every token.
	cloudLacksKey bool

	mu       sync.Mutex
	requests []identity.TokenRequest
	tokens   []string
	mintedAt map[string]time.Time
	err      error
	hangs    bool
	// waits is whether a request hangs.
	waits atomic.Bool
}

func newFakeSource(targets ...ir.IdentityTarget) *fakeSource {
	source := &fakeSource{mintedAt: make(map[string]time.Time)}
	for _, target := range targets {
		source.targets = append(source.targets, target.WithDefaults())
	}
	return source
}

// Token returns a token that is longer than what the error of a step quotes of
// its output, as real ones are.
func (s *fakeSource) Token(ctx context.Context, req identity.TokenRequest) (*identity.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hangs {
		s.mu.Unlock()
		s.waits.Store(true)
		<-ctx.Done()
		s.mu.Lock()
		return nil, ctx.Err()
	}
	if s.err != nil {
		return nil, s.err
	}
	i := slices.IndexFunc(s.targets, func(target ir.IdentityTarget) bool { return string(target.Provider) == req.Provider })
	s.requests = append(s.requests, req)
	id := fmt.Sprintf("jti-%d", len(s.requests))
	payload, _ := json.Marshal(map[string]string{"jti": id, "dag": "dag:team/etl", "run_id": "run-1", "labels": strings.Repeat(id, 200)})
	signature := sha512.Sum512(payload)
	value := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." +
		base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(signature[:])
	s.tokens = append(s.tokens, value)
	s.mintedAt[value] = time.Now()
	return &identity.Token{
		Value: value, Lifetime: identityLifetime, ID: id, Issuer: "https://dagu.example.com",
		Subject: "server:default:team/etl", Audience: s.targets[i].Audience, Target: s.targets[i], CloudLacksKey: s.cloudLacksKey,
	}, nil
}

func (s *fakeSource) minted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.tokens)
}

// left returns how long value is still good.
func (s *fakeSource) left(value string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return identityLifetime - time.Since(s.mintedAt[value])
}

func (s *fakeSource) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

// hang makes every request wait until its caller gives up.
func (s *fakeSource) hang(hangs bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hangs = hangs
}

// identities returns the key identity of a step for the targets of s.
func (s *fakeSource) identities() []ir.Identity {
	var identities []ir.Identity
	for i := range s.targets {
		identities = append(identities, ir.Identity{Target: &s.targets[i]})
	}
	return identities
}

// process is a step's action that runs in the test.
type process struct {
	run            func(ctx context.Context, stdout, stderr io.Writer) error
	stdout, stderr io.Writer
}

func (p *process) SetStdout(out io.Writer)       { p.stdout = out }
func (p *process) SetStderr(out io.Writer)       { p.stderr = out }
func (p *process) Kill(os.Signal) error          { return nil }
func (p *process) Run(ctx context.Context) error { return p.run(ctx, p.stdout, p.stderr) }

// withProcess makes run the action of a step.
func withProcess(t *testing.T, run func(ctx context.Context, stdout, stderr io.Writer) error) stepOption {
	t.Helper()
	executorType := "test-identity-" + t.Name()
	runtimeexec.RegisterExecutor(executorType, func(context.Context, ir.Step) (runtimeexec.Executor, error) {
		return &process{run: run}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })
	return withExecutorType(executorType)
}

// identityPlan returns the plan of a step with the identities of source.
func identityPlan(t *testing.T, r testHelper, source *fakeSource, opts ...stepOption) planHelper {
	t.Helper()
	step := newStep("load", opts...)
	step.Identities = source.identities()
	plan := r.newPlan(t, step)
	plan.steps = []ir.Step{step}
	plan.contextOpts = []runtime.ContextOption{runtime.WithIdentitySource(source)}
	return plan
}

// env returns the variables of the process that ctx is for.
func env(ctx context.Context) map[string]string {
	vars := make(map[string]string)
	for _, entry := range runtime.AllEnvs(ctx) {
		name, value, _ := strings.Cut(entry, "=")
		vars[name] = value
	}
	return vars
}

// useTempDir makes the test's own directory the parent of each attempt's
// directory, and returns a function that lists what is left there.
func useTempDir(t *testing.T) func() []string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, dir)
	}
	return func() []string {
		left, err := filepath.Glob(filepath.Join(dir, "dagu-identity-*"))
		require.NoError(t, err)
		return left
	}
}

// The process gets the files and variables of each identity, and none of the
// credentials that the run's environment holds.
func TestIdentityFilesAndEnv(t *testing.T) {
	left := useTempDir(t)
	source := newFakeSource(awsTarget, azureTarget, oidcTarget)
	var vars map[string]string
	r := setupRunner(t)
	plan := identityPlan(t, r, source, withProcess(t, func(ctx context.Context, _, _ io.Writer) error {
		vars = env(ctx)
		tokens := source.minted()
		for i, name := range []string{"AWS_WEB_IDENTITY_TOKEN_FILE", "AZURE_FEDERATED_TOKEN_FILE", "DAG_RUN_IDENTITY_TOKEN_FILE"} {
			content, err := os.ReadFile(vars[name])
			assert.NoError(t, err)
			assert.Equal(t, tokens[i], string(content), name)
		}
		if goruntime.GOOS == "windows" {
			return nil
		}
		return filepath.WalkDir(left()[0], func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			assert.Zero(t, info.Mode().Perm()&0o077, path)
			return err
		})
	}))
	plan.contextOpts = append(plan.contextOpts, runtime.WithEnvVars("AWS_ACCESS_KEY_ID=other", "AZURE_CLIENT_SECRET=other", "KEPT=kept"))
	node := plan.assertRun(t, ir.Succeeded).nodeByName(t, "load")

	assert.Equal(t, identityRoleARN, vars["AWS_ROLE_ARN"])
	assert.Equal(t, "dagu-team.etl-run-1", vars["AWS_ROLE_SESSION_NAME"])
	assert.NotContains(t, vars, "AZURE_CLIENT_SECRET")
	assert.NotContains(t, vars, "AWS_ACCESS_KEY_ID")
	assert.Equal(t, "kept", vars["KEPT"])
	assert.True(t, strings.HasPrefix(vars["AZURE_CONFIG_DIR"], filepath.Join(filepath.Dir(filepath.Dir(vars["AZURE_FEDERATED_TOKEN_FILE"])), "config")))
	assert.Equal(t, []ir.NodeIdentity{
		{Provider: "aws", Target: identityRoleARN, Subject: "server:default:team/etl", TokenID: "jti-1", Tokens: 1},
		{Provider: "azure", Target: "tenant/client", Subject: "server:default:team/etl", TokenID: "jti-2", Tokens: 1},
		{Provider: "oidc", Target: "https://api.example.com", Subject: "server:default:team/etl", TokenID: "jti-3", Tokens: 1},
	}, node.State().Identities)
	assert.Equal(t, identity.TokenRequest{Provider: "aws", Step: "load"}, source.requests[0])
	assert.Empty(t, left())
}

// A command gets the empty variables that stop a tool from finding other
// credentials as empty, not as missing.
func TestIdentityEmptyEnv(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("Windows has no empty variables")
	}
	r := setupRunner(t)
	source := newFakeSource(ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: &ir.GCPIdentity{
		PoolProvider: "projects/1/locations/global/workloadIdentityPools/pool/providers/dagu",
	}})
	plan := identityPlan(t, r, source, withScript(`echo "[${CLOUDSDK_AUTH_ACCESS_TOKEN_FILE-missing}]"`))
	node := plan.assertRun(t, ir.Succeeded).nodeByName(t, "load")

	assert.Equal(t, "[]\n", readLog(t, node.GetStdout()))
}

// The directory and the Vault token end with the attempt, however it ends.
func TestIdentityEndsWithAttempt(t *testing.T) {
	left := useTempDir(t)
	block := func(ctx context.Context, _, _ io.Writer) error {
		<-ctx.Done()
		return ctx.Err()
	}
	for _, tc := range []struct {
		name    string
		run     func(ctx context.Context, stdout, stderr io.Writer) error
		opts    []stepOption
		cancel  bool
		status  ir.Status
		explain bool
	}{
		{name: "Success", status: ir.Succeeded, run: func(context.Context, io.Writer, io.Writer) error { return nil }},
		{name: "Failure", status: ir.Failed, explain: true, run: func(context.Context, io.Writer, io.Writer) error { return errors.New("denied") }},
		// The timeout covers the Vault login too, which is slow on a busy host.
		{name: "Timeout", status: ir.Failed, explain: true, run: block, opts: []stepOption{withStepTimeout(2 * time.Second)}},
		{name: "Cancel", status: ir.Aborted, cancel: true, run: func(context.Context, io.Writer, io.Writer) error {
			time.Sleep(300 * time.Millisecond)
			return errors.New("killed")
		}},
		{name: "Panic", status: ir.Failed, run: func(context.Context, io.Writer, io.Writer) error { panic("bug") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vault := newFakeVault(t, true)
			r := setupRunner(t)
			source := newFakeSource(awsTarget, vault.target())
			started := make(chan struct{})
			plan := identityPlan(t, r, source, append(tc.opts, withProcess(t, func(ctx context.Context, stdout, stderr io.Writer) error {
				close(started)
				assert.Len(t, left(), 1)
				assert.Equal(t, identityVault, env(ctx)["VAULT_TOKEN"])
				assert.FileExists(t, env(ctx)["VAULT_CACERT"])
				assert.NotEqual(t, vault.caCert, env(ctx)["VAULT_CACERT"], "a container has only the attempt's files")
				return tc.run(ctx, stdout, stderr)
			}))...)
			if tc.cancel {
				go func() {
					select {
					case <-started:
						plan.cancel(t)
					case <-t.Context().Done():
					}
				}()
			}
			result := plan.assertRun(t, tc.status)

			select {
			case <-started:
			default:
				t.Error("the process did not start")
			}
			assert.Empty(t, left())
			assert.Equal(t, 1, vault.revoked())
			stderr := readLog(t, result.nodeByName(t, "load").GetStderr())
			if !tc.explain {
				assert.NotContains(t, stderr, "identity:")
				return
			}
			assert.Contains(t, stderr, "identity: aws "+identityRoleARN+
				" got a token with iss=https://dagu.example.com sub=server:default:team/etl aud=sts.amazonaws.com. If it was refused: The trust policy of")
			assert.Contains(t, stderr, "identity: vault "+vault.URL+"/jwt/etl ")
		})
	}
}

// The log of a failed step says that Dagu Cloud lacked the key of a token, except
// for a target that holds the keys itself.
func TestIdentityExplainsMissingKey(t *testing.T) {
	useTempDir(t)
	google := ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: &ir.GCPIdentity{
		PoolProvider: "projects/1/locations/global/workloadIdentityPools/pool/providers/dagu",
	}}
	source := newFakeSource(awsTarget, google, oidcTarget)
	source.cloudLacksKey = true
	r := setupRunner(t)
	plan := identityPlan(t, r, source, withProcess(t, func(context.Context, io.Writer, io.Writer) error { return errors.New("denied") }))
	stderr := readLog(t, plan.assertRun(t, ir.Failed).nodeByName(t, "load").GetStderr())

	const missing = "Dagu Cloud did not have the key that signed this token, so %s could not check it."
	assert.Contains(t, stderr, fmt.Sprintf(missing, "aws"))
	assert.Contains(t, stderr, fmt.Sprintf(missing, "oidc"))
	assert.NotContains(t, stderr, fmt.Sprintf(missing, "gcp"))
}

// A step whose credentials cannot be had fails before its process, and leaves
// nothing behind.
func TestIdentityStartFails(t *testing.T) {
	left := useTempDir(t)
	refused := newFakeVault(t, false)
	otherAWS := newFakeSource(awsTarget, awsTarget)
	noAnswer := newFakeSource(awsTarget)
	noAnswer.fail(errors.New("the coordinator does not answer"))
	for _, tc := range []struct {
		name     string
		source   *fakeSource
		noSource bool
		want     string
		log      string
	}{
		{name: "NoSource", source: newFakeSource(awsTarget), noSource: true, want: "no signer is configured"},
		{name: "SourceError", source: noAnswer, want: "get a token of the identity aws: the coordinator does not answer"},
		{name: "TwoOfOneProvider", source: otherAWS, want: "both have the provider aws"},
		{name: "VaultRefuses", source: newFakeSource(refused.target()), want: "error validating token: invalid subject", log: "sub=server:default:team/etl"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := setupRunner(t)
			plan := identityPlan(t, r, tc.source, withProcess(t, func(context.Context, io.Writer, io.Writer) error {
				t.Error("the process ran")
				return nil
			}))
			if tc.noSource {
				plan.contextOpts = nil
			}
			node := plan.assertRun(t, ir.Failed).nodeByName(t, "load")

			require.Error(t, node.State().Error)
			assert.Contains(t, node.State().Error.Error(), tc.want)
			if tc.log != "" {
				assert.Contains(t, readLog(t, node.GetStderr()), tc.log)
			}
			for _, token := range tc.source.minted() {
				assert.NotContains(t, node.State().Error.Error(), token)
			}
			assert.Empty(t, left())
		})
	}
}

// A retry gets new tokens in a new directory.
func TestIdentityRetry(t *testing.T) {
	left := useTempDir(t)
	source := newFakeSource(awsTarget)
	var files, contents []string
	r := setupRunner(t)
	plan := identityPlan(t, r, source, withRetryPolicy(1, 0), withProcess(t, func(ctx context.Context, _, _ io.Writer) error {
		file := env(ctx)["AWS_WEB_IDENTITY_TOKEN_FILE"]
		content, err := os.ReadFile(file)
		files, contents = append(files, file), append(contents, string(content))
		if len(files) == 1 {
			err = errors.New("denied")
		}
		return err
	}))
	node := plan.assertRun(t, ir.Succeeded).nodeByName(t, "load")

	require.Len(t, files, 2)
	assert.NotEqual(t, files[0], files[1])
	assert.Equal(t, source.minted(), contents)
	assert.Equal(t, 1, source.requests[1].StepRetry)
	assert.Equal(t, "jti-2", node.State().Identities[0].TokenID)
	assert.Equal(t, 1, node.State().Identities[0].Tokens)
	assert.Empty(t, left())
}

// An attempt that gets no credentials leaves nothing of an earlier one: not its
// outputs, and not its process as the one to stop.
func TestIdentityLaterAttemptFails(t *testing.T) {
	useTempDir(t)
	declared := func(step *ir.Step) { step.Outputs = []ir.StepOutputDeclaration{{Name: "rows"}} }
	t.Run("Outputs", func(t *testing.T) {
		source := newFakeSource(awsTarget)
		r := setupRunner(t)
		plan := identityPlan(t, r, source, declared, withRepeatPolicy(true, time.Millisecond), withProcess(t, func(ctx context.Context, _, _ io.Writer) error {
			source.fail(errors.New("the server is down"))
			return os.WriteFile(env(ctx)["DAGU_OUTPUT_FILE"], []byte("rows=7\n"), 0o600)
		}))
		node := plan.assertRun(t, ir.Failed).nodeByName(t, "load")

		assert.ErrorContains(t, node.State().Error, "the server is down")
		assert.Nil(t, node.State().StepOutputsValue)
	})
	t.Run("Stop", func(t *testing.T) {
		source := newFakeSource(awsTarget)
		r := setupRunner(t)
		plan := identityPlan(t, r, source, withRetryPolicy(1, 0), withProcess(t, func(context.Context, io.Writer, io.Writer) error {
			source.hang(true)
			return errors.New("denied")
		}))
		go func() {
			for !source.waits.Load() && t.Context().Err() == nil {
				time.Sleep(time.Millisecond)
			}
			plan.signal(syscall.SIGTERM)
		}()
		started := time.Now()
		plan.assertRun(t, ir.Aborted)
		assert.Less(t, time.Since(started), 10*time.Second)
	})
}

// A step that cannot make its directory in that of the DAG's container leaves
// the other steps of the container their files.
func TestIdentitySharedDirKept(t *testing.T) {
	if goruntime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("the mode of a directory does not stop this user")
	}
	useTempDir(t)
	dir, err := runtime.NewIdentityDir()
	require.NoError(t, err)
	login := filepath.Join(dir.ConfigPath(), "login")
	require.NoError(t, os.WriteFile(login, nil, 0o600))
	require.NoError(t, os.Chmod(dir.Path(), 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir.Path(), 0o700) })

	source := newFakeSource(awsTarget)
	step := newStep("load", withExecutorType("docker"))
	step.Identities = source.identities()
	node := runtime.NewNode(step, runtime.NodeState{})
	ctx := runtime.NewContext(t.Context(), &ir.DAG{Name: "etl", Container: &ir.Container{Image: "etl"}, Steps: []ir.Step{step}},
		"run-1", "dag.log", runtime.WithIdentitySource(source))
	require.NoError(t, node.Prepare(ctx, t.TempDir(), "run-1"))
	require.ErrorContains(t, runtime.NewStepExecutor().Execute(runtime.WithIdentityDir(ctx, dir), node), "create the directory of an identity")
	require.NoError(t, node.Teardown())
	assert.FileExists(t, login)
}

// A step whose action a mock replaces needs no credentials.
func TestIdentityMockedStep(t *testing.T) {
	r := setupRunner(t, withStepMocks(map[string]stepmock.Step{"load": {}}))
	source := newFakeSource(awsTarget)
	plan := identityPlan(t, r, source, withCommand("false"))
	plan.contextOpts = nil
	plan.assertRun(t, ir.Succeeded)
	assert.Empty(t, source.minted())
}

// statusText returns the record of node in the status of its run.
func statusText(t *testing.T, node *runtime.Node) string {
	t.Helper()
	status, err := json.Marshal(ir.NewStatusBuilder(&ir.DAG{Name: "etl"}).Create("run-1", ir.Succeeded, 1, time.Now(),
		transform.WithNodes([]runtime.NodeData{node.NodeData()})))
	require.NoError(t, err)
	return string(status)
}

// assertNoToken fails when text holds one of tokens, or a part of one that
// tells more than its header.
func assertNoToken(t *testing.T, text string, tokens ...string) {
	t.Helper()
	const part = 32
	for _, token := range tokens {
		for i := 0; i == 0 || i+part <= len(token); i++ {
			if strings.Contains(text, token[i:min(i+part, len(token))]) {
				t.Errorf("the text holds a token from its byte %d on: %s", i, text)
				return
			}
		}
	}
}

// No token reaches the log, the output, the error, or the status of a step,
// whichever way the step uses it.
func TestIdentityTokensMasked(t *testing.T) {
	useTempDir(t)
	vault := newFakeVault(t, true)
	source := newFakeSource(awsTarget, vault.target())
	r := setupRunner(t)
	plan := identityPlan(t, r, source, func(step *ir.Step) {
		// The resolved fields hold the token, and become part of the status.
		step.ExecutorConfig.Config = map[string]any{"token": "${VAULT_TOKEN}"}
		step.Stdin = "/tmp/${VAULT_TOKEN}"
		step.Output = "RESULT"
	}, withProcess(t, func(ctx context.Context, stdout, stderr io.Writer) error {
		content, err := os.ReadFile(env(ctx)["AWS_WEB_IDENTITY_TOKEN_FILE"])
		assert.NoError(t, err)
		_, _ = fmt.Fprintf(stdout, "%s %s\n", content, env(ctx)["VAULT_TOKEN"])
		_, _ = fmt.Fprintf(stderr, "%s\n", content)
		return fmt.Errorf("refused %s and %s", content, env(ctx)["VAULT_TOKEN"])
	}))
	result := plan.assertRun(t, ir.Failed)
	node := result.nodeByName(t, "load")

	status := statusText(t, node)
	assert.Contains(t, status, "refused *******")
	assert.Contains(t, readLog(t, node.GetStdout()), "*******")
	for _, text := range []string{status, result.Error.Error(), readLog(t, node.GetStdout()), readLog(t, node.GetStderr())} {
		assertNoToken(t, text, append(source.minted(), identityVault)...)
	}
}

// Each way to publish an output of a step masks a token in it.
func TestIdentityOutputsMasked(t *testing.T) {
	useTempDir(t)
	vault := newFakeVault(t, true)
	for _, tc := range []struct {
		name string
		step stepOption
		file bool
	}{
		{name: "Declared", file: true, step: func(step *ir.Step) {
			step.Outputs = []ir.StepOutputDeclaration{{Name: "aws"}, {Name: "vault"}}
		}},
		{name: "Literal", step: func(step *ir.Step) {
			step.StructuredOutput = map[string]ir.StepOutputEntry{"vault": {HasValue: true, Value: "${VAULT_TOKEN}"}}
		}},
		{name: "StdoutField", step: func(step *ir.Step) {
			step.StdoutOutputs = &ir.StepOutputsConfig{Fields: map[string]ir.StepOutputEntry{
				"aws":   {From: ir.StepOutputSourceStdout},
				"vault": {HasValue: true, Value: "${VAULT_TOKEN}"},
			}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := newFakeSource(awsTarget, vault.target())
			r := setupRunner(t)
			plan := identityPlan(t, r, source, tc.step, withProcess(t, func(ctx context.Context, stdout, _ io.Writer) error {
				content, err := os.ReadFile(env(ctx)["AWS_WEB_IDENTITY_TOKEN_FILE"])
				assert.NoError(t, err)
				_, _ = fmt.Fprintf(stdout, "%s\n", content)
				if !tc.file {
					return nil
				}
				return os.WriteFile(env(ctx)["DAGU_OUTPUT_FILE"], fmt.Appendf(nil, "aws=%s\nvault=%s\n", content, env(ctx)["VAULT_TOKEN"]), 0o600)
			}))
			node := plan.assertRun(t, ir.Succeeded).nodeByName(t, "load")

			require.NotNil(t, node.State().StepOutputsValue)
			assert.Contains(t, *node.State().StepOutputsValue, `"vault":"*******"`)
			assertNoToken(t, statusText(t, node), append(source.minted(), identityVault)...)
		})
	}
}

// The error of a step quotes only the end of its standard error, which cuts a
// token that the step prints there.
func TestIdentityTokenCut(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the script is for a POSIX shell")
	}
	useTempDir(t)
	source := newFakeSource(awsTarget)
	r := setupRunner(t)
	plan := identityPlan(t, r, source, withScript(`cat "$AWS_WEB_IDENTITY_TOKEN_FILE" >&2; echo " AccessDenied" >&2; exit 1`))
	result := plan.assertRun(t, ir.Failed)
	node := result.nodeByName(t, "load")

	assert.Contains(t, node.State().Error.Error(), "AccessDenied")
	for _, text := range []string{statusText(t, node), result.Error.Error(), readLog(t, node.GetStderr())} {
		assertNoToken(t, text, source.minted()...)
	}
}

// Without its signature a token is only claims, so the signature is masked
// also where a tool prints it without the rest.
func TestIdentitySignatureMasked(t *testing.T) {
	useTempDir(t)
	source := newFakeSource(awsTarget)
	r := setupRunner(t)
	plan := identityPlan(t, r, source, withProcess(t, func(_ context.Context, stdout, _ io.Writer) error {
		token := source.minted()[0]
		_, err := fmt.Fprintf(stdout, "signature %s\n", token[strings.LastIndex(token, ".")+1:])
		return err
	}))
	node := plan.assertRun(t, ir.Succeeded).nodeByName(t, "load")
	assert.Equal(t, "signature *******\n", readLog(t, node.GetStdout()))
}

// Executors write what they run, and why it failed, to Dagu's own log.
func TestIdentityLogMasked(t *testing.T) {
	useTempDir(t)
	source := newFakeSource(awsTarget)
	step := newStep("load", withProcess(t, func(ctx context.Context, _, _ io.Writer) error {
		token := source.minted()[0]
		logger.Debug(ctx, "Running", slog.Any("cmd", []string{"curl", "-H", "Authorization: Bearer " + token}))
		logger.Error(ctx, "Failed", slog.Any("error", fmt.Errorf("exec %q: not found", "curl "+token)))
		return nil
	}))
	step.Identities = source.identities()
	var log bytes.Buffer
	ctx := logger.WithLogger(t.Context(), logger.NewLogger(logger.WithDebug(), logger.WithQuiet(), logger.WithWriter(&log)))
	ctx = runtime.NewContext(ctx, &ir.DAG{Name: "etl", Steps: []ir.Step{step}}, "run-1", "dag.log", runtime.WithIdentitySource(source))
	node := runtime.NewNode(step, runtime.NodeState{})
	require.NoError(t, node.Prepare(ctx, t.TempDir(), "run-1"))
	require.NoError(t, runtime.NewStepExecutor().Execute(ctx, node))
	require.NoError(t, node.Teardown())

	assert.Contains(t, log.String(), "Bearer *******")
	assertNoToken(t, log.String(), source.minted()...)
}

// Only a container in which a step uses an identity gets the files of one.
func TestDAGContainerNeedsIdentity(t *testing.T) {
	own := []ir.Identity{{Target: &awsTarget}}
	inContainer := ir.Step{ExecutorConfig: ir.ExecutorConfig{Type: "docker"}}
	onHost := ir.Step{ExecutorConfig: ir.ExecutorConfig{Type: "command"}}
	with := func(step ir.Step, change func(*ir.Step)) ir.Step {
		change(&step)
		return step
	}
	uses := func(step *ir.Step) { step.Identities = own }
	inherits := func(step *ir.Step) { step.InheritsIdentity = true }
	for _, tc := range []struct {
		name string
		dag  ir.DAG
		want bool
	}{
		{name: "Step", dag: ir.DAG{Steps: []ir.Step{onHost, with(inContainer, uses)}}, want: true},
		{name: "InheritingStep", dag: ir.DAG{Identities: own, Steps: []ir.Step{with(inContainer, inherits)}}, want: true},
		{name: "Agent", dag: ir.DAG{Steps: []ir.Step{with(ir.Step{ExecutorConfig: ir.ExecutorConfig{Type: "harness"}}, uses)}}, want: true},
		{name: "Handler", dag: ir.DAG{Steps: []ir.Step{inContainer}, HandlerOn: ir.HandlerOn{Exit: new(with(inContainer, uses))}}, want: true},
		{name: "HostStep", dag: ir.DAG{Steps: []ir.Step{inContainer, with(onHost, uses)}}},
		{name: "HostHandler", dag: ir.DAG{Steps: []ir.Step{inContainer}, HandlerOn: ir.HandlerOn{Exit: new(with(onHost, uses))}}},
		{name: "StepsOptOut", dag: ir.DAG{Identities: own, Steps: []ir.Step{inContainer}}},
		{name: "OnlySecrets", dag: ir.DAG{Secrets: []secretref.Ref{{Name: "KEY", Identity: "aws-prod"}}, Steps: []ir.Step{inContainer}}},
		{name: "OwnContainer", dag: ir.DAG{Steps: []ir.Step{with(inContainer, func(step *ir.Step) {
			step.Identities, step.Container = own, &ir.Container{Image: "etl"}
		})}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.dag.Container = &ir.Container{Image: "etl"}
			assert.Equal(t, tc.want, runtime.DAGContainerNeedsIdentity(&tc.dag))
		})
	}
}

// Over 40 minutes, the file of a step always holds a token that is good for as
// long as the provider's libraries need, and never part of one.
func TestIdentityRefresh(t *testing.T) {
	useTempDir(t)
	for _, tc := range []struct {
		name    string
		target  ir.IdentityTarget
		file    string
		minLeft time.Duration
		minted  int
		// down and up are when the source stops and starts to answer. While it
		// is down, it refuses each request, or hangs.
		down, up time.Duration
		hangs    bool
	}{
		{name: "AWS", target: awsTarget, file: "AWS_WEB_IDENTITY_TOKEN_FILE", minLeft: 5 * time.Minute, minted: 5},
		{name: "Azure", target: azureTarget, file: "AZURE_FEDERATED_TOKEN_FILE", minLeft: 10 * time.Minute, minted: 11},
		{name: "SourceDown", target: awsTarget, file: "AWS_WEB_IDENTITY_TOKEN_FILE", minLeft: 2 * time.Minute, minted: 4, down: time.Minute, up: 12 * time.Minute},
		{name: "SourceHangs", target: awsTarget, file: "AWS_WEB_IDENTITY_TOKEN_FILE", minLeft: 2 * time.Minute, minted: 4, down: time.Minute, up: 12 * time.Minute, hangs: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logDir := t.TempDir()
			source := newFakeSource(tc.target)
			process := withProcess(t, func(ctx context.Context, stdout, _ io.Writer) error {
				for start := time.Now(); time.Since(start) < 40*time.Minute; time.Sleep(17 * time.Second) {
					elapsed := time.Since(start)
					down := elapsed >= tc.down && elapsed < tc.up
					source.hang(down && tc.hangs)
					source.fail(nil)
					if down {
						source.fail(errors.New("the server is down"))
					}
					content, err := os.ReadFile(env(ctx)[tc.file])
					if err != nil {
						return err
					}
					assert.GreaterOrEqual(t, source.left(string(content)), tc.minLeft)
					_, _ = fmt.Fprintf(stdout, "%s\n", content)
				}
				return nil
			})
			synctest.Test(t, func(t *testing.T) {
				step := newStep("load", process)
				step.Identities = source.identities()
				node := runtime.NewNode(step, runtime.NodeState{})
				ctx := runtime.NewContext(t.Context(), &ir.DAG{Name: "etl", Steps: []ir.Step{step}}, "run-1", "dag.log",
					runtime.WithIdentitySource(source))
				require.NoError(t, node.Prepare(ctx, logDir, "run-1"))
				require.NoError(t, runtime.NewStepExecutor().Execute(ctx, node))
				require.NoError(t, node.Teardown())

				assert.Len(t, source.minted(), tc.minted)
				assert.Equal(t, tc.minted, node.State().Identities[0].Tokens)
				assert.Equal(t, "jti-1", node.State().Identities[0].TokenID)
				output := readLog(t, node.GetStdout())
				for _, token := range source.minted() {
					assert.NotContains(t, output, token)
				}
			})
		})
	}
}

// fakeVault answers a login by JWT and the revocation of its token.
type fakeVault struct {
	*httptest.Server
	caCert string

	mu      sync.Mutex
	revokes int
}

func newFakeVault(t *testing.T, accepts bool) *fakeVault {
	t.Helper()
	vault := &fakeVault{caCert: filepath.Join(t.TempDir(), "ca.pem")}
	vault.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/auth/jwt/login" && accepts:
			_, _ = io.WriteString(w, `{"auth": {"client_token": "`+identityVault+`", "lease_duration": 900}}`)
		case r.URL.Path == "/v1/auth/jwt/login":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"errors": ["error validating token: invalid subject (sub) claim"]}`)
		case r.URL.Path == "/v1/auth/token/revoke-self" && r.Header.Get("X-Vault-Token") == identityVault:
			vault.mu.Lock()
			vault.revokes++
			vault.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(vault.Close)
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: vault.Certificate().Raw})
	require.NoError(t, os.WriteFile(vault.caCert, certificate, 0o600))
	return vault
}

func (v *fakeVault) target() ir.IdentityTarget {
	return ir.IdentityTarget{
		Provider: ir.IdentityProviderVault, Audience: "vault",
		Vault: &ir.VaultIdentity{Address: v.URL, Role: "etl", CACert: v.caCert},
	}
}

func (v *fakeVault) revoked() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.revokes
}
