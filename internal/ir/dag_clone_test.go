// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDAGCloneDeepCopiesKubernetesConfig(t *testing.T) {
	t.Parallel()

	original := &DAG{
		Kubernetes: KubernetesConfig{
			"namespace": "batch",
			"resources": map[string]any{
				"requests": map[string]any{
					"cpu": "100m",
				},
			},
			"volume_mounts": []any{
				map[string]any{
					"name":       "shared",
					"mount_path": "/shared",
				},
			},
		},
	}

	cloned := original.Clone()
	require.NotNil(t, cloned)
	require.NotNil(t, cloned.Kubernetes)

	cloned.Kubernetes["namespace"] = "jobs"
	resources := cloned.Kubernetes["resources"].(map[string]any)
	requests := resources["requests"].(map[string]any)
	requests["cpu"] = "250m"
	mounts := cloned.Kubernetes["volume_mounts"].([]any)
	mounts[0].(map[string]any)["mount_path"] = "/tmp/shared"

	assert.Equal(t, "batch", original.Kubernetes["namespace"])
	assert.Equal(t, "100m", original.Kubernetes["resources"].(map[string]any)["requests"].(map[string]any)["cpu"])
	assert.Equal(t, "/shared", original.Kubernetes["volume_mounts"].([]any)[0].(map[string]any)["mount_path"])
}

func TestDAGCloneDeepCopiesRegistryAuths(t *testing.T) {
	t.Parallel()

	original := &DAG{RegistryAuths: map[string]*AuthConfig{"ghcr.io": {Username: "puller"}}}
	cloned := original.Clone()
	cloned.RegistryAuths["ghcr.io"].Username = "other"
	cloned.RegistryAuths["docker.io"] = &AuthConfig{}

	assert.Equal(t, map[string]*AuthConfig{"ghcr.io": {Username: "puller"}}, original.RegistryAuths)
}

func TestDAGCloneDeepCopiesSSH(t *testing.T) {
	t.Parallel()

	original := &DAG{SSH: &SSHConfig{
		Host:      "app",
		ShellArgs: []string{"-e"},
		Bastion:   &BastionConfig{Host: "jump"},
	}}

	cloned := original.Clone()
	cloned.SSH.Host = "other"
	cloned.SSH.ShellArgs[0] = "-x"
	cloned.SSH.Bastion.Host = "other-jump"

	assert.Equal(t, "app", original.SSH.Host)
	assert.Equal(t, []string{"-e"}, original.SSH.ShellArgs)
	assert.Equal(t, "jump", original.SSH.Bastion.Host)
}
