// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package action

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	_ "github.com/dagucloud/dagu/v3/internal/runtime/builtin/command"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveLocalSourceActionUsesWorkDir(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	actionDir := filepath.Join(workDir, "actions", "notify")
	writeManifestOnly(t, actionDir, "source-action")

	bundle, err := resolveBundle(context.Background(), "source:actions/notify@local", resolveOptions{
		WorkDir: workDir,
	})
	require.NoError(t, err)

	assert.Equal(t, actionDir, bundle.RootDir)
}

func TestGitHubRepoURLForBareActionRef(t *testing.T) {
	t.Parallel()

	repoURL, err := githubRepoURL("acme/dagu-actions-slack")

	require.NoError(t, err)
	assert.Equal(t, "https://github.com/acme/dagu-actions-slack.git", repoURL)
}

func TestGitHubRepoURLForOfficialActionShorthand(t *testing.T) {
	t.Parallel()

	repoURL, err := githubRepoURL("node-script")

	require.NoError(t, err)
	assert.Equal(t, "https://github.com/dagucloud/node-script.git", repoURL)
}

func TestGitHubRepoURLRejectsInvalidTargets(t *testing.T) {
	t.Parallel()

	for _, target := range []string{
		"acme/dagu-actions/slack",
		"acme/../slack",
		"-acme/slack",
		"acme-/slack",
		"acme/slack repo",
		"github.com/acme/slack",
		".hidden",
		"../slack",
	} {
		t.Run(target, func(t *testing.T) {
			_, err := githubRepoURL(target)
			require.Error(t, err)
		})
	}
}

func TestResolveSourceBundleCachesByResolvedSHA(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repoDir := writeGitActionRepo(t)
	sha, err := gitRevParse(ctx, repoDir)
	require.NoError(t, err)

	toolsDir := t.TempDir()
	bundle, err := cloneGitSource(ctx, repoDir, "v1", resolveOptions{
		ToolsDir: toolsDir,
	})
	require.NoError(t, err)

	repoKey := hashRef(gitURL(repoDir))
	assert.Equal(t, filepath.Join(toolsDir, "actions", "source", repoKey, sha), bundle.RootDir)
	assert.Equal(t, sha, bundle.ResolvedRef)
	assert.FileExists(t, filepath.Join(bundle.RootDir, manifestFileName))

	// A pinned commit remains usable when the source repository is unavailable.
	takeGitActionRepoOffline(t, repoDir)
	cached, err := cloneGitSource(ctx, repoDir, sha, resolveOptions{ToolsDir: toolsDir})
	require.NoError(t, err)
	assert.Equal(t, bundle.RootDir, cached.RootDir)
	assert.Equal(t, sha, cached.ResolvedRef)
}

// A version that names a tag runs the commit it resolved to last time when
// the source repository cannot be reached, and follows the tag while it can.
func TestCloneGitSourceUsesLastResolvedCommitOffline(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	repoDir := writeGitActionRepo(t)
	opts := resolveOptions{ToolsDir: t.TempDir()}
	_, err := cloneGitSource(ctx, repoDir, "v1", opts)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("moved\n"), 0o600))
	commitGitActionRepo(t, repoDir, "move v1")
	require.NoError(t, runGit(ctx, repoDir, "tag", "--force", "v1"))
	moved, err := gitRevParse(ctx, repoDir)
	require.NoError(t, err)

	online, err := cloneGitSource(ctx, repoDir, "v1", opts)
	require.NoError(t, err)
	assert.Equal(t, moved, online.ResolvedRef)
	assert.False(t, online.Offline)

	takeGitActionRepoOffline(t, repoDir)
	offline, err := cloneGitSource(ctx, repoDir, "v1", opts)
	require.NoError(t, err)
	assert.Equal(t, online.RootDir, offline.RootDir)
	assert.Equal(t, moved, offline.ResolvedRef)
	assert.True(t, offline.Offline)
}

func TestResolvePackagePrefixRejectsTraversal(t *testing.T) {
	t.Parallel()

	_, err := resolveBundle(context.Background(), "pkg:../bad@1.0.0", resolveOptions{
		ToolsDir: t.TempDir(),
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "owner/repo@version")
}

func TestValidateGitRefRejectsUnsafeRefs(t *testing.T) {
	t.Parallel()

	for _, ref := range []string{
		"",
		"-main",
		"feature/../main",
		"feature//main",
		"feature.lock/main",
		"main.lock",
		"main with space",
		"main~1",
		"main@{1}",
	} {
		t.Run(ref, func(t *testing.T) {
			require.Error(t, validateGitRef(ref))
		})
	}

	require.NoError(t, validateGitRef("v1.2.3"))
	require.NoError(t, validateGitRef("release/v1"))
}

func TestParseConfigRejectsUnsafeRefs(t *testing.T) {
	t.Parallel()

	for _, ref := range []string{
		"source:github.com/acme/action",
		"source:github.com/acme/action@-main",
		"acme/action@feature/../main",
		"pkg:acme/action@v1",
	} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()

			_, err := parseConfig(map[string]any{"ref": ref})
			require.Error(t, err)
		})
	}

	cfg, err := parseConfig(map[string]any{"ref": "source:./actions/notify@local"})
	require.NoError(t, err)
	assert.Equal(t, "source:./actions/notify@local", cfg.Ref)
}

func TestLoadManifestAcceptsDAG(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeManifestOnly(t, dir, "source-action")

	m, err := loadManifest(dir)

	require.NoError(t, err)
	assert.Equal(t, "source-action", m.Name)
	assert.Equal(t, "workflow.yaml", m.DAG)

	// Some Windows editors start a UTF-8 file with a byte order mark.
	path := filepath.Join(dir, manifestFileName)
	data, err := fileutil.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, append([]byte("\ufeff"), data...), 0o600))

	marked, err := loadManifest(dir)

	require.NoError(t, err)
	assert.Equal(t, m, marked)
}

func TestLoadManifestRejectsMissingDAG(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, manifestFileName), []byte(`apiVersion: v1alpha1
name: bad-action
`), 0o600))

	_, err := loadManifest(dir)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "action dag is required")
}

func TestLoadManifestRejectsUnsupportedFields(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, manifestFileName), []byte(`apiVersion: v1alpha1
name: bad-action
dag: workflow.yaml
entrypoint: main.ts
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(`name: child
steps:
  - run: echo ok
`), 0o600))

	_, err := loadManifest(dir)

	require.Error(t, err)
	assert.Contains(t, err.Error(), `action manifest field "entrypoint" is not supported`)
}

func TestLoadManifestRejectsUnsupportedAPIVersion(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, manifestFileName), []byte(`apiVersion: dagu.dev/v2
name: bad-action
dag: workflow.yaml
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(`name: child
steps:
  - run: echo ok
`), 0o600))

	_, err := loadManifest(dir)

	require.Error(t, err)
	assert.Contains(t, err.Error(), `apiVersion must be "v1alpha1"`)
}

func TestValidateActionDAGRejectsExplicitWorkingDir(t *testing.T) {
	t.Parallel()

	err := validateActionDAG(&ir.DAG{
		Name:               "child",
		WorkingDir:         "/tmp/source",
		WorkingDirExplicit: true,
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "must not set working_dir")
}

func TestWriteJSONOutputValidatesDeclaredOutputs(t *testing.T) {
	t.Parallel()

	exec := &Executor{stdout: &bytes.Buffer{}}
	m := &manifest{
		Outputs: map[string]any{
			"type":     "object",
			"required": []any{"ok"},
			"properties": map[string]any{
				"ok": map[string]any{"type": "boolean"},
			},
		},
	}

	err := exec.writeJSONOutput(map[string]any{}, m)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "action output does not match outputs schema")
}

func TestActionOutputsFromRunStatusPrefersTypedOutputs(t *testing.T) {
	t.Parallel()

	outputs := actionOutputsFromRunStatus(&ir.RunStatus{
		Outputs: map[string]string{
			"messageId": "legacy-msg",
			"status":    "legacy",
		},
		OutputValues: map[string]any{
			"messageId": "msg-123",
			"accepted":  true,
		},
	})

	assert.Equal(t, map[string]any{
		"messageId": "msg-123",
		"accepted":  true,
	}, outputs)
}

func TestActionGetOutputsReturnsCopy(t *testing.T) {
	t.Parallel()

	exec := &Executor{}
	exec.setOutputs(map[string]any{"messageId": "msg-123"})

	got := exec.GetOutputs()
	got["messageId"] = "changed"

	assert.Equal(t, map[string]any{"messageId": "msg-123"}, exec.GetOutputs())
}

func writeGitActionRepo(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	require.NoError(t, runGit(ctx, dir, "init"))
	writeManifestOnly(t, dir, "git-action")
	commitGitActionRepo(t, dir, "initial action")
	require.NoError(t, runGit(ctx, dir, "tag", "v1"))
	return dir
}

func commitGitActionRepo(t *testing.T, dir, message string) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, runGit(ctx, dir, "add", "."))
	require.NoError(t, runGit(ctx, dir,
		"-c", "user.name=Dagu Test",
		"-c", "user.email=dagu-test@example.com",
		"commit", "-m", message,
	))
}

// takeGitActionRepoOffline makes the repository unreachable to git, as a
// remote is when the network is down.
func takeGitActionRepoOffline(t *testing.T, dir string) {
	t.Helper()
	require.NoError(t, fileutil.Rename(filepath.Join(dir, ".git"), filepath.Join(dir, ".git-offline")))
}

// An action step whose child run failed unsettled, or was rejected by a
// person, fails unsettled itself: running the action step again would run
// that child again.
func TestActionStepUnsettledChildFailsUnsettled(t *testing.T) {
	t.Parallel()

	failed := errors.New("action step failed")
	for name, tc := range map[string]struct {
		result    ir.RunStatus
		runnerErr error
		wantMark  bool
	}{
		"unsettled child": {
			result:    ir.RunStatus{Status: ir.Failed, Unsettled: true},
			runnerErr: failed,
			wantMark:  true,
		},
		// The distributed runner returns the rejected status and no error.
		"rejected child": {
			result:   ir.RunStatus{DAGRunID: "rejected-run", Status: ir.Rejected},
			wantMark: true,
		},
		"rejected child with error": {
			result:    ir.RunStatus{Status: ir.Rejected},
			runnerErr: failed,
			wantMark:  true,
		},
		"settled failed child": {
			result:    ir.RunStatus{Status: ir.Failed},
			runnerErr: failed,
		},
		"succeeded child": {
			result: ir.RunStatus{Status: ir.Succeeded},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, invalidOutput := range []bool{false, true} {
				testName := "valid outputs"
				if invalidOutput {
					testName = "invalid outputs"
				}
				t.Run(testName, func(t *testing.T) {
					actionDir := t.TempDir()
					writeManifestOnly(t, actionDir, "unsettled-action")
					if invalidOutput {
						path := filepath.Join(actionDir, manifestFileName)
						data, err := os.ReadFile(path)
						require.NoError(t, err)
						// The child returns no output, so validation fails after the child ran.
						require.NoError(t, os.WriteFile(path, append(data, []byte("outputs:\n  type: object\n  required: [mustExist]\n")...), 0o600))
					}
					runner := &fixedSubWorkflowRunner{result: tc.result, err: tc.runnerErr}
					ctx := runtime.NewContext(
						runtimeexec.WithSubWorkflowRunner(context.Background(), runner),
						&ir.DAG{Name: "root"}, "root-run", "",
						runtime.WithRootDAGRun(ir.NewDAGRunRef("root", "root-run")),
					)
					exec, err := newAction(ctx, ir.Step{
						Name:           "publish",
						ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeAction, Config: map[string]any{"ref": "source:" + actionDir + "@local"}},
					})
					require.NoError(t, err)
					exec.(*Executor).stdout = &bytes.Buffer{}
					exec.(*Executor).stderr = &bytes.Buffer{}

					got := exec.Run(ctx)
					switch {
					case invalidOutput:
						require.ErrorContains(t, got, "action output does not match outputs schema")
					case tc.runnerErr != nil:
						require.ErrorIs(t, got, tc.runnerErr)
					case tc.result.Status == ir.Rejected:
						require.ErrorContains(t, got, "rejected")
					default:
						require.NoError(t, got)
					}
					assert.Equal(t, tc.wantMark, runtimeexec.IsUnsettled(got))
				})
			}
		})
	}
}

type fixedSubWorkflowRunner struct {
	result ir.RunStatus
	err    error
}

func (r *fixedSubWorkflowRunner) ShouldRun(context.Context, runtimeexec.SubWorkflowRequest) bool {
	return true
}

func (r *fixedSubWorkflowRunner) Run(context.Context, runtimeexec.SubWorkflowRequest) (*ir.RunStatus, error) {
	result := r.result
	return &result, r.err
}

func (r *fixedSubWorkflowRunner) Retry(context.Context, runtimeexec.SubWorkflowRetryRequest) (*ir.RunStatus, error) {
	result := r.result
	return &result, r.err
}

func (*fixedSubWorkflowRunner) Cancel(context.Context, runtimeexec.SubWorkflowCancelRequest) error {
	return nil
}

func writeManifestOnly(t *testing.T, dir, name string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o750))
	manifest := `apiVersion: v1alpha1
name: ` + name + `
dag: workflow.yaml
inputs:
  type: object
  additionalProperties: true
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, manifestFileName), []byte(manifest), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(`name: source-action-child
steps:
  - run: echo ok
`), 0o600))
}
