// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

// maxAccessWriteBodyBytes bounds the body of a create or change of a user,
// an API key, or a service account, which is read whole before the handler
// decodes it.
const maxAccessWriteBodyBytes int64 = 1 << 20

// workspaceAccessRefusal tells a client that sends the v2 field what
// replaced it.
const workspaceAccessRefusal = "workspaceAccess was removed in v3.0; send role and namespaceGrants"

// refuseWorkspaceAccess refuses with 400 a create or change of a user, an
// API key, or a service account whose body has workspaceAccess. The request schemas no longer
// have the field, so the handler would drop it, and a v2 client that limits
// an account to some workspaces would give it its role in every namespace.
func refuseWorkspaceAccess(mountedAPIPath string) func(http.Handler) http.Handler {
	base := strings.TrimSuffix(mountedAPIPath, "/")
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !isAccessWrite(r, base) {
				next.ServeHTTP(w, r)
				return
			}
			body := http.MaxBytesReader(w, r.Body, maxAccessWriteBodyBytes)
			raw, err := io.ReadAll(body)
			_ = body.Close()
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				WriteErrorResponse(w, &Error{
					HTTPStatus: http.StatusRequestEntityTooLarge,
					Code:       api.ErrorCodePayloadTooLarge,
					Message:    fmt.Sprintf("the request body exceeds the %d-byte limit", maxAccessWriteBodyBytes),
				})
				return
			}
			if err != nil {
				WriteErrorResponse(w, &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeBadRequest, Message: "failed to read the request body"})
				return
			}
			// A body that is not a JSON object is left to the handler's decoder.
			var fields map[string]json.RawMessage
			if json.Unmarshal(raw, &fields) == nil {
				if _, ok := fields["workspaceAccess"]; ok {
					WriteErrorResponse(w, &Error{HTTPStatus: http.StatusBadRequest, Code: api.ErrorCodeBadRequest, Message: workspaceAccessRefusal})
					return
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
			r.ContentLength = int64(len(raw))
			next.ServeHTTP(w, r)
		})
	}
}

// isAccessWrite reports whether r creates a user, an API key, or a service
// account, POST /users, /api-keys, or /service-accounts, or changes one,
// PATCH /users/{id}, /api-keys/{id}, or /service-accounts/{id}.
func isAccessWrite(r *http.Request, base string) bool {
	relative, ok := strings.CutPrefix(r.URL.Path, base+"/")
	if !ok {
		return false
	}
	collection, id, hasID := strings.Cut(relative, "/")
	if collection != "users" && collection != "api-keys" && collection != "service-accounts" {
		return false
	}
	switch r.Method {
	case http.MethodPost:
		return !hasID
	case http.MethodPatch:
		return id != "" && !strings.Contains(id, "/")
	default:
		return false
	}
}
