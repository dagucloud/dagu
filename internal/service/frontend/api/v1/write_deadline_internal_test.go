// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Over HTTP/2, a passed write deadline resets the stream, and no later
// deadline brings it back. A Reload whose read outlasts the server's write
// deadline still answers, since the deadline is lifted while its handler
// runs.
func TestSyncWriteDeadlineHTTP2(t *testing.T) {
	t.Parallel()
	// The deadline also bounds the TLS handshake and the HTTP/2 preface,
	// which a busy runner can take over 100ms for.
	const writeTimeout = 500 * time.Millisecond
	reload := resetSyncWriteDeadline(writeTimeout)(func(context.Context, http.ResponseWriter, *http.Request, any) (any, error) {
		time.Sleep(3 * writeTimeout)
		return "answered", nil
	}, "ReloadConnectionModels")
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response, err := reload(r.Context(), w, r, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprint(w, response)
	}))
	srv.EnableHTTP2 = true
	srv.Config.WriteTimeout = writeTimeout
	srv.StartTLS()
	t.Cleanup(srv.Close)

	resp, err := srv.Client().Get(srv.URL)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, 2, resp.ProtoMajor)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "answered", string(body))
}
