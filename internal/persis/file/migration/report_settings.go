// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/incident"
	"github.com/dagucloud/dagu/v2/internal/notification"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/view"
)

// The kinds of global settings that the report lists as copied, in the
// order it lists them.
const (
	copiedSecret = iota
	copiedProfile
	copiedProfileDefault
	copiedRoutes
	copiedPolicies
)

// copiedSetting is a global setting that namespaces get a copy of.
type copiedSetting struct {
	kind int
	name string
}

func (s copiedSetting) String() string {
	switch s.kind {
	case copiedSecret:
		return "secret " + s.name
	case copiedProfile:
		return "profile " + s.name
	case copiedProfileDefault:
		return "profile default " + s.name
	case copiedRoutes:
		return "notification routes"
	default:
		return "incident policies"
	}
}

// copiedSettings returns each global setting of v2 that the migration
// copies into one of namespaces, with the namespaces that get it, by the rules
// that the migration of the workspaces' settings follows.
func copiedSettings(ctx context.Context, cfg *config.Config, namespaces []ReportNamespace) ([]string, error) {
	if len(namespaces) == 0 {
		return nil, nil
	}
	v2, err := openV2Settings(cfg)
	if err != nil {
		return nil, err
	}
	records, err := listRecords(ctx, v2.secrets)
	if err != nil {
		return nil, err
	}
	layers, err := profileSecrets(ctx, v2.profiles)
	if err != nil {
		return nil, err
	}
	named, err := v2.profileStore.List(ctx)
	if err != nil {
		return nil, err
	}
	defaults, err := inheritedProfile(ctx, v2.profileStore, profile.GlobalInheritedRef())
	if err != nil {
		return nil, err
	}
	if defaults == nil {
		defaults = &profile.Profile{}
	}
	routes, err := routeSet(ctx, v2.notifications, notification.RouteScopeGlobal, "")
	if err != nil {
		return nil, err
	}
	policies, err := policySet(ctx, v2.incidents, incident.PolicyScopeGlobal, "", "")
	if err != nil {
		return nil, err
	}

	copies := make(map[copiedSetting][]string)
	for _, p := range namespaces {
		ws := p.DisplayName
		got := func(setting copiedSetting) { copies[setting] = append(copies[setting], p.Name) }

		// A global secret that a DAG reads by a ref the workspace has a
		// secret of stands for the workspace's.
		own := make(map[string]bool)
		var global []string
		for _, rec := range records {
			s, err := decodeSecret(rec)
			if _, isProfile := layers[rec.ID]; err != nil || isProfile {
				continue
			}
			if _, ok := ownSecret(s, ws, layers); ok {
				own[s.Secret.Ref] = true
			} else if globalSecret(s, layers) {
				global = append(global, s.Secret.Ref)
			}
		}
		for _, ref := range global {
			if !own[ref] {
				got(copiedSetting{kind: copiedSecret, name: ref})
			}
		}
		for _, named := range named {
			got(copiedSetting{kind: copiedProfile, name: named.Name})
		}
		// A profile default of a key the workspace's defaults set stays the
		// workspace's.
		ownDefaults, err := workspaceDefaults(ctx, v2.profileStore, ws)
		if err != nil {
			return nil, err
		}
		ownKeys := make(map[string]bool)
		if ownDefaults != nil {
			for _, entry := range ownDefaults.Entries {
				ownKeys[entry.Key] = true
			}
		}
		for _, entry := range defaults.Entries {
			if !ownKeys[entry.Key] {
				got(copiedSetting{kind: copiedProfileDefault, name: entry.Key})
			}
		}

		ownRoutes, err := routeSet(ctx, v2.notifications, notification.RouteScopeWorkspace, ws)
		if err != nil {
			return nil, err
		}
		if routes != nil && len(routes.Routes) > 0 && inheritsRoutes(ownRoutes) {
			got(copiedSetting{kind: copiedRoutes})
		}
		ownPolicies, err := policySet(ctx, v2.incidents, incident.PolicyScopeWorkspace, ws, "")
		if err != nil {
			return nil, err
		}
		if policies != nil && len(policies.Policies) > 0 && inheritsPolicies(ownPolicies) {
			got(copiedSetting{kind: copiedPolicies})
		}
	}

	settings := slices.SortedFunc(maps.Keys(copies), func(a, b copiedSetting) int {
		return cmp.Or(cmp.Compare(a.kind, b.kind), strings.Compare(a.name, b.name))
	})
	items := make([]string, 0, len(settings))
	for _, setting := range settings {
		items = append(items, fmt.Sprintf("%s (namespaces %s)", setting, strings.Join(copies[setting], ", ")))
	}
	return items, nil
}

// countOwnSettings counts, in each of namespaces, the settings and saved views
// of its workspace that move into it, by the rules that the migration of the
// workspaces' settings follows: its secrets, its profile defaults, the
// routes and policies of its own sets that did not inherit the global ones,
// and the views saved for it.
func countOwnSettings(ctx context.Context, cfg *config.Config, namespaces []ReportNamespace) error {
	if len(namespaces) == 0 {
		return nil
	}
	v2, err := openV2Settings(cfg)
	if err != nil {
		return err
	}
	records, err := listRecords(ctx, v2.secrets)
	if err != nil {
		return err
	}
	layers, err := profileSecrets(ctx, v2.profiles)
	if err != nil {
		return err
	}
	views, err := listRecords(ctx, v2.views)
	if err != nil {
		return err
	}
	for i := range namespaces {
		p := &namespaces[i]
		ws := p.DisplayName
		for _, rec := range records {
			s, err := decodeSecret(rec)
			if _, isProfile := layers[rec.ID]; err != nil || isProfile {
				continue
			}
			if _, ok := ownSecret(s, ws, layers); ok {
				p.Secrets++
			}
		}
		defaults, err := workspaceDefaults(ctx, v2.profileStore, ws)
		if err != nil {
			return err
		}
		if defaults != nil {
			p.ProfileDefaults = len(defaults.Entries)
		}
		routes, err := routeSet(ctx, v2.notifications, notification.RouteScopeWorkspace, ws)
		if err != nil {
			return err
		}
		if !inheritsRoutes(routes) {
			p.NotificationRoutes = len(routes.Routes)
		}
		policies, err := policySet(ctx, v2.incidents, incident.PolicyScopeWorkspace, ws, "")
		if err != nil {
			return err
		}
		if !inheritsPolicies(policies) {
			p.IncidentPolicies = len(policies.Policies)
		}
		for _, rec := range views {
			if workspace, ok := viewWorkspace(rec); ok && workspace == ws {
				p.Views++
			}
		}
	}
	return nil
}

// viewWorkspace returns the workspace a stored view was saved for, "" for
// one saved for no workspace, and false when the record does not decode.
func viewWorkspace(rec *persis.Record) (string, bool) {
	var stored view.ViewForStorage
	if err := persis.Decode(rec, &stored); err != nil {
		return "", false
	}
	return strings.TrimSpace(stored.ToView().Workspace), true
}

// openV2Settings opens the stores of the settings v2 keeps for the whole
// install, in the directories where v2 keeps them, without writing to them
// or creating their directories.
func openV2Settings(cfg *config.Config) (*namespaceSettings, error) {
	backend := persisfile.NewBackend(cfg.Paths)
	profiles := backend.Collection(persis.CollectionProfiles)
	profileStore, err := store.NewProfileStore(profiles)
	if err != nil {
		return nil, err
	}
	// Reading a route set or a policy set reads no channel or provider, and
	// decrypts nothing.
	channels, err := store.NewNotificationChannelStore(backend.Collection(persis.CollectionNotificationChannels), nil)
	if err != nil {
		return nil, err
	}
	notifications, err := store.NewNotificationStore(backend.Collection(persis.CollectionNotifications), channels, nil)
	if err != nil {
		return nil, err
	}
	providers, err := store.NewIncidentProviderStore(backend.Collection(persis.CollectionIncidentProviders), nil)
	if err != nil {
		return nil, err
	}
	incidents, err := store.NewIncidentStore(backend.Collection(persis.CollectionIncidents), providers)
	if err != nil {
		return nil, err
	}
	return &namespaceSettings{
		secrets:       backend.Collection(persis.CollectionSecrets),
		profiles:      profiles,
		profileStore:  profileStore,
		notifications: notifications,
		incidents:     incidents,
		views:         backend.Collection(persis.CollectionViews),
	}, nil
}
