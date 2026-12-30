// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/cmn/replaycache"
	"github.com/dagucloud/dagu/v3/internal/cmn/workbook"
	"github.com/dagucloud/dagu/v3/internal/computerhost"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A cache command clears the recordings of the DAG in the namespace it
// addresses, or of the namespace's library DAG when given its file, and
// keeps those of the DAGs of the same name elsewhere (Spec 102).
func TestReplayCacheClearInNamespace(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t)
	h.file(t, "namespaces/weather/forecast.yaml")
	h.file(t, "namespaces/intraday/forecast.yaml")
	library := h.file(t, "library/forecast.yaml")
	ctx, err := NewContext(h.command(t, "test", ""), nil)
	require.NoError(t, err)

	type scope struct {
		namespace string
		library   bool
	}
	// Each command clears the scope at its position and those before it.
	commands := []struct {
		args  []string
		clear scope
	}{
		{[]string{"--namespace", "weather", "forecast"}, scope{"weather", false}},
		{[]string{"--namespace", "weather", library}, scope{"weather", true}},
		{[]string{"--namespace", "intraday", "forecast"}, scope{"intraday", false}},
		{[]string{"forecast"}, scope{"", false}},
	}
	for _, kind := range []struct {
		command func() *cobra.Command
		dir     string
	}{
		{Browser, browserhost.DataDirName},
		{Computer, computerhost.DataDirName},
		{Xlsx, workbook.DataDirName},
	} {
		store := func(s scope) *replaycache.Store {
			dir, err := ctx.Config.RecordingsDir(s.namespace, s.library)
			require.NoError(t, err)
			return replaycache.New(filepath.Join(dir, kind.dir))
		}
		for _, command := range commands {
			path := store(command.clear).Path("forecast", "login")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, []byte("{}"), 0o600))
		}
		for i, command := range commands {
			args := append([]string{kind.dir, "cache", "clear"}, command.args...)
			_, _, err := h.runDagu(t, []*cobra.Command{kind.command()}, args...)
			require.NoError(t, err, args)
			for j, other := range commands {
				steps, err := store(other.clear).Steps("forecast")
				require.NoError(t, err)
				assert.Equal(t, j > i, len(steps) == 1, "after %v, %+v", args, other.clear)
			}
		}
	}
}
