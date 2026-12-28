// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/test"
	specs "github.com/opencontainers/image-spec/specs-go/v1"
)

const (
	testImage       = "alpine:3"
	nginxTestImage  = "nginx:alpine"
	containerPrefix = "dagu-test"
)

type dockerExecutorTest struct {
	name            string
	dagConfig       string
	expectedOutputs map[string]any
}

func currentDockerPlatform(ctx context.Context, dockerClient *client.Client) (specs.Platform, error) {
	info, err := dockerClient.Info(ctx, client.InfoOptions{})
	if err != nil {
		return specs.Platform{}, err
	}

	return specs.Platform{
		Architecture: info.Info.Architecture,
		OS:           info.Info.OSType,
	}, nil
}

func inspectContainer(ctx context.Context, dockerClient *client.Client, containerID string) (container.InspectResponse, error) {
	result, err := dockerClient.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	if err != nil {
		return container.InspectResponse{}, err
	}
	return result.Container, nil
}

func TestDockerExecutor(t *testing.T) {
	requireDockerDaemon(t)
	requireLinuxContainerRuntime(t)

	tests := []dockerExecutorTest{
		{
			name: "BasicExecution",
			dagConfig: `
env:
  - FOO: BAR
  - ABC=XYZ
steps:
  - action: docker.run
    with:
      image: alpine:3
      auto_remove: true
      command: echo 123 abc $FOO $ABC
    output: DOCKER_EXEC_OUT1
`,
			expectedOutputs: map[string]any{
				"DOCKER_EXEC_OUT1": "123 abc BAR XYZ",
			},
		},
		{
			name: "AutoStartContainer",
			dagConfig: `
steps:
  - action: docker.run
    with:
      image: alpine:3
      auto_remove: true
      container_name: dagu-autostart
      command: echo "container started"
    output: DOCKER_EXEC_OUT1
`,
			expectedOutputs: map[string]any{
				"DOCKER_EXEC_OUT1": "container started",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			th := test.Setup(t)
			dag := th.DAG(t, tt.dagConfig)
			dag.Agent().RunSuccess(t)
			dag.AssertLatestStatus(t, ir.Succeeded)
			dag.AssertOutputs(t, tt.expectedOutputs)
		})
	}
}

type containerTest struct {
	name            string
	dagConfigFunc   func(tempDir string) string
	expectedOutputs map[string]any
	setupFunc       func(t *testing.T, tempDir string)
}

func TestDAGLevelContainer(t *testing.T) {
	requireDockerDaemon(t)
	t.Parallel()
	requireLinuxContainerRuntime(t)

	tests := []containerTest{
		{
			name: "VolumeBindMounts",
			dagConfigFunc: func(tempDir string) string {
				return fmt.Sprintf(`
container:
  image: %s
  volumes:
    - %s:/data:rw
steps:
  - run: sh -c "echo 'Hello from step 1' > /data/test.txt"
  - run: cat /data/test.txt
    depends: container_1
    output: BIND_MOUNT_OUT1
  - run: sh -c "echo 'Hello from step 3' >> /data/test.txt"
    depends: container_2
  - run: cat /data/test.txt
    depends: container_3
    output: BIND_MOUNT_OUT2
`, testImage, tempDir)
			},
			expectedOutputs: map[string]any{
				"BIND_MOUNT_OUT1": "Hello from step 1",
				"BIND_MOUNT_OUT2": "Hello from step 1\nHello from step 3",
			},
		},
		{
			name: "BasicExecution",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
env:
  - FOO: BAR
container:
  image: %s
steps:
  - run: echo 123 abc $FOO
    output: CONTAINER_BASIC_OUT1
  - run: printf '%%s' '\$HOME'
    output: DOLLAR_NO_SHELL_OUT1
`, testImage)
			},
			expectedOutputs: map[string]any{
				"CONTAINER_BASIC_OUT1": "123 abc BAR",
				"DOLLAR_NO_SHELL_OUT1": "$HOME",
			},
		},
		{
			name: "WorkingDirectory",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
container:
  image: %s
  working_dir: /tmp
steps:
  - run: pwd
    output: WORK_DIR_OUT1
`, testImage)
			},
			expectedOutputs: map[string]any{
				"WORK_DIR_OUT1": "/tmp",
			},
		},
		{
			name: "UserSpecification",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
container:
  image: %s
  user: "nobody"
steps:
  - run: whoami
    output: WITH_USER_OUT1
`, testImage)
			},
			expectedOutputs: map[string]any{
				"WITH_USER_OUT1": "nobody",
			},
		},
		{
			name: "NamedVolume",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
container:
  image: %s
  volumes:
    - test-volume:/data
steps:
  - run: sh -c "echo 'Data in named volume' > /data/volume.txt"
  - run: cat /data/volume.txt
    depends: container_1
    output: NAMED_VOL_OUT1
  - run: ls -la /data/
    depends: container_1
    output: NAMED_VOL_OUT2
`, testImage)
			},
			expectedOutputs: map[string]any{
				"NAMED_VOL_OUT1": "Data in named volume",
			},
		},
		{
			name: "RelativeBindMountsWithWorkingDirectory",
			setupFunc: func(t *testing.T, tempDir string) {
				subDir := fmt.Sprintf("%s/work", tempDir)
				if err := os.MkdirAll(subDir, 0o755); err != nil {
					t.Fatalf("failed to create subdirectory %s: %v", subDir, err)
				}

				testFile := fmt.Sprintf("%s/initial.txt", subDir)
				if err := os.WriteFile(testFile, []byte("Initial content"), 0o644); err != nil {
					t.Fatalf("failed to create test file %s: %v", testFile, err)
				}
			},
			dagConfigFunc: func(tempDir string) string {
				subDir := fmt.Sprintf("%s/work", tempDir)
				return fmt.Sprintf(`
working_dir: %s
container:
  image: %s
  volumes:
    - ./:/workspace:rw
steps:
  - run: cat /workspace/initial.txt
    output: WORK_DIR_VOL_OUT1
  - run: sh -c "echo 'New content' > /workspace/new.txt"
  - run: cat /workspace/new.txt
    depends: container_2
    output: WORK_DIR_VOL_OUT2
  - run: ls -la /workspace/
    output: WORK_DIR_VOL_OUT3
`, subDir, testImage)
			},
			expectedOutputs: map[string]any{
				"WORK_DIR_VOL_OUT1": "Initial content",
				"WORK_DIR_VOL_OUT2": "New content",
			},
		},
		{
			// Test for: https://github.com/dagucloud/dagu/issues/1589
			// The shell field wraps each command in the shell, which runs
			// operators and pipes and expands an escaped dollar sign.
			name: "ShellFieldBasic",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
container:
  image: %s
  shell: ["/bin/sh", "-c"]
steps:
  - run: echo hello shell
    output: SHELL_BASIC_OUT1
  - run: echo world
    output: SHELL_BASIC_OUT2
  - run: echo line1 && echo line2
    output: SHELL_OPERATOR_OUT1
  - run: echo hello | tr a-z A-Z
    output: SHELL_PIPE_OUT1
  - run: 'echo "\$HOME"'
    output: DOLLAR_SHELL_OUT1
`, testImage)
			},
			expectedOutputs: map[string]any{
				"SHELL_BASIC_OUT1":    "hello shell",
				"SHELL_BASIC_OUT2":    "world",
				"SHELL_OPERATOR_OUT1": "line1\nline2",
				"SHELL_PIPE_OUT1":     "HELLO",
				"DOLLAR_SHELL_OUT1":   "$HOME",
			},
		},
		{
			// The quotes of a command are for the shell. Without them, the
			// shell runs the text after a semicolon as another command.
			name: "ShellFieldKeepsQuotes",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
container:
  image: %s
  shell: ["/bin/sh"]
steps:
  - run: echo "a  b; echo c"
    output: SHELL_QUOTES_OUT
  - run:
      - echo "a  b; echo c"
      - echo 'd  e'
    output: SHELL_LIST_QUOTES_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"SHELL_QUOTES_OUT":      "a  b; echo c",
				"SHELL_LIST_QUOTES_OUT": "a  b; echo c\nd  e",
			},
		},
		{
			// Test shell field without -c flag (auto-added)
			name: "ShellFieldAutoAddsFlag",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
container:
  image: %s
  shell: ["/bin/sh"]
steps:
  - run: echo auto-flag-test
    output: SHELL_AUTO_FLAG_OUT1
`, testImage)
			},
			expectedOutputs: map[string]any{
				"SHELL_AUTO_FLAG_OUT1": "auto-flag-test",
			},
		},
		{
			// Test shell strict mode flags from issue #1589
			// Using /bin/sh with errexit flag (alpine doesn't have bash)
			name: "ShellFieldWithStrictMode",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
container:
  image: %s
  shell: ["/bin/sh", "-e", "-x", "-c"]
steps:
  - run: echo "strict mode enabled"
    output: STRICT_MODE_OUT1
`, testImage)
			},
			expectedOutputs: map[string]any{
				"STRICT_MODE_OUT1": "strict mode enabled",
			},
		},
		{
			// A harness in the shared container gets its prompt on stdin:
			// cat prints it.
			name: "HarnessStdinPrompt",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
container:
  image: %s
harnesses:
  passthrough:
    binary: cat
    prompt_mode: stdin
steps:
  - name: review
    action: harness.run
    with:
      provider: passthrough
      prompt: prompt from stdin
    output: DAG_HSP_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"DAG_HSP_OUT": "prompt from stdin",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir, err := os.MkdirTemp("", fmt.Sprintf("%s-%s-*", containerPrefix, tt.name))
			require.NoError(t, err, "failed to create temporary directory")
			t.Cleanup(func() { _ = os.RemoveAll(tempDir) })

			if tt.setupFunc != nil {
				tt.setupFunc(t, tempDir)
			}

			th := test.Setup(t)
			dag := th.DAG(t, tt.dagConfigFunc(tempDir))
			dag.Agent().RunSuccess(t)
			dag.AssertLatestStatus(t, ir.Succeeded)
			dag.AssertOutputs(t, tt.expectedOutputs)
		})
	}
}

func TestContainerPullPolicy(t *testing.T) {
	requireDockerDaemon(t)
	requireLinuxContainerRuntime(t)

	th := test.Setup(t)

	pullPolicyTestDAG := fmt.Sprintf(`
container:
  image: %s
  pull_policy: never
steps:
  - run: echo 'pull policy test'
    output: OUT1
`, testImage)

	ensureImageDAG := fmt.Sprintf(`
container:
  image: %s
steps:
  - run: "true"
`, testImage)

	// First, ensure the image exists by running with default pull policy
	ensureImageDag := th.DAG(t, ensureImageDAG)
	ensureImageDag.Agent().RunSuccess(t)

	// Now test that pull policy "never" works with the pre-existing image
	dag := th.DAG(t, pullPolicyTestDAG)
	dag.Agent().RunSuccess(t)
	dag.AssertLatestStatus(t, ir.Succeeded)
	dag.AssertOutputs(t, map[string]any{
		"OUT1": "pull policy test",
	})
}

func TestContainerStartup_Entrypoint_WithHealthyFallback(t *testing.T) {
	requireDockerDaemon(t)
	requireLinuxContainerRuntime(t)

	th := test.Setup(t)

	// Use nginx which stays up by default; most tags have no healthcheck,
	// so waitFor: healthy should fall back to running.
	dagConfig := fmt.Sprintf(`
container:
  image: %s
  startup: entrypoint
  wait_for: healthy
steps:
  - run: echo entrypoint-ok
    output: ENTRYPOINT_OK
`, nginxTestImage)

	dag := th.DAG(t, dagConfig)
	dag.Agent().RunSuccess(t)
	dag.AssertLatestStatus(t, ir.Succeeded)
	dag.AssertOutputs(t, map[string]any{
		"ENTRYPOINT_OK": "entrypoint-ok",
	})
}

func TestContainerStartup_Command_LongRunning(t *testing.T) {
	requireDockerDaemon(t)
	requireLinuxContainerRuntime(t)
	t.Parallel()

	th := test.Setup(t)

	dagConfig := fmt.Sprintf(`
container:
  image: %s
  startup: command
  command: ["sh", "-c", "while true; do sleep 3600; done"]
steps:
  - run: echo command-ok
    output: COMMAND_OK
`, testImage)

	dag := th.DAG(t, dagConfig)
	dag.Agent().RunSuccess(t)
	dag.AssertLatestStatus(t, ir.Succeeded)
	dag.AssertOutputs(t, map[string]any{
		"COMMAND_OK": "command-ok",
	})
}

func TestDockerExecutor_ExecInExistingContainer(t *testing.T) {
	parallelUnlessWindows(t)

	requireLinuxContainerRuntime(t)

	th := test.Setup(t)
	dockerClient := requireDockerClient(t)

	containerName := fmt.Sprintf("dagu-existing-%d", time.Now().UnixNano())
	containerID := createLongRunningContainer(t, th, dockerClient, containerName)
	defer removeContainer(t, th, dockerClient, containerID)

	dagConfig := fmt.Sprintf(`
steps:
  - action: docker.run
    with:
      container_name: %s
      exec:
        working_dir: /
      command: echo hello-existing
    output: EXEC_EXISTING_OUT
`, containerName)

	dag := th.DAG(t, dagConfig)
	dag.Agent().RunSuccess(t)
	dag.AssertLatestStatus(t, ir.Succeeded)
	dag.AssertOutputs(t, map[string]any{
		"EXEC_EXISTING_OUT": "hello-existing",
	})
}

func TestDockerExecutor_ErrorIncludesRecentStderr(t *testing.T) {
	requireDockerDaemon(t)
	requireLinuxContainerRuntime(t)

	th := test.Setup(t)

	dagConfig := fmt.Sprintf(`
steps:
  - action: docker.run
    with:
      image: %s
      auto_remove: true
      command: sh -c 'echo first 1>&2; echo second 1>&2; exit 7'
`, testImage)

	dag := th.DAG(t, dagConfig)
	agent := dag.Agent()

	err := agent.Run(agent.Context)
	require.Error(t, err)

	// Should contain recent stderr from docker executor
	require.Contains(t, err.Error(), "first")
	require.Contains(t, err.Error(), "second")
}

// Helper functions
func createLongRunningContainer(t *testing.T, th test.Helper, dockerClient *client.Client, containerName string) string {
	platform, err := currentDockerPlatform(th.Context, dockerClient)
	if err != nil {
		t.Fatalf("failed to get docker platform: %v", err)
	}
	pullOpts := client.ImagePullOptions{Platforms: []specs.Platform{platform}}

	// A cached image is used as-is: re-pulling it for every test counts
	// against the Docker Hub pull rate limit.
	if _, err := dockerClient.ImageInspect(th.Context, testImage); err != nil {
		// Consume the pull stream so the daemon registers the image.
		reader, err := dockerClient.ImagePull(th.Context, testImage, pullOpts)
		if err != nil {
			t.Fatalf("failed to pull image %s: %v", testImage, err)
		}
		if _, err := io.Copy(io.Discard, reader); err != nil {
			_ = reader.Close()
			t.Fatalf("failed to read pull response for %s: %v", testImage, err)
		}
		if err := reader.Close(); err != nil {
			t.Fatalf("failed to close pull response for %s: %v", testImage, err)
		}
	}

	// Create and start the container
	created, err := dockerClient.ContainerCreate(th.Context, client.ContainerCreateOptions{
		Config: &container.Config{
			Image: testImage,
			Cmd:   []string{"sh", "-c", "while true; do sleep 3600; done"},
		},
		HostConfig: &container.HostConfig{AutoRemove: true},
		Name:       containerName,
	})
	if err != nil {
		t.Fatalf("failed to create container: %v", err)
	}

	if _, err := dockerClient.ContainerStart(th.Context, created.ID, client.ContainerStartOptions{}); err != nil {
		t.Fatalf("failed to start container: %v", err)
	}

	// Wait for container to be running
	if err := waitForContainerRunning(th.Context, dockerClient, created.ID); err != nil {
		t.Fatalf("failed to wait for container to be running: %v", err)
	}

	return created.ID
}

// removeContainer kills and removes a container. A forced removal kills at
// once, where a stop would wait out its grace period: the containers here
// run a shell loop as PID 1, which ignores the stop signal.
func removeContainer(t *testing.T, th test.Helper, dockerClient *client.Client, containerID string) {
	t.Helper()
	if _, err := dockerClient.ContainerRemove(th.Context, containerID, client.ContainerRemoveOptions{Force: true}); err != nil {
		t.Logf("failed to remove container %s: %v", containerID, err)
	}
}

func waitForContainerRunning(ctx context.Context, dockerClient *client.Client, containerID string) error {
	const (
		timeout      = 30 * time.Second
		pollInterval = 100 * time.Millisecond
	)

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		inspect, err := inspectContainer(ctx, dockerClient, containerID)
		if err != nil {
			return fmt.Errorf("failed to inspect container %s: %w", containerID, err)
		}
		if inspect.State.Running {
			return nil
		}
		select {
		case <-time.After(pollInterval):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fmt.Errorf("timeout waiting for container %s to be running", containerID)
}

// TestStepLevelContainer tests the new step-level container syntax
// which allows specifying a container field directly on a step instead of
// using the executor syntax.
func TestStepLevelContainer(t *testing.T) {
	requireDockerDaemon(t)
	t.Parallel()
	requireLinuxContainerRuntime(t)

	tests := []containerTest{
		{
			name: "BasicStepContainer",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
steps:
  - name: run-in-container
    container:
      image: %s
    run: echo "hello from step container"
    output: STEP_CONTAINER_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"STEP_CONTAINER_OUT": "hello from step container",
			},
		},
		{
			name: "StepContainerWithWorkingDir",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
steps:
  - name: check-workdir
    container:
      image: %s
      working_dir: /tmp
    run: pwd
    output: STEP_WORKDIR_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"STEP_WORKDIR_OUT": "/tmp",
			},
		},
		{
			name: "StepContainerWithEnv",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
steps:
  - name: check-env
    container:
      image: %s
      env:
        - MY_VAR=hello_world
    run: sh -c "echo $MY_VAR"
    output: STEP_ENV_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"STEP_ENV_OUT": "hello_world",
			},
		},
		{
			name: "StepContainerWithVolume",
			dagConfigFunc: func(tempDir string) string {
				return fmt.Sprintf(`
type: graph
steps:
  - name: write-file
    container:
      image: %s
      volumes:
        - %s:/data
    run: sh -c "echo 'step volume test' > /data/step_test.txt"
  - name: read-file
    container:
      image: %s
      volumes:
        - %s:/data
    run: cat /data/step_test.txt
    output: STEP_VOL_OUT
    depends:
      - write-file
`, testImage, tempDir, testImage, tempDir)
			},
			expectedOutputs: map[string]any{
				"STEP_VOL_OUT": "step volume test",
			},
		},
		{
			name: "MultipleStepsWithDifferentContainers",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
steps:
  - name: alpine-step
    container:
      image: %s
    run: cat /etc/alpine-release
    output: ALPINE_VERSION
  - name: busybox-step
    container:
      image: busybox:latest
    run: echo "busybox step"
    output: BUSYBOX_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"BUSYBOX_OUT": "busybox step",
			},
		},
		{
			name: "StepContainerOverridesDAGContainer",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
# DAG-level container - steps without container field use this
container:
  image: busybox:latest

steps:
  - name: use-dag-container
    run: echo "in DAG container"
    output: DAG_CONTAINER_OUT
  - name: use-step-container
    container:
      image: %s
    run: cat /etc/alpine-release
    output: STEP_CONTAINER_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"DAG_CONTAINER_OUT": "in DAG container",
			},
		},
		{
			name: "StepContainerWithUser",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
steps:
  - name: check-user
    container:
      image: %s
      user: "nobody"
    run: whoami
    output: STEP_USER_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"STEP_USER_OUT": "nobody",
			},
		},
		{
			name: "StepContainerWithPullPolicy",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
steps:
  - name: pull-never
    container:
      image: %s
      pull_policy: never
    run: echo "pull never ok"
    output: PULL_NEVER_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"PULL_NEVER_OUT": "pull never ok",
			},
		},
		{
			name: "StepEnvMergedIntoContainer",
			dagConfigFunc: func(_ string) string {
				// Test that step.env is merged with container.env
				// container.env takes precedence for shared keys
				// Use printenv to show actual environment in container
				// Note: SEMIC_ prefix is an abbreviation of the test name (StepEnvMergedIntoContainerEnv)
				// to avoid environment variable collisions between tests
				return fmt.Sprintf(`
steps:
  - name: check-merged-env
    env:
      - SEMIC_STEP_VAR=from_step
      - SEMIC_SHARED_VAR=step_value
    container:
      image: %s
      env:
        - SEMIC_CONTAINER_VAR=from_container
        - SEMIC_SHARED_VAR=container_value
    run: printenv SEMIC_SHARED_VAR
    output: SEMIC_MERGED_ENV_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				// SEMIC_SHARED_VAR should be container_value (container.env takes precedence)
				"SEMIC_MERGED_ENV_OUT": "container_value",
			},
		},
		{
			name: "StepEnvOnlyPassedToContainer",
			dagConfigFunc: func(_ string) string {
				// Test that step.env is passed to container even without container.env
				return fmt.Sprintf(`
steps:
  - name: step-env-only
    env:
      - MY_STEP_VAR=hello_from_step
    container:
      image: %s
    run: printenv MY_STEP_VAR
    output: STEP_ENV_ONLY_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"STEP_ENV_ONLY_OUT": "hello_from_step",
			},
		},
		{
			// Regression test for: https://github.com/dagucloud/dagu/issues/1565
			// When container.command is specified without a top-level command,
			// the container.command should be executed and output should be captured.
			name: "ContainerCommandWithOutput",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
steps:
  - name: step1
    container:
      image: %s
      command:
        - echo
        - '{"name": "Alice", "age": 30}'
    output: CONTAINER_CMD_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"CONTAINER_CMD_OUT": `{"name": "Alice", "age": 30}`,
			},
		},
		{
			// Regression test for: https://github.com/dagucloud/dagu/issues/1709
			// Step-level container with shell field should execute commands
			// through the shell, just like DAG-level container does.
			// Uses arithmetic expansion which requires shell interpretation.
			name: "StepContainerShellBasic",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
steps:
  - name: shell-basic
    container:
      image: %s
      shell: ["/bin/sh", "-c"]
    run: echo $((1 + 2))
    output: STEP_SHELL_BASIC_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"STEP_SHELL_BASIC_OUT": "3",
			},
		},
		{
			// Regression test for: https://github.com/dagucloud/dagu/issues/1709
			// Step-level container with shell field should support pipe operators.
			// Without shell wrapping, the pipe character is passed as a literal
			// argument to echo instead of being interpreted as a pipe.
			name: "StepContainerShellWithPipe",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
steps:
  - name: shell-pipe
    container:
      image: %s
      shell: ["/bin/sh", "-c"]
    run: echo hello | tr a-z A-Z
    output: STEP_SHELL_PIPE_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"STEP_SHELL_PIPE_OUT": "HELLO",
			},
		},
		{
			// Each command of a list reaches the shell with its quotes, as a
			// single command does.
			name: "StepContainerShellListKeepsQuotes",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
steps:
  - name: shell-list-quotes
    container:
      image: %s
      shell: ["/bin/sh"]
    run:
      - echo "a  b; echo c"
      - echo 'd  e'
    output: STEP_SHELL_LIST_QUOTES_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"STEP_SHELL_LIST_QUOTES_OUT": "a  b; echo c\nd  e",
			},
		},
		{
			// Regression test for: https://github.com/dagucloud/dagu/issues/1709
			// Step-level container with shell field should support && operators.
			// Without shell wrapping, && is passed as a literal argument.
			name: "StepContainerShellWithOperators",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
steps:
  - name: shell-operators
    container:
      image: %s
      shell: ["/bin/sh", "-c"]
    run: echo line1 && echo line2
    output: STEP_SHELL_OPERATOR_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"STEP_SHELL_OPERATOR_OUT": "line1\nline2",
			},
		},
		{
			// Regression test for: https://github.com/dagucloud/dagu/issues/1709
			// Step-level container with shell field should support environment
			// variable expansion via the shell.
			name: "StepContainerShellVariableExpansion",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
steps:
  - name: shell-env-var
    container:
      image: %s
      shell: ["/bin/sh", "-c"]
      env:
        - TEST_SHELL_VAR=expanded_value
    run: echo $TEST_SHELL_VAR
    output: STEP_SHELL_ENVVAR_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"STEP_SHELL_ENVVAR_OUT": "expanded_value",
			},
		},
		{
			// Regression test: DAG-level env vars must be resolvable in container.env
			name: "DAGEnvInContainerEnv",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
env:
  - CDEIC_DAG_VAR: dag_env_value
steps:
  - name: check-dag-env
    container:
      image: %s
      env:
        - CDEIC_RESULT: ${CDEIC_DAG_VAR}
    run: printenv CDEIC_RESULT
    output: CDEIC_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"CDEIC_OUT": "dag_env_value",
			},
		},
		{
			// Regression test: DAG-level params must be resolvable in container.env
			name: "DAGParamInContainerEnv",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
params:
  - CDPIC_PARAM: param_value
steps:
  - name: check-dag-param
    container:
      image: %s
      env:
        - CDPIC_RESULT: ${CDPIC_PARAM}
    run: printenv CDPIC_RESULT
    output: CDPIC_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"CDPIC_OUT": "param_value",
			},
		},
		{
			// Regression test: step env referencing DAG env must resolve when merged into container
			name: "StepEnvWithDAGRefMergedIntoContainer",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
env:
  - SEWDR_BASE: base_value
steps:
  - name: check-merged
    env:
      - SEWDR_STEP: ${SEWDR_BASE}
    container:
      image: %s
    run: printenv SEWDR_STEP
    output: SEWDR_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"SEWDR_OUT": "base_value",
			},
		},
		{
			// Regression test: container env entries can reference earlier entries
			// in the same block (sequential evaluation).
			name: "ContainerEnvToEnvReference",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
steps:
  - name: check-env-ref
    container:
      image: %s
      env:
        - CETR_FIRST: first_val
        - CETR_SECOND: ${CETR_FIRST}_extended
    run: printenv CETR_SECOND
    output: CETR_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"CETR_OUT": "first_val_extended",
			},
		},
		{
			// A harness in a step container gets its prompt on stdin: cat
			// prints it.
			name: "HarnessStdinPrompt",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
harnesses:
  passthrough:
    binary: cat
    prompt_mode: stdin
steps:
  - name: review
    action: harness.run
    container:
      image: %s
    with:
      provider: passthrough
      prompt: prompt from stdin
    output: HSP_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"HSP_OUT": "prompt from stdin",
			},
		},
		{
			// The prompt "-" makes the harness run `cat -`, which prints with.stdin.
			name: "HarnessWithStdin",
			dagConfigFunc: func(_ string) string {
				return fmt.Sprintf(`
harnesses:
  stdin_reader:
    binary: cat
    prompt_mode: arg
steps:
  - name: review
    action: harness.run
    container:
      image: %s
    with:
      provider: stdin_reader
      prompt: "-"
      stdin: input from with.stdin
    output: HWS_OUT
`, testImage)
			},
			expectedOutputs: map[string]any{
				"HWS_OUT": "input from with.stdin",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir, err := os.MkdirTemp("", fmt.Sprintf("%s-step-%s-*", containerPrefix, tt.name))
			require.NoError(t, err, "failed to create temporary directory")
			t.Cleanup(func() { _ = os.RemoveAll(tempDir) })

			if tt.setupFunc != nil {
				tt.setupFunc(t, tempDir)
			}

			th := test.Setup(t)
			dag := th.DAG(t, tt.dagConfigFunc(tempDir))
			dag.Agent().RunSuccess(t)
			dag.AssertLatestStatus(t, ir.Succeeded)
			dag.AssertOutputs(t, tt.expectedOutputs)
		})
	}
}

// TestContainerExecMode tests the new exec mode syntax for executing
// commands in existing running containers.
func TestContainerExecMode(t *testing.T) {
	requireLinuxContainerRuntime(t)

	t.Parallel()

	th := test.Setup(t)
	dockerClient := requireDockerClient(t)

	// Create a long-running container for exec tests
	containerName := fmt.Sprintf("dagu-exec-mode-%d", time.Now().UnixNano())
	containerID := createLongRunningContainer(t, th, dockerClient, containerName)
	defer removeContainer(t, th, dockerClient, containerID)

	tests := []struct {
		name            string
		dagConfig       string
		expectedOutputs map[string]any
	}{
		{
			name: "StringForm_DAGLevel",
			dagConfig: fmt.Sprintf(`
container: %s
steps:
  - run: echo "hello from string form"
    output: STRING_FORM_OUT
`, containerName),
			expectedOutputs: map[string]any{
				"STRING_FORM_OUT": "hello from string form",
			},
		},
		{
			name: "StringForm_StepLevel",
			dagConfig: fmt.Sprintf(`
steps:
  - name: exec-string
    container: %s
    run: echo "step string form"
    output: STEP_STRING_OUT
`, containerName),
			expectedOutputs: map[string]any{
				"STEP_STRING_OUT": "step string form",
			},
		},
		{
			name: "ObjectExecForm_DAGLevel",
			dagConfig: fmt.Sprintf(`
container:
  exec: %s
steps:
  - run: echo "hello from exec form"
    output: EXEC_FORM_OUT
`, containerName),
			expectedOutputs: map[string]any{
				"EXEC_FORM_OUT": "hello from exec form",
			},
		},
		{
			name: "ObjectExecForm_StepLevel",
			dagConfig: fmt.Sprintf(`
steps:
  - name: step-exec
    container:
      exec: %s
      user: root
    run: whoami
    output: STEP_EXEC_OUT
`, containerName),
			expectedOutputs: map[string]any{
				"STEP_EXEC_OUT": "root",
			},
		},
		{
			name: "MultipleCommands_ExecMode",
			dagConfig: fmt.Sprintf(`
container:
  exec: %s
steps:
  - run: echo "first command"
    output: MULTI_OUT_1
  - run: echo "second command"
    output: MULTI_OUT_2
`, containerName),
			expectedOutputs: map[string]any{
				"MULTI_OUT_1": "first command",
				"MULTI_OUT_2": "second command",
			},
		},
		{
			name: "ExecMode_WithAllOverrides",
			dagConfig: fmt.Sprintf(`
container:
  exec: %s
  user: root
  working_dir: /tmp
  env:
    - CUSTOM_VAR=test123
steps:
  - run: sh -c "echo user=$(whoami) dir=$(pwd) var=$CUSTOM_VAR"
    output: ALL_OVERRIDES_OUT
`, containerName),
			expectedOutputs: map[string]any{
				"ALL_OVERRIDES_OUT": "user=root dir=/tmp var=test123",
			},
		},
		{
			// Test for: https://github.com/dagucloud/dagu/issues/1589
			// Shell field should work in exec mode
			name: "ShellField_ExecMode",
			dagConfig: fmt.Sprintf(`
container:
  exec: %s
  shell: ["/bin/sh", "-c"]
steps:
  - run: echo "shell in exec mode"
    output: EXEC_SHELL_OUT1
  - run: echo "second command"
    output: EXEC_SHELL_OUT2
`, containerName),
			expectedOutputs: map[string]any{
				"EXEC_SHELL_OUT1": "shell in exec mode",
				"EXEC_SHELL_OUT2": "second command",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			th := test.Setup(t)
			dag := th.DAG(t, tt.dagConfig)
			dag.Agent().RunSuccess(t)
			dag.AssertLatestStatus(t, ir.Succeeded)
			dag.AssertOutputs(t, tt.expectedOutputs)
		})
	}
}

// TestContainerCustomHealthcheck verifies that custom healthcheck configuration
// is passed to Docker and waitFor: healthy waits for the container to become
// healthy (not just running). Uses a file creation delay to prove actual waiting.
func TestContainerCustomHealthcheck(t *testing.T) {
	requireDockerDaemon(t)
	requireLinuxContainerRuntime(t)
	t.Parallel()

	th := test.Setup(t)

	dagConfig := fmt.Sprintf(`
container:
  image: %s
  startup: command
  command: ["sh", "-c", "sleep 2 && touch /tmp/ready && while true; do sleep 3600; done"]
  healthcheck:
    test: ["CMD", "test", "-f", "/tmp/ready"]
    interval: 1s
    timeout: 5s
    start_period: 5s
    retries: 10
  wait_for: healthy
steps:
  - run: echo "container is healthy"
    output: HEALTHCHECK_OUT
`, testImage)

	dag := th.DAG(t, dagConfig)
	dag.Agent().RunSuccess(t)
	dag.AssertLatestStatus(t, ir.Succeeded)
	dag.AssertOutputs(t, map[string]any{
		"HEALTHCHECK_OUT": "container is healthy",
	})
}

// TestContainerCustomHealthcheck_StepLevel tests custom healthcheck at step level.
func TestContainerCustomHealthcheck_StepLevel(t *testing.T) {
	requireDockerDaemon(t)
	requireLinuxContainerRuntime(t)
	t.Parallel()

	th := test.Setup(t)

	dagConfig := fmt.Sprintf(`
steps:
  - name: step-with-healthcheck
    container:
      image: %s
      startup: command
      command: ["sh", "-c", "sleep 1 && touch /tmp/step_ready && while true; do sleep 3600; done"]
      healthcheck:
        test: ["CMD-SHELL", "test -f /tmp/step_ready"]
        interval: 500ms
        timeout: 3s
        start_period: 3s
        retries: 10
      wait_for: healthy
    run: echo "step container healthy"
    output: STEP_HEALTHCHECK_OUT
`, testImage)

	dag := th.DAG(t, dagConfig)
	dag.Agent().RunSuccess(t)
	dag.AssertLatestStatus(t, ir.Succeeded)
	dag.AssertOutputs(t, map[string]any{
		"STEP_HEALTHCHECK_OUT": "step container healthy",
	})
}

// TestContainerExecVariableExpansion tests that environment variables are expanded in container names.
func TestContainerExecVariableExpansion(t *testing.T) {
	requireLinuxContainerRuntime(t)

	t.Parallel()

	th := test.Setup(t)
	dockerClient := requireDockerClient(t)

	// Create a long-running container for exec tests
	containerName := fmt.Sprintf("dagu-exec-var-%d", time.Now().UnixNano())
	containerID := createLongRunningContainer(t, th, dockerClient, containerName)
	defer removeContainer(t, th, dockerClient, containerID)

	// Test string form with variable expansion
	t.Run("StringFormWithVariable", func(t *testing.T) {
		th := test.Setup(t)
		dagConfig := fmt.Sprintf(`
env:
  - EXEC_CONTAINER_NAME: %s
container: ${EXEC_CONTAINER_NAME}
steps:
  - run: echo "variable expansion works"
    output: VAR_OUT
`, containerName)

		dag := th.DAG(t, dagConfig)
		dag.Agent().RunSuccess(t)
		dag.AssertLatestStatus(t, ir.Succeeded)
		dag.AssertOutputs(t, map[string]any{
			"VAR_OUT": "variable expansion works",
		})
	})

	// Test object exec form with variable expansion
	t.Run("ObjectExecFormWithVariable", func(t *testing.T) {
		th := test.Setup(t)
		dagConfig := fmt.Sprintf(`
env:
  - EXEC_CONTAINER_NAME: %s
container:
  exec: ${EXEC_CONTAINER_NAME}
steps:
  - run: echo "object form variable expansion"
    output: OBJ_VAR_OUT
`, containerName)

		dag := th.DAG(t, dagConfig)
		dag.Agent().RunSuccess(t)
		dag.AssertLatestStatus(t, ir.Succeeded)
		dag.AssertOutputs(t, map[string]any{
			"OBJ_VAR_OUT": "object form variable expansion",
		})
	})

	// Test step-level container with variable expansion
	t.Run("StepLevelWithVariable", func(t *testing.T) {
		th := test.Setup(t)
		dagConfig := fmt.Sprintf(`
env:
  - STEP_CONTAINER: %s
steps:
  - name: step-var
    container: ${STEP_CONTAINER}
    run: echo "step level variable"
    output: STEP_VAR_OUT
`, containerName)

		dag := th.DAG(t, dagConfig)
		dag.Agent().RunSuccess(t)
		dag.AssertLatestStatus(t, ir.Succeeded)
		dag.AssertOutputs(t, map[string]any{
			"STEP_VAR_OUT": "step level variable",
		})
	})
}

// A program in a container publishes outputs through DAGU_OUTPUT_FILE, as one
// on the host does, while its logs hold anything (Spec 037).
func TestContainerStepOutputs(t *testing.T) {
	requireDockerDaemon(t)
	t.Parallel()
	requireLinuxContainerRuntime(t)

	tests := []struct {
		name      string
		dagConfig string
	}{
		{
			name: "NewContainer",
			dagConfig: `
steps:
  - id: build
    action: docker.run
    with:
      image: alpine:3
      auto_remove: true
      command: sh -c 'echo "version=log"; echo version=1.2.3 > "$DAGU_OUTPUT_FILE"'
    outputs:
      - name: version
  - id: deploy
    run: echo "${steps.build.outputs.version}"
    output: OUT
`,
		},
		{
			name: "ReadOnlyRootFilesystem",
			dagConfig: `
steps:
  - id: build
    action: docker.run
    with:
      image: alpine:3
      auto_remove: true
      host:
        ReadonlyRootfs: true
      command: sh -c 'echo version=1.2.3 > "$DAGU_OUTPUT_FILE"'
    outputs:
      - name: version
  - id: deploy
    run: echo "${steps.build.outputs.version}"
    output: OUT
`,
		},
		{
			// The second command appends to what the first wrote.
			name: "NonRootUserWithCommands",
			dagConfig: `
steps:
  - id: build
    container:
      image: alpine:3
      user: "1000:1000"
      shell: ["/bin/sh"]
    run:
      - printf 'version=' >> "$DAGU_OUTPUT_FILE"
      - echo 1.2.3 >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: version
  - id: deploy
    run: echo "${steps.build.outputs.version}"
    output: OUT
`,
		},
		{
			// Both steps run in the container of the DAG at the same time.
			name: "ParallelStepsInDAGContainer",
			dagConfig: `
type: graph
container:
  image: alpine:3
  user: "1000:1000"
steps:
  - id: major
    run: sh -c 'sleep 1; echo value=1 > "$DAGU_OUTPUT_FILE"'
    outputs:
      - name: value
  - id: minor
    run: sh -c 'sleep 1; echo value=2.3 > "$DAGU_OUTPUT_FILE"'
    outputs:
      - name: value
  - id: deploy
    run: echo "${steps.major.outputs.value}.${steps.minor.outputs.value}"
    output: OUT
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			th := test.Setup(t)
			dag := th.DAG(t, tt.dagConfig)
			dag.Agent().RunSuccess(t)
			dag.AssertOutputs(t, map[string]any{"OUT": "1.2.3"})
		})
	}
}

// A container that runs on after the step keeps no output file of it.
func TestContainerStepOutputs_ExistingContainer(t *testing.T) {
	parallelUnlessWindows(t)
	requireLinuxContainerRuntime(t)

	th := test.Setup(t)
	dockerClient := requireDockerClient(t)
	containerName := fmt.Sprintf("dagu-outputs-%d", time.Now().UnixNano())
	containerID := createLongRunningContainer(t, th, dockerClient, containerName)
	defer removeContainer(t, th, dockerClient, containerID)

	dag := th.DAG(t, fmt.Sprintf(`
steps:
  - id: build
    action: docker.run
    with:
      container_name: %s
      exec:
        user: "1000"
      command: sh -c 'echo version=1.2.3 > "$DAGU_OUTPUT_FILE"'
    outputs:
      - name: version
  - id: deploy
    run: echo "${steps.build.outputs.version}"
    output: OUT
`, containerName))
	dag.Agent().RunSuccess(t)
	dag.AssertOutputs(t, map[string]any{"OUT": "1.2.3"})

	files, err := dockerClient.CopyFromContainer(th.Context, containerID, client.CopyFromContainerOptions{SourcePath: "/__dagu_output"})
	require.NoError(t, err)
	defer func() { _ = files.Content.Close() }()
	archive := tar.NewReader(files.Content)
	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		require.NotEqual(t, byte(tar.TypeReg), header.Typeflag, "left %s in the container", header.Name)
	}
}
