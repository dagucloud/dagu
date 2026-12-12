// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
)

// createdLifecycle creates every project it is asked to.
type createdLifecycle struct{ apiv1.ProjectLifecycle }

func (createdLifecycle) Create(_ context.Context, in project.CreateInput) (project.Project, error) {
	return project.Project{Name: in.Name}, nil
}

// A change answers once its wait ends while the stores are busy following
// an earlier change, as while a project's git sync stops for a delete.
func TestFollowingLifecycleWait(t *testing.T) {
	cache := persisfile.NewProjectStoreCache(projectregistry.New(t.TempDir()), &persisfile.ProjectStores{}, nil, nil)
	busy, held := make(chan struct{}), make(chan struct{})
	var once sync.Once
	cache.OnChange(func([]project.Project) {
		once.Do(func() { close(held) })
		<-busy
	})
	refreshed := make(chan struct{})
	go func() {
		defer close(refreshed)
		_ = cache.Refresh(context.Background())
	}()
	<-held
	t.Cleanup(func() {
		close(busy)
		<-refreshed
	})

	lifecycle := followingLifecycle{ProjectLifecycle: createdLifecycle{}, stores: cache, wait: 50 * time.Millisecond}
	start := time.Now()
	created, err := lifecycle.Create(context.Background(), project.CreateInput{Name: "ops"})
	require.NoError(t, err)
	assert.Equal(t, "ops", created.Name)
	assert.Less(t, time.Since(start), 5*time.Second)
}
