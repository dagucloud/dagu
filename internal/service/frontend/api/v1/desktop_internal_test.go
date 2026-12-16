// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	generatedapi "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	persiststore "github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
)

const desktopPassword = "desktop-password"

// TestDesktopSetup shows setup creating the first administrator and binding
// it, and refusing to run again, while POST auth/setup points to Dagu
// Desktop.
func TestDesktopSetup(t *testing.T) {
	t.Parallel()
	a, _, bound := newDesktopAPI(t)
	ctx := t.Context()
	setup := func(password string) generatedapi.DesktopSetupResponseObject {
		t.Helper()
		resp, err := a.DesktopSetup(ctx, generatedapi.DesktopSetupRequestObject{
			Body: &generatedapi.DesktopUserRequest{Username: "alice", Password: password},
		})
		require.NoError(t, err)
		return resp
	}

	assert.IsType(t, generatedapi.DesktopSetup400JSONResponse{}, setup("short"))
	resp := setup(desktopPassword)
	require.IsType(t, generatedapi.DesktopSetup200JSONResponse{}, resp)
	created := resp.(generatedapi.DesktopSetup200JSONResponse)
	assert.Equal(t, "store", created.StoreId)
	assert.Equal(t, "alice", created.Username)
	user, _, err := bound.Resolve(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, created.UserId, user.ID)
	assert.Equal(t, auth.RoleAdmin, user.Role)

	assert.Equal(t, generatedapi.DesktopSetup403JSONResponse{Code: generatedapi.ErrorCodeForbidden, Message: "Setup is complete"}, setup(desktopPassword))
	legacy, err := a.Setup(ctx, generatedapi.SetupRequestObject{
		Body: &generatedapi.SetupRequest{Username: "bob", Password: desktopPassword},
	})
	require.NoError(t, err)
	assert.Equal(t, generatedapi.Setup403JSONResponse{Code: generatedapi.ErrorCodeForbidden, Message: "Set up Dagu in Dagu Desktop"}, legacy)
}

// TestDesktopBind shows bind accepting only an enabled administrator whose
// password it is given.
func TestDesktopBind(t *testing.T) {
	t.Parallel()
	a, svc, bound := newDesktopAPI(t)
	ctx := t.Context()
	for _, user := range []struct {
		name string
		role auth.Role
	}{{"alice", auth.RoleAdmin}, {"bob", auth.RoleViewer}, {"carol", auth.RoleAdmin}} {
		_, err := svc.CreateUser(ctx, authservice.CreateUserInput{Username: user.name, Password: desktopPassword, Role: user.role})
		require.NoError(t, err)
	}
	carol, err := svc.Authenticate(ctx, "carol", desktopPassword)
	require.NoError(t, err)
	_, err = svc.UpdateUser(ctx, carol.ID, authservice.UpdateUserInput{IsDisabled: new(true)})
	require.NoError(t, err)
	bind := func(username, password string) generatedapi.DesktopBindResponseObject {
		t.Helper()
		resp, err := a.DesktopBind(ctx, generatedapi.DesktopBindRequestObject{
			Body: &generatedapi.DesktopUserRequest{Username: username, Password: password},
		})
		require.NoError(t, err)
		return resp
	}

	assert.IsType(t, generatedapi.DesktopBind401JSONResponse{}, bind("alice", "wrong-password"))
	assert.IsType(t, generatedapi.DesktopBind401JSONResponse{}, bind("nobody", desktopPassword))
	for _, name := range []string{"bob", "carol"} {
		assert.Equal(t, generatedapi.DesktopBind403JSONResponse{
			Code:    generatedapi.ErrorCodeForbidden,
			Message: name + " is not an enabled administrator",
		}, bind(name, desktopPassword))
	}
	_, _, err = bound.Resolve(ctx, "")
	require.ErrorIs(t, err, authservice.ErrNotBound)

	resp := bind("alice", desktopPassword)
	require.IsType(t, generatedapi.DesktopBind200JSONResponse{}, resp)
	user, _, err := bound.Resolve(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, generatedapi.DesktopBind200JSONResponse{StoreId: "store", UserId: user.ID, Username: "alice"}, resp)
}

// TestDesktopAdministrators shows the listing naming, sorted, the users that
// bind accepts: enabled administrators who sign in with a password.
func TestDesktopAdministrators(t *testing.T) {
	t.Parallel()
	a, svc, _ := newDesktopAPI(t)
	ctx := t.Context()
	for _, user := range []struct {
		name string
		role auth.Role
	}{{"dave", auth.RoleAdmin}, {"bob", auth.RoleViewer}, {"carol", auth.RoleAdmin}, {"alice", auth.RoleAdmin}} {
		_, err := svc.CreateUser(ctx, authservice.CreateUserInput{Username: user.name, Password: desktopPassword, Role: user.role})
		require.NoError(t, err)
	}
	carol, err := svc.Authenticate(ctx, "carol", desktopPassword)
	require.NoError(t, err)
	_, err = svc.UpdateUser(ctx, carol.ID, authservice.UpdateUserInput{IsDisabled: new(true)})
	require.NoError(t, err)

	resp, err := a.DesktopAdministrators(ctx, generatedapi.DesktopAdministratorsRequestObject{})

	require.NoError(t, err)
	assert.Equal(t, generatedapi.DesktopAdministrators200JSONResponse{Usernames: []string{"alice", "dave"}}, resp)
}

// TestDesktopRoutesHidden shows the desktop user's routes answering 404
// before their body is read, except on the local socket of the desktop
// service.
func TestDesktopRoutesHidden(t *testing.T) {
	t.Parallel()
	served, _, _ := newDesktopAPI(t)
	other, _, _ := newDesktopAPI(t)
	other.config.Desktop = nil
	serve := func(a *API, path string, socket bool) int {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader("not json"))
		if socket {
			r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.UnixAddr{Name: "dagu.sock", Net: "unix"}))
		}
		w := httptest.NewRecorder()
		a.hideDesktopRoutes("/api/v1")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTeapot)
		})).ServeHTTP(w, r)
		return w.Code
	}

	for _, path := range []string{"/api/v1/desktop/setup", "/api/v1/desktop/bind", "/api/v1/desktop/administrators"} {
		assert.Equal(t, http.StatusTeapot, serve(served, path, true), path)
		assert.Equal(t, http.StatusNotFound, serve(served, path, false), path)
		assert.Equal(t, http.StatusNotFound, serve(other, path, true), path)
	}
	assert.Equal(t, http.StatusTeapot, serve(other, "/api/v1/dags", false))
}

// newDesktopAPI returns the API of a desktop service under builtin
// authentication whose users folder is empty and has an identity, with its
// auth service and desktop user.
func newDesktopAPI(t *testing.T) (*API, *authservice.Service, *authservice.BoundUser) {
	t.Helper()
	users, err := persiststore.NewUserStore(testutil.NewMemoryBackend().Collection("users"))
	require.NoError(t, err)
	svc := authservice.New(users, authservice.Config{})
	bound, err := authservice.NewBoundUser(users, desktopStoreIdentity{}, nil)
	require.NoError(t, err)
	return &API{
		config:      &config.Config{Paths: config.PathsConfig{UsersDir: t.TempDir()}, Desktop: &config.DesktopMode{Service: true}},
		authService: svc,
		desktopUser: bound,
	}, svc, bound
}

// desktopStoreIdentity is the identity of a user store that has one.
type desktopStoreIdentity struct{}

func (desktopStoreIdentity) Read() (string, error) { return "store", nil }

func (desktopStoreIdentity) Ensure() (string, error) { return "store", nil }
