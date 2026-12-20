// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dispatch_test

import (
	"encoding/json"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDispatchOperationStringUsesDomainNames(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		op   dispatch.DispatchOperation
		want string
	}{
		{name: "unspecified", op: dispatch.DispatchOperationUnspecified, want: "unspecified"},
		{name: "start", op: dispatch.DispatchOperationStart, want: "start"},
		{name: "retry", op: dispatch.DispatchOperationRetry, want: "retry"},
		{name: "unknown", op: dispatch.DispatchOperation(99), want: "DispatchOperation(99)"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, tt.op.String())
		})
	}
}

// Stored tasks and the records of workers, leases, and active runs keep the
// keys of namespaces that releases with projects read and wrote.
func TestNamespaceKeysKeepTheirOldNames(t *testing.T) {
	t.Parallel()

	scope := dispatch.NamespaceScope{ID: "weather-id", Library: true}
	for record, want := range map[any]string{
		&dispatch.DispatchTask{Namespace: scope}:          `"Project":{"id":"weather-id","library":true}`,
		&dispatch.RunningTask{Namespace: scope}:           `"project":{"id":"weather-id","library":true}`,
		&dispatch.DAGRunLease{Namespace: scope}:           `"project":{"id":"weather-id","library":true}`,
		&dispatch.ActiveDistributedRun{Namespace: scope}:  `"project":{"id":"weather-id","library":true}`,
		&dispatch.WorkerHeartbeatRecord{Namespaces: true}: `"projects":true`,
	} {
		data, err := json.Marshal(record)
		require.NoError(t, err)
		assert.Contains(t, string(data), want)
	}
}
