// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/transport"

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

	// FromConfigFile reports that git_sync in the server's config.yaml, or
	// its environment variables, set the settings, which the API then does
	// not change.
	FromConfigFile bool
}

// AuthConfig holds authentication configuration for Git operations.
type AuthConfig struct {
	// Type is the authentication type: "token", "ssh", or "connection".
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

	// Connection names the namespace's GitHub connection whose tokens
	// authenticate, for AuthTypeConnection.
	Connection string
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
	// AuthTypeConnection authenticates with the tokens of a GitHub
	// connection, which a service's TokenSource hands out.
	AuthTypeConnection = "connection"
)

// TokenSource returns the token of the connection named connection for
// repository, the full name of a GitHub repository.
type TokenSource func(ctx context.Context, connection, repository string) (string, error)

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
// global, the git sync of paths.dags_dir, leaves out while namespaces are on:
// paths.namespaces_dir when it lies inside paths.dags_dir, and the path that
// each enabled sync of namespaces syncs of global's repository, with its
// inventory file. Repository URLs are compared after normalization;
// branches are not compared.
func ExcludedPaths(cfg *config.Config, global *Config, namespaces []*Config) []string {
	if !cfg.NamespacesEnabled {
		return nil
	}
	var excluded []string
	// paths.namespaces_dir, and each namespace directory linked from it, is
	// left out under each local folder git_sync writes that holds it: the
	// DAG directory, and the wiki folder, which takes the repository's
	// wiki/ or legacy docs/.
	namespaceDirs := namespaceDirs(cfg.Paths.NamespacesDir)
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
		for _, namespaceDir := range namespaceDirs {
			rel, ok := namespacesDirWithin(namespaceDir, root.local)
			if !ok {
				continue
			}
			for _, dir := range root.repoDirs {
				excluded = append(excluded, cleanRepoPath(path.Join(cleanRepoPath(global.Path), dir, rel)))
			}
		}
	}
	for _, namespace := range namespaces {
		if namespace == nil || !namespace.Enabled || global.Repository == "" {
			continue
		}
		if repositoryKey(global.Repository) == repositoryKey(namespace.Repository) {
			excluded = append(excluded, cleanRepoPath(namespace.Path))
			// The namespace's inventory file may lie outside its path.
			if namespace.InventoryPath != "" {
				excluded = append(excluded, cleanRepoPath(namespace.InventoryPath))
			}
		}
	}
	return excluded
}

// namespaceDirs returns namespacesDir and each directory a symbolic link in it
// leads to, as a namespace directory may lie elsewhere through a link.
func namespaceDirs(namespacesDir string) []string {
	if namespacesDir == "" {
		return nil
	}
	dirs := []string{namespacesDir}
	entries, err := os.ReadDir(namespacesDir)
	if err != nil {
		return dirs
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		if target, err := filepath.EvalSymlinks(filepath.Join(namespacesDir, entry.Name())); err == nil {
			dirs = append(dirs, target)
		}
	}
	return dirs
}

// namespacesDirWithin returns the slash path of namespacesDir relative to
// root, "." when they are one, and reports whether it lies inside root.
// Paths are compared after resolving links and without regard to case, as
// a case-insensitive volume may spell one directory two ways; exclusions
// match so anyway.
func namespacesDirWithin(namespacesDir, root string) (string, bool) {
	if namespacesDir == "" || root == "" {
		return "", false
	}
	rel, err := filepath.Rel(strings.ToLower(resolvedPath(root)), strings.ToLower(resolvedPath(namespacesDir)))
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
	repo = strings.TrimSpace(repo)
	if !(&GitClient{}).isFullURL(repo) {
		// A clone takes a URL it does not know as an HTTPS one.
		repo = "https://" + repo
	}
	// The endpoint is read as go-git reads it for a clone, scp-like forms
	// included, and names host[:port]/org/repo; a port is kept only when
	// it is not its protocol's default.
	ep, err := transport.NewEndpoint(repo)
	if err != nil {
		return strings.ToLower(repo)
	}
	if ep.Protocol == "file" {
		return localRepositoryKey(ep.Path)
	}
	host := ep.Host
	if ep.Port != 0 && ep.Port != defaultPorts[ep.Protocol] {
		host += ":" + strconv.Itoa(ep.Port)
	}
	repoPath := strings.TrimSuffix(strings.Trim(ep.Path, "/"), ".git")
	return strings.ToLower(host + "/" + repoPath)
}

// localRepositoryKey returns p, the path of a repository on this machine,
// spelled so that its spellings compare equal: as a path or as a file URL,
// with either slash, and with redundant segments.
func localRepositoryKey(p string) string {
	p = filepath.ToSlash(p)
	if len(p) > 2 && p[0] == '/' && p[2] == ':' {
		// A file URL spells a Windows drive as /C:/.
		p = p[1:]
	}
	return strings.ToLower(strings.TrimSuffix(path.Clean(p), ".git"))
}

// defaultPorts holds the port each protocol uses when a URL names none.
var defaultPorts = map[string]int{"https": 443, "http": 80, "ssh": 22}

// repoPathInside reports whether p, a path from the repository's root,
// stays inside the repository, as a pull requires of Config.Path.
func repoPathInside(p string) bool {
	if filepath.IsAbs(p) || filepath.VolumeName(p) != "" {
		return false
	}
	root := path.Clean(filepath.ToSlash(p))
	return !path.IsAbs(root) && root != ".." && !strings.HasPrefix(root, "../")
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
		InventoryPath:  cfg.InventoryPath,
		FromConfigFile: true,
	}
}
