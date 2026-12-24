// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtimeenv_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtimeenv"
)

// A program of a sandbox can link .env in the working directory to a dotenv
// file elsewhere on the host. The variables of a DAG reach its sandboxed
// steps, so such a DAG does not load that file. A DAG without one does.
// Sandboxes run on Linux only.
func TestResolveRefusesLinkedDotenvOfSandboxedDAG(t *testing.T) {
	t.Parallel()

	hostDotenv := filepath.Join(t.TempDir(), ".env")
	require.NoError(t, os.WriteFile(hostDotenv, []byte("HOST_TOKEN=secret\n"), 0o600))
	for name, tc := range map[string]struct {
		step ir.Step
		want []string
	}{
		"sandboxed": {ir.Step{Name: "build", InheritsSandbox: true}, nil},
		"host":      {ir.Step{Name: "build"}, []string{"HOST_TOKEN=secret"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			workDir := t.TempDir()
			link := filepath.Join(workDir, ".env")
			require.NoError(t, os.Symlink(hostDotenv, link))
			dag := &ir.DAG{WorkingDir: workDir, Dotenv: []string{".env"}, Steps: []ir.Step{tc.step}}

			resolved, err := runtimeenv.Resolve(context.Background(), dag)
			require.NoError(t, err)
			assert.Equal(t, tc.want, resolved.Env)
			if tc.want == nil {
				require.Len(t, resolved.Warnings, 1)
				assert.Contains(t, resolved.Warnings[0], link+" is a symbolic link")
			}
		})
	}
}
