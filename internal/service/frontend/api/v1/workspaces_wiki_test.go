// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"testing"

	apigen "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/wiki"
	workspacepkg "github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpdateWorkspaceMovesWikiPages(t *testing.T) {
	t.Parallel()
	wikiStore := &mockWikiStore{pages: map[string]*wiki.Page{
		"ops/runbook": {ID: "ops/runbook", Title: "runbook", Content: "content"},
	}}
	workspaceStore := &mockWorkspaceStore{workspaces: []*workspacepkg.Workspace{
		{ID: "workspace-id", Name: "ops"},
	}}
	setup := newWikiPageTestSetupWithStore(t, wikiStore, workspaceStore)
	newName := apigen.WorkspaceName("platform")

	response, err := setup.api.UpdateWorkspace(adminCtx(), apigen.UpdateWorkspaceRequestObject{
		WorkspaceId: "workspace-id",
		Body:        &apigen.UpdateWorkspaceRequest{Name: &newName},
	})
	require.NoError(t, err)
	assert.IsType(t, apigen.UpdateWorkspace200JSONResponse{}, response)
	assert.NotContains(t, wikiStore.pages, "ops/runbook")
	assert.Equal(t, "content", wikiStore.pages["platform/runbook"].Content)
	require.Len(t, workspaceStore.workspaces, 1)
	assert.Equal(t, "platform", workspaceStore.workspaces[0].Name)
}

func TestUpdateWorkspaceRestoresWikiPagesWhenUpdateFails(t *testing.T) {
	t.Parallel()
	wikiStore := &mockWikiStore{pages: map[string]*wiki.Page{
		"ops/runbook": {ID: "ops/runbook", Title: "runbook", Content: "content"},
	}}
	workspaceStore := &mockWorkspaceStore{
		workspaces: []*workspacepkg.Workspace{{ID: "workspace-id", Name: "ops"}},
		updateErr:  errForced,
	}
	setup := newWikiPageTestSetupWithStore(t, wikiStore, workspaceStore)
	newName := apigen.WorkspaceName("platform")

	_, err := setup.api.UpdateWorkspace(adminCtx(), apigen.UpdateWorkspaceRequestObject{
		WorkspaceId: "workspace-id",
		Body:        &apigen.UpdateWorkspaceRequest{Name: &newName},
	})
	require.ErrorIs(t, err, errForced)
	assert.Equal(t, "content", wikiStore.pages["ops/runbook"].Content)
	assert.NotContains(t, wikiStore.pages, "platform/runbook")
}

func TestUpdateWorkspaceRejectsOccupiedWikiPagePath(t *testing.T) {
	t.Parallel()
	wikiStore := &mockWikiStore{pages: map[string]*wiki.Page{
		"ops/runbook":     {ID: "ops/runbook", Title: "runbook", Content: "source content"},
		"platform/readme": {ID: "platform/readme", Title: "readme", Content: "target content"},
	}}
	workspaceStore := &mockWorkspaceStore{workspaces: []*workspacepkg.Workspace{
		{ID: "workspace-id", Name: "ops"},
	}}
	setup := newWikiPageTestSetupWithStore(t, wikiStore, workspaceStore)
	newName := apigen.WorkspaceName("platform")

	response, err := setup.api.UpdateWorkspace(adminCtx(), apigen.UpdateWorkspaceRequestObject{
		WorkspaceId: "workspace-id",
		Body:        &apigen.UpdateWorkspaceRequest{Name: &newName},
	})
	require.NoError(t, err)
	assert.IsType(t, apigen.UpdateWorkspace409JSONResponse{}, response)
	assert.Equal(t, "source content", wikiStore.pages["ops/runbook"].Content)
	assert.Equal(t, "target content", wikiStore.pages["platform/readme"].Content)
	require.Len(t, workspaceStore.workspaces, 1)
	assert.Equal(t, "ops", workspaceStore.workspaces[0].Name)
}

func TestDeleteWorkspaceRequiresWikiPagesToBeRemoved(t *testing.T) {
	t.Parallel()
	wikiStore := &mockWikiStore{pages: map[string]*wiki.Page{
		"ops/runbook": {ID: "ops/runbook", Title: "runbook", Content: "content"},
	}}
	workspaceStore := &mockWorkspaceStore{workspaces: []*workspacepkg.Workspace{
		{ID: "workspace-id", Name: "ops"},
	}}
	setup := newWikiPageTestSetupWithStore(t, wikiStore, workspaceStore)

	response, err := setup.api.DeleteWorkspace(adminCtx(), apigen.DeleteWorkspaceRequestObject{
		WorkspaceId: "workspace-id",
	})
	require.NoError(t, err)
	assert.IsType(t, apigen.DeleteWorkspace409JSONResponse{}, response)
	assert.Contains(t, wikiStore.pages, "ops/runbook")
	require.Len(t, workspaceStore.workspaces, 1)
}

// A wiki folder deployed before its workspace exists, such as one kept in
// git with the DAGs, becomes that workspace's wiki.
func TestCreateWorkspaceAdoptsWikiFolder(t *testing.T) {
	t.Parallel()
	wikiStore := &mockWikiStore{pages: map[string]*wiki.Page{
		"ops/etl/runbook": {ID: "ops/etl/runbook", Title: "runbook", Content: "content"},
		"public":          {ID: "public", Title: "public", Content: "public"},
	}}
	workspaceStore := &mockWorkspaceStore{}
	setup := newWikiPageTestSetupWithStore(t, wikiStore, workspaceStore)

	response, err := setup.api.CreateWorkspace(adminCtx(), apigen.CreateWorkspaceRequestObject{
		Body: &apigen.CreateWorkspaceRequest{Name: "ops"},
	})
	require.NoError(t, err)
	assert.IsType(t, apigen.CreateWorkspace201JSONResponse{}, response)
	require.Len(t, workspaceStore.workspaces, 1)

	assert.Equal(t, []string{"etl/runbook"}, listWikiPageIDs(t, setup, "ops"))
	assert.Equal(t, []string{"public"}, listWikiPageIDs(t, setup, "default"))
}

func TestCreateWorkspaceRejectsWikiPage(t *testing.T) {
	t.Parallel()
	wikiStore := &mockWikiStore{pages: map[string]*wiki.Page{
		"ops": {ID: "ops", Title: "ops", Content: "content"},
	}}
	workspaceStore := &mockWorkspaceStore{}
	setup := newWikiPageTestSetupWithStore(t, wikiStore, workspaceStore)

	response, err := setup.api.CreateWorkspace(adminCtx(), apigen.CreateWorkspaceRequestObject{
		Body: &apigen.CreateWorkspaceRequest{Name: "ops"},
	})
	require.NoError(t, err)
	assert.IsType(t, apigen.CreateWorkspace409JSONResponse{}, response)
	assert.Empty(t, workspaceStore.workspaces)
}

// Visibility matches the stored folder name exactly, so a folder that only
// matches by letter case, or a symlink, cannot become the workspace wiki.
func TestCreateWorkspaceRejectsInexactWikiFolder(t *testing.T) {
	t.Parallel()
	wikiStore := &mockWikiStore{
		pages: map[string]*wiki.Page{
			"Ops/runbook": {ID: "Ops/runbook", Title: "runbook", Content: "content"},
		},
		inexactDirectories: map[string]string{"ops": "Ops"},
	}
	workspaceStore := &mockWorkspaceStore{}
	setup := newWikiPageTestSetupWithStore(t, wikiStore, workspaceStore)

	response, err := setup.api.CreateWorkspace(adminCtx(), apigen.CreateWorkspaceRequestObject{
		Body: &apigen.CreateWorkspaceRequest{Name: "ops"},
	})
	require.NoError(t, err)
	assert.IsType(t, apigen.CreateWorkspace409JSONResponse{}, response)
	assert.Empty(t, workspaceStore.workspaces)
}

func TestUpdateWorkspaceRejectsInexactWikiFolder(t *testing.T) {
	t.Parallel()
	wikiStore := &mockWikiStore{
		pages: map[string]*wiki.Page{
			"Platform/readme": {ID: "Platform/readme", Title: "readme", Content: "content"},
		},
		inexactDirectories: map[string]string{"platform": "Platform"},
	}
	workspaceStore := &mockWorkspaceStore{workspaces: []*workspacepkg.Workspace{
		{ID: "workspace-id", Name: "ops"},
	}}
	setup := newWikiPageTestSetupWithStore(t, wikiStore, workspaceStore)
	newName := apigen.WorkspaceName("platform")

	response, err := setup.api.UpdateWorkspace(adminCtx(), apigen.UpdateWorkspaceRequestObject{
		WorkspaceId: "workspace-id",
		Body:        &apigen.UpdateWorkspaceRequest{Name: &newName},
	})
	require.NoError(t, err)
	assert.IsType(t, apigen.UpdateWorkspace409JSONResponse{}, response)
	assert.Equal(t, "ops", workspaceStore.workspaces[0].Name)
}

// A folder that only matches the workspace name by letter case, or a
// symlink, is not the workspace's wiki, so a rename leaves it in place.
func TestUpdateWorkspaceKeepsInexactWikiFolder(t *testing.T) {
	t.Parallel()
	wikiStore := &mockWikiStore{
		pages: map[string]*wiki.Page{
			"Ops/runbook": {ID: "Ops/runbook", Title: "runbook", Content: "content"},
		},
		inexactDirectories: map[string]string{"ops": "Ops"},
	}
	workspaceStore := &mockWorkspaceStore{workspaces: []*workspacepkg.Workspace{
		{ID: "workspace-id", Name: "ops"},
	}}
	setup := newWikiPageTestSetupWithStore(t, wikiStore, workspaceStore)
	newName := apigen.WorkspaceName("platform")

	response, err := setup.api.UpdateWorkspace(adminCtx(), apigen.UpdateWorkspaceRequestObject{
		WorkspaceId: "workspace-id",
		Body:        &apigen.UpdateWorkspaceRequest{Name: &newName},
	})
	require.NoError(t, err)
	assert.IsType(t, apigen.UpdateWorkspace200JSONResponse{}, response)
	assert.Equal(t, "platform", workspaceStore.workspaces[0].Name)
	assert.Contains(t, wikiStore.pages, "Ops/runbook")
	assert.NotContains(t, wikiStore.pages, "platform/runbook")
}

// Renaming a workspace that has no wiki folder onto an existing wiki folder
// adopts that folder, as creating the workspace would.
func TestUpdateWorkspaceAdoptsWikiFolder(t *testing.T) {
	t.Parallel()
	wikiStore := &mockWikiStore{pages: map[string]*wiki.Page{
		"platform/readme": {ID: "platform/readme", Title: "readme", Content: "content"},
	}}
	workspaceStore := &mockWorkspaceStore{workspaces: []*workspacepkg.Workspace{
		{ID: "workspace-id", Name: "ops"},
	}}
	setup := newWikiPageTestSetupWithStore(t, wikiStore, workspaceStore)
	newName := apigen.WorkspaceName("platform")

	response, err := setup.api.UpdateWorkspace(adminCtx(), apigen.UpdateWorkspaceRequestObject{
		WorkspaceId: "workspace-id",
		Body:        &apigen.UpdateWorkspaceRequest{Name: &newName},
	})
	require.NoError(t, err)
	assert.IsType(t, apigen.UpdateWorkspace200JSONResponse{}, response)
	assert.Equal(t, []string{"readme"}, listWikiPageIDs(t, setup, "platform"))
	assert.Empty(t, listWikiPageIDs(t, setup, "default"))
}

func TestUpdateWorkspaceRejectsWikiPage(t *testing.T) {
	t.Parallel()
	wikiStore := &mockWikiStore{pages: map[string]*wiki.Page{
		"platform": {ID: "platform", Title: "platform", Content: "content"},
	}}
	workspaceStore := &mockWorkspaceStore{workspaces: []*workspacepkg.Workspace{
		{ID: "workspace-id", Name: "ops"},
	}}
	setup := newWikiPageTestSetupWithStore(t, wikiStore, workspaceStore)
	newName := apigen.WorkspaceName("platform")

	response, err := setup.api.UpdateWorkspace(adminCtx(), apigen.UpdateWorkspaceRequestObject{
		WorkspaceId: "workspace-id",
		Body:        &apigen.UpdateWorkspaceRequest{Name: &newName},
	})
	require.NoError(t, err)
	assert.IsType(t, apigen.UpdateWorkspace409JSONResponse{}, response)
	assert.Equal(t, "ops", workspaceStore.workspaces[0].Name)
}

// listWikiPageIDs returns the page IDs that a flat list shows for the given
// workspace selection.
func listWikiPageIDs(t *testing.T, setup *wikiTestSetup, workspace string) []string {
	t.Helper()
	selection := apigen.Workspace(workspace)
	flat := true
	response, err := setup.api.ListWikiPages(adminCtx(), apigen.ListWikiPagesRequestObject{
		Params: apigen.ListWikiPagesParams{
			Workspace: &selection,
			Flat:      &flat,
			Page:      new(1),
			PerPage:   new(100),
		},
	})
	require.NoError(t, err)
	list, ok := response.(apigen.ListWikiPages200JSONResponse)
	require.True(t, ok)
	require.NotNil(t, list.Items)
	ids := make([]string, 0, len(*list.Items))
	for _, item := range *list.Items {
		ids = append(ids, item.Id)
	}
	return ids
}
