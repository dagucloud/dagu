// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"context"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

func requireDockerDaemon(t *testing.T) {
	t.Helper()

	dockerClient := newDockerClientOrSkip(t)
	defer func() { _ = dockerClient.Close() }()
}

func requireDockerClient(t *testing.T) *client.Client {
	t.Helper()

	dockerClient := newDockerClientOrSkip(t)
	t.Cleanup(func() { _ = dockerClient.Close() })
	return dockerClient
}

func newDockerClientOrSkip(t *testing.T) *client.Client {
	t.Helper()

	dockerClient, err := client.New(client.FromEnv)
	if err != nil {
		t.Skipf("Skipping Docker-backed integration test: failed to create docker client: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if _, err := dockerClient.Info(ctx, client.InfoOptions{}); err != nil {
		_ = dockerClient.Close()
		t.Skipf("Skipping Docker-backed integration test: docker daemon unavailable: %v", err)
	}
	return dockerClient
}
