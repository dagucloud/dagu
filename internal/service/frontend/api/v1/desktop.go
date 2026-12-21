// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/api/pathutil"
	frontendauth "github.com/dagucloud/dagu/v2/internal/service/frontend/auth"
)

const (
	// desktopSetupComplete refuses a desktop setup while the users folder
	// holds a user.
	desktopSetupComplete = "Setup is complete"
	// setupInDesktop refuses POST auth/setup in the desktop service.
	setupInDesktop = "Set up Dagu in Dagu Desktop"
)

// DesktopUser binds the desktop user of the desktop service.
type DesktopUser interface {
	// Bind binds the user with userID and returns the binding.
	Bind(userID string) (authservice.Binding, error)
}

// WithDesktopUser serves setup and bind of user, the desktop user, and the
// administrators that bind accepts, on the local socket of the desktop
// service.
func WithDesktopUser(user DesktopUser) APIOption {
	return func(a *API) {
		a.desktopUser = user
	}
}

// DesktopSetup creates an administrator while the users folder holds no
// user, and binds it as the desktop user.
func (a *API) DesktopSetup(ctx context.Context, request api.DesktopSetupRequestObject) (api.DesktopSetupResponseObject, error) {
	if request.Body == nil {
		return api.DesktopSetup400JSONResponse{Code: api.ErrorCodeBadRequest, Message: "Invalid request body"}, nil
	}
	unlock, err := a.lockUsers(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	count, err := a.authService.CountUsers(ctx)
	if err != nil {
		return nil, err
	}
	if count > 0 {
		return api.DesktopSetup403JSONResponse{Code: api.ErrorCodeForbidden, Message: desktopSetupComplete}, nil
	}
	user, err := a.authService.CreateUser(ctx, authservice.CreateUserInput{
		Username: request.Body.Username,
		Password: request.Body.Password,
		Role:     auth.RoleAdmin,
	})
	switch {
	case errors.Is(err, authservice.ErrWeakPassword):
		return api.DesktopSetup400JSONResponse{Code: api.ErrorCodeBadRequest, Message: "Password does not meet security requirements"}, nil
	case errors.Is(err, auth.ErrInvalidUsername):
		return api.DesktopSetup400JSONResponse{Code: api.ErrorCodeBadRequest, Message: "Invalid username"}, nil
	case errors.Is(err, auth.ErrUserAlreadyExists):
		return api.DesktopSetup403JSONResponse{Code: api.ErrorCodeForbidden, Message: desktopSetupComplete}, nil
	case err != nil:
		return nil, err
	}
	binding, err := a.bindDesktopUser(ctx, user, "desktop_setup")
	if err != nil {
		return nil, err
	}
	return api.DesktopSetup200JSONResponse(binding), nil
}

// DesktopBind binds the enabled administrator whose username and password
// the request gives as the desktop user.
func (a *API) DesktopBind(ctx context.Context, request api.DesktopBindRequestObject) (api.DesktopBindResponseObject, error) {
	if request.Body == nil {
		return api.DesktopBind400JSONResponse{Code: api.ErrorCodeBadRequest, Message: "Invalid request body"}, nil
	}
	user, err := a.authService.Authenticate(ctx, request.Body.Username, request.Body.Password)
	switch {
	case errors.Is(err, authservice.ErrInvalidCredentials):
		return api.DesktopBind401JSONResponse{Code: api.ErrorCodeUnauthorized, Message: "Invalid username or password"}, nil
	case errors.Is(err, authservice.ErrUserDisabled):
		user = nil
	case err != nil:
		return nil, err
	}
	if user == nil || !user.Role.IsAdmin() {
		return api.DesktopBind403JSONResponse{
			Code:    api.ErrorCodeForbidden,
			Message: request.Body.Username + " is not an enabled administrator",
		}, nil
	}
	binding, err := a.bindDesktopUser(ctx, user, "desktop_bind")
	if err != nil {
		return nil, err
	}
	return api.DesktopBind200JSONResponse(binding), nil
}

// DesktopAdministrators lists the usernames of the enabled administrators
// who sign in with a password, whom bind accepts.
func (a *API) DesktopAdministrators(ctx context.Context, _ api.DesktopAdministratorsRequestObject) (api.DesktopAdministratorsResponseObject, error) {
	users, err := a.authService.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	usernames := []string{}
	for _, user := range users {
		if user.IsPasswordAdmin() {
			usernames = append(usernames, user.Username)
		}
	}
	slices.Sort(usernames)
	return api.DesktopAdministrators200JSONResponse{Usernames: usernames}, nil
}

// hideDesktopRoutes answers the desktop user's routes with 404 wherever the
// API does not serve them, before their body is read.
func (a *API) hideDesktopRoutes(mountedAPIPath string) func(http.Handler) http.Handler {
	routes := map[string]bool{
		pathutil.BuildPublicEndpointPath(mountedAPIPath, "desktop/setup"):          true,
		pathutil.BuildPublicEndpointPath(mountedAPIPath, "desktop/bind"):           true,
		pathutil.BuildPublicEndpointPath(mountedAPIPath, "desktop/administrators"): true,
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if routes[pathutil.NormalizePath(r.URL.Path)] && !a.servesDesktopBinding(r) {
				WriteErrorResponse(w, &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: "Not found"})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// servesDesktopBinding reports whether r may set up or bind the desktop
// user: on the local socket of the desktop service, under builtin
// authentication.
func (a *API) servesDesktopBinding(r *http.Request) bool {
	return a.inDesktopService() && a.desktopUser != nil && a.authService != nil && frontendauth.FromLocalSocket(r)
}

// inDesktopService reports whether the API is the desktop service's.
func (a *API) inDesktopService() bool {
	return a.config.Desktop != nil && a.config.Desktop.Service
}

// bindDesktopUser binds user as the desktop user and records action in the
// audit log under that user.
func (a *API) bindDesktopUser(ctx context.Context, user *auth.User, action string) (api.DesktopUserBinding, error) {
	binding, err := a.desktopUser.Bind(user.ID)
	if err != nil {
		return api.DesktopUserBinding{}, err
	}
	a.logAudit(auth.WithUser(ctx, user), audit.CategoryUser, action, nil)
	return api.DesktopUserBinding{StoreId: binding.StoreID, UserId: binding.UserID, Username: user.Username}, nil
}
