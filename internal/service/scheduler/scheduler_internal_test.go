// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A scheduled run of a DAG whose queue reads values waits for the queue its
// params resolve to, as a run of a DAG that names that queue does.
func TestHasGlobalQueue(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	// The planner holds each DAG as loaded here, so the queue reads values.
	load := func(t *testing.T, name, yaml string) *ir.DAG {
		t.Helper()
		path := filepath.Join(dir, name+".yaml")
		require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
		dag, err := spec.Load(ctx, path, spec.OnlyMetadata(), spec.WithoutEval(), spec.SkipSchemaValidation())
		require.NoError(t, err)
		return dag
	}
	perRun := load(t, "per-run", "params:\n  DEVICE_ID: b\nqueue: \"bench-${params.DEVICE_ID}\"\nsteps:\n  - run: echo ok\n")
	literal := load(t, "literal", "queue: bench-a\nsteps:\n  - run: echo ok\n")

	configured := &config.Config{Queues: config.Queues{
		Enabled: true,
		Config:  []config.QueueConfig{{Name: "bench-a", MaxActiveRuns: 1}},
	}}
	unconfigured := &config.Config{Queues: config.Queues{Enabled: true}}

	for _, tc := range []struct {
		name   string
		cfg    *config.Config
		dag    *ir.DAG
		params string
		want   bool
	}{
		{name: "ParamsNameConfiguredQueue", cfg: configured, dag: perRun, params: `{"DEVICE_ID":"a"}`, want: true},
		{name: "DefaultNamesOtherQueue", cfg: configured, dag: perRun, want: false},
		{name: "LiteralConfiguredQueue", cfg: configured, dag: literal, want: true},
		// With no configured queue, the params are not resolved at all.
		{name: "NoConfiguredQueue", cfg: unconfigured, dag: perRun, params: `{"DEVICE_ID":"usb/1"}`, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := hasGlobalQueue(tc.cfg, scope{dagsDir: dir})(ctx, tc.dag, tc.params)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}

	t.Run("UnresolvedQueueFails", func(t *testing.T) {
		_, err := hasGlobalQueue(configured, scope{dagsDir: dir})(ctx, perRun, `{"DEVICE_ID":"usb/1"}`)
		require.ErrorIs(t, err, ir.ErrQueueNameInvalidChars)
	})
}
