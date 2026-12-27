// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtimeenv_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/buildenv"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtimeenv"
	"github.com/stretchr/testify/require"
)

func TestResolveUsesCompletedRuntimeSnapshot(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	dotenvPath := filepath.Join(workDir, ".env")
	require.NoError(t, os.WriteFile(dotenvPath, []byte("VALUE=first\n"), 0o600))

	dag := &ir.DAG{
		WorkingDir: workDir,
		Dotenv:     []string{".env"},
		Env:        []string{"DECLARED=value"},
	}
	resolved, err := runtimeenv.Resolve(context.Background(), dag)
	require.NoError(t, err)
	require.Equal(t, "first", buildenv.ToMap(resolved.Env)["VALUE"])
	require.Equal(t, []string{"DECLARED=value"}, dag.Env)

	dag.Env = resolved.Env
	dag.RuntimeResolved = true
	require.NoError(t, os.WriteFile(dotenvPath, []byte("VALUE=second\n"), 0o600))

	reused, err := runtimeenv.Resolve(context.Background(), dag)
	require.NoError(t, err)
	require.Equal(t, "first", buildenv.ToMap(reused.Env)["VALUE"])
}

// The last expansion of working_dir also reaches a name that the resolver
// leaves as text, and it hides the credentials of Dagu. No t.Parallel: the test
// sets process variables.
func TestResolveWorkingDirHidesCredentials(t *testing.T) {
	t.Setenv("DAGU_PEER_TOKEN", "credential")
	t.Setenv("DAGU_PEER.TOKEN", "credential")
	t.Setenv("WORKING_DIR_VISIBLE", "visible")

	root := t.TempDir()
	for _, tc := range []struct{ name, ref, want string }{
		{name: "credential", ref: "'$DAGU_PEER_TOKEN'", want: "''"},
		{name: "dotted credential", ref: "${DAGU_PEER.TOKEN}", want: ""},
		{name: "other variable", ref: "'$WORKING_DIR_VISIBLE'", want: "'visible'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := runtimeenv.ResolveWorkingDir(t.Context(), &ir.DAG{WorkingDir: filepath.Join(root, "dir-"+tc.ref)})
			require.NoError(t, err)
			require.Equal(t, filepath.Join(root, "dir-"+tc.want), got)
		})
	}
}

func TestDotenvReferences(t *testing.T) {
	t.Parallel()

	// Each name reads the next one, so only one order of all names resolves them.
	var chain strings.Builder
	forms := []string{"$name_%c", "${name_%c}", "${env.name_%c}"}
	for name := 'a'; name < 'z'; name++ {
		fmt.Fprintf(&chain, "name_%c="+forms[int(name)%len(forms)]+"\n", name, name+1)
	}
	chain.WriteString("name_z=end\n")

	tests := []struct {
		name  string
		first string
		later string
		want  map[string]string
	}{
		{
			name:  "ChainAgainstAlphabet",
			first: chain.String(),
			want:  map[string]string{"name_a": "end", "name_m": "end", "name_y": "end"},
		},
		{
			name:  "JSONPath",
			first: "address=${server.host}:5432\nserver={\"host\":\"db\"}\n",
			want:  map[string]string{"address": "db:5432"},
		},
		{
			name:  "JSONPathOutputKey",
			first: "report=${settings.output}/r.csv\nsettings={\"output\":\"/data\"}\n",
			want:  map[string]string{"report": "/data/r.csv"},
		},
		{
			name:  "JSONPathIndex",
			first: "address=${hosts.[0]}:5432\nhosts=[\"db\"]\n",
			want:  map[string]string{"address": "db:5432"},
		},
		{
			// An escaped reference is text, so the two names form no cycle.
			name:  "EscapedJSONPath",
			first: "one='\\${two.host}'\ntwo='{\"host\":\"${one}\"}'\n",
			want:  map[string]string{"two": `{"host":"${two.host}"}`},
		},
		{
			name:  "OwnName",
			first: "search=/opt/bin:${search}\n",
			want:  map[string]string{"search": "/opt/bin:/usr/bin"},
		},
		{
			name:  "Cycle",
			first: "one=${two}.1\ntwo=${one}.2\n",
			want:  map[string]string{"one": "${one}.2.1", "two": "${one}.2"},
		},
		{
			name:  "LaterFileWins",
			first: "root=/data\ndir=${root}/first\n",
			later: "root=/backup\ncopy=${root}/later\n",
			want:  map[string]string{"root": "/backup", "dir": "/data/first", "copy": "/backup/later"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte(tt.first), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "later.env"), []byte(tt.later), 0o600))
			dag := &ir.DAG{WorkingDir: dir, Dotenv: []string{"later.env"}, Env: []string{"search=/usr/bin"}}

			resolved, err := runtimeenv.Resolve(t.Context(), dag)
			require.NoError(t, err)
			require.Empty(t, resolved.Warnings)
			dag.Env = resolved.Env
			env := runctx.GetContext(runctx.NewContext(t.Context(), dag, "run-1", "")).UserEnvsMap()
			for name, want := range tt.want {
				require.Equal(t, want, env[name], name)
			}
		})
	}
}
