// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestContextKey(t *testing.T) {
	t.Parallel()

	subject := Subject{Type: "service_account", ID: "subject"}
	key := ContextKey(subject, "namespace", "agent", "context")
	require.Regexp(t, "^[0-9a-f]{64}$", key)
	require.Equal(t, key, ContextKey(subject, "namespace", "agent", "context"))

	for _, tt := range []struct {
		subject   Subject
		namespace string
		agent     string
		context   string
	}{
		{Subject{Type: "user", ID: "subject"}, "namespace", "agent", "context"},
		{Subject{Type: "service_account", ID: "other"}, "namespace", "agent", "context"},
		{subject, "other", "agent", "context"},
		{subject, "", "agent", "context"},
		{subject, "namespace", "other", "context"},
		{subject, "namespace", "agent", "other"},
		{subject, "namespace", "agent", "../会話\\x"},
	} {
		got := ContextKey(tt.subject, tt.namespace, tt.agent, tt.context)
		require.Regexp(t, "^[0-9a-f]{64}$", got)
		require.NotEqual(t, key, got)
		require.Equal(t, got, ContextKey(tt.subject, tt.namespace, tt.agent, tt.context))
	}

	require.NotEqual(t, ContextKey(subject, "ab", "c", "d"), ContextKey(subject, "a", "bc", "d"))
}
