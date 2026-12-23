// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	filemonitor "github.com/dagucloud/dagu/v2/internal/persis/file/monitor"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

func RestoreDAGFromStatusForTest(ctx context.Context, dag *ir.DAG, status *ir.DAGRunStatus) (*ir.DAG, error) {
	return restoreDAGFromStatus(ctx, dag, status, nil, baseConfigOptions(config.GetConfig(ctx)))
}

var WorkerFlagsForTest = workerFlags

// SetInviteRegistryForTest makes dagu worker invite call the coordinators
// of registry until the test ends.
func SetInviteRegistryForTest(t *testing.T, registry serviceregistry.ServiceRegistry) {
	t.Helper()
	previous := inviteRegistry
	inviteRegistry = func(*Context) (serviceregistry.ServiceRegistry, error) { return registry, nil }
	t.Cleanup(func() { inviteRegistry = previous })
}

// CloudReportLeaseForTest returns the lease a server holds while it reports
// the DAG runs of cfg's data directory.
func CloudReportLeaseForTest(cfg *config.Config) *filemonitor.Lease {
	return cloudReportLease(cfg)
}
