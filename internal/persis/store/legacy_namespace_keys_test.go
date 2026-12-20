// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/schedulerstate"
)

// Records that a release with projects wrote keep their namespace, and a
// record that has both keys takes the current one.
func TestLegacyNamespaceKeys(t *testing.T) {
	decode := func(t *testing.T, data string, v any) {
		t.Helper()
		require.NoError(t, json.Unmarshal([]byte(data), v))
	}

	t.Run("AdmissionAttempt", func(t *testing.T) {
		var p dispatchAdmissionAttemptPayload
		decode(t, `{"queueName":"q","project":{"id":"p1","library":true}}`, &p)
		assert.Equal(t, "q", p.QueueName)
		assert.Equal(t, dispatch.NamespaceScope{ID: "p1", Library: true}, p.Namespace)
		decode(t, `{"project":{"id":"p1"},"namespace":{"id":"n1"}}`, &p)
		assert.Equal(t, dispatch.NamespaceScope{ID: "n1"}, p.Namespace)
	})
	t.Run("AdmissionSlot", func(t *testing.T) {
		var p dispatchAdmissionSlotPayload
		decode(t, `{"attemptKey":"k","project":{"id":"p1"}}`, &p)
		assert.Equal(t, "k", p.AttemptKey)
		assert.Equal(t, dispatch.NamespaceScope{ID: "p1"}, p.Namespace)
	})
	t.Run("QueueIndex", func(t *testing.T) {
		var x queueReadIndex
		decode(t, `{"revision":3,"projects":["p1"],"highProjects":[1],"lowProjects":[0],"projectsRecorded":true}`, &x)
		assert.Equal(t, int64(3), x.Revision)
		assert.Equal(t, []string{"p1"}, x.Namespaces)
		assert.Equal(t, []int{1}, x.HighNamespaces)
		assert.Equal(t, []int{0}, x.LowNamespaces)
		assert.True(t, x.NamespacesRecorded)
		decode(t, `{"projects":["p1"],"namespaces":["n1"]}`, &x)
		assert.Equal(t, []string{"n1"}, x.Namespaces)
	})
	t.Run("QueueItem", func(t *testing.T) {
		var p queueItemPayload
		decode(t, `{"fileName":"f","project":"p1"}`, &p)
		assert.Equal(t, "f", p.FileName)
		assert.Equal(t, "p1", p.Namespace)
		decode(t, `{"project":"p1","namespace":"n1"}`, &p)
		assert.Equal(t, "n1", p.Namespace)
	})
	t.Run("Admitted", func(t *testing.T) {
		var p admittedPayload
		decode(t, `{"item":"i","project":"p1"}`, &p)
		assert.Equal(t, "i", p.Item)
		assert.Equal(t, "p1", p.Namespace)
	})
	t.Run("RestartBackoff", func(t *testing.T) {
		var r restartBackoffRecord
		decode(t, `{"dags":{"a":{"failures":1}},"projects":{"p1":{"b":{"failures":2}}}}`, &r)
		assert.Equal(t, map[string]schedulerstate.RestartBackoff{"a": {Failures: 1}}, r.DAGs)
		assert.Equal(t, map[string]map[string]schedulerstate.RestartBackoff{"p1": {"b": {Failures: 2}}}, r.Namespaces)
	})
}
