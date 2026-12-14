// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/harness"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	runtestutil "github.com/dagucloud/dagu/v2/internal/testutil"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// A step on a worker mounts each skill that it names from the files that the
// coordinator sends over gRPC, byte for byte, binary and large files
// included. A later mount in the attempt gets the skill as the coordinator
// holds it then (Spec 092).
func TestMountSkillsFromCoordinator(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := map[string]string{
		"SKILL.md":            "---\nname: guide\ndescription: Read the guide. Use when asked.\n---\n# Guide\n",
		"references/a.md":     "# A\n",
		"references/.gitkeep": "",
		"assets/large.bin":    strings.Repeat("\x00\xfe", 200<<10),
	}
	skillsDir := t.TempDir()
	for rel, content := range files {
		path := filepath.Join(skillsDir, "guide", filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	guide := ir.SkillEntry{Name: "guide"}

	// The attempt of worker-1 runs agent-dag, whose step review names guide.
	dag := &ir.DAG{Name: "agent-dag", Steps: []ir.Step{{
		Name: "review", AgentRun: &ir.AgentRun{Provider: "claude", CLI: &ir.AgentCLIConfig{Skills: []ir.SkillEntry{guide}}},
	}}}
	now := time.Now().UTC()
	repo := runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	attempt, err := repo.CreateAttempt(ctx, dag, now, "run-1", persis.DAGRunCreateAttemptOptions{AttemptID: "attempt-1"})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	t.Cleanup(func() { _ = attempt.Close(context.Background()) })
	attemptKey := ir.GenerateAttemptKey(dag.Name, "run-1", dag.Name, "run-1", attempt.ID())
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: dag.Name, DAGRunID: "run-1", AttemptID: attempt.ID(), AttemptKey: attemptKey, Status: ir.Running,
	}))
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: attemptKey, AttemptID: attempt.ID(), WorkerID: "worker-1",
		DAGRun: ir.DAGRunRef{Name: dag.Name, ID: "run-1"}, Root: ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		ClaimToken: "claim-1", ClaimedAt: now.UnixMilli(), LastHeartbeatAt: now.UnixMilli(),
	}))

	server := grpc.NewServer()
	coordinatorv1.RegisterCoordinatorServiceServer(server, coordinator.NewHandler(coordinator.HandlerConfig{
		DAGRunRepository: repo, DAGRunLeaseStore: leases, StaleLeaseThreshold: time.Minute, SkillsDir: skillsDir,
	}))
	grpc_health_v1.RegisterHealthServer(server, health.NewServer())
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	registry, err := coordinator.NewStaticRegistry([]string{listener.Addr().String()})
	require.NoError(t, err)
	client := coordinator.New(registry, coordinator.DefaultConfig())
	t.Cleanup(func() { _ = client.Cleanup(context.Background()) })

	source, removeSource := coordinator.NewSkillFiles(client.(coordinator.SkillFilesClient), serviceregistry.HostInfo{},
		coordinator.WorkerAttempt{WorkerID: "worker-1", AttemptKey: attemptKey, AttemptID: attempt.ID()}, "claim-1")
	defer func() { require.NoError(t, removeSource()) }()
	mountCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	agentDir, remove, err := harness.MountSkillsForTest(mountCtx, source, "agent-dag", "review", []ir.SkillEntry{guide})
	require.NoError(t, err)
	defer func() { require.NoError(t, remove()) }()
	for rel, content := range files {
		data, err := os.ReadFile(filepath.Join(agentDir, ".claude", "skills", "guide", filepath.FromSlash(rel)))
		require.NoError(t, err, rel)
		assert.Equal(t, content, string(data), rel)
	}

	require.NoError(t, os.WriteFile(filepath.Join(skillsDir, "guide", "references", "a.md"), []byte("# B\n"), 0o600))
	againDir, removeAgain, err := harness.MountSkillsForTest(mountCtx, source, "agent-dag", "review", []ir.SkillEntry{guide})
	require.NoError(t, err)
	defer func() { require.NoError(t, removeAgain()) }()
	data, err := os.ReadFile(filepath.Join(againDir, ".claude", "skills", "guide", "references", "a.md"))
	require.NoError(t, err)
	assert.Equal(t, "# B\n", string(data))
}
