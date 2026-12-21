// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/gitsync"
)

// The cases share one ssh_config, so the test does not run in parallel.
func TestCheckNamespaceSync(t *testing.T) {
	t.Cleanup(gitsync.SetSSHConfigForTest(map[string]string{"github-work": "github.com"}))

	global := &gitsync.Config{Enabled: true, Repository: "https://ci:s3cret@github.com/acme/dags.git", Branch: "main", Path: "dags"}
	ops := func(repo, branch, path string) *gitsync.Config {
		return &gitsync.Config{Enabled: true, Repository: repo, Branch: branch, Path: path}
	}
	tests := []struct {
		name      string
		global    *gitsync.Config
		namespace *gitsync.Config
		others    map[string]*gitsync.Config
		// conflict is the error message, or empty when the settings may run.
		conflict string
	}{
		{name: "PathInGitSync", global: global, namespace: ops("github.com/acme/dags", "main", "dags/ops")},
		{name: "OtherRepository", global: global, namespace: ops("github.com/acme/ops", "main", "dags/wiki")},
		{name: "Disabled", global: global, namespace: &gitsync.Config{Repository: "github.com/acme/dags", Path: "dags/wiki"}},
		{
			name: "GitSyncWiki", global: global, namespace: ops("git@github.com:acme/dags.git", "main", "Dags/Wiki/"),
			conflict: `validation error for path: namespace ops would sync "Dags/Wiki" of github.com/acme/dags, which overlaps "dags/wiki", the folder git_sync syncs as the default namespace's wiki; give the namespace a path that neither is, holds, nor lies in "dags/wiki" or "dags/docs", or give git_sync another path`,
		},
		{
			name: "InGitSyncDocs", global: global, namespace: ops("github.com/acme/dags", "release", "dags/docs/ops"),
			conflict: `validation error for path: namespace ops would sync "dags/docs/ops" of github.com/acme/dags, which overlaps "dags/docs", the folder git_sync syncs as the default namespace's wiki; give the namespace a path that neither is, holds, nor lies in "dags/wiki" or "dags/docs", or give git_sync another path`,
		},
		{
			name: "HoldsGitSyncPath", global: global, namespace: ops("github.com/acme/dags", "main", ""),
			conflict: `validation error for path: namespace ops would sync "." of github.com/acme/dags, which overlaps "dags/wiki", the folder git_sync syncs as the default namespace's wiki; give the namespace a path that neither is, holds, nor lies in "dags/wiki" or "dags/docs", or give git_sync another path`,
		},
		{name: "GitSyncOff", global: &gitsync.Config{Repository: "github.com/acme/dags"}, namespace: ops("github.com/acme/dags", "main", "wiki")},
		{
			name: "AltSSHHost", global: global, namespace: ops("ssh://git@ssh.github.com:443/acme/dags.git", "main", "ops"),
			conflict: `validation error for repository: namespace ops's repository is git_sync's, github.com/acme/dags, named with another host name or port, so git_sync would not leave the namespace's path out; give the namespace the URL git_sync uses, https://github.com/acme/dags.git`,
		},
		{
			name: "SSHConfigAlias", global: global, namespace: ops("git@github-work:acme/dags.git", "main", "ops"),
			conflict: `validation error for repository: namespace ops's repository is git_sync's, github.com/acme/dags, named with another host name or port, so git_sync would not leave the namespace's path out; give the namespace the URL git_sync uses, https://github.com/acme/dags.git`,
		},
		{name: "SameHostOtherOwner", global: global, namespace: ops("gitlab.com/acme/dags", "main", "ops")},
		{
			// A pull refuses such a path, which the checks would read as "ops".
			name: "AbsolutePath", global: global, namespace: ops("github.com/acme/dags", "main", "/ops"),
			conflict: `validation error for path: namespace ops's path "/ops" is not inside the repository; give a path from the repository's root, with no leading / and no ..`,
		},
		{
			name: "PathLeavesRepository", namespace: ops("github.com/acme/teams", "main", "ops/../../ops"),
			conflict: `validation error for path: namespace ops's path "ops/../../ops" is not inside the repository; give a path from the repository's root, with no leading / and no ..`,
		},
		{
			// A pull on Linux reads it as one folder, the checks as two.
			name: "BackslashInPath", global: global, namespace: ops("github.com/acme/dags", "main", `ops\jobs`),
			conflict: `validation error for path: namespace ops's path "ops\\jobs" holds a backslash; separate its folders with /, as Git does`,
		},
		{
			name: "GitMetadataPath", namespace: ops("github.com/acme/teams", "main", "ops/.Git/hooks"),
			conflict: `validation error for path: namespace ops's path "ops/.Git/hooks" lies in a .git folder, which holds Git's own files; give a folder of the repository`,
		},
		{
			name: "InventoryIsRoot", namespace: withInventory(ops("github.com/acme/teams", "main", "ops"), "./"),
			conflict: `validation error for inventoryPath: namespace ops's inventoryPath "./" names the repository's root, not a file; give the path of its inventory file`,
		},
		{
			name: "InventoryLeavesRepository", namespace: withInventory(ops("github.com/acme/teams", "main", "ops"), "../hosts.json"),
			conflict: `validation error for inventoryPath: namespace ops's inventoryPath "../hosts.json" is not inside the repository; give a path from the repository's root, with no leading / and no ..`,
		},
		{
			name: "OtherNamespacePath", namespace: ops("github.com/acme/teams", "main", "ops/etl"),
			others:   map[string]*gitsync.Config{"billing": ops("ssh.github.com/acme/teams", "main", "billing"), "platform": ops("github.com/acme/teams", "main", "OPS")},
			conflict: `validation error for path: namespace ops would sync "ops/etl" of branch main of github.com/acme/teams, which overlaps "OPS" that namespace platform syncs; give each namespace a path that neither is nor holds the other's`,
		},
		{
			name: "OtherBranch", namespace: ops("github.com/acme/teams", "staging", "ops"),
			others: map[string]*gitsync.Config{"platform": ops("github.com/acme/teams", "main", "ops")},
		},
		{
			name: "OtherNamespaceOff", namespace: ops("github.com/acme/teams", "main", "ops"),
			others: map[string]*gitsync.Config{"platform": {Repository: "github.com/acme/teams", Branch: "main", Path: "ops"}},
		},
		{
			name: "ItsOwnSettings", namespace: ops("github.com/acme/teams", "main", "ops"),
			others: map[string]*gitsync.Config{"Ops": ops("github.com/acme/teams", "main", "ops")},
		},
		{
			name: "InventoryInOtherPath", namespace: withInventory(ops("github.com/acme/teams", "main", "ops"), "billing/hosts.json"),
			others:   map[string]*gitsync.Config{"billing": ops("github.com/acme/teams", "main", "billing")},
			conflict: `validation error for inventoryPath: namespace ops would read its node inventories from "billing/hosts.json" of branch main of github.com/acme/teams, which lies in "billing" that namespace billing syncs, so that namespace's users could change them; put the inventory file in the namespace's own path "ops", or where no other namespace syncs`,
		},
		{
			name: "HoldsOtherInventory", namespace: ops("github.com/acme/teams", "main", "ops"),
			others:   map[string]*gitsync.Config{"billing": withInventory(ops("github.com/acme/teams", "main", "billing"), "ops/billing.json")},
			conflict: `validation error for path: namespace ops would sync "ops" of branch main of github.com/acme/teams, which holds "ops/billing.json", the inventory file of namespace billing, so this namespace's users could change that namespace's node inventories; give the namespace a path that does not hold it`,
		},
		{
			name: "InventoryOutsideOtherPaths", namespace: withInventory(ops("github.com/acme/teams", "main", "ops"), "inventories/ops.json"),
			others: map[string]*gitsync.Config{"billing": withInventory(ops("github.com/acme/teams", "main", "billing"), "inventories/billing.json")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := gitsync.CheckNamespaceSync(tt.global, "ops", tt.namespace, tt.others)
			if tt.conflict == "" {
				require.NoError(t, err)
				return
			}
			var validation *gitsync.ValidationError
			require.True(t, errors.As(err, &validation), "%v", err)
			assert.Equal(t, tt.conflict, err.Error())
			assert.NotContains(t, err.Error(), "s3cret")
		})
	}
}

func withInventory(cfg *gitsync.Config, inventoryPath string) *gitsync.Config {
	cfg.InventoryPath = inventoryPath
	return cfg
}

// A repository URL is shown without the token or password it may carry.
func TestDisplayURL(t *testing.T) {
	t.Parallel()
	for repo, want := range map[string]string{
		"https://ci:s3cret@github.com/acme/dags.git": "https://github.com/acme/dags.git",
		"http://s3cret@git.example.com/dags.git":     "http://git.example.com/dags.git",
		"ssh://git:s3cret@github.com/acme/dags.git":  "ssh://git@github.com/acme/dags.git",
		"ci:s3cret@github.com/acme/dags":             "github.com/acme/dags",
		"git@github.com:acme/dags.git":               "git@github.com:acme/dags.git",
		"deploy@git.example.com:acme/dags.git":       "deploy@git.example.com:acme/dags.git",
		"s3cret@git.example.com:8443/acme/dags":      "git.example.com:8443/acme/dags",
		"s3cret@git.example.com:/acme/dags":          "git.example.com:/acme/dags",
		"github.com/acme/dags":                       "github.com/acme/dags",
		// URLs that do not parse, with a password holding a slash.
		"https://ci:s3/cret@github.com/acme/dags.git": "https://github.com/acme/dags.git",
		"ssh://git:s3/cret@github.com/acme/dags.git":  "ssh://github.com/acme/dags.git",
		"ci:s3/cret@github.com/acme/dags":             "github.com/acme/dags",
		"oauth2:s3cret@gitlab.com:acme/dags.git":      "gitlab.com:acme/dags.git",
	} {
		assert.Equal(t, want, gitsync.DisplayURL(repo), repo)
	}
}

// The sync status leaves URL credentials out of a last error that an
// earlier version saved with them, also when the repository URL has
// changed since.
func TestStatusHidesSavedURLCredentials(t *testing.T) {
	t.Parallel()
	const malformed = "https://ci:s3/cret-token@github.com/acme/dags.git"
	for _, tc := range []struct {
		repo, lastError, want string
	}{{
		repo:      malformed,
		lastError: `network error during clone: parse "` + malformed + `": invalid port ":s3" after host`,
		want:      "the repository URL is not a valid Git URL: https://github.com/acme/dags.git",
	}, {
		repo:      "git@github.com:acme/dags.git",
		lastError: `network error during fetch: unexpected client error: GET "https://s3cret-token@github.com/acme/old.git/info/refs": 500`,
		want:      `network error during fetch: unexpected client error: GET "https://REDACTED@github.com/acme/old.git/info/refs": 500`,
	}, {
		repo:      "https://github.com/acme/dags.git",
		lastError: `network error during clone: parse "https://ci:s3/cret-token@github.com/acme/old.git": invalid port ":s3" after host`,
		want:      "the repository URL is not a valid Git URL: https://github.com/acme/old.git",
	}, {
		repo:      "https://github.com/acme/dags.git",
		lastError: `network error during clone: GET https://ci:s3/cret-token@github.com/acme/old.git failed`,
		want:      "network error during clone: GET https://REDACTED@github.com/acme/old.git failed",
	}, {
		repo:      "https://github.com/acme/dags.git",
		lastError: `network error during fetch: dial "ssh://ci:s3cret@git.example.com/acme/dags.git" and "ssh://git@git.example.com/acme/dags.git"`,
		want:      `network error during fetch: dial "ssh://REDACTED@git.example.com/acme/dags.git" and "ssh://git@git.example.com/acme/dags.git"`,
	}} {
		dataDir := filepath.Join(t.TempDir(), "data")
		require.NoError(t, os.MkdirAll(filepath.Join(dataDir, "gitsync"), 0o750))
		saved, err := json.Marshal(map[string]any{
			"version": 1, "repository": tc.repo, "branch": "main", "lastSyncStatus": "error", "lastError": tc.lastError,
		})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dataDir, "gitsync", "state.json"), saved, 0o600))
		dagsDir := filepath.Join(t.TempDir(), "dags")
		svc := gitsync.NewService(&gitsync.Config{Enabled: true, Repository: tc.repo, Branch: "main"},
			dagsDir, filepath.Join(dagsDir, "wiki"), "", dataDir)

		status, err := svc.GetStatus(t.Context())
		require.NoError(t, err)
		require.NotNil(t, status.LastError, tc.repo)
		assert.Equal(t, tc.want, *status.LastError, tc.repo)
	}
}

// A failed pull reports its error, and the sync status its last error,
// without the credentials the repository URL carries: a token as the user
// name, which a server error repeats, or a password in a URL that does
// not parse, which the parse error repeats.
func TestPullErrorHidesURLCredentials(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	for _, repo := range []string{
		strings.Replace(server.URL, "http://", "http://s3cret-token@", 1) + "/acme/dags.git",
		"https://ci:s3/cret-token@github.com/acme/dags.git",
	} {
		root := t.TempDir()
		dagsDir := filepath.Join(root, "dags")
		svc := gitsync.NewService(&gitsync.Config{Enabled: true, Repository: repo, Branch: "main"},
			dagsDir, filepath.Join(dagsDir, "wiki"), "", filepath.Join(root, "data"))
		_, err := svc.Pull(t.Context())
		require.Error(t, err, repo)
		assert.NotContains(t, err.Error(), "cret", repo)
		assert.NotContains(t, err.Error(), "s3", repo)
		status, err := svc.GetStatus(t.Context())
		require.NoError(t, err)
		require.NotNil(t, status.LastError, repo)
		assert.NotContains(t, *status.LastError, "cret", repo)
		assert.NotContains(t, *status.LastError, "s3", repo)
	}
}

// A server's error response, which a failed pull repeats, may repeat the
// token or password the pull sent, raw or as HTTP basic credentials, from
// the token setting or the repository URL. Neither the pull error nor the
// sync status shows it; the rest of the response stays.
func TestPullErrorHidesEchoedToken(t *testing.T) {
	t.Parallel()
	const token = "s3cret-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, "token %s is refused; Authorization: %s", token, r.Header.Get("Authorization"))
	}))
	t.Cleanup(server.Close)
	for name, tt := range map[string]struct {
		repo        string
		auth        gitsync.AuthConfig
		credentials string
	}{
		"TokenSetting":          {repo: server.URL + "/acme/dags.git", auth: gitsync.AuthConfig{Type: gitsync.AuthTypeToken, Token: token}, credentials: "git:" + token},
		"URLPassword":           {repo: strings.Replace(server.URL, "://", "://ci:"+token+"@", 1) + "/acme/dags.git", credentials: "ci:" + token},
		"URLTokenOnly":          {repo: strings.Replace(server.URL, "://", "://"+token+"@", 1) + "/acme/dags.git", credentials: token + ":"},
		"URLTokenEmptyPassword": {repo: strings.Replace(server.URL, "://", "://"+token+":@", 1) + "/acme/dags.git", credentials: token + ":"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dagsDir := filepath.Join(root, "dags")
			svc := gitsync.NewService(&gitsync.Config{Enabled: true, Repository: tt.repo, Branch: "main", Auth: tt.auth},
				dagsDir, filepath.Join(dagsDir, "wiki"), "", filepath.Join(root, "data"))

			_, err := svc.Pull(t.Context())
			require.Error(t, err)
			status, statusErr := svc.GetStatus(t.Context())
			require.NoError(t, statusErr)
			require.NotNil(t, status.LastError)
			basic := base64.StdEncoding.EncodeToString([]byte(tt.credentials))
			for _, text := range []string{err.Error(), *status.LastError} {
				assert.Contains(t, text, "token REDACTED is refused; Authorization: Basic REDACTED")
				assert.NotContains(t, text, token)
				assert.NotContains(t, text, basic)
			}
		})
	}
}
