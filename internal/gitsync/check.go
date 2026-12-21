// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gitsync

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/ssh"
)

// CheckNamespaceSync returns a *ValidationError that names what conflicts
// and how to fix it when namespace, the git sync settings of the namespace
// called name, cannot run beside global, git_sync's settings, and others,
// the settings of the other namespaces by name. Settings that are nil or not
// enabled conflict with nothing. namespace conflicts when:
//
//   - its path or inventory file is not inside its repository, as a pull
//     reads them, lies in a .git folder, or holds a backslash, or its
//     inventory file is the repository's root;
//   - its path in git_sync's repository is, holds, or lies in git_sync's
//     wiki/ or legacy docs/ folder, so git_sync would take the other folder
//     as the default namespace's wiki;
//   - its repository is git_sync's, named by a URL with another host name
//     or port, so git_sync would not leave the namespace's path out;
//   - another namespace syncs the same branch of its repository, and their
//     paths are one, or one holds the other;
//   - another namespace syncs the same branch of its repository, and one
//     namespace's path holds the other's inventory file.
func CheckNamespaceSync(global *Config, name string, namespace *Config, others map[string]*Config) error {
	if namespace == nil || !namespace.Enabled {
		return nil
	}
	// The checks below, and the paths git_sync leaves out, read each path
	// cleaned and with \ as a separator, which a pull reads otherwise. A
	// path also reads the same on every server that shares the settings.
	for _, field := range []struct{ name, value string }{{"path", namespace.Path}, {"inventoryPath", namespace.InventoryPath}} {
		switch {
		case strings.Contains(field.value, `\`):
			return &ValidationError{Field: field.name, Message: fmt.Sprintf(
				"namespace %s's %s %q holds a backslash; separate its folders with /, as Git does",
				name, field.name, field.value)}
		case !repoPathInside(field.value):
			return &ValidationError{Field: field.name, Message: fmt.Sprintf(
				"namespace %s's %s %q is not inside the repository; give a path from the repository's root, with no leading / and no ..",
				name, field.name, field.value)}
		case slices.ContainsFunc(strings.Split(path.Clean(field.value), "/"), func(part string) bool { return strings.EqualFold(part, ".git") }):
			// A clone keeps Git's own files there, which a sync must not write.
			return &ValidationError{Field: field.name, Message: fmt.Sprintf(
				"namespace %s's %s %q lies in a .git folder, which holds Git's own files; give a folder of the repository",
				name, field.name, field.value)}
		}
	}
	if namespace.InventoryPath != "" && cleanRepoPath(namespace.InventoryPath) == "." {
		return &ValidationError{Field: "inventoryPath", Message: fmt.Sprintf(
			"namespace %s's inventoryPath %q names the repository's root, not a file; give the path of its inventory file",
			name, namespace.InventoryPath)}
	}
	namespacePath := cleanRepoPath(namespace.Path)
	repo := repositoryHostKey(namespace.Repository)
	if global != nil && global.Enabled && global.Repository != "" {
		switch {
		case repositoryKey(global.Repository) == repositoryKey(namespace.Repository):
			for _, dir := range []string{wikiDir, legacyDocsDir} {
				wiki := cleanRepoPath(path.Join(cleanRepoPath(global.Path), dir))
				if repoPathsOverlap(namespacePath, wiki) {
					globalPath := cleanRepoPath(global.Path)
					return &ValidationError{Field: "path", Message: fmt.Sprintf(
						"namespace %s would sync %q of %s, which overlaps %q, the folder git_sync syncs as the default namespace's wiki; give the namespace a path that neither is, holds, nor lies in %q or %q, or give git_sync another path",
						name, namespacePath, repo, wiki,
						path.Join(globalPath, wikiDir), path.Join(globalPath, legacyDocsDir))}
				}
			}
		case repositoryHostKey(global.Repository) == repo:
			return &ValidationError{Field: "repository", Message: fmt.Sprintf(
				"namespace %s's repository is git_sync's, %s, named with another host name or port, so git_sync would not leave the namespace's path out; give the namespace the URL git_sync uses, %s",
				name, repo, DisplayURL(global.Repository))}
		}
	}
	names := make([]string, 0, len(others))
	for otherName := range others {
		names = append(names, otherName)
	}
	slices.Sort(names)
	for _, otherName := range names {
		other := others[otherName]
		if other == nil || !other.Enabled || strings.EqualFold(otherName, name) {
			continue
		}
		if repositoryHostKey(other.Repository) != repo || other.Branch != namespace.Branch {
			continue
		}
		otherPath := cleanRepoPath(other.Path)
		if repoPathsOverlap(namespacePath, otherPath) {
			return &ValidationError{Field: "path", Message: fmt.Sprintf(
				"namespace %s would sync %q of branch %s of %s, which overlaps %q that namespace %s syncs; give each namespace a path that neither is nor holds the other's",
				name, namespacePath, namespace.Branch, repo, otherPath, otherName)}
		}
		// The users of a namespace publish the files of its path, so a file
		// there that another namespace reads as its inventory file lets them
		// change that namespace's node inventories.
		if inventory := cleanRepoPath(namespace.InventoryPath); namespace.InventoryPath != "" && repoPathsOverlap(otherPath, inventory) {
			return &ValidationError{Field: "inventoryPath", Message: fmt.Sprintf(
				"namespace %s would read its node inventories from %q of branch %s of %s, which lies in %q that namespace %s syncs, so that namespace's users could change them; put the inventory file in the namespace's own path %q, or where no other namespace syncs",
				name, inventory, namespace.Branch, repo, otherPath, otherName, namespacePath)}
		}
		if inventory := cleanRepoPath(other.InventoryPath); other.InventoryPath != "" && repoPathsOverlap(namespacePath, inventory) {
			return &ValidationError{Field: "path", Message: fmt.Sprintf(
				"namespace %s would sync %q of branch %s of %s, which holds %q, the inventory file of namespace %s, so this namespace's users could change that namespace's node inventories; give the namespace a path that does not hold it",
				name, namespacePath, namespace.Branch, repo, inventory, otherName)}
		}
	}
	return nil
}

// repoPathsOverlap reports whether a and b, cleaned paths in a repository,
// are one or one holds the other, compared without regard to case, as
// exclusions are.
func repoPathsOverlap(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	return a == b || a == "." || b == "." || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// sshConfig reads the HostName that an SSH host alias stands for, as the
// clone's transport reads it from the user's ssh_config files.
var sshConfig interface {
	Get(alias, key string) string
} = ssh.DefaultSSHConfig

// hostAliases maps the host names that Git hosts serve SSH on, through
// port 443, to their main host name.
var hostAliases = map[string]string{
	"ssh.github.com":       "github.com",
	"altssh.gitlab.com":    "gitlab.com",
	"altssh.bitbucket.org": "bitbucket.org",
}

// repositoryHostKey returns repo spelled as repositoryKey spells it, with
// its host name resolved through ssh_config and hostAliases and with no
// port, so URLs of one repository on one host compare equal however they
// reach it.
func repositoryHostKey(repo string) string {
	repo = strings.TrimSpace(repo)
	if !(&GitClient{}).isFullURL(repo) {
		repo = "https://" + repo
	}
	ep, err := transport.NewEndpoint(repo)
	if err != nil {
		return strings.ToLower(repo)
	}
	if ep.Protocol == "file" {
		return localRepositoryKey(ep.Path)
	}
	host := ep.Host
	if ep.Protocol == "ssh" && sshConfig != nil {
		if hostName := sshConfig.Get(ep.Host, "Hostname"); hostName != "" {
			host = hostName
		}
	}
	host = strings.ToLower(host)
	if alias, ok := hostAliases[host]; ok {
		host = alias
	}
	return strings.ToLower(host + "/" + strings.TrimSuffix(strings.Trim(ep.Path, "/"), ".git"))
}

// DisplayURL returns the repository URL repo as it may be shown: without
// the user information of an HTTP or HTTPS URL, which may be a token,
// without the password of any other URL, and, for a URL that does not
// parse, without all that may be user information.
func DisplayURL(repo string) string {
	if IsSCPLike(repo) {
		// An scp-like URL names an SSH user and no password.
		return repo
	}
	if !strings.Contains(repo, "://") {
		// A clone takes a URL without a scheme as an HTTPS one.
		u, err := url.Parse("https://" + repo)
		if err != nil {
			return withoutUserinfo(repo)
		}
		if u.User == nil {
			return repo
		}
		u.User = nil
		return strings.TrimPrefix(u.String(), "https://")
	}
	u, err := url.Parse(repo)
	if err != nil {
		return withoutUserinfo(repo)
	}
	switch {
	case u.User == nil:
	case strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https"):
		u.User = nil
	default:
		u.User = url.User(u.User.Username())
	}
	return u.String()
}

// redactedError is an error whose message leaves out the credentials that
// the message of the error it wraps carries.
type redactedError struct {
	msg string
	err error
}

func (e *redactedError) Error() string { return e.msg }

func (e *redactedError) Unwrap() error { return e.err }

// redactCredentials returns err with the credentials of cfg left out of
// its message, as redactCredentialText leaves them out.
func redactCredentials(err error, cfg *Config) error {
	msg := redactCredentialText(err.Error(), cfg)
	if msg == err.Error() {
		return err
	}
	return &redactedError{msg: msg, err: err}
}

// redactToken returns text without token, raw or as the HTTP basic
// credentials it is sent as with user.
func redactToken(text, user, token string) string {
	if token == "" {
		return text
	}
	basic := base64.StdEncoding.EncodeToString([]byte(user + ":" + token))
	return strings.ReplaceAll(strings.ReplaceAll(text, basic, "REDACTED"), token, "REDACTED")
}

// urlUserinfo matches the scheme of a URL in a text and all of the URL up
// to its last "@", where its user information may end: in a URL that does
// not parse, it may hold a "/".
var urlUserinfo = regexp.MustCompile(`\b([a-zA-Z][a-zA-Z0-9+.-]*)://([^\s"'<>]*)@`)

// urlParseError matches the error of a URL holding an "@" that did not
// parse, which may repeat parts of its user information.
var urlParseError = regexp.MustCompile(`parse "([^"]*@[^"]*)"`)

// redactCredentialText returns text without the credentials of cfg. Those
// its repository URL carries: the password, or the user name of an HTTP or
// HTTPS URL with an empty password or none, which may be a token, in each
// form a URL may spell it and as the HTTP basic credentials a clone sends
// them as. Its token, also as the HTTP basic credentials it is sent as,
// which a server's error response may repeat. When the repository URL, or
// a URL the text names, does not parse and may carry credentials, the text
// only says so, since a parse error repeats parts of them. The text also
// leaves out such credentials of any other URL in it, as a saved error may
// name a repository URL that has since changed.
func redactCredentialText(text string, cfg *Config) string {
	text = redactRepoCredentials(text, cfg.Repository)
	text = redactToken(text, tokenAuthUser, cfg.Auth.Token)
	if m := urlParseError.FindStringSubmatch(text); m != nil {
		return "the repository URL is not a valid Git URL: " + DisplayURL(m[1])
	}
	return urlUserinfo.ReplaceAllStringFunc(text, func(match string) string {
		parts := urlUserinfo.FindStringSubmatch(match)
		scheme, userinfo := parts[1], parts[2]
		if !strings.EqualFold(scheme, "http") && !strings.EqualFold(scheme, "https") && !strings.Contains(userinfo, ":") {
			return match
		}
		return scheme + "://REDACTED@"
	})
}

// redactRepoCredentials returns text without the credentials that repo
// carries, as redactCredentialText describes.
func redactRepoCredentials(text, repo string) string {
	if IsSCPLike(repo) {
		return text
	}
	full := repo
	if !strings.Contains(full, "://") {
		full = "https://" + full
	}
	u, err := url.Parse(full)
	if err != nil {
		if !strings.Contains(repo, "@") {
			return text
		}
		return "the repository URL is not a valid Git URL: " + DisplayURL(repo)
	}
	if u.User == nil {
		return text
	}
	password, _ := u.User.Password()
	secret := password
	if secret == "" {
		if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
			return text
		}
		secret = u.User.Username()
	}
	if secret == "" {
		return text
	}
	// A clone sends the URL's user information as HTTP basic credentials.
	basic := base64.StdEncoding.EncodeToString([]byte(u.User.Username() + ":" + password))
	for _, form := range []string{basic, secret, url.PathEscape(secret), url.QueryEscape(secret), url.User(secret).String()} {
		text = strings.ReplaceAll(text, form, "REDACTED")
	}
	return text
}

// withoutUserinfo returns repo, a URL that does not parse, without all up
// to its last "@": where its user information ends is not known, so all
// that may be in it is left out.
func withoutUserinfo(repo string) string {
	at := strings.LastIndex(repo, "@")
	if at < 0 {
		return repo
	}
	if scheme, _, ok := strings.Cut(repo, "://"); ok && !strings.Contains(scheme, "@") {
		return scheme + "://" + repo[at+1:]
	}
	return repo[at+1:]
}
