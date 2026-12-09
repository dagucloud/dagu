// Copyright (C) 2026 Yota Hamada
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
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	fileeventstore "github.com/dagucloud/dagu/v2/internal/persis/file/eventstore"
	"github.com/dagucloud/dagu/v2/internal/project"
)

// newEventService opens the run events of the project whose event directory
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

// newRunEventServices opens the event store of a run's project, dir, and
// the one for server-wide connection status changes: the default
// project's, defaultDir, where the server reads them. Each opens on its
// own, so a store that cannot open never sends its events to the other.
func newRunEventServices(ctx context.Context, cfg *config.Config, dir, defaultDir string) (events, connectionEvents *eventstore.Service) {
	events = newEventService(ctx, cfg, dir)
	if dir == defaultDir {
		return events, events
	}
	return events, newEventService(ctx, cfg, defaultDir)
}

// connectionEventsOf returns the service that receives the status changes
// of the connections that owner holds. While projects are on, those of a
// project other than the default one go to that project's store, where
// its notification monitor sends them through its routes. The rest, and
// the changes of apps and of the notification connection, are server-wide.
func (c *Context) connectionEventsOf(owner string) *eventstore.Service {
	switch {
	case !c.Config.ProjectsEnabled || owner == "" || strings.EqualFold(owner, project.DefaultName):
		return c.connectionEvents
	case owner == c.project.Name:
		return c.event
	}
	paths, err := file.ProjectStorePaths(c.Config, owner)
	if err != nil {
		logger.Warn(c, "Failed to find the event store of a connection's project", slog.String("project", owner), tag.Error(err))
		return nil
	}
	return newEventService(c, c.Config, paths.EventStoreDir)
}
