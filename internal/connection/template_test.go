// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package connection_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	_ "github.com/dagucloud/dagu/v2/internal/runtime/builtin/mcp"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// Each template loads as a valid DAG that declares only the given
// connection, named by its mcp.call step, also for valid names that YAML
// would read as a number, a boolean, or null.
func TestTemplatesLoad(t *testing.T) {
	t.Parallel()
	templates := connection.Templates()
	require.NotEmpty(t, templates)
	for _, tmpl := range templates {
		for _, name := range []string{"work", "123", "true", "null", "0x1f", "0o17"} {
			t.Run(tmpl.ID+"/"+name, func(t *testing.T) {
				t.Parallel()
				yaml, err := tmpl.Spec(name)
				require.NoError(t, err)
				dag, err := spec.LoadYAML(context.Background(), []byte(yaml), spec.WithoutEval(), spec.WithName(tmpl.ID))
				require.NoError(t, err)
				require.NoError(t, dag.Validate())
				assert.Equal(t, []ir.ConnectionRef{{Name: name, Consumers: []string{spec.ConnectionConsumerMCP}}}, dag.Connections)
			})
		}
	}
}

func TestTemplateSpecRefusesInvalidName(t *testing.T) {
	t.Parallel()
	tmpl := connection.Templates()[0]
	_, err := tmpl.Spec("work\nschedule: x")
	assert.ErrorIs(t, err, connection.ErrInvalid)
}
