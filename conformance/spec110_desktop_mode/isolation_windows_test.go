// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package spec110_desktop_mode

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRunIsolationUnavailable shows the desktop service that runs inside a
// job object keeping admission closed: health on the local socket reports
// why, a start gets 503, and the API keeps serving. The harness starts each
// process inside a job object, and hosted runners run their steps inside
// one, so the service always does.
func TestRunIsolationUnavailable(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	p := install.writeServerProfile(t)
	writeFile(t, filepath.Join(p.dagsDir, "held.yaml"), "steps:\n  - id: hello\n    run: echo hello\n")

	service, api, _ := install.startService(t)

	waitForOutput(t, service, "Run isolation unavailable: Dagu runs inside a job object, so ending that job would end its runs")
	var health struct {
		Admission       string `json:"admission"`
		AdmissionReason string `json:"admissionReason"`
	}
	socket := socketClient(filepath.Join(install.folder, runtimeFolder, p.key(t)+".sock"))
	require.Equal(t, http.StatusOK, send(t, socket, http.MethodGet, socketOrigin+"/api/v1/health", "", nil, &health))
	assert.Equal(t, "closed", health.Admission)
	assert.Equal(t, "Run isolation unavailable", health.AdmissionReason)
	assert.Equal(t, http.StatusServiceUnavailable, send(t, serviceClient, http.MethodPost, api+"/dags/held/start", "", map[string]any{}, nil))
	assert.Equal(t, http.StatusOK, send(t, serviceClient, http.MethodGet, api+"/dags/held", "", nil, nil))
}
