// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package aqua

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	aquachecksum "github.com/aquaproj/aqua/v2/pkg/checksum"
	aquaparam "github.com/aquaproj/aqua/v2/pkg/config"
	aquareader "github.com/aquaproj/aqua/v2/pkg/config-reader"
	aquaconfig "github.com/aquaproj/aqua/v2/pkg/config/aqua"
	aquaregistryconfig "github.com/aquaproj/aqua/v2/pkg/config/registry"
	aquacontroller "github.com/aquaproj/aqua/v2/pkg/controller"
	aquadownload "github.com/aquaproj/aqua/v2/pkg/download"
	aquagithub "github.com/aquaproj/aqua/v2/pkg/github"
	aquaregistry "github.com/aquaproj/aqua/v2/pkg/install-registry"
	aquainstallpackage "github.com/aquaproj/aqua/v2/pkg/installpackage"
	aquaruntime "github.com/aquaproj/aqua/v2/pkg/runtime"
	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/tools"
	"github.com/spf13/afero"
)

const (
	defaultMaxParallelism = 5
	lockStaleThreshold    = 10 * time.Minute
	lockRetryInterval     = 100 * time.Millisecond
	lockHeartbeatEvery    = 30 * time.Second
)

// Installer installs aqua-backed Dagu tools.
type Installer struct {
	logger     *slog.Logger
	httpClient *http.Client

	githubAPIBase string
	now           func() time.Time
}

// Option configures an Installer.
type Option func(*Installer)

// WithLogger configures the logger passed to aqua.
func WithLogger(logger *slog.Logger) Option {
	return func(installer *Installer) {
		installer.logger = logger
	}
}

// WithHTTPClient configures the HTTP client passed to aqua.
func WithHTTPClient(client *http.Client) Option {
	return func(installer *Installer) {
		installer.httpClient = client
	}
}

// New returns an aqua-backed Dagu tool installer.
func New(opts ...Option) *Installer {
	installer := &Installer{
		logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
		httpClient:    http.DefaultClient,
		githubAPIBase: defaultGitHubAPIBase,
		now:           time.Now,
	}
	for _, opt := range opts {
		opt(installer)
	}
	return installer
}

// Install installs declared tools and returns resolved command paths.
//
// The standard registry resolves to the latest aqua-registry release, cached
// on disk for a day, unless the DAG pins tools.registry.ref. When the latest
// release cannot be resolved, the most recent cached release is used.
func (i *Installer) Install(ctx context.Context, cfg *ir.ToolConfig, opts tools.InstallOptions) (*tools.Manifest, error) {
	if cfg == nil {
		return nil, fmt.Errorf("tools config is required")
	}
	if cfg.Provider != "" && cfg.Provider != providerAqua {
		return nil, fmt.Errorf("unsupported tools provider %q", cfg.Provider)
	}

	if !standardRefDefaulted(cfg) {
		effective := effectiveToolConfig(cfg)
		manifest, err := i.installResolved(ctx, effective, opts)
		if err != nil {
			return nil, describeInstallError(effective, err)
		}
		return manifest, nil
	}

	resolved := i.resolveStandardRegistryRef(ctx, opts, false)
	resolvedCfg := effectiveToolConfigWithRef(cfg, resolved.SHA)
	manifest, err := i.installResolved(ctx, resolvedCfg, opts)
	if err == nil {
		return manifest, nil
	}
	err = describeInstallError(resolvedCfg, err)
	if resolved.Source == registryRefSourceLive || ctx.Err() != nil || !isRegistryResolutionError(err) {
		return nil, err
	}

	// The failed attempt used a cached or bootstrap ref; a newer registry
	// release may already carry the missing package, so refresh and retry once.
	refreshed := i.resolveStandardRegistryRef(ctx, opts, true)
	if refreshed.Source != registryRefSourceLive || refreshed.SHA == resolved.SHA {
		return nil, err
	}
	logger.Info(ctx, "Retrying DAG tools with the latest aqua registry release",
		slog.String("previous", shortRef(resolved.SHA)),
		slog.String("latest", refreshed.Tag),
		slog.String("latestRef", shortRef(refreshed.SHA)))
	refreshedCfg := effectiveToolConfigWithRef(cfg, refreshed.SHA)
	manifest, retryErr := i.installResolved(ctx, refreshedCfg, opts)
	if retryErr != nil {
		return nil, errors.Join(err, describeInstallError(refreshedCfg, retryErr))
	}
	return manifest, nil
}

func (i *Installer) installResolved(ctx context.Context, cfg *ir.ToolConfig, opts tools.InstallOptions) (*tools.Manifest, error) {
	rt := aquaruntime.NewR(ctx)
	platform := opts.Platform
	if platform == "" {
		platform = rt.Env()
	}
	local := cfg.Registry != nil && strings.TrimSpace(cfg.Registry.Type) == "local"
	if local && !filepath.IsAbs(strings.TrimSpace(cfg.Registry.Path)) {
		return nil, fmt.Errorf("registry.path %q is not absolute for worker %s", cfg.Registry.Path, rt.Env())
	}
	hash, snapshot, err := tools.ToolsetHash(cfg, platform)
	if err != nil {
		return nil, err
	}
	paths, err := tools.CachePaths(toolsDir(opts), platform, hash)
	if err != nil {
		return nil, err
	}
	paths = applyRootIsolation(paths, cfg)
	if manifest, err := readyManifest(paths, platform, hash); err != nil {
		return nil, err
	} else if manifest != nil {
		return manifest, nil
	}

	unlockToolset, err := i.lockToolset(ctx, paths)
	if err != nil {
		return nil, err
	}
	defer unlockToolset()
	if manifest, err := readyManifest(paths, platform, hash); err != nil {
		return nil, err
	} else if manifest != nil {
		return manifest, nil
	}
	if hasPackageDigests(cfg) {
		// Digest-pinned toolsets install into a clean room: leftovers from an
		// interrupted install could otherwise satisfy aqua's exists-check with
		// bytes the recorded checksums no longer describe.
		if err := os.RemoveAll(paths.EnvDir); err != nil {
			return nil, fmt.Errorf("reset digest-pinned aqua env dir: %w", err)
		}
	}

	// Tool caches live under the worker-local data dir and are owned by the
	// worker process user; group-readable directories are enough for shared
	// process access without making downloaded binaries world-readable.
	if err := os.MkdirAll(paths.EnvDir, 0o750); err != nil {
		return nil, fmt.Errorf("create aqua env dir: %w", err)
	}
	if err := os.MkdirAll(paths.RootDir, 0o750); err != nil {
		return nil, fmt.Errorf("create aqua root dir: %w", err)
	}
	renderCfg := cfg
	if local {
		registry := *cfg.Registry
		registry.Path, err = filepath.Abs(filepath.Join(paths.EnvDir, "registry.yaml"))
		if err != nil {
			return nil, fmt.Errorf("resolve local registry snapshot path: %w", err)
		}
		if err := fileutil.WriteFileAtomic(registry.Path, snapshot, 0o600); err != nil {
			return nil, fmt.Errorf("write local registry snapshot: %w", err)
		}
		copyCfg := *cfg
		copyCfg.Registry = &registry
		renderCfg = &copyCfg
	}
	data, err := RenderConfigForPlatform(renderCfg, platform)
	if err != nil {
		return nil, err
	}
	if err := fileutil.WriteFileAtomic(paths.ConfigFile, data, 0o600); err != nil {
		return nil, fmt.Errorf("write generated aqua config: %w", err)
	}

	param := aquaParam(paths, opts.WorkDir)
	aquaCfg, err := i.readRenderedConfig(param, paths.ConfigFile)
	if err != nil {
		return nil, err
	}
	if err := i.ensureRegistriesInstalled(ctx, param, paths, rt, aquaCfg); err != nil {
		return nil, &registryResolutionError{err: err}
	}
	unlockProxy, err := i.lockColdProxyInstall(ctx, paths, rt)
	if err != nil {
		return nil, err
	}
	defer unlockProxy()
	unlockPackages, err := i.lockPackages(ctx, paths, cfg, platform)
	if err != nil {
		return nil, err
	}
	defer unlockPackages()

	updateChecksumController, err := aquacontroller.InitializeUpdateChecksumCommandController(ctx, i.logger, param, i.httpClient, rt)
	if err != nil {
		return nil, fmt.Errorf("initialize aqua update-checksum controller: %w", err)
	}
	if err := updateChecksumController.UpdateChecksum(ctx, i.logger, param); err != nil {
		return nil, fmt.Errorf("update aqua checksums: %w", err)
	}

	installController, err := aquacontroller.InitializeInstallCommandController(ctx, i.logger, param, i.httpClient, rt)
	if err != nil {
		return nil, fmt.Errorf("initialize aqua install controller: %w", err)
	}
	if err := installController.Install(ctx, i.logger, param); err != nil {
		return nil, &registryResolutionError{err: fmt.Errorf("install aqua tools: %w", err)}
	}
	if hasPackageDigests(cfg) {
		checksumIDs, err := i.packageChecksumIDs(ctx, cfg, param, paths, rt)
		if err != nil {
			return nil, &registryResolutionError{err: err}
		}
		if err := verifyPackageDigests(paths.ChecksumFile, cfg.Packages, checksumIDs); err != nil {
			return nil, err
		}
	}

	commandSets, err := i.packageCommands(ctx, cfg, param, paths, rt)
	if err != nil {
		return nil, &registryResolutionError{err: err}
	}
	whichController, err := aquacontroller.InitializeWhichCommandController(ctx, i.logger, param, i.httpClient, rt)
	if err != nil {
		return nil, fmt.Errorf("initialize aqua which controller: %w", err)
	}
	manifest := &tools.Manifest{
		Provider:     providerAqua,
		Platform:     platform,
		Hash:         hash,
		RootDir:      paths.RootDir,
		EnvDir:       paths.EnvDir,
		BinDir:       paths.BinDir,
		Config:       paths.ConfigFile,
		Checksum:     paths.ChecksumFile,
		ManifestFile: paths.ManifestFile,
		Commands:     make(map[string]tools.Command),
	}
	for pkgIndex, pkg := range cfg.Packages {
		for _, command := range commandSets[pkgIndex] {
			if existing, ok := manifest.Commands[command]; ok {
				return nil, fmt.Errorf(
					"duplicate command %q declared by %s@%s and %s@%s",
					command,
					existing.Package,
					existing.Version,
					pkg.Package,
					pkg.Version,
				)
			}
			resolved, err := whichController.Which(ctx, i.logger, param, command)
			if err != nil {
				return nil, fmt.Errorf("resolve aqua command %q: %w", command, err)
			}
			if resolved.Package == nil {
				return nil, fmt.Errorf("resolve aqua command %q: resolved from ambient PATH, not declared tools", command)
			}
			if filepath.Clean(resolved.ConfigFilePath) != filepath.Clean(paths.ConfigFile) {
				return nil, fmt.Errorf("resolve aqua command %q: resolved from unexpected config %q", command, resolved.ConfigFilePath)
			}
			if resolved.Package.Package == nil || resolved.Package.Package.Name != pkg.Package || resolved.Package.Package.Version != pkg.Version {
				return nil, fmt.Errorf("resolve aqua command %q: resolved package does not match declaration", command)
			}
			shimPath, err := createCommandShim(paths.BinDir, command, resolved.ExePath, platform)
			if err != nil {
				return nil, err
			}
			entry := tools.Command{
				Name:    command,
				Path:    shimPath,
				Package: pkg.Package,
				Version: pkg.Version,
			}
			if pkg.Package == "nodejs/node" && command == "npx" {
				entry.TargetPath = resolved.ExePath
			}
			manifest.Commands[command] = entry
		}
	}
	if err := writeManifest(paths.ManifestFile, manifest); err != nil {
		return nil, err
	}
	return manifest, nil
}

func readyManifest(paths tools.CacheLayout, platform, hash string) (*tools.Manifest, error) {
	manifest, err := tools.ReadManifest(paths.ManifestFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if manifest.Provider != providerAqua || manifest.Platform != platform || manifest.Hash != hash {
		return nil, nil
	}
	if filepath.Clean(manifest.RootDir) != filepath.Clean(paths.RootDir) ||
		filepath.Clean(manifest.EnvDir) != filepath.Clean(paths.EnvDir) ||
		filepath.Clean(manifest.BinDir) != filepath.Clean(paths.BinDir) ||
		filepath.Clean(manifest.Config) != filepath.Clean(paths.ConfigFile) {
		return nil, nil
	}
	if len(manifest.Commands) == 0 {
		return nil, nil
	}
	for name, command := range manifest.Commands {
		if name == "" || command.Name != name || !isPathWithin(paths.BinDir, command.Path) {
			return nil, nil
		}
		if command.Package == "nodejs/node" && name == "npx" {
			// Regenerate old manifests that cannot identify the original
			// npx package layout, and rebuild if the target has disappeared.
			if command.TargetPath == "" || !isPathWithin(paths.RootDir, command.TargetPath) {
				return nil, nil
			}
			info, err := fileutil.Stat(command.TargetPath)
			if err != nil {
				if os.IsNotExist(err) {
					return nil, nil
				}
				return nil, err
			}
			if !info.Mode().IsRegular() {
				return nil, nil
			}
		}
		info, err := os.Stat(command.Path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, nil
			}
			return nil, err
		}
		if info.IsDir() {
			return nil, nil
		}
	}
	return manifest, nil
}

func isPathWithin(dir, path string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	if err != nil {
		return false
	}
	return rel == "." || (rel != "" && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func (i *Installer) packageCommands(ctx context.Context, cfg *ir.ToolConfig, param *aquaparam.Param, paths tools.CacheLayout, rt *aquaruntime.Runtime) ([][]string, error) {
	commandSets := make([][]string, len(cfg.Packages))
	needsInference := false
	for idx, pkg := range cfg.Packages {
		if len(pkg.Commands) == 0 {
			needsInference = true
			continue
		}
		commands := make([]string, 0, len(pkg.Commands))
		for _, command := range pkg.Commands {
			command = strings.TrimSpace(command)
			if !isCommandName(command) {
				return nil, fmt.Errorf("commands for %s@%s must be executable names, got %q", pkg.Package, pkg.Version, command)
			}
			commands = append(commands, command)
		}
		commandSets[idx] = commands
	}
	if !needsInference {
		return commandSets, nil
	}

	aquaCfg, err := i.readRenderedConfig(param, paths.ConfigFile)
	if err != nil {
		return nil, err
	}
	if len(aquaCfg.Packages) != len(cfg.Packages) {
		return nil, fmt.Errorf("infer aqua commands: rendered package count mismatch")
	}

	fs := afero.NewOsFs()
	checksums, updateChecksum, err := aquachecksum.Open(i.logger, fs, paths.ConfigFile, param.ChecksumEnabled(aquaCfg))
	if err != nil {
		return nil, fmt.Errorf("read aqua checksum file: %w", err)
	}
	defer updateChecksum()

	registryInstaller, err := i.newRegistryInstaller(ctx, param, fs, rt)
	if err != nil {
		return nil, err
	}
	registryContents := make(map[string]*aquaregistryconfig.Config, len(aquaCfg.Registries))

	for idx, pkg := range cfg.Packages {
		if len(commandSets[idx]) != 0 {
			continue
		}
		aquaPkg := aquaCfg.Packages[idx]
		registryContent, err := i.registryContent(ctx, registryInstaller, registryContents, aquaCfg, aquaPkg, paths.ConfigFile, checksums)
		if err != nil {
			return nil, err
		}
		pkgInfo := registryContent.Package(i.logger, aquaPkg.Name)
		if pkgInfo == nil {
			return nil, fmt.Errorf("infer aqua commands for %s@%s: package is not found in registry %q", pkg.Package, pkg.Version, aquaPkg.Registry)
		}
		commands, err := inferPackageCommands(i.logger, aquaPkg, pkgInfo, rt)
		if err != nil {
			return nil, fmt.Errorf("infer aqua commands for %s@%s: %w", pkg.Package, pkg.Version, err)
		}
		commandSets[idx] = commands
	}
	return commandSets, nil
}

// applyRootIsolation gives local registries and digest-pinned packages a private
// aqua root so its exists-check cannot reuse bytes from another toolset. Local
// registry content is part of the hash, so an interrupted install can reuse the
// same root; only digest-pinned installs need to clear the env before verifying.
func applyRootIsolation(paths tools.CacheLayout, cfg *ir.ToolConfig) tools.CacheLayout {
	local := cfg.Registry != nil && strings.TrimSpace(cfg.Registry.Type) == "local"
	if !hasPackageDigests(cfg) && !local {
		return paths
	}
	paths.RootDir = filepath.Join(paths.EnvDir, "root")
	return paths
}

func hasPackageDigests(cfg *ir.ToolConfig) bool {
	for _, pkg := range cfg.Packages {
		if strings.TrimSpace(pkg.Digest) != "" {
			return true
		}
	}
	return false
}

// packageChecksumIDs resolves the aqua checksum-file ID for every package that
// declares a digest, keyed by package index. The ID identifies the artifact
// aqua verified for the run platform.
func (i *Installer) packageChecksumIDs(ctx context.Context, cfg *ir.ToolConfig, param *aquaparam.Param, paths tools.CacheLayout, rt *aquaruntime.Runtime) (map[int]string, error) {
	aquaCfg, err := i.readRenderedConfig(param, paths.ConfigFile)
	if err != nil {
		return nil, err
	}
	if len(aquaCfg.Packages) != len(cfg.Packages) {
		return nil, fmt.Errorf("resolve aqua checksum IDs: rendered package count mismatch")
	}

	fs := afero.NewOsFs()
	checksums, updateChecksum, err := aquachecksum.Open(i.logger, fs, paths.ConfigFile, param.ChecksumEnabled(aquaCfg))
	if err != nil {
		return nil, fmt.Errorf("read aqua checksum file: %w", err)
	}
	defer updateChecksum()

	registryInstaller, err := i.newRegistryInstaller(ctx, param, fs, rt)
	if err != nil {
		return nil, err
	}
	registryContents := make(map[string]*aquaregistryconfig.Config, len(aquaCfg.Registries))

	ids := make(map[int]string, len(cfg.Packages))
	for idx, pkg := range cfg.Packages {
		if strings.TrimSpace(pkg.Digest) == "" {
			continue
		}
		aquaPkg := aquaCfg.Packages[idx]
		registryContent, err := i.registryContent(ctx, registryInstaller, registryContents, aquaCfg, aquaPkg, paths.ConfigFile, checksums)
		if err != nil {
			return nil, err
		}
		pkgInfo := registryContent.Package(i.logger, aquaPkg.Name)
		if pkgInfo == nil {
			return nil, fmt.Errorf("resolve aqua checksum ID for %s@%s: package is not found in registry %q", pkg.Package, pkg.Version, aquaPkg.Registry)
		}
		pkgInfo, err = pkgInfo.Override(i.logger, aquaPkg.Version, rt)
		if err != nil {
			return nil, fmt.Errorf("resolve aqua checksum ID for %s@%s: apply version/runtime overrides: %w", pkg.Package, pkg.Version, err)
		}
		composite := &aquaparam.Package{
			Package:     aquaPkg,
			PackageInfo: pkgInfo,
			Registry:    aquaCfg.Registries[aquaPkg.Registry],
		}
		id, err := composite.ChecksumID(rt)
		if err != nil {
			return nil, fmt.Errorf("resolve aqua checksum ID for %s@%s: %w", pkg.Package, pkg.Version, err)
		}
		if id == "" {
			return nil, fmt.Errorf("digest pinning is not supported for %s@%s: package type %q records no artifact checksum", pkg.Package, pkg.Version, pkgInfo.Type)
		}
		ids[idx] = id
	}
	return ids, nil
}

func (i *Installer) readRenderedConfig(param *aquaparam.Param, configFile string) (*aquaconfig.Config, error) {
	cfg := &aquaconfig.Config{}
	reader := aquareader.New(afero.NewOsFs(), param)
	if err := reader.Read(i.logger, configFile, cfg); err != nil {
		return nil, fmt.Errorf("read generated aqua config: %w", err)
	}
	return cfg, nil
}

func (i *Installer) registryContent(ctx context.Context, registryInstaller *aquaregistry.Installer, registryContents map[string]*aquaregistryconfig.Config, cfg *aquaconfig.Config, pkg *aquaconfig.Package, configFile string, checksums *aquachecksum.Checksums) (*aquaregistryconfig.Config, error) {
	if pkg.Registry == "" {
		return nil, fmt.Errorf("infer aqua commands for %s@%s: registry is required", pkg.Name, pkg.Version)
	}
	if content, ok := registryContents[pkg.Registry]; ok {
		return content, nil
	}
	registry, ok := cfg.Registries[pkg.Registry]
	if !ok {
		return nil, fmt.Errorf("infer aqua commands for %s@%s: registry %q is not found", pkg.Name, pkg.Version, pkg.Registry)
	}
	content, err := registryInstaller.InstallRegistry(ctx, i.logger, registry, configFile, checksums)
	if err != nil {
		return nil, fmt.Errorf("install aqua registry %q: %w", pkg.Registry, err)
	}
	registryContents[pkg.Registry] = content
	return content, nil
}

func inferPackageCommands(logger *slog.Logger, pkg *aquaconfig.Package, pkgInfo *aquaregistryconfig.PackageInfo, rt *aquaruntime.Runtime) ([]string, error) {
	pkgInfo, err := pkgInfo.Override(logger, pkg.Version, rt)
	if err != nil {
		return nil, fmt.Errorf("apply version/runtime overrides: %w", err)
	}
	supported, err := pkgInfo.CheckSupported(rt, rt.GOOS+"/"+rt.GOARCH)
	if err != nil {
		return nil, fmt.Errorf("check platform support: %w", err)
	}
	if !supported {
		return nil, fmt.Errorf("package is not supported on %s/%s", rt.GOOS, rt.GOARCH)
	}

	seen := map[string]struct{}{}
	commands := make([]string, 0, len(pkgInfo.GetFiles()))
	for _, file := range pkgInfo.GetFiles() {
		command := strings.TrimSpace(file.Name)
		if command == "" {
			return nil, fmt.Errorf("registry file entry has empty name; specify commands explicitly")
		}
		if !isCommandName(command) {
			return nil, fmt.Errorf("registry file name %q is not a safe executable name; specify commands explicitly", command)
		}
		if _, ok := seen[command]; ok {
			continue
		}
		seen[command] = struct{}{}
		commands = append(commands, command)
	}
	if len(commands) == 0 {
		return nil, fmt.Errorf("no executable files found; specify commands explicitly")
	}
	return commands, nil
}

func isCommandName(command string) bool {
	if command == "" {
		return false
	}
	for _, r := range command {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == '-' || r == '+':
		default:
			return false
		}
	}
	return true
}

func (i *Installer) newRegistryInstaller(ctx context.Context, param *aquaparam.Param, fs afero.Fs, rt *aquaruntime.Runtime) (*aquaregistry.Installer, error) {
	githubClient, err := aquagithub.New(ctx, i.logger)
	if err != nil {
		return nil, fmt.Errorf("initialize aqua GitHub client: %w", err)
	}
	httpDownloader := aquadownload.NewHTTPDownloader(i.logger, i.httpClient)
	registryDownloader := aquadownload.NewGitHubContentFileDownloader(githubClient, httpDownloader)
	return aquaregistry.New(param, registryDownloader, fs, rt, nil, nil), nil
}

func (i *Installer) ensureRegistriesInstalled(ctx context.Context, param *aquaparam.Param, paths tools.CacheLayout, rt *aquaruntime.Runtime, aquaCfg *aquaconfig.Config) error {
	fs := afero.NewOsFs()
	checksums, updateChecksum, err := aquachecksum.Open(i.logger, fs, paths.ConfigFile, param.ChecksumEnabled(aquaCfg))
	if err != nil {
		return fmt.Errorf("read aqua checksum file: %w", err)
	}
	defer updateChecksum()

	registryInstaller, err := i.newRegistryInstaller(ctx, param, fs, rt)
	if err != nil {
		return err
	}

	for _, registry := range aquaCfg.Registries {
		if registry == nil || registry.Type == aquaconfig.RegistryTypeLocal {
			continue
		}
		registryPath, err := registry.FilePath(paths.RootDir, paths.ConfigFile)
		if err != nil {
			return fmt.Errorf("get aqua registry path: %w", err)
		}
		if registryCacheReady(registryPath) {
			continue
		}

		unlock, err := i.lockResource(ctx, paths, "registry", registryPath)
		if err != nil {
			return err
		}
		if !registryCacheReady(registryPath) {
			if _, err := registryInstaller.InstallRegistry(ctx, i.logger, registry, paths.ConfigFile, checksums); err != nil {
				unlock()
				return fmt.Errorf("install aqua registry %q: %w", registry.Name, err)
			}
		}
		unlock()
	}
	return nil
}

func (i *Installer) lockToolset(ctx context.Context, paths tools.CacheLayout) (func(), error) {
	return i.lockResource(ctx, paths, "toolset", paths.EnvDir)
}

func (i *Installer) lockColdProxyInstall(ctx context.Context, paths tools.CacheLayout, rt *aquaruntime.Runtime) (func(), error) {
	if aquaProxyReady(paths.RootDir, rt) {
		return func() {}, nil
	}
	unlock, err := i.lockResource(ctx, paths, "proxy", rt.Env())
	if err != nil {
		return nil, err
	}
	if aquaProxyReady(paths.RootDir, rt) {
		unlock()
		return func() {}, nil
	}
	return unlock, nil
}

func (i *Installer) lockPackages(ctx context.Context, paths tools.CacheLayout, cfg *ir.ToolConfig, platform string) (func(), error) {
	return i.lockResources(ctx, paths, "package", packageLockKeys(cfg, platform))
}

func packageLockKeys(cfg *ir.ToolConfig, platform string) []string {
	keys := make([]string, 0, len(cfg.Packages))
	seen := map[string]struct{}{}
	for _, pkg := range cfg.Packages {
		key := strings.Join([]string{
			platform,
			strings.TrimSpace(pkg.Package),
			strings.TrimSpace(pkg.Version),
		}, "\x00")
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		keys = append(keys, key)
	}
	return keys
}

func (i *Installer) lockResources(ctx context.Context, paths tools.CacheLayout, kind string, keys []string) (func(), error) {
	sort.Strings(keys)
	unlocks := make([]func(), 0, len(keys))
	for _, key := range keys {
		unlock, err := i.lockResource(ctx, paths, kind, key)
		if err != nil {
			for _, unlock := range slices.Backward(unlocks) {
				unlock()
			}
			return nil, err
		}
		unlocks = append(unlocks, unlock)
	}
	return func() {
		for _, unlock := range slices.Backward(unlocks) {
			unlock()
		}
	}, nil
}

func (i *Installer) lockResource(ctx context.Context, paths tools.CacheLayout, kind, key string) (func(), error) {
	lockDir := filepath.Join(paths.LockDir, kind, lockHash(key))
	lock := dirlock.New(lockDir, &dirlock.LockOptions{
		StaleThreshold: lockStaleThreshold,
		RetryInterval:  lockRetryInterval,
	})
	if err := lock.Lock(ctx); err != nil {
		return nil, fmt.Errorf("lock aqua %s resource: %w", kind, err)
	}

	heartbeatCtx, stopHeartbeat := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(lockHeartbeatEvery)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				if err := lock.Heartbeat(heartbeatCtx); err != nil {
					i.logger.Debug("heartbeat aqua resource lock", "kind", kind, "err", err)
				}
			}
		}
	}()

	return func() {
		stopHeartbeat()
		<-done
		if err := lock.Unlock(); err != nil {
			i.logger.Debug("unlock aqua resource", "kind", kind, "err", err)
		}
	}, nil
}

func lockHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// registryResolutionError marks install failures that a newer standard
// registry release could plausibly fix: registry download, package install,
// and package metadata resolution. Local failures (cache setup, locks, file
// writes, digest mismatches) are never marked and are returned directly
// without a registry refresh.
type registryResolutionError struct {
	err error
}

func (e *registryResolutionError) Error() string { return e.err.Error() }

func (e *registryResolutionError) Unwrap() error { return e.err }

func isRegistryResolutionError(err error) bool {
	var resolutionErr *registryResolutionError
	return errors.As(err, &resolutionErr)
}

func describeInstallError(cfg *ir.ToolConfig, err error) error {
	packages := make([]string, 0, len(cfg.Packages))
	for _, pkg := range cfg.Packages {
		packages = append(packages, pkg.Package+"@"+pkg.Version)
	}
	return fmt.Errorf("aqua registry %s could not provide packages [%s]: %w",
		describeRegistry(cfg.Registry), strings.Join(packages, ", "), err)
}

func describeRegistry(registry *ir.ToolRegistry) string {
	if registry == nil {
		return "standard"
	}
	switch strings.TrimSpace(registry.Type) {
	case "github_content":
		return fmt.Sprintf("%s/%s@%s", registry.RepoOwner, registry.RepoName, shortRef(registry.Ref))
	case "local":
		return "local:" + strings.TrimSpace(registry.Path)
	}
	return "standard@" + shortRef(registry.Ref)
}

func shortRef(ref string) string {
	if isCommitSHA(ref) {
		return ref[:12]
	}
	return ref
}

func toolsDir(opts tools.InstallOptions) string {
	if toolsDir := strings.TrimSpace(opts.ToolsDir); toolsDir != "" {
		return toolsDir
	}
	if dataDir := strings.TrimSpace(opts.DataDir); dataDir != "" {
		return filepath.Join(dataDir, "tools")
	}
	return ""
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func registryCacheReady(registryPath string) bool {
	if strings.HasSuffix(registryPath, ".json") {
		return jsonRegistryReady(registryPath)
	}
	return jsonRegistryReady(registryPath + ".json")
}

func jsonRegistryReady(path string) bool {
	data, err := os.ReadFile(path) //nolint:gosec
	if err != nil {
		return false
	}
	var cfg aquaregistryconfig.Config
	return json.Unmarshal(data, &cfg) == nil
}

func aquaProxyReady(rootDir string, rt *aquaruntime.Runtime) bool {
	if !rt.IsWindows() {
		return fileExists(filepath.Join(rootDir, "aqua-proxy"))
	}
	matches, err := filepath.Glob(filepath.Join(
		rootDir,
		"internal",
		"pkgs",
		"github_release",
		"github.com",
		"aquaproj",
		"aqua-proxy",
		aquainstallpackage.ProxyVersion,
		"*",
		"aqua-proxy.exe",
	))
	return err == nil && len(matches) > 0
}

func aquaParam(paths tools.CacheLayout, workDir string) *aquaparam.Param {
	cwd := workDir
	if cwd == "" {
		cwd = paths.EnvDir
	}
	return &aquaparam.Param{
		ConfigFilePath:         paths.ConfigFile,
		RootDir:                paths.RootDir,
		CWD:                    cwd,
		MaxParallelism:         defaultMaxParallelism,
		DisableLazyInstall:     true,
		ProgressBar:            false,
		Prune:                  true,
		Checksum:               true,
		RequireChecksum:        true,
		EnforceChecksum:        true,
		EnforceRequireChecksum: true,
		// Aqua's implicit default policy allows only the standard registry
		// (github_content resolving to aquaproj/aqua-registry). Every registry
		// a DAG declares beyond that — a pinned standard registry is fine, but
		// any github_content registry pointing elsewhere — would be rejected
		// with "this package isn't allowed", and per-worker "aqua policy
		// allow" approvals do not fit DAG-driven installs. The DAG file is the
		// trust boundary; checksum enforcement still guards artifact integrity.
		DisablePolicy: true,
	}
}
