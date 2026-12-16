// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/value"
)

// Interpolate inserts each value once and reports it, with whether it came
// from a secret, a JSON path into a secret included. An inserted value
// keeps text such as ${inline} although a variable of that name exists, a
// reference with no value fails by its text, a variable of the host
// process is never read, and an escaped $ starts no reference.
func TestInterpolate(t *testing.T) {
	t.Parallel()
	scope := value.NewEnvScope(nil, false).
		WithEntries(map[string]string{"HOST_ONLY": "host"}, value.EnvSourceOS).
		WithEntries(map[string]string{"BASE": "https://docs.example.com", "inline": "expanded"}, value.EnvSourceDAGEnv).
		WithEntries(map[string]string{"TOKEN": "tok-${inline}-1", "CREDS": `{"token":"abc"}`}, value.EnvSourceSecret)
	resolver := value.NewResolver(value.StaticScope{}, value.RuntimeScope{Env: scope})
	ctx := context.Background()

	text, inserted, err := resolver.Interpolate(ctx, `$BASE/mcp?k=${TOKEN}&c=${CREDS.token}&e=${env.BASE} \$BASE`)
	require.NoError(t, err)
	assert.Equal(t, `https://docs.example.com/mcp?k=tok-${inline}-1&c=abc&e=https://docs.example.com \$BASE`, text)
	assert.Equal(t, []value.Insertion{
		{Value: "https://docs.example.com"},
		{Value: "tok-${inline}-1", Secret: true},
		{Value: "abc", Secret: true},
		{Value: "https://docs.example.com"},
	}, inserted)

	for _, raw := range []string{"${MISSING}", "${MISSING.token}", "$MISSING", "${HOST_ONLY}", "${CREDS.missing}", "${}"} {
		_, _, err := resolver.Interpolate(ctx, "a "+raw+" b")
		require.EqualError(t, err, "the reference "+raw+" has no value", raw)
	}
}
