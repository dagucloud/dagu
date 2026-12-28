// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"net/url"
	"regexp"
	"strings"
)

// githubRepository matches a GitHub repository's full name: an account's
// login, then the repository's name.
var githubRepository = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$`)

// GitHubRepository returns the key that a GitHub connection keeps the tokens
// of repository by: its full name, owner/name, in lower case, as GitHub
// compares names without case. It fails with ErrInvalid for anything else.
func GitHubRepository(repository string) (string, error) {
	_, name, _ := strings.Cut(repository, "/")
	if !githubRepository.MatchString(repository) || name == "." || name == ".." {
		return "", invalidf("%q is not a GitHub repository, owner/name", repository)
	}
	return strings.ToLower(repository), nil
}

// GitHubRepositoryOfURL returns the full name of the repository that a
// GitHub HTTPS URL names, https://github.com/owner/name with an optional
// .git, or fails with ErrInvalid.
func GitHubRepositoryOfURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" {
		return "", invalidf("%q is not a GitHub repository URL, https://github.com/owner/name", raw)
	}
	repository := strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
	if _, err := GitHubRepository(repository); err != nil {
		return "", invalidf("%q is not a GitHub repository URL, https://github.com/owner/name", raw)
	}
	return repository, nil
}
