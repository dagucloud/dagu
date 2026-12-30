// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"net/http"

	"github.com/dagucloud/dagu/v3/api/v1"
)

// errFilesNotImplemented answers the requests of the files of the DAG
// directory until they are served.
var errFilesNotImplemented = &Error{
	HTTPStatus: http.StatusNotImplemented,
	Code:       api.ErrorCodeInternalError,
	Message:    "the files of the DAG directory cannot be read or written on this server yet",
}

// ListFiles lists one folder of the DAG directory.
func (a *API) ListFiles(_ context.Context, _ api.ListFilesRequestObject) (api.ListFilesResponseObject, error) {
	return nil, errFilesNotImplemented
}

// GetFile returns a file of the DAG directory.
func (a *API) GetFile(_ context.Context, _ api.GetFileRequestObject) (api.GetFileResponseObject, error) {
	return nil, errFilesNotImplemented
}

// PutFile saves a file of the DAG directory.
func (a *API) PutFile(_ context.Context, _ api.PutFileRequestObject) (api.PutFileResponseObject, error) {
	return nil, errFilesNotImplemented
}

// DeleteFile deletes a file of the DAG directory.
func (a *API) DeleteFile(_ context.Context, _ api.DeleteFileRequestObject) (api.DeleteFileResponseObject, error) {
	return nil, errFilesNotImplemented
}
