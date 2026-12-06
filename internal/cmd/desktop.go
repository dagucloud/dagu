// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/cmn/desktop"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	"github.com/spf13/cobra"
)

// Verdicts of a profile's eligibility for Dagu Desktop.
const (
	// desktopVerdictWindow runs the profile in Dagu Desktop and shows it in
	// the window and the browser.
	desktopVerdictWindow = "window"
	// desktopVerdictBrowser runs the profile in Dagu Desktop and shows it in
	// the browser only.
	desktopVerdictBrowser = "browser"
	// desktopVerdictNone leaves the profile to its existing service.
	desktopVerdictNone = "none"
)

// desktopReport is the profile that dagu desktop report prints, which Dagu
// Desktop records on its first start. It holds no credential.
type desktopReport struct {
	ProfileID  string `json:"profileId"`
	ConfigFile string `json:"configFile"`
	// Paths holds, by paths.* setting, the absolute folder or file.
	Paths    map[string]string `json:"paths"`
	BasePath string            `json:"basePath"`
	APIPath  string            `json:"apiPath"`
	// Kept, Credentials, and Unsupported sort the DAGU_* variables of the
	// environment, as config.ProfileEnv does.
	Kept        map[string]string `json:"kept"`
	Credentials []string          `json:"credentials"`
	Unsupported []string          `json:"unsupported"`
	// StoreKeyFingerprint is the fingerprint of the store key, or nil when
	// there is no key.
	StoreKeyFingerprint *string `json:"storeKeyFingerprint"`
	// LegacySuspendFlagsDir is the legacy folder of suspend flags when it
	// holds a flag that paths.suspend_flags_dir lacks, or nil. A profile that
	// records paths.suspend_flags_dir no longer reads it.
	LegacySuspendFlagsDir *string            `json:"legacySuspendFlagsDir"`
	Eligibility           desktopEligibility `json:"eligibility"`
}

// desktopEligibility is whether Dagu Desktop runs a profile, and where it
// shows it.
type desktopEligibility struct {
	// Verdict is one of the desktopVerdict values.
	Verdict string `json:"verdict"`
	// Reason names the condition that decided the verdict.
	Reason string `json:"reason"`
	// Message tells the user why the profile does not open in the window,
	// and is empty for desktopVerdictWindow.
	Message string `json:"message"`
}

// Desktop returns the hidden commands that Dagu Desktop runs.
func Desktop() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "desktop",
		Short:  "Commands that Dagu Desktop runs",
		Hidden: true,
	}
	cmd.AddCommand(desktopReportCommand())
	return cmd
}

func desktopReportCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "report",
		Short: "Print the profile that Dagu Desktop records, as JSON",
		Long: `Print the profile that Dagu Desktop records on its first start, as JSON:
the resolved paths, the profile ID, the DAGU_* variables it keeps and the
ones it does not carry over, and whether Dagu Desktop can run the profile.

The command resolves the profile as a dagu without the desktop-profile
marker does. It only reads, and prints no credential.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runDesktopReport,
	}
	registerFlag(cmd, configFlag)
	registerFlag(cmd, daguHomeFlag)
	return cmd
}

func runDesktopReport(cmd *cobra.Command, _ []string) error {
	// Load makes path variables absolute in the environment, which can
	// break a URL apart, so the report sorts them as the process got them.
	env := config.SortProfileEnv(os.Environ())
	out, err := desktopReportJSON(cmd, env)
	// A folder that Load resolved from a variable holding a URL with a
	// password would show the password, in the report or in an error.
	if name, exposed := env.ExposedCredential(string(out)); exposed {
		return fmt.Errorf("%s holds a URL with a password, which the profile would show: remove it from the environment", name)
	}
	if err != nil {
		if name, exposed := env.ExposedCredential(err.Error()); exposed {
			return fmt.Errorf("%s holds a URL with a password, which the profile would show: remove it from the environment", name)
		}
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), string(out))
	return err
}

// desktopReportJSON returns the report of the profile that cmd resolves, as
// indented JSON.
func desktopReportJSON(cmd *cobra.Command, env config.ProfileEnv) ([]byte, error) {
	cfg, _, err := loadCommandConfig(cmd, nil, config.WithoutDesktopProfile())
	if err != nil {
		return nil, err
	}
	report, err := newDesktopReport(cmd.Context(), cfg, env)
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(report, "", "  ")
}

// newDesktopReport returns the report of the profile of cfg, which was
// loaded from the environment that env sorts. It reads the users folder at
// most once and writes nothing.
func newDesktopReport(ctx context.Context, cfg *config.Config, env config.ProfileEnv) (*desktopReport, error) {
	configFile := profileConfigFile(cfg)
	profileID, err := desktop.NewProfileID(desktop.ProfilePaths{
		DataDir:    cfg.Paths.DataDir,
		DAGsDir:    cfg.Paths.DAGsDir,
		UsersDir:   cfg.Paths.UsersDir,
		ConfigFile: configFile,
	})
	if err != nil {
		return nil, fmt.Errorf("compute the profile ID: %w", err)
	}
	basePath, err := frontend.BasePath(ctx, cfg)
	if err != nil {
		return nil, err
	}
	apiPath, err := frontend.APIPath(ctx, cfg)
	if err != nil {
		return nil, err
	}
	eligibility, err := desktopProfileEligibility(ctx, cfg, profileID)
	if err != nil {
		return nil, err
	}
	key, err := crypto.LookupKey(cfg.Paths.DataDir)
	if err != nil {
		return nil, err
	}
	var fingerprint *string
	if key != "" {
		value := crypto.Fingerprint(key)
		fingerprint = &value
	}
	var legacyFlagsDir *string
	if legacy := cfg.Paths.SuspendFlagsDirLegacy; legacy != "" {
		pending, err := filedag.HasLegacyOnlyFlags(cfg.Paths.SuspendFlagsDir, legacy)
		if err != nil {
			return nil, err
		}
		if pending {
			legacyFlagsDir = &legacy
		}
	}
	return &desktopReport{
		ProfileID:             string(profileID),
		ConfigFile:            configFile,
		Paths:                 config.ProfilePaths(cfg.Paths),
		BasePath:              basePath,
		APIPath:               apiPath,
		Kept:                  env.Kept,
		Credentials:           env.Credentials,
		Unsupported:           env.Unsupported,
		StoreKeyFingerprint:   fingerprint,
		LegacySuspendFlagsDir: legacyFlagsDir,
		Eligibility:           eligibility,
	}, nil
}

// profileConfigFile returns the config file of the profile of cfg, whether
// or not it exists.
func profileConfigFile(cfg *config.Config) string {
	if cfg.Paths.ConfigFileUsed != "" {
		return cfg.Paths.ConfigFileUsed
	}
	return cfg.Paths.DefaultConfigFile
}

// desktopProfileEligibility returns the verdict of Spec 110's Eligibility
// for the profile id of cfg: of its runtime folder first, then of its
// configuration and its users. It creates nothing.
func desktopProfileEligibility(ctx context.Context, cfg *config.Config, id desktop.ProfileID) (desktopEligibility, error) {
	err := desktop.CheckRuntimeFolder(id)
	if unusable, ok := errors.AsType[*desktop.UnusableRuntimeFolderError](err); ok {
		return ineligibleProfile("runtime-folder", "Dagu Desktop needs a private folder on a local disk with a short path: "+unusable.Path), nil
	}
	if err != nil {
		return desktopEligibility{}, err
	}
	return profileEligibility(cfg, func() ([]*auth.User, error) {
		return file.NewServerStores(cfg).Users(ctx)
	})
}

// profileEligibility returns the verdict of the first condition of Spec
// 110's Eligibility that the profile of cfg meets, of those that its
// configuration and its users decide. It calls users, which reads the users
// of builtin authentication, only when the verdict depends on them.
func profileEligibility(cfg *config.Config, users func() ([]*auth.User, error)) (desktopEligibility, error) {
	server := cfg.Server
	switch {
	case cfg.Paths.AdminConfigFile != "":
		// A desktop profile reads no admin.yaml, so the settings it holds
		// would not carry over.
		return ineligibleProfile("admin-yaml", fmt.Sprintf("This profile also reads the legacy %s: move its settings into %s",
			cfg.Paths.AdminConfigFile, profileConfigFile(cfg))), nil
	case server.Headless:
		return ineligibleProfile("headless", "This profile runs without the web UI (headless: true)"), nil
	case cfg.DefaultExecMode == config.ExecutionModeDistributed:
		return ineligibleProfile("distributed", "This profile runs workflows on workers (default_execution_mode: distributed)"), nil
	case server.PublicURL != "":
		return ineligibleProfile("fixed-address", "This profile is served at a fixed address (public_url)"), nil
	case server.Auth.OIDC.ClientURL != "":
		return ineligibleProfile("fixed-address", "This profile is served at a fixed address (auth.oidc.client_url)"), nil
	case server.Auth.OIDC.IsConfigured():
		return ineligibleProfile("oidc", "This profile signs in with OIDC"), nil
	case len(server.IPAccess.TrustedProxies) > 0:
		return ineligibleProfile("trusted-proxies", "This profile trusts proxy addresses (ip_access.trusted_proxies)"), nil
	case server.Auth.Mode == config.AuthModeNone:
		return ineligibleProfile("no-auth", "This profile has no sign-in (auth.mode: none)"), nil
	case server.Auth.Mode == config.AuthModeBasic:
		return desktopEligibility{
			Verdict: desktopVerdictBrowser,
			Reason:  "basic-auth",
			Message: "This profile uses basic authentication, so it opens in the browser",
		}, nil
	}

	// Load leaves builtin authentication as the only other mode.
	list, err := users()
	if err != nil {
		return desktopEligibility{}, fmt.Errorf("read the users: %w", err)
	}
	switch {
	case len(list) == 0:
		return desktopEligibility{Verdict: desktopVerdictWindow, Reason: "setup"}, nil
	case slices.ContainsFunc(list, isPasswordAdmin):
		return desktopEligibility{Verdict: desktopVerdictWindow, Reason: "password-admin"}, nil
	case server.Auth.Proxy.Enabled:
		return ineligibleProfile("proxy-only", "This profile signs in only through a trusted proxy"), nil
	default:
		return ineligibleProfile("no-password-admin", "No administrator of this profile signs in with a password"), nil
	}
}

func ineligibleProfile(reason, message string) desktopEligibility {
	return desktopEligibility{Verdict: desktopVerdictNone, Reason: reason, Message: message}
}

// isPasswordAdmin reports whether user is an enabled administrator who signs
// in with a password.
func isPasswordAdmin(user *auth.User) bool {
	return user.Role == auth.RoleAdmin && !user.IsDisabled && user.CanUsePassword() && user.PasswordHash != ""
}
