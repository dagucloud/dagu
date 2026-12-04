// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import (
	"net/url"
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

// ExcludedPaths returns the paths, relative to the repository's root, that
// global, the git sync of paths.dags_dir, leaves out while projects are on:
// paths.projects_dir when it lies inside paths.dags_dir, and the path that
// each enabled sync of projects syncs of global's repository, with its
// inventory file. Repository URLs are compared after normalization;
// branches are not compared.
func ExcludedPaths(cfg *config.Config, global *Config, projects []*Config) []string {
	if !cfg.ProjectsEnabled {
		return nil
	}
	var excluded []string
	// paths.projects_dir is left out under each local folder git_sync
	// writes that holds it: the DAG directory, and the wiki folder, which
	// takes the repository's wiki/ or legacy docs/.
	wikiDir := cfg.Paths.WikiDir
	if wikiDir == "" {
		wikiDir = filepath.Join(cfg.Paths.DAGsDir, "wiki")
	}
	for _, root := range []struct {
		local    string
		repoDirs []string
	}{
		{cfg.Paths.DAGsDir, []string{"."}},
		{wikiDir, []string{"wiki", "docs"}},
	} {
		rel, ok := projectsDirWithin(cfg.Paths.ProjectsDir, root.local)
		if !ok {
			continue
		}
		for _, dir := range root.repoDirs {
			excluded = append(excluded, cleanRepoPath(path.Join(cleanRepoPath(global.Path), dir, rel)))
		}
	}
	for _, project := range projects {
		if project == nil || !project.Enabled || global.Repository == "" {
			continue
		}
		if repositoryKey(global.Repository) == repositoryKey(project.Repository) {
			excluded = append(excluded, cleanRepoPath(project.Path))
			// The project's inventory file may lie outside its path.
			if project.InventoryPath != "" {
				excluded = append(excluded, cleanRepoPath(project.InventoryPath))
			}
		}
	}
	return excluded
}

// projectsDirWithin returns the slash path of projectsDir relative to
// root, "." when they are one, and reports whether it lies inside root. Paths are compared after
// resolving links and without regard to case, as a case-insensitive volume
// may spell one directory two ways; exclusions match so anyway.
func projectsDirWithin(projectsDir, root string) (string, bool) {
	if projectsDir == "" || root == "" {
		return "", false
	}
	rel, err := filepath.Rel(strings.ToLower(resolvedPath(root)), strings.ToLower(resolvedPath(projectsDir)))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", false
	}
	return filepath.ToSlash(rel), true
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
	if !strings.Contains(repo, "://") && !strings.HasPrefix(repo, "git@") {
		// A clone takes a URL without a scheme as an HTTPS one.
		repo = "https://" + repo
	}
	if u, err := url.Parse(repo); err == nil && u.Host != "" {
		// A URL names host/org/repo; a port is kept only when it is not
		// its scheme's default.
		host := u.Hostname()
		if port := u.Port(); port != "" && port != defaultPorts[u.Scheme] {
			host += ":" + port
		}
		repo = host + u.Path
	} else if rest, ok := strings.CutPrefix(repo, "git@"); ok {
		// git@host:org/repo and git@host:/org/repo name host/org/repo.
		host, repoPath, _ := strings.Cut(rest, ":")
		repo = host + "/" + strings.TrimPrefix(repoPath, "/")
	}
	return strings.TrimSuffix(strings.TrimSuffix(repo, "/"), ".git")
}

// defaultPorts holds the port each URL scheme uses when it names none.
var defaultPorts = map[string]string{"https": "443", "http": "80", "ssh": "22"}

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
