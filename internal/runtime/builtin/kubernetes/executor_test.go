// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package kubernetes

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

type stubJobClient struct {
	createJob              func(ctx context.Context, stepName string, command []string) error
	waitForPod             func(ctx context.Context) (string, error)
	streamLogs             func(ctx context.Context, podName string, stdout io.Writer) error
	waitForPodTermination  func(ctx context.Context, podName string) error
	getStepResult          func(ctx context.Context, podName string) (stepResult, error)
	getSucceededStepResult func(ctx context.Context) (stepResult, error)
	waitForCompletion      func(ctx context.Context) error
	deleteJob              func(ctx context.Context) error
	jobName                string
}

func (s *stubJobClient) CreateJob(ctx context.Context, stepName string, command []string) error {
	if s.createJob != nil {
		return s.createJob(ctx, stepName, command)
	}
	return nil
}

func (s *stubJobClient) WaitForPod(ctx context.Context) (string, error) {
	if s.waitForPod != nil {
		return s.waitForPod(ctx)
	}
	return "pod-1", nil
}

func (s *stubJobClient) StreamLogs(ctx context.Context, podName string, stdout io.Writer) error {
	if s.streamLogs != nil {
		return s.streamLogs(ctx, podName, stdout)
	}
	return nil
}

func (s *stubJobClient) WaitForPodTermination(ctx context.Context, podName string) error {
	if s.waitForPodTermination != nil {
		return s.waitForPodTermination(ctx, podName)
	}
	return nil
}

func (s *stubJobClient) GetStepResult(ctx context.Context, podName string) (stepResult, error) {
	if s.getStepResult != nil {
		return s.getStepResult(ctx, podName)
	}
	return stepResult{podSucceeded: true}, nil
}

func (s *stubJobClient) GetSucceededStepResult(ctx context.Context) (stepResult, error) {
	if s.getSucceededStepResult != nil {
		return s.getSucceededStepResult(ctx)
	}
	return stepResult{podSucceeded: true}, nil
}

func (s *stubJobClient) WaitForCompletion(ctx context.Context) error {
	if s.waitForCompletion != nil {
		return s.waitForCompletion(ctx)
	}
	return nil
}

func (s *stubJobClient) DeleteJob(ctx context.Context) error {
	if s.deleteJob != nil {
		return s.deleteJob(ctx)
	}
	return nil
}

func (s *stubJobClient) GetJobName() string {
	return s.jobName
}

func TestKubernetesExecutorRunCancellationUsesBackgroundCleanupContext(t *testing.T) {
	originalFactory := newJobClient
	t.Cleanup(func() {
		newJobClient = originalFactory
	})

	waitStarted := make(chan struct{})
	deleteCalled := make(chan struct{})
	var (
		deleteCtxErr      error
		deleteHasDeadline bool
	)

	client := &stubJobClient{
		jobName: "job-1",
		waitForPodTermination: func(ctx context.Context, _ string) error {
			close(waitStarted)
			<-ctx.Done()
			return ctx.Err()
		},
		deleteJob: func(ctx context.Context) error {
			deleteCtxErr = ctx.Err()
			_, deleteHasDeadline = ctx.Deadline()
			close(deleteCalled)
			return nil
		},
	}
	newJobClient = func(_ *Config) (jobClient, error) {
		return client, nil
	}

	exec, err := newKubernetes(context.Background(), ir.Step{
		Name: "run-in-k8s",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "kubernetes",
			Config: map[string]any{
				"image": "busybox",
			},
		},
	})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- exec.Run(ctx)
	}()

	<-waitStarted
	cancel()

	require.ErrorIs(t, <-done, context.Canceled)
	<-deleteCalled
	assert.NoError(t, deleteCtxErr)
	assert.True(t, deleteHasDeadline)
}

func TestKubernetesExecutorKillUsesBackgroundCleanupContext(t *testing.T) {
	deleteCalled := false
	var (
		deleteCtxErr      error
		deleteHasDeadline bool
		cancelCalled      bool
	)

	exec := &kubernetesExecutor{
		cfg: &Config{
			CleanupPolicy: cleanupPolicyKeep,
		},
		client: &stubJobClient{
			jobName: "job-1",
			deleteJob: func(ctx context.Context) error {
				deleteCalled = true
				deleteCtxErr = ctx.Err()
				_, deleteHasDeadline = ctx.Deadline()
				return nil
			},
		},
		cancel: func() {
			cancelCalled = true
		},
	}

	require.NoError(t, exec.Kill(os.Interrupt))
	assert.True(t, cancelCalled)
	assert.True(t, deleteCalled)
	assert.NoError(t, deleteCtxErr)
	assert.True(t, deleteHasDeadline)
}

func TestKubernetesExecutorWaitForCompletionContextCancellationForcesCleanup(t *testing.T) {
	originalFactory := newJobClient
	t.Cleanup(func() {
		newJobClient = originalFactory
	})

	deleteCalled := make(chan struct{})
	var deleteCtxErr error
	client := &stubJobClient{
		jobName: "job-1",
		waitForCompletion: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
		deleteJob: func(ctx context.Context) error {
			deleteCtxErr = ctx.Err()
			close(deleteCalled)
			return nil
		},
	}
	newJobClient = func(_ *Config) (jobClient, error) {
		return client, nil
	}

	exec, err := newKubernetes(context.Background(), ir.Step{
		Name: "run-in-k8s",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "kubernetes",
			Config: map[string]any{
				"image": "busybox",
			},
		},
	})
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err = exec.Run(ctx)
	require.ErrorIs(t, err, context.Canceled)
	<-deleteCalled
	assert.NoError(t, deleteCtxErr)
}

func TestKubernetesExecutorValidateStepRequiresConfig(t *testing.T) {
	err := validateStep(ir.Step{
		ExecutorConfig: ir.ExecutorConfig{
			Type: "kubernetes",
		},
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "field 'with.image': image is required")
	assert.NotContains(t, err.Error(), "executor")
}

func TestKubernetesExecutorWaitForCompletionReturnsJobFailure(t *testing.T) {
	originalFactory := newJobClient
	t.Cleanup(func() {
		newJobClient = originalFactory
	})

	client := &stubJobClient{
		jobName: "job-1",
		waitForCompletion: func(context.Context) error {
			return errors.New("job failed: exit 1")
		},
	}
	newJobClient = func(_ *Config) (jobClient, error) {
		return client, nil
	}

	exec, err := newKubernetes(context.Background(), ir.Step{
		Name: "run-in-k8s",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "kubernetes",
			Config: map[string]any{
				"image":          "busybox",
				"cleanup_policy": cleanupPolicyKeep,
			},
		},
	})
	require.NoError(t, err)

	err = exec.Run(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "job failed: exit 1")
}

func TestKubernetesExecutorPodSchedulingFailureRespectsCleanupPolicy(t *testing.T) {
	tests := []struct {
		name          string
		cleanupPolicy string
		wantDelete    bool
	}{
		{name: "DeletePolicy", cleanupPolicy: cleanupPolicyDelete, wantDelete: true},
		{name: "KeepPolicy", cleanupPolicy: cleanupPolicyKeep, wantDelete: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			originalFactory := newJobClient
			t.Cleanup(func() {
				newJobClient = originalFactory
			})

			deleteCalled := false
			client := &stubJobClient{
				jobName: "job-1",
				waitForPod: func(context.Context) (string, error) {
					return "", errors.New("unschedulable")
				},
				deleteJob: func(context.Context) error {
					deleteCalled = true
					return nil
				},
			}
			newJobClient = func(_ *Config) (jobClient, error) {
				return client, nil
			}

			exec, err := newKubernetes(context.Background(), ir.Step{
				Name: "run-in-k8s",
				ExecutorConfig: ir.ExecutorConfig{
					Type: "kubernetes",
					Config: map[string]any{
						"image":          "busybox",
						"cleanup_policy": tt.cleanupPolicy,
					},
				},
			})
			require.NoError(t, err)

			err = exec.Run(context.Background())
			require.Error(t, err)
			assert.Contains(t, err.Error(), "pod scheduling failed")
			assert.Equal(t, tt.wantDelete, deleteCalled)
		})
	}
}

// A relative with.kubeconfig names a file under the step working directory.
// An empty value keeps default discovery.
func TestNewKubernetesKubeconfigPath(t *testing.T) {
	workDir := t.TempDir()
	kubeconfigPath := filepath.Join(workDir, "kube", "config")
	require.NoError(t, os.MkdirAll(filepath.Dir(kubeconfigPath), 0o750))

	apiCfg := clientcmdapi.NewConfig()
	apiCfg.Clusters["test-cluster"] = &clientcmdapi.Cluster{Server: "https://k8s.example.com:6443"}
	apiCfg.Contexts["test-ctx"] = &clientcmdapi.Context{Cluster: "test-cluster"}
	apiCfg.CurrentContext = "test-ctx"
	require.NoError(t, clientcmd.WriteToFile(*apiCfg, kubeconfigPath))

	dag := &ir.DAG{Name: "k8s-test", WorkingDir: workDir, WorkingDirExplicit: true}

	tests := []struct {
		name       string
		kubeconfig string
		want       string
	}{
		{"Relative", filepath.Join("kube", "config"), kubeconfigPath},
		{"Absolute", kubeconfigPath, kubeconfigPath},
		{"Empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			step := ir.Step{
				Name: "run-in-k8s",
				ExecutorConfig: ir.ExecutorConfig{
					Type:   "kubernetes",
					Config: map[string]any{"image": "busybox", "kubeconfig": tt.kubeconfig},
				},
			}
			ctx := runtime.NewContext(context.Background(), dag, "run-1", "")
			ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))

			exec, err := newKubernetes(ctx, step)
			require.NoError(t, err)
			cfg := exec.(*kubernetesExecutor).cfg
			assert.Equal(t, tt.want, cfg.Kubeconfig)
			if tt.want == "" {
				return
			}

			restCfg, err := buildRESTConfig(cfg)
			require.NoError(t, err)
			assert.Equal(t, "https://k8s.example.com:6443", restCfg.Host)
		})
	}
}

func TestKubernetesExecutorKillBeforeRun(t *testing.T) {
	originalFactory := newJobClient
	t.Cleanup(func() {
		newJobClient = originalFactory
	})

	jobCreated := false
	newJobClient = func(_ *Config) (jobClient, error) {
		return &stubJobClient{
			jobName: "job-1",
			createJob: func(context.Context, string, []string) error {
				jobCreated = true
				return nil
			},
		}, nil
	}

	exec, err := newKubernetes(context.Background(), ir.Step{
		Name: "run-in-k8s",
		ExecutorConfig: ir.ExecutorConfig{
			Type:   "kubernetes",
			Config: map[string]any{"image": "busybox"},
		},
	})
	require.NoError(t, err)

	require.NoError(t, exec.Kill(os.Interrupt))
	require.ErrorIs(t, exec.Run(context.Background()), context.Canceled)
	assert.False(t, jobCreated)
}

// The output file of the step on the host gets what the program wrote in the
// Pod that completed the Job, which after a retry is not the Pod whose logs
// the step shows. Dagu lists the Pods only after a retry.
func TestKubernetesExecutorCopiesOutputFile(t *testing.T) {
	const output = "version=1.2.3\n"
	completed := stepResult{podSucceeded: true, output: output, outputLimit: 4096}
	failed := stepResult{exitCode: 1, output: "version=0\n"}
	podGone := func() (stepResult, error) {
		return stepResult{}, errors.New("the pod that completed the job no longer exists")
	}
	declared := []ir.StepOutputDeclaration{{Name: "version"}}

	tests := []struct {
		name     string
		outputs  []ir.StepOutputDeclaration
		followed stepResult
		// succeeded lists the Pods. Nil means that the step must not list them.
		succeeded func() (stepResult, error)
		wantFile  string
		wantErr   string
	}{
		{name: "FollowedPod", followed: completed, wantFile: output},
		{
			name:      "RetriedPod",
			followed:  failed,
			succeeded: func() (stepResult, error) { return completed, nil },
			wantFile:  output,
		},
		{
			name:     "SizeLimit",
			followed: stepResult{podSucceeded: true, output: strings.Repeat("x", 3072), outputLimit: 3072},
			wantErr:  "3072 bytes or more",
		},
		{name: "PodGoneWithOutputs", outputs: declared, followed: failed, succeeded: podGone, wantErr: "cannot read DAGU_OUTPUT_FILE"},
		{name: "PodGoneWithoutOutputs", followed: failed, succeeded: podGone},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			originalFactory := newJobClient
			t.Cleanup(func() {
				newJobClient = originalFactory
			})
			newJobClient = func(_ *Config) (jobClient, error) {
				return &stubJobClient{
					jobName: "job-1",
					getStepResult: func(context.Context, string) (stepResult, error) {
						return tt.followed, nil
					},
					getSucceededStepResult: func(context.Context) (stepResult, error) {
						require.NotNil(t, tt.succeeded, "the step listed the Pods, though the followed Pod succeeded")
						return tt.succeeded()
					},
				}, nil
			}

			step := ir.Step{
				Name:    "build",
				Outputs: tt.outputs,
				ExecutorConfig: ir.ExecutorConfig{
					Type:   "kubernetes",
					Config: map[string]any{"image": "busybox"},
				},
			}
			outputFile := filepath.Join(t.TempDir(), "build.output")
			require.NoError(t, os.WriteFile(outputFile, nil, 0o600))
			ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "k8s-test"}, "run-1", "")
			env := runtime.NewEnv(ctx, step)
			env.OutputFile = outputFile
			ctx = runtime.WithEnv(ctx, env)

			exec, err := newKubernetes(ctx, step)
			require.NoError(t, err)
			err = exec.Run(ctx)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			got, err := os.ReadFile(outputFile)
			require.NoError(t, err)
			assert.Equal(t, tt.wantFile, string(got))
		})
	}
}
