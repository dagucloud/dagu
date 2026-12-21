// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"log/slog"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/license"
	notificationmodel "github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/service/chatbridge"
	incidentservice "github.com/dagucloud/dagu/v2/internal/service/incident"
	notificationservice "github.com/dagucloud/dagu/v2/internal/service/notification"
)

func newNotificationMonitor(cfg *config.Config, deps Dependencies, namespaceName string, displayName func() string) *chatbridge.NotificationMonitor {
	if deps.NotificationStore == nil || deps.NotificationState == nil {
		return nil
	}
	var lease chatbridge.Lease
	if deps.NewNotificationLease != nil {
		lease = deps.NewNotificationLease()
	}
	service := newNotificationService(cfg, deps.NotificationStore, deps.DAGRepository, deps.DAGRunRepository,
		notificationservice.WithConnections(deps.NotificationConnections),
		notificationservice.WithNamespace(namespaceName),
		notificationservice.WithNamespaceDisplayName(displayName))
	return chatbridge.NewNotificationMonitor(
		deps.EventService,
		deps.NotificationState,
		lease,
		service,
		slog.Default(),
		chatbridge.DefaultNotificationMonitorConfig(),
	)
}

func newNotificationService(
	cfg *config.Config,
	store notificationmodel.Store,
	dagRepository *persis.DAGRepository,
	dagRunRepository *persis.DAGRunRepository,
	opts ...notificationservice.Option,
) *notificationservice.Service {
	base := []notificationservice.Option{
		notificationservice.WithPublicURL(cfg.Server.PublicURL),
		notificationservice.WithNamespacesEnabled(cfg.NamespacesEnabled),
	}
	// Command channels run shell commands, so they need the same server
	// permissions as writing and running DAGs.
	if cfg.Server.Permissions[config.PermissionWriteDAGs] && cfg.Server.Permissions[config.PermissionRunDAGs] {
		base = append(base, notificationservice.WithCommandChannels(cfg.Core.BaseEnv.WithoutCredentials(), dagRunRepository))
	}
	return notificationservice.New(store, dagRepository, append(base, opts...)...)
}

func newIncidentMonitor(cfg *config.Config, deps Dependencies, namespaceID, namespaceName string) *chatbridge.NotificationMonitor {
	if deps.IncidentStore == nil || deps.IncidentState == nil {
		return nil
	}
	var lease chatbridge.Lease
	if deps.NewIncidentLease != nil {
		lease = deps.NewIncidentLease()
	}
	var checker license.Checker
	if deps.LicenseManager != nil {
		checker = deps.LicenseManager.Checker()
	}
	service := incidentservice.New(
		deps.IncidentStore,
		incidentservice.WithIncidentsEnabled(func() bool {
			return license.HasActiveLicense(checker)
		}),
		incidentservice.WithPublicURL(cfg.Server.PublicURL),
		incidentservice.WithNamespacesEnabled(cfg.NamespacesEnabled),
		incidentservice.WithNamespace(namespaceID, namespaceName),
	)
	monitorConfig := chatbridge.DefaultNotificationMonitorConfig()
	monitorConfig.UrgentWindow = time.Second
	monitorConfig.SuccessWindow = time.Second
	monitorConfig.InterestedEventTypes = []eventstore.EventType{
		eventstore.TypeDAGRunFailed,
		eventstore.TypeDAGRunSucceeded,
		eventstore.TypeDAGRunPartiallySucceeded,
	}
	return chatbridge.NewNotificationMonitor(
		deps.EventService,
		deps.IncidentState,
		lease,
		service,
		slog.Default(),
		monitorConfig,
	)
}
