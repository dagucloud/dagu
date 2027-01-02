// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentturn_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/agentturn"
)

const (
	// turnEnv holds the turnProcess that the test binary runs in place of
	// the tests.
	turnEnv = "AGENTTURN_TEST_TURN"
	// idleEnv makes the test binary wait until its stdin ends, as a CLI that
	// runs.
	idleEnv = "AGENTTURN_TEST_IDLE"

	session = "8c3b2f0e-55c4-5d0c-9a3e-0f6f1b1f7a10"
	other   = "11111111-2222-4333-8444-555555555555"
)

func TestMain(m *testing.M) {
	if os.Getenv(idleEnv) != "" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	if data := os.Getenv(turnEnv); data != "" {
		if err := runTurn([]byte(data)); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		return
	}
	// No test reads the user's own folders of a CLI.
	home, err := os.MkdirTemp("", "agentturn-home-")
	if err != nil {
		panic(err)
	}
	for _, key := range []string{"HOME", "USERPROFILE", "CLAUDE_CONFIG_DIR", "CODEX_HOME"} {
		_ = os.Setenv(key, home)
	}
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}

// turnProcess is a turn that a process of its own runs until it is killed.
type turnProcess struct {
	DataDir string
	Files   agentturn.Files
	// Placed are the paths of the files that the turn and its CLI write.
	Placed []string
	// CLI is the process ID of the CLI, or 0.
	CLI int
}

func runTurn(data []byte) error {
	var p turnProcess
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	turn, err := agentturn.NewJournal(p.DataDir).Begin(context.Background(), p.Files)
	if err != nil {
		return err
	}
	for _, path := range p.Placed {
		if err := writeFile(path); err != nil {
			return err
		}
	}
	if p.CLI != 0 {
		if err := turn.Started(p.CLI); err != nil {
			return err
		}
	}
	fmt.Println("placed")
	_, err = io.Copy(io.Discard, os.Stdin)
	return err
}

func writeFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte("secret\n"), 0o600)
}

// startSelf starts the test binary with env, and returns its stdout and the
// func that kills it.
func startSelf(t *testing.T, env string) (cmd *exec.Cmd, stdout *bufio.Reader, kill func()) {
	t.Helper()
	cmd = exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), env)
	// The pipe stays open until the process ends.
	_, err := cmd.StdinPipe()
	require.NoError(t, err)
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	killed := false
	kill = func() {
		if !killed {
			killed = true
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}
	t.Cleanup(kill)
	return cmd, bufio.NewReader(out), kill
}

// start runs p until it has placed its files, and returns the func that
// kills its process.
func (p turnProcess) start(t *testing.T) (kill func()) {
	t.Helper()
	data, err := json.Marshal(p)
	require.NoError(t, err)
	_, stdout, kill := startSelf(t, turnEnv+"="+string(data))
	line, err := stdout.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "placed", strings.TrimSpace(line))
	return kill
}

// claudeTurn returns a turn of claude in the config directory config.
func claudeTurn(t *testing.T, config string) turnProcess {
	t.Helper()
	dir := filepath.Join(config, "projects", "-work")
	return turnProcess{
		DataDir: t.TempDir(),
		Files:   agentturn.Files{CLI: "claude", Conversation: session, Dir: dir, StateDir: config},
		Placed: []string{
			filepath.Join(dir, session+".jsonl"),
			filepath.Join(dir, session, "subagents", "a.jsonl"),
			filepath.Join(config, "file-history", session, "x"),
		},
	}
}

func sweep(t *testing.T, dataDir string) {
	t.Helper()
	require.NoError(t, agentturn.NewJournal(dataDir).Sweep(t.Context(), 0))
}

// entries returns the paths of the entries of the journal in dataDir.
func entries(t *testing.T, dataDir string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dataDir, "*", "*.json"))
	require.NoError(t, err)
	return paths
}

// A sweep of another process leaves the files of a live turn, and once the
// process of the turn is killed, removes those files alone.
func TestSweepKilledTurn(t *testing.T) {
	t.Parallel()
	config := t.TempDir()
	turn := claudeTurn(t, config)
	mine := []string{
		filepath.Join(turn.Files.Dir, other+".jsonl"),
		filepath.Join(config, "file-history", other, "x"),
		filepath.Join(config, "settings.json"),
	}
	for _, path := range mine {
		require.NoError(t, writeFile(path))
	}
	kill := turn.start(t)

	sweep(t, turn.DataDir)
	for _, path := range turn.Placed {
		assert.FileExists(t, path, "the turn runs")
	}

	kill()
	sweep(t, turn.DataDir)
	assert.NoFileExists(t, turn.Placed[0])
	assert.NoDirExists(t, filepath.Join(turn.Files.Dir, session))
	assert.NoDirExists(t, filepath.Join(config, "file-history", session))
	for _, path := range mine {
		assert.FileExists(t, path)
	}
	assert.Empty(t, entries(t, turn.DataDir))
}

// The next turn removes the files of a dead turn of another conversation,
// with the folders that the dead turn made.
func TestBeginSweeps(t *testing.T) {
	t.Parallel()
	config := t.TempDir()
	dead := claudeTurn(t, config)
	dead.start(t)()

	next, err := agentturn.NewJournal(dead.DataDir).Begin(t.Context(), agentturn.Files{
		CLI: "claude", Conversation: other, Dir: filepath.Join(t.TempDir(), "projects"),
	})
	require.NoError(t, err)
	assert.NoDirExists(t, filepath.Join(config, "projects"))
	require.NoError(t, next.End(t.Context()))
	assert.Empty(t, entries(t, dead.DataDir))
}

// A turn ends while another one has begun in the same folder and placed no file
// there yet.
func TestEndKeepsFolderOfOtherTurn(t *testing.T) {
	t.Parallel()
	journal := agentturn.NewJournal(t.TempDir())
	files := agentturn.Files{CLI: "claude", Conversation: session, Dir: filepath.Join(t.TempDir(), ".claude", "projects")}
	first, err := journal.Begin(t.Context(), files)
	require.NoError(t, err)
	files.Conversation = other
	second, err := journal.Begin(t.Context(), files)
	require.NoError(t, err)

	require.NoError(t, first.End(t.Context()))
	require.DirExists(t, files.Dir)
	require.NoError(t, second.End(t.Context()))
}

// Turns that share the folders of a CLI begin while others end and remove
// the folders that they made.
func TestBeginWhileTurnsEnd(t *testing.T) {
	t.Parallel()
	journal := agentturn.NewJournal(t.TempDir())
	files := agentturn.Files{CLI: "claude", Dir: filepath.Join(t.TempDir(), ".claude", "projects")}

	errs := make([]error, 3)
	var turns sync.WaitGroup
	for i := range errs {
		turns.Go(func() {
			for range 600 {
				turn, err := journal.Begin(t.Context(), files)
				if err == nil {
					err = turn.End(t.Context())
				}
				if err != nil {
					errs[i] = err
					return
				}
			}
		})
	}
	turns.Wait()
	require.NoError(t, errors.Join(errs...))
}

// The first turn of a CLI that chooses the ID of its conversation leaves its
// files in the private folder of the attempt, which goes whole.
func TestSweepAttemptDir(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	attempt := filepath.Join(tmp, "dagu-codex-1")
	dir := filepath.Join(attempt, "sessions")
	turn := turnProcess{
		DataDir: t.TempDir(),
		Files:   agentturn.Files{CLI: "codex", Dir: dir, AttemptDir: attempt},
		Placed:  []string{filepath.Join(dir, "2026", "12", "20", "rollout-2026-12-20T10-00-00-"+other+".jsonl")},
	}
	mine := filepath.Join(tmp, "dagu-codex-2", "sessions", "keep.jsonl")
	require.NoError(t, writeFile(mine))
	turn.start(t)()
	// The agent can leave a folder that its owner cannot write.
	require.NoError(t, os.Chmod(filepath.Dir(turn.Placed[0]), 0o500))

	sweep(t, turn.DataDir)
	assert.NoDirExists(t, attempt)
	assert.FileExists(t, mine)
	assert.Empty(t, entries(t, turn.DataDir))
}

// A link that replaced a recorded folder is not followed. The entry stays,
// so the files go once the folder is back.
func TestSweepLinkedFolder(t *testing.T) {
	t.Parallel()
	turn := claudeTurn(t, t.TempDir())
	turn.start(t)()
	outside := filepath.Join(t.TempDir(), "outside")
	require.NoError(t, os.Rename(turn.Files.Dir, outside))
	if err := os.Symlink(outside, turn.Files.Dir); err != nil {
		t.Skip("this host makes no links: ", err)
	}

	require.Error(t, agentturn.NewJournal(turn.DataDir).Sweep(t.Context(), 0))
	assert.FileExists(t, filepath.Join(outside, session+".jsonl"))

	require.NoError(t, os.Remove(turn.Files.Dir))
	require.NoError(t, os.Rename(outside, turn.Files.Dir))
	sweep(t, turn.DataDir)
	assert.NoFileExists(t, turn.Placed[0])
	assert.Empty(t, entries(t, turn.DataDir))
}

// The files of a dead turn stay while its CLI still runs. A live turn of the
// same conversation in another working directory shares the session state, so
// a sweep then leaves the dead turn until the live one ends.
func TestSweepRunningCLI(t *testing.T) {
	t.Parallel()
	cli, _, killCLI := startSelf(t, idleEnv+"=1")
	config := t.TempDir()
	turn := claudeTurn(t, config)
	turn.CLI = cli.Process.Pid
	turn.start(t)()

	sweep(t, turn.DataDir)
	assert.FileExists(t, turn.Placed[0], "the CLI runs")

	files := turn.Files
	files.Dir = filepath.Join(config, "projects", "-elsewhere")
	live, err := agentturn.NewJournal(turn.DataDir).Begin(t.Context(), files)
	require.NoError(t, err)
	state := filepath.Join(config, "file-history", session, "x")
	require.NoError(t, writeFile(state))
	killCLI()
	sweep(t, turn.DataDir)
	assert.FileExists(t, state, "the turn runs")

	require.NoError(t, live.End(t.Context()))
	assert.NoFileExists(t, state)
	sweep(t, turn.DataDir)
	assert.NoFileExists(t, turn.Placed[0])
	assert.Empty(t, entries(t, turn.DataDir))
}

// Two dead turns of one conversation can both have an entry. While the CLI of
// one runs, the other does not remove the state that the two share.
func TestSweepDeadTurnBesideRunningCLI(t *testing.T) {
	t.Parallel()
	cli, _, killCLI := startSelf(t, idleEnv+"=1")
	config := t.TempDir()
	running := claudeTurn(t, config)
	running.CLI = cli.Process.Pid
	running.start(t)()
	state := filepath.Join(config, "file-history", session, "x")

	ended := claudeTurn(t, config)
	ended.DataDir = t.TempDir()
	ended.Files.Dir = filepath.Join(config, "projects", "-elsewhere")
	ended.start(t)()
	for _, path := range entries(t, ended.DataDir) {
		require.NoError(t, os.Rename(path, filepath.Join(filepath.Dir(entries(t, running.DataDir)[0]), filepath.Base(path))))
	}
	require.NoError(t, writeFile(state))
	require.Len(t, entries(t, running.DataDir), 2)

	sweep(t, running.DataDir)
	assert.FileExists(t, state, "the CLI runs")

	killCLI()
	sweep(t, running.DataDir)
	assert.NoFileExists(t, state)
	assert.Empty(t, entries(t, running.DataDir))
}

// A free lock does not prove that a turn of another host died, since a
// shared file system can keep locks on one host. A sweep leaves the files of
// that turn, also when a dead turn of this host had the same conversation.
func TestSweepOtherHost(t *testing.T) {
	t.Parallel()
	turn := claudeTurn(t, t.TempDir())
	turn.start(t)()
	paths := entries(t, turn.DataDir)
	require.Len(t, paths, 1)
	// The second part of the name tells the host.
	parts := strings.SplitN(filepath.Base(paths[0]), "-", 3)
	parts[1] = strings.Repeat("0", len(parts[1]))
	foreign := filepath.Join(filepath.Dir(paths[0]), strings.Join(parts, "-"))
	require.NoError(t, os.Rename(paths[0], foreign))

	sweep(t, turn.DataDir)
	assert.FileExists(t, turn.Placed[0])
	assert.Equal(t, []string{foreign}, entries(t, turn.DataDir))

	turn.start(t)()
	sweep(t, turn.DataDir)
	assert.FileExists(t, turn.Placed[0])

	require.NoError(t, os.Remove(foreign))
	sweep(t, turn.DataDir)
	assert.NoFileExists(t, turn.Placed[0])
	assert.Empty(t, entries(t, turn.DataDir))
}
