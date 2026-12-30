// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testAbsoluteVolumePath(unixPath string, windowsPath string) string {
	if runtime.GOOS == "windows" {
		return windowsPath
	}
	return unixPath
}

func invalidVolumeTooManyPartsSpec() string {
	if runtime.GOOS == "windows" {
		return "C:/host:/container:ro:extra"
	}
	return "/host:/container:ro:extra"
}

func invalidVolumeTooManyPartsError(spec string) string {
	if runtime.GOOS == "windows" {
		return "invalid mode ro:extra in " + spec
	}
	return "invalid volume format: " + spec
}

func mustPort(s string) network.Port {
	return network.MustParsePort(s)
}

func mustAddr(s string) netip.Addr {
	return netip.MustParseAddr(s)
}

func TestLoadConfigFromMap(t *testing.T) {
	hostWorkPath := testAbsoluteVolumePath("/workhost", "C:/workhost")
	t.Setenv("DAGU_TEST_WORKHOST", hostWorkPath)
	absVolumeSource := func(path string) string {
		resolved, err := filepath.Abs(path)
		require.NoError(t, err)
		return filepath.Clean(resolved)
	}
	hostPath := absVolumeSource("/host/path")
	dataPath := absVolumeSource("/data")
	newPath := absVolumeSource("/new")
	pidsLimit := int64(128)

	tests := []struct {
		name        string
		input       map[string]any
		expected    *Config
		expectError bool
		errorMsg    string
	}{
		{
			name: "MinimalConfigWithImage",
			input: map[string]any{
				"image": "alpine:latest",
			},
			expected: &Config{
				Image:       "alpine:latest",
				Pull:        ir.PullPolicyMissing,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "MinimalConfigWithContainerName",
			input: map[string]any{
				"container_name": "my-container",
			},
			expected: &Config{
				ContainerName: "my-container",
				Pull:          ir.PullPolicyMissing,
				Container:     &container.Config{},
				Host:          &container.HostConfig{},
				Network:       &network.NetworkingConfig{},
				ExecOptions:   &client.ExecCreateOptions{},
			},
		},
		{
			name: "ErrorWhenNeitherImageNorContainerNameProvided",
			input: map[string]any{
				"platform": "linux/amd64",
			},
			expectError: true,
			errorMsg:    "container_name or image must be specified",
		},
		{
			name: "FullConfigForNewContainerNoContainerName",
			input: map[string]any{
				"image":       "ubuntu:20.04",
				"platform":    "linux/arm64",
				"pull":        "always",
				"auto_remove": true,
				"container": map[string]any{
					"Env":        []string{"FOO=bar"},
					"WorkingDir": "/app",
					"User":       "1000",
				},
				"host": map[string]any{
					"AutoRemove": true,
					"Privileged": true,
				},
				"network": map[string]any{
					"EndpointsConfig": map[string]any{},
				},
			},
			expected: &Config{
				Image:      "ubuntu:20.04",
				Platform:   "linux/arm64",
				Pull:       ir.PullPolicyAlways,
				AutoRemove: true,
				Container: &container.Config{
					Env:        []string{"FOO=bar"},
					WorkingDir: "/app",
					User:       "1000",
				},
				Host: &container.HostConfig{
					AutoRemove: false, // Should be false because auto_remove is handled separately
					Privileged: true,
				},
				Network: &network.NetworkingConfig{
					EndpointsConfig: map[string]*network.EndpointSettings{},
				},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "HostConfigWithFlatResources",
			input: map[string]any{
				"image": "alpine",
				"host": map[string]any{
					"NetworkMode": "bridge",
					"SecurityOpt": []string{"seccomp=unconfined"},
					"Memory":      536870912,
					"CPUShares":   512,
					"NanoCPUs":    1_000_000_000,
					"PidsLimit":   128,
					"Devices": []map[string]any{{
						"PathOnHost":        "/dev/fuse",
						"PathInContainer":   "/dev/fuse",
						"CgroupPermissions": "rwm",
					}},
				},
			},
			expected: &Config{
				Image:     "alpine",
				Pull:      ir.PullPolicyMissing,
				Container: &container.Config{},
				Host: &container.HostConfig{
					NetworkMode: "bridge",
					SecurityOpt: []string{"seccomp=unconfined"},
					Resources: container.Resources{
						CPUShares: 512,
						Memory:    536870912,
						NanoCPUs:  1_000_000_000,
						Devices: []container.DeviceMapping{{
							PathOnHost:        "/dev/fuse",
							PathInContainer:   "/dev/fuse",
							CgroupPermissions: "rwm",
						}},
						PidsLimit: &pidsLimit,
					},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "HostConfigWithNestedResources",
			input: map[string]any{
				"image": "alpine",
				"host": map[string]any{
					"resources": map[string]any{
						"Memory": 268435456,
					},
				},
			},
			expected: &Config{
				Image:     "alpine",
				Pull:      ir.PullPolicyMissing,
				Container: &container.Config{},
				Host: &container.HostConfig{
					Resources: container.Resources{Memory: 268435456},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "FlatHostResourcesOverrideNested",
			input: map[string]any{
				"image": "alpine",
				"host": map[string]any{
					"resources": map[string]any{
						"Memory":    64,
						"CPUShares": 256,
					},
					"Memory": 128,
				},
			},
			expected: &Config{
				Image:     "alpine",
				Pull:      ir.PullPolicyMissing,
				Container: &container.Config{},
				Host: &container.HostConfig{
					Resources: container.Resources{
						CPUShares: 256,
						Memory:    128,
					},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "ExecModeWithContainerNameAndExecOptions",
			input: map[string]any{
				"container_name": "test-container",
				"exec": map[string]any{
					"User":       "root",
					"WorkingDir": "/tmp",
					"Env":        []string{"BAR=baz"},
				},
			},
			expected: &Config{
				ContainerName: "test-container",
				Pull:          ir.PullPolicyMissing,
				Container:     &container.Config{},
				Host:          &container.HostConfig{},
				Network:       &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{
					User:       "root",
					WorkingDir: "/tmp",
					Env:        []string{"BAR=baz"},
				},
			},
		},
		{
			name: "AutoRemoveFromHostConfig",
			input: map[string]any{
				"image": "alpine",
				"host": map[string]any{
					"AutoRemove": true,
				},
			},
			expected: &Config{
				Image:      "alpine",
				Pull:       ir.PullPolicyMissing,
				AutoRemove: true,
				Container:  &container.Config{},
				Host: &container.HostConfig{
					AutoRemove: false,
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "AutoRemoveExplicitTrueOverridesHostConfigFalse",
			input: map[string]any{
				"image":       "alpine",
				"auto_remove": true,
				"host": map[string]any{
					"AutoRemove": false,
				},
			},
			expected: &Config{
				Image:      "alpine",
				Pull:       ir.PullPolicyMissing,
				AutoRemove: true,
				Container:  &container.Config{},
				Host: &container.HostConfig{
					AutoRemove: false,
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "AutoRemoveStringValueTrue",
			input: map[string]any{
				"image":       "alpine",
				"auto_remove": "true",
			},
			expected: &Config{
				Image:       "alpine",
				Pull:        ir.PullPolicyMissing,
				AutoRemove:  true,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "AutoRemoveStringValueFalse",
			input: map[string]any{
				"image":       "alpine",
				"auto_remove": "false",
			},
			expected: &Config{
				Image:       "alpine",
				Pull:        ir.PullPolicyMissing,
				AutoRemove:  false,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "AutoRemoveStringValue1",
			input: map[string]any{
				"image":       "alpine",
				"auto_remove": "1",
			},
			expected: &Config{
				Image:       "alpine",
				Pull:        ir.PullPolicyMissing,
				AutoRemove:  true,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "AutoRemoveStringValue0",
			input: map[string]any{
				"image":       "alpine",
				"auto_remove": "0",
			},
			expected: &Config{
				Image:       "alpine",
				Pull:        ir.PullPolicyMissing,
				AutoRemove:  false,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "AutoRemoveInvalidValue",
			input: map[string]any{
				"image":       "alpine",
				"auto_remove": "invalid",
			},
			expectError: true,
			errorMsg:    "failed to evaluate auto_remove value",
		},
		{
			name: "AutoRemoveUnsupportedType",
			input: map[string]any{
				"image":       "alpine",
				"auto_remove": 123,
			},
			expectError: true,
			errorMsg:    "failed to evaluate auto_remove value",
		},
		{
			name: "PullPolicyNever",
			input: map[string]any{
				"image": "alpine",
				"pull":  "never",
			},
			expected: &Config{
				Image:       "alpine",
				Pull:        ir.PullPolicyNever,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "PullPolicyMissing",
			input: map[string]any{
				"image": "alpine",
				"pull":  "missing",
			},
			expected: &Config{
				Image:       "alpine",
				Pull:        ir.PullPolicyMissing,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "PullPolicyFallback",
			input: map[string]any{
				"image": "alpine",
				"pull":  "fallback",
			},
			expected: &Config{
				Image:       "alpine",
				Pull:        ir.PullPolicyFallback,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "PullPolicyAsBooleanTrue",
			input: map[string]any{
				"image": "alpine",
				"pull":  true,
			},
			expected: &Config{
				Image:       "alpine",
				Pull:        ir.PullPolicyAlways,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "PullPolicyAsBooleanFalse",
			input: map[string]any{
				"image": "alpine",
				"pull":  false,
			},
			expected: &Config{
				Image:       "alpine",
				Pull:        ir.PullPolicyNever,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "PullPolicyAsStringTrue",
			input: map[string]any{
				"image": "alpine",
				"pull":  "true",
			},
			expected: &Config{
				Image:       "alpine",
				Pull:        ir.PullPolicyAlways,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "InvalidPullPolicy",
			input: map[string]any{
				"image": "alpine",
				"pull":  "invalid",
			},
			expectError: true,
			errorMsg:    "failed to parse pull policy as boolean",
		},
		{
			name: "PullPolicyUnsupportedType",
			input: map[string]any{
				"image": "alpine",
				"pull":  123,
			},
			expectError: true,
			errorMsg:    "invalid pull policy type",
		},
		{
			name: "ContainerConfigWithWeaklyTypedInput",
			input: map[string]any{
				"image": "alpine",
				"container": map[string]any{
					"Env": "FOO=bar", // String instead of slice
				},
			},
			expected: &Config{
				Image: "alpine",
				Pull:  ir.PullPolicyMissing,
				Container: &container.Config{
					Env: []string{"FOO=bar"},
				},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "InvalidContainerConfigDecoder",
			input: map[string]any{
				"image":     "alpine",
				"container": "invalid", // Not a map
			},
			expectError: true,
			errorMsg:    "failed to decode config",
		},
		{
			name: "InvalidHostConfigDecoder",
			input: map[string]any{
				"image": "alpine",
				"host":  "invalid", // Not a map
			},
			expectError: true,
			errorMsg:    "failed to decode config",
		},
		{
			name: "InvalidNetworkConfigDecoder",
			input: map[string]any{
				"image":   "alpine",
				"network": "invalid", // Not a map
			},
			expectError: true,
			errorMsg:    "failed to decode config",
		},
		{
			name: "InvalidExecConfigDecoder",
			input: map[string]any{
				"image": "alpine",
				"exec":  "invalid", // Not a map
			},
			expectError: true,
			errorMsg:    "failed to decode config",
		},
		{
			name: "EmptyConfigSections",
			input: map[string]any{
				"image":     "alpine",
				"container": map[string]any{},
				"host":      map[string]any{},
				"network":   map[string]any{},
				"exec":      map[string]any{},
			},
			expected: &Config{
				Image:       "alpine",
				Pull:        ir.PullPolicyMissing,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "BothImageAndContainerNameEmptyStrings",
			input: map[string]any{
				"image":          "",
				"container_name": "",
			},
			expectError: true,
			errorMsg:    "container_name or image must be specified",
		},
		{
			name: "ErrorWhenExecProvidedWithImageOnly",
			input: map[string]any{
				"image": "alpine",
				"exec": map[string]any{
					"User": "root",
				},
			},
			expectError: true,
			errorMsg:    "exec' options require 'container_name",
		},
		{
			name: "PlatformAsNonStringType",
			input: map[string]any{
				"image":    "alpine",
				"platform": 123, // Not a string
			},
			expected: &Config{
				Image:       "alpine",
				Platform:    "123",
				Pull:        ir.PullPolicyMissing,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "ContainerNameAsNonStringTypeExecMode",
			input: map[string]any{
				"container_name": 123, // Not a string
			},
			expected: &Config{
				ContainerName: "123",
				Pull:          ir.PullPolicyMissing,
				Container:     &container.Config{},
				Host:          &container.HostConfig{},
				Network:       &network.NetworkingConfig{},
				ExecOptions:   &client.ExecCreateOptions{},
			},
		},
		{
			name: "ImageAsNonStringType",
			input: map[string]any{
				"image": 123, // Not a string
			},
			expected: &Config{
				Image:       "123",
				Pull:        ir.PullPolicyMissing,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "NilSectionsAreHandled",
			input: map[string]any{
				"image":     "alpine",
				"container": nil,
				"host":      nil,
				"network":   nil,
				"exec":      nil,
			},
			expected: &Config{
				Image:       "alpine",
				Pull:        ir.PullPolicyMissing,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "PullPolicyNil",
			input: map[string]any{
				"image": "alpine",
				"pull":  nil,
			},
			expected: &Config{
				Image:       "alpine",
				Pull:        ir.PullPolicyMissing,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "PullPolicyEmptyString",
			input: map[string]any{
				"image": "alpine",
				"pull":  "",
			},
			expected: &Config{
				Image:       "alpine",
				Pull:        ir.PullPolicyMissing,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "AutoRemoveNilValue",
			input: map[string]any{
				"image":       "alpine",
				"auto_remove": nil,
			},
			expected: &Config{
				Image:       "alpine",
				AutoRemove:  false,
				Pull:        ir.PullPolicyMissing,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "PlatformNilValue",
			input: map[string]any{
				"image":    "alpine",
				"platform": nil,
			},
			expected: &Config{
				Image:       "alpine",
				Platform:    "",
				Pull:        ir.PullPolicyMissing,
				Container:   &container.Config{},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "ContainerNameNilValue",
			input: map[string]any{
				"image":          "alpine",
				"container_name": nil,
			},
			expected: &Config{
				Image:         "alpine",
				ContainerName: "",
				Pull:          ir.PullPolicyMissing,
				Container:     &container.Config{},
				Host:          &container.HostConfig{},
				Network:       &network.NetworkingConfig{},
				ExecOptions:   &client.ExecCreateOptions{},
			},
		},
		{
			name: "ImageNilValue",
			input: map[string]any{
				"image":          nil,
				"container_name": "test",
			},
			expected: &Config{
				Image:         "",
				ContainerName: "test",
				Pull:          ir.PullPolicyMissing,
				Container:     &container.Config{},
				Host:          &container.HostConfig{},
				Network:       &network.NetworkingConfig{},
				ExecOptions:   &client.ExecCreateOptions{},
			},
		},
		{
			name: "WorkingDirShortcut",
			input: map[string]any{
				"image":       "alpine",
				"working_dir": "/app",
			},
			expected: &Config{
				Image: "alpine",
				Pull:  ir.PullPolicyMissing,
				Container: &container.Config{
					WorkingDir: "/app",
				},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "VolumesShortcut",
			input: map[string]any{
				"image":   "alpine",
				"volumes": []string{"/host/path:/container/path", "/data:/data:ro"},
			},
			expected: &Config{
				Image:     "alpine",
				Pull:      ir.PullPolicyMissing,
				Container: &container.Config{},
				Host: &container.HostConfig{
					Binds: []string{hostPath + ":/container/path:rw", dataPath + ":/data:ro"},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "WorkingDirAndVolumesShortcuts",
			input: map[string]any{
				"image":       "golang:1.22",
				"working_dir": "/work",
				"volumes":     []string{"${DAGU_TEST_WORKHOST}:/work"},
			},
			expected: &Config{
				Image: "golang:1.22",
				Pull:  ir.PullPolicyMissing,
				Container: &container.Config{
					WorkingDir: "/work",
				},
				Host: &container.HostConfig{
					Binds: []string{hostWorkPath + ":/work:rw"},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "WorkingDirShortcutDoesNotOverrideContainerWorkingDir",
			input: map[string]any{
				"image":       "alpine",
				"working_dir": "/shortcut",
				"container": map[string]any{
					"WorkingDir": "/explicit",
				},
			},
			expected: &Config{
				Image: "alpine",
				Pull:  ir.PullPolicyMissing,
				Container: &container.Config{
					WorkingDir: "/explicit",
				},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "VolumesShortcutAppendsToHostBinds",
			input: map[string]any{
				"image":   "alpine",
				"volumes": []string{"/new:/new"},
				"host": map[string]any{
					"Binds": []string{"/existing:/existing"},
				},
			},
			expected: &Config{
				Image:     "alpine",
				Pull:      ir.PullPolicyMissing,
				Container: &container.Config{},
				Host: &container.HostConfig{
					Binds: []string{"/existing:/existing", newPath + ":/new:rw"},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := LoadConfigFromMap(tt.input, nil)

			if tt.expectError {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errorMsg)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected.Image, result.Image)
			assert.Equal(t, tt.expected.ContainerName, result.ContainerName)
			assert.Equal(t, tt.expected.Platform, result.Platform)
			assert.Equal(t, tt.expected.Pull, result.Pull)
			assert.Equal(t, tt.expected.AutoRemove, result.AutoRemove)

			// Compare container config
			assert.Equal(t, tt.expected.Container.Env, result.Container.Env)
			assert.Equal(t, tt.expected.Container.WorkingDir, result.Container.WorkingDir)
			assert.Equal(t, tt.expected.Container.User, result.Container.User)

			// Compare host config
			assert.Equal(t, tt.expected.Host.AutoRemove, result.Host.AutoRemove)
			assert.Equal(t, tt.expected.Host.Privileged, result.Host.Privileged)
			assert.Equal(t, tt.expected.Host.Binds, result.Host.Binds)
			assert.Equal(t, tt.expected.Host.Resources, result.Host.Resources)
			assert.Equal(t, tt.expected.Host.NetworkMode, result.Host.NetworkMode)
			assert.Equal(t, tt.expected.Host.SecurityOpt, result.Host.SecurityOpt)

			// Compare exec options
			assert.Equal(t, tt.expected.ExecOptions.User, result.ExecOptions.User)
			assert.Equal(t, tt.expected.ExecOptions.WorkingDir, result.ExecOptions.WorkingDir)
			assert.Equal(t, tt.expected.ExecOptions.Env, result.ExecOptions.Env)
		})
	}
}

func TestLoadConfig(t *testing.T) {
	hostDataPath := testAbsoluteVolumePath("/host/data", "C:/host/data")
	hostPath := testAbsoluteVolumePath("/host/path", "C:/host/path")
	invalidVolumeSpec := invalidVolumeTooManyPartsSpec()

	tests := []struct {
		name        string
		input       ir.Container
		expected    *Config
		expectError bool
		errorMsg    string
	}{
		{
			name: "MinimalContainerWithImageOnly",
			input: ir.Container{
				Image: "alpine:latest",
			},
			expected: &Config{
				Image:      "alpine:latest",
				Pull:       ir.PullPolicyAlways, // Zero value of PullPolicy
				AutoRemove: true,                // Default when KeepContainer is false
				Container: &container.Config{
					Image: "alpine:latest",
				},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "ErrorWhenImageIsEmpty",
			input: ir.Container{
				Platform: "linux/amd64",
			},
			expectError: true,
			errorMsg:    "image is required",
		},
		{
			name: "FullContainerConfiguration",
			input: ir.Container{
				Image:         "ubuntu:20.04",
				PullPolicy:    ir.PullPolicyAlways,
				Env:           []string{"FOO=bar", "BAZ=qux"},
				Volumes:       []string{hostDataPath + ":/data:ro", "myvolume:/app"},
				User:          "1000:1000",
				WorkingDir:    "/workspace",
				Platform:      "linux/arm64",
				Ports:         []string{"8080:80", "9090"},
				Network:       "mynetwork",
				KeepContainer: true,
			},
			expected: &Config{
				Image:      "ubuntu:20.04",
				Platform:   "linux/arm64",
				Pull:       ir.PullPolicyAlways,
				AutoRemove: false, // KeepContainer is true
				Container: &container.Config{
					Image:      "ubuntu:20.04",
					Env:        []string{"FOO=bar", "BAZ=qux"},
					User:       "1000:1000",
					WorkingDir: "/workspace",
					ExposedPorts: network.PortSet{
						mustPort("80/tcp"):   {},
						mustPort("9090/tcp"): {},
					},
				},
				Host: &container.HostConfig{
					Binds: []string{hostDataPath + ":/data:ro"},
					Mounts: []mount.Mount{
						{
							Type:     mount.TypeVolume,
							Source:   "myvolume",
							Target:   "/app",
							ReadOnly: false,
						},
					},
					PortBindings: network.PortMap{
						mustPort("80/tcp"): []network.PortBinding{
							{
								HostIP:   mustAddr("0.0.0.0"),
								HostPort: "8080",
							},
						},
					},
					NetworkMode: "mynetwork",
				},
				Network: &network.NetworkingConfig{
					EndpointsConfig: map[string]*network.EndpointSettings{
						"mynetwork": {},
					},
				},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "StandardNetworkModes",
			input: ir.Container{
				Image:   "nginx",
				Network: "host",
			},
			expected: &Config{
				Image:      "nginx",
				AutoRemove: true,
				Container: &container.Config{
					Image: "nginx",
				},
				Host: &container.HostConfig{
					NetworkMode: "host",
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "ContainerNetworkReference",
			input: ir.Container{
				Image:   "nginx",
				Network: "container:myapp",
			},
			expected: &Config{
				Image:      "nginx",
				AutoRemove: true,
				Container: &container.Config{
					Image: "nginx",
				},
				Host: &container.HostConfig{
					NetworkMode: "container:myapp",
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "BindMountWithDefaultRwMode",
			input: ir.Container{
				Image:   "alpine",
				Volumes: []string{hostPath + ":/container/path"},
			},
			expected: &Config{
				Image:      "alpine",
				AutoRemove: true,
				Container: &container.Config{
					Image: "alpine",
				},
				Host: &container.HostConfig{
					Binds: []string{hostPath + ":/container/path:rw"},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "RelativeBindMount",
			input: ir.Container{
				Image:   "alpine",
				Volumes: []string{"./data:/data:ro"},
			},
			expected: func() *Config {
				// Relative paths are resolved to absolute paths
				cwd, _ := os.Getwd()
				resolvedPath := filepath.Join(cwd, "data")
				return &Config{
					Image:      "alpine",
					AutoRemove: true,
					Container: &container.Config{
						Image: "alpine",
					},
					Host: &container.HostConfig{
						Binds: []string{resolvedPath + ":/data:ro"},
					},
					Network:     &network.NetworkingConfig{},
					ExecOptions: &client.ExecCreateOptions{},
				}
			}(),
		},
		{
			name: "HomeDirectoryBindMount",
			input: ir.Container{
				Image:   "alpine",
				Volumes: []string{"~/data:/data:rw"},
			},
			expected: func() *Config {
				// Home directory paths are resolved to absolute paths
				homeDir, _ := os.UserHomeDir()
				resolvedPath := filepath.Join(homeDir, "data")
				return &Config{
					Image:      "alpine",
					AutoRemove: true,
					Container: &container.Config{
						Image: "alpine",
					},
					Host: &container.HostConfig{
						Binds: []string{resolvedPath + ":/data:rw"},
					},
					Network:     &network.NetworkingConfig{},
					ExecOptions: &client.ExecCreateOptions{},
				}
			}(),
		},
		{
			name: "PortWithIPAddress",
			input: ir.Container{
				Image: "nginx",
				Ports: []string{"127.0.0.1:8080:80/tcp"},
			},
			expected: &Config{
				Image:      "nginx",
				AutoRemove: true,
				Container: &container.Config{
					Image: "nginx",
					ExposedPorts: network.PortSet{
						mustPort("80/tcp"): {},
					},
				},
				Host: &container.HostConfig{
					PortBindings: network.PortMap{
						mustPort("80/tcp"): []network.PortBinding{
							{
								HostIP:   mustAddr("127.0.0.1"),
								HostPort: "8080",
							},
						},
					},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "MultipleHostBindingsForSameContainerPort",
			input: ir.Container{
				Image: "nginx",
				Ports: []string{"127.0.0.1:8080:80/tcp", "[::1]:8080:80/tcp", "8081:80"},
			},
			expected: &Config{
				Image:      "nginx",
				AutoRemove: true,
				Container: &container.Config{
					Image: "nginx",
					ExposedPorts: network.PortSet{
						mustPort("80/tcp"): {},
					},
				},
				Host: &container.HostConfig{
					PortBindings: network.PortMap{
						mustPort("80/tcp"): []network.PortBinding{
							{
								HostIP:   mustAddr("127.0.0.1"),
								HostPort: "8080",
							},
							{
								HostIP:   mustAddr("::1"),
								HostPort: "8080",
							},
							{
								HostIP:   mustAddr("0.0.0.0"),
								HostPort: "8081",
							},
						},
					},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "UdpPort",
			input: ir.Container{
				Image: "dns-server",
				Ports: []string{"53:53/udp"},
			},
			expected: &Config{
				Image:      "dns-server",
				AutoRemove: true,
				Container: &container.Config{
					Image: "dns-server",
					ExposedPorts: network.PortSet{
						mustPort("53/udp"): {},
					},
				},
				Host: &container.HostConfig{
					PortBindings: network.PortMap{
						mustPort("53/udp"): []network.PortBinding{
							{
								HostIP:   mustAddr("0.0.0.0"),
								HostPort: "53",
							},
						},
					},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "IPv6PortWithIPAddress",
			input: ir.Container{
				Image: "nginx",
				Ports: []string{"[::1]:8080:80"},
			},
			expected: &Config{
				Image:      "nginx",
				AutoRemove: true,
				Container: &container.Config{
					Image: "nginx",
					ExposedPorts: network.PortSet{
						mustPort("80/tcp"): {},
					},
				},
				Host: &container.HostConfig{
					PortBindings: network.PortMap{
						mustPort("80/tcp"): []network.PortBinding{
							{
								HostIP:   mustAddr("::1"),
								HostPort: "8080",
							},
						},
					},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "IPv6UdpPort",
			input: ir.Container{
				Image: "dns-server",
				Ports: []string{"[2001:db8::1]:5353:53/udp"},
			},
			expected: &Config{
				Image:      "dns-server",
				AutoRemove: true,
				Container: &container.Config{
					Image: "dns-server",
					ExposedPorts: network.PortSet{
						mustPort("53/udp"): {},
					},
				},
				Host: &container.HostConfig{
					PortBindings: network.PortMap{
						mustPort("53/udp"): []network.PortBinding{
							{
								HostIP:   mustAddr("2001:db8::1"),
								HostPort: "5353",
							},
						},
					},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			// An empty host port is valid; Docker allocates an ephemeral port.
			name: "IPv6PortWithEmptyHostPort",
			input: ir.Container{
				Image: "nginx",
				Ports: []string{"[::]::80"},
			},
			expected: &Config{
				Image:      "nginx",
				AutoRemove: true,
				Container: &container.Config{
					Image: "nginx",
					ExposedPorts: network.PortSet{
						mustPort("80/tcp"): {},
					},
				},
				Host: &container.HostConfig{
					PortBindings: network.PortMap{
						mustPort("80/tcp"): []network.PortBinding{
							{
								HostIP:   mustAddr("::"),
								HostPort: "",
							},
						},
					},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "IPv4PortWithEmptyHostPort",
			input: ir.Container{
				Image: "nginx",
				Ports: []string{"0.0.0.0::80"},
			},
			expected: &Config{
				Image:      "nginx",
				AutoRemove: true,
				Container: &container.Config{
					Image: "nginx",
					ExposedPorts: network.PortSet{
						mustPort("80/tcp"): {},
					},
				},
				Host: &container.HostConfig{
					PortBindings: network.PortMap{
						mustPort("80/tcp"): []network.PortBinding{
							{
								HostIP:   mustAddr("0.0.0.0"),
								HostPort: "",
							},
						},
					},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "EmptyHostPort",
			input: ir.Container{
				Image: "nginx",
				Ports: []string{":80"},
			},
			expected: &Config{
				Image:      "nginx",
				AutoRemove: true,
				Container: &container.Config{
					Image: "nginx",
					ExposedPorts: network.PortSet{
						mustPort("80/tcp"): {},
					},
				},
				Host: &container.HostConfig{
					PortBindings: network.PortMap{
						mustPort("80/tcp"): []network.PortBinding{
							{
								HostIP:   mustAddr("0.0.0.0"),
								HostPort: "",
							},
						},
					},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "InvalidVolumeFormatTooFewParts",
			input: ir.Container{
				Image:   "alpine",
				Volumes: []string{"/data"},
			},
			expectError: true,
			errorMsg:    "invalid volume format: /data",
		},
		{
			name: "InvalidVolumeFormatTooManyParts",
			input: ir.Container{
				Image:   "alpine",
				Volumes: []string{invalidVolumeSpec},
			},
			expectError: true,
			errorMsg:    invalidVolumeTooManyPartsError(invalidVolumeSpec),
		},
		{
			name: "InvalidVolumeMode",
			input: ir.Container{
				Image:   "alpine",
				Volumes: []string{"/data:/data:invalid"},
			},
			expectError: true,
			errorMsg:    "invalid volume format: invalid mode invalid in /data:/data:invalid",
		},
		{
			name: "InvalidPortFormatTooManyParts",
			input: ir.Container{
				Image: "nginx",
				Ports: []string{"1.2.3.4:8080:80:extra"},
			},
			expectError: true,
			errorMsg:    "invalid port format: 1.2.3.4:8080:80:extra",
		},
		{
			name: "InvalidPortProtocolDelimiter",
			input: ir.Container{
				Image: "nginx",
				Ports: []string{"80/tcp/extra"},
			},
			expectError: true,
			errorMsg:    "invalid port format: invalid protocol in 80/tcp/extra",
		},
		{
			name: "InvalidPortProtocol",
			input: ir.Container{
				Image: "nginx",
				Ports: []string{"80/invalid"},
			},
			expectError: true,
			errorMsg:    "invalid port format: invalid protocol invalid in 80/invalid",
		},
		{
			// A bare IPv6 host is ambiguous with port fields; Docker
			// requires brackets on IPv6 host IPs.
			name: "InvalidPortFormatBareIPv6",
			input: ir.Container{
				Image: "nginx",
				Ports: []string{"::1:8080:80"},
			},
			expectError: true,
			errorMsg:    "invalid port format: ::1:8080:80",
		},
		{
			name: "InvalidPortFormatUnclosedBracket",
			input: ir.Container{
				Image: "nginx",
				Ports: []string{"[::1:8080:80"},
			},
			expectError: true,
			errorMsg:    "invalid port format: [::1:8080:80",
		},
		{
			name: "SctpPortProtocol",
			input: ir.Container{
				Image: "sctp-server",
				Ports: []string{"132/sctp"},
			},
			expected: &Config{
				Image:      "sctp-server",
				AutoRemove: true,
				Container: &container.Config{
					Image: "sctp-server",
					ExposedPorts: network.PortSet{
						mustPort("132/sctp"): {},
					},
				},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "WhitespaceInPortSpecification",
			input: ir.Container{
				Image: "nginx",
				Ports: []string{" 8080:80 "},
			},
			expected: &Config{
				Image:      "nginx",
				AutoRemove: true,
				Container: &container.Config{
					Image: "nginx",
					ExposedPorts: network.PortSet{
						mustPort("80/tcp"): {},
					},
				},
				Host: &container.HostConfig{
					PortBindings: network.PortMap{
						mustPort("80/tcp"): []network.PortBinding{
							{
								HostIP:   mustAddr("0.0.0.0"),
								HostPort: "8080",
							},
						},
					},
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "EmptyNetworkUsesDefault",
			input: ir.Container{
				Image:   "nginx",
				Network: "",
			},
			expected: &Config{
				Image:      "nginx",
				AutoRemove: true,
				Container: &container.Config{
					Image: "nginx",
				},
				Host: &container.HostConfig{
					NetworkMode: "", // Empty string for default
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "BridgeNetworkMode",
			input: ir.Container{
				Image:   "nginx",
				Network: "bridge",
			},
			expected: &Config{
				Image:      "nginx",
				AutoRemove: true,
				Container: &container.Config{
					Image: "nginx",
				},
				Host: &container.HostConfig{
					NetworkMode: "bridge",
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "NoneNetworkMode",
			input: ir.Container{
				Image:   "nginx",
				Network: "none",
			},
			expected: &Config{
				Image:      "nginx",
				AutoRemove: true,
				Container: &container.Config{
					Image: "nginx",
				},
				Host: &container.HostConfig{
					NetworkMode: "none",
				},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "KeepContainerFalseSetsAutoRemoveTrue",
			input: ir.Container{
				Image:         "alpine",
				KeepContainer: false,
			},
			expected: &Config{
				Image:      "alpine",
				AutoRemove: true,
				Container: &container.Config{
					Image: "alpine",
				},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "KeepContainerTrueSetsAutoRemoveFalse",
			input: ir.Container{
				Image:         "alpine",
				KeepContainer: true,
			},
			expected: &Config{
				Image:      "alpine",
				AutoRemove: false,
				Container: &container.Config{
					Image: "alpine",
				},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "PullPolicyPropagation",
			input: ir.Container{
				Image:      "alpine",
				PullPolicy: ir.PullPolicyNever,
			},
			expected: &Config{
				Image:      "alpine",
				Pull:       ir.PullPolicyNever,
				AutoRemove: true,
				Container: &container.Config{
					Image: "alpine",
				},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "PlatformPropagation",
			input: ir.Container{
				Image:    "alpine",
				Platform: "linux/386",
			},
			expected: &Config{
				Image:      "alpine",
				Platform:   "linux/386",
				AutoRemove: true,
				Container: &container.Config{
					Image: "alpine",
				},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "ContainerNamePropagation",
			input: ir.Container{
				Name:  "my-dag-container",
				Image: "alpine",
			},
			expected: &Config{
				ContainerName: "my-dag-container",
				Image:         "alpine",
				AutoRemove:    true,
				Container: &container.Config{
					Image: "alpine",
				},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
		{
			name: "ContainerNameEmptyWhenNotSpecified",
			input: ir.Container{
				Image: "alpine",
			},
			expected: &Config{
				ContainerName: "",
				Image:         "alpine",
				AutoRemove:    true,
				Container: &container.Config{
					Image: "alpine",
				},
				Host:        &container.HostConfig{},
				Network:     &network.NetworkingConfig{},
				ExecOptions: &client.ExecCreateOptions{},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := LoadConfig("", tt.input, nil)

			if tt.expectError {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errorMsg)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected.ContainerName, result.ContainerName)
			assert.Equal(t, tt.expected.Image, result.Image)
			assert.Equal(t, tt.expected.Platform, result.Platform)
			assert.Equal(t, tt.expected.Pull, result.Pull)
			assert.Equal(t, tt.expected.AutoRemove, result.AutoRemove)

			// Compare container config
			assert.Equal(t, tt.expected.Container.Image, result.Container.Image)
			assert.Equal(t, tt.expected.Container.Env, result.Container.Env)
			assert.Equal(t, tt.expected.Container.User, result.Container.User)
			assert.Equal(t, tt.expected.Container.WorkingDir, result.Container.WorkingDir)

			// Compare exposed ports
			if tt.expected.Container.ExposedPorts != nil {
				assert.Equal(t, tt.expected.Container.ExposedPorts, result.Container.ExposedPorts)
			}

			// Compare host config
			assert.Equal(t, tt.expected.Host.Binds, result.Host.Binds)
			if tt.expected.Host.Mounts != nil {
				assert.Equal(t, tt.expected.Host.Mounts, result.Host.Mounts)
			}
			if tt.expected.Host.PortBindings != nil {
				assert.Equal(t, tt.expected.Host.PortBindings, result.Host.PortBindings)
			}
			assert.Equal(t, tt.expected.Host.NetworkMode, result.Host.NetworkMode)

			// Compare network config
			if tt.expected.Network.EndpointsConfig != nil {
				assert.Equal(t, tt.expected.Network.EndpointsConfig, result.Network.EndpointsConfig)
			}
		})
	}
}

func TestMergeEnvVars(t *testing.T) {
	tests := []struct {
		name     string
		base     []string
		override []string
		expected []string
	}{
		{
			name:     "EmptyBase",
			base:     nil,
			override: []string{"FOO=bar"},
			expected: []string{"FOO=bar"},
		},
		{
			name:     "EmptyOverride",
			base:     []string{"FOO=bar"},
			override: nil,
			expected: []string{"FOO=bar"},
		},
		{
			name:     "BothEmpty",
			base:     nil,
			override: nil,
			expected: nil,
		},
		{
			name:     "NoOverlap",
			base:     []string{"A=1", "B=2"},
			override: []string{"C=3", "D=4"},
			expected: []string{"A=1", "B=2", "C=3", "D=4"},
		},
		{
			name:     "OverrideTakesPrecedence",
			base:     []string{"SHARED=base_value", "A=1"},
			override: []string{"SHARED=override_value", "B=2"},
			expected: []string{"A=1", "B=2", "SHARED=override_value"},
		},
		{
			name:     "CompleteOverride",
			base:     []string{"X=old"},
			override: []string{"X=new"},
			expected: []string{"X=new"},
		},
		{
			name:     "ValueWithEquals",
			base:     []string{"URL=http://example.com?a=1&b=2"},
			override: []string{"OTHER=value"},
			expected: []string{"OTHER=value", "URL=http://example.com?a=1&b=2"},
		},
		{
			name:     "EmptyValue",
			base:     []string{"EMPTY="},
			override: []string{"OTHER=val"},
			expected: []string{"EMPTY=", "OTHER=val"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := mergeEnvVars(tt.base, tt.override)

			// Sort both for comparison since map iteration order is not deterministic
			if result != nil {
				sort.Strings(result)
			}
			if tt.expected != nil {
				sort.Strings(tt.expected)
			}

			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestWrapCommandWithShell(t *testing.T) {
	tests := []struct {
		name     string
		shell    []string
		cmd      []string
		expected []string
	}{
		{
			name:     "NoShell_ReturnsCommandAsIs",
			shell:    nil,
			cmd:      []string{"echo", "hello"},
			expected: []string{"echo", "hello"},
		},
		{
			name:     "EmptyShell_ReturnsCommandAsIs",
			shell:    []string{},
			cmd:      []string{"echo", "hello"},
			expected: []string{"echo", "hello"},
		},
		{
			name:     "EmptyCommand_ReturnsEmpty",
			shell:    []string{"/bin/bash", "-c"},
			cmd:      []string{},
			expected: []string{},
		},
		{
			name:     "SimpleCommand_WithFlagAlready",
			shell:    []string{"/bin/bash", "-c"},
			cmd:      []string{"echo", "hello"},
			expected: []string{"/bin/bash", "-c", "echo hello"},
		},
		{
			name:     "SimpleCommand_AutoAddsFlag",
			shell:    []string{"/bin/sh"},
			cmd:      []string{"echo", "hello"},
			expected: []string{"/bin/sh", "-c", "echo hello"},
		},
		{
			name:     "BashWithStrictFlags_AutoAddsFlag",
			shell:    []string{"/bin/bash", "-o", "errexit", "-o", "pipefail"},
			cmd:      []string{"echo", "test"},
			expected: []string{"/bin/bash", "-o", "errexit", "-o", "pipefail", "-c", "echo test"},
		},
		{
			name:     "BashWithStrictFlags_FlagAlreadyPresent",
			shell:    []string{"/bin/bash", "-o", "errexit", "-o", "pipefail", "-c"},
			cmd:      []string{"echo", "test"},
			expected: []string{"/bin/bash", "-o", "errexit", "-o", "pipefail", "-c", "echo test"},
		},
		{
			name:     "PowerShell_AutoAddsCommandFlag",
			shell:    []string{"powershell"},
			cmd:      []string{"Write-Host", "hello"},
			expected: []string{"powershell", "-Command", "Write-Host hello"},
		},
		{
			name:     "PowerShell_FlagAlreadyPresent",
			shell:    []string{"pwsh", "-NoProfile", "-Command"},
			cmd:      []string{"Write-Host", "hello"},
			expected: []string{"pwsh", "-NoProfile", "-Command", "Write-Host hello"},
		},
		{
			name:     "CmdExe_AutoAddsFlag",
			shell:    []string{"cmd.exe"},
			cmd:      []string{"echo", "hello"},
			expected: []string{"cmd.exe", "/c", "echo hello"},
		},
		{
			name:     "NixShell_AutoAddsFlag",
			shell:    []string{"nix-shell"},
			cmd:      []string{"echo", "hello"},
			expected: []string{"nix-shell", "--run", "echo hello"},
		},
		{
			name:     "CommandWithAndOperator_MultiElement",
			shell:    []string{"/bin/sh", "-c"},
			cmd:      []string{"echo", "line1", "&&", "echo", "line2"},
			expected: []string{"/bin/sh", "-c", "echo line1 && echo line2"},
		},
		{
			name:     "CommandWithAndOperator_SingleElement",
			shell:    []string{"/bin/sh", "-c"},
			cmd:      []string{"echo line1 && echo line2"},
			expected: []string{"/bin/sh", "-c", "echo line1 && echo line2"},
		},
		{
			name:     "CommandWithQuotesPreserved_SingleElement",
			shell:    []string{"/bin/sh", "-c"},
			cmd:      []string{`echo "hello world"`},
			expected: []string{"/bin/sh", "-c", `echo "hello world"`},
		},
		{
			name:     "CommandWithPipe_MultiElement",
			shell:    []string{"/bin/sh", "-c"},
			cmd:      []string{"echo", "hello", "|", "tr", "a-z", "A-Z"},
			expected: []string{"/bin/sh", "-c", "echo hello | tr a-z A-Z"},
		},
		{
			name:     "CommandWithPipe_SingleElement",
			shell:    []string{"/bin/sh", "-c"},
			cmd:      []string{"echo hello | tr a-z A-Z"},
			expected: []string{"/bin/sh", "-c", "echo hello | tr a-z A-Z"},
		},
		{
			name:     "MultipleArguments",
			shell:    []string{"/bin/bash", "-c"},
			cmd:      []string{"cat", "/etc/hosts", "/etc/resolv.conf"},
			expected: []string{"/bin/bash", "-c", "cat /etc/hosts /etc/resolv.conf"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := wrapCommandWithShell(tt.shell, tt.cmd)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestDockerClientRespectsDockerHostEnv(t *testing.T) {
	t.Setenv("DOCKER_HOST", "tcp://test-host:2375")

	cli, err := client.New(client.FromEnv)
	require.NoError(t, err)
	defer func() { require.NoError(t, cli.Close()) }()

	assert.Equal(t, "tcp://test-host:2375", cli.DaemonHost())
}

// TestDaemonClientOpts_SelectedHostIsolatedFromDockerTLSEnv guards the contract
// that a service-selected daemon host (podman's Docker-compatible socket) is
// isolated from Docker TLS environment. With a stale DOCKER_CERT_PATH, the Docker
// default path (empty host -> client.FromEnv) fails client construction loading
// certs, while the selected-host opts succeed because they do not apply
// WithTLSClientConfigFromEnv. The selected host is also driven over plain http,
// not https, and DOCKER_HOST does not override the explicit selection.
func TestDaemonClientOpts_SelectedHostIsolatedFromDockerTLSEnv(t *testing.T) {
	t.Setenv("DOCKER_CERT_PATH", filepath.Join(t.TempDir(), "missing-certs"))
	t.Setenv("DOCKER_TLS_VERIFY", "1")
	t.Setenv("DOCKER_HOST", "tcp://should-not-win:2375")

	// Docker default path inherits the (stale) TLS env and fails to construct.
	_, derr := client.New(daemonClientOpts("")...)
	require.Error(t, derr, "docker default path inherits stale DOCKER_CERT_PATH and fails")

	// Selected podman socket is isolated: construction succeeds, host is the
	// selected socket (DOCKER_HOST did not win), and the scheme is plain http.
	sockHost := "unix:///run/podman/podman.sock"
	cli, err := client.New(daemonClientOpts(sockHost)...)
	require.NoError(t, err, "selected host must not inherit Docker TLS env")
	defer func() { require.NoError(t, cli.Close()) }()
	assert.Equal(t, sockHost, cli.DaemonHost(), "explicit selection wins over DOCKER_HOST")
}

// TestClientStopAfterCloseIsNilSafe is a regression guard for the cancel/Stop
// race: a captured *Client can have Stop() called after a concurrent Close()
// has nilled the underlying SDK handle (e.g. a containerized harness.run step
// cancelled as runContainerOnce's deferred Close runs). Close and Stop serialize
// on c.mu, but serialization does not prevent the Close-then-Stop ordering, so
// Stop must tolerate a nil c.cli rather than dereferencing it.
func TestClientStopAfterCloseIsNilSafe(t *testing.T) {
	sdkCli, err := client.New(client.FromEnv)
	require.NoError(t, err)

	c := &Client{
		// AutoRemove false so Close() does not attempt a daemon ContainerRemove;
		// this test must stay daemon-free. The race we reproduce is purely the
		// nil-handle ordering, not container teardown.
		cfg:         &Config{AutoRemove: false},
		cli:         sdkCli,
		containerID: "deadbeef",
	}
	c.started.Store(true) // simulate a started container so Stop passes its guards

	// Close() nils c.cli, exactly as the runContainerOnce cleanup defer does.
	c.Close(context.Background())

	// A Stop() that captured this *Client before cleanup now runs after Close.
	// Without the nil guard this panics dereferencing c.cli; with it, it returns nil.
	require.NotPanics(t, func() {
		err := c.Stop(syscall.SIGTERM)
		assert.NoError(t, err)
	})
}

// A container that never runs ends the wait at its deadline, with an error
// that names the state the daemon last reported for it.
func TestWaitForContainerRunningTimesOut(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		inspect func(http.ResponseWriter)
		status  string
	}{
		"missing": {
			inspect: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"No such container: app"}`))
			},
			status: "not found",
		},
		"created": {
			inspect: func(w http.ResponseWriter) {
				_, _ = w.Write([]byte(`{"Id":"abc","State":{"Status":"created","Running":false}}`))
			},
			status: "created",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/containers/app/json") {
					tc.inspect(w)
					return
				}
				w.Header().Set("Api-Version", client.MaxAPIVersion)
				_, _ = w.Write([]byte("OK"))
			}))
			t.Cleanup(daemon.Close)
			cli, err := client.New(client.WithHost("tcp://" + daemon.Listener.Addr().String()))
			require.NoError(t, err)
			t.Cleanup(func() { _ = cli.Close() })

			ctx, cancel := context.WithTimeout(context.Background(), 2*defaultPollInterval)
			defer cancel()
			err = waitForContainerRunning(ctx, cli, "app")
			require.EqualError(t, err, "timed out waiting for container to be running (current status: "+tc.status+")")
		})
	}
}

// The fake daemons below run each command as cat: it prints its stdin once the
// client closes that stream. So the command's output holds the input only when
// the client sends the input and then its end.
const stdinTestInput = "prompt line 1\nprompt line 2\n"

func TestClientExec_SendsStdin(t *testing.T) {
	t.Parallel()

	var attachStdin, exited atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		switch {
		case req.Method == http.MethodGet && strings.HasSuffix(path, "/containers/ctr/json"):
			writeDockerJSON(w, `{"Id":"ctr","State":{"Running":true},"Config":{"Env":[]}}`)
		case req.Method == http.MethodPost && strings.HasSuffix(path, "/containers/ctr/exec"):
			var execConfig struct{ AttachStdin bool }
			if err := json.NewDecoder(req.Body).Decode(&execConfig); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			attachStdin.Store(execConfig.AttachStdin)
			writeDockerJSON(w, `{"Id":"main-exec"}`)
		case req.Method == http.MethodPost && strings.HasSuffix(path, "/exec/main-exec/start"):
			conn, input, err := readAttachedStdin(w, req)
			if err != nil {
				t.Errorf("read exec stdin: %v", err)
				return
			}
			defer func() { _ = conn.Close() }()
			if attachStdin.Load() {
				if err := writeStdoutFrame(conn, input); err != nil {
					t.Errorf("write exec stdout: %v", err)
				}
			}
			exited.Store(true)
		case req.Method == http.MethodGet && strings.HasSuffix(path, "/exec/main-exec/json"):
			writeDockerJSON(w, fmt.Sprintf(`{"ID":"main-exec","ContainerID":"ctr","Running":%t,"ExitCode":0}`, !exited.Load()))
		default:
			http.Error(w, "unexpected Docker API request: "+req.Method+" "+path, http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	cli := &Client{
		cfg:         &Config{Container: &container.Config{}},
		containerID: "ctr",
		cli:         newFakeDaemonSDK(t, server),
	}
	cli.started.Store(true)

	var stdout strings.Builder
	exitCode, err := runWithin(t, func() (int, error) {
		return cli.Exec(context.Background(), []string{"cat"}, []byte(stdinTestInput), &stdout, io.Discard, nativeExecOptions())
	})

	require.NoError(t, err)
	assert.Equal(t, 0, exitCode)
	assert.Equal(t, stdinTestInput, stdout.String())
}

func TestClientRun_SendsStdinToNewContainer(t *testing.T) {
	t.Parallel()

	type stdinConfig struct{ OpenStdin, StdinOnce, AttachStdin bool }
	created := make(chan stdinConfig, 1)
	var started, attachedBeforeStart atomic.Bool
	var input []byte
	exited := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		path := req.URL.Path
		switch {
		case req.Method == http.MethodPost && strings.HasSuffix(path, "/containers/create"):
			var cfg stdinConfig
			if err := json.NewDecoder(req.Body).Decode(&cfg); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			created <- cfg
			writeDockerJSON(w, `{"Id":"ctr","Warnings":[]}`)
		case req.Method == http.MethodPost && strings.HasSuffix(path, "/containers/ctr/attach"):
			defer close(exited)
			attachedBeforeStart.Store(!started.Load())
			if query := req.URL.Query(); query.Get("stdin") != "1" || query.Get("stream") != "1" {
				http.Error(w, "attach must stream stdin", http.StatusBadRequest)
				return
			}
			conn, stdin, err := readAttachedStdin(w, req)
			if err != nil {
				t.Errorf("read container stdin: %v", err)
				return
			}
			input = stdin
			_ = conn.Close()
		case req.Method == http.MethodPost && strings.HasSuffix(path, "/containers/ctr/start"):
			started.Store(true)
			w.WriteHeader(http.StatusNoContent)
		case req.Method == http.MethodGet && strings.HasSuffix(path, "/containers/ctr/logs"):
			if waitForExit(t, exited) {
				if err := writeStdoutFrame(w, input); err != nil {
					t.Errorf("write container logs: %v", err)
				}
			}
		case req.Method == http.MethodPost && strings.HasSuffix(path, "/containers/ctr/wait"):
			if waitForExit(t, exited) {
				writeDockerJSON(w, `{"StatusCode":0}`)
			}
		case req.Method == http.MethodGet && strings.HasSuffix(path, "/containers/ctr/json"):
			writeDockerJSON(w, `{"Id":"ctr","State":{"Running":false,"Status":"exited"}}`)
		default:
			http.Error(w, "unexpected Docker API request: "+req.Method+" "+path, http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	cli := &Client{
		cfg: &Config{
			Image:     "alpine",
			Pull:      ir.PullPolicyNever,
			Container: &container.Config{},
			Host:      &container.HostConfig{},
		},
		cli: newFakeDaemonSDK(t, server),
	}

	var stdout strings.Builder
	exitCode, err := runWithin(t, func() (int, error) {
		return cli.Run(context.Background(), []string{"cat"}, []byte(stdinTestInput), &stdout, io.Discard, nil)
	})

	require.NoError(t, err)
	assert.Equal(t, 0, exitCode)
	assert.Equal(t, stdinTestInput, stdout.String())
	// The daemon passes stdin only to a container created with it open, and
	// StdinOnce ends that input when the client closes its side.
	assert.Equal(t, stdinConfig{OpenStdin: true, StdinOnce: true, AttachStdin: true}, <-created)
	assert.True(t, attachedBeforeStart.Load(), "stdin must be attached before the container starts")
}

func newFakeDaemonSDK(t *testing.T, server *httptest.Server) *client.Client {
	t.Helper()

	dockerSDK, err := client.New(
		client.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")),
		client.WithScheme("http"),
		client.WithAPIVersion("1.52"),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = dockerSDK.Close() })
	return dockerSDK
}

// readAttachedStdin takes over an attach request as the daemon does and reads
// the input the client sends until it closes its write side.
func readAttachedStdin(w http.ResponseWriter, req *http.Request) (net.Conn, []byte, error) {
	// The request body carries the attach options, not the input.
	if _, err := io.Copy(io.Discard, req.Body); err != nil {
		return nil, nil, err
	}
	conn, buffered, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return nil, nil, err
	}
	_, err = io.WriteString(conn, "HTTP/1.1 101 UPGRADED\r\n"+
		"Content-Type: application/vnd.docker.multiplexed-stream\r\n"+
		"Connection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	input, err := io.ReadAll(buffered)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, input, nil
}

// writeStdoutFrame writes p as one stdout frame of a multiplexed stream.
func writeStdoutFrame(w io.Writer, p []byte) error {
	header := make([]byte, 8)
	header[0] = byte(stdcopy.Stdout)
	binary.BigEndian.PutUint32(header[4:], uint32(len(p)))
	_, err := w.Write(append(header, p...))
	return err
}

// waitForExit reports whether the fake process exited before the test ended.
// A handler must not outlive the test, or closing the server would wait on it.
func waitForExit(t *testing.T, exited <-chan struct{}) bool {
	select {
	case <-exited:
		return true
	case <-t.Context().Done():
		return false
	}
}

// runWithin runs fn and fails the test when it does not return in time, as a
// command whose stdin never ends would not.
func runWithin(t *testing.T, fn func() (int, error)) (int, error) {
	t.Helper()

	type result struct {
		exitCode int
		err      error
	}
	done := make(chan result, 1)
	go func() {
		exitCode, err := fn()
		done <- result{exitCode, err}
	}()
	select {
	case res := <-done:
		return res.exitCode, res.err
	case <-time.After(10 * time.Second):
		t.Fatal("command did not exit; its stdin never ended")
		return 0, nil
	}
}
