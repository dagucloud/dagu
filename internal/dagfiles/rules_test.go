// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagfiles_test

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/dagfiles"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClassifyHidden(t *testing.T) {
	t.Parallel()
	rules, err := dagfiles.New(t.TempDir(), "", "")
	require.NoError(t, err)

	for rel, want := range map[string]dagfiles.Class{
		".env":                   dagfiles.Hidden,
		".env.production":        dagfiles.Hidden,
		".ENV":                   dagfiles.Hidden,
		".env.":                  dagfiles.Hidden,
		".env.example":           dagfiles.Listed,
		".env.sample":            dagfiles.Listed,
		".env.template":          dagfiles.Listed,
		"certs/server.pem":       dagfiles.Hidden,
		"tls.key":                dagfiles.Hidden,
		"store.p12":              dagfiles.Hidden,
		"store.pfx":              dagfiles.Hidden,
		"ssh/id_rsa":             dagfiles.Hidden,
		"id_dsa":                 dagfiles.Hidden,
		"id_ecdsa":               dagfiles.Hidden,
		"id_ecdsa_sk":            dagfiles.Hidden,
		"id_ed25519":             dagfiles.Hidden,
		"id_ed25519_sk":          dagfiles.Hidden,
		"id_rsa.pub":             dagfiles.Listed,
		".netrc":                 dagfiles.Hidden,
		".git-credentials":       dagfiles.Hidden,
		".git/config":            dagfiles.Hidden,
		"sub/.DS_Store":          dagfiles.Hidden,
		".dagu-sync.tmp.42":      dagfiles.Hidden,
		".examples-created":      dagfiles.Hidden,
		"etl.yaml.tmp.123456789": dagfiles.Hidden,
		".gitignore":             dagfiles.Listed,
		"scripts/load.sh":        dagfiles.Listed,
	} {
		assert.Equal(t, want, rules.Classify(rel, 0), rel)
	}
	assert.Equal(t, dagfiles.Hidden, rules.Classify("scripts/link.sh", fs.ModeSymlink))
}

// The rules of Git decide, in a table that git check-ignore confirms when
// git is installed. Each path starts with the synced folder of its rules.
func TestClassifyGitignore(t *testing.T) {
	t.Parallel()
	clone := t.TempDir()
	write(t, clone, ".gitignore", "*.tmp\nclosed/\n")
	write(t, clone, "team/.gitignore", "/dags/secret.txt\n")
	write(t, clone, "team/dags/.gitignore", strings.Join([]string{
		"# comment",
		"*.log",
		"!keep.log",
		"/out.csv",
		"build/",
		"data/",
		"!data/keep.csv",
		"cache/**",
		"!cache/keep.csv",
		"docs/*.md",
		`\#hash`,
		`\!bang`,
		`star\*`,
		`space\ `,
		"[!a]x",
		"v?.txt",
		"**/gen/out.txt",
		"jobs/**/tmp",
		"src/*/x.txt",
		"scripts/**.out",
		"[[:digit:]].txt",
		"x[^a-c]z/file",
		"p[/q]r",
		`[\d]y`,
		`\é.txt`,
		"[ab",
	}, "\n"))
	write(t, clone, "team/dags/sub/.gitignore", "!*.log\nlocal.txt\n")
	write(t, clone, "team/dags/shared-ignore", "linked.txt\n")
	write(t, clone, "closed/dags/.gitignore", "!keep.txt\n")
	for _, dir := range []string{"team/dags/build", "team/dags/cache/deep", "team/dags/linked"} {
		require.NoError(t, os.MkdirAll(filepath.Join(clone, filepath.FromSlash(dir)), 0o750))
	}

	ignored := map[string]bool{
		"team/dags/run.log":           true,
		"team/dags/keep.log":          false, // A later rule decides.
		"team/dags/sub/run.log":       false, // A deeper .gitignore decides.
		"team/dags/sub/local.txt":     true,
		"team/dags/local.txt":         false, // The rule applies below sub only.
		"team/dags/out.csv":           true,
		"team/dags/sub/out.csv":       false, // A leading slash anchors the rule.
		"team/dags/build":             true,
		"team/dags/build/app":         true,
		"team/dags/sub/build":         false, // A rule for folders leaves a file alone.
		"team/dags/data/keep.csv":     true,  // A file in an ignored folder stays ignored.
		"team/dags/cache":             false, // A trailing /** leaves the folder itself.
		"team/dags/cache/x.csv":       true,
		"team/dags/cache/keep.csv":    false,
		"team/dags/cache/deep/y.csv":  true,
		"team/dags/docs/a.md":         true,
		"team/dags/docs/sub/a.md":     false, // A slash anchors the rule to one level.
		"team/dags/#hash":             true,
		"team/dags/!bang":             true,
		"team/dags/star*":             true,
		"team/dags/starx":             false, // An escaped star matches itself only.
		"team/dags/space ":            true,
		"team/dags/bx":                true,
		"team/dags/ax":                false,
		"team/dags/v1.txt":            true,
		"team/dags/v10.txt":           false, // A "?" is one character.
		"team/dags/x/gen/out.txt":     true,
		"team/dags/jobs/tmp":          true, // A "/**/" matches no folder,
		"team/dags/jobs/a/b/tmp":      true, // or several.
		"team/dags/src/a/x.txt":       true,
		"team/dags/src/x.txt":         false, // A "*" alone matches one folder.
		"team/dags/scripts/a.out":     true,  // Another "**" is a "*".
		"team/dags/scripts/b/a.out":   false,
		"team/dags/1.txt":             true,
		"team/dags/a.txt":             false,
		"team/dags/xdz/file":          true,
		"team/dags/xbz/file":          false,
		"team/dags/x/z/file":          false, // A class never matches a slash,
		"team/dags/p/r":               false, // negated or not.
		"team/dags/pqr":               true,
		"team/dags/dy":                true, // A backslash quotes in a class too.
		"team/dags/1y":                false,
		"team/dags/é.txt":             true,
		"team/dags/[ab":               false, // A rule that does not compile matches nothing.
		"team/dags/run.tmp":           true,  // A rule at the top of the repository.
		"team/dags/secret.txt":        true,  // A rule of a folder above the synced folder.
		"team/dags/scripts/load.sh":   false,
		"team/dags/linked/linked.txt": false, // A .gitignore that is a link is not read.
		"closed/dags/load.sh":         true,  // The synced folder lies in an ignored folder,
		"closed/dags/keep.txt":        true,  // which no rule below it undoes.
	}
	if err := os.Symlink("../shared-ignore", filepath.Join(clone, "team", "dags", "linked", ".gitignore")); err != nil {
		delete(ignored, "team/dags/linked/linked.txt")
	}
	git, _ := exec.LookPath("git")
	if git != "" {
		runGit(t, git, clone, "init", "-q")
	}

	rules := map[string]*dagfiles.Rules{}
	for repoPath, want := range ignored {
		parts := strings.SplitN(repoPath, "/", 3)
		prefix, rel := parts[0]+"/"+parts[1], parts[2]
		if rules[prefix] == nil {
			r, err := dagfiles.New(filepath.Join(clone, filepath.FromSlash(prefix)), clone, prefix)
			require.NoError(t, err)
			rules[prefix] = r
		}
		var mode fs.FileMode
		if info, err := os.Lstat(filepath.Join(clone, filepath.FromSlash(repoPath))); err == nil {
			mode = info.Mode()
		}
		assert.Equal(t, want, rules[prefix].Classify(rel, mode) == dagfiles.Ignored, repoPath)
		if git != "" {
			assert.Equal(t, want, runGit(t, git, clone, "check-ignore", "-q", "--no-index", "--", repoPath) == 0,
				"git check-ignore %q", repoPath)
		}
	}
}

// runGit runs git with args in dir, without the configuration of the user
// or the system, and returns its exit code, failing the test on any other
// failure.
func runGit(t *testing.T, git, dir string, args ...string) int {
	t.Helper()
	cmd := exec.Command(git, append([]string{"-C", dir, "-c", "core.excludesFile=" + os.DevNull}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	err := cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode()
	}
	require.NoError(t, err)
	return 0
}

// A rule at the top of the repository counts while only a subfolder of it
// is synced, and the rules in the DAG directory replace those that the clone
// has for the synced folder, as they hold the edits not published yet.
func TestClassifyAboveSyncedFolder(t *testing.T) {
	t.Parallel()
	clone := t.TempDir()
	write(t, clone, ".gitignore", "data/\n*.tmp\n")
	write(t, clone, "team/.gitignore", "/dags/secret.txt\n")
	write(t, clone, "team/dags/.gitignore", "published.txt\n")
	dir := t.TempDir()
	write(t, dir, ".gitignore", "edited.txt\n")
	rules, err := dagfiles.New(dir, clone, "team/dags")
	require.NoError(t, err)

	for rel, want := range map[string]dagfiles.Class{
		"data/x.csv":    dagfiles.Ignored,
		"run.tmp":       dagfiles.Ignored,
		"secret.txt":    dagfiles.Ignored,
		"edited.txt":    dagfiles.Ignored,
		"published.txt": dagfiles.Listed,
		"load.sh":       dagfiles.Listed,
	} {
		assert.Equal(t, want, rules.Classify(rel, 0), rel)
	}
}

// The entries of a folder tell whether it has a .gitignore to read.
func TestNoteFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, dir, "kept/.gitignore", "*.log\n")
	write(t, dir, "plain/load.sh", "")
	rules, err := dagfiles.New(dir, "", "")
	require.NoError(t, err)

	for _, folder := range []string{"kept", "plain"} {
		entries, err := os.ReadDir(filepath.Join(dir, folder))
		require.NoError(t, err)
		rules.NoteFolder(folder, entries)
	}
	// Written after the read of its folder, so the rules do not know it.
	write(t, dir, "plain/.gitignore", "*.log\n")

	assert.Equal(t, dagfiles.Ignored, rules.Classify("kept/run.log", 0))
	assert.Equal(t, dagfiles.Listed, rules.Classify("plain/run.log", 0))
}

func write(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}
