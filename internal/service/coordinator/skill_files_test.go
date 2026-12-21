// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator_test

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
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
// coordinator over gRPC with a skills directory of the run's namespace that
// holds guide, tone and secret. Its agent.run step review names guide, its
// step plain names no skill, its step twin names guide while its exit
// handler, also named twin, names none, and the step review of its local DAG
// child names tone. No step names secret. The attempt was dispatched with
// the claim token claim-1.
type skillRun struct {
	handler   *coordinator.Handler
	client    coordinator.SkillFilesClient
	run       coordinator.WorkerAttempt
	skillsDir string
}

// skillRunOptions change the run of a test.
type skillRunOptions struct {
	namespace dispatch.NamespaceScope
	// linkedSkills makes the skills directory of the namespace a link.
	linkedSkills bool
	runStatus    ir.Status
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
	writeSkill(t, skillsDir, "secret", map[string]string{"SKILL.md": "---\nname: secret\ndescription: Not for this run.\n---\nHidden.\n"})

	agentStep := func(name string, skills ...ir.SkillEntry) ir.Step {
		return ir.Step{Name: name, AgentRun: &ir.AgentRun{Provider: "claude", CLI: &ir.AgentCLIConfig{Skills: skills}}}
	}
	dag := &ir.DAG{
		Name:      "agent-dag",
		Steps:     []ir.Step{agentStep("review", guide), agentStep("plain"), agentStep("twin", guide)},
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
		ClaimToken: "claim-1", Namespace: opts.namespace,
		ClaimedAt: now.UnixMilli(), LastHeartbeatAt: now.UnixMilli(),
	}))
	if opts.leases != nil {
		leases = opts.leases(leases)
	}
	cfg := coordinator.HandlerConfig{
		DAGRunRepository:    repo,
		DAGRunLeaseStore:    leases,
		StaleLeaseThreshold: time.Minute,
		SkillsDir:           skillsDir,
	}
	if opts.namespace != (dispatch.NamespaceScope{}) {
		// The run and its skills are the namespace's; the default namespace has
		// neither.
		cfg.DAGRunRepository = runtestutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{})
		cfg.SkillsDir = t.TempDir()
		cfg.NamespacesEnabled = true
		namespaceSkills := skillsDir
		if opts.linkedSkills {
			namespaceSkills = filepath.Join(t.TempDir(), "skills")
			if err := os.Symlink(skillsDir, namespaceSkills); err != nil {
				t.Skipf("this system cannot make a link: %v", err)
			}
		}
		cfg.Namespaces = oneNamespace{scope: opts.namespace, stores: &coordinator.NamespaceStores{
			Name: "weather", DAGRunRepository: repo, SkillsDir: namespaceSkills,
		}}
	}
	handler := coordinator.NewHandler(cfg)
	return &skillRun{
		handler:   handler,
		client:    serveCoordinator(t, handler),
		run:       coordinator.WorkerAttempt{WorkerID: "worker-1", AttemptKey: attemptKey, AttemptID: attempt.ID()},
		skillsDir: skillsDir,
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

// newSource returns the source of skill files of the attempt run, whose
// files go when the test ends.
func newSource(t *testing.T, client coordinator.SkillFilesClient, run coordinator.WorkerAttempt, claimToken string) runctx.SkillFiles {
	t.Helper()
	files, remove := coordinator.NewSkillFiles(client, serviceregistry.HostInfo{}, run, claimToken)
	t.Cleanup(func() { assert.NoError(t, remove()) })
	return files
}

// readSkill reads the files of the skill name from files, as the step
// stepName of dagName.
func readSkill(t *testing.T, files runctx.SkillFiles, dagName, stepName, name string) (map[string]string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	dir, err := files.SkillsDir(ctx, dagName, stepName, name)
	if err != nil {
		return nil, err
	}
	folder := filepath.Join(dir, name)
	got := map[string]string{}
	err = filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(folder, path)
		got[filepath.ToSlash(rel)] = string(data)
		return err
	})
	return got, err
}

// A step on a worker gets every file of a skill that it names, with its
// original bytes, and the worker keeps them for the attempt. A later read
// gets no file again while the skill has a version that the worker keeps,
// also after edits that go back and forth between two versions, and gets
// the new version after an edit. A step of a local DAG of the attempt's file
// gets the skills that it names (Spec 091).
func TestFetchSkillFiles(t *testing.T) {
	t.Parallel()
	r := newSkillRun(t, skillRunOptions{})
	files := newSource(t, r.client, r.run, "claim-1")

	got, err := readSkill(t, files, "agent-dag", "review", "guide")
	require.NoError(t, err)
	assert.Equal(t, guideSkill, got)

	// The coordinator sends no file of a kept version, so these reads go
	// beyond the fetches that it allows an attempt.
	for range 4 {
		got, err := readSkill(t, files, "agent-dag", "review", "guide")
		require.NoError(t, err)
		assert.Equal(t, guideSkill, got)
	}

	// Each version is sent once, so the reverts go beyond the fetches that
	// the coordinator allows an attempt for each version.
	script := filepath.Join(r.skillsDir, "guide", "scripts", "run.sh")
	for range 4 {
		for _, content := range []string{"echo bye\n", guideSkill["scripts/run.sh"]} {
			require.NoError(t, os.WriteFile(script, []byte(content), 0o600))
			got, err = readSkill(t, files, "agent-dag", "review", "guide")
			require.NoError(t, err)
			assert.Equal(t, content, got["scripts/run.sh"])
		}
	}

	got, err = readSkill(t, files, "child", "review", "tone")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"SKILL.md": "---\nname: tone\ndescription: How to talk.\n---\nBe kind.\n"}, got)
}

// A worker gets the execute bit of each file of a skill with its bytes, so a
// script of the skill keeps it on the worker (Spec 091). A change of the bit
// alone makes a new version, which the worker fetches; a version that it
// holds already, it reuses.
func TestFetchSkillFilesExecuteBit(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("files on Windows have no execute bit")
	}
	t.Parallel()
	r := newSkillRun(t, skillRunOptions{})
	script := filepath.Join(r.skillsDir, "guide", "scripts", "run.sh")
	files := newSource(t, r.client, r.run, "claim-1")

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	for _, perm := range []os.FileMode{0o755, 0o600, 0o755} {
		require.NoError(t, os.Chmod(script, perm))
		dir, err := files.SkillsDir(ctx, "agent-dag", "review", "guide")
		require.NoError(t, err)
		got, err := os.Stat(filepath.Join(dir, "guide", "scripts", "run.sh"))
		require.NoError(t, err)
		assert.Equal(t, perm&0o100, got.Mode().Perm()&0o100, "source mode %o", perm)
		doc, err := os.Stat(filepath.Join(dir, "guide", "SKILL.md"))
		require.NoError(t, err)
		assert.Zero(t, doc.Mode().Perm()&0o111)
	}
}

// A worker of an earlier release names the versions that it holds by the
// hash of the skill alone. The coordinator matches them so, also for a skill
// with an executable file, so the worker does not run out of transfers.
func TestFetchSkillFilesOlderWorker(t *testing.T) {
	t.Parallel()
	r := newSkillRun(t, skillRunOptions{})
	require.NoError(t, os.Chmod(filepath.Join(r.skillsDir, "guide", "scripts", "run.sh"), 0o755))
	sk, err := skill.Read(filepath.Join(r.skillsDir, "guide"))
	require.NoError(t, err)
	held, err := hex.DecodeString(sk.Hash)
	require.NoError(t, err)

	stream := &recordedStream{ctx: t.Context()}
	require.NoError(t, r.handler.FetchSkillFiles(&coordinatorv1.FetchSkillFilesRequest{
		WorkerId: r.run.WorkerID, AttemptKey: r.run.AttemptKey, AttemptId: r.run.AttemptID, ClaimToken: "claim-1",
		DagName: "agent-dag", StepName: "review", SkillName: "guide", SkillHashes: held,
	}, stream))
	require.Len(t, stream.chunks, 1)
	assert.Equal(t, sk.Hash, stream.chunks[0].GetHeldHash())
}

// recordedStream keeps the chunks that a transfer sends.
type recordedStream struct {
	grpc.ServerStream
	ctx    context.Context
	chunks []*coordinatorv1.SkillFileChunk
}

func (s *recordedStream) Context() context.Context { return s.ctx }

func (s *recordedStream) Send(chunk *coordinatorv1.SkillFileChunk) error {
	s.chunks = append(s.chunks, chunk)
	return nil
}

// A run of a namespace other than the default one gets the skills of the
// skills directory of its namespace. A skills directory that is a link, or a
// skill folder that is a link, gives no file.
func TestFetchSkillFilesOfANamespace(t *testing.T) {
	t.Parallel()
	namespace := dispatch.NamespaceScope{ID: "p1"}
	r := newSkillRun(t, skillRunOptions{namespace: namespace})
	got, err := readSkill(t, newSource(t, r.client, r.run, "claim-1"), "agent-dag", "review", "guide")
	require.NoError(t, err)
	assert.Equal(t, guideSkill, got)

	// The folder guide becomes a link to a copy outside the skills directory.
	folder, outside := filepath.Join(r.skillsDir, "guide"), filepath.Join(t.TempDir(), "guide")
	require.NoError(t, os.Rename(folder, outside))
	if err := os.Symlink(outside, folder); err != nil {
		t.Skipf("this system cannot make a link: %v", err)
	}
	got, err = readSkill(t, newSource(t, r.client, r.run, "claim-1"), "agent-dag", "review", "guide")
	require.ErrorContains(t, err, `skill "guide" is refused because it no longer follows the Agent Skills format: rules folder-link`)
	assert.Empty(t, got)

	r = newSkillRun(t, skillRunOptions{namespace: namespace, linkedSkills: true})
	got, err = readSkill(t, newSource(t, r.client, r.run, "claim-1"), "agent-dag", "review", "guide")
	require.ErrorContains(t, err, `skill "guide": the skills directory of the run's namespace is a symbolic link`)
	assert.Empty(t, got)
}

// The coordinator refuses skill_hashes that is not a list of whole SHA-256
// digests, or that names more than 64, before it reads the attempt.
func TestFetchSkillFilesBadHashes(t *testing.T) {
	t.Parallel()
	r := newSkillRun(t, skillRunOptions{})
	for _, hashes := range [][]byte{make([]byte, 33), make([]byte, 65*32)} {
		stream := &blockedStream{ctx: context.Background(), sent: make(chan struct{}), release: make(chan struct{})}
		close(stream.release)
		err := r.handler.FetchSkillFiles(&coordinatorv1.FetchSkillFilesRequest{
			WorkerId: r.run.WorkerID, AttemptKey: r.run.AttemptKey, AttemptId: r.run.AttemptID, ClaimToken: "claim-1",
			DagName: "agent-dag", StepName: "review", SkillName: "guide", SkillHashes: hashes,
		}, stream)
		assert.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
	}
}

// The coordinator serves a skill only to the worker that holds the fresh
// lease of the attempt and proves its dispatch, while the attempt runs, for
// a step of its DAG or of a local DAG of its file that names the skill, and
// only a valid skill. A refusal sends no file.
func TestFetchSkillFilesRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		opts  skillRunOptions
		claim string
		run   func(*coordinator.WorkerAttempt)
		dag   string
		step  string
		skill string
		// change alters the skills directory after the run took its skills.
		change func(t *testing.T, r *skillRun)
		want   string
	}{
		"claim token": {claim: "claim-2", want: "skill files access denied"},
		"worker": {
			run:  func(run *coordinator.WorkerAttempt) { run.WorkerID = "worker-2" },
			want: "skill files access denied",
		},
		"skill of the namespace that no step names": {
			skill: "secret",
			want:  `the step "review" of the DAG "agent-dag" does not name the skill "secret"`,
		},
		"step without the skill": {step: "plain", want: `the step "plain" of the DAG "agent-dag" does not name`},
		"skill of a child step": {
			skill: "tone",
			want:  `the step "review" of the DAG "agent-dag" does not name`,
		},
		"DAG that the attempt does not name": {dag: "other", want: `the DAG "agent-dag" of the attempt has no local DAG "other"`},
		// A request names a step by its name, so each step of that name must
		// name the skill.
		"same-named step without the skill": {step: "twin", want: `the step "twin" of the DAG "agent-dag" does not name`},
		"final attempt": {
			opts: skillRunOptions{runStatus: ir.Succeeded},
			want: "the attempt has the final status",
		},
		"removed on the coordinator": {
			change: func(t *testing.T, r *skillRun) { require.NoError(t, os.RemoveAll(filepath.Join(r.skillsDir, "guide"))) },
			want:   `skill "guide" no longer exists in the skills directory`,
		},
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
			run, claim, dag, step, name := r.run, "claim-1", "agent-dag", "review", "guide"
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
			if tc.skill != "" {
				name = tc.skill
			}
			got, err := readSkill(t, newSource(t, r.client, run, claim), dag, step, name)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Contains(t, err.Error(), `skill "`+name+`"`, "the error names the skill")
			assert.Empty(t, got, "a refusal sends no file")
		})
	}
}

// An attempt gets each version of a skill a fixed number of times, whatever
// the policies of its steps and the counts the worker reports: a worker
// keeps the files for the attempt and fetches again only after a transfer
// that failed.
func TestFetchSkillFilesBudget(t *testing.T) {
	t.Parallel()
	r := newSkillRun(t, skillRunOptions{})
	// Each source keeps its own files, so each read is a fetch.
	for range 3 {
		_, err := readSkill(t, newSource(t, r.client, r.run, "claim-1"), "agent-dag", "review", "guide")
		require.NoError(t, err)
	}
	_, err := readSkill(t, newSource(t, r.client, r.run, "claim-1"), "agent-dag", "review", "guide")
	assert.ErrorContains(t, err, `of the skill "guide" 3 times already`)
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
		// held names the live version as held, so the answer is that version.
		held bool
	}{
		"before the first chunk":  {left: 1},
		"before the held version": {left: 1, held: true},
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
			var held []byte
			if tc.held {
				sk, err := skill.Read(filepath.Join(r.skillsDir, "guide"))
				require.NoError(t, err)
				held, err = hex.DecodeString(sk.Hash)
				require.NoError(t, err)
			}
			ended := make(chan error, 1)
			go func() {
				ended <- r.handler.FetchSkillFiles(&coordinatorv1.FetchSkillFilesRequest{
					WorkerId: r.run.WorkerID, AttemptKey: r.run.AttemptKey, AttemptId: r.run.AttemptID, ClaimToken: "claim-1",
					DagName: "agent-dag", StepName: "review", SkillName: "guide", SkillHashes: held,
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
// ends. Like the coordinator, it then ends the stream with the status of
// its context; a nil return would end the stream as complete, cutting the
// file short.
type stalledServer struct {
	coordinatorv1.UnimplementedCoordinatorServiceServer
}

func (stalledServer) FetchSkillFiles(_ *coordinatorv1.FetchSkillFilesRequest, stream coordinatorv1.CoordinatorService_FetchSkillFilesServer) error {
	if err := stream.Send(&coordinatorv1.SkillFileChunk{Path: "SKILL.md", Size: 10, Data: []byte("abc")}); err != nil {
		return err
	}
	<-stream.Context().Done()
	return status.FromContextError(stream.Context().Err()).Err()
}

// A coordinator that stops sending fails the transfer once its time is up.
func TestFetchSkillFilesTimeout(t *testing.T) {
	t.Parallel()
	client := serveCoordinator(t, stalledServer{})
	files := newSource(t, client, coordinator.WorkerAttempt{WorkerID: "worker-1"}, "claim-1")
	coordinator.SetSkillFilesTimeoutForTest(files, 100*time.Millisecond)
	_, err := readSkill(t, files, "agent-dag", "review", "guide")
	require.Error(t, err)
	assert.Equal(t, `skill "guide": the coordinator did not send the files within 100ms`, err.Error())
}

// A coordinator without the call refuses the files at once with a clear
// error, so the mount fails rather than waits.
func TestFetchSkillFilesOlderCoordinator(t *testing.T) {
	t.Parallel()
	client := serveCoordinator(t, &coordinatorv1.UnimplementedCoordinatorServiceServer{})
	files := newSource(t, client, coordinator.WorkerAttempt{WorkerID: "worker-1"}, "claim-1")
	_, err := readSkill(t, files, "agent-dag", "review", "guide")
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
		"content before a path":     {chunks: []*coordinatorv1.SkillFileChunk{more("abc")}, want: "which a skill cannot hold"},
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
			files := newSource(t, client, coordinator.WorkerAttempt{WorkerID: "worker-1"}, "claim-1")
			_, err := readSkill(t, files, "agent-dag", "review", "guide")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

// The worker does not trust the coordinator: it keeps only files at paths
// that a skill can hold, that differ from the others by more than case or
// Unicode normalization, whatever the file system, and within the limits of
// a skill, and only a valid skill or a version that it keeps. A refused
// transfer leaves no file behind. The test sets the temporary folder, so it does not
// run in parallel.
func TestFetchSkillFilesUntrusted(t *testing.T) {
	skillMD := guideSkill["SKILL.md"]
	file := func(path, data string) *coordinatorv1.SkillFileChunk {
		return &coordinatorv1.SkillFileChunk{Path: path, Size: int64(len(data)), Data: []byte(data)}
	}
	with := func(chunks ...*coordinatorv1.SkillFileChunk) []*coordinatorv1.SkillFileChunk {
		return append([]*coordinatorv1.SkillFileChunk{file("SKILL.md", skillMD)}, chunks...)
	}
	many := []*coordinatorv1.SkillFileChunk{file("SKILL.md", skillMD)}
	for i := range skill.MaxFiles {
		many = append(many, file(fmt.Sprintf("references/f%03d.md", i), ""))
	}
	for name, tc := range map[string]struct {
		chunks []*coordinatorv1.SkillFileChunk
		want   string
	}{
		"absolute path":      {chunks: with(file("/etc/passwd", "x")), want: `the path "/etc/passwd", which a skill cannot hold`},
		"parent path":        {chunks: with(file("references/../../escape.md", "x")), want: "which a skill cannot hold"},
		"backslash":          {chunks: with(file(`references\..\escape.md`, "x")), want: "which a skill cannot hold"},
		"outside the layout": {chunks: with(file("notes.md", "x")), want: "which a skill cannot hold"},
		"hidden file":        {chunks: with(file("references/.env", "x")), want: "which a skill cannot hold"},
		"same path twice":    {chunks: with(file("references/a.md", "x"), file("references/a.md", "y")), want: "file references/a.md"},
		"folders that differ by case": {
			chunks: with(file("references/API/a.md", "x"), file("references/api/b.md", "y")),
			want:   `the path "references/api/b.md", which differs from "references/API" only by case or normalization`,
		},
		"names that differ by normalization": {
			chunks: with(file("references/caf\u00e9.md", "x"), file("references/cafe\u0301.md", "y")),
			want:   "only by case or normalization",
		},
		// U+0390 and U+03AA U+0301 differ by both case and normalization, and
		// match only in the canonical caseless form.
		"folders that differ by case and normalization": {
			chunks: with(file("references/\u0390/a.md", "x"), file("references/\u03aa\u0301/b.md", "y")),
			want:   "only by case or normalization",
		},
		"file above the limit": {
			chunks: with(&coordinatorv1.SkillFileChunk{Path: "assets/big.bin", Size: skill.MaxFileBytes + 1}),
			want:   "above the size limits of a skill",
		},
		"too many files": {chunks: many, want: "more than 256 files"},
		"no file":        {want: `skill "guide": the coordinator sent no file of the skill`},
		"version not kept": {
			chunks: []*coordinatorv1.SkillFileChunk{{HeldHash: strings.Repeat("a", 64)}},
			want:   `skill "guide": the coordinator named a version that the worker does not keep`,
		},
		"files with a held version": {
			chunks: with(&coordinatorv1.SkillFileChunk{HeldHash: strings.Repeat("a", 64)}),
			want:   "the coordinator sent files with a version that the worker holds",
		},
		"held version in the content of a file": {
			chunks: []*coordinatorv1.SkillFileChunk{
				{Path: "SKILL.md", Size: int64(len(skillMD)), Data: []byte(skillMD[:4])},
				{Data: []byte(skillMD[4:]), HeldHash: strings.Repeat("a", 64)},
			},
			want: "the coordinator sent files with a version that the worker holds",
		},
		"invalid skill": {
			chunks: []*coordinatorv1.SkillFileChunk{file("SKILL.md", "No front matter.\n")},
			want:   `the files that the coordinator sent: skill "guide" is refused`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			// The source keeps its files in the temporary folder.
			tmp := t.TempDir()
			for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
				t.Setenv(name, tmp)
			}
			client := serveCoordinator(t, &chunkServer{chunks: tc.chunks})
			files := newSource(t, client, coordinator.WorkerAttempt{WorkerID: "worker-1"}, "claim-1")
			_, err := readSkill(t, files, "agent-dag", "review", "guide")
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			var left []string
			require.NoError(t, filepath.WalkDir(tmp, func(path string, entry fs.DirEntry, err error) error {
				if err == nil && !entry.IsDir() {
					left = append(left, path)
				}
				return err
			}))
			assert.Empty(t, left, "a refused transfer leaves no file")
		})
	}
}
