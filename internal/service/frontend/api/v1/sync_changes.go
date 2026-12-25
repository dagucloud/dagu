// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/extauthz"
)

// Trailers that name who made a commit and through what. A caller's message
// may not hold them.
const (
	commitTrailerActor = "Dagu-Actor"
	commitTrailerVia   = "Dagu-Via"
)

// maxCommitClientNameLength bounds the client name a commit trailer quotes.
const maxCommitClientNameLength = 100

// trailerLine matches the first line of a git trailer, "Key: value", and
// trailerContinuation a line that continues one.
var (
	trailerLine         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*\s*:`)
	trailerContinuation = regexp.MustCompile(`^\s+\S`)
)

// SyncItemRef names a stored DAG, Wiki page, or skill whose sync items a
// change wrote or removed.
type SyncItemRef struct {
	// Kind is gitsync.SyncItemKindDAG, gitsync.SyncItemKindWikiPage,
	// gitsync.SyncItemKindWikiPageAsset, or gitsync.SyncItemKindSkill.
	Kind gitsync.SyncItemKind
	// Name is the DAG name, the Wiki page path, the path of the page whose
	// attachments an asset reference names, or the skill name followed,
	// for one file of it, by the file's path.
	Name string
	// Workspace is the Wiki workspace of a page, as the Wiki API takes it,
	// while namespaces are off.
	Workspace string
	// Tree selects every item under Name.
	Tree bool
}

// SyncChanges is the items to publish in one commit, and its message,
// which the commit's trailers follow.
type SyncChanges struct {
	Items   []gitsync.ItemRevision
	Message string
}

// SyncItemsData returns the sync items at refs as their files are now. It
// returns gitsync.ErrNotEnabled while git sync is off.
func (a *API) SyncItemsData(ctx context.Context, refs []SyncItemRef) ([]gitsync.ItemView, error) {
	if err := a.requireSyncAccess(ctx, a.requireSyncRead, extauthz.ActionSyncRead); err != nil {
		return nil, err
	}
	if err := a.requireSyncEnabled(); err != nil {
		return nil, err
	}
	selectors := make([]gitsync.ItemSelector, 0, len(refs))
	for _, ref := range refs {
		name := ref.Name
		if ref.Kind == gitsync.SyncItemKindWikiPage || ref.Kind == gitsync.SyncItemKindWikiPageAsset {
			workspace := ""
			if ref.Workspace != "" {
				param := api.Workspace(ref.Workspace)
				var err error
				if workspace, err = wikiTargetWorkspaceForParam(&param); err != nil {
					return nil, err
				}
			}
			scoped, err := scopedWikiPagePath(workspace, ref.Name)
			if err != nil {
				return nil, err
			}
			name = scoped
		}
		selectors = append(selectors, gitsync.ItemSelector{Kind: ref.Kind, Path: path.Clean(name), Tree: ref.Tree})
	}
	return a.syncService.Items(ctx, selectors)
}

// SyncItemRevisionsData returns the sync items with ids as their files are
// now. An ID that names no item is left out.
func (a *API) SyncItemRevisionsData(ctx context.Context, ids []string) ([]gitsync.ItemView, error) {
	if err := a.requireSyncAccess(ctx, a.requireSyncRead, extauthz.ActionSyncRead); err != nil {
		return nil, err
	}
	if err := a.requireSyncEnabled(); err != nil {
		return nil, err
	}
	selectors := make([]gitsync.ItemSelector, len(ids))
	for i, id := range ids {
		selectors[i] = gitsync.ItemSelector{Path: id}
	}
	return a.syncService.Items(ctx, selectors)
}

// SyncStatusData returns the git sync status of the namespace that ctx
// addresses, with its repository as git sync displays it.
func (a *API) SyncStatusData(ctx context.Context) (*gitsync.OverallStatus, error) {
	if err := a.requireSyncAccess(ctx, a.requireSyncRead, extauthz.ActionSyncRead); err != nil {
		return nil, err
	}
	if a.syncService == nil {
		return &gitsync.OverallStatus{Summary: gitsync.SummarySynced}, nil
	}
	status, err := a.syncService.GetStatus(ctx)
	if err != nil {
		return nil, err
	}
	status.Repository = gitsync.DisplayURL(status.Repository)
	return status, nil
}

// SyncItemDiffData returns one sync item's local and remote versions.
func (a *API) SyncItemDiffData(ctx context.Context, itemID string) (*gitsync.SyncItemDiff, error) {
	if err := a.requireSyncAccess(ctx, a.requireSyncRead, extauthz.ActionSyncRead); err != nil {
		return nil, err
	}
	if err := a.requireSyncEnabled(); err != nil {
		return nil, err
	}
	return a.syncService.GetSyncItemDiff(ctx, itemID)
}

// PlanSyncChanges returns what PublishSyncChanges would commit, with the
// message and trailers the commit would carry.
func (a *API) PlanSyncChanges(ctx context.Context, changes SyncChanges) (*gitsync.ChangePlan, string, error) {
	if err := a.requireSyncAccess(ctx, a.requireSyncWrite, extauthz.ActionSyncRead, extauthz.ActionSyncWrite); err != nil {
		return nil, "", err
	}
	if err := a.requireSyncEnabled(); err != nil {
		return nil, "", err
	}
	message, err := syncCommitMessage(ctx, changes.Message)
	if err != nil {
		return nil, "", err
	}
	plan, err := a.syncService.PlanChanges(ctx, gitsync.ChangeSet{Items: changes.Items, Message: message})
	if err != nil {
		return nil, "", err
	}
	return plan, message, nil
}

// PublishSyncChanges commits the items of changes in one commit, whose
// message ends with trailers that name the caller and the client, and
// pushes it.
func (a *API) PublishSyncChanges(ctx context.Context, changes SyncChanges) (*gitsync.ChangeResult, error) {
	if err := a.requireSyncAccess(ctx, a.requireSyncWrite, extauthz.ActionSyncRead, extauthz.ActionSyncWrite); err != nil {
		return nil, err
	}
	if err := a.requireSyncEnabled(); err != nil {
		return nil, err
	}
	message, err := syncCommitMessage(ctx, changes.Message)
	if err != nil {
		return nil, err
	}
	result, err := a.syncService.PublishChanges(ctx, gitsync.ChangeSet{Items: changes.Items, Message: message})
	if err != nil {
		return nil, err
	}
	a.logAudit(ctx, audit.CategoryGitSync, "sync_publish_changes", map[string]any{
		"message":   message,
		"item_ids":  itemRevisionIDs(changes.Items),
		"committed": result.Committed,
		"commit":    result.Commit,
	})
	return result, nil
}

// DiscardSyncItems restores items from the branch, or with dryRun returns
// what it would do.
func (a *API) DiscardSyncItems(ctx context.Context, items []gitsync.ItemRevision, dryRun bool) ([]gitsync.PlannedItem, error) {
	if err := a.requireSyncAccess(ctx, a.requireSyncWrite, extauthz.ActionSyncRead, extauthz.ActionSyncWrite); err != nil {
		return nil, err
	}
	if err := a.requireSyncEnabled(); err != nil {
		return nil, err
	}
	planned, err := a.syncService.DiscardItems(ctx, items, dryRun)
	if err != nil {
		return nil, err
	}
	if !dryRun {
		a.logAudit(ctx, audit.CategoryGitSync, "sync_discard", map[string]any{
			"item_ids": itemRevisionIDs(items),
		})
	}
	return planned, nil
}

// PreviewSyncPull returns the items a pull would change.
func (a *API) PreviewSyncPull(ctx context.Context) (*gitsync.PullPreview, error) {
	if err := a.requireSyncAccess(ctx, a.requireSyncPull, extauthz.ActionSyncRead, extauthz.ActionSyncWrite); err != nil {
		return nil, err
	}
	if err := a.requireSyncEnabled(); err != nil {
		return nil, err
	}
	return a.syncService.PreviewPull(ctx)
}

// PullSyncData pulls the branch, as the git sync page does.
func (a *API) PullSyncData(ctx context.Context) (*gitsync.SyncResult, error) {
	if err := a.requireSyncAccess(ctx, a.requireSyncPull, extauthz.ActionSyncRead, extauthz.ActionSyncWrite); err != nil {
		return nil, err
	}
	if err := a.requireSyncEnabled(); err != nil {
		return nil, err
	}
	return a.pullSync(ctx)
}

// pullSync pulls the branch and records it in the audit log.
func (a *API) pullSync(ctx context.Context) (*gitsync.SyncResult, error) {
	result, err := a.syncService.Pull(ctx)
	if err != nil {
		return nil, err
	}
	a.logAudit(ctx, audit.CategoryGitSync, "sync_pull", map[string]any{
		"synced":       result.Synced,
		"deleted":      result.Deleted,
		"modified":     result.Modified,
		"conflicts":    result.Conflicts,
		"suspended":    result.Suspended,
		"notSuspended": result.NotSuspended,
		"leftWebhooks": result.LeftWebhooks,
	})
	return result, nil
}

// requireSyncAccess runs check, the role check of the REST operations of
// git sync, then asks the external authorization policy for each of actions
// on the namespace ctx addresses, as its middleware asks of those operations.
// The methods that call it are outside REST, where that middleware asks
// only for the surface, such as mcp.use. Their writes return item content
// or revisions, so they ask for sync.read as well, as the role check of a
// write includes that of a read.
func (a *API) requireSyncAccess(ctx context.Context, check func(context.Context) error, actions ...extauthz.Action) error {
	if err := check(ctx); err != nil {
		return err
	}
	subject, ok := a.externalSubject(ctx)
	if !ok {
		return nil
	}
	resource := extauthz.NamespaceResource(externalNamespaceName(ctx))
	for _, action := range actions {
		if err := a.checkExternal(ctx, subject, action, resource); err != nil {
			return externalCheckError(err)
		}
	}
	return nil
}

// requireSyncEnabled returns gitsync.ErrNotEnabled while the server has no
// git sync. A git sync that is off refuses each call itself.
func (a *API) requireSyncEnabled() error {
	if a.syncService == nil {
		return gitsync.ErrNotEnabled
	}
	return nil
}

func itemRevisionIDs(items []gitsync.ItemRevision) []string {
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	return ids
}

// syncCommitMessage returns message followed by the trailers that name the
// caller and the client of ctx. It refuses an empty message and one that
// holds those trailers.
func syncCommitMessage(ctx context.Context, message string) (string, error) {
	message = strings.TrimSpace(message)
	if message == "" {
		return "", &gitsync.ValidationError{Field: "message", Message: "a commit message is required"}
	}
	for line := range strings.SplitSeq(message, "\n") {
		key, _, ok := strings.Cut(line, ":")
		key = strings.TrimSpace(key)
		if ok && (strings.EqualFold(key, commitTrailerActor) || strings.EqualFold(key, commitTrailerVia)) {
			return "", &gitsync.ValidationError{Field: "message",
				Message: fmt.Sprintf("the message may not hold the %s or %s trailer, which the server adds", commitTrailerActor, commitTrailerVia)}
		}
	}

	var trailers []string
	if actor := commitActor(ctx); actor != "" {
		trailers = append(trailers, commitTrailerActor+": "+actor)
	}
	trailers = append(trailers, commitTrailerVia+": "+commitVia(ctx))

	// Trailers belong in one block at the end, so a block the message ends
	// with, such as Co-authored-by, takes them.
	separator := "\n\n"
	paragraphs := strings.Split(message, "\n\n")
	if last := paragraphs[len(paragraphs)-1]; len(paragraphs) > 1 && isTrailerBlock(last) {
		separator = "\n"
	}
	return message + separator + strings.Join(trailers, "\n") + "\n", nil
}

// isTrailerBlock reports whether every line of paragraph is a trailer or
// continues the trailer before it.
func isTrailerBlock(paragraph string) bool {
	first := true
	for line := range strings.SplitSeq(paragraph, "\n") {
		if !trailerLine.MatchString(line) && (first || !trailerContinuation.MatchString(line)) {
			return false
		}
		first = false
	}
	return true
}

// commitActor returns who a request runs as: a user's name, or the kind
// and name of another subject such as a service account, or "" without
// authentication.
func commitActor(ctx context.Context) string {
	if source, ok := audit.SourceContextFromContext(ctx); ok && source.SubjectName != "" {
		switch source.SubjectType {
		case "", "user":
			return commitTrailerValue(source.SubjectName)
		case "service_account":
			return "service-account:" + commitTrailerValue(source.SubjectName)
		default:
			return commitTrailerValue(source.SubjectType + ":" + source.SubjectName)
		}
	}
	if user, ok := auth.UserFromContext(ctx); ok && user != nil {
		return commitTrailerValue(user.Username)
	}
	return ""
}

// commitVia returns the surface a request came through, such as mcp, and
// the client that sent it when the request names one.
func commitVia(ctx context.Context) string {
	source, _ := audit.SourceContextFromContext(ctx)
	via := "api"
	if source != nil && source.Surface != "" {
		via = commitTrailerValue(source.Surface)
	}
	if source != nil {
		if client := commitTrailerValue(source.ClientName); client != "" {
			if runes := []rune(client); len(runes) > maxCommitClientNameLength {
				client = string(runes[:maxCommitClientNameLength])
			}
			via += " (" + client + ")"
		}
	}
	return via
}

// commitTrailerValue returns value on one line, without control
// characters.
func commitTrailerValue(value string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value))
}
