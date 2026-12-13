// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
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
// skill, its step twin names guide while its exit handler, also named twin,
// names none, its step retried with two retries names guide, and the step
// review of its local DAG child names tone. No step names secret. The attempt was dispatched with the claim token
// claim-1.
type skillRun struct {
	handler   *coordinator.Handler
	attempt   dagrun.Attempt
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
	// leases wraps the lease store of the coordinator.
	leases func(dispatch.DAGRunLeaseStore) dispatch.DAGRunLeaseStore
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
	retried := agentStep("retried", guide)
	retried.RetryPolicy = ir.RetryPolicy{Limit: 2}
	dag := &ir.DAG{
		Name:      "agent-dag",
		Steps:     []ir.Step{agentStep("review", guide), agentStep("plain"), agentStep("twin", guide), retried},
		HandlerOn: ir.HandlerOn{Exit: new(agentStep("twin"))},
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
	var leases dispatch.DAGRunLeaseStore = store.NewDAGRunLeaseStore(testutil.NewMemoryBackend().Collection(persis.CollectionDAGRunLeases))
	require.NoError(t, leases.Upsert(ctx, dispatch.DAGRunLease{
		AttemptKey: attemptKey, AttemptID: attempt.ID(), WorkerID: "worker-1",
		DAGRun:     ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		Root:       ir.DAGRunRef{Name: dag.Name, ID: "run-1"},
		ClaimToken: "claim-1", Project: opts.project,
		ClaimedAt: now.UnixMilli(), LastHeartbeatAt: now.UnixMilli(),
	}))
	if opts.leases != nil {
		leases = opts.leases(leases)
	}
	handler := coordinator.NewHandler(coordinator.HandlerConfig{
		DAGRunRepository:    repo,
		DAGRunLeaseStore:    leases,
		StaleLeaseThreshold: time.Minute,
		SkillsDir:           skillsDir,
	})
	return &skillRun{
		handler:   handler,
		attempt:   attempt,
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
// names, with its original bytes (Spec 092).
func TestFetchSkillFiles(t *testing.T) {
	t.Parallel()
	r := newSkillRun(t, skillRunOptions{})
	files := coordinator.NewSkillFiles(r.client, serviceregistry.HostInfo{}, r.run, "claim-1")

	got, err := readSkill(t, files, "agent-dag", "review", r.guide)
	require.NoError(t, err)
	assert.Equal(t, guideSkill, got)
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
			entry: func(*skillRun) ir.SkillEntry { return ir.SkillEntry{Name: "guide", Hash: strings.Repeat("0", 64)} },
			want:  "does not name the version",
		},
		"step without the skill": {step: "plain", want: `the step "plain" of the DAG "agent-dag" does not name`},
		"skill of a child step": {
			entry: func(r *skillRun) ir.SkillEntry { return r.tone },
			want:  `the step "review" of the DAG "agent-dag" does not name`,
		},
		// The status of the attempt does not tell whether a step of a child
		// DAG in the worker's process is live.
		"step of a child DAG": {
			dag:   "child",
			entry: func(r *skillRun) ir.SkillEntry { return r.tone },
			want:  `only a step of the DAG "agent-dag" of the attempt gets skill files`,
		},
		"DAG that the attempt does not name": {dag: "other", want: "only a step of the DAG"},
		// A request names a step by its name, so each step of that name must
		// name the skill.
		"same-named step without the skill": {step: "twin", want: `the step "twin" of the DAG "agent-dag" does not name`},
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

// A step gets each skill once for each execution that its retry and repeat
// policies allow, whatever counts the worker reports.
func TestFetchSkillFilesBudget(t *testing.T) {
	t.Parallel()
	r := newSkillRun(t, skillRunOptions{})
	files := coordinator.NewSkillFiles(r.client, serviceregistry.HostInfo{}, r.run, "claim-1")
	fetch := func(step string) error {
		_, err := readSkill(t, files, "agent-dag", step, r.guide)
		return err
	}
	require.NoError(t, fetch("review"))
	assert.ErrorContains(t, fetch("review"), `the step "review" got the skill "guide" 1 times`)

	// A status that the worker reports does not raise the count.
	runStatus, err := r.attempt.ReadStatusUncached(context.Background())
	require.NoError(t, err)
	runStatus.Nodes[0].RetryCount = 5
	require.NoError(t, r.attempt.Write(context.Background(), *runStatus))
	assert.ErrorContains(t, fetch("review"), "1 times")

	for range 3 {
		require.NoError(t, fetch("retried"))
	}
	assert.ErrorContains(t, fetch("retried"), `the step "retried" got the skill "guide" 3 times`)
}

// revocableLeases finds no lease once revoked is set, or after its first
// left reads when left is above zero.
type revocableLeases struct {
	dispatch.DAGRunLeaseStore
	revoked atomic.Bool
	left    int32
	reads   atomic.Int32
}

func (s *revocableLeases) Get(ctx context.Context, attemptKey string) (*dispatch.DAGRunLease, error) {
	if s.revoked.Load() || (s.left > 0 && s.reads.Add(1) > s.left) {
		return nil, dispatch.ErrDAGRunLeaseNotFound
	}
	return s.DAGRunLeaseStore.Get(ctx, attemptKey)
}

// blockedStream is a stream whose receiver reads nothing: each send blocks
// until the test ends. sent closes at the first send.
type blockedStream struct {
	grpc.ServerStream
	ctx     context.Context
	sent    chan struct{}
	once    sync.Once
	release chan struct{}
}

func (s *blockedStream) Context() context.Context { return s.ctx }

func (s *blockedStream) Send(*coordinatorv1.SkillFileChunk) error {
	s.once.Do(func() { close(s.sent) })
	<-s.release
	return io.EOF
}

// A transfer checks the lease of the attempt again before its first chunk,
// and at each interval while a receiver that reads nothing blocks a send. A
// lease that has ended ends the transfer.
func TestFetchSkillFilesLeaseEnds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// left is how many reads find the lease; 0 finds it until revoked.
		left int32
		// revoke ends the lease once the first send blocks.
		revoke bool
	}{
		"before the first chunk":  {left: 1},
		"while a send is blocked": {revoke: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			leases := &revocableLeases{left: tc.left}
			r := newSkillRun(t, skillRunOptions{leases: func(store dispatch.DAGRunLeaseStore) dispatch.DAGRunLeaseStore {
				leases.DAGRunLeaseStore = store
				return leases
			}})
			coordinator.SetRelayRecheckIntervalForTest(r.handler, 10*time.Millisecond)
			ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
			defer cancel()
			stream := &blockedStream{ctx: ctx, sent: make(chan struct{}), release: make(chan struct{})}
			defer close(stream.release)
			ended := make(chan error, 1)
			go func() {
				ended <- r.handler.FetchSkillFiles(&coordinatorv1.FetchSkillFilesRequest{
					WorkerId: r.run.WorkerID, AttemptKey: r.run.AttemptKey, AttemptId: r.run.AttemptID, ClaimToken: "claim-1",
					DagName: "agent-dag", StepName: "review", SkillName: "guide", SkillHash: r.guide.Hash,
				}, stream)
			}()
			if tc.revoke {
				select {
				case <-stream.sent:
				case <-ctx.Done():
					t.Fatal("the transfer sent nothing")
				}
				leases.revoked.Store(true)
			}
			select {
			case err := <-ended:
				assert.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)
				assert.Contains(t, err.Error(), "skill files access denied")
			case <-ctx.Done():
				t.Fatal("the transfer did not end")
			}
			if !tc.revoke {
				select {
				case <-stream.sent:
					t.Fatal("the transfer sent a chunk after the lease ended")
				default:
				}
			}
		})
	}
}

// stalledServer starts a file and then sends nothing more until the call
// ends.
type stalledServer struct {
	coordinatorv1.UnimplementedCoordinatorServiceServer
}

func (stalledServer) FetchSkillFiles(_ *coordinatorv1.FetchSkillFilesRequest, stream coordinatorv1.CoordinatorService_FetchSkillFilesServer) error {
	if err := stream.Send(&coordinatorv1.SkillFileChunk{Path: "SKILL.md", Size: 10, Data: []byte("abc")}); err != nil {
		return err
	}
	<-stream.Context().Done()
	return nil
}

// A coordinator that stops sending fails the transfer once its time is up.
func TestFetchSkillFilesTimeout(t *testing.T) {
	t.Parallel()
	client := serveCoordinator(t, stalledServer{})
	files := coordinator.NewSkillFiles(client, serviceregistry.HostInfo{}, coordinator.WorkerAttempt{WorkerID: "worker-1"}, "claim-1")
	coordinator.SetSkillFilesTimeoutForTest(files, 100*time.Millisecond)
	_, err := readSkill(t, files, "agent-dag", "review", ir.SkillEntry{Name: "guide", Hash: "h1"})
	require.Error(t, err)
	assert.Equal(t, `skill "guide": the coordinator did not send the files within 100ms`, err.Error())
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
		"chunk above the limit": {
			chunks: []*coordinatorv1.SkillFileChunk{file("SKILL.md", 1<<20, strings.Repeat("x", 64<<10+1))},
			want:   "a chunk above its size limit",
		},
		// gRPC refuses the message before it decodes it.
		"message above the limit": {
			chunks: []*coordinatorv1.SkillFileChunk{file("SKILL.md", 1<<20, strings.Repeat("x", 80<<10))},
			want:   "received message larger than max",
		},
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
