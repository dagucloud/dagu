// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"fmt"

	daguapi "github.com/dagucloud/dagu/v2/api/v1"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	executeActionUpgrade = "upgrade"
	readTargetUpgrade    = "upgrade"
)

// startUpgrade starts upgrading Dagu to the latest release, as the web UI's
// Update now does, and returns the state of the upgrade under upgrade.
func (svc *Service) startUpgrade(ctx context.Context) (*mcpsdk.CallToolResult, map[string]any, error) {
	resp, err := svc.api.StartSelfUpgrade(ctx, daguapi.StartSelfUpgradeRequestObject{})
	if err != nil {
		return nil, nil, err
	}
	started, ok := resp.(daguapi.StartSelfUpgrade202JSONResponse)
	if !ok {
		return nil, nil, fmt.Errorf("unexpected upgrade response %T", resp)
	}
	status := daguapi.SelfUpgradeStatus(started)
	output := map[string]any{
		"action":     executeActionUpgrade,
		"upgrade":    status,
		"references": defaultReferenceURIs(),
	}
	return resultWithLinks(upgradeStartedMessage(status)), output, nil
}

// upgradeStartedMessage tells the caller what happens after the upgrade
// starts, since the restart ends the call's session.
func upgradeStartedMessage(status daguapi.SelfUpgradeStatus) string {
	if status.State == daguapi.SelfUpgradeStateFailed {
		return "The upgrade failed before it installed anything; upgrade.error says why. Dagu keeps running this version."
	}
	runs := "runs in progress keep running."
	if status.RestartStopsRuns != nil && *status.RestartStopsRuns {
		runs = "the restart also ends runs in progress."
	}
	return "Dagu is upgrading to the latest release. It restarts once the new binary is installed, which ends this MCP session; " +
		runs + " Follow it with dagu_read target=upgrade, and read again once Dagu answers after the restart: currentVersion is then the new version."
}

// readUpgrade returns whether Dagu can upgrade itself, the running and
// latest versions, and the state of an upgrade.
func (svc *Service) readUpgrade(ctx context.Context) (daguapi.SelfUpgradeStatus, error) {
	resp, err := svc.api.GetSelfUpgrade(ctx, daguapi.GetSelfUpgradeRequestObject{})
	if err != nil {
		return daguapi.SelfUpgradeStatus{}, err
	}
	status, ok := resp.(daguapi.GetSelfUpgrade200JSONResponse)
	if !ok {
		return daguapi.SelfUpgradeStatus{}, fmt.Errorf("unexpected upgrade status response %T", resp)
	}
	return daguapi.SelfUpgradeStatus(status), nil
}
