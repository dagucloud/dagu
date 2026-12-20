// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
)

// createdLifecycle creates every namespace it is asked to.
type createdLifecycle struct{ apiv1.NamespaceLifecycle }

func (createdLifecycle) Create(_ context.Context, in namespace.CreateInput) (namespace.Namespace, error) {
	return namespace.Namespace{Name: in.Name}, nil
}

// A change answers once its wait ends while the stores are busy following
// an earlier change, as while a namespace's git sync stops for a delete.
func TestFollowingLifecycleWait(t *testing.T) {
	cache := persisfile.NewNamespaceStoreCache(namespaceregistry.New(t.TempDir()), &persisfile.NamespaceStores{}, nil, nil)
	busy, held := make(chan struct{}), make(chan struct{})
	var once sync.Once
	cache.OnChange(func([]namespace.Namespace) {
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

	lifecycle := followingLifecycle{NamespaceLifecycle: createdLifecycle{}, stores: cache, wait: 50 * time.Millisecond}
	start := time.Now()
	created, err := lifecycle.Create(context.Background(), namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	assert.Equal(t, "ops", created.Name)
	assert.Less(t, time.Since(start), 5*time.Second)
}
