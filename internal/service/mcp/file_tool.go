// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"

	daguapi "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/gitsync"
	frontendapi "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The files of the DAG directory, such as scripts, read and changed through
// the files API, which checks the caller's rights, the path, and the hash
// of the file, and records the audit.

// fileHashPattern matches the hash of a file as the files API gives it: the
// lowercase hex SHA-256 of its bytes.
var fileHashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

// readFile returns a file of the DAG directory: its hash and size, its text
// when it is text, and the name of the DAG that it holds.
func (svc *Service) readFile(ctx context.Context, rel string) (map[string]any, error) {
	file, err := svc.getFile(ctx, rel)
	if err != nil {
		return nil, err
	}
	data := map[string]any{"hash": file.Hash, "size": file.Size}
	if file.Content != nil {
		data["content"] = *file.Content
	}
	if file.Dag != nil {
		data["dag"] = *file.Dag
	}
	return data, nil
}

func (svc *Service) getFile(ctx context.Context, rel string) (daguapi.FileContentResponse, error) {
	resp, err := svc.apiIn(ctx).GetFile(ctx, daguapi.GetFileRequestObject{Params: daguapi.GetFileParams{Path: rel}})
	if err != nil {
		return daguapi.FileContentResponse{}, err
	}
	switch body := resp.(type) {
	case daguapi.GetFile200JSONResponse:
		return daguapi.FileContentResponse(body), nil
	case daguapi.GetFile400JSONResponse:
		return daguapi.FileContentResponse{}, fileRefusal(http.StatusBadRequest, daguapi.Error(body))
	case daguapi.GetFile404JSONResponse:
		return daguapi.FileContentResponse{}, fileRefusal(http.StatusNotFound, daguapi.Error(body))
	default:
		return daguapi.FileContentResponse{}, fmt.Errorf("unexpected file response %T", resp)
	}
}

// changeUpsertFile writes a file of the DAG directory. A file that Dagu
// loads as a DAG gets the checks of upsert_dag first.
func (svc *Service) changeUpsertFile(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	current, err := svc.getFile(ctx, input.Path)
	created := isAPINotFound(err)
	if err != nil && !created {
		return nil, nil, err
	}
	output := fileChangeOutput(input)
	output["created"] = created
	output["updated"] = !created
	output["contentBytes"] = len(input.Content)
	var warnings []map[string]any
	if current.Dag != nil {
		output["dagName"] = *current.Dag
		validation, dagWarnings, err := svc.checkDAGSpec(ctx, *current.Dag, input.Content)
		if err != nil {
			return nil, nil, err
		}
		output["errors"] = append([]string{}, validation.Errors...)
		if !validation.Valid {
			output["valid"] = false
			return resultWithLinks("File change is not valid; no changes were applied."), output, nil
		}
		if warnings = dagWarnings; len(warnings) > 0 {
			output["warnings"] = warnings
		}
	}
	if input.Mode == changeModePreview {
		return resultWithLinks(withWarnings("File change is valid. Re-run with mode=apply to write it.", warnings)), output, nil
	}

	body := &daguapi.PutFileJSONRequestBody{Content: input.Content}
	if input.Hash != "" {
		body.Hash = &input.Hash
	}
	resp, err := svc.apiIn(ctx).PutFile(ctx, daguapi.PutFileRequestObject{Params: daguapi.PutFileParams{Path: input.Path}, Body: body})
	written, err := putFileResult(resp, err, input.Path)
	if err != nil {
		return nil, nil, err
	}
	output["applied"] = true
	output["created"] = written.Created
	output["updated"] = !written.Created
	output["hash"] = written.Hash
	text := withGitData(output, "File change applied.", svc.changeGitData(ctx, nil, fileSyncItem(input.Path)))
	return resultWithLinks(withWarnings(text, warnings)), output, nil
}

func putFileResult(resp daguapi.PutFileResponseObject, err error, rel string) (daguapi.PutFileResponse, error) {
	if err != nil {
		return daguapi.PutFileResponse{}, staleFile(err, rel, "written")
	}
	switch body := resp.(type) {
	case daguapi.PutFile200JSONResponse:
		return daguapi.PutFileResponse(body), nil
	case daguapi.PutFile400JSONResponse:
		return daguapi.PutFileResponse{}, fileRefusal(http.StatusBadRequest, daguapi.Error(body))
	case daguapi.PutFile409JSONResponse:
		return daguapi.PutFileResponse{}, staleFile(fileRefusal(http.StatusConflict, daguapi.Error(body)), rel, "written")
	default:
		return daguapi.PutFileResponse{}, fmt.Errorf("unexpected file write response %T", resp)
	}
}

func (svc *Service) changeDeleteFile(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	current, err := svc.getFile(ctx, input.Path)
	if err != nil {
		return nil, nil, err
	}
	output := fileChangeOutput(input)
	if current.Dag != nil {
		output["dagName"] = *current.Dag
	}
	if input.Mode == changeModePreview {
		return resultWithLinks("File deletion is valid. Re-run with mode=apply to delete it."), output, nil
	}
	resp, err := svc.apiIn(ctx).DeleteFile(ctx, daguapi.DeleteFileRequestObject{
		Params: daguapi.DeleteFileParams{Path: input.Path, Hash: &input.Hash},
	})
	if err != nil {
		return nil, nil, staleFile(err, input.Path, "deleted")
	}
	switch body := resp.(type) {
	case daguapi.DeleteFile204Response:
	case daguapi.DeleteFile400JSONResponse:
		return nil, nil, fileRefusal(http.StatusBadRequest, daguapi.Error(body))
	case daguapi.DeleteFile404JSONResponse:
		return nil, nil, fileRefusal(http.StatusNotFound, daguapi.Error(body))
	case daguapi.DeleteFile409JSONResponse:
		return nil, nil, staleFile(fileRefusal(http.StatusConflict, daguapi.Error(body)), input.Path, "deleted")
	default:
		return nil, nil, fmt.Errorf("unexpected file delete response %T", resp)
	}
	output["applied"] = true
	text := withGitData(output, "File deletion applied.", svc.changeGitData(ctx, nil, fileSyncItem(input.Path)))
	return resultWithLinks(text), output, nil
}

func fileChangeOutput(input changeInput) map[string]any {
	output := map[string]any{
		"mode":       input.Mode,
		"type":       input.Type,
		"path":       input.Path,
		"valid":      true,
		"applied":    false,
		"references": defaultReferenceURIs(),
	}
	if input.Namespace != "" {
		output[fieldNamespace] = input.Namespace
	}
	return output
}

// fileSyncItem names the file at rel of the DAG directory.
func fileSyncItem(rel string) frontendapi.SyncItemRef {
	return frontendapi.SyncItemRef{Kind: gitsync.SyncItemKindFile, Name: rel}
}

// fileRefusal is the error of a request that the files API refused with a
// typed body.
func fileRefusal(status int, body daguapi.Error) error {
	return &frontendapi.Error{Code: body.Code, Message: body.Message, HTTPStatus: status}
}

// staleFile returns err, a refusal of the files API, with the next step for
// an agent when the file at rel is not the one that the call names by its
// hash. verb says what did not happen to the file.
func staleFile(err error, rel, verb string) error {
	apiErr, ok := errors.AsType[*frontendapi.Error](err)
	if !ok || apiErr.HTTPStatus != http.StatusConflict {
		return err
	}
	return &frontendapi.Error{
		Code:       apiErr.Code,
		HTTPStatus: http.StatusConflict,
		Message: rel + " changed or was deleted since it was read, or the call has no hash for it. Nothing was " + verb +
			". Read it again with dagu_read target=file, and send the hash of that read.",
	}
}

// isFileChangeType reports whether a change type changes a file of the DAG
// directory.
func isFileChangeType(changeType string) bool {
	return changeType == changeTypeUpsertFile || changeType == changeTypeDeleteFile
}
