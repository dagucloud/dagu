// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"text/template"
	"time"

	apiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/license"
	workspacepkg "github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubWorkspaceStore struct {
	items []*workspacepkg.Workspace
}

func (s stubWorkspaceStore) Create(context.Context, *workspacepkg.Workspace) error {
	return nil
}

func (s stubWorkspaceStore) GetByID(context.Context, string) (*workspacepkg.Workspace, error) {
	return nil, nil
}

func (s stubWorkspaceStore) GetByName(context.Context, string) (*workspacepkg.Workspace, error) {
	return nil, nil
}

func (s stubWorkspaceStore) List(context.Context) ([]*workspacepkg.Workspace, error) {
	return s.items, nil
}

func (s stubWorkspaceStore) Update(context.Context, *workspacepkg.Workspace) error {
	return nil
}

func (s stubWorkspaceStore) Delete(context.Context, string) error {
	return nil
}

const testBundleHash = "0123456789abcdef"

func TestFormatAssetVersionUsesBundleHashForDevBuilds(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "0.0.0-"+testBundleHash, formatAssetVersion("0.0.0", testBundleHash))
}

func TestFormatAssetVersionSupportsEmptyVersion(t *testing.T) {
	t.Parallel()

	assert.Equal(t, testBundleHash, formatAssetVersion("", testBundleHash))
}

func TestFormatAssetVersionFallsBackToVersionWithoutBundleHash(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "1.2.3", formatAssetVersion("1.2.3", ""))
}

func TestCurrentAssetVersionUsesReleaseVersionAndBundleHashWhenSet(t *testing.T) {
	originalVersion := config.Version
	t.Cleanup(func() { config.Version = originalVersion })

	config.Version = "1.2.3"

	data, err := assetsFS.ReadFile("assets/bundle.js")
	if err != nil {
		assert.Equal(t, "1.2.3", currentAssetVersion())
		return
	}

	assert.Equal(t, formatAssetVersion("1.2.3", hashBundle(data)), currentAssetVersion())
}

func TestDefaultFunctionsExposeInitialWorkspacesJSON(t *testing.T) {
	t.Parallel()

	createdAt := time.Date(2026, time.March, 1, 10, 0, 0, 0, time.UTC)
	updatedAt := time.Date(2026, time.March, 2, 10, 0, 0, 0, time.UTC)
	funcs := defaultFunctions(&funcsConfig{
		WorkspaceStore: stubWorkspaceStore{
			items: []*workspacepkg.Workspace{
				{
					ID:          "ws-1",
					Name:        "ops",
					Description: "Operations",
					CreatedAt:   createdAt,
					UpdatedAt:   updatedAt,
				},
			},
		},
	})

	initialWorkspacesJSON, ok := funcs["initialWorkspacesJSON"].(func() string)
	require.True(t, ok)

	var workspaces []apiv1.WorkspaceResponse
	err := json.Unmarshal([]byte(initialWorkspacesJSON()), &workspaces)
	require.NoError(t, err)
	require.Len(t, workspaces, 1)
	assert.Equal(t, "ws-1", workspaces[0].Id)
	assert.Equal(t, "ops", workspaces[0].Name)
	require.NotNil(t, workspaces[0].Description)
	assert.Equal(t, "Operations", *workspaces[0].Description)
	require.NotNil(t, workspaces[0].CreatedAt)
	assert.True(t, workspaces[0].CreatedAt.Equal(createdAt))
	require.NotNil(t, workspaces[0].UpdatedAt)
	assert.True(t, workspaces[0].UpdatedAt.Equal(updatedAt))
}

// A page reports whether git sync is on as it is when the page renders,
// so a save of its settings shows without a restart.
func TestDefaultFunctionsExposeCurrentGitSync(t *testing.T) {
	t.Parallel()
	on := false
	funcs := defaultFunctions(&funcsConfig{GitSyncEnabled: func() bool { return on }})
	enabled, ok := funcs["gitSyncEnabled"].(func() string)
	require.True(t, ok)
	assert.Equal(t, "false", enabled())
	on = true
	assert.Equal(t, "true", enabled())
}

func TestDefaultFunctionsExposeLicensedTrustedProxyLogin(t *testing.T) {
	t.Parallel()

	licensed := license.NewTestManager(license.FeatureSSO)
	funcs := defaultFunctions(&funcsConfig{
		ProxyEnabled:     true,
		ProxyButtonLabel: "Continue with Corporate SSO",
		LicenseChecker:   licensed.Checker(),
	})

	enabled, ok := funcs["proxyEnabled"].(func() string)
	require.True(t, ok)
	assert.Equal(t, "true", enabled())
	label, ok := funcs["proxyButtonLabel"].(func() string)
	require.True(t, ok)
	assert.Equal(t, "Continue with Corporate SSO", label())

	unlicensed := license.NewTestManager(license.FeatureRBAC)
	funcs = defaultFunctions(&funcsConfig{
		ProxyEnabled:   true,
		LicenseChecker: unlicensed.Checker(),
	})
	enabled = funcs["proxyEnabled"].(func() string)
	assert.Equal(t, "false", enabled())
}

type stubUpdateChecker struct {
	status UpdateStatus
}

func (s stubUpdateChecker) UpdateStatus() UpdateStatus {
	return s.status
}

func renderBaseTemplate(t *testing.T, cfg *funcsConfig) string {
	t.Helper()

	tmpl, err := template.New("base").Funcs(defaultFunctions(cfg)).ParseFS(assetsFS, "templates/base.gohtml")
	require.NoError(t, err)
	tmpl, err = tmpl.Parse(`{{define "content"}}{{end}}`)
	require.NoError(t, err)

	var output bytes.Buffer
	require.NoError(t, tmpl.ExecuteTemplate(&output, "base", nil))
	return output.String()
}

func TestBaseTemplateEscapesProxyButtonLabelForJavaScript(t *testing.T) {
	t.Parallel()

	const label = `</script><script>alert("injected")</script>`
	output := renderBaseTemplate(t, &funcsConfig{
		ProxyEnabled:     true,
		ProxyButtonLabel: label,
	})
	assert.NotContains(t, output, label)
	assert.NotContains(t, output, `</script><script>alert`)
}

func TestBaseTemplateRendersUpdateStatus(t *testing.T) {
	t.Parallel()

	output := renderBaseTemplate(t, &funcsConfig{
		UpdateChecker: stubUpdateChecker{status: UpdateStatus{
			UpdateAvailable:    true,
			LatestVersion:      "v2.1.0",
			UpgradeCommand:     "brew upgrade dagu",
			InstallMethod:      "homebrew",
			RestartRequired:    true,
			RestartCommand:     `</script><script>alert("injected")</script>`,
			RestartStopsRuns:   true,
			RestartCanKeepRuns: true,
		}},
	})

	assert.Contains(t, output, `updateAvailable: "true" === "true"`)
	assert.Contains(t, output, `latestVersion: "v2.1.0"`)
	assert.Contains(t, output, `upgradeCommand: "brew upgrade dagu"`)
	assert.Contains(t, output, `installMethod: "homebrew"`)
	assert.Contains(t, output, `restartRequired: "true" === "true"`)
	assert.Contains(t, output, `restartStopsRuns: "true" === "true"`)
	assert.Contains(t, output, `restartCanKeepRuns: "true" === "true"`)
	assert.NotContains(t, output, `</script><script>alert`)
}

func TestBaseTemplateRendersUpdateStatusWithoutChecker(t *testing.T) {
	t.Parallel()

	output := renderBaseTemplate(t, &funcsConfig{})

	assert.Contains(t, output, `updateAvailable: "false" === "true"`)
	assert.Contains(t, output, `upgradeCommand: ""`)
	assert.Contains(t, output, `restartRequired: "false" === "true"`)
	assert.Contains(t, output, `restartCommand: ""`)
	assert.Contains(t, output, `restartStopsRuns: "false" === "true"`)
	assert.Contains(t, output, `restartCanKeepRuns: "false" === "true"`)
}

func TestDefaultFunctionsExposeLicenseGraceEndsAt(t *testing.T) {
	t.Parallel()

	expiry := time.Date(2026, time.March, 15, 12, 0, 0, 0, time.UTC)

	t.Run("uses claims grace days when present", func(t *testing.T) {
		var checker license.State
		graceDays := 30
		checker.Update(&license.LicenseClaims{
			RegisteredClaims: jwt.RegisteredClaims{
				ExpiresAt: jwt.NewNumericDate(expiry),
			},
			GraceDays: &graceDays,
		}, "tok")

		funcs := defaultFunctions(&funcsConfig{LicenseChecker: &checker})
		graceEndsAtFn, ok := funcs["licenseGraceEndsAt"].(func() string)
		require.True(t, ok)

		assert.Equal(t, "2026-04-14T12:00:00Z", graceEndsAtFn())
	})

	t.Run("falls back to the default grace period", func(t *testing.T) {
		var checker license.State
		checker.Update(&license.LicenseClaims{
			RegisteredClaims: jwt.RegisteredClaims{
				ExpiresAt: jwt.NewNumericDate(expiry),
			},
		}, "tok")

		funcs := defaultFunctions(&funcsConfig{LicenseChecker: &checker})
		graceEndsAtFn, ok := funcs["licenseGraceEndsAt"].(func() string)
		require.True(t, ok)

		assert.Equal(t, "2026-03-29T12:00:00Z", graceEndsAtFn())
	})
}

// A license date built from a JWT claim is in the server's local zone, so the
// rendered value must name the same instant whatever that zone is.
func TestDefaultFunctionsKeepLicenseDateInstants(t *testing.T) {
	t.Parallel()

	expiry := time.Date(2026, time.March, 15, 20, 0, 0, 0, time.UTC)
	graceDays := 30
	var checker license.State
	checker.Update(&license.LicenseClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(expiry.In(time.FixedZone("UTC+9", 9*60*60))),
		},
		GraceDays: &graceDays,
	}, "tok")
	funcs := defaultFunctions(&funcsConfig{LicenseChecker: &checker})

	for name, want := range map[string]time.Time{
		"licenseExpiry":      expiry,
		"licenseGraceEndsAt": expiry.AddDate(0, 0, graceDays),
	} {
		fn, ok := funcs[name].(func() string)
		require.True(t, ok)
		got, err := time.Parse(time.RFC3339, fn())
		require.NoError(t, err)
		assert.True(t, want.Equal(got), "%s: want %s, got %s", name, want, got)
	}
}

func TestDefaultFunctionsExposeConfiguredLicenseFailure(t *testing.T) {
	t.Setenv("DAGU_LICENSE", "invalid-license-token")
	t.Setenv("DAGU_LICENSE_KEY", "")
	t.Setenv("DAGU_LICENSE_FILE", "")

	pubKey, err := license.PublicKey()
	require.NoError(t, err)
	manager := license.NewManager(license.ManagerConfig{LicenseDir: t.TempDir()}, pubKey, nil, nil)
	require.NoError(t, manager.Start(context.Background()))

	funcs := defaultFunctions(&funcsConfig{LicenseManager: manager})
	licenseError, ok := funcs["licenseError"].(func() string)
	require.True(t, ok)
	assert.Contains(t, licenseError(), "License token verification failed")
}

// The page tells the UI whether namespaces are on, so it chooses between the
// namespace and workspace selectors before its first request.
func TestBaseTemplateRendersNamespacesSwitch(t *testing.T) {
	t.Parallel()

	assert.Contains(t, renderBaseTemplate(t, &funcsConfig{NamespacesEnabled: true}),
		`namespacesEnabled: "true" === "true"`)
	assert.Contains(t, renderBaseTemplate(t, &funcsConfig{}),
		`namespacesEnabled: "false" === "true"`)
}
