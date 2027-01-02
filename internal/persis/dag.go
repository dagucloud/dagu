// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/pagination"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/dagucloud/dagu/v3/internal/textsearch"
	"github.com/dagucloud/dagu/v3/internal/workspace"
)

var (
	ErrDAGAlreadyExists = errors.New("DAG already exists")
	ErrDAGNotFound      = errors.New("DAG is not found")
	ErrDAGReadOnly      = errors.New("DAG definition is read-only")
	// ErrDAGBlocked reports a DAG file that exists but does not load until
	// its owner settles it, as one whose workspace label migration could
	// not place in a namespace. An error that matches it also matches
	// ErrDAGNotFound.
	ErrDAGBlocked = errors.New("DAG file is blocked from loading")
	// ErrOwnedElsewhere reports a file of a namespace's DAG directory that
	// belongs to another namespace or to the library.
	ErrOwnedElsewhere = errors.New("belongs to another namespace or to the library")
	// ErrDAGNameReserved reports a DAG name whose file would be a workflow
	// test file, which is never a DAG.
	ErrDAGNameReserved = errors.New("the .test suffix is reserved for workflow test files")
)

// ValidateNewDAGName returns an error that wraps ErrDAGNameReserved when a
// DAG created or renamed under name would be stored as a workflow test file.
func ValidateNewDAGName(name string) error {
	if spec.IsTestFile(fileutil.EnsureYAMLExtension(filepath.Base(name))) {
		return fmt.Errorf("DAG name %s: %w", name, ErrDAGNameReserved)
	}
	return nil
}

// DAGDefinition is a stored DAG specification.
type DAGDefinition struct {
	ID string
	// SourcePath is the optional path where the definition was authored.
	SourcePath string
	// EntryPath is the optional path a lookup found, before links are
	// followed to SourcePath.
	EntryPath string
	Source    []byte
}

// DAGListItem contains a stable storage identity, metadata, and suspension state.
type DAGListItem struct {
	ID string
	*ir.DAG
	Suspended bool
}

// DAGCatalog is the unfiltered set of stored DAG definitions. Item order is unspecified.
type DAGCatalog struct {
	Items  []DAGListItem
	Issues []string
}

// DAGDefinitionStore persists definitions and exposes their listing projection.
type DAGDefinitionStore interface {
	// Create and Rename return an error that wraps ErrDAGNameReserved for an
	// id that would name a workflow test file.
	Create(ctx context.Context, id string, source []byte) error
	// CreateFile runs write, which creates the file of the DAG called name
	// at relPath, a slash-separated path in the store's DAG directory, as
	// Create creates a DAG. It returns ErrDAGAlreadyExists, and does not run
	// write, when another file holds a DAG of that name. write must fail
	// when a file is at relPath.
	CreateFile(ctx context.Context, name, relPath string, write func() error) error
	Delete(ctx context.Context, id string) error
	// DeleteIfMatch is Delete for a source that is still the one with the
	// SHA-256 expectedSHA256, in hex, as UpdateIfMatch is Update.
	DeleteIfMatch(ctx context.Context, id, expectedSHA256 string) error
	// Discoverable reports whether the store lists a DAG file at relPath, a
	// slash-separated path in its DAG directory, once a file is there.
	Discoverable(relPath string) bool
	// DAGAt returns the name of the DAG whose file is at relPath, a
	// slash-separated path in the store's DAG directory, or "" when a lookup
	// of the DAG by its name finds no DAG or another file. It reads no DAG
	// file.
	DAGAt(ctx context.Context, relPath string) (string, error)
	// CheckVisible returns nil when the caller of ctx may see the file at
	// relPath, a slash-separated path in the store's DAG directory. A file
	// that belongs to another namespace or to the library gets an error that
	// wraps ErrOwnedElsewhere, and one that the DAG requests may hide from
	// the caller gets one that wraps os.ErrNotExist. It reads no file.
	CheckVisible(ctx context.Context, relPath string) error
	Get(ctx context.Context, id string) (DAGDefinition, error)
	// GetSaved is Get that never scans the DAG directories or writes the
	// listing it saved: a DAG that only a new listing would find is not
	// found.
	GetSaved(ctx context.Context, id string) (DAGDefinition, error)
	Update(ctx context.Context, id string, source []byte) error
	// UpdateIfMatch is Update for a source that is still the one with the
	// SHA-256 expectedSHA256, in hex. Otherwise it writes nothing and returns an
	// error that wraps ErrConflict. The check and the write are atomic for every
	// process that shares the store.
	UpdateIfMatch(ctx context.Context, id, expectedSHA256 string, source []byte) error
	// Rename fails with ErrDAGAlreadyExists when another DAG has the new name,
	// as NamesInUse finds it.
	Rename(ctx context.Context, oldID, newID string) error
	// WithFileLocks runs fn while holding the write lock of each DAG file at
	// paths, which a file that does not exist yet has too. Every write of the
	// store to one of the files waits until fn returns, in every process that
	// shares the store, so fn can check a file and then write or remove it
	// itself. fn returns soon: a lock held too long is taken over.
	WithFileLocks(ctx context.Context, paths []string, fn func() error) error
	GetMetadata(ctx context.Context, id string) (*ir.DAG, error)
	// MetadataByIDs returns the metadata of each DAG that an id names, by id.
	// An id that names no DAG, or a DAG whose metadata cannot be read, is
	// left out.
	MetadataByIDs(ctx context.Context, ids []string) (map[string]*ir.DAG, error)
	Catalog(ctx context.Context) (DAGCatalog, error)
	// CatalogIncludingSearchPaths is like Catalog but also includes DAG
	// definitions found under the store's additional search paths (for example
	// alt_dags_dir). Stores without additional search paths may return the same
	// result as Catalog.
	CatalogIncludingSearchPaths(ctx context.Context) (DAGCatalog, error)
	// ServiceDAGNames returns the names of the DAGs that set a restart policy.
	// It may read a listing saved earlier, so a definition changed outside the
	// store can count only after the next Catalog.
	ServiceDAGNames(ctx context.Context) ([]string, error)
	// SavedServiceDAGNames is ServiceDAGNames that never builds a listing: it
	// reports false when no saved listing can be read.
	SavedServiceDAGNames() ([]string, bool)
	// SavedServiceDAGs is SavedServiceDAGNames with the listing item of each
	// DAG instead of its name, leaving out the DAGs the caller of ctx may
	// not read, as Catalog does.
	SavedServiceDAGs(ctx context.Context) ([]DAGListItem, bool)
	// SavedActiveDAGs returns the listing items of the unsuspended scheduled or
	// service DAGs from the listing saved last, leaving out the DAGs the caller
	// of ctx may not read, as Catalog does. It never builds a listing and
	// reports false when no saved listing can be read or the base config
	// changed since the last listing.
	SavedActiveDAGs(ctx context.Context) ([]DAGListItem, bool)
	MigrateSuspensionState(ctx context.Context) error
	SetSuspended(ctx context.Context, id string, suspended bool) error
	IsSuspended(ctx context.Context, id string) (bool, error)
	// SuspensionSnapshot reads the suspensions once and returns a check that
	// answers as IsSuspended would at that read, for a caller that checks
	// many DAGs at once.
	SuspensionSnapshot(ctx context.Context) (func(ctx context.Context, id string) (bool, error), error)
	// CarrySuspension suspends the DAG newID since the same time when the DAG
	// oldID is suspended, and resumes none. Rename does so itself.
	CarrySuspension(ctx context.Context, oldID, newID string) error
	// CarryData is Carry of the store's DAGData. Rename moves the data itself.
	CarryData(ctx context.Context, oldID, newID string, keep, webhook bool) (drop func(context.Context) (webhookLeft bool), err error)
	// NamesInUse returns how other DAGs use the file name of each of ids, which
	// are paths in the DAG directory without an extension. A DAG that does not
	// load counts, and the file at the path except does not. It reads the DAG
	// directory, once for all ids.
	NamesInUse(ctx context.Context, ids []string, except string) (map[string]DAGNameUse, error)
	// SuspendedSince reports when the suspension of a DAG began, or false
	// when the DAG is not suspended. Suspending a suspended DAG keeps it.
	SuspendedSince(ctx context.Context, id string) (time.Time, bool, error)
}

// DAGNameUse says how other DAGs use the file name of a DAG.
type DAGNameUse int

const (
	// DAGNameFree is a name that no other DAG has.
	DAGNameFree DAGNameUse = iota
	// DAGNameHiding is a name that only a DAG in a search path or the library
	// has, which the DAG's file hides.
	DAGNameHiding
	// DAGNameTaken is a name that another DAG keeps.
	DAGNameTaken
)

// DAGData moves what is kept for a DAG under the name of its file, such as its
// settings, notifications, and webhook, when the DAG is renamed. The
// suspension is not part of it.
type DAGData interface {
	// Rename calls rename, which renames the DAG's file, and moves the data.
	// When either fails, both stay under oldName. What a deleted DAG left
	// under newName is removed, except its webhook: then nothing is renamed,
	// and the error wraps auth.ErrWebhookAlreadyExists.
	Rename(ctx context.Context, oldName, newName string, rename func() error) error
	// Carry gives newName a copy of the data, for a caller that renames the
	// file itself. It removes what a deleted DAG left under newName. With
	// keep, newName keeps what it has of its own instead.
	//
	// Once the file has its new name, drop takes the data from oldName, with
	// the pin and, when webhook is set, the webhook, neither of which Carry
	// copies. It reports whether oldName still has a webhook, as when newName
	// has one too.
	Carry(ctx context.Context, oldName, newName string, keep, webhook bool) (drop func(context.Context) (webhookLeft bool), err error)
}

// DAGLoadOptions controls how a DAG specification is built.
type DAGLoadOptions struct {
	// AllowBuildErrors returns a partially built DAG with its build errors attached.
	AllowBuildErrors bool
	// WithoutSchemaFetch leaves unread a params schema that a path or a URL
	// names; see spec.WithoutSchemaFetch.
	WithoutSchemaFetch bool
}

// DAGRepositoryOptions configures DAG specification loading.
type DAGRepositoryOptions struct {
	BaseConfigPath string
	// DAGsDir lets a definition that has no file find the skills directory.
	DAGsDir string
	// Calendars loads the calendar files that schedules name.
	Calendars *spec.CalendarSource
}

// DAGListOptions contains parameters for paginated DAG listing.
type DAGListOptions struct {
	Paginator  *pagination.Paginator
	Name       string
	Labels     []string
	ActiveOnly bool
	// OnlyServiceDAGs keeps the DAGs that set a restart policy.
	OnlyServiceDAGs bool
	// Saved, with OnlyServiceDAGs or ActiveOnly, takes the DAGs from the
	// listing that the store saved last, when it has one, and reads no DAG
	// file in List. ListIncludingSearchPaths always scans all search paths.
	// It can miss a definition changed outside the store since that listing.
	Saved             bool
	Sort              string
	Order             string
	Time              *time.Time
	NextRunProjection func(*ir.DAG, time.Time) time.Time
	WorkspaceFilter   *workspace.WorkspaceFilter
	// PinnedIDs holds DAG IDs listed before all other DAGs. Sort and Order
	// apply within the pinned and unpinned parts. Nil disables pinning.
	PinnedIDs map[string]struct{}
}

// DAGSearchOptions contains parameters for cursor-based DAG search.
type DAGSearchOptions struct {
	Cursor          string
	Limit           int
	Query           string
	MatchLimit      int
	Labels          []string
	WorkspaceFilter *workspace.WorkspaceFilter
}

// DAGMatchSearchOptions contains parameters for loading snippets from one DAG.
type DAGMatchSearchOptions struct {
	Cursor          string
	Limit           int
	Query           string
	Labels          []string
	WorkspaceFilter *workspace.WorkspaceFilter
}

// DAGGrepResult represents matches within one DAG definition.
type DAGGrepResult struct {
	Name    string
	DAG     *ir.DAG
	Matches []*textsearch.Match
}

// DAGSearchResult is a lightweight DAG search hit.
type DAGSearchResult struct {
	Name              string
	FileName          string
	Matches           []*textsearch.Match
	HasMoreMatches    bool
	NextMatchesCursor string
}
