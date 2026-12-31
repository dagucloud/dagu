// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/spf13/cobra"
)

const watchdogResultEnv = "DAGU_TEST_WATCHDOG_RESULT"

func init() {
	if result := os.Getenv(watchdogResultEnv); result != "" && len(os.Args) > 3 && os.Args[1] == "browser" && os.Args[3] == "reap" {
		root := &cobra.Command{Use: "dagu"}
		root.AddCommand(Browser())
		message := fmt.Sprint(root.Execute())
		// The test polls for the result, so it appears only once complete.
		partial := result + ".partial"
		if os.WriteFile(partial, []byte(message), 0o600) == nil {
			_ = os.Rename(partial, result)
		}
		os.Exit(0)
	}
}

// The watchdog runs in the executable's directory, so it ends the session
// only if it finds the config and the home the caller named relative to
// its own directory. It inherits the caller's environment, so it also has to
// take the namespace the caller named over DAGU_NAMESPACE.
func TestBrowserWatchdogKeepsWhatCallerNamed(t *testing.T) {
	workDir := t.TempDir()
	t.Chdir(workDir)
	configName := "watchdog-" + filepath.Base(workDir) + ".yaml"
	if err := os.WriteFile(configName, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	resultPath := filepath.Join(workDir, "result")
	t.Setenv(watchdogResultEnv, resultPath)
	t.Setenv("DAGU_NAMESPACE", "nowhere")
	command := browserSessionOpenCommand()
	if err := command.ParseFlags([]string{"--config", configName, "--dagu-home", "home", "--namespace", "default"}); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := loadCommandConfig(command, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := browserhost.NewInteractiveStore(filepath.Join(cfg.Paths.DataDir, browserhost.DataDirName))
	const id = "ab2cd3ef4g"
	if err := store.Save(browserhost.Record{ID: id, State: browserhost.StateInteractive, Deadline: time.Now().Add(-time.Second)}); err != nil {
		t.Fatal(err)
	}
	if err := startSessionWatchdog(&Context{Command: command, Config: cfg}, id); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if result, err := os.ReadFile(resultPath); err == nil {
			if string(result) != "<nil>" {
				t.Fatalf("watchdog could not load its configuration: %s", result)
			}
			record, err := store.Load(id)
			if err != nil || record.State != browserhost.StateEnded {
				t.Fatalf("expired session state = %q, load error = %v", record.State, err)
			}
			return
		}
	}
	t.Fatal("watchdog did not finish")
}
