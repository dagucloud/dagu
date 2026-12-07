// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/gitsync"
)

// The cases share one ssh_config, so the test does not run in parallel.
func TestCheckProjectSync(t *testing.T) {
	t.Cleanup(gitsync.SetSSHConfigForTest(map[string]string{"github-work": "github.com"}))

	global := &gitsync.Config{Enabled: true, Repository: "https://ci:s3cret@github.com/acme/dags.git", Branch: "main", Path: "dags"}
	ops := func(repo, branch, path string) *gitsync.Config {
		return &gitsync.Config{Enabled: true, Repository: repo, Branch: branch, Path: path}
	}
	tests := []struct {
		name    string
		global  *gitsync.Config
		project *gitsync.Config
		others  map[string]*gitsync.Config
		// conflict is the error message, or empty when the settings may run.
		conflict string
	}{
		{name: "PathInGitSync", global: global, project: ops("github.com/acme/dags", "main", "dags/ops")},
		{name: "OtherRepository", global: global, project: ops("github.com/acme/ops", "main", "dags/wiki")},
		{name: "Disabled", global: global, project: &gitsync.Config{Repository: "github.com/acme/dags", Path: "dags/wiki"}},
		{
			name: "GitSyncWiki", global: global, project: ops("git@github.com:acme/dags.git", "main", "/Dags/Wiki/"),
			conflict: `validation error for path: project ops would sync "Dags/Wiki" of github.com/acme/dags, which overlaps "dags/wiki", the folder git_sync syncs as the default project's wiki; give the project a path that neither is, holds, nor lies in "dags/wiki" or "dags/docs", or give git_sync another path`,
		},
		{
			name: "InGitSyncDocs", global: global, project: ops("github.com/acme/dags", "release", "dags/docs/ops"),
			conflict: `validation error for path: project ops would sync "dags/docs/ops" of github.com/acme/dags, which overlaps "dags/docs", the folder git_sync syncs as the default project's wiki; give the project a path that neither is, holds, nor lies in "dags/wiki" or "dags/docs", or give git_sync another path`,
		},
		{
			name: "HoldsGitSyncPath", global: global, project: ops("github.com/acme/dags", "main", ""),
			conflict: `validation error for path: project ops would sync "." of github.com/acme/dags, which overlaps "dags/wiki", the folder git_sync syncs as the default project's wiki; give the project a path that neither is, holds, nor lies in "dags/wiki" or "dags/docs", or give git_sync another path`,
		},
		{name: "GitSyncOff", global: &gitsync.Config{Repository: "github.com/acme/dags"}, project: ops("github.com/acme/dags", "main", "wiki")},
		{
			name: "AltSSHHost", global: global, project: ops("ssh://git@ssh.github.com:443/acme/dags.git", "main", "ops"),
			conflict: `validation error for repository: project ops's repository is git_sync's, github.com/acme/dags, named with another host name or port, so git_sync would not leave the project's path out; give the project the URL git_sync uses, https://github.com/acme/dags.git`,
		},
		{
			name: "SSHConfigAlias", global: global, project: ops("git@github-work:acme/dags.git", "main", "ops"),
			conflict: `validation error for repository: project ops's repository is git_sync's, github.com/acme/dags, named with another host name or port, so git_sync would not leave the project's path out; give the project the URL git_sync uses, https://github.com/acme/dags.git`,
		},
		{name: "SameHostOtherOwner", global: global, project: ops("gitlab.com/acme/dags", "main", "ops")},
		{
			name: "OtherProjectPath", project: ops("github.com/acme/teams", "main", "ops/etl"),
			others:   map[string]*gitsync.Config{"billing": ops("ssh.github.com/acme/teams", "main", "billing"), "platform": ops("github.com/acme/teams", "main", "OPS")},
			conflict: `validation error for path: project ops would sync "ops/etl" of branch main of github.com/acme/teams, which overlaps "OPS" that project platform syncs; give each project a path that neither is nor holds the other's`,
		},
		{
			name: "OtherBranch", project: ops("github.com/acme/teams", "staging", "ops"),
			others: map[string]*gitsync.Config{"platform": ops("github.com/acme/teams", "main", "ops")},
		},
		{
			name: "OtherProjectOff", project: ops("github.com/acme/teams", "main", "ops"),
			others: map[string]*gitsync.Config{"platform": {Repository: "github.com/acme/teams", Branch: "main", Path: "ops"}},
		},
		{
			name: "ItsOwnSettings", project: ops("github.com/acme/teams", "main", "ops"),
			others: map[string]*gitsync.Config{"Ops": ops("github.com/acme/teams", "main", "ops")},
		},
		{
			name: "InventoryInOtherPath", project: withInventory(ops("github.com/acme/teams", "main", "ops"), "billing/hosts.json"),
			others:   map[string]*gitsync.Config{"billing": ops("github.com/acme/teams", "main", "billing")},
			conflict: `validation error for inventoryPath: project ops would read its node inventories from "billing/hosts.json" of branch main of github.com/acme/teams, which lies in "billing" that project billing syncs, so that project's users could change them; put the inventory file in the project's own path "ops", or where no other project syncs`,
		},
		{
			name: "HoldsOtherInventory", project: ops("github.com/acme/teams", "main", "ops"),
			others:   map[string]*gitsync.Config{"billing": withInventory(ops("github.com/acme/teams", "main", "billing"), "ops/billing.json")},
			conflict: `validation error for path: project ops would sync "ops" of branch main of github.com/acme/teams, which holds "ops/billing.json", the inventory file of project billing, so this project's users could change that project's node inventories; give the project a path that does not hold it`,
		},
		{
			name: "InventoryOutsideOtherPaths", project: withInventory(ops("github.com/acme/teams", "main", "ops"), "inventories/ops.json"),
			others: map[string]*gitsync.Config{"billing": withInventory(ops("github.com/acme/teams", "main", "billing"), "inventories/billing.json")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := gitsync.CheckProjectSync(tt.global, "ops", tt.project, tt.others)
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
