// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	frontendapi "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// upgraderStub reports status, and refuses to start with startErr when set.
type upgraderStub struct {
	status   daguapi.SelfUpgradeStatus
	startErr error
	started  bool
}

func (s *upgraderStub) Status() daguapi.SelfUpgradeStatus { return s.status }

func (s *upgraderStub) Start() error {
	s.started = s.startErr == nil
	return s.startErr
}

func newUpgradeService(upgrader frontendapi.SelfUpgrader) *Service {
	api := frontendapi.New(nil, nil, nil, nil, runtime.Manager{}, &config.Config{}, nil, nil, prometheus.NewRegistry(), nil,
		frontendapi.WithSelfUpgrader(upgrader))
	return &Service{api: api}
}

// callUpgrade calls tool with args, the way a client calls dagu_read or
// dagu_execute.
func callUpgrade(t *testing.T, ctx context.Context, call func(context.Context, *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error), args map[string]any) *mcpsdk.CallToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	require.NoError(t, err)
	result, err := call(ctx, &mcpsdk.CallToolRequest{Params: &mcpsdk.CallToolParamsRaw{Arguments: raw}})
	require.NoError(t, err)
	return result
}

var downloadingStatus = daguapi.SelfUpgradeStatus{
	Available:        true,
	CurrentVersion:   "2.0.0",
	LatestVersion:    new("v2.1.0"),
	RestartStopsRuns: new(true),
	State:            daguapi.SelfUpgradeStateDownloading,
}

// action=upgrade starts the upgrade and returns its state, warning that the
// restart ends runs in progress, and target=upgrade reads the same state.
func TestUpgrade(t *testing.T) {
	t.Parallel()
	upgrader := &upgraderStub{status: downloadingStatus}
	svc := newUpgradeService(upgrader)
	ctx := cloudUser(auth.RoleAdmin)

	result := callUpgrade(t, ctx, svc.executeTool, map[string]any{"action": "upgrade"})
	require.False(t, result.IsError)
	require.True(t, upgrader.started)
	output := structuredMap(t, result)
	require.Equal(t, "upgrade", output["action"])
	require.Equal(t, downloadingStatus, output["upgrade"])
	text, ok := result.Content[0].(*mcpsdk.TextContent)
	require.True(t, ok)
	require.Contains(t, text.Text, "the restart also ends runs in progress")

	result = callUpgrade(t, ctx, svc.readTool, map[string]any{"target": "upgrade"})
	require.False(t, result.IsError)
	require.Equal(t, downloadingStatus, structuredMap(t, result)["data"])
}

func TestUpgradeRefused(t *testing.T) {
	t.Parallel()
	unavailable := fmt.Errorf("%w: Set allow_web_upgrade: true", frontendapi.ErrSelfUpgradeUnavailable)
	tests := map[string]struct {
		role    auth.Role
		args    map[string]any
		code    string
		message string
	}{
		// A call Dagu Cloud carries runs below admin, as a non-admin does.
		"non-admin":   {role: auth.RoleManager, args: map[string]any{"action": "upgrade"}, code: executeErrorUnauthorized},
		"unavailable": {role: auth.RoleAdmin, args: map[string]any{"action": "upgrade"}, code: executeErrorConflict, message: unavailable.Error()},
		"other field": {role: auth.RoleAdmin, args: map[string]any{"action": "upgrade", "name": "etl"}, code: executeErrorInvalidToolInput},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			upgrader := &upgraderStub{startErr: unavailable}
			svc := newUpgradeService(upgrader)

			result := callUpgrade(t, cloudUser(tc.role), svc.executeTool, tc.args)

			require.True(t, result.IsError)
			output := structuredMap(t, result)
			require.Equal(t, tc.code, output["code"])
			if tc.message != "" {
				require.Equal(t, tc.message, output["message"])
			}
			require.False(t, upgrader.started)
		})
	}
}
