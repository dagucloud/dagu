// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/persis/file/migration"
)

// GetNamespacesMigrationReport returns the report that the migration to
// namespaces recorded. Admin only.
func (a *API) GetNamespacesMigrationReport(
	ctx context.Context, _ api.GetNamespacesMigrationReportRequestObject,
) (api.GetNamespacesMigrationReportResponseObject, error) {
	if _, err := a.namespacesAdmin(ctx); err != nil {
		return nil, err
	}
	report, found, err := migration.ReadReport(a.config)
	if err != nil {
		return nil, fmt.Errorf("read the migration report: %w", err)
	}
	if !found {
		return nil, &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: "this install has no migration report"}
	}
	return api.GetNamespacesMigrationReport200JSONResponse(toAPIMigrationReport(report)), nil
}

func toAPIMigrationReport(report *migration.Report) api.MigrationReport {
	resp := api.MigrationReport{
		Namespaces: make([]api.MigrationReportNamespace, 0, len(report.Namespaces)),
		Moves:      make([]api.MigrationReportMove, 0, len(report.Moves)),
		Attention:  make([]api.MigrationAttentionGroup, 0, len(report.Attention)),
	}
	for _, p := range report.Namespaces {
		resp.Namespaces = append(resp.Namespaces, api.MigrationReportNamespace{
			Name:               p.Name,
			DisplayName:        p.DisplayName,
			Files:              nonNil(p.Files),
			BaseConfig:         nonNil(p.BaseConfig),
			BaseConfigV2Order:  p.BaseConfigV2Order,
			StateDir:           p.StateDir,
			RunsDir:            p.RunsDir,
			LogDir:             p.LogDir,
			ArtifactDir:        p.ArtifactDir,
			RunWorkDir:         p.RunWorkDir,
			Secrets:            p.Secrets,
			ProfileDefaults:    p.ProfileDefaults,
			NotificationRoutes: p.NotificationRoutes,
			IncidentPolicies:   p.IncidentPolicies,
			Views:              p.Views,
		})
	}
	for _, mv := range report.Moves {
		move := api.MigrationReportMove{From: mv.From, To: mv.To}
		if len(mv.Stays) > 0 {
			move.Stays = &mv.Stays
		}
		if mv.Note != "" {
			move.Note = &mv.Note
		}
		resp.Moves = append(resp.Moves, move)
	}
	for _, group := range report.Attention {
		resp.Attention = append(resp.Attention, api.MigrationAttentionGroup{
			Kind:   api.MigrationAttentionGroupKind(group.Kind),
			Title:  group.Title,
			Action: group.Action,
			Items:  nonNil(group.Items),
		})
	}
	return resp
}
