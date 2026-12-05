// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"testing"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Health reports the instance, the profile, and the scheduler of the process
// only when they are known, and names the active scheduler only while its
// own one is on standby.
func TestHealthReportsServerProcess(t *testing.T) {
	t.Parallel()
	registry := schedulerMembers{members: []serviceregistry.HostInfo{
		{ID: "standby", Host: "this-host", Status: serviceregistry.ServiceStatusInactive},
		{ID: "leader", Host: "leader-host", Status: serviceregistry.ServiceStatusActive},
	}}
	health := func(t *testing.T, registry serviceregistry.ServiceRegistry, opts ...APIOption) openapiv1.HealthResponse {
		t.Helper()
		a := &API{serviceRegistry: registry}
		for _, opt := range opts {
			opt(a)
		}
		resp, err := a.GetHealthStatus(t.Context(), openapiv1.GetHealthStatusRequestObject{})
		require.NoError(t, err)
		body, ok := resp.(*openapiv1.GetHealthStatus200JSONResponse)
		require.True(t, ok)
		return openapiv1.HealthResponse(*body)
	}
	schedulerIn := func(state scheduler.State) APIOption {
		return WithSchedulerState(func() scheduler.State { return state })
	}

	plain := health(t, registry)
	assert.Equal(t, openapiv1.HealthResponseStatusHealthy, plain.Status)
	assert.Nil(t, plain.InstanceId)
	assert.Nil(t, plain.ProfileId)
	assert.Nil(t, plain.Scheduler, "no scheduler runs in the process")
	assert.Nil(t, plain.ActiveScheduler)

	identified := health(t, registry, WithServerInstance("4b3f6f8e", "3c9ea41f"))
	assert.Equal(t, ptrOf("4b3f6f8e"), identified.InstanceId)
	assert.Equal(t, ptrOf("3c9ea41f"), identified.ProfileId)

	active := health(t, registry, schedulerIn(scheduler.StateActive))
	assert.Equal(t, ptrOf(openapiv1.HealthResponseSchedulerActive), active.Scheduler)
	assert.Nil(t, active.ActiveScheduler)

	starting := health(t, registry, schedulerIn(scheduler.StateStarting))
	assert.Equal(t, ptrOf(openapiv1.HealthResponseSchedulerStarting), starting.Scheduler)
	assert.Nil(t, starting.ActiveScheduler)

	standby := health(t, registry, schedulerIn(scheduler.StateStandby))
	assert.Equal(t, ptrOf(openapiv1.HealthResponseSchedulerStandby), standby.Scheduler)
	assert.Equal(t, ptrOf("leader-host"), standby.ActiveScheduler)

	alone := health(t, schedulerMembers{members: registry.members[:1]}, schedulerIn(scheduler.StateStandby))
	assert.Nil(t, alone.ActiveScheduler, "the registry lists no active scheduler")
}
