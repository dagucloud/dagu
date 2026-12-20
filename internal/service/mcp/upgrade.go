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

// upgradeStartedMessage tells the caller what happens after the upgrade
// starts, since the restart ends the call's session.
const upgradeStartedMessage = "Dagu is upgrading to the latest release. It restarts once the new binary is installed, " +
	"which ends this MCP session; runs in progress keep running. Follow it with dagu_read target=upgrade, " +
	"whose currentVersion is the new version after the restart."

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
	output := map[string]any{
		"action":     executeActionUpgrade,
		"upgrade":    daguapi.SelfUpgradeStatus(started),
		"references": defaultReferenceURIs(),
	}
	return resultWithLinks(upgradeStartedMessage), output, nil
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
