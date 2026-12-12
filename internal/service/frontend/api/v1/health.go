// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	frontendauth "github.com/dagucloud/dagu/v2/internal/service/frontend/auth"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/metrics"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
)

// serverProcess is what health reports of the process that serves the API,
// on the local socket only. Each field is read from memory.
type serverProcess struct {
	instanceID string
	profileID  string
	// schedulerState reports the state of the scheduler of the process, or
	// is nil when the process runs none.
	schedulerState func() scheduler.State
}

// WithServerInstance makes health on the local socket report the instance
// ID of the process and the ID of the profile it serves. An empty ID is not
// reported.
func WithServerInstance(instanceID, profileID string) APIOption {
	return func(a *API) {
		a.process.instanceID = instanceID
		a.process.profileID = profileID
	}
}

// WithSchedulerState makes health on the local socket report the state of
// the scheduler that runs in the process, which state returns.
func WithSchedulerState(state func() scheduler.State) APIOption {
	return func(a *API) {
		a.process.schedulerState = state
	}
}

func (a *API) GetHealthStatus(ctx context.Context, _ api.GetHealthStatusRequestObject) (api.GetHealthStatusResponseObject, error) {
	resp := &api.GetHealthStatus200JSONResponse{
		Status:    api.HealthResponseStatusHealthy,
		Version:   config.Version,
		Uptime:    int(metrics.GetUptime()),
		Timestamp: stringutil.FormatTime(time.Now()),
	}
	// Health needs no credential and TCP may face a network, so only the
	// local socket, which the OS limits to the user, learns about the
	// process.
	if !frontendauth.OnLocalSocket(ctx) {
		return resp, nil
	}
	resp.InstanceId = optionalString(a.process.instanceID)
	resp.ProfileId = optionalString(a.process.profileID)
	if a.admission != nil {
		reason, closed := a.admission.Closed()
		resp.Admission = ptrOf(api.HealthResponseAdmissionOpen)
		if closed {
			resp.Admission = ptrOf(api.HealthResponseAdmissionClosed)
			resp.AdmissionReason = &reason
		}
	}
	if a.process.schedulerState != nil {
		state := a.process.schedulerState()
		resp.Scheduler = ptrOf(api.HealthResponseScheduler(state))
		if state == scheduler.StateStandby {
			resp.ActiveScheduler = a.activeSchedulerHost(ctx)
		}
	}
	return resp, nil
}

// activeSchedulerHost returns the host name of the scheduler that the
// service registry lists as active, or nil when it lists none.
func (a *API) activeSchedulerHost(ctx context.Context) *string {
	if a.serviceRegistry == nil {
		return nil
	}
	members, err := a.serviceRegistry.GetServiceMembers(ctx, serviceregistry.ServiceNameScheduler)
	if err != nil {
		logger.Warn(ctx, "Failed to read scheduler instances", tag.Error(err))
		return nil
	}
	for _, member := range members {
		if member.Status == serviceregistry.ServiceStatusActive {
			return &member.Host
		}
	}
	return nil
}
