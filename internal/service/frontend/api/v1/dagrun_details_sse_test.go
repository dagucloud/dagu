// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	openapi "github.com/dagucloud/dagu/v2/api/v1"
	localapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
)

// A run's details read as ended for each final status, and as in progress
// for the statuses that can still change without a run event.
func TestDAGRunDetailsEnded(t *testing.T) {
	t.Parallel()

	for status, ended := range map[openapi.Status]bool{
		openapi.StatusNotStarted:     false,
		openapi.StatusQueued:         false,
		openapi.StatusRunning:        false,
		openapi.StatusWaiting:        false,
		openapi.StatusSuccess:        true,
		openapi.StatusFailed:         true,
		openapi.StatusAborted:        true,
		openapi.StatusPartialSuccess: true,
		openapi.StatusRejected:       true,
	} {
		payload, err := json.Marshal(openapi.GetDAGRunDetails200JSONResponse{
			DagRunDetails: openapi.DAGRunDetails{Status: status},
		})
		require.NoError(t, err)
		assert.Equal(t, ended, localapi.DAGRunDetailsEnded(payload), "status %d", status)
	}
	assert.False(t, localapi.DAGRunDetailsEnded([]byte("not json")))
}
