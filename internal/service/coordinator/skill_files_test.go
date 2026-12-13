// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/skill"
	runtestutil "github.com/dagucloud/dagu/v2/internal/testutil"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// guideSkill is a skill with every kind of file: a nested reference, an
// empty .gitkeep, and binary assets, one of them larger than one message.
var guideSkill = map[string]string{
	"SKILL.md":             "---\nname: guide\ndescription: Read the guide. Use when asked.\n---\n# Guide\n",
	"references/deep/a.md": "# A\n",
	"references/.gitkeep":  "",
	"assets/logo.bin":      "\x00\x01\x02\xff",
	"assets/large.bin":     strings.Repeat("\x00\xfe", 100<<10),
	"scripts/run.sh":       "echo hi\n",
}

// skillRun is an attempt that worker-1 runs of agent-dag, served by a
// coordinator over gRPC with a skills directory that holds guide, tone and
// secret. Its agent.run step review names guide, its step plain names no
// skill, and the step review of its local DAG child names tone. No step
// names secret. The attempt was dispatched with the claim token claim-1.
type skillRun struct {
	client    coordinator.SkillFilesClient
	run       coordinator.WorkerAttempt
	skillsDir string
	guide     ir.SkillEntry
	tone      ir.SkillEntry
	secret    ir.SkillEntry
}

// skillRunOptions change the run of a test.
type skillRunOptions struct {
	project   dispatch.ProjectScope
	runStatus ir.Status
	// guide replaces the files of guide.
	guide map[string]string
}

func newSkillRun(t *testing.T, opts skillRunOptions) *skillRun {
	t.Helper()
	ctx := context.Background()
	skillsDir := t.TempDir()
	guideFiles := guideSkill
	if opts.guide != nil {
		guideFiles = opts.guide
	}
	guide := writeSkill(t, skillsDir, "guide", guideFiles)
	tone := writeSkill(t, skillsDir, "tone", map[string]string{"SKILL.md": "---\nname: tone\ndescription: How to talk.\n---\nBe kind.\n"})
	secret := writeSkill(t, skillsDir, "secret", map[string]string{"SKILL.md": "---\nname: secret\ndescription: Not for this run.\n---\nHidden.\n"})

	agentStep := func(name string, skills ...ir.SkillEntry) ir.Step {
		return ir.Step{Name: name, AgentRun: &ir.AgentRun{Provider: "claude", CLI: &ir.AgentCLIConfig{Skills: skills}}}
	}
	dag := &ir.DAG{
		Name:      "agent-dag",
		Steps:     []ir.Step{agentStep("review", guide), agentStep("plain")},
		LocalDAGs: map[string]*ir.DAG{"child": {Name: "child", Steps: []ir.Step{agentStep("review", tone)}}},
	}
	now := time.Now().UTC()
	repo := runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	attempt, err := repo.CreateAttempt(ctx, dag, now, "run-1", persis.DAGRunCreateAttemptOptions{AttemptID: "attempt-1"})
	require.NoError(t, err)
	attemptKey := ir.GenerateAttemptKey(dag.Name, "run-1", dag.Name, "run-1", attempt.ID())
	require.NoError(t, attempt.Open(ctx))
	t.Cleanup(func() { _ = attempt.Close(context.Background()) })
	runStatus := ir.Running
	if opts.runStatus != ir.NotStarted {
		runStatus = opts.runStatus
	}
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: dag.Name, DAGRunID: "run-1", AttemptID: attempt.ID(), AttemptKey: attemptKey, Status: runStatus,
		Nodes: []*ir.Node{{Step: dag.Steps[0], Status: ir.NodeRunning}},
	}))
	leases := store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: attemptKey, AttemptID: attempt.ID(), WorkerID: "worker-1",
		DAGRun:     ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		Root:       ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		ClaimToken: "claim-1", Project: opts.project,
		ClaimedAt: now.UnixMilli(), LastHeartbeatAt: now.UnixMilli(),
	}))
	handler := coordinator.NewHandler(coordinator.HandlerConfig{
		DAGRunRepository:    repo,
		DAGRunLeaseStore:    leases,
		StaleLeaseThreshold: time.Minute,
		SkillsDir:           skillsDir,
	})
	return &skillRun{
		client:    serveCoordinator(t, handler),
		run:       coordinator.WorkerAttempt{WorkerID: "worker-1", AttemptKey: attemptKey, AttemptID: attempt.ID()},
		skillsDir: skillsDir,
		guide:     guide, tone: tone, secret: secret,
	}
}

// serveCoordinator serves service over gRPC and returns a client of it.
func serveCoordinator(t *testing.T, service coordinatorv1.CoordinatorServiceServer) coordinator.SkillFilesClient {
	t.Helper()
	server, addr := startMockServer(t, service)
	t.Cleanup(server.Stop)
	host, port := parseHostPort(addr)
	member := serviceregistry.HostInfo{ID: "coord-1", Host: host, Port: port, Status: serviceregistry.ServiceStatusActive}
	client := coordinator.New(&mockServiceMonitor{members: []serviceregistry.HostInfo{member}}, coordinator.DefaultConfig())
	t.Cleanup(func() { _ = client.Cleanup(context.Background()) })
	return client.(coordinator.SkillFilesClient)
}

// writeSkill writes the folder skillsDir/<name> of files and returns the
// entry of its version.
func writeSkill(t *testing.T, skillsDir, name string, files map[string]string) ir.SkillEntry {
	t.Helper()
	folder := filepath.Join(skillsDir, name)
	for rel, content := range files {
		path := filepath.Join(folder, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	sk, err := skill.Read(folder)
	require.NoError(t, err)
	return ir.SkillEntry{Name: name, Hash: sk.Hash}
}

// readSkill reads the files of entry from files, as the step stepName of
// dagName.
func readSkill(t *testing.T, files runctx.SkillFiles, dagName, stepName string, entry ir.SkillEntry) (map[string]string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	got := map[string]string{}
	err := files.ReadSkill(ctx, dagName, stepName, entry, func(rel string, size int64, content io.Reader) error {
		data, err := io.ReadAll(content)
		if err != nil {
			return err
		}
		assert.Len(t, data, int(size), rel)
		got[rel] = string(data)
		return nil
	})
	return got, err
}

// A step on a worker gets every file of the version of a skill that it
// names, with its original bytes, also a step of a child DAG that the
// attempt's DAG names (Spec 092).
func TestFetchSkillFiles(t *testing.T) {
	t.Parallel()
	r := newSkillRun(t, skillRunOptions{})
	files := coordinator.NewSkillFiles(r.client, serviceregistry.HostInfo{}, r.run, "claim-1")

	got, err := readSkill(t, files, "agent-dag", "review", r.guide)
	require.NoError(t, err)
	assert.Equal(t, guideSkill, got)

	got, err = readSkill(t, files, "child", "review", r.tone)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"SKILL.md": "---\nname: tone\ndescription: How to talk.\n---\nBe kind.\n"}, got)
}

// The coordinator serves a skill only to the worker that holds the fresh
// lease of the attempt and proves its dispatch, for a live step that names
// that version of the skill, and only a valid skill that still has that
// version. A refusal sends no file.
func TestFetchSkillFilesRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		opts  skillRunOptions
		claim string
		run   func(*coordinator.WorkerAttempt)
		dag   string
		step  string
		entry func(*skillRun) ir.SkillEntry
		// change alters the skills directory after the run took its skills.
		change func(t *testing.T, r *skillRun)
		want   string
	}{
		"claim token": {claim: "claim-2", want: "skill files access denied"},
		"worker": {
			run:  func(run *coordinator.WorkerAttempt) { run.WorkerID = "worker-2" },
			want: "skill files access denied",
		},
		"skill of the project that no step names": {
			entry: func(r *skillRun) ir.SkillEntry { return r.secret },
			want:  `the step "review" of the DAG "agent-dag" does not name the version`,
		},
		"other version": {
			entry: func(r *skillRun) ir.SkillEntry { return ir.SkillEntry{Name: "guide", Hash: strings.Repeat("0", 64)} },
			want:  "does not name the version",
		},
		"step without the skill": {step: "plain", want: `the step "plain" of the DAG "agent-dag" does not name`},
		"skill of a child step": {
			entry: func(r *skillRun) ir.SkillEntry { return r.tone },
			want:  `the step "review" of the DAG "agent-dag" does not name`,
		},
		"DAG that the attempt does not name": {dag: "other", want: "skill files access denied"},
		"final attempt": {
			opts: skillRunOptions{runStatus: ir.Succeeded},
			want: "the attempt has the final status",
		},
		"project": {
			opts: skillRunOptions{project: dispatch.ProjectScope{ID: "p1"}},
			want: "skills are not supported yet on workers for runs of a project other than the default one",
		},
		"changed on the coordinator": {
			change: func(t *testing.T, r *skillRun) {
				require.NoError(t, os.WriteFile(filepath.Join(r.skillsDir, "guide", "assets", "logo.bin"), []byte("new"), 0o600))
			},
			want: `skill "guide" changed after the run took version`,
		},
		"removed on the coordinator": {
			change: func(t *testing.T, r *skillRun) { require.NoError(t, os.RemoveAll(filepath.Join(r.skillsDir, "guide"))) },
			want:   `skill "guide" no longer exists in the skills directory`,
		},
		// A file above the limit of a file makes the skill invalid, whatever
		// version a DAG names.
		"file above the limit": {
			opts: skillRunOptions{guide: map[string]string{
				"SKILL.md":       guideSkill["SKILL.md"],
				"assets/big.bin": strings.Repeat("x", skill.MaxFileBytes+1),
			}},
			want: `skill "guide" is refused because it no longer follows the Agent Skills format: rules file-too-large`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newSkillRun(t, tc.opts)
			if tc.change != nil {
				tc.change(t, r)
			}
			run, claim, dag, step, entry := r.run, "claim-1", "agent-dag", "review", r.guide
			if tc.run != nil {
				tc.run(&run)
			}
			if tc.claim != "" {
				claim = tc.claim
			}
			if tc.dag != "" {
				dag = tc.dag
			}
			if tc.step != "" {
				step = tc.step
			}
			if tc.entry != nil {
				entry = tc.entry(r)
			}
			got, err := readSkill(t, coordinator.NewSkillFiles(r.client, serviceregistry.HostInfo{}, run, claim), dag, step, entry)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Contains(t, err.Error(), `skill "`+entry.Name+`"`, "the error names the skill")
			assert.Empty(t, got, "a refusal sends no file")
		})
	}
}

// A coordinator without the call refuses the files at once with a clear
// error, so the mount fails rather than waits.
func TestFetchSkillFilesOlderCoordinator(t *testing.T) {
	t.Parallel()
	client := serveCoordinator(t, &coordinatorv1.UnimplementedCoordinatorServiceServer{})
	files := coordinator.NewSkillFiles(client, serviceregistry.HostInfo{}, coordinator.WorkerAttempt{WorkerID: "worker-1"}, "claim-1")
	_, err := readSkill(t, files, "agent-dag", "review", ir.SkillEntry{Name: "guide", Hash: "h1"})
	require.Error(t, err)
	assert.Equal(t, `skill "guide": the coordinator cannot send the files of a skill to a worker; upgrade the coordinator`, err.Error())
}

// chunkServer sends chunks for each request of skill files, then ends the
// stream with end.
type chunkServer struct {
	coordinatorv1.UnimplementedCoordinatorServiceServer
	chunks []*coordinatorv1.SkillFileChunk
	end    error
}

func (s *chunkServer) FetchSkillFiles(_ *coordinatorv1.FetchSkillFilesRequest, stream coordinatorv1.CoordinatorService_FetchSkillFilesServer) error {
	for _, chunk := range s.chunks {
		if err := stream.Send(chunk); err != nil {
			return err
		}
	}
	return s.end
}

// A stream whose chunks do not frame each file by its size fails the read
// of the skill, as does a stream that breaks.
func TestFetchSkillFilesBrokenStream(t *testing.T) {
	t.Parallel()
	file := func(path string, size int64, data string) *coordinatorv1.SkillFileChunk {
		return &coordinatorv1.SkillFileChunk{Path: path, Size: size, Data: []byte(data)}
	}
	more := func(data string) *coordinatorv1.SkillFileChunk {
		return &coordinatorv1.SkillFileChunk{Data: []byte(data)}
	}
	for name, tc := range map[string]struct {
		chunks []*coordinatorv1.SkillFileChunk
		end    error
		want   string
	}{
		"content before a path":     {chunks: []*coordinatorv1.SkillFileChunk{more("abc")}, want: "before its path"},
		"end inside a file":         {chunks: []*coordinatorv1.SkillFileChunk{file("SKILL.md", 10, "abc")}, want: "ended the file before its size"},
		"next file inside a file":   {chunks: []*coordinatorv1.SkillFileChunk{file("SKILL.md", 10, "abc"), file("scripts/a.sh", 1, "x")}, want: "ended the file before its size"},
		"empty chunk inside a file": {chunks: []*coordinatorv1.SkillFileChunk{file("SKILL.md", 10, "abc"), more("")}, want: "ended the file before its size"},
		"first chunk too long":      {chunks: []*coordinatorv1.SkillFileChunk{file("SKILL.md", 2, "abc")}, want: "more of the file than its size"},
		"later chunk too long":      {chunks: []*coordinatorv1.SkillFileChunk{file("SKILL.md", 4, "abc"), more("de")}, want: "more of the file than its size"},
		"broken stream": {
			chunks: []*coordinatorv1.SkillFileChunk{file("SKILL.md", 10, "abc")},
			end:    status.Error(codes.Unavailable, "the coordinator stops"),
			want:   "the coordinator stops",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := serveCoordinator(t, &chunkServer{chunks: tc.chunks, end: tc.end})
			files := coordinator.NewSkillFiles(client, serviceregistry.HostInfo{}, coordinator.WorkerAttempt{WorkerID: "worker-1"}, "claim-1")
			_, err := readSkill(t, files, "agent-dag", "review", ir.SkillEntry{Name: "guide", Hash: "h1"})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}
