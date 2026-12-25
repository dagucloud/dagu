// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aqua

import (
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	aquaconfig "github.com/aquaproj/aqua/v2/pkg/config/aqua"
	aquaregistryconfig "github.com/aquaproj/aqua/v2/pkg/config/registry"
	aquainstallpackage "github.com/aquaproj/aqua/v2/pkg/installpackage"
	aquaruntime "github.com/aquaproj/aqua/v2/pkg/runtime"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInstallRejectsForeignRegistryPath(t *testing.T) {
	t.Parallel()
	path := `C:\dagu\registry.yaml`
	if runtime.GOOS == "windows" {
		path = "/etc/dagu/registry.yaml"
	}
	_, err := New().Install(t.Context(), &ir.ToolConfig{
		Registry: &ir.ToolRegistry{Type: "local", Path: path},
		Packages: []ir.ToolPackage{{Package: "example/tool", Version: "v1.0.0"}},
	}, tools.InstallOptions{ToolsDir: t.TempDir()})
	require.ErrorContains(t, err, "registry.path")
	require.ErrorContains(t, err, "not absolute for worker "+runtime.GOOS+"/"+runtime.GOARCH)
}

func TestInferPackageCommandsUsesRegistryFiles(t *testing.T) {
	t.Parallel()

	commands, err := inferPackageCommands(
		slog.New(slog.DiscardHandler),
		&aquaconfig.Package{
			Name:    "example/tool",
			Version: "v1.0.0",
		},
		&aquaregistryconfig.PackageInfo{
			Name: "example/tool",
			Type: "github_release",
			Files: []*aquaregistryconfig.File{
				{Name: "tool"},
				{Name: "toolctl"},
			},
			SupportedEnvs: aquaregistryconfig.SupportedEnvs{"linux/amd64"},
		},
		&aquaruntime.Runtime{GOOS: "linux", GOARCH: "amd64"},
	)

	require.NoError(t, err)
	assert.Equal(t, []string{"tool", "toolctl"}, commands)
}

func TestInferPackageCommandsUsesDefaultCommandName(t *testing.T) {
	t.Parallel()

	commands, err := inferPackageCommands(
		slog.New(slog.DiscardHandler),
		&aquaconfig.Package{
			Name:    "google/pprof",
			Version: "d04f2422c8a17569c14e84da0fae252d9529826b",
		},
		&aquaregistryconfig.PackageInfo{
			Name:      "google/pprof",
			Type:      "go_install",
			RepoOwner: "google",
			RepoName:  "pprof",
			Path:      "github.com/google/pprof",
		},
		&aquaruntime.Runtime{GOOS: "linux", GOARCH: "amd64"},
	)

	require.NoError(t, err)
	assert.Equal(t, []string{"pprof"}, commands)
}

func TestInferPackageCommandsRejectsUnsafeRegistryFileName(t *testing.T) {
	t.Parallel()

	_, err := inferPackageCommands(
		slog.New(slog.DiscardHandler),
		&aquaconfig.Package{
			Name:    "example/tool",
			Version: "v1.0.0",
		},
		&aquaregistryconfig.PackageInfo{
			Name: "example/tool",
			Type: "github_release",
			Files: []*aquaregistryconfig.File{
				{Name: "tool;rm"},
			},
		},
		&aquaruntime.Runtime{GOOS: "linux", GOARCH: "amd64"},
	)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "specify commands explicitly")
}

func TestPackageCommandsRejectsUnsafeExplicitCommandName(t *testing.T) {
	t.Parallel()

	installer := New()
	_, err := installer.packageCommands(
		t.Context(),
		&ir.ToolConfig{
			Packages: []ir.ToolPackage{{
				Package:  "jqlang/jq",
				Version:  "jq-1.7.1",
				Commands: []string{"../jq"},
			}},
		},
		nil,
		tools.CacheLayout{},
		nil,
	)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "must be executable names")
}

func TestReadyManifestReturnsManifestWhenCommandsExist(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	paths := testCacheLayout(dir)
	require.NoError(t, os.MkdirAll(paths.BinDir, 0o750))
	commandPath := filepath.Join(paths.BinDir, "jq")
	require.NoError(t, os.WriteFile(commandPath, []byte("#!/bin/sh\n"), 0o700))

	manifest := &tools.Manifest{
		Provider:     providerAqua,
		Platform:     "linux/amd64",
		Hash:         "hash",
		RootDir:      paths.RootDir,
		EnvDir:       paths.EnvDir,
		BinDir:       paths.BinDir,
		Config:       paths.ConfigFile,
		ManifestFile: paths.ManifestFile,
		Commands: map[string]tools.Command{
			"jq": {
				Name:    "jq",
				Path:    commandPath,
				Package: "jqlang/jq",
				Version: "jq-1.7.1",
			},
		},
	}
	require.NoError(t, writeManifest(paths.ManifestFile, manifest))

	got, err := readyManifest(paths, "linux/amd64", "hash")

	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, commandPath, got.Commands["jq"].Path)
}

func TestReadyManifestMissesWhenCommandIsMissing(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	paths := testCacheLayout(dir)
	require.NoError(t, os.MkdirAll(paths.BinDir, 0o750))
	manifest := &tools.Manifest{
		Provider:     providerAqua,
		Platform:     "linux/amd64",
		Hash:         "hash",
		RootDir:      paths.RootDir,
		EnvDir:       paths.EnvDir,
		BinDir:       paths.BinDir,
		Config:       paths.ConfigFile,
		ManifestFile: paths.ManifestFile,
		Commands: map[string]tools.Command{
			"jq": {
				Name: "jq",
				Path: filepath.Join(paths.BinDir, "jq"),
			},
		},
	}
	require.NoError(t, writeManifest(paths.ManifestFile, manifest))

	got, err := readyManifest(paths, "linux/amd64", "hash")

	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestReadyManifestMissesWhenManifestDoesNotExist(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	paths := testCacheLayout(dir)

	got, err := readyManifest(paths, "linux/amd64", "hash")

	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestRegistryCacheReadyRequiresValidJSONCache(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	registryPath := filepath.Join(dir, "registry.yaml")
	require.NoError(t, os.WriteFile(registryPath+".json", []byte("{"), 0o600))
	assert.False(t, registryCacheReady(registryPath))

	require.NoError(t, os.WriteFile(registryPath+".json", []byte("{}"), 0o600))
	assert.True(t, registryCacheReady(registryPath))
}

func TestPackageLockKeysUsePackageVersionAndPlatform(t *testing.T) {
	t.Parallel()

	keys := packageLockKeys(&ir.ToolConfig{
		Packages: []ir.ToolPackage{
			{Package: "jqlang/jq", Version: "jq-1.7.1"},
			{Registry: "standard", Package: "jqlang/jq", Version: "jq-1.7.1"},
			{Registry: "custom", Package: "mikefarah/yq", Version: "v4.44.3"},
		},
	}, "linux/amd64")

	require.Len(t, keys, 2)
	assert.Contains(t, keys, strings.Join([]string{"linux/amd64", "jqlang/jq", "jq-1.7.1"}, "\x00"))
	assert.Contains(t, keys, strings.Join([]string{"linux/amd64", "mikefarah/yq", "v4.44.3"}, "\x00"))
}

func TestToolsDirPrefersExplicitToolsDir(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "/var/cache/dagu/tools", toolsDir(tools.InstallOptions{
		ToolsDir: " /var/cache/dagu/tools ",
		DataDir:  "/var/lib/dagu/data",
	}))
}

func TestToolsDirFallsBackToDataDir(t *testing.T) {
	t.Parallel()

	assert.Equal(t, filepath.Join("/var/lib/dagu/data", "tools"), toolsDir(tools.InstallOptions{
		DataDir: "/var/lib/dagu/data",
	}))
}

func testCacheLayout(dir string) tools.CacheLayout {
	return tools.CacheLayout{
		RootDir:      filepath.Join(dir, "root"),
		LockDir:      filepath.Join(dir, "locks"),
		EnvDir:       filepath.Join(dir, "env"),
		BinDir:       filepath.Join(dir, "env", "bin"),
		ConfigFile:   filepath.Join(dir, "env", "aqua.yaml"),
		ChecksumFile: filepath.Join(dir, "env", "aqua-checksums.json"),
		ManifestFile: filepath.Join(dir, "env", "manifest.json"),
	}
}

func TestAquaParamDisablesPolicyAndKeepsChecksumEnforcement(t *testing.T) {
	t.Parallel()

	param := aquaParam(testCacheLayout("/tmp/dagu-aqua-param"), "/work")

	// Aqua's implicit default policy rejects every registry the DAG declares
	// beyond the standard one, so installs from custom registries would fail.
	assert.True(t, param.DisablePolicy)
	// Artifact integrity must not rely on the policy layer.
	assert.True(t, param.Checksum)
	assert.True(t, param.RequireChecksum)
	assert.True(t, param.EnforceChecksum)
	assert.True(t, param.EnforceRequireChecksum)
}

func TestReadyManifestRequiresOriginalNpxEntrypoint(t *testing.T) {
	t.Parallel()
	paths := testCacheLayout(t.TempDir())
	require.NoError(t, os.MkdirAll(paths.BinDir, 0o750))
	require.NoError(t, os.MkdirAll(paths.RootDir, 0o750))
	shim := filepath.Join(paths.BinDir, "npx.cmd")
	target := filepath.Join(paths.RootDir, "npx.cmd")
	require.NoError(t, os.WriteFile(shim, []byte("wrapper"), 0o600))
	manifest := &tools.Manifest{
		Provider: providerAqua, Platform: "windows/amd64", Hash: "hash",
		RootDir: paths.RootDir, EnvDir: paths.EnvDir, BinDir: paths.BinDir,
		Config: paths.ConfigFile, ManifestFile: paths.ManifestFile,
		Commands: map[string]tools.Command{
			"npx": {Name: "npx", Path: shim, Package: "nodejs/node"},
		},
	}
	require.NoError(t, writeManifest(paths.ManifestFile, manifest))
	got, err := readyManifest(paths, "windows/amd64", "hash")
	require.NoError(t, err)
	require.Nil(t, got, "old manifests need to be regenerated")
	entry := manifest.Commands["npx"]
	entry.TargetPath = target
	manifest.Commands["npx"] = entry
	require.NoError(t, os.WriteFile(target, []byte("wrapper"), 0o600))
	require.NoError(t, writeManifest(paths.ManifestFile, manifest))
	got, err = readyManifest(paths, "windows/amd64", "hash")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, target, got.Commands["npx"].TargetPath)
}

func TestAquaProxyReadyWithGlobCharactersInRootDir(t *testing.T) {
	t.Parallel()

	rootDir := filepath.Join(t.TempDir(), "data[1]")
	proxyDir := filepath.Join(rootDir, "internal", "pkgs", "github_release", "github.com",
		"aquaproj", "aqua-proxy", aquainstallpackage.ProxyVersion, "asset")
	require.NoError(t, os.MkdirAll(proxyDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(proxyDir, "aqua-proxy.exe"), nil, 0o600))

	assert.True(t, aquaProxyReady(rootDir, &aquaruntime.Runtime{GOOS: "windows", GOARCH: "amd64"}))
}
