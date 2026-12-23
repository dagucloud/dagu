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
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/probe"
	"github.com/dagucloud/dagu/v2/internal/connection/identity/setup"
)

// WithWorkloadIdentity sets what publishes and rotates the server's identity
// keys. Without it, the API answers no identity endpoint.
func WithWorkloadIdentity(publisher *identity.Publisher) APIOption {
	return func(a *API) {
		a.identity = publisher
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
	return api.GetIdentity200JSONResponse(toIdentityStatus(a.identity.Status(ctx))), nil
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
	keys, err := a.identity.Rotate(ctx, step)
	switch {
	case errors.Is(err, identity.ErrNoKeySet), errors.Is(err, identity.ErrRotationRefused):
		return nil, &Error{Code: api.ErrorCodeConflict, Message: err.Error(), HTTPStatus: http.StatusConflict}
	case err != nil:
		return nil, err
	}

	// Another rotation may have followed this one already.
	current := a.identity.Status(ctx)
	current.Keys = keys
	status := toIdentityStatus(current)
	a.logAudit(ctx, audit.CategorySystem, "identity_rotate", map[string]any{
		"activate": activate,
		"now":      now,
		"keys":     status.Keys,
	})
	return api.RotateIdentityKeys200JSONResponse(status), nil
}

func toIdentityStatus(status identity.Status) api.IdentityStatus {
	resp := api.IdentityStatus{
		ServerId:      status.ServerID,
		Issuer:        ptrOf(status.Issuer),
		IssuerSource:  ptrOf(api.IdentityIssuerSource(status.IssuerSource)),
		IssuerPinned:  status.IssuerPinned,
		Keys:          make([]api.IdentityKey, len(status.Keys)),
		TrustBoundary: setup.TrustBoundary,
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
