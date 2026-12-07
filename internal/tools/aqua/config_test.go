// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package aqua

import (
	"testing"

	aquaconfig "github.com/aquaproj/aqua/v2/pkg/config/aqua"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/tools"
	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenderConfigUsesAquaPackageNames(t *testing.T) {
	t.Parallel()

	data, err := RenderConfigForPlatform(&ir.ToolConfig{
		Provider: "aqua",
		Registry: &ir.ToolRegistry{
			Name: "standard",
			Type: "standard",
			Ref:  "v4.233.0",
		},
		Packages: []ir.ToolPackage{{
			Name:     "jq",
			Package:  "jqlang/jq",
			Version:  "jq-1.7.1",
			Commands: []string{"jq"},
		}},
	}, "linux/amd64")

	require.NoError(t, err)
	var parsed aquaconfig.Config
	require.NoError(t, yaml.Unmarshal(data, &parsed))
	require.NotNil(t, parsed.Checksum)
	require.NotNil(t, parsed.Checksum.Enabled)
	require.NotNil(t, parsed.Checksum.RequireChecksum)
	assert.True(t, *parsed.Checksum.Enabled)
	assert.True(t, *parsed.Checksum.RequireChecksum)
	assert.Equal(t, []string{"linux/amd64"}, []string(parsed.Checksum.SupportedEnvs))
	require.Contains(t, parsed.Registries, "standard")
	assert.Equal(t, "aquaproj", parsed.Registries["standard"].RepoOwner)
	assert.Equal(t, "aqua-registry", parsed.Registries["standard"].RepoName)
	assert.Equal(t, "v4.233.0", parsed.Registries["standard"].Ref)
	require.Len(t, parsed.Packages, 1)
	assert.Equal(t, "jqlang/jq", parsed.Packages[0].Name)
	assert.Equal(t, "jq-1.7.1", parsed.Packages[0].Version)
}

func TestRenderConfigDefaultsStandardRegistry(t *testing.T) {
	t.Parallel()

	data, err := RenderConfigForPlatform(&ir.ToolConfig{
		Provider: "aqua",
		Packages: []ir.ToolPackage{{
			Name:     "jq",
			Package:  "jqlang/jq",
			Version:  "jq-1.7.1",
			Commands: []string{"jq"},
		}},
	}, "linux/amd64")

	require.NoError(t, err)
	var parsed aquaconfig.Config
	require.NoError(t, yaml.Unmarshal(data, &parsed))
	require.Contains(t, parsed.Registries, "standard")
	assert.Equal(t, ir.DefaultAquaStandardRegistryRef, parsed.Registries["standard"].Ref)
	assert.Regexp(t, `^[0-9a-f]{40}$`, parsed.Registries["standard"].Ref)
	require.Len(t, parsed.Packages, 1)
	assert.Equal(t, "standard", parsed.Packages[0].Registry)
}

func TestRenderConfigLocalRegistry(t *testing.T) {
	t.Parallel()

	data, err := RenderConfigForPlatform(&ir.ToolConfig{
		Provider: "aqua",
		Registry: &ir.ToolRegistry{
			Type: "local",
			Path: "/etc/dagu/aqua-registry.yaml",
		},
		Packages: []ir.ToolPackage{{
			Package: "example/tool",
			Version: "v1.0.0",
		}},
	}, "linux/amd64")

	require.NoError(t, err)
	var parsed aquaconfig.Config
	require.NoError(t, yaml.Unmarshal(data, &parsed))
	require.Contains(t, parsed.Registries, "local")
	assert.Equal(t, "local", parsed.Registries["local"].Type)
	assert.Equal(t, "/etc/dagu/aqua-registry.yaml", parsed.Registries["local"].Path)
	require.Len(t, parsed.Packages, 1)
	assert.Equal(t, "local", parsed.Packages[0].Registry)
}

func TestRenderConfigRejectsLocalRegistryWithoutPath(t *testing.T) {
	t.Parallel()

	_, err := RenderConfigForPlatform(&ir.ToolConfig{
		Provider: "aqua",
		Registry: &ir.ToolRegistry{Type: "local"},
		Packages: []ir.ToolPackage{{
			Package: "example/tool",
			Version: "v1.0.0",
		}},
	}, "linux/amd64")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "registry.path: path is required")
}

func TestEffectiveToolConfigDeepCopiesPackageCommands(t *testing.T) {
	t.Parallel()

	cfg := &ir.ToolConfig{
		Provider: "aqua",
		Packages: []ir.ToolPackage{{
			Name:     "jq",
			Package:  "jqlang/jq",
			Version:  "jq-1.7.1",
			Commands: []string{"jq"},
		}},
	}

	effective := effectiveToolConfig(cfg)
	effective.Packages[0].Commands[0] = "other"

	assert.Equal(t, []string{"jq"}, cfg.Packages[0].Commands)
}

func TestRenderConfigAcceptsPackageCommitSHA(t *testing.T) {
	t.Parallel()

	data, err := RenderConfigForPlatform(&ir.ToolConfig{
		Provider: "aqua",
		Packages: []ir.ToolPackage{{
			Name:     "pprof",
			Package:  "google/pprof",
			Version:  "d04f2422c8a17569c14e84da0fae252d9529826b",
			Commands: []string{"pprof"},
		}},
	}, "linux/amd64")

	require.NoError(t, err)
	var parsed aquaconfig.Config
	require.NoError(t, yaml.Unmarshal(data, &parsed))
	require.Len(t, parsed.Packages, 1)
	assert.Equal(t, "google/pprof", parsed.Packages[0].Name)
	assert.Equal(t, "d04f2422c8a17569c14e84da0fae252d9529826b", parsed.Packages[0].Version)
}

func TestStandardRefDefaulted(t *testing.T) {
	t.Parallel()

	assert.True(t, standardRefDefaulted(nil))
	assert.True(t, standardRefDefaulted(&ir.ToolConfig{}))
	assert.True(t, standardRefDefaulted(&ir.ToolConfig{Registry: &ir.ToolRegistry{Type: "standard"}}))
	assert.False(t, standardRefDefaulted(&ir.ToolConfig{Registry: &ir.ToolRegistry{Type: "standard", Ref: "v4.233.0"}}))
	assert.False(t, standardRefDefaulted(&ir.ToolConfig{Registry: &ir.ToolRegistry{
		Type: "github_content", RepoOwner: "example", RepoName: "aqua-registry", Ref: "abc", Path: "registry.yaml",
	}}))
}

func TestEffectiveToolConfigWithRef(t *testing.T) {
	t.Parallel()

	base := &ir.ToolConfig{Packages: []ir.ToolPackage{{Package: "jqlang/jq", Version: "jq-1.7.1"}}}

	defaulted := effectiveToolConfigWithRef(base, "1111111111111111111111111111111111111111")
	require.NotNil(t, defaulted.Registry)
	assert.Equal(t, "1111111111111111111111111111111111111111", defaulted.Registry.Ref)

	unset := effectiveToolConfigWithRef(base, "")
	require.NotNil(t, unset.Registry)
	assert.Equal(t, ir.DefaultAquaStandardRegistryRef, unset.Registry.Ref)

	pinnedCfg := &ir.ToolConfig{
		Registry: &ir.ToolRegistry{Type: "standard", Ref: "v4.233.0"},
		Packages: base.Packages,
	}
	pinned := effectiveToolConfigWithRef(pinnedCfg, "1111111111111111111111111111111111111111")
	require.NotNil(t, pinned.Registry)
	assert.Equal(t, "v4.233.0", pinned.Registry.Ref)
}

func TestAquaParamEnforcesChecksums(t *testing.T) {
	t.Parallel()

	param := aquaParam(tools.CacheLayout{
		RootDir:      "/tmp/root",
		EnvDir:       "/tmp/env",
		ConfigFile:   "/tmp/env/aqua.yaml",
		ChecksumFile: "/tmp/env/aqua-checksums.json",
		ManifestFile: "/tmp/env/manifest.json",
	}, "/tmp/work")

	assert.True(t, param.Checksum)
	assert.True(t, param.RequireChecksum)
	assert.True(t, param.EnforceChecksum)
	assert.True(t, param.EnforceRequireChecksum)
	assert.True(t, param.DisableLazyInstall)
}

func TestRenderConfigDefaultsPackageRegistry(t *testing.T) {
	t.Parallel()

	data, err := RenderConfigForPlatform(&ir.ToolConfig{
		Provider: "aqua",
		Registry: &ir.ToolRegistry{
			Name:      "custom",
			Type:      "github_content",
			RepoOwner: "example",
			RepoName:  "aqua-registry",
			Ref:       "v1.0.0",
			Path:      "registry.yaml",
		},
		Packages: []ir.ToolPackage{{
			Name:     "tool",
			Package:  "example/tool",
			Version:  "v1.0.0",
			Commands: []string{"tool"},
		}},
	}, "linux/amd64")

	require.NoError(t, err)
	var parsed aquaconfig.Config
	require.NoError(t, yaml.Unmarshal(data, &parsed))
	require.Len(t, parsed.Packages, 1)
	assert.Equal(t, "custom", parsed.Packages[0].Registry)
}

func TestRenderLocalRegistryPaths(t *testing.T) {
	t.Parallel()
	for path, valid := range map[string]bool{
		"/etc/registry.yaml": true, `C:\dagu\registry.yaml`: true,
		`\\server\share\registry.yaml`: true,
		"registry.yaml":                false, `C:registry.yaml`: false, `\registry.yaml`: false,
	} {
		t.Run(path, func(t *testing.T) {
			_, err := RenderConfig(&ir.ToolConfig{Registry: &ir.ToolRegistry{Type: "local", Path: path},
				Packages: []ir.ToolPackage{{Package: "example/tool", Version: "v1.0.0"}}})
			if valid {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "absolute path")
			}
		})
	}
}

func TestRenderConfigInferredNodeWithCustomRegistry(t *testing.T) {
	t.Parallel()
	for _, registry := range []*ir.ToolRegistry{
		{Type: "local", Path: "/etc/dagu/aqua-registry.yaml"},
		{Type: "github_content", RepoOwner: "example", RepoName: "registry", Ref: "v1", Path: "registry.yaml"},
	} {
		alias := ir.HarnessSkillRegistry(registry)
		cfg := &ir.ToolConfig{
			Registry: registry,
			Packages: []ir.ToolPackage{
				{Package: "example/tool", Version: "v1.0.0"},
				{Package: "nodejs/node", Version: ir.HarnessSkillNodeVersion, Registry: alias},
			},
		}
		data, err := RenderConfig(cfg)
		require.NoError(t, err)
		var parsed aquaconfig.Config
		require.NoError(t, yaml.Unmarshal(data, &parsed))
		require.Len(t, parsed.Registries, 2)
		require.Contains(t, parsed.Registries, alias)
		assert.Equal(t, ir.DefaultAquaStandardRegistryRef, parsed.Registries[alias].Ref)
		assert.Equal(t, "aquaproj", parsed.Registries[alias].RepoOwner)
		assert.NotEqual(t, alias, parsed.Packages[0].Registry)
		assert.Equal(t, alias, parsed.Packages[1].Registry)
		assert.Empty(t, cfg.Packages[0].Registry)
	}
}
