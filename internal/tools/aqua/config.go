// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package aqua

import (
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/goccy/go-yaml"
)

const (
	providerAqua = "aqua"
)

func effectiveToolConfig(cfg *ir.ToolConfig) *ir.ToolConfig {
	if cfg == nil {
		return nil
	}
	effective := *cfg
	effective.Packages = make([]ir.ToolPackage, len(cfg.Packages))
	for i, pkg := range cfg.Packages {
		pkg.Commands = append([]string{}, pkg.Commands...)
		effective.Packages[i] = pkg
	}
	if cfg.Registry != nil {
		registry := *cfg.Registry
		if emptyDefault(strings.TrimSpace(registry.Type), "standard") == "standard" && strings.TrimSpace(registry.Ref) == "" {
			registry.Ref = ir.DefaultAquaStandardRegistryRef
		}
		effective.Registry = &registry
		return &effective
	}
	effective.Registry = &ir.ToolRegistry{
		Name: "standard",
		Type: "standard",
		Ref:  ir.DefaultAquaStandardRegistryRef,
	}
	return &effective
}

// effectiveToolConfigWithRef returns cfg with defaults applied and, when cfg
// leaves the standard registry ref unpinned, the given ref injected.
func effectiveToolConfigWithRef(cfg *ir.ToolConfig, standardRef string) *ir.ToolConfig {
	effective := effectiveToolConfig(cfg)
	if effective == nil || effective.Registry == nil || strings.TrimSpace(standardRef) == "" {
		return effective
	}
	if !standardRefDefaulted(cfg) {
		return effective
	}
	registry := *effective.Registry
	registry.Ref = standardRef
	effective.Registry = &registry
	return effective
}

// standardRefDefaulted reports whether cfg leaves the standard registry ref
// unpinned, so the installer chooses the effective ref.
func standardRefDefaulted(cfg *ir.ToolConfig) bool {
	if cfg == nil || cfg.Registry == nil {
		return true
	}
	if emptyDefault(strings.TrimSpace(cfg.Registry.Type), "standard") != "standard" {
		return false
	}
	return strings.TrimSpace(cfg.Registry.Ref) == ""
}

type configFile struct {
	Checksum   checksumEntry   `yaml:"checksum"`
	Registries []registryEntry `yaml:"registries"`
	Packages   []packageEntry  `yaml:"packages"`
}

type checksumEntry struct {
	Enabled         bool     `yaml:"enabled"`
	RequireChecksum bool     `yaml:"require_checksum"`
	SupportedEnvs   []string `yaml:"supported_envs,omitempty"`
}

type registryEntry struct {
	Name      string `yaml:"name,omitempty"`
	Type      string `yaml:"type,omitempty"`
	RepoOwner string `yaml:"repo_owner,omitempty"`
	RepoName  string `yaml:"repo_name,omitempty"`
	Ref       string `yaml:"ref,omitempty"`
	Path      string `yaml:"path,omitempty"`
}

type packageEntry struct {
	Name     string `yaml:"name"`
	Registry string `yaml:"registry,omitempty"`
	Version  string `yaml:"version"`
}

// RenderConfig renders a Dagu tool declaration as an aqua.yaml file.
func RenderConfig(cfg *ir.ToolConfig) ([]byte, error) {
	return RenderConfigForPlatform(cfg, "")
}

// RenderConfigForPlatform renders a Dagu tool declaration for a worker platform.
func RenderConfigForPlatform(cfg *ir.ToolConfig, platform string) ([]byte, error) {
	if cfg == nil {
		return nil, fmt.Errorf("tools config is required")
	}
	if cfg.Provider != "" && cfg.Provider != providerAqua {
		return nil, fmt.Errorf("unsupported tools provider %q", cfg.Provider)
	}
	if len(cfg.Packages) == 0 {
		return nil, fmt.Errorf("packages is required")
	}

	registry, err := renderRegistry(cfg.Registry)
	if err != nil {
		return nil, err
	}
	checksum := checksumEntry{
		Enabled:         true,
		RequireChecksum: true,
	}
	if platform = strings.TrimSpace(platform); platform != "" {
		checksum.SupportedEnvs = []string{platform}
	}

	file := configFile{
		Checksum:   checksum,
		Registries: []registryEntry{registry},
		Packages:   make([]packageEntry, 0, len(cfg.Packages)),
	}
	// Only the internally inferred Node package needs a second registry.
	// Keep the primary registry and its default resolution for explicit tools.
	skillRegistry := ir.HarnessSkillRegistry(cfg.Registry)
	if skillRegistry != "" {
		for _, pkg := range cfg.Packages {
			if pkg.Package == "nodejs/node" && pkg.Registry == skillRegistry {
				file.Registries = append(file.Registries, registryEntry{
					Name: skillRegistry, Type: "standard", Ref: ir.DefaultAquaStandardRegistryRef,
				})
				break
			}
		}
	}
	for _, pkg := range cfg.Packages {
		if strings.TrimSpace(pkg.Package) == "" {
			return nil, fmt.Errorf("package is required")
		}
		if strings.TrimSpace(pkg.Version) == "" {
			return nil, fmt.Errorf("version is required")
		}
		file.Packages = append(file.Packages, packageEntry{
			Name:     strings.TrimSpace(pkg.Package),
			Registry: emptyDefault(strings.TrimSpace(pkg.Registry), registry.Name),
			Version:  strings.TrimSpace(pkg.Version),
		})
	}
	return yaml.Marshal(file)
}

func renderRegistry(registry *ir.ToolRegistry) (registryEntry, error) {
	if registry == nil {
		return registryEntry{
			Name: "standard",
			Type: "standard",
			Ref:  ir.DefaultAquaStandardRegistryRef,
		}, nil
	}
	typ := emptyDefault(strings.TrimSpace(registry.Type), "standard")
	ref := strings.TrimSpace(registry.Ref)
	switch typ {
	case "standard":
		if ref == "" {
			ref = ir.DefaultAquaStandardRegistryRef
		}
		return registryEntry{
			Name: emptyDefault(strings.TrimSpace(registry.Name), "standard"),
			Type: typ,
			Ref:  ref,
		}, nil
	case "local":
		path := strings.TrimSpace(registry.Path)
		if err := ir.ValidateWorkerAbsPath(path); err != nil {
			return registryEntry{}, fmt.Errorf("registry.path: %w", err)
		}
		return registryEntry{
			Name: emptyDefault(strings.TrimSpace(registry.Name), "local"),
			Type: typ,
			Path: path,
		}, nil
	case "github_content":
		if ref == "" {
			return registryEntry{}, fmt.Errorf("registry.ref is required")
		}
		repoOwner := strings.TrimSpace(registry.RepoOwner)
		repoName := strings.TrimSpace(registry.RepoName)
		path := strings.TrimSpace(registry.Path)
		if repoOwner == "" {
			return registryEntry{}, fmt.Errorf("registry.repo_owner is required")
		}
		if repoName == "" {
			return registryEntry{}, fmt.Errorf("registry.repo_name is required")
		}
		if path == "" {
			return registryEntry{}, fmt.Errorf("registry.path is required")
		}
		return registryEntry{
			Name:      emptyDefault(strings.TrimSpace(registry.Name), "standard"),
			Type:      typ,
			RepoOwner: repoOwner,
			RepoName:  repoName,
			Ref:       ref,
			Path:      path,
		}, nil
	default:
		return registryEntry{}, fmt.Errorf("unsupported tools registry type %q", typ)
	}
}

func emptyDefault(value, def string) string {
	if value == "" {
		return def
	}
	return value
}
