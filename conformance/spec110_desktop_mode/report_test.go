// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec110_desktop_mode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// profileReport is what dagu desktop report prints.
type profileReport struct {
	ProfileID             string            `json:"profileId"`
	ConfigFile            string            `json:"configFile"`
	Paths                 map[string]string `json:"paths"`
	BasePath              string            `json:"basePath"`
	APIPath               string            `json:"apiPath"`
	Kept                  map[string]string `json:"kept"`
	Credentials           []string          `json:"credentials"`
	Unsupported           []string          `json:"unsupported"`
	StoreKeyFingerprint   *string           `json:"storeKeyFingerprint"`
	LegacySuspendFlagsDir *string           `json:"legacySuspendFlagsDir"`
	Eligibility           eligibility       `json:"eligibility"`
}

type eligibility struct {
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// TestDesktopReport shows the report of a profile: its absolute paths, the
// variables it keeps, the names of those it does not carry over, and no
// value of a credential. The report writes nothing.
func TestDesktopReport(t *testing.T) {
	t.Parallel()
	install := newInstall(t, harness.Binary(t))
	home := filepath.Join(t.TempDir(), "home")
	secrets := map[string]string{
		"DAGU_AUTH_TOKEN_SECRET":     "token-secret-5f1c",
		"DAGU_ENCRYPTION_KEY":        "store-key-8a2e",
		"DAGU_SECRETS_VAULT_ADDRESS": "https://dagu:vault-token-3b7d@vault.example.com",
		"DAGU_EXPERIMENT":            "unsupported-value-9c4a",
	}
	env := []string{
		"DAGU_HOME=" + home,
		"DAGU_AUTH_MODE=builtin",
		"DAGU_TZ=Asia/Tokyo",
		"DAGU_LOG_DIR=logs",
		"DAGU_BASE_PATH=/dagu",
	}
	for name, value := range secrets {
		env = append(env, name+"="+value)
	}

	result := install.run(t, env, "desktop", "report")

	result.ExpectExitCode(0)
	report := decodeReport(t, result)
	assert.Regexp(t, regexp.MustCompile(`^[0-9a-f]{64}$`), report.ProfileID)
	assert.Equal(t, filepath.Join(home, "config.yaml"), report.ConfigFile)
	assert.Equal(t, filepath.Join(home, "data"), report.Paths["paths.data_dir"])
	assert.Equal(t, filepath.Join(home, "data", "users"), report.Paths["paths.users_dir"])
	assert.Equal(t, install.dagu.ProjectPath("logs"), report.Paths["paths.log_dir"])
	assert.NotContains(t, report.Paths, "paths.executable")
	assert.NotContains(t, report.Paths, "paths.dag_runs_dir", "a folder that follows paths.data_dir is not recorded")
	assert.NotContains(t, report.Paths, "paths.suspend_flags_dir")
	for setting, path := range report.Paths {
		assert.True(t, filepath.IsAbs(path), "%s is %q", setting, path)
	}
	assert.Equal(t, "/dagu", report.BasePath)
	assert.Equal(t, "/dagu/api/v1", report.APIPath)
	assert.Equal(t, "Asia/Tokyo", report.Kept["DAGU_TZ"])
	assert.Equal(t, install.dagu.ProjectPath("logs"), report.Kept["DAGU_LOG_DIR"])
	assert.Equal(t, home, report.Kept["DAGU_HOME"])
	assert.Subset(t, report.Credentials, []string{"DAGU_AUTH_TOKEN_SECRET", "DAGU_ENCRYPTION_KEY", "DAGU_SECRETS_VAULT_ADDRESS"})
	assert.Contains(t, report.Unsupported, "DAGU_EXPERIMENT")
	// A recorded fingerprint must stay valid across versions, so the value
	// for a known key is fixed.
	require.NotNil(t, report.StoreKeyFingerprint)
	assert.Equal(t, "1096651e3cbc7b3c7ae94bd6c9d855b5078c9d53b8cb5fcf04fd63698f1c7854", *report.StoreKeyFingerprint)
	assert.Equal(t, eligibility{Verdict: "window", Reason: "setup"}, report.Eligibility)
	for _, value := range secrets {
		result.ExpectStdoutNotContains(value)
	}
	result.ExpectStdoutNotContains("vault-token-3b7d")
	assert.NoDirExists(t, home, "the report creates no folder")

	// The same profile gives the same ID, a profile without a store key no
	// fingerprint, and --dagu-home another profile.
	again := install.run(t, append(env, "DAGU_ENCRYPTION_KEY="), "desktop", "report")
	again.ExpectExitCode(0)
	same := decodeReport(t, again)
	assert.Equal(t, report.ProfileID, same.ProfileID)
	assert.Nil(t, same.StoreKeyFingerprint)

	flagHome := filepath.Join(t.TempDir(), "flag-home")
	again = install.run(t, env, "desktop", "report", "--dagu-home", flagHome)
	again.ExpectExitCode(0)
	other := decodeReport(t, again)
	assert.Equal(t, filepath.Join(flagHome, "config.yaml"), other.ConfigFile)
	assert.NotEqual(t, report.ProfileID, other.ProfileID)
}

// TestDesktopReportEligibility shows the verdict for each kind of profile.
func TestDesktopReportEligibility(t *testing.T) {
	t.Parallel()
	install := newInstall(t, harness.Binary(t))
	const basicPassword = "basic-password-7e1f"
	admin := userRecord{ID: "admin", Role: "admin"}
	viewer := userRecord{ID: "viewer", Role: "viewer"}
	disabledAdmin := userRecord{ID: "former", Role: "admin", IsDisabled: true}
	proxy := "auth:\n  proxy:\n    enabled: true\n    headers:\n      user: X-Auth-User\n"

	tests := []struct {
		name   string
		config string
		users  []userRecord
		want   eligibility
	}{
		{"AdminYAML", "", nil, eligibility{"none", "admin-yaml", ""}},
		{"Headless", "headless: true\n", nil,
			eligibility{"none", "headless", "This profile runs without the web UI (headless: true)"}},
		{"Distributed", "default_execution_mode: distributed\n", nil,
			eligibility{"none", "distributed", "This profile runs workflows on workers (default_execution_mode: distributed)"}},
		{"PublicURL", "public_url: https://dagu.example.com\n", nil,
			eligibility{"none", "fixed-address", "This profile is served at a fixed address (public_url)"}},
		{"OIDCClientURL", "auth:\n  oidc:\n    client_url: https://dagu.example.com\n", nil,
			eligibility{"none", "fixed-address", "This profile is served at a fixed address (auth.oidc.client_url)"}},
		{"TrustedProxies", "ip_access:\n  trusted_proxies: [10.0.0.0/8]\n", nil,
			eligibility{"none", "trusted-proxies", "This profile trusts proxy addresses (ip_access.trusted_proxies)"}},
		{"NoAuth", "auth:\n  mode: none\n", nil,
			eligibility{"none", "no-auth", "This profile has no sign-in (auth.mode: none)"}},
		{"BasicAuth", "auth:\n  mode: basic\n  basic:\n    username: admin\n    password: " + basicPassword + "\n", nil,
			eligibility{"browser", "basic-auth", "This profile uses basic authentication, so it opens in the browser"}},
		{"Setup", "", nil,
			eligibility{"window", "setup", ""}},
		{"PasswordAdmin", proxy, []userRecord{viewer, admin},
			eligibility{"window", "password-admin", ""}},
		{"ProxyOnly", proxy, []userRecord{viewer, disabledAdmin},
			eligibility{"none", "proxy-only", "This profile signs in only through a trusted proxy"}},
		{"NoPasswordAdmin", "", []userRecord{viewer},
			eligibility{"none", "no-password-admin", "No administrator of this profile signs in with a password"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			configFile := filepath.Join(home, "config.yaml")
			writeFile(t, configFile, tt.config)
			for _, user := range tt.users {
				user.write(t, filepath.Join(home, "data", "users"))
			}
			want := tt.want
			if want.Reason == "admin-yaml" {
				adminFile := filepath.Join(home, "admin.yaml")
				writeFile(t, adminFile, "auth:\n  mode: none\n")
				want.Message = "This profile also reads the legacy " + adminFile + ": move its settings into " + configFile
			}

			result := install.run(t, []string{"DAGU_HOME=" + home, "DAGU_AUTH_MODE="}, "desktop", "report")

			result.ExpectExitCode(0)
			assert.Equal(t, want, decodeReport(t, result).Eligibility)
			result.ExpectStdoutNotContains(basicPassword)
		})
	}
}

// TestDesktopReportRuntimeFolder shows the verdict for a runtime folder that
// a socket server could not use: one that is not private, and one whose
// socket path is longer than any OS allows. The report creates no folder.
func TestDesktopReportRuntimeFolder(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// prepare breaks a rule of the runtime folder of install, and
		// reports whether it created the folder.
		prepare func(t *testing.T, install *desktopInstall) bool
	}{
		{"NotPrivate", func(t *testing.T, install *desktopInstall) bool {
			// A new folder gets what its parent passes on: the mode without
			// the umask, or on Windows an inherited access list.
			run := filepath.Join(install.folder, runtimeFolder)
			require.NoError(t, os.Mkdir(run, 0o750))
			require.NoError(t, os.Chmod(run, 0o750))
			return true
		}},
		{"SocketPathTooLong", func(t *testing.T, install *desktopInstall) bool {
			install.useFolder(t, filepath.Join(shortTempDir(t), strings.Repeat("d", 110)))
			return false
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			install := newInstall(t, harness.Binary(t))
			created := tt.prepare(t, install)
			run := filepath.Join(install.folder, runtimeFolder)

			result := install.run(t, []string{"DAGU_HOME=" + t.TempDir(), "DAGU_AUTH_MODE="}, "desktop", "report")

			result.ExpectExitCode(0)
			assert.Equal(t, eligibility{"none", "runtime-folder", "Dagu Desktop needs a private folder on a local disk with a short path: " + run},
				decodeReport(t, result).Eligibility)
			if !created {
				assert.NoDirExists(t, run, "the report creates no folder")
			}
		})
	}
}

// TestDesktopReportLegacySuspendFlags shows the report naming the legacy
// folder of suspend flags while it holds a flag that the folder of
// paths.suspend_flags_dir lacks, which a recorded profile no longer reads.
func TestDesktopReportLegacySuspendFlags(t *testing.T) {
	t.Parallel()
	install := newInstall(t, harness.Binary(t))
	home := t.TempDir()
	legacyDir := filepath.Join(home, "suspend")
	writeFile(t, filepath.Join(legacyDir, "nightly.suspend"), "")
	env := []string{"DAGU_HOME=" + home}

	result := install.run(t, env, "desktop", "report")
	result.ExpectExitCode(0)
	report := decodeReport(t, result)
	require.NotNil(t, report.LegacySuspendFlagsDir)
	assert.Equal(t, legacyDir, *report.LegacySuspendFlagsDir)

	writeFile(t, filepath.Join(home, "data", "suspend", "nightly.suspend"), "")
	result = install.run(t, env, "desktop", "report")
	result.ExpectExitCode(0)
	assert.Nil(t, decodeReport(t, result).LegacySuspendFlagsDir)
}

// TestDesktopReportExposedPassword shows the report refusing a profile whose
// folder would show the password of a URL that a path variable holds, and
// naming the variable without its value.
func TestDesktopReportExposedPassword(t *testing.T) {
	t.Parallel()
	install := newInstall(t, harness.Binary(t))
	const password = "log-password-6d2b"

	result := install.run(t, []string{
		"DAGU_HOME=" + t.TempDir(),
		"DAGU_LOG_DIR=https://dagu:" + password + "@example.com/logs",
	}, "desktop", "report")

	result.ExpectExitCode(1)
	result.ExpectStderrContains("DAGU_LOG_DIR holds a URL with a password")
	result.ExpectStdoutNotContains(password)
	result.ExpectStderrNotContains(password)
}

// TestDesktopReportIgnoresDesktopProfile shows that a desktop binary reports
// the profile of its flags and environment, as a binary without the marker
// does, and reads no settings file.
func TestDesktopReportIgnoresDesktopProfile(t *testing.T) {
	t.Parallel()
	install := newDesktopInstall(t)
	root := t.TempDir()
	install.writeProfile(t, profile{
		ConfigFile: filepath.Join(root, "config.yaml"),
		Paths:      map[string]string{"paths.data_dir": filepath.Join(root, "profile-data")},
	})
	home := filepath.Join(root, "home")
	env := []string{"DAGU_HOME=" + home, "DAGU_DATA_DIR=" + filepath.Join(root, "env-data")}

	result := install.run(t, env, "desktop", "report")
	result.ExpectExitCode(0)
	result.ExpectStderrNotContains(ignoredVariableLine)
	assert.Equal(t, filepath.Join(home, "config.yaml"), decodeReport(t, result).ConfigFile)
	assert.Equal(t, filepath.Join(root, "env-data"), decodeReport(t, result).Paths["paths.data_dir"])

	install.writeSettings(t, "{")
	install.run(t, env, "desktop", "report").ExpectExitCode(0)
}

// TestDesktopReportConfigError shows a configuration error ending the
// report with code 1 and the error, and no report.
func TestDesktopReportConfigError(t *testing.T) {
	t.Parallel()
	install := newInstall(t, harness.Binary(t))
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "config.yaml"), "auth:\n  mode: basic\n")

	result := install.run(t, []string{"DAGU_HOME=" + home, "DAGU_AUTH_MODE="}, "desktop", "report")

	result.ExpectExitCode(1)
	result.ExpectStderrContains("basic auth requires both username and password")
	assert.Empty(t, result.Stdout())
}

// userPassword is the password of each user that userRecord writes.
const userPassword = "desktop-user-password"

// userPasswordHash returns the bcrypt hash of userPassword.
var userPasswordHash = sync.OnceValue(func() string {
	hash, err := bcrypt.GenerateFromPassword([]byte(userPassword), bcrypt.MinCost)
	if err != nil {
		panic(err)
	}
	return string(hash)
})

// userRecord is a user of builtin authentication as the users folder holds
// it, whose password is userPassword.
type userRecord struct {
	ID         string `json:"id"`
	Role       string `json:"role"`
	IsDisabled bool   `json:"is_disabled,omitempty"`
	// Username is the username, or empty for the ID.
	Username string `json:"-"`
}

func (u userRecord) write(t *testing.T, usersDir string) {
	t.Helper()
	username := u.Username
	if username == "" {
		username = u.ID
	}
	data, err := json.Marshal(struct {
		userRecord
		Username     string `json:"username"`
		PasswordHash string `json:"password_hash"`
	}{u, username, userPasswordHash()})
	require.NoError(t, err)
	writeFile(t, filepath.Join(usersDir, u.ID+".json"), string(data))
}

// decodeReport decodes the report on standard output, which holds no field
// other than those of the report and states a missing value as null.
func decodeReport(t *testing.T, result *harness.Result) profileReport {
	t.Helper()
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(result.Stdout()), &fields), result.Stdout())
	require.Contains(t, fields, "storeKeyFingerprint")
	require.Contains(t, fields, "legacySuspendFlagsDir")
	decoder := json.NewDecoder(bytes.NewReader([]byte(result.Stdout())))
	decoder.DisallowUnknownFields()
	var report profileReport
	require.NoError(t, decoder.Decode(&report))
	return report
}
