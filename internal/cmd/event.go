// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"log/slog"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	fileeventstore "github.com/dagucloud/dagu/v2/internal/persis/file/eventstore"
)

// newEventService opens the run events of the namespace whose event directory
// is dir, or returns nil when the event store is off or cannot open.
func newEventService(ctx context.Context, cfg *config.Config, dir string) *eventstore.Service {
	if !cfg.EventStore.Enabled {
		return nil
	}
	store, err := fileeventstore.New(dir)
	if err != nil {
		logger.Warn(ctx, "Failed to initialize event store; continuing without event persistence", tag.Error(err))
		return nil
	}
	return eventstore.New(store)
}

// newRunEventServices opens the event store of a run's namespace, dir, and
// the one for server-wide connection status changes: the default
// namespace's, defaultDir, where the server reads them. Each opens on its
// own, so a store that cannot open never sends its events to the other.
func newRunEventServices(ctx context.Context, cfg *config.Config, dir, defaultDir string) (events, connectionEvents *eventstore.Service) {
	events = newEventService(ctx, cfg, dir)
	if dir == defaultDir {
		return events, events
	}
	return events, newEventService(ctx, cfg, defaultDir)
}

// connectionEventsOf returns the service that receives the status changes
// of the connections that owner holds. While namespaces are on, those of a
// namespace other than the default one go to that namespace's store, where
// its notification monitor sends them through its routes. The rest, and
// the changes of apps and of the notification connection, are server-wide.
func (c *Context) connectionEventsOf(owner string) *eventstore.Service {
	switch {
	case !c.Config.NamespacesEnabled || owner == "" || strings.EqualFold(owner, namespace.DefaultName):
		return c.connectionEvents
	case owner == c.namespace.Name:
		return c.event
	}
	paths, err := file.NamespaceStorePaths(c.Config, owner)
	if err != nil {
		logger.Warn(c, "Failed to find the event store of a connection's namespace", slog.String("namespace", owner), tag.Error(err))
		return nil
	}
	return newEventService(c, c.Config, paths.EventStoreDir)
}
