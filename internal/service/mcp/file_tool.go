// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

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
// loads as a DAG, also a new one, gets the checks of upsert_dag first.
func (svc *Service) changeUpsertFile(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	current, err := svc.getFile(ctx, input.Path)
	created := isAPINotFound(err)
	if err != nil && !created {
		return nil, nil, err
	}
	// A file that is not there has no hash, as a call that creates one.
	if input.Hash != current.Hash {
		return nil, nil, staleFile(input.Path, "written")
	}
	output := fileChangeOutput(input)
	output["created"] = created
	output["updated"] = !created
	output["contentBytes"] = len(input.Content)
	var dagName string
	if current.Dag != nil {
		dagName = *current.Dag
	} else if created {
		dagName = svc.apiIn(ctx).NewFileDAGName(input.Path)
	}
	var warnings []map[string]any
	if dagName != "" {
		output["dagName"] = dagName
		validation, dagWarnings, err := svc.checkDAGSpec(ctx, dagName, input.Content)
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
	git := pinFileReceipt(svc.changeGitData(ctx, nil, fileSyncItem(input.Path)), input.Path, writtenRevision(written.Hash))
	text := withWarnings(withGitData(output, "File change applied.", git), warnings)
	return resultWithLinks(withFileReceipt(text, output)), output, nil
}

func putFileResult(resp daguapi.PutFileResponseObject, err error, rel string) (daguapi.PutFileResponse, error) {
	if err == nil {
		switch body := resp.(type) {
		case daguapi.PutFile200JSONResponse:
			return daguapi.PutFileResponse(body), nil
		case daguapi.PutFile400JSONResponse:
			err = fileRefusal(http.StatusBadRequest, daguapi.Error(body))
		case daguapi.PutFile409JSONResponse:
			err = fileRefusal(http.StatusConflict, daguapi.Error(body))
		default:
			return daguapi.PutFileResponse{}, fmt.Errorf("unexpected file write response %T", resp)
		}
	}
	if apiErr, ok := errors.AsType[*frontendapi.Error](err); ok && apiErr.HTTPStatus == http.StatusBadRequest {
		// An invalid DAG is refused with the lines of the text around its error.
		return daguapi.PutFileResponse{}, unauditedMessage{apiErr}
	}
	return daguapi.PutFileResponse{}, refusedChange(err, rel, "written")
}

func (svc *Service) changeDeleteFile(ctx context.Context, input changeInput) (*mcpsdk.CallToolResult, map[string]any, error) {
	current, err := svc.getFile(ctx, input.Path)
	if err != nil {
		return nil, nil, err
	}
	if input.Hash != current.Hash {
		return nil, nil, staleFile(input.Path, "deleted")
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
	if err == nil {
		switch body := resp.(type) {
		case daguapi.DeleteFile204Response:
		case daguapi.DeleteFile400JSONResponse:
			err = fileRefusal(http.StatusBadRequest, daguapi.Error(body))
		case daguapi.DeleteFile404JSONResponse:
			err = fileRefusal(http.StatusNotFound, daguapi.Error(body))
		case daguapi.DeleteFile409JSONResponse:
			err = fileRefusal(http.StatusConflict, daguapi.Error(body))
		default:
			err = fmt.Errorf("unexpected file delete response %T", resp)
		}
	}
	if err != nil {
		return nil, nil, refusedChange(err, input.Path, "deleted")
	}
	output["applied"] = true
	deleted := func(revision string) bool { return revision == gitsync.RevisionDeleted }
	git := pinFileReceipt(svc.changeGitData(ctx, nil, fileSyncItem(input.Path)), input.Path, deleted)
	text := withGitData(output, "File deletion applied.", git)
	return resultWithLinks(withFileReceipt(text, output)), output, nil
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

// pinFileReceipt returns git, the git field of a change of the file at rel,
// when each of its items is as the change left the file, which asLeft tells
// by the revision of the item. Otherwise somebody changed the file since, and
// publishing the items would commit an edit that the caller has not read.
func pinFileReceipt(git map[string]any, rel string, asLeft func(revision string) bool) map[string]any {
	items, _ := git["items"].([]map[string]any)
	for _, item := range items {
		if revision, _ := item["revision"].(string); !asLeft(revision) {
			return map[string]any{"error": rel + " changed after this change, so its git item is left out: publishing it " +
				"would commit an edit that you have not read. Read it again with dagu_read target=file."}
		}
	}
	return git
}

// writtenRevision reports whether a revision of git sync is of the bytes
// whose SHA-256 is hash, as the files API answers a write: "sha256:" and the
// hash, with "+x" for a file that keeps its execute bit.
func writtenRevision(hash string) func(revision string) bool {
	return func(revision string) bool {
		content, _ := strings.CutSuffix(revision, "+x")
		return content == "sha256:"+hash
	}
}

// withFileReceipt adds to text the fields of output that the next call
// needs, the new hash and the git field, for a client that reads only the
// text. The text of the file stays out.
func withFileReceipt(text string, output map[string]any) string {
	receipt := map[string]any{}
	for _, field := range []string{"hash", "git"} {
		if value, ok := output[field]; ok {
			receipt[field] = value
		}
	}
	if len(receipt) == 0 {
		return text
	}
	payload, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return text
	}
	return text + "\n\n" + string(payload)
}

// fileRefusal is the error of a request that the files API refused with a
// typed body.
func fileRefusal(status int, body daguapi.Error) error {
	return &frontendapi.Error{Code: body.Code, Message: body.Message, HTTPStatus: status}
}

// refusedChange returns err, a refusal of a change of the file at rel by the
// files API, with the next step for an agent when the file is not the one
// that the call names by its hash. verb says what did not happen to the file.
func refusedChange(err error, rel, verb string) error {
	if apiErr, ok := errors.AsType[*frontendapi.Error](err); ok && apiErr.HTTPStatus == http.StatusConflict {
		return staleFile(rel, verb)
	}
	return err
}

// staleFile is the conflict of a change of the file at rel whose hash is not
// that of the file. verb says what did not happen to the file.
func staleFile(rel, verb string) error {
	return &frontendapi.Error{
		Code:       daguapi.ErrorCodeConflict,
		HTTPStatus: http.StatusConflict,
		Message: rel + " is not as the hash of the call says: it changed since it was read, or the call has no hash for it. " +
			"Nothing was " + verb + ". Read it again with dagu_read target=file, and send the hash of that read.",
	}
}

// unauditedMessage is a refusal whose message can quote the text of a file.
// The audit log records Error(), which leaves the message out, and the
// result of the call gets the message through Unwrap.
type unauditedMessage struct{ err *frontendapi.Error }

func (e unauditedMessage) Error() string {
	return fmt.Sprintf("%s: the message is not recorded, as it can quote the text of the file", e.err.Code)
}

func (e unauditedMessage) Unwrap() error { return e.err }

// isFileChangeType reports whether a change type changes a file of the DAG
// directory.
func isFileChangeType(changeType string) bool {
	return changeType == changeTypeUpsertFile || changeType == changeTypeDeleteFile
}
