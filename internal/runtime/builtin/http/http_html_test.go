// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package http

import (
	"context"
	nethttp "net/http"
	"net/http/httptest"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// format: json keeps &, < and > of the response body as they are instead of
// writing them as \u0026, \u003c and \u003e.
func TestHTTPExecutor_JSONKeepsHTMLCharacters(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, _ *nethttp.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"next":"https://example.test/?a=1&b=2","tag":"<b>"}`))
	}))
	defer server.Close()

	step := ir.Step{
		Commands: []ir.CommandEntry{{Command: "GET", Args: []string{server.URL}}},
		ExecutorConfig: ir.ExecutorConfig{
			Type:   "http",
			Config: map[string]any{"format": "json", "silent": true},
		},
	}
	executor, err := newHTTP(context.Background(), step)
	require.NoError(t, err)

	out := &testWriter{}
	executor.SetStdout(out)
	executor.SetStderr(&testWriter{})
	require.NoError(t, executor.Run(context.Background()))

	assert.Contains(t, string(out.data), `"next": "https://example.test/?a=1&b=2"`)
	assert.Contains(t, string(out.data), `"tag": "<b>"`)
}
