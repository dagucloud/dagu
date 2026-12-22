// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
)

// identityDocumentMaxAge lets verifiers and proxies keep a public identity
// document for a short part of the hour that a next key is published before
// it signs.
const identityDocumentMaxAge = "public, max-age=300"

// identityDocumentHandler serves a public document of the server's identity as
// JSON. The document is not found while the server has none: before the first
// token, or without an issuer.
func identityDocumentHandler[T any](document func(context.Context) (T, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		doc, err := document(r.Context())
		if errors.Is(err, identity.ErrNoKeySet) || errors.Is(err, identity.ErrNoIssuer) {
			http.NotFound(w, r)
			return
		}
		var body []byte
		if err == nil {
			body, err = json.Marshal(doc)
		}
		if err != nil {
			// The error can name files of the server, which a caller without
			// a login must not learn.
			logger.Error(r.Context(), "Failed to serve the identity document", tag.Path(r.URL.Path), tag.Error(err))
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "application/json")
		h.Set("Cache-Control", identityDocumentMaxAge)
		_, _ = w.Write(body)
	}
}
