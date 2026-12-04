// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
)

// admissionRepairInterval is how often the scheduler looks for runs recorded
// as queued whose enqueue stopped before putting them on their queue.
const admissionRepairInterval = 30 * time.Second

// startAdmissionRepair puts such runs on their queues until the scheduler
// stops.
func (s *Scheduler) startAdmissionRepair(ctx context.Context) {
	admissions, ok := s.queueStore.(queuedomain.AdmissionStore)
	if !ok {
		return
	}
	ticker := time.NewTicker(admissionRepairInterval)
	defer ticker.Stop()
	for {
		if err := queuedomain.RepairAdmissions(ctx, s.dagRunRepository, admissions); err != nil && ctx.Err() == nil {
			logger.Error(ctx, "Failed to repair queue admissions", tag.Error(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-s.quit:
			return
		case <-ticker.C:
		}
	}
}
