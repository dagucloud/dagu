// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagfiles_test

import (
	"io/fs"
	"os"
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

func TestClassifyGitignore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, dir, ".gitignore", strings.Join([]string{
		"# comment",
		"*.log",
		"!keep.log",
		"/out.csv",
		"build/",
		"data/",
		"!data/keep.csv",
		"docs/*.md",
		`\#hash`,
		`\!bang`,
		`star\*`,
		`space\ `,
		"[!a]x",
	}, "\n"))
	write(t, dir, "sub/.gitignore", "!*.log\nlocal.txt\n")
	rules, err := dagfiles.New(dir, "", "")
	require.NoError(t, err)

	for rel, want := range map[string]dagfiles.Class{
		"run.log":          dagfiles.Ignored,
		"keep.log":         dagfiles.Listed, // A later rule decides.
		"sub/run.log":      dagfiles.Listed, // A deeper .gitignore decides.
		"sub/local.txt":    dagfiles.Ignored,
		"local.txt":        dagfiles.Listed, // The rule applies below sub only.
		"out.csv":          dagfiles.Ignored,
		"sub/out.csv":      dagfiles.Listed, // A leading slash anchors the rule.
		"build/app":        dagfiles.Ignored,
		"data/keep.csv":    dagfiles.Ignored, // A file in an ignored folder stays ignored.
		"docs/a.md":        dagfiles.Ignored,
		"docs/sub/a.md":    dagfiles.Listed, // A slash anchors the rule to one level.
		"#hash":            dagfiles.Ignored,
		"!bang":            dagfiles.Ignored,
		"star*":            dagfiles.Ignored,
		"starx":            dagfiles.Listed, // An escaped star matches itself only.
		"space ":           dagfiles.Ignored,
		"bx":               dagfiles.Ignored,
		"ax":               dagfiles.Listed,
		"scripts/load.sh":  dagfiles.Listed,
		"scripts/build.sh": dagfiles.Listed,
	} {
		assert.Equal(t, want, rules.Classify(rel, 0), rel)
	}
	// A rule for folders leaves a file of the name alone.
	assert.Equal(t, dagfiles.Listed, rules.Classify("build", 0))
	assert.Equal(t, dagfiles.Ignored, rules.Classify("build", fs.ModeDir))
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

func write(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}
