// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package engine_test

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/engine"
	"github.com/dagucloud/dagu/v2/internal/runtime/runstate/memstore"
	"github.com/stretchr/testify/require"
)

// The logger a caller gives the engine receives the run log, which masks the
// secrets of the run, as does the error of a failed run.
func TestRunYAMLMasksSecretsInLogger(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell commands")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	secretValue := "engine-log-secret-8d1f"
	secretFile := filepath.Join(t.TempDir(), "secret.txt")
	require.NoError(t, os.WriteFile(secretFile, []byte(secretValue), 0o600))

	var output bytes.Buffer
	eng, err := engine.New(ctx, engine.Options{
		HomeDir:            t.TempDir(),
		PersistenceFactory: memoryPersistenceFactory(memstore.New()),
		Logger:             slog.New(slog.NewTextHandler(&output, nil)),
	})
	require.NoError(t, err)

	run, err := eng.RunYAML(ctx, []byte(`
name: embedded-secret-log
secrets:
  - name: DB_TOKEN
    provider: file
    key: `+secretFile+`
steps:
  - name: connect
    retry_policy:
      limit: 1
      interval_sec: 0
    run: |
      echo "postgres://app:${DB_TOKEN}@db" >&2
      exit 1
`), engine.RunOptions{})
	require.NoError(t, err)
	_, err = run.Wait(ctx)
	require.Error(t, err)
	require.NotContains(t, err.Error(), secretValue)
	// The engine writes no more once it is closed.
	require.NoError(t, eng.Close(context.Background()))

	require.Contains(t, output.String(), "postgres://app:*******@db")
	require.NotContains(t, output.String(), secretValue)
}
