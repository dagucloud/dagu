// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	secretpkg "github.com/dagucloud/dagu/v2/internal/secret"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/spec"
	runtestutil "github.com/dagucloud/dagu/v2/internal/testutil"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// A secret resolves for a run only with the worker certificate that
// accepted it. Another certificate that names the run's worker is refused,
// while a call on the peer token resolves as before (Spec 108 §Runs of a
// Certificate).
func TestResolveSecretReferenceNeedsLeaseCertificate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	enc, err := crypto.NewEncryptor("test-key-for-secrets")
	require.NoError(t, err)
	secretStore, err := store.NewSecretStore(testutil.NewMemoryBackend().Collection("secrets"), enc)
	require.NoError(t, err)
	now := time.Now().UTC()
	sec, err := secretpkg.New(secretpkg.CreateInput{
		Workspace: "payments", Ref: "prod/my-secret", ProviderType: secretpkg.ProviderDaguManaged, CreatedBy: "test",
	}, now)
	require.NoError(t, err)
	require.NoError(t, secretStore.Create(ctx, sec, &secretpkg.WriteValueInput{Value: "secret-value", CreatedBy: "test", CreatedAt: now}))

	dagRunRepository := runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	dag := &ir.DAG{
		Name:    "secret-dag",
		Labels:  ir.NewLabels([]string{"workspace=payments"}),
		Secrets: []secretref.Ref{{Name: "MY_SECRET", Ref: "prod/my-secret"}},
	}
	attempt, err := dagRunRepository.CreateAttempt(ctx, dag, now, "run-1", persis.DAGRunCreateAttemptOptions{AttemptID: "attempt-1"})
	require.NoError(t, err)
	attemptKey := ir.GenerateAttemptKey(dag.Name, "run-1", dag.Name, "run-1", attempt.ID())
	require.NoError(t, attempt.Open(ctx))
	t.Cleanup(func() { require.NoError(t, attempt.Close(context.Background())) })
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: dag.Name, DAGRunID: "run-1", AttemptID: attempt.ID(), AttemptKey: attemptKey, Status: ir.Running, Labels: dag.Labels.Strings(),
	}))
	leaseStore := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("leases"))
	require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: attemptKey, DAGRun: ir.DAGRunRef{Name: dag.Name, ID: "run-1"}, AttemptID: attempt.ID(),
		WorkerID: "worker-1", CertificateID: "cert-a", ClaimedAt: now.UnixMilli(), LastHeartbeatAt: now.UnixMilli(),
	}))

	files, err := coordinator.WritePeerInit(filepath.Join(t.TempDir(), "peer"))
	require.NoError(t, err)
	ca, err := coordinator.LoadPeerCA(files[0], files[1])
	require.NoError(t, err)
	pair, err := tls.LoadX509KeyPair(files[0], files[1])
	require.NoError(t, err)
	handler := coordinator.NewHandler(coordinator.HandlerConfig{
		SecretStore:         secretStore,
		DAGRunRepository:    dagRunRepository,
		DAGRunLeaseStore:    leaseStore,
		StaleLeaseThreshold: time.Minute,
		PeerCA:              ca,
	})
	// withCertificate is the context of a call with the worker certificate id.
	withCertificate := func(id string) context.Context {
		leaf := &x509.Certificate{Subject: pkix.Name{CommonName: id}, NotAfter: now.Add(time.Hour)}
		return peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{
			State: tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{leaf, pair.Leaf}}},
		}})
	}

	for _, tc := range []struct {
		name    string
		ctx     context.Context
		refused bool
	}{
		{name: "AcceptingCertificate", ctx: withCertificate("cert-a")},
		{name: "OtherCertificate", ctx: withCertificate("cert-b"), refused: true},
		{name: "PeerToken", ctx: ctx},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := handler.ResolveSecretReference(tc.ctx, &coordinatorv1.ResolveSecretReferenceRequest{
				Name: "MY_SECRET", Ref: "prod/my-secret", Workspace: "payments",
				WorkerId: "worker-1", AttemptKey: attemptKey, AttemptId: attempt.ID(),
			})
			if tc.refused {
				assert.Equal(t, codes.PermissionDenied, status.Code(err))
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "secret-value", resp.GetValue())
		})
	}
}

func TestResolveSecretReference(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	enc, err := crypto.NewEncryptor("test-key-for-secrets")
	require.NoError(t, err)
	secretStore, err := store.NewSecretStore(testutil.NewMemoryBackend().Collection("secrets"), enc)
	require.NoError(t, err)

	now := time.Now().UTC()
	sec, err := secretpkg.New(secretpkg.CreateInput{
		Workspace:    "payments",
		Ref:          "prod/my-secret",
		ProviderType: secretpkg.ProviderDaguManaged,
		CreatedBy:    "test",
	}, now)
	require.NoError(t, err)
	require.NoError(t, secretStore.Create(ctx, sec, &secretpkg.WriteValueInput{
		Value:     "secret-value",
		CreatedBy: "test",
		CreatedAt: now,
	}))

	dagRunRepository := runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	dagRepository := runtestutil.NewFileDAGRepository(filepath.Join(t.TempDir(), "dags"))
	require.NoError(t, dagRepository.Create(ctx, "external-child", []byte(`
name: external-child
labels:
  - workspace=payments
secrets:
  - name: MY_SECRET
    ref: prod/my-secret
steps:
  - name: child
    action: dag.run
    with:
      dag: nested-local-child

---
name: nested-local-child
labels:
  - workspace=payments
secrets:
  - name: MY_SECRET
    ref: prod/my-secret
steps:
  - name: noop
    run: "true"
`)))
	require.NoError(t, dagRepository.Create(ctx, "cycle-a", []byte(`
name: cycle-a
steps:
  - name: child
    action: dag.run
    with:
      dag: cycle-b
`)))
	require.NoError(t, dagRepository.Create(ctx, "cycle-b", []byte(`
name: cycle-b
steps:
  - name: child
    action: dag.run
    with:
      dag: cycle-a
`)))
	require.NoError(t, dagRepository.Create(ctx, "unrelated-child", []byte(`
name: unrelated-child
labels:
  - workspace=payments
secrets:
  - name: MY_SECRET
    ref: prod/my-secret
steps:
  - name: noop
    run: "true"
`)))
	leaseStore := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("leases"))
	dag := &ir.DAG{
		Name:   "registry-secret-dag",
		Labels: ir.NewLabels([]string{"workspace=payments"}),
		Secrets: []secretref.Ref{{
			Name: "MY_SECRET",
			Ref:  "prod/my-secret",
		}},
		LocalDAGs: map[string]*ir.DAG{
			"inline": {
				Name: "inline",
				Steps: []ir.Step{
					{
						Name: "external",
						SubDAG: &ir.SubDAG{
							Name: "external-child",
						},
					},
					{
						Name: "cycle",
						SubDAG: &ir.SubDAG{
							Name: "cycle-a",
						},
					},
				},
			},
		},
	}
	attempt, err := dagRunRepository.CreateAttempt(ctx, dag, now, "run-1", persis.DAGRunCreateAttemptOptions{AttemptID: "attempt-1"})
	require.NoError(t, err)
	attemptKey := ir.GenerateAttemptKey(dag.Name, "run-1", dag.Name, "run-1", attempt.ID())
	require.NoError(t, attempt.Open(ctx))
	t.Cleanup(func() {
		require.NoError(t, attempt.Close(context.Background()))
	})
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name:       dag.Name,
		DAGRunID:   "run-1",
		AttemptID:  attempt.ID(),
		AttemptKey: attemptKey,
		Status:     ir.Running,
		Labels:     dag.Labels.Strings(),
	}))
	require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey:      attemptKey,
		DAGRun:          ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		Root:            ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		AttemptID:       attempt.ID(),
		WorkerID:        "worker-1",
		ClaimedAt:       now.UnixMilli(),
		LastHeartbeatAt: now.UnixMilli(),
	}))

	handler := coordinator.NewHandler(coordinator.HandlerConfig{
		SecretStore:         secretStore,
		DAGRepository:       dagRepository,
		DAGRunRepository:    dagRunRepository,
		DAGRunLeaseStore:    leaseStore,
		StaleLeaseThreshold: time.Minute,
	})

	resp, err := handler.ResolveSecretReference(ctx, &coordinatorv1.ResolveSecretReferenceRequest{
		Name:       "MY_SECRET",
		Ref:        "prod/my-secret",
		Workspace:  "payments",
		WorkerId:   "worker-1",
		AttemptKey: attemptKey,
		AttemptId:  attempt.ID(),
	})
	require.NoError(t, err)
	assert.Equal(t, "secret-value", resp.GetValue())

	checkResp, err := handler.ResolveSecretReference(ctx, &coordinatorv1.ResolveSecretReferenceRequest{
		Name:       "MY_SECRET",
		Ref:        "prod/my-secret",
		Workspace:  "payments",
		CheckOnly:  true,
		WorkerId:   "worker-1",
		AttemptKey: attemptKey,
		AttemptId:  attempt.ID(),
	})
	require.NoError(t, err)
	assert.Empty(t, checkResp.GetValue())

	nestedResp, err := handler.ResolveSecretReference(ctx, &coordinatorv1.ResolveSecretReferenceRequest{
		Name:       "MY_SECRET",
		Ref:        "prod/my-secret",
		Workspace:  "payments",
		WorkerId:   "worker-1",
		AttemptKey: attemptKey,
		AttemptId:  attempt.ID(),
		DagName:    "external-child",
	})
	require.NoError(t, err)
	assert.Equal(t, "secret-value", nestedResp.GetValue())

	localNestedResp, err := handler.ResolveSecretReference(ctx, &coordinatorv1.ResolveSecretReferenceRequest{
		Name:       "MY_SECRET",
		Ref:        "prod/my-secret",
		Workspace:  "payments",
		WorkerId:   "worker-1",
		AttemptKey: attemptKey,
		AttemptId:  attempt.ID(),
		DagName:    "nested-local-child",
	})
	require.NoError(t, err)
	assert.Equal(t, "secret-value", localNestedResp.GetValue())

	_, err = handler.ResolveSecretReference(ctx, &coordinatorv1.ResolveSecretReferenceRequest{
		Name:       "MY_SECRET",
		Ref:        "prod/my-secret",
		Workspace:  "payments",
		WorkerId:   "worker-1",
		AttemptKey: attemptKey,
		AttemptId:  attempt.ID(),
		DagName:    "unrelated-child",
	})
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	_, err = handler.ResolveSecretReference(ctx, &coordinatorv1.ResolveSecretReferenceRequest{
		Name:       "MY_SECRET",
		Ref:        "prod/my-secret",
		Workspace:  "other",
		WorkerId:   "worker-1",
		AttemptKey: attemptKey,
		AttemptId:  attempt.ID(),
	})
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	_, err = handler.ResolveSecretReference(ctx, &coordinatorv1.ResolveSecretReferenceRequest{
		Name:       "OTHER_SECRET",
		Ref:        "prod/other-secret",
		Workspace:  "payments",
		WorkerId:   "worker-1",
		AttemptKey: attemptKey,
		AttemptId:  attempt.ID(),
	})
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	// While projects are on, the workspace the DAG names adds no layer: a
	// worker gets the project's own secret of the ref, or none.
	projectHandler := coordinator.NewHandler(coordinator.HandlerConfig{
		SecretStore:         secretStore,
		DAGRepository:       dagRepository,
		DAGRunRepository:    dagRunRepository,
		DAGRunLeaseStore:    leaseStore,
		StaleLeaseThreshold: time.Minute,
		ProjectsEnabled:     true,
	})
	request := &coordinatorv1.ResolveSecretReferenceRequest{
		Name:       "MY_SECRET",
		Ref:        "prod/my-secret",
		Workspace:  "payments",
		WorkerId:   "worker-1",
		AttemptKey: attemptKey,
		AttemptId:  attempt.ID(),
	}
	_, err = projectHandler.ResolveSecretReference(ctx, request)
	assert.Equal(t, codes.NotFound, status.Code(err))
	projectSec, err := secretpkg.New(secretpkg.CreateInput{
		Ref:          "prod/my-secret",
		ProviderType: secretpkg.ProviderDaguManaged,
		CreatedBy:    "test",
	}, now)
	require.NoError(t, err)
	require.NoError(t, secretStore.Create(ctx, projectSec, &secretpkg.WriteValueInput{
		Value:     "project-value",
		CreatedBy: "test",
		CreatedAt: now,
	}))
	resp, err = projectHandler.ResolveSecretReference(ctx, request)
	require.NoError(t, err)
	assert.Equal(t, "project-value", resp.GetValue())
	resp, err = handler.ResolveSecretReference(ctx, request)
	require.NoError(t, err)
	assert.Equal(t, "secret-value", resp.GetValue())
}

// A child that the repository serves is read with the base config of the
// run that calls it, as the worker runs it, so a secret that only the
// caller's base config declares resolves for the child.
func TestResolveSecretReferenceChildUsesCallerBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	enc, err := crypto.NewEncryptor("test-key-for-secrets")
	require.NoError(t, err)
	secretStore, err := store.NewSecretStore(testutil.NewMemoryBackend().Collection("secrets"), enc)
	require.NoError(t, err)
	now := time.Now().UTC()
	sec, err := secretpkg.New(secretpkg.CreateInput{Ref: "prod/my-secret", ProviderType: secretpkg.ProviderDaguManaged, CreatedBy: "test"}, now)
	require.NoError(t, err)
	require.NoError(t, secretStore.Create(ctx, sec, &secretpkg.WriteValueInput{Value: "secret-value", CreatedBy: "test", CreatedAt: now}))

	dagRepository := runtestutil.NewFileDAGRepository(filepath.Join(t.TempDir(), "dags"))
	require.NoError(t, dagRepository.Create(ctx, "base-child", []byte("name: base-child\nsteps:\n  - name: noop\n    run: \"true\"\n")))
	dagRunRepository := runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	dag := &ir.DAG{
		Name:           "caller",
		BaseConfigData: []byte("secrets:\n  - name: MY_SECRET\n    ref: prod/my-secret\n"),
		Steps:          []ir.Step{{Name: "child", SubDAG: &ir.SubDAG{Name: "base-child"}}},
	}
	attempt, err := dagRunRepository.CreateAttempt(ctx, dag, now, "run-1", persis.DAGRunCreateAttemptOptions{AttemptID: "attempt-1"})
	require.NoError(t, err)
	attemptKey := ir.GenerateAttemptKey(dag.Name, "run-1", dag.Name, "run-1", attempt.ID())
	require.NoError(t, attempt.Open(ctx))
	t.Cleanup(func() { require.NoError(t, attempt.Close(context.Background())) })
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: dag.Name, DAGRunID: "run-1", AttemptID: attempt.ID(), AttemptKey: attemptKey, Status: ir.Running,
	}))
	leaseStore := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("leases"))
	require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: attemptKey, DAGRun: ir.DAGRunRef{Name: dag.Name, ID: "run-1"}, AttemptID: attempt.ID(),
		WorkerID: "worker-1", ClaimedAt: now.UnixMilli(), LastHeartbeatAt: now.UnixMilli(),
	}))
	handler := coordinator.NewHandler(coordinator.HandlerConfig{
		SecretStore:         secretStore,
		DAGRepository:       dagRepository,
		DAGRunRepository:    dagRunRepository,
		DAGRunLeaseStore:    leaseStore,
		StaleLeaseThreshold: time.Minute,
	})

	resp, err := handler.ResolveSecretReference(ctx, &coordinatorv1.ResolveSecretReferenceRequest{
		Name: "MY_SECRET", Ref: "prod/my-secret",
		WorkerId: "worker-1", AttemptKey: attemptKey, AttemptId: attempt.ID(), DagName: "base-child",
	})
	require.NoError(t, err)
	assert.Equal(t, "secret-value", resp.GetValue())
}

// A worker may resolve the refs a DAG's SSH connections use, and no others:
// a password the connection never reads, because it uses a key, is denied.
func TestResolveSecretReferenceForSSHCredentials(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	enc, err := crypto.NewEncryptor("test-key-for-secrets")
	require.NoError(t, err)
	secretStore, err := store.NewSecretStore(testutil.NewMemoryBackend().Collection("secrets"), enc)
	require.NoError(t, err)
	now := time.Now().UTC()
	for ref, value := range map[string]string{
		"ssh/deploy-key":      "key-value",
		"ssh/unused-password": "password-value",
	} {
		sec, err := secretpkg.New(secretpkg.CreateInput{
			Ref:          ref,
			ProviderType: secretpkg.ProviderDaguManaged,
			CreatedBy:    "test",
		}, now)
		require.NoError(t, err)
		require.NoError(t, secretStore.Create(ctx, sec, &secretpkg.WriteValueInput{
			Value:     value,
			CreatedBy: "test",
			CreatedAt: now,
		}))
	}

	dag, err := spec.LoadYAML(ctx, []byte(`
name: ssh-secret-dag
ssh:
  host: app.example.com
  key: {secret: ssh/deploy-key}
  password: {secret: ssh/unused-password}
steps:
  - run: "true"
`))
	require.NoError(t, err)

	dagRunRepository := runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	attempt, err := dagRunRepository.CreateAttempt(ctx, dag, now, "run-1", persis.DAGRunCreateAttemptOptions{AttemptID: "attempt-1"})
	require.NoError(t, err)
	attemptKey := ir.GenerateAttemptKey(dag.Name, "run-1", dag.Name, "run-1", attempt.ID())
	require.NoError(t, attempt.Open(ctx))
	t.Cleanup(func() {
		require.NoError(t, attempt.Close(context.Background()))
	})
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name:       dag.Name,
		DAGRunID:   "run-1",
		AttemptID:  attempt.ID(),
		AttemptKey: attemptKey,
		Status:     ir.Running,
	}))
	leaseStore := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection("leases"))
	require.NoError(t, leaseStore.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey:      attemptKey,
		DAGRun:          ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		Root:            ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		AttemptID:       attempt.ID(),
		WorkerID:        "worker-1",
		ClaimedAt:       now.UnixMilli(),
		LastHeartbeatAt: now.UnixMilli(),
	}))
	handler := coordinator.NewHandler(coordinator.HandlerConfig{
		SecretStore:         secretStore,
		DAGRunRepository:    dagRunRepository,
		DAGRunLeaseStore:    leaseStore,
		StaleLeaseThreshold: time.Minute,
	})

	resolve := func(name, ref string) (*coordinatorv1.ResolveSecretReferenceResponse, error) {
		return handler.ResolveSecretReference(ctx, &coordinatorv1.ResolveSecretReferenceRequest{
			Name:       name,
			Ref:        ref,
			WorkerId:   "worker-1",
			AttemptKey: attemptKey,
			AttemptId:  attempt.ID(),
		})
	}

	resp, err := resolve("ssh.key", "ssh/deploy-key")
	require.NoError(t, err)
	assert.Equal(t, "key-value", resp.GetValue())

	_, err = resolve("ssh.password", "ssh/unused-password")
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	_, err = resolve("ssh.key", "ssh/other-key")
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}
