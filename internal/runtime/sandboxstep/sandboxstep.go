// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package sandboxstep runs the commands of a sandboxed step in its sandbox
// (Spec 117).
package sandboxstep

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/docker"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/clicache"
	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

const (
	// endRunTimeout bounds the wait of the end of a run for the owners of
	// its sandboxes to delete them.
	endRunTimeout = time.Minute
	// mountPointMode is the mode of a folder that Dagu creates for a share in
	// another one.
	mountPointMode = 0o700
	// defaultImageLibc is the C library of sandbox.DefaultImage.
	defaultImageLibc = agentcli.LibcGNU
)

// errNoNamespace fails a sandboxed step of a run on a worker whose
// coordinator did not name the namespace of the run.
var errNoNamespace = errors.New("the coordinator did not name the namespace of this run, which a sandboxed step on a worker needs: a coordinator of an older release names none, so upgrade it, and one of this release names none while it cannot read the namespace from its registry")

// Sandbox is the sandbox of one attempt of a step.
type Sandbox struct {
	box     *client.Sandbox
	folders sandbox.Folders
	// namespace is the namespace of the sandbox, and name its name, which
	// is "" for a sandbox of the run.
	namespace storage.Namespace
	name      string
	// host runs the sandbox, and keeps the builds of agent CLIs and the
	// sign-ins.
	host storage.Host
	// env is the whole environment of a command, and stepEnv the variables
	// that the DAG gives the step, which env holds after those of the
	// image.
	env     []string
	stepEnv map[string]string
	// dir is the working directory of the step, and shares are the folders
	// of the step that a command there sees: dir, the folders of the run,
	// and the repository of a git worktree.
	dir    string
	shares []client.Share
	// tools are the folders of the programs that Dagu added to the
	// sandbox for the step, which its commands see read-only.
	tools []string
	// clis holds the builds of agent CLIs that the step uses until Close.
	clis []*clicache.Held
	// early is the download of the build of the step's agent CLI that began
	// while Dagu made the sandbox, or nil.
	early *earlyCLI
	// exclude holds the entries of exclude of the sandbox, which name the
	// excluded folders of dir.
	exclude []string
	// gitConfig is the configuration of git that each command gets.
	gitConfig string
	log       io.Writer
	// record keeps what the details of the step show of the sandbox.
	record *runtime.SandboxRecord
	// run is the context of the run of the step, whose secrets a refused
	// destination can hold.
	run runtime.Context

	// mu guards refused, the destinations that log named.
	mu      sync.Mutex
	refused map[string]bool
}

// Open opens the sandbox of the step of ctx, its own or the DAG's, for one
// attempt of the step, and runs its setup unless the sandbox ran it before.
// The working directory of the step must exist. log gets the lines of the
// step's log about the sandbox, and the output of the setup. cli is the program
// of the agent CLI that the step runs first in the sandbox, or empty for none.
// An error of a run on a worker names the worker.
func Open(ctx context.Context, log io.Writer, cli string) (_ *Sandbox, err error) {
	defer func() { err = onWorker(runtime.GetDAGContext(ctx), err) }()
	log = &lockedWriter{w: log}
	cfg := config.GetConfig(ctx)
	env := runtime.GetEnv(ctx)
	sb, err := stepSandbox(ctx, env.Step)
	if err != nil {
		return nil, err
	}
	host := HostOf(cfg)
	defaults, err := host.Defaults()
	if err != nil {
		return nil, err
	}
	record := runtime.SandboxRecordFrom(ctx)
	record.Asked(sb.Name, sb.Image)
	login, err := loginFor(ctx, cmp.Or(sb.Image, defaults.Image))
	if err != nil {
		return nil, err
	}
	ns, err := sandboxNamespace(ctx)
	if err != nil {
		return nil, err
	}
	rCtx := runtime.GetDAGContext(ctx)
	run := ir.NewDAGRunRef(rCtx.DAG.Name, rCtx.DAGRunID)
	var early *earlyCLI
	box, err := client.Open(ctx, host, client.Request{
		Namespace: ns,
		Run:       run,
		Attempt:   rCtx.AttemptID,
		Use:       storage.Use{DAG: rCtx.DAG.Name, Run: cmp.Or(rCtx.RootDAGRun, run), Step: env.Step.Name},
		Sandbox:   sb,
		Defaults:  defaults,
		Login:     login,
		Log:       log,
		OnMake: func(image string) {
			if early == nil {
				early = fetchEarly(ctx, host, cli, image, log)
			}
		},
	})
	if err != nil {
		early.stop()
		return nil, err
	}
	img, digest := box.Image()
	record.Opened(img, digest.String())
	stepEnv := stepVariables(env.Scope)
	s := &Sandbox{
		box:       box,
		folders:   runtime.SandboxFolders(ctx),
		namespace: ns,
		name:      sb.Name,
		host:      host,
		env:       commandEnv(box.Env(), stepEnv),
		stepEnv:   stepEnv,
		dir:       env.WorkingDir,
		shares:    sharesOf(env),
		early:     early,
		exclude:   sb.Exclude,
		gitConfig: gitConfig(ctx, log),
		log:       log,
		record:    record,
		run:       rCtx,
		refused:   map[string]bool{},
	}
	if sb.Setup != "" {
		if err := s.setup(ctx, sb.Setup); err != nil {
			return nil, errors.Join(err, s.Close())
		}
	}
	s.shareRepository()
	return s, nil
}

// Env returns the variables of a command of the step.
func (s *Sandbox) Env() []string { return slices.Clone(s.env) }

// Command returns a command of the sandbox that runs args in the working
// directory of the step, with the variables of Env. Besides the folders of
// the step, it reaches access of the host, at absolute paths. The command
// has the sandbox's own folder at each excluded folder that Command finds in
// the working directory, as sandbox.Folders.Excluded does. An error of a run
// on a worker names the worker.
func (s *Sandbox) Command(ctx context.Context, access client.Access, args []string) (*guest.Cmd, error) {
	return s.CommandIn(ctx, s.dir, access, args)
}

// CommandIn is Command for a command that runs in dir. A command in another
// folder than the working directory of the step sees none of the folders of
// the step, and access shares dir.
func (s *Sandbox) CommandIn(ctx context.Context, dir string, access client.Access, args []string) (_ *guest.Cmd, err error) {
	defer func() { err = onWorker(s.run, err) }()
	return s.command(ctx, dir, access, args)
}

// command is CommandIn, whose error does not name the worker.
func (s *Sandbox) command(ctx context.Context, dir string, access client.Access, args []string) (*guest.Cmd, error) {
	var exclude []string
	if dir == s.dir {
		excluded, err := s.folders.Excluded(ctx, s.dir, s.exclude)
		if err != nil {
			return nil, err
		}
		access.Shares = slices.Concat(s.shares, access.Shares)
		for _, entry := range excluded {
			access.Excluded = append(access.Excluded, filepath.Join(dir, entry))
		}
		exclude = excluded
	}
	for _, path := range s.tools {
		access.Shares = append(access.Shares, client.Share{Path: path, ReadOnly: true})
	}
	if err := makeMountPoints(s.folders, access.Shares); err != nil {
		return nil, err
	}
	cmd, err := s.box.Command(ctx, access, args[0], args[1:]...)
	if err != nil {
		return nil, err
	}
	cmd.Env = s.Env()
	cmd.Dir = dir
	cmd.Exclude = exclude
	giveGitConfig(cmd, s.gitConfig, s.log)
	s.watch(cmd)
	return cmd, nil
}

// watch has the step's log name the destinations that the sandbox refused
// cmd, and the limits that it reached while cmd ran, which the details of
// the step keep too.
func (s *Sandbox) watch(cmd *guest.Cmd) {
	cmd.Refused = s.logRefusal
	cmd.Limited = func(l guest.Limit) {
		_, _ = fmt.Fprintln(s.log, l.Text)
		s.record.Limited(l.Kind.String())
	}
}

// shellCommand returns the command that runs the agent CLI binary in the
// sandbox, where a person can sign it in, or "" for a sandbox of the run,
// which ends with the run. The command runs on the host of Worker.
func (s *Sandbox) shellCommand(binary string) string {
	switch {
	case s.name == "":
		return ""
	case s.namespace.Name == namespace.DefaultName:
		return "dagu sandbox shell " + s.name + " -- " + binary
	default:
		return "dagu sandbox shell --namespace " + s.namespace.Name + " " + s.name + " -- " + binary
	}
}

// Worker returns the worker on whose host the sandbox runs, or "" for a run
// on the host of the server.
func (s *Sandbox) Worker() string {
	if dispatch.IsRemoteWorkerID(s.run.WorkerID) {
		return s.run.WorkerID
	}
	return ""
}

// AgentCLI returns the program by which a command of the step in dir runs
// the agent CLI binary (Spec 117, "Agents"): the path at which a command in
// dir finds it in its PATH, and otherwise the path of the build that Dagu
// knows of it for the sandbox, which Dagu downloads once for the host and adds
// to the sandbox read-only for the later commands of the step. Without a build,
// the step needs the CLI in the sandbox, and the error says so. dir is the
// working directory of the step, or the root folder for a CLI that runs in
// a folder of its own, where it sees no folder of the step. An error of a
// run on a worker names the worker.
func (s *Sandbox) AgentCLI(ctx context.Context, dir, binary string) (_ string, err error) {
	defer func() { err = onWorker(s.run, err) }()
	cmd, err := s.command(ctx, dir, client.Access{}, []string{binary})
	if err != nil {
		return "", err
	}
	paths, libc, err := lookUp(cmd, binary)
	if err != nil {
		return "", fmt.Errorf("look for %s in the sandbox: %w", binary, err)
	}
	if paths[0] != "" {
		// The setup installed the CLI, or a folder that the step shares has it.
		s.early.stop()
		return paths[0], nil
	}
	if err := s.early.wait(ctx); err != nil {
		return "", err
	}
	return s.addCLI(ctx, binary, libc)
}

// addCLI holds for the step the build of the agent CLI binary for its
// sandbox with libc, which lacks the CLI, adds it to the sandbox for the
// later commands of the step, and returns its program.
func (s *Sandbox) addCLI(ctx context.Context, binary string, libc agentcli.Libc) (string, error) {
	cli, err := fetchCLI(ctx, s.host, s.namespace, binary, libc, s.log)
	if err != nil {
		return "", err
	}
	s.clis = append(s.clis, cli)
	if dir := filepath.Dir(cli.Program); !slices.Contains(s.tools, dir) {
		s.tools = append(s.tools, dir)
	}
	return cli.Program, nil
}

// fetchEarly starts to download the build of the agent CLI binary for the
// sandbox that Dagu makes from image, or returns nil for a sandbox that may not
// need it and for a CLI without a build. Of no image but sandbox.DefaultImage is
// it known before the pull that it lacks the CLI, and which C library it has.
func fetchEarly(ctx context.Context, host storage.Host, binary, image string, log io.Writer) *earlyCLI {
	release := agentcli.ReleaseOf(binary)
	if release == nil || image != sandbox.DefaultImage {
		return nil
	}
	build, ok := release.Build(goruntime.GOARCH, defaultImageLibc)
	if !ok {
		return nil
	}
	return startEarlyCLI(ctx, func(ctx context.Context) {
		// AgentCLI fetches the build when it is not in place, so its error
		// tells of what lasts.
		_ = storage.PrefetchCLI(ctx, host, binary, release.Version, build, log)
	})
}

// fetchCLI returns the build of the agent CLI binary for a sandbox of the
// namespace ns with libc that lacks the CLI, which Dagu downloads once for
// host (Spec 117, "Agents"). log gets a line when the download starts.
// Without such a build, the error says that the sandbox needs the CLI.
func fetchCLI(ctx context.Context, host storage.Host, ns storage.Namespace, binary string, libc agentcli.Libc, log io.Writer) (*clicache.Held, error) {
	release := agentcli.ReleaseOf(binary)
	if release == nil {
		return nil, fmt.Errorf("the CLI %q is not in the sandbox, and Dagu knows no Linux build of it that it could add; install it in the image or in the sandbox", binary)
	}
	build, ok := release.Build(goruntime.GOARCH, libc)
	if !ok {
		return nil, fmt.Errorf("the CLI %q is not in the sandbox, and its vendor has no Linux build for %s with %s that Dagu could add; install it in the image or in the sandbox",
			binary, goruntime.GOARCH, libcName(libc))
	}
	return storage.FetchCLI(ctx, host, ns, binary, release.Version, build, log)
}

// ShellSandbox is a named sandbox that a person opened for shells, those of
// "dagu sandbox shell" and of the terminal of the UI (Spec 117, "Commands").
type ShellSandbox struct {
	box *client.Sandbox
	// host runs the sandbox, and keeps the builds of agent CLIs.
	host storage.Host
	// namespace is the namespace of the sandbox.
	namespace storage.Namespace
	// clis holds the builds of agent CLIs that the shells use until Close.
	clis []*clicache.Held
	// log gets the notes of the shells.
	log io.Writer
}

// OpenShell opens the named sandbox of req on host for shells, as
// client.OpenShell does, with the defaults of host and the login of
// DOCKER_AUTH_CONFIG for its image. req.Log also gets the notes of its
// shells.
func OpenShell(ctx context.Context, host storage.Host, req client.ShellRequest) (*ShellSandbox, error) {
	defaults, err := host.Defaults()
	if err != nil {
		return nil, err
	}
	login, err := loginFor(ctx, cmp.Or(req.Image, defaults.Image))
	if err != nil {
		return nil, err
	}
	req.Defaults, req.Login = defaults, login
	box, err := client.OpenShell(ctx, host, req)
	if err != nil {
		return nil, err
	}
	return &ShellSandbox{box: box, host: host, namespace: req.Namespace, log: req.Log}, nil
}

// Shell returns a command that runs args, or the shell of root without
// them, in /root. vars, such as TERM, add to its variables. The builds of
// agent CLIs that Dagu downloaded on the host and that fit the sandbox are
// at the end of its PATH, read-only, so that a person can sign a CLI in
// (Spec 117, "Agents"). When the command is the program of a CLI whose
// build Dagu knows, and the sandbox lacks the CLI, Dagu downloads the build
// as for a step. When Dagu cannot share the builds with the sandbox, the
// command runs without them, and the log says why. Like the command of a
// step, it gets the name and email address of git on the host (Spec 117,
// "Git"). The caller sets the terminal, the input, and the output.
func (s *ShellSandbox) Shell(ctx context.Context, vars []string, args ...string) (*guest.Cmd, error) {
	probe, err := s.box.Shell(ctx, nil, vars, args...)
	if err != nil {
		return nil, err
	}
	var cli []string
	if len(args) > 0 && agentcli.ReleaseOf(args[0]) != nil {
		cli = args[:1]
	}
	paths, libc, err := lookUp(probe, cli...)
	if err != nil {
		return nil, fmt.Errorf("look up programs in the sandbox: %w", err)
	}
	var missing string
	if len(cli) > 0 && paths[0] == "" {
		missing = cli[0]
	}
	tools, err := s.addCLIs(ctx, libc, missing)
	if err != nil {
		return nil, err
	}
	var cmd *guest.Cmd
	if len(tools) > 0 {
		if cmd, err = s.box.Shell(ctx, tools, vars, args...); err != nil {
			_, _ = fmt.Fprintf(s.log, "The shell runs without the agent CLIs that Dagu downloaded: %v\n", err)
		}
	}
	if cmd == nil {
		if cmd, err = s.box.Shell(ctx, nil, vars, args...); err != nil {
			return nil, err
		}
	}
	giveGitConfig(cmd, gitConfig(ctx, s.log), s.log)
	return cmd, nil
}

// Close ends the use of the sandbox by the shells. Those that still run are
// killed, and then the builds of agent CLIs that they used are released.
func (s *ShellSandbox) Close() error {
	return errors.Join(s.box.Close(), releaseCLIs(s.clis))
}

// addCLIs holds for the shells the builds of agent CLIs that fit a sandbox
// with libc, and returns their folders: each build that is in place on the
// host, and the build of missing, a CLI that the sandbox lacks, which it
// downloads as for a step. missing is "" for none. The builds in place are
// held first, so that the room for the build of missing takes none of them.
func (s *ShellSandbox) addCLIs(ctx context.Context, libc agentcli.Libc, missing string) ([]string, error) {
	var dirs []string
	add := func(held *clicache.Held) {
		s.clis = append(s.clis, held)
		dirs = append(dirs, filepath.Dir(held.Program))
	}
	for _, cli := range agentcli.All() {
		if cli.Sandbox == nil || cli.Sandbox.Release == nil || cli.Harness.Binary == missing {
			continue
		}
		build, ok := cli.Sandbox.Release.Build(goruntime.GOARCH, libc)
		if !ok {
			continue
		}
		held, err := storage.FindCLI(s.host, cli.Harness.Binary, build)
		if err != nil {
			return nil, err
		}
		if held != nil {
			add(held)
		}
	}
	if missing != "" {
		held, err := fetchCLI(ctx, s.host, s.namespace, missing, libc, s.log)
		if err != nil {
			return nil, err
		}
		add(held)
	}
	return dirs, nil
}

// releaseCLIs ends the use of the builds of agent CLIs clis.
func releaseCLIs(clis []*clicache.Held) error {
	var errs []error
	for _, cli := range clis {
		errs = append(errs, cli.Release())
	}
	return errors.Join(errs...)
}

// lookUp returns where cmd, a command that has not started, finds each
// program of names, as guest.Cmd.LookUp does, and the C library of its
// sandbox.
func lookUp(cmd *guest.Cmd, names ...string) ([]string, agentcli.Libc, error) {
	loaders := libcLoaders[goruntime.GOARCH]
	paths, err := cmd.LookUp(slices.Concat(names, []string{loaders[agentcli.LibcMusl], loaders[agentcli.LibcGNU]})...)
	if err != nil {
		return nil, agentcli.LibcNone, err
	}
	found, musl, gnu := paths[:len(names)], paths[len(names)], paths[len(names)+1]
	switch {
	case musl != "":
		return found, agentcli.LibcMusl, nil
	case gnu != "":
		return found, agentcli.LibcGNU, nil
	}
	return found, agentcli.LibcNone, nil
}

// libcLoaders are the dynamic loaders of each C library, by the CPU
// architecture as Go names it. A system has the C library of the loader
// that it has.
var libcLoaders = map[string]map[agentcli.Libc]string{
	"amd64": {agentcli.LibcGNU: "/lib64/ld-linux-x86-64.so.2", agentcli.LibcMusl: "/lib/ld-musl-x86_64.so.1"},
	"arm64": {agentcli.LibcGNU: "/lib/ld-linux-aarch64.so.1", agentcli.LibcMusl: "/lib/ld-musl-aarch64.so.1"},
}

// libcName names the C library libc of a sandbox in an error.
func libcName(libc agentcli.Libc) string {
	if libc == agentcli.LibcNone {
		return "no C library"
	}
	return string(libc)
}

// Close ends the use of the sandbox by the step. Its commands that still run
// are killed, and then the builds of agent CLIs that they used are released.
func (s *Sandbox) Close() error {
	s.early.stop()
	return errors.Join(s.box.Close(), releaseCLIs(s.clis))
}

// lockedWriter serializes the lines that several goroutines write to w, the
// log of a step.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// logRefusal writes a line to the step's log for a refused destination,
// once for each, for up to runtime.MaxSandboxRefusals destinations, and
// records it with the entry of the key network that allows it.
func (s *Sandbox) logRefusal(r guest.Refusal) {
	dest := net.JoinHostPort(strings.ToLower(r.Host), strconv.Itoa(r.Port))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused[dest] || len(s.refused) == runtime.MaxSandboxRefusals {
		return
	}
	s.refused[dest] = true
	masked, entry := maskRefusal(s.run, dest, sandbox.AllowingEntry(r.Host, r.Port, r.Reason))
	_, _ = fmt.Fprintf(s.log, "The sandbox refused a connection to %s: %s\n", masked, r.Reason)
	s.record.Refused(masked, entry)
}

// maskRefusal returns dest, a refused destination as host:port in lower
// case, with each secret of the run of rCtx masked in it, and entry, which
// allows it, or "" where a secret is masked in either. The host is in lower
// case, as the DNS of the sandbox gives a name, so a secret in it is masked
// here whatever its case: the masking of the log and of the run status
// matches a secret only in its own case. The entry goes into the YAML as it
// is, and one taken from a destination that holds a secret can hold a part
// of it, such as its host without port 443.
func maskRefusal(rCtx runtime.Context, dest, entry string) (string, string) {
	masked := maskLower(rCtx, dest)
	if masked != dest || maskLower(rCtx, entry) != entry {
		entry = ""
	}
	return masked, entry
}

// maskLower returns text, which is in lower case, with each secret of the
// run of rCtx masked in it in lower case. The secrets are those resolved
// when the run started, and the registry secrets that its steps fetched so
// far.
func maskLower(rCtx runtime.Context, text string) string {
	var secrets []string
	for _, value := range rCtx.EnvScope.AllSecrets() {
		secrets = append(secrets, strings.ToLower(value))
	}
	for _, pair := range rCtx.RunSecrets.Pairs() {
		_, value, _ := strings.Cut(pair, "=")
		secrets = append(secrets, strings.ToLower(value))
	}
	return masking.NewValueMasker(secrets).MaskString(text)
}

// Resolve returns sb with the references of its image and name resolved
// (Spec 117, "The Field sandbox"), and without exclude the default of this
// host.
func Resolve(ctx context.Context, sb ir.Sandbox) (ir.Sandbox, error) {
	img, err := runtime.ResolveString(ctx, sb.Image, cmnvalue.WorkflowField("sandbox.image"))
	if err != nil {
		return sb, fmt.Errorf("failed to evaluate sandbox.image: %w", err)
	}
	if sb.Image != "" && img == "" {
		return sb, fmt.Errorf("sandbox.image %q is empty once its references resolve", sb.Image)
	}
	name, err := runtime.ResolveString(ctx, sb.Name, cmnvalue.WorkflowField("sandbox.name"))
	if err != nil {
		return sb, fmt.Errorf("failed to evaluate sandbox.name: %w", err)
	}
	if sb.Name != "" {
		if err := sandbox.CheckName(name); err != nil {
			return sb, fmt.Errorf("sandbox.name %q: %w", sb.Name, err)
		}
	}
	if sb.Exclude == nil {
		sb.Exclude = sandbox.DefaultExclude()
	}
	sb.Image, sb.Name = img, name
	return sb, nil
}

type dagSandboxKey struct{}

// dagSandbox is the sandbox of a DAG, with its references resolved, or the
// error of their resolution.
type dagSandbox struct {
	sandbox ir.Sandbox
	err     error
}

// WithDAG returns ctx with the sandbox of the DAG for the steps that run in
// it: sb, or err, which fails each of them.
func WithDAG(ctx context.Context, sb ir.Sandbox, err error) context.Context {
	return context.WithValue(ctx, dagSandboxKey{}, dagSandbox{sandbox: sb, err: err})
}

// EndRun deletes the sandboxes without a name of the DAG run of ctx, and
// waits until they are gone.
func EndRun(ctx context.Context) error {
	ns, err := namespaceOf(ctx)
	if err != nil {
		// A run without a namespace for its sandboxes opened none.
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, endRunTimeout)
	defer cancel()
	rCtx := runtime.GetDAGContext(ctx)
	return storage.EndRun(ctx, HostOf(config.GetConfig(ctx)), ns,
		ir.NewDAGRunRef(rCtx.DAG.Name, rCtx.DAGRunID), rCtx.AttemptID)
}

// namespaceKey carries the workerNamespace of a run on a worker.
type namespaceKey struct{}

// workerNamespace is the namespace of the sandboxes of a run on a worker,
// with the namespace registry of the worker's host.
type workerNamespace struct {
	namespace storage.Namespace
	registry  namespace.Registry
}

// WithNamespace returns ctx for a DAG run on a worker, and the child runs
// that it runs in the process of the worker: their named sandboxes belong
// to the namespace that the coordinator gave with the run, by its ID id,
// empty for the default namespace, and are recorded under its name name.
// registry is the namespace registry of the worker's host, which holds the
// namespace when the worker shares the data directory of the server.
func WithNamespace(ctx context.Context, id, name string, registry namespace.Registry) context.Context {
	ns := storage.Namespace{ID: id, Name: name}
	if id == "" {
		ns = storage.Namespace{Name: namespace.DefaultName}
	}
	return context.WithValue(ctx, namespaceKey{}, workerNamespace{namespace: ns, registry: registry})
}

// stepSandbox returns the sandbox of step, with its references resolved.
func stepSandbox(ctx context.Context, step ir.Step) (ir.Sandbox, error) {
	if step.Sandbox != nil {
		return Resolve(ctx, *step.Sandbox)
	}
	dag, ok := ctx.Value(dagSandboxKey{}).(dagSandbox)
	if !ok {
		return ir.Sandbox{}, errors.New("the sandbox of the DAG was not resolved before the step")
	}
	return dag.sandbox, dag.err
}

// HostOf returns how this host runs sandboxes. Every data directory of the
// host shares its sandboxes.
func HostOf(cfg *config.Config) storage.Host {
	return storage.Host{
		Dir:         sandbox.HostDir(cfg.Paths.HostDataDir()),
		DenyNetwork: cfg.Sandbox.DenyNetwork,
		Configured: storage.HostSettings{
			MaxMemory:     cfg.Sandbox.MaxMemory,
			MaxCPUs:       cfg.Sandbox.MaxCPUs,
			MaxDisk:       cfg.Sandbox.MaxDisk,
			KeepUnused:    cfg.Sandbox.KeepUnused,
			DefaultImage:  cfg.Sandbox.DefaultImage,
			DefaultCPUs:   cfg.Sandbox.DefaultCPUs,
			DefaultMemory: cfg.Sandbox.DefaultMemory,
			DefaultDisk:   cfg.Sandbox.DefaultDisk,
		},
		Namespaces: cfg.NamespacesEnabled,
	}
}

// namespaceOf returns the namespace of the sandboxes of the run of ctx: the
// one of WithNamespace, or else that of the run on this host, the default
// one with namespaces off. A run on a worker without the namespace of
// WithNamespace, or without its name, which a coordinator of an older
// release does not give, gets errNoNamespace: the namespace of the worker's
// own runs is not that of the run.
func namespaceOf(ctx context.Context) (storage.Namespace, error) {
	worker, ok := ctx.Value(namespaceKey{}).(workerNamespace)
	rCtx := runtime.GetDAGContext(ctx)
	switch {
	case ok && worker.namespace.Name != "":
		return worker.namespace, nil
	case ok, dispatch.IsRemoteWorkerID(rCtx.WorkerID):
		return storage.Namespace{}, errNoNamespace
	}
	return storage.Namespace{ID: rCtx.NamespaceID, Name: cmp.Or(rCtx.Namespace, namespace.DefaultName)}, nil
}

// sandboxNamespace returns the namespace of namespaceOf, which is
// Namespace.Remote for a run on a worker when the registry of this host
// does not hold it.
func sandboxNamespace(ctx context.Context) (storage.Namespace, error) {
	ns, err := namespaceOf(ctx)
	worker, ok := ctx.Value(namespaceKey{}).(workerNamespace)
	if err != nil || !ok {
		return ns, err
	}
	return WorkerNamespace(ctx, ns, worker.registry)
}

// WorkerNamespace returns ns, a namespace that the coordinator or the
// server gives a worker, as Namespace.Remote when registry, the namespace
// registry of the host of the worker, does not hold it: this host cannot
// tell when such a namespace is deleted.
func WorkerNamespace(ctx context.Context, ns storage.Namespace, registry namespace.Registry) (storage.Namespace, error) {
	if ns.ID == "" {
		return ns, nil
	}
	_, err := registry.GetByID(ctx, ns.ID)
	switch {
	case errors.Is(err, namespace.ErrNotFound):
		ns.Remote = true
	case err != nil:
		return storage.Namespace{}, fmt.Errorf("look up namespace %s in the registry of this host: %w", ns.Name, err)
	}
	return ns, nil
}

// onWorker returns err, an error of the sandbox of a step of the run of
// rCtx, with the worker on whose host the sandbox is for a run on a worker.
// The error shows where the run is, and can name this host and commands
// that act on it.
func onWorker(rCtx runtime.Context, err error) error {
	if err == nil || !dispatch.IsRemoteWorkerID(rCtx.WorkerID) {
		return err
	}
	return fmt.Errorf("on the host of the worker %s: %w", rCtx.WorkerID, err)
}

// loginFor returns the login for the registry of ref, which docker steps use
// too: the DAG's registry_auths, or else DOCKER_AUTH_CONFIG.
func loginFor(ctx context.Context, ref string) (image.Login, error) {
	auth, err := docker.NewRegistryAuthManager(docker.RegistryAuthFromContext(ctx)).ResolveAuth(ref)
	switch {
	case err != nil:
		return image.Login{}, err
	case auth == nil:
		return image.Login{}, nil
	case auth.Username != "" || auth.Password != "":
		return image.Login{Username: auth.Username, Password: auth.Password}, nil
	case auth.Auth != "":
		decoded, err := base64.StdEncoding.DecodeString(auth.Auth)
		if err != nil {
			return image.Login{}, fmt.Errorf("the login for the registry of %s: auth is not in base64: %w", ref, err)
		}
		user, password, ok := strings.Cut(string(decoded), ":")
		if !ok {
			return image.Login{}, fmt.Errorf("the login for the registry of %s: auth is not a user and a password", ref)
		}
		return image.Login{Username: user, Password: password}, nil
	case auth.IdentityToken != "" || auth.RegistryToken != "":
		return image.Login{}, fmt.Errorf("the login for the registry of %s has only a token, which a sandbox cannot pull with", ref)
	}
	return image.Login{}, nil
}

// stepVariables returns the variables of the step that its commands get:
// none of the Dagu process, and none of the tools of the DAG, which belong to
// this host (Spec 117, "Environment and User").
func stepVariables(scope *cmnvalue.EnvScope) map[string]string {
	return scope.Except(cmnvalue.EnvSourceOS, cmnvalue.EnvSourceTools).ToMap()
}

// commandEnv returns the environment of a command: the variables of the
// image, then those that the DAG gives the step, built-in ones included, and
// then IS_SANDBOX. A variable replaces the one of the same name before it.
func commandEnv(imageEnv []string, stepEnv map[string]string) []string {
	env := slices.Clone(imageEnv)
	for _, name := range slices.Sorted(maps.Keys(stepEnv)) {
		env = append(env, name+"="+stepEnv[name])
	}
	return append(env, client.SandboxVariable+"=1")
}

// sharesOf returns what a command of the step in its working directory sees
// of the host (Spec 117, "Files"): that folder, the folders of the run's
// artifacts and work, the folder of its output file, and the folders of the
// files of its identities, that of the attempt read-only, as in a container
// (Spec 116, "Containers"). Each comes from Dagu, and none from a variable,
// which a step can set.
func sharesOf(env runtime.Env) []client.Share {
	paths := []string{env.WorkingDir}
	for _, dir := range []string{env.RunArtifactDir, env.RunWorkDir} {
		if dir != "" {
			paths = append(paths, dir)
		}
	}
	if env.OutputFile != "" {
		paths = append(paths, filepath.Dir(env.OutputFile))
	}
	var shares []client.Share
	if id := env.Identity; id != nil && id.AttemptDir != "" {
		shares = append(shares, client.Share{Path: id.AttemptDir, ReadOnly: true})
		if id.ConfigDir != "" {
			paths = append(paths, id.Dir.ConfigPath())
		}
	}
	slices.Sort(paths)
	for _, path := range slices.Compact(paths) {
		shares = append(shares, client.Share{Path: path})
	}
	return shares
}

// makeMountPoints makes the folder at which a sandbox finds each folder of
// shares that comes from another path of this host, when a share above holds
// it: the sandbox cannot make one there that this host does not have. The path
// of the share above follows the rule of folders, and no link below it is
// followed.
func makeMountPoints(folders sandbox.Folders, shares []client.Share) error {
	for _, share := range shares {
		if share.Source == "" {
			continue
		}
		var above client.Share
		var name string
		for _, other := range shares {
			rel, err := filepath.Rel(other.Path, share.Path)
			if err == nil && rel != "." && filepath.IsLocal(rel) && len(other.Path) > len(above.Path) {
				above, name = other, rel
			}
		}
		if above.Path == "" {
			continue
		}
		if err := folders.MkdirAllIn(cmp.Or(above.Source, above.Path), name, mountPointMode); err != nil {
			return fmt.Errorf("make the folder %s, at which the sandbox finds %s: %w", share.Path, share.Source, err)
		}
	}
	return nil
}
