// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package upgrade

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
)

// Options configures the upgrade operation.
type Options struct {
	TargetVersion     string // Empty = latest
	CheckOnly         bool
	DryRun            bool
	CreateBackup      bool
	Force             bool
	IncludePreRelease bool // Implied when the running version is a pre-release
	OnProgress        func(downloaded, total int64)
}

// ReleaseInfo contains pre-fetched release data to avoid multiple API calls.
type ReleaseInfo struct {
	Release       *Release
	Checksums     map[string]string
	Asset         *Asset
	TargetVersion *semver.Version
}

// Result contains the result of an upgrade operation.
type Result struct {
	CurrentVersion         string
	TargetVersion          string
	UpgradeNeeded          bool
	WasUpgraded            bool
	BackupPath             string
	DryRun                 bool
	AssetName              string
	AssetSize              int64
	DownloadURL            string
	ExecutablePath         string
	SpecificVersionRequest bool
	// MajorUpgradeNotice says what to do before an upgrade to a later major
	// version. It is empty for any other version.
	MajorUpgradeNotice string
}

// InstallMethod represents how dagu was installed.
type InstallMethod int

const (
	InstallMethodUnknown InstallMethod = iota
	InstallMethodBinary
	InstallMethodHomebrew
	InstallMethodSnap
	InstallMethodContainer
	InstallMethodGoInstall
	InstallMethodDesktop
	InstallMethodApt
	InstallMethodDnf
	InstallMethodManagedCopy
)

// installOwnerFile is the marker in the folder of the executable that names
// who installed it and updates it.
const installOwnerFile = "install-owner"

// installOwnerMethods are the install methods an install-owner marker can
// name. The marker holds the method's name.
var installOwnerMethods = []InstallMethod{
	InstallMethodDesktop,
	InstallMethodApt,
	InstallMethodDnf,
	InstallMethodManagedCopy,
}

// containerMarkerFiles are created inside containers by Docker and Podman.
var containerMarkerFiles = []string{"/.dockerenv", "/run/.containerenv"}

var installMethodNames = map[InstallMethod]string{
	InstallMethodUnknown:     "unknown",
	InstallMethodBinary:      "binary",
	InstallMethodHomebrew:    "homebrew",
	InstallMethodSnap:        "snap",
	InstallMethodContainer:   "container",
	InstallMethodGoInstall:   "go install",
	InstallMethodDesktop:     "desktop",
	InstallMethodApt:         "apt",
	InstallMethodDnf:         "dnf",
	InstallMethodManagedCopy: "managed-copy",
}

var installMethodUpgradeCommands = map[InstallMethod]string{
	InstallMethodUnknown:   "dagu upgrade",
	InstallMethodBinary:    "dagu upgrade",
	InstallMethodHomebrew:  "brew upgrade dagu",
	InstallMethodSnap:      "snap refresh dagu",
	InstallMethodGoInstall: "go install github.com/dagucloud/dagu/v3/cmd@latest",
}

// String returns a human-readable name for the install method.
func (m InstallMethod) String() string {
	if name, ok := installMethodNames[m]; ok {
		return name
	}
	return "unknown"
}

// UpgradeCommand returns the shell command that updates an installation made
// this way, or "" when no single command applies.
func (m InstallMethod) UpgradeCommand() string {
	return installMethodUpgradeCommands[m]
}

// DetectInstallMethod checks how dagu was installed. An install-owner marker
// in the folder of the executable, or in Contents/Resources for an
// executable in Contents/MacOS of a macOS app bundle, decides it before any
// other sign.
func DetectInstallMethod() InstallMethod {
	execPath, err := GetExecutablePath()
	if err != nil {
		return InstallMethodUnknown
	}
	return detectInstallMethod(execPath)
}

func detectInstallMethod(execPath string) InstallMethod {
	if method, ok := installOwner(installOwnerDir(execPath)); ok {
		return method
	}

	// Homebrew: path contains "/Cellar/" or "/homebrew/"
	if strings.Contains(execPath, "/Cellar/") || strings.Contains(execPath, "/homebrew/") {
		return InstallMethodHomebrew
	}

	// Snap: path starts with "/snap/" or SNAP env var exists
	if strings.HasPrefix(execPath, "/snap/") || os.Getenv("SNAP") != "" {
		return InstallMethodSnap
	}

	if RunningInContainer() {
		return InstallMethodContainer
	}

	// Go install: path in GOPATH/bin or GOBIN
	gopath := os.Getenv("GOPATH")
	gobin := os.Getenv("GOBIN")
	if gobin != "" && strings.HasPrefix(execPath, gobin) {
		return InstallMethodGoInstall
	}
	if gopath != "" && strings.HasPrefix(execPath, filepath.Join(gopath, "bin")) {
		return InstallMethodGoInstall
	}

	return InstallMethodBinary
}

// installOwnerDir returns the folder that holds the install-owner marker of
// the executable at execPath. Contents/MacOS of a signed macOS app bundle
// holds only code, so the marker of an executable there lies in
// Contents/Resources.
func installOwnerDir(execPath string) string {
	dir := filepath.Dir(execPath)
	contents := filepath.Dir(dir)
	if filepath.Base(dir) == "MacOS" && filepath.Base(contents) == "Contents" &&
		strings.HasSuffix(filepath.Dir(contents), ".app") {
		return filepath.Join(contents, "Resources")
	}
	return dir
}

// installOwner returns the install method that the install-owner marker in
// dir names. A missing marker, or one with any other content, names none.
func installOwner(dir string) (InstallMethod, bool) {
	data, err := fileutil.ReadFile(filepath.Join(dir, installOwnerFile))
	if err != nil {
		return InstallMethodUnknown, false
	}
	value := strings.TrimSpace(string(data))
	for _, method := range installOwnerMethods {
		if method.String() == value {
			return method, true
		}
	}
	return InstallMethodUnknown, false
}

// RunningInContainer reports whether dagu runs in a container: in a
// Kubernetes pod, or in a Docker or Podman container.
func RunningInContainer() bool {
	// Kubernetes sets this in every pod, whichever container runtime runs it.
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return true
	}
	for _, marker := range containerMarkerFiles {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}

// CanSelfUpgrade returns true if dagu can perform a self-upgrade. Otherwise it
// also returns how to update this installation instead.
func CanSelfUpgrade() (bool, string) {
	return canSelfUpgrade(DetectInstallMethod())
}

func canSelfUpgrade(method InstallMethod) (bool, string) {
	switch method {
	case InstallMethodHomebrew:
		return false, fmt.Sprintf("Installed via Homebrew. Use '%s' instead.", method.UpgradeCommand())
	case InstallMethodSnap:
		return false, fmt.Sprintf("Installed via Snap. Use '%s' instead.", method.UpgradeCommand())
	case InstallMethodContainer:
		return false, "Running in a container. Pull the latest image instead."
	case InstallMethodGoInstall:
		return false, fmt.Sprintf("Installed via go install. Use '%s' instead.", method.UpgradeCommand())
	case InstallMethodDesktop:
		return false, "Installed with Dagu Desktop. Update from Dagu Desktop."
	case InstallMethodApt:
		return false, "Installed with apt. Update with apt."
	case InstallMethodDnf:
		return false, "Installed with dnf. Update with dnf."
	case InstallMethodManagedCopy:
		return false, "Managed by Dagu Desktop. Update from Dagu Desktop."
	case InstallMethodUnknown, InstallMethodBinary:
		return true, ""
	}
	return true, ""
}

// formatVersion ensures the version has a "v" prefix for consistent display.
func formatVersion(v string) string {
	if !strings.HasPrefix(v, "v") {
		return "v" + v
	}
	return v
}

// FormatResult formats the upgrade result for display.
func FormatResult(r *Result) string {
	var sb strings.Builder

	if r.DryRun {
		sb.WriteString("Dry run - no changes will be made\n\n")
	}

	fmt.Fprintf(&sb, "Current version: %s\n", formatVersion(r.CurrentVersion))
	fmt.Fprintf(&sb, "Target version: %s\n", r.TargetVersion)

	if !r.UpgradeNeeded && !r.WasUpgraded {
		sb.WriteString("\nAlready running the latest version.\n")
		return sb.String()
	}

	if r.DryRun {
		sb.WriteString("\nThe following changes will be made:\n")
		fmt.Fprintf(&sb, "  - Download: %s (%s)\n", r.AssetName, FormatBytes(r.AssetSize))
		sb.WriteString("  - Verify:   SHA256 checksum\n")
		fmt.Fprintf(&sb, "  - Replace:  %s\n", r.ExecutablePath)
		if r.MajorUpgradeNotice != "" {
			fmt.Fprintf(&sb, "\n%s", r.MajorUpgradeNotice)
		}
		return sb.String()
	}

	if r.WasUpgraded {
		sb.WriteString("\nUpgrade successful!\n")
		if r.BackupPath != "" {
			fmt.Fprintf(&sb, "Backup created: %s\n", r.BackupPath)
		}
	}

	return sb.String()
}

// FormatCheckResult formats the check result for display.
func FormatCheckResult(r *Result) string {
	var sb strings.Builder

	fmt.Fprintf(&sb, "Current version: %s\n", formatVersion(r.CurrentVersion))
	label := "Latest version"
	if r.SpecificVersionRequest {
		label = "Target version"
	}
	fmt.Fprintf(&sb, "%s: %s\n", label, r.TargetVersion)

	if r.UpgradeNeeded {
		sb.WriteString("\nAn update is available. Run 'dagu upgrade' to update.\n")
		if r.MajorUpgradeNotice != "" {
			fmt.Fprintf(&sb, "\n%s", r.MajorUpgradeNotice)
		}
	} else {
		sb.WriteString("\nYou are running the latest version.\n")
	}

	return sb.String()
}

// majorUpgradeNotice returns Result.MajorUpgradeNotice for an upgrade of
// current to the release of info.
func majorUpgradeNotice(current *semver.Version, info *ReleaseInfo) string {
	if info.TargetVersion.Major() <= current.Major() {
		return ""
	}
	return fmt.Sprintf(`%s is a new major version. Its first start can convert the data of Dagu, and v%d cannot read the converted data.
Read the release notes and back up the data first:
  %s
`, info.Release.TagName, current.Major(), info.Release.HTMLURL)
}

// FetchReleaseInfo fetches all release information in a single set of API calls.
// This allows checking and upgrading without making duplicate requests.
// Note: Callers are expected to check CanSelfUpgrade() before calling this.
func FetchReleaseInfo(ctx context.Context, opts Options) (*ReleaseInfo, error) {
	// Check platform support
	platform := Detect()
	if !platform.IsSupported() {
		return nil, fmt.Errorf("platform %s is not supported\n%s", platform, SupportedPlatformsMessage())
	}

	// Create GitHub client
	client := NewGitHubClient()

	// Fetch target release
	var release *Release
	var err error
	if opts.TargetVersion != "" {
		release, err = client.GetRelease(ctx, opts.TargetVersion)
		if err != nil {
			return nil, fmt.Errorf("failed to fetch release %s: %w", opts.TargetVersion, err)
		}
	} else {
		release, err = client.GetLatestRelease(ctx, opts.IncludePreRelease || isPreRelease(config.Version))
		if err != nil {
			return nil, err
		}
	}

	// Parse target version
	targetV, err := ParseVersion(release.TagName)
	if err != nil {
		return nil, fmt.Errorf("failed to parse target version: %w", err)
	}

	// Find asset for current platform
	asset, err := FindAsset(release, platform, release.TagName)
	if err != nil {
		return nil, err
	}

	// Get checksums
	checksums, err := client.GetChecksums(ctx, release)
	if err != nil {
		return nil, fmt.Errorf("failed to get checksums: %w", err)
	}

	return &ReleaseInfo{
		Release:       release,
		Checksums:     checksums,
		Asset:         asset,
		TargetVersion: targetV,
	}, nil
}

// UpgradeWithReleaseInfo performs the upgrade using pre-fetched release
// information. A nil store skips recording the result for update notices.
func UpgradeWithReleaseInfo(ctx context.Context, opts Options, info *ReleaseInfo, store CacheStore) (*Result, error) {
	result := &Result{
		CurrentVersion:         config.Version,
		DryRun:                 opts.DryRun,
		TargetVersion:          info.Release.TagName,
		AssetName:              info.Asset.Name,
		AssetSize:              info.Asset.Size,
		DownloadURL:            info.Asset.BrowserDownloadURL,
		SpecificVersionRequest: opts.TargetVersion != "",
	}

	// Get executable path
	execPath, err := GetExecutablePath()
	if err != nil {
		return nil, fmt.Errorf("failed to get executable path: %w", err)
	}
	result.ExecutablePath = execPath

	// Parse current version
	currentV, err := ParseVersion(config.Version)
	if err != nil {
		return nil, fmt.Errorf("cannot determine current version: %w", err)
	}

	// Compare versions
	result.UpgradeNeeded = IsNewer(currentV, info.TargetVersion)
	result.MajorUpgradeNotice = majorUpgradeNotice(currentV, info)

	// If check-only, return result now
	if opts.CheckOnly {
		return result, nil
	}

	// If not an upgrade (same or older), exit unless forced
	if !result.UpgradeNeeded && !opts.Force {
		return result, nil
	}

	if opts.TargetVersion == "" && info.TargetVersion.Major() < currentV.Major() {
		return nil, fmt.Errorf("the latest release, %s, is of an older major version, which may not read the data of %s; to install it anyway, name it with --version",
			info.Release.TagName, formatVersion(config.Version))
	}

	// If dry-run, return plan without making changes
	if opts.DryRun {
		return result, nil
	}

	// Check write permission early (fail fast)
	if err := CheckWritePermission(execPath); err != nil {
		return nil, err
	}

	// Get expected checksum
	expectedHash, ok := info.Checksums[info.Asset.Name]
	if !ok {
		return nil, fmt.Errorf("checksum for %s not found", info.Asset.Name)
	}

	// Create temp directory for download
	tempDir, err := os.MkdirTemp("", "dagu-upgrade-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(tempDir) }()

	archivePath := filepath.Join(tempDir, info.Asset.Name)

	// Download archive
	if err := Download(ctx, DownloadOptions{
		URL:          info.Asset.BrowserDownloadURL,
		Destination:  archivePath,
		ExpectedHash: expectedHash,
		OnProgress:   opts.OnProgress,
	}); err != nil {
		return nil, fmt.Errorf("download failed: %w", err)
	}

	// Install (extract + verify + replace)
	installResult, err := Install(ctx, InstallOptions{
		ArchivePath:     archivePath,
		TargetPath:      execPath,
		CreateBackup:    opts.CreateBackup,
		ExpectedVersion: info.Release.TagName,
	})
	if err != nil {
		return nil, fmt.Errorf("installation failed: %w", err)
	}

	result.WasUpgraded = installResult.Installed
	result.BackupPath = installResult.BackupPath

	// Update cache with new version info
	if store != nil {
		_ = store.Save(&UpgradeCheckCache{
			LastCheck:       time.Now(),
			CurrentVersion:  info.Release.TagName,
			LatestVersion:   info.Release.TagName,
			UpdateAvailable: false,
		})
	}

	return result, nil
}
