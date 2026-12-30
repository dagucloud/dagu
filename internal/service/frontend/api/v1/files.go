// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/audit"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/dagfiles"
	"github.com/dagucloud/dagu/v3/internal/gitsync"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// maxFileContent is the size of the largest file whose text is returned.
const maxFileContent = 1 << 20

// ownPageDirs are the folders at the top of a DAG directory whose files
// have their own pages, as Git sync syncs them, with the names of the pages.
var ownPageDirs = []struct{ dir, page string }{
	{"wiki", "Wiki"},
	{spec.SkillsDirName, "skill"},
	{"calendars", "calendar"},
	{"a2a", "A2A agent"},
}

// ListFiles lists one folder of the DAG directory.
func (a *API) ListFiles(ctx context.Context, request api.ListFilesRequestObject) (api.ListFilesResponseObject, error) {
	if err := a.requireSyncRead(ctx); err != nil {
		return nil, err
	}
	rules, err := a.fileRules(ctx)
	if err != nil {
		return nil, err
	}
	folder := strings.Trim(valueOf(request.Params.Path), "/")
	if folder != "" {
		if err := a.checkShownFile(ctx, rules, folder, fs.ModeDir); err != nil {
			return nil, err
		}
	}
	entries, err := dagfiles.ReadDir(a.config.Paths.DAGsDir, folder)
	if folder == "" && errors.Is(err, fs.ErrNotExist) {
		entries, err = nil, nil // A namespace may have no DAG directory yet.
	}
	if err != nil {
		return nil, fileError(folder, err)
	}
	// The lookups of DAGs share one discovery of the DAG directory.
	ctx = persis.WithDAGLookupScope(ctx)
	listed := make([]api.FileEntry, 0, len(entries))
	for _, entry := range entries {
		rel := path.Join(folder, entry.Name)
		class := rules.Classify(rel, entry.Mode)
		if class == dagfiles.Hidden {
			continue
		}
		err := a.dagRepository.CheckVisible(ctx, rel)
		if errors.Is(err, persis.ErrOwnedElsewhere) || errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		item := api.FileEntry{Name: entry.Name, Ignored: class == dagfiles.Ignored}
		switch {
		case entry.Mode.IsDir():
			item.Type = api.FileEntryTypeDir
		case entry.Mode.IsRegular():
			item.Type = api.FileEntryTypeFile
			item.Size = new(entry.Size)
			name, err := a.dagRepository.DAGAt(ctx, rel)
			if err != nil {
				return nil, err
			}
			item.Dag = ptrOf(name)
		default:
			continue // A device, socket, or pipe.
		}
		listed = append(listed, item)
	}
	// Folders come first, as "dir" sorts before "file".
	slices.SortFunc(listed, func(x, y api.FileEntry) int {
		return cmp.Or(strings.Compare(string(x.Type), string(y.Type)), strings.Compare(x.Name, y.Name))
	})
	return api.ListFiles200JSONResponse{Entries: listed}, nil
}

// GetFile returns a file of the DAG directory. Its text needs the right to
// edit DAGs, as it may hold a password, but no right to write: a server
// where Git sync only pulls still returns it.
func (a *API) GetFile(ctx context.Context, request api.GetFileRequestObject) (api.GetFileResponseObject, error) {
	if err := a.requireWorkspaceWrite(ctx, ""); err != nil {
		return nil, err
	}
	rel, name, err := a.editableFile(ctx, request.Params.Path)
	if err != nil {
		return nil, err
	}
	file, err := dagfiles.Read(a.config.Paths.DAGsDir, rel, maxFileContent)
	if err != nil {
		return nil, fileError(rel, err)
	}
	resp := api.GetFile200JSONResponse{Hash: file.Hash, Size: file.Size}
	if file.Content != nil {
		resp.Content = new(string(file.Content))
	}
	if name != "" {
		resp.Dag = ptrOf(name)
	}
	return resp, nil
}

// PutFile saves a file of the DAG directory. A file that Dagu loads as a
// DAG is saved as a DAG is, with its checks and lock.
func (a *API) PutFile(ctx context.Context, request api.PutFileRequestObject) (api.PutFileResponseObject, error) {
	if err := a.requireDAGWriteForWorkspace(ctx, ""); err != nil {
		return nil, err
	}
	rel, name, err := a.editableFile(ctx, request.Params.Path)
	if err != nil {
		return nil, err
	}
	content, hash := []byte(request.Body.Content), valueOf(request.Body.Hash)
	if name != "" {
		return a.putDAGFile(ctx, rel, name, request.Body.Content, hash)
	}
	var dagName string
	if hash == "" {
		dagName = a.NewFileDAGName(rel)
	}
	if dagName != "" {
		if err := a.checkNewDAGFile(ctx, rel, dagName, content); err != nil {
			return nil, err
		}
	}
	var created bool
	write := func() (err error) {
		created, err = dagfiles.Write(a.config.Paths.DAGsDir, rel, content, hash)
		return err
	}
	if dagName != "" {
		err = a.dagRepository.CreateFile(ctx, dagName, rel, write)
	} else {
		err = a.withFileLock(ctx, rel, write)
	}
	if errors.Is(err, persis.ErrDAGAlreadyExists) {
		return nil, badFileRequest(fmt.Sprintf("%s would be the DAG %s, which another file holds already; rename the file", rel, dagName))
	}
	if err != nil {
		return nil, fileError(rel, err)
	}
	a.filesChanged(ctx)
	details := map[string]any{"path": rel}
	if dagName != "" {
		details["dag_name"] = dagName
		a.notifyDAGMutation(dagName)
	}
	a.logAudit(ctx, audit.CategoryDAG, "file_write", details)
	return api.PutFile200JSONResponse{Hash: contentSHA256(content), Created: created}, nil
}

// DeleteFile deletes a file of the DAG directory. A file that Dagu loads as
// a DAG is deleted as a DAG is.
func (a *API) DeleteFile(ctx context.Context, request api.DeleteFileRequestObject) (api.DeleteFileResponseObject, error) {
	if err := a.requireDAGWriteForWorkspace(ctx, ""); err != nil {
		return nil, err
	}
	rel, name, err := a.editableFile(ctx, request.Params.Path)
	if err != nil {
		return nil, err
	}
	hash := valueOf(request.Params.Hash)
	if name != "" {
		if hash == "" {
			return nil, conflictError(fmt.Sprintf("%s exists; read it and send its hash to delete it", rel))
		}
		err := a.deleteDAG(ctx, name, func() error {
			return a.dagRepository.DeleteIfMatch(ctx, name, hash)
		})
		if errors.Is(err, persis.ErrConflict) {
			return nil, conflictError(fmt.Sprintf("%s changed since it was read; read it again and redo the change", rel))
		}
		if err != nil {
			return nil, err
		}
		a.filesChanged(ctx)
		return api.DeleteFile204Response{}, nil
	}
	err = a.withFileLock(ctx, rel, func() error {
		return dagfiles.Remove(a.config.Paths.DAGsDir, rel, hash)
	})
	if err != nil {
		return nil, fileError(rel, err)
	}
	a.filesChanged(ctx)
	a.logAudit(ctx, audit.CategoryDAG, "file_delete", map[string]any{"path": rel})
	return api.DeleteFile204Response{}, nil
}

// putDAGFile saves the file at rel of the DAG called name through the save
// of DAGs, which checks the DAG and the hash under the lock of the file.
func (a *API) putDAGFile(ctx context.Context, rel, name, content, hash string) (api.PutFileResponseObject, error) {
	if hash == "" {
		return nil, conflictError(fmt.Sprintf("%s exists; read it and send its hash to replace it", rel))
	}
	// UpdateDAGSpec answers 500 for text that is no YAML, so it is checked
	// here first.
	if _, err := a.loadDAGFile(ctx, rel, name, []byte(content)); err != nil {
		return nil, err
	}
	resp, err := a.UpdateDAGSpec(ctx, api.UpdateDAGSpecRequestObject{
		FileName: name,
		Body:     &api.UpdateDAGSpecJSONRequestBody{Spec: content, ExpectedSha256: &hash},
	})
	if err != nil {
		return nil, err
	}
	switch resp := resp.(type) {
	case api.UpdateDAGSpec409JSONResponse:
		return api.PutFile409JSONResponse(resp), nil
	case api.UpdateDAGSpec200JSONResponse:
		if len(resp.Errors) > 0 {
			return nil, invalidDAGFile(rel, strings.Join(resp.Errors, "; "))
		}
		a.filesChanged(ctx)
		return api.PutFile200JSONResponse{Hash: resp.Sha256, Created: false}, nil
	}
	return nil, fmt.Errorf("unexpected response %T to the save of DAG %s", resp, name)
}

// NewFileDAGName returns the name of the DAG that a new file at rel of the
// DAG directory is, or "" when Dagu does not load such a file as a DAG.
func (a *API) NewFileDAGName(rel string) string {
	if !a.dagRepository.Discoverable(rel) {
		return ""
	}
	return fileutil.TrimYAMLFileExtension(path.Base(rel))
}

// checkNewDAGFile checks content, which is to be a new file at rel that Dagu
// loads as the DAG called name, as the creation of a DAG does.
func (a *API) checkNewDAGFile(ctx context.Context, rel, name string, content []byte) error {
	invalid := func(format string, args ...any) error {
		return &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    fmt.Sprintf("%s would be the DAG %s, which ", rel, name) + fmt.Sprintf(format, args...),
		}
	}
	if err := ir.ValidateDAGName(name); err != nil {
		return invalid("is not a valid name: %v", err)
	}
	if err := persis.ValidateNewDAGName(name); err != nil {
		return invalid("is not a valid name: %v", err)
	}
	if other, err := a.dagRepository.Locate(ctx, name); err == nil && !a.isDAGsDirFile(other, rel) {
		return invalid("is in %s already; rename the file", other)
	}
	if err := a.requireExternalWorkflowWrite(ctx, name); err != nil {
		return err
	}
	dag, err := a.loadDAGFile(ctx, rel, name, content)
	if err != nil {
		return err
	}
	return a.requireDAGWriteForWorkspace(ctx, dagWorkspaceName(dag))
}

// loadDAGFile loads content, the text of the file at rel, as the DAG called
// name, as the creation of a DAG does, and refuses it when it is not valid.
func (a *API) loadDAGFile(ctx context.Context, rel, name string, content []byte) (*ir.DAG, error) {
	dag, err := a.dagRepository.LoadSpec(ctx, content, name, persis.DAGLoadOptions{})
	if errs, ok := errors.AsType[ir.ErrorList](err); ok {
		return nil, invalidDAGFile(rel, strings.Join(errs.ToStringList(), "; "))
	}
	if err != nil {
		return nil, invalidDAGFile(rel, err.Error())
	}
	return dag, nil
}

// withFileLock runs fn while holding the lock that each save of the file at
// rel takes, the one of the saves of DAGs, so that no save lands between
// the check of a hash and the write.
func (a *API) withFileLock(ctx context.Context, rel string, fn func() error) error {
	abs := filepath.Join(a.config.Paths.DAGsDir, filepath.FromSlash(rel))
	return a.dagRepository.WithFileLocks(ctx, []string{abs}, fn)
}

// isDAGsDirFile reports whether abs is the file at rel of the DAG directory.
func (a *API) isDAGsDirFile(abs, rel string) bool {
	dir, err := filepath.Abs(a.config.Paths.DAGsDir)
	return err == nil && filepath.Clean(abs) == filepath.Join(dir, filepath.FromSlash(rel))
}

// editableFile returns the path of a file of the DAG directory that the
// files requests read and write, and the name of the DAG whose file it is,
// or the error that refuses it. A DAG's file needs what the requests of the
// DAG need from the policy of external authorization.
func (a *API) editableFile(ctx context.Context, rel string) (string, string, error) {
	rules, err := a.fileRules(ctx)
	if err != nil {
		return "", "", err
	}
	if err := a.checkShownFile(ctx, rules, rel, 0); err != nil {
		return "", "", err
	}
	if page := a.ownPage(rel); page != "" {
		return "", "", badFileRequest(fmt.Sprintf("%s is edited on the %s page", rel, page))
	}
	name, err := a.dagRepository.DAGAt(ctx, rel)
	if err != nil {
		return "", "", err
	}
	if name != "" {
		if err := a.requireExternalWorkflowWrite(ctx, name); err != nil {
			return "", "", err
		}
	}
	return rel, name, nil
}

// checkShownFile refuses rel, a file or folder of the given mode, when it
// leaves the DAG directory, is never shown, or is not the caller's to see,
// as a file of another namespace is. Each request passes here, so
// a path that it lets through names its file as on disk and through no
// link: the one path that the locks and checks of the file know.
func (a *API) checkShownFile(ctx context.Context, rules *dagfiles.Rules, rel string, mode fs.FileMode) error {
	if err := dagfiles.CheckPath(rel); err != nil {
		return badFileRequest(err.Error())
	}
	if rules.Classify(rel, mode) == dagfiles.Hidden {
		return badFileRequest(fmt.Sprintf("%s is never shown or written, as it may hold a secret or belongs to Git or the system", rel))
	}
	if err := dagfiles.CheckExisting(a.config.Paths.DAGsDir, rel); err != nil {
		return fileError(rel, err)
	}
	err := a.dagRepository.CheckVisible(ctx, rel)
	if errors.Is(err, persis.ErrOwnedElsewhere) {
		return badFileRequest(err.Error())
	}
	if err != nil {
		return fileError(rel, err)
	}
	return nil
}

// ownPage returns the page on which the file at rel is edited, or "" for a
// file edited with the files requests.
func (a *API) ownPage(rel string) string {
	if top, _, nested := strings.Cut(rel, "/"); nested {
		for _, own := range ownPageDirs {
			if strings.EqualFold(top, own.dir) {
				return own.page
			}
		}
	}
	paths := a.config.Paths
	abs := filepath.Join(paths.DAGsDir, filepath.FromSlash(rel))
	if paths.BaseConfig != "" && filepath.Clean(paths.BaseConfig) == abs {
		return "base config"
	}
	// The default namespace may keep these folders elsewhere in its DAG
	// directory.
	for _, own := range []struct{ dir, page string }{
		{paths.WikiDir, "Wiki"},
		{paths.CalendarsDir, "calendar"},
		{paths.A2ADir, "A2A agent"},
	} {
		if own.dir != "" && pathWithin(abs, own.dir) {
			return own.page
		}
	}
	return ""
}

// pathWithin reports whether path is dir or lies in it.
func pathWithin(path, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

// fileRules returns the rules that classify the files of the DAG directory.
// While Git sync runs, the .gitignore files of its clone above the synced
// folder count too. A Git sync that is off or fails has only the rules of
// the DAG directory.
func (a *API) fileRules(ctx context.Context) (*dagfiles.Rules, error) {
	if a.syncService != nil {
		rules, err := a.syncService.FileRules(ctx)
		if err == nil {
			return rules, nil
		}
		if !errors.Is(err, gitsync.ErrNotEnabled) {
			logger.Warn(ctx, "Classifying files without the .gitignore files of the Git sync clone", tag.Error(err))
		}
	}
	return dagfiles.New(a.config.Paths.DAGsDir, "", "")
}

// filesChanged tells Git sync that a file of the DAG directory was saved or
// deleted, so that its next status shows the change.
func (a *API) filesChanged(ctx context.Context) {
	if a.syncService != nil {
		a.syncService.FilesChanged(ctx)
	}
}

// fileError returns the API error for err, an error of a request for the
// file or folder at rel.
func fileError(rel string, err error) error {
	switch {
	case errors.Is(err, dagfiles.ErrConflict):
		return conflictError(err.Error())
	case errors.Is(err, fs.ErrNotExist):
		return &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: fmt.Sprintf("nothing is at %s", rel)}
	case errors.Is(err, dagfiles.ErrInvalidPath),
		errors.Is(err, dagfiles.ErrLink),
		errors.Is(err, dagfiles.ErrNotFile),
		errors.Is(err, dagfiles.ErrNotDir),
		errors.Is(err, dagfiles.ErrSpelling):
		return badFileRequest(err.Error())
	}
	return err
}

// invalidDAGFile refuses the save of the DAG file at rel for the reason.
func invalidDAGFile(rel, reason string) *Error {
	return badFileRequest(fmt.Sprintf("%s is not a valid DAG, so it was not saved: %s", rel, reason))
}

func conflictError(message string) *Error {
	return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: message}
}

func badFileRequest(message string) *Error {
	return &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeBadRequest, Message: message}
}

// contentSHA256 returns the lowercase hex SHA-256 of content.
func contentSHA256(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}
