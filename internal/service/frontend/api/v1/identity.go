// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cloudidentity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/probe"
)

// WithWorkloadIdentity sets what publishes and rotates the server's identity
// keys. Without it, the API answers no identity endpoint.
func WithWorkloadIdentity(publisher *identity.Publisher) APIOption {
	return func(a *API) {
		a.identity = publisher
	}
}

// WithCloudIdentity sets what sends the server's identity keys to Dagu Cloud.
// Without it, a rotation sends none, and the API does not tell how they stand
// there.
func WithCloudIdentity(uploader *cloudidentity.Uploader) APIOption {
	return func(a *API) {
		a.identityUploader = uploader
	}
}

// WithIdentityProber sets what tests identity connections. Without it, the API
// refuses to test one.
func WithIdentityProber(prober *probe.Prober) APIOption {
	return func(a *API) {
		a.identityProber = prober
	}
}

// hideIdentityRoutes answers every identity endpoint as the router answers a
// path it does not serve, for use while workload identity is off.
func hideIdentityRoutes(mountedAPIPath string) func(http.Handler) http.Handler {
	root := strings.TrimRight(mountedAPIPath, "/") + "/identity"
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == root || strings.HasPrefix(r.URL.Path, root+"/") {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// GetIdentity returns the server's issuer and published keys.
func (a *API) GetIdentity(ctx context.Context, _ api.GetIdentityRequestObject) (api.GetIdentityResponseObject, error) {
	if err := a.requireAdmin(ctx); err != nil {
		return nil, err
	}
	return api.GetIdentity200JSONResponse(a.identityStatus(ctx, a.identity.Status(ctx))), nil
}

// RotateIdentityKeys adds a next key, activates it, or replaces every key.
func (a *API) RotateIdentityKeys(ctx context.Context, request api.RotateIdentityKeysRequestObject) (api.RotateIdentityKeysResponseObject, error) {
	if err := a.requireAdmin(ctx); err != nil {
		return nil, err
	}
	if request.Body == nil {
		return nil, ErrInvalidRequestBody
	}
	activate, now := valueOf(request.Body.Activate), valueOf(request.Body.Now)
	step := identity.AddNextKey
	switch {
	case activate && now:
		step = identity.ReplaceKeys
	case activate:
		step = identity.ActivateNextKey
	case now:
		return nil, &Error{Code: api.ErrorCodeBadRequest, Message: "now needs activate", HTTPStatus: http.StatusBadRequest}
	}
	if step == identity.ActivateNextKey {
		if err := a.requireKeysAtCloud(ctx); err != nil {
			return nil, err
		}
	}
	keys, err := a.identity.Rotate(ctx, step)
	if errors.Is(err, identity.ErrNoKeySet) || errors.Is(err, identity.ErrRotationRefused) {
		return nil, &Error{Code: api.ErrorCodeConflict, Message: err.Error(), HTTPStatus: http.StatusConflict}
	}
	if a.identityUploader != nil {
		// A rotation that failed may have stored its keys all the same, and
		// Dagu Cloud must not go on serving a key that leaked.
		a.identityUploader.KeysChanged()
	}
	if err != nil {
		return nil, err
	}

	// Another rotation may have followed this one already.
	current := a.identity.Status(ctx)
	current.Keys = keys
	status := a.identityStatus(ctx, current)
	a.logAudit(ctx, audit.CategorySystem, "identity_rotate", map[string]any{
		"activate": activate,
		"now":      now,
		"keys":     status.Keys,
	})
	return api.RotateIdentityKeys200JSONResponse(status), nil
}

// requireKeysAtCloud refuses to activate a key that Dagu Cloud does not serve
// although it is the issuer. Verifiers would refuse every token of that key.
func (a *API) requireKeysAtCloud(ctx context.Context) error {
	if a.identityUploader == nil {
		return nil
	}
	upload := a.identityUploader.Status(ctx)
	if !upload.Hosted || !upload.AcknowledgedAt.IsZero() {
		return nil
	}
	message := "Dagu Cloud does not have the server's published keys yet, so verifiers would refuse the tokens of the next key"
	if upload.Error != "" {
		message += ": " + upload.Error
	}
	return &Error{Code: api.ErrorCodeConflict, Message: message, HTTPStatus: http.StatusConflict}
}

// identityStatus returns current for the API, with the state of the keys at
// Dagu Cloud when that is the issuer.
func (a *API) identityStatus(ctx context.Context, current identity.Status) api.IdentityStatus {
	status := toIdentityStatus(current)
	if a.identityUploader == nil {
		return status
	}
	upload := a.identityUploader.Status(ctx)
	if !upload.Hosted {
		return status
	}
	status.CloudUpload = &api.IdentityCloudUpload{Error: ptrOf(upload.Error)}
	if !upload.AcknowledgedAt.IsZero() {
		status.CloudUpload.AcknowledgedAt = &upload.AcknowledgedAt
	}
	return status
}

func toIdentityStatus(status identity.Status) api.IdentityStatus {
	resp := api.IdentityStatus{
		ServerId:      status.ServerID,
		Issuer:        ptrOf(status.Issuer),
		IssuerSource:  ptrOf(api.IdentityIssuerSource(status.IssuerSource)),
		IssuerPinned:  status.IssuerPinned,
		Keys:          make([]api.IdentityKey, len(status.Keys)),
		TrustBoundary: identity.TrustBoundary,
	}
	if status.Err != nil {
		resp.Error = new(status.Err.Error())
	}
	for i, key := range status.Keys {
		resp.Keys[i] = api.IdentityKey{
			Kid:       key.ID,
			State:     api.IdentityKeyState(key.State),
			CreatedAt: key.CreatedAt,
		}
		switch key.State {
		case identity.KeyNext:
			resp.Keys[i].ActivatableAt = new(key.CreatedAt.Add(identity.ActivationDelay))
		case identity.KeyRetired:
			resp.Keys[i].RetiredAt = &key.RetiredAt
		case identity.KeyCurrent:
		}
	}
	return resp
}
