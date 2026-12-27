// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/upgrade"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// restartAfterUpgrade changes or restarts the service only on a yes, and
// leans toward keeping runs in progress when the restart would end them.
func TestRestartAfterUpgrade(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in service commands need a POSIX shell")
	}

	type prompt struct {
		text       string
		defaultYes bool
	}
	const (
		runItNow       = "Run it now?"
		restartNow     = "Restart Dagu now to use the new version?"
		restartEndRuns = "Restart Dagu now? Runs in progress will end."
	)

	tests := []struct {
		name         string
		stopsRuns    bool
		keepRunsFail bool
		answers      []bool
		wantPrompts  []prompt
		wantRan      []string
	}{
		{
			name:        "restart that keeps runs",
			answers:     []bool{true},
			wantPrompts: []prompt{{restartNow, true}},
			wantRan:     []string{"restart"},
		},
		{
			name:        "restart declined",
			answers:     []bool{false},
			wantPrompts: []prompt{{restartNow, true}},
		},
		{
			name:        "keep runs, then restart",
			stopsRuns:   true,
			answers:     []bool{true, true},
			wantPrompts: []prompt{{runItNow, true}, {restartNow, true}},
			wantRan:     []string{"keep-runs", "restart"},
		},
		{
			name:        "keeping runs declined",
			stopsRuns:   true,
			answers:     []bool{false, false},
			wantPrompts: []prompt{{runItNow, true}, {restartEndRuns, false}},
		},
		{
			name:         "keeping runs fails",
			stopsRuns:    true,
			keepRunsFail: true,
			answers:      []bool{true, true},
			wantPrompts:  []prompt{{runItNow, true}, {restartEndRuns, false}},
			wantRan:      []string{"keep-runs", "restart"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ranLog := filepath.Join(t.TempDir(), "ran")
			record := func(name string) string { return "echo " + name + " >> " + ranLog }
			ran := func() []string {
				data, err := os.ReadFile(ranLog) //nolint:gosec // test-owned file
				if os.IsNotExist(err) {
					return nil
				}
				require.NoError(t, err)
				return strings.Fields(string(data))
			}

			keepsRuns := &upgrade.Service{RestartCommand: record("restart")}
			service := keepsRuns
			if tt.stopsRuns {
				keepRunsCommand := record("keep-runs")
				if tt.keepRunsFail {
					keepRunsCommand += " && exit 1"
				}
				service = &upgrade.Service{
					RestartCommand:  record("restart"),
					StopsRuns:       true,
					KeepRunsCommand: keepRunsCommand,
				}
			}
			// The files always read as keeping runs once the command ran, as
			// when the drop-in was written but reloading systemd failed.
			detect := func() *upgrade.Service { return keepsRuns }

			var prompts []prompt
			ask := func(text string, defaultYes bool) bool {
				prompts = append(prompts, prompt{text, defaultYes})
				require.Less(t, len(prompts)-1, len(tt.answers), "unexpected prompt %q", text)
				return tt.answers[len(prompts)-1]
			}

			restartAfterUpgrade(t.Context(), service, ask, detect)

			assert.Equal(t, tt.wantPrompts, prompts)
			assert.Equal(t, tt.wantRan, ran())
		})
	}
}

// A new major version needs a person, or --version beside --yes.
func TestAnnounceMajorUpgrade(t *testing.T) {
	major := upgrade.Result{TargetVersion: "v3.0.0", MajorUpgradeNotice: "v3.0.0 is a new major version.\n"}
	named := major
	named.SpecificVersionRequest = true
	for name, tc := range map[string]struct {
		result  upgrade.Result
		yes     bool
		refused bool
		notice  bool
	}{
		"minor with yes":       {result: upgrade.Result{TargetVersion: "v2.33.0"}, yes: true},
		"major asks":           {result: major, notice: true},
		"major with yes":       {result: major, yes: true, refused: true, notice: true},
		"named major with yes": {result: named, yes: true, notice: true},
	} {
		t.Run(name, func(t *testing.T) {
			var out strings.Builder
			err := announceMajorUpgrade(&out, &tc.result, tc.yes)
			assert.Equal(t, tc.notice, strings.Contains(out.String(), "new major version"))
			if tc.refused {
				require.ErrorContains(t, err, "dagu upgrade --yes --version v3.0.0")
				return
			}
			require.NoError(t, err)
		})
	}
}

// Until it installs a release, dagu upgrade leaves a v2 profile as it is,
// with namespaces on: it neither migrates the profile nor creates state in
// it. A version with a path separator ends each command at the release lookup,
// before it reaches the network.
func TestUpgradeLeavesV2Profile(t *testing.T) {
	for _, args := range [][]string{{"--dry-run"}, {"--check"}, {"--yes"}} {
		t.Run(args[0], func(t *testing.T) {
			home := t.TempDir()
			configFile := filepath.Join(home, "config.yaml")
			files := map[string]string{
				configFile: "experimental_namespaces: true\n",
				filepath.Join(home, "logs", "etl", "step.log"): "workflow log\n",
			}
			for path, content := range files {
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
				require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			}
			before := profileFiles(t, home)

			err := executeUpgrade(t, append([]string{"--dagu-home", home, "--config", configFile, "--version", "a/b"}, args...)...)

			require.ErrorContains(t, err, "contains path separator")
			assert.Equal(t, before, profileFiles(t, home))
		})
	}
}

// dagu upgrade refuses a remote current context, though it opens no context
// store.
func TestUpgradeRefusesRemoteContext(t *testing.T) {
	home := t.TempDir()
	dataDir := filepath.Join(home, "data")
	store, err := newCLIContextStore(dataDir, filepath.Join(dataDir, "contexts"))
	require.NoError(t, err)
	require.NoError(t, store.Create(t.Context(), &cliContext{Name: "prod", ServerURL: "https://example.com", APIKey: "dagu_test"}))
	require.NoError(t, store.Use(t.Context(), "prod"))

	err = executeUpgrade(t, "--dagu-home", home, "--version", "a/b", "--check")

	require.ErrorContains(t, err, "only supports the local context")
}

// executeUpgrade runs dagu upgrade with args. It skips the check of how dagu
// was installed, which refuses the test binary in a container.
func executeUpgrade(t *testing.T, args ...string) error {
	t.Helper()
	command := Upgrade()
	command.PreRunE = nil
	command.SetArgs(args)
	return command.ExecuteContext(t.Context())
}

// profileFiles returns the content of each file below home by its path, and
// "directory" for each directory.
func profileFiles(t *testing.T, home string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	require.NoError(t, filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == home {
			return err
		}
		if entry.IsDir() {
			files[path] = "directory"
			return nil
		}
		content, err := os.ReadFile(path)
		files[path] = string(content)
		return err
	}))
	return files
}
