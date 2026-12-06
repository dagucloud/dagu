// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// Backfill actions take project as every other action does, and refuse
// library, which their REST paths do not take.
func TestBackfillTakesProject(t *testing.T) {
	t.Parallel()

	input, executeErr := parseExecuteToolInput(json.RawMessage(
		`{"action":"backfill_cancel","name":"etl","backfillId":"b1","project":"infra"}`,
	), true)
	require.Nil(t, executeErr)
	require.Equal(t, "infra", input.Project)

	_, executeErr = parseExecuteToolInput(json.RawMessage(
		`{"action":"backfill","name":"etl","from":"2026-01-01","project":"infra","library":true}`,
	), true)
	require.NotNil(t, executeErr)
	require.Equal(t, fieldLibrary, executeErr.Field)
}
