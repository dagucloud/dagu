// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/launcher"
)

// runIsolationUnavailable is what a request that would admit a run gets
// while the desktop service runs inside a job object on Windows.
const runIsolationUnavailable = "Run isolation unavailable"

// isolateRuns has the desktop service launch its runs outside every job
// object that would keep them. When the service runs inside such a job
// itself, it closes gate, so the service admits no run that ending that job
// would end (Spec 110).
func isolateRuns(ctx context.Context, gate *intake.Gate) {
	isolated, err := launcher.LaunchOutsideJobs()
	if isolated {
		return
	}
	gate.Close(runIsolationUnavailable)
	if err != nil {
		logger.Error(ctx, runIsolationUnavailable+": cannot tell whether Dagu runs inside a job object", tag.Error(err))
		return
	}
	logger.Error(ctx, runIsolationUnavailable+": Dagu runs inside a job object, so ending that job would end its runs")
}
