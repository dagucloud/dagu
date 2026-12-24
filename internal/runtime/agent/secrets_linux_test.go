// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
)

// A program of a sandbox can link a file secret in the working directory to
// another file of the host, whose content the next run would pass into the
// sandbox. A DAG with a sandboxed step fails on that link; a DAG without one
// reads the file. Sandboxes run on Linux only.
func TestLinkedFileSecret(t *testing.T) {
	t.Parallel()

	hostKey := filepath.Join(t.TempDir(), "id_ed25519")
	require.NoError(t, os.WriteFile(hostKey, []byte("host secret"), 0o600))
	for name, step := range map[string]ir.Step{
		"sandboxed": {Name: "build", InheritsSandbox: true},
		"host":      {Name: "build"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			workDir := t.TempDir()
			link := filepath.Join(workDir, "token")
			require.NoError(t, os.Symlink(hostKey, link))
			a := &Agent{dag: &ir.DAG{
				WorkingDir: workDir,
				Secrets:    []secretref.Ref{{Name: "TOKEN", Provider: "file", Key: "token"}},
				Steps:      []ir.Step{step},
			}}

			resolved, _, err := a.resolveSecrets(context.Background(), resolvedProfileValues{})
			if step.Sandboxed() {
				require.ErrorContains(t, err, link+" is a symbolic link")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []string{"TOKEN=host secret"}, resolved)
		})
	}
}
