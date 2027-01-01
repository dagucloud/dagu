// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package action

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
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

// Git takes a source target as a repository even when it starts with "-", as
// a relative path may. ls-remote refuses such a path and names it, and clone
// fetches it, a tag with the shallow clone and a commit with the full one.
func TestCloneGitSourcePassesTargetAsRepository(t *testing.T) {
	ctx := context.Background()
	repoDir := writeGitActionRepo(t)
	sha, err := gitRevParse(ctx, repoDir)
	require.NoError(t, err)
	workDir := t.TempDir()
	require.NoError(t, fileutil.Rename(repoDir, filepath.Join(workDir, "-action")))
	t.Chdir(workDir)

	_, _, err = resolveGitSourceRef(ctx, "-action", "v1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "-action")

	for _, version := range []string{"v1", sha} {
		bundle, err := cloneGitSource(ctx, "-action", version, resolveOptions{ToolsDir: t.TempDir()})
		require.NoError(t, err)
		assert.Equal(t, sha, bundle.ResolvedRef)

		// Only the full clone, which a commit needs, fetches the branches.
		branches, err := gitOutput(ctx, bundle.RootDir, "branch", "--remotes")
		require.NoError(t, err)
		assert.Equal(t, version == sha, len(branches) > 0)
	}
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

// A source target is a directory or Git URL that does not start with "-". A
// target that a param sets is checked once the run resolves it.
func TestParseConfigRejectsSourceTargetStartingWithDash(t *testing.T) {
	t.Parallel()

	_, err := parseConfig(map[string]any{"ref": "source:-action@v1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `must be a directory or Git URL that does not start with "-"`)

	_, err = parseConfig(map[string]any{"ref": "source:${params.REPO}@v1"})
	require.NoError(t, err)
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
