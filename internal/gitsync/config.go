// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
)

// Config holds the configuration for Git sync functionality.
type Config struct {
	// Enabled indicates whether Git sync is enabled.
	Enabled bool

	// Repository is the Git repository URL.
	// Format: github.com/org/repo or https://github.com/org/repo.git
	Repository string

	// Branch is the branch to sync with.
	Branch string

	// Path is the subdirectory within the repository to sync.
	// Empty string means root directory.
	Path string

	// Auth contains authentication configuration.
	Auth AuthConfig

	// AutoSync contains auto-sync configuration.
	AutoSync AutoSyncConfig

	// PushEnabled indicates whether pushing changes is allowed.
	PushEnabled bool

	// Commit contains commit configuration.
	Commit CommitConfig

	// InventoryPath is the path, from the repository root, of a JSON file
	// that holds the node inventories. Empty means a pull leaves the
	// inventories alone.
	InventoryPath string
}

// AuthConfig holds authentication configuration for Git operations.
type AuthConfig struct {
	// Type is the authentication type: "token" or "ssh".
	Type string

	// Token is the personal access token for HTTPS authentication.
	Token string

	// SSHKeyPath is the path to the SSH private key file.
	SSHKeyPath string

	// SSHKey is the SSH private key in PEM form. It takes precedence over
	// SSHKeyPath.
	SSHKey string

	// SSHPassphrase is the passphrase for the SSH key (optional).
	SSHPassphrase string
}

// AutoSyncConfig holds configuration for automatic synchronization.
type AutoSyncConfig struct {
	// Enabled indicates whether auto-sync is enabled.
	Enabled bool

	// OnStartup indicates whether to sync on server startup.
	OnStartup bool

	// Interval is the sync interval in seconds.
	// 0 means auto-sync is disabled (pull on startup only).
	Interval int
}

// CommitConfig holds configuration for Git commits.
type CommitConfig struct {
	// AuthorName is the name to use for commits.
	// Defaults to "Dagu" if not specified.
	AuthorName string

	// AuthorEmail is the email to use for commits.
	// Defaults to "dagu@localhost" if not specified.
	AuthorEmail string
}

// AuthType constants for authentication types.
const (
	AuthTypeToken = "token"
	AuthTypeSSH   = "ssh"
)

// IsValid returns true if the configuration is valid for sync operations.
func (c *Config) IsValid() bool {
	return c.Enabled && c.Repository != "" && c.Branch != ""
}

// GetAuthorName returns the commit author name, using default if not set.
func (c *Config) GetAuthorName() string {
	if c.Commit.AuthorName != "" {
		return c.Commit.AuthorName
	}
	return "Dagu"
}

// GetAuthorEmail returns the commit author email, using default if not set.
func (c *Config) GetAuthorEmail() string {
	if c.Commit.AuthorEmail != "" {
		return c.Commit.AuthorEmail
	}
	return "dagu@localhost"
}

// SharedPath returns the path, relative to c.Path, of the files of c's
// repository that other syncs too: "." when other syncs all of them. It
// reports false when other syncs another repository or none of c's files.
// Branches are not compared.
func (c *Config) SharedPath(other *Config) (string, bool) {
	if c.Repository == "" || repositoryKey(c.Repository) != repositoryKey(other.Repository) {
		return "", false
	}
	mine, theirs := cleanRepoPath(c.Path), cleanRepoPath(other.Path)
	switch {
	case mine == theirs, theirs == ".", strings.HasPrefix(mine, theirs+"/"):
		return ".", true
	case mine == ".":
		return theirs, true
	case strings.HasPrefix(theirs, mine+"/"):
		return strings.TrimPrefix(theirs, mine+"/"), true
	}
	return "", false
}

// ExcludedPaths returns the paths, relative to global.Path, that global,
// the git sync of paths.dags_dir, leaves out while projects are on:
// paths.projects_dir when it lies inside paths.dags_dir, and each path of
// global's repository that an enabled sync of projects syncs too.
func ExcludedPaths(cfg *config.Config, global *Config, projects []*Config) []string {
	if !cfg.ProjectsEnabled {
		return nil
	}
	var excluded []string
	if cfg.Paths.ProjectsDir != "" && cfg.Paths.DAGsDir != "" {
		rel, err := filepath.Rel(resolvedPath(cfg.Paths.DAGsDir), resolvedPath(cfg.Paths.ProjectsDir))
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			excluded = append(excluded, filepath.ToSlash(rel))
		}
	}
	for _, project := range projects {
		if project == nil || !project.Enabled {
			continue
		}
		if shared, ok := global.SharedPath(project); ok {
			excluded = append(excluded, shared)
		}
	}
	return excluded
}

// resolvedPath returns dir with the symbolic links of its longest existing
// part resolved, so that a directory not made yet resolves as its parent.
func resolvedPath(dir string) string {
	dir = filepath.Clean(dir)
	rest := ""
	for {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(resolved, rest)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return filepath.Join(dir, rest)
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

// repositoryKey returns repo spelled so that the spellings of one
// repository's URL compare equal.
func repositoryKey(repo string) string {
	repo = strings.ToLower(strings.TrimSpace(repo))
	repo = strings.TrimSuffix(strings.TrimSuffix(repo, "/"), ".git")
	for _, scheme := range []string{"https://", "http://", "ssh://"} {
		repo = strings.TrimPrefix(repo, scheme)
	}
	// git@host:org/repo and ssh://git@host/org/repo name host/org/repo.
	if rest, ok := strings.CutPrefix(repo, "git@"); ok {
		repo = strings.Replace(rest, ":", "/", 1)
	}
	return repo
}

// cleanRepoPath returns p, a path in a repository, cleaned and relative to
// the repository's root, which it spells ".".
func cleanRepoPath(p string) string {
	cleaned := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(p, `\`, "/")), "/")
	if cleaned == "" {
		return "."
	}
	return cleaned
}

// NewConfigFromGlobal creates a gitsync.Config from the global configuration.
func NewConfigFromGlobal(cfg config.GitSyncConfig) *Config {
	return &Config{
		Enabled:     cfg.Enabled,
		Repository:  cfg.Repository,
		Branch:      cfg.Branch,
		Path:        cfg.Path,
		PushEnabled: cfg.PushEnabled,
		Auth: AuthConfig{
			Type:          cfg.Auth.Type,
			Token:         cfg.Auth.Token,
			SSHKeyPath:    cfg.Auth.SSHKeyPath,
			SSHPassphrase: cfg.Auth.SSHPassphrase,
		},
		AutoSync: AutoSyncConfig{
			Enabled:   cfg.AutoSync.Enabled,
			OnStartup: cfg.AutoSync.OnStartup,
			Interval:  cfg.AutoSync.Interval,
		},
		Commit: CommitConfig{
			AuthorName:  cfg.Commit.AuthorName,
			AuthorEmail: cfg.Commit.AuthorEmail,
		},
		InventoryPath: cfg.InventoryPath,
	}
}
