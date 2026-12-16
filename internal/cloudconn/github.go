// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudconn

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

const (
	githubAPI = "https://api.github.com"
	// githubPage is the most repositories GitHub lists per page.
	githubPage = 100
	// MaxGitHubRepositories bounds the repositories GitHubRepositories lists.
	MaxGitHubRepositories = 1000
	// githubReplyLimit bounds what is read of one page of repositories,
	// which GitHub lists with every field of each.
	githubReplyLimit = 8 << 20
	// scopeMetadataRead lets a token list an installation's repositories,
	// and nothing more.
	scopeMetadataRead = "metadata:read"
)

// Repository is a GitHub repository that Dagu Cloud's GitHub App reaches.
type Repository struct {
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
}

// GitHubRepositories returns up to MaxGitHubRepositories repositories that
// Dagu Cloud's GitHub App reaches in the account, listed with a token that
// lists them and nothing more.
func (c *Client) GitHubRepositories(ctx context.Context, accountID string) ([]Repository, error) {
	token, err := c.Token(ctx, TokenRequest{
		Provider:  connection.ProviderGitHub,
		AccountID: accountID,
		Scopes:    []string{scopeMetadataRead},
		MinTTL:    time.Minute,
	})
	if err != nil {
		return nil, err
	}
	base := c.githubAPI
	if base == "" {
		base = githubAPI
	}
	var repositories []Repository
	for page := 1; len(repositories) < MaxGitHubRepositories; page++ {
		listed, err := c.repositoryPage(ctx, base, token.AccessToken, page)
		if err != nil {
			return nil, err
		}
		repositories = append(repositories, listed...)
		if len(listed) < githubPage {
			break
		}
	}
	return repositories[:min(len(repositories), MaxGitHubRepositories)], nil
}

func (c *Client) repositoryPage(ctx context.Context, base, token string, page int) ([]Repository, error) {
	url := base + "/installation/repositories?per_page=" + strconv.Itoa(githubPage) + "&page=" + strconv.Itoa(page)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("listing GitHub repositories: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("listing GitHub repositories: GitHub answered %d", res.StatusCode)
	}
	var listed struct {
		Repositories []Repository `json:"repositories"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, githubReplyLimit)).Decode(&listed); err != nil {
		return nil, fmt.Errorf("listing GitHub repositories: %w", err)
	}
	return listed.Repositories, nil
}
