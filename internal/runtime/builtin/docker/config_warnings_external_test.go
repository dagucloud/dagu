// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package docker_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	_ "github.com/dagucloud/dagu/v2/internal/runtime/builtin/docker"
	"github.com/stretchr/testify/assert"
)

func TestUnknownSettingWarnings(t *testing.T) {
	t.Parallel()

	for _, executorType := range []string{"docker", "container"} {
		t.Run(executorType, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, []string{
				`unknown setting "env" in with is ignored; Docker API options go under container, host, network, or exec`,
				`unknown setting "volume" in with is ignored; did you mean "volumes"?`,
			}, registry.StepConfigWarnings(ir.Step{ExecutorConfig: ir.ExecutorConfig{
				Type: executorType,
				Config: map[string]any{
					"image":  "alpine",
					"volume": []any{"/a:/b"},
					"env":    []any{"A=1"},
					// The decoder matches keys in any case.
					"Platform": "linux/amd64",
					// The Docker API objects stay open.
					"container": map[string]any{"Env": []any{"B=2"}, "anything": 1},
					"host":      map[string]any{"anything": 1},
				},
			}}))
		})
	}
}
