// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/cloudconn"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/gitsync"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
)

// githubReposService is the GitHub preset that git sync's connections use.
const githubReposService = "repos"

var errGitHubAccountNotFound = &Error{
	HTTPStatus: http.StatusNotFound,
	Code:       api.ErrorCodeNotFound,
	Message:    "Dagu Cloud holds no such GitHub account for this server's workspace",
}

// WithCloud sets the client that reads the accounts Dagu Cloud holds for the
// server's workspace.
func WithCloud(client *cloudconn.Client) APIOption {
	return func(a *API) {
		a.cloud = client
	}
}

// ListSyncGitHubAccounts lists the GitHub accounts that Dagu Cloud holds,
// each with the name of the connection to it that the git sync may use.
func (a *API) ListSyncGitHubAccounts(ctx context.Context, _ api.ListSyncGitHubAccountsRequestObject) (api.ListSyncGitHubAccountsResponseObject, error) {
	owner, err := a.githubSyncOwner(ctx)
	if err != nil {
		return nil, err
	}
	resp := api.ListSyncGitHubAccounts200JSONResponse{Accounts: []api.SyncGitHubAccount{}}
	if !a.cloud.Connected() {
		return resp, nil
	}
	resp.CloudConnected = true
	resp.ConsoleUrl = ptrOf(a.cloud.GitHubPage())
	resp.InstallUrl = ptrOf(a.cloud.GitHubInstall())
	accounts, err := a.githubAccounts(ctx)
	if err != nil {
		return nil, err
	}
	all, err := a.connectionStore.List(ctx, owner)
	if err != nil {
		return nil, err
	}
	conns := githubConnectionsByAccount(all)
	for _, account := range accounts {
		item := api.SyncGitHubAccount{
			AccountId:    account.AccountID,
			Login:        account.Account,
			Status:       api.SyncGitHubAccountStatusConnected,
			StatusReason: ptrOf(account.Reason),
			ConfigureUrl: ptrOf(account.ConfigureURL),
		}
		if account.Status == string(api.SyncGitHubAccountStatusNeedsReconnect) {
			item.Status = api.SyncGitHubAccountStatusNeedsReconnect
		}
		if conn, ok := conns[account.AccountID]; ok {
			item.Connection = &conn.Name
		}
		resp.Accounts = append(resp.Accounts, item)
	}
	return resp, nil
}

// ListSyncGitHubRepositories lists the repositories that Dagu Cloud's
// GitHub App reaches in an account.
func (a *API) ListSyncGitHubRepositories(ctx context.Context, req api.ListSyncGitHubRepositoriesRequestObject) (api.ListSyncGitHubRepositoriesResponseObject, error) {
	if _, err := a.githubSyncOwner(ctx); err != nil {
		return nil, err
	}
	repositories, err := a.cloud.GitHubRepositories(ctx, req.AccountId)
	if err != nil {
		return nil, cloudError(err)
	}
	resp := api.ListSyncGitHubRepositories200JSONResponse{Repositories: make([]api.SyncGitHubRepository, len(repositories))}
	for i, repo := range repositories {
		resp.Repositories[i] = api.SyncGitHubRepository{
			FullName:      repo.FullName,
			Url:           "https://github.com/" + repo.FullName + ".git",
			DefaultBranch: repo.DefaultBranch,
			Private:       repo.Private,
		}
	}
	return resp, nil
}

// ConnectSyncGitHubAccount adds an account that Dagu Cloud holds to the
// namespace as a GitHub connection, or returns the namespace's connection to
// it, raising its access to write when asked.
func (a *API) ConnectSyncGitHubAccount(ctx context.Context, req api.ConnectSyncGitHubAccountRequestObject) (api.ConnectSyncGitHubAccountResponseObject, error) {
	owner, err := a.githubSyncOwner(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, badConnectionRequest("a request body is required")
	}
	accounts, err := a.githubAccounts(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(accounts, func(account cloudconn.Account) bool { return account.AccountID == req.AccountId })
	if i < 0 {
		return nil, errGitHubAccountNotFound
	}
	account := accounts[i]
	access := connection.AccessRead
	if req.Body.Write {
		access = connection.AccessWrite
	}
	conns, err := a.connectionStore.List(ctx, owner)
	if err != nil {
		return nil, err
	}
	if conn, ok := githubConnectionsByAccount(conns)[account.AccountID]; ok {
		if access == connection.AccessWrite && reposAccess(conn) != connection.AccessWrite {
			// A connection created again under the name since the listing
			// is not the one raised.
			updated, err := a.connectionStore.Update(ctx, conn.Key(), func(c *connection.Connection) error {
				if c.ID != conn.ID {
					return connection.ErrNotFound
				}
				c.Services = []connection.Service{{Name: githubReposService, Access: connection.AccessWrite}}
				return nil
			})
			if errors.Is(err, connection.ErrNotFound) {
				return nil, errConnectionNotFound
			}
			if err != nil {
				return nil, err
			}
			a.logAudit(ctx, audit.CategoryConnection, "connection_update", connectionAuditDetails(updated))
		}
		return api.ConnectSyncGitHubAccount200JSONResponse{Connection: conn.Name}, nil
	}
	created, err := a.connectionStore.Create(ctx, &connection.Connection{
		Workspace:    owner,
		Name:         githubConnectionName(account.Account, conns),
		Provider:     connection.ProviderGitHub,
		Holder:       connection.HolderCloud,
		CloudAccount: account.AccountID,
		Services:     []connection.Service{{Name: githubReposService, Access: access}},
	})
	if err != nil {
		return nil, err
	}
	a.logAudit(ctx, audit.CategoryConnection, "connection_create", connectionAuditDetails(created))
	return api.ConnectSyncGitHubAccount200JSONResponse{Connection: created.Name}, nil
}

// checkGitSyncConnection refuses connection authentication of cfg unless
// it names a GitHub connection of the namespace, the repository is on
// GitHub, and the connection can push when the sync does.
func (a *API) checkGitSyncConnection(ctx context.Context, cfg *gitsync.Config) error {
	// Settings that are off use no connection, so an admin can turn off a
	// sync whose connection is gone.
	if !cfg.Enabled || cfg.Auth.Type != gitsync.AuthTypeConnection {
		return nil
	}
	refuse := func(message string) error {
		return &gitsync.ValidationError{Field: "auth.connection", Message: message}
	}
	if cfg.Auth.Connection == "" {
		return refuse("connection authentication needs a connection: give auth.connection")
	}
	if _, err := connection.GitHubRepositoryOfURL(cfg.Repository); err != nil {
		return &gitsync.ValidationError{Field: "repository", Message: "a GitHub connection syncs a repository at https://github.com/owner/name"}
	}
	if a.connectionStore == nil {
		return refuse("connections are off on this server")
	}
	conn, err := a.connectionStore.Get(ctx, connection.Key{Workspace: a.gitSyncConnectionOwner(), Name: cfg.Auth.Connection})
	if errors.Is(err, connection.ErrNotFound) {
		return refuse(fmt.Sprintf("there is no connection %q", cfg.Auth.Connection))
	}
	if err != nil {
		return err
	}
	if conn.Provider != connection.ProviderGitHub {
		return refuse(fmt.Sprintf("connection %q is not a GitHub connection", conn.Name))
	}
	if cfg.PushEnabled && reposAccess(conn) != connection.AccessWrite {
		return refuse(fmt.Sprintf("connection %q only reads repositories, and pushing needs write access", conn.Name))
	}
	return nil
}

// githubSyncOwner returns the owner of the connections whose GitHub
// accounts the request reads or adds, after checking that an admin asks and
// that the server can hold connections Dagu Cloud keeps.
func (a *API) githubSyncOwner(ctx context.Context) (string, error) {
	if err := a.requireAdmin(ctx); err != nil {
		return "", err
	}
	if a.connectionStore == nil || a.cloud == nil {
		return "", errConnectionsUnavailable
	}
	return a.gitSyncConnectionOwner(), nil
}

// gitSyncConnectionOwner returns the owner of the connections that the git
// sync the API serves authenticates with: the namespace the API serves, or,
// while namespaces are off, the global workspace, as for DAGs without a
// workspace label.
func (a *API) gitSyncConnectionOwner() string {
	if namespace := a.connectionNamespace(); namespace != "" {
		return namespace
	}
	return secretpkg.GlobalWorkspace
}

// githubAccounts returns the GitHub accounts that Dagu Cloud holds for the
// server's workspace.
func (a *API) githubAccounts(ctx context.Context) ([]cloudconn.Account, error) {
	accounts, err := a.cloud.List(ctx)
	if err != nil {
		return nil, cloudError(err)
	}
	return slices.DeleteFunc(accounts, func(account cloudconn.Account) bool {
		return account.Provider != connection.ProviderGitHub
	}), nil
}

// githubConnectionsByAccount returns the GitHub connections of conns by the
// account each reaches.
func githubConnectionsByAccount(conns []*connection.Connection) map[string]*connection.Connection {
	byAccount := make(map[string]*connection.Connection)
	for _, conn := range conns {
		if conn.Provider == connection.ProviderGitHub {
			byAccount[conn.CloudAccount] = conn
		}
	}
	return byAccount
}

// reposAccess returns the access of conn's repos service.
func reposAccess(conn *connection.Connection) connection.Access {
	for _, svc := range conn.Services {
		if svc.Name == githubReposService {
			return svc.Access
		}
	}
	return ""
}

// githubConnectionName returns github-<login>, with a number added when
// one of conns, the namespace's connections, already has the name.
func githubConnectionName(login string, conns []*connection.Connection) string {
	taken := make(map[string]bool, len(conns))
	for _, conn := range conns {
		taken[conn.Name] = true
	}
	base := "github-" + strings.ToLower(login)
	base = base[:min(len(base), 59)]
	name := base
	for n := 2; taken[name]; n++ {
		name = base + "-" + strconv.Itoa(n)
	}
	return name
}

// cloudError returns err, from Dagu Cloud, as the API answers it.
func cloudError(err error) error {
	if refusal, ok := errors.AsType[*cloudconn.RefusalError](err); ok {
		status := http.StatusBadGateway
		code := api.ErrorCodeBadGateway
		switch refusal.Code {
		case cloudconn.CodeNotConnected:
			status, code = http.StatusNotFound, api.ErrorCodeNotFound
		case cloudconn.CodeNeedsPlan, cloudconn.CodeResourceNotGranted, cloudconn.CodeScopeNotGranted, cloudconn.CodeReconnect:
			status, code = http.StatusConflict, api.ErrorCodeConflict
		}
		return &Error{HTTPStatus: status, Code: code, Message: refusal.Error()}
	}
	if errors.Is(err, cloudconn.ErrNotConnected) {
		return &Error{HTTPStatus: http.StatusConflict, Code: api.ErrorCodeConflict, Message: err.Error()}
	}
	return &Error{HTTPStatus: http.StatusBadGateway, Code: api.ErrorCodeBadGateway, Message: err.Error()}
}
