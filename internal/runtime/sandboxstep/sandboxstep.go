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

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/builtin/docker"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
)

const (
	// hostDir is the folder of the sandboxes of a host in its data
	// directory.
	hostDir = "sandboxes"
	// endRunTimeout bounds the wait of the end of a run for the owners of
	// its sandboxes to delete them.
	endRunTimeout = time.Minute
	// excludedDirMode is the mode of an excluded folder that Dagu creates.
	excludedDirMode = 0o750
	// sandboxEnvName is the variable that tells a program that it runs in a
	// sandbox (Spec 117, "Agents").
	sandboxEnvName = "IS_SANDBOX"
)

var errOff = errors.New("sandboxed steps need experimental_sandbox in the configuration of this host")

// errHost is the error of a sandboxed step on a system where the files that
// Dagu opens for it would follow a symbolic link that a program of the
// sandbox put in a shared folder: package sandbox refuses such links only on
// Linux (Spec 117, "Files").
var errHost = fmt.Errorf("sandboxes do not run on %s yet; they run on Linux", goruntime.GOOS)

// Sandbox is the sandbox of one attempt of a step.
type Sandbox struct {
	box *owner.Sandbox
	// env is the whole environment of a command.
	env    []string
	dir    string
	shares []string
	// exclude holds the excluded folders of dir.
	exclude []string
	log     io.Writer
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
// attempt of the step. The working directory of the step must exist. log
// gets the lines of the step's log about the sandbox.
func Open(ctx context.Context, log io.Writer) (*Sandbox, error) {
	cfg := config.GetConfig(ctx)
	if !cfg.SandboxEnabled {
		return nil, errOff
	}
	env := runtime.GetEnv(ctx)
	sb, err := stepSandbox(ctx, env.Step)
	if err != nil {
		return nil, err
	}
	record := runtime.SandboxRecordFrom(ctx)
	record.Asked(sb.Name, sb.Image)
	if sb.Memory > cfg.Sandbox.MaxMemory {
		return nil, fmt.Errorf("the sandbox asks for %s of memory, over the %s of sandbox.max_memory of this host",
			sandbox.FormatSize(sb.Memory), sandbox.FormatSize(cfg.Sandbox.MaxMemory))
	}
	login, err := loginFor(ctx, sb.Image)
	if err != nil {
		return nil, err
	}
	if goruntime.GOOS != "linux" {
		return nil, errHost
	}
	rCtx := runtime.GetDAGContext(ctx)
	box, err := owner.Open(ctx, hostOf(cfg), owner.Request{
		Namespace: namespaceOf(rCtx),
		Run:       ir.NewDAGRunRef(rCtx.DAG.Name, rCtx.DAGRunID),
		Attempt:   rCtx.AttemptID,
		Sandbox:   sb,
		Login:     login,
		Log:       log,
	})
	if err != nil {
		return nil, err
	}
	img, digest := box.Image()
	record.Opened(img, digest.String())
	return &Sandbox{
		box:     box,
		env:     commandEnv(box.Env(), stepVariables(env.Scope)),
		dir:     env.WorkingDir,
		shares:  sharesOf(env),
		exclude: sb.Exclude,
		log:     log,
		record:  record,
		run:     rCtx,
		refused: map[string]bool{},
	}, nil
}

// Command returns a command of the sandbox that runs args in the working
// directory of the step, with its variables. Besides the paths that every
// command of the step sees, it shares extra, absolute paths of the host.
func (s *Sandbox) Command(ctx context.Context, extra []string, args []string) (*guest.Cmd, error) {
	if err := makeExcluded(s.dir, s.exclude); err != nil {
		return nil, err
	}
	cmd, err := s.box.Command(ctx, slices.Concat(s.shares, extra), args[0], args[1:]...)
	if err != nil {
		return nil, err
	}
	cmd.Env = s.env
	cmd.Dir = s.dir
	cmd.Exclude = s.exclude
	cmd.Refused = s.logRefusal
	cmd.Limited = func(l guest.Limit) {
		_, _ = fmt.Fprintln(s.log, l.Text)
		s.record.Limited(l.Kind.String())
	}
	return cmd, nil
}

// Close ends the use of the sandbox by the step. Its commands that still run
// are killed.
func (s *Sandbox) Close() error {
	return s.box.Close()
}

// logRefusal writes a line to the step's log for a refused destination,
// once for each, for up to runtime.MaxSandboxRefusals destinations, and
// records it. The host is in lower case, as the DNS of the sandbox gives a
// name, so a secret in it is masked here whatever its case: the masking of
// the log and of the run status matches a secret only in its own case.
func (s *Sandbox) logRefusal(r guest.Refusal) {
	dest := net.JoinHostPort(strings.ToLower(r.Host), strconv.Itoa(r.Port))
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refused[dest] || len(s.refused) == runtime.MaxSandboxRefusals {
		return
	}
	s.refused[dest] = true
	dest = maskLower(s.run, dest)
	_, _ = fmt.Fprintf(s.log, "The sandbox refused a connection to %s: %s\n", dest, r.Reason)
	s.record.Refused(dest)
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
// (Spec 117, "The Field sandbox"). A sandbox of a run without an image gets
// sandbox.DefaultImage, so that it is the sandbox of a run with that image.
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
	if name == "" {
		img = cmp.Or(img, sandbox.DefaultImage)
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
	ctx, cancel := context.WithTimeout(ctx, endRunTimeout)
	defer cancel()
	rCtx := runtime.GetDAGContext(ctx)
	return owner.EndRun(ctx, hostOf(config.GetConfig(ctx)), namespaceOf(rCtx),
		ir.NewDAGRunRef(rCtx.DAG.Name, rCtx.DAGRunID), rCtx.AttemptID)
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

// hostOf returns how this host runs sandboxes. Every data directory of the
// host shares its sandboxes.
func hostOf(cfg *config.Config) owner.Host {
	return owner.Host{
		Dir:         filepath.Join(cfg.Paths.HostDataDir(), hostDir),
		DenyNetwork: cfg.Sandbox.DenyNetwork,
		MaxDisk:     cfg.Sandbox.MaxDisk,
	}
}

// namespaceOf returns the namespace of the named sandboxes of a run. With
// namespaces off, every run is in the default one.
func namespaceOf(rCtx runtime.Context) string {
	return cmp.Or(rCtx.Namespace, namespace.DefaultName)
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
	// A program that reads a variable takes its first entry, so each name
	// has one.
	var env []string
	index := map[string]int{}
	set := func(name, value string) {
		if i, ok := index[name]; ok {
			env[i] = name + "=" + value
			return
		}
		index[name] = len(env)
		env = append(env, name+"="+value)
	}
	for _, v := range imageEnv {
		name, value, _ := strings.Cut(v, "=")
		set(name, value)
	}
	for _, name := range slices.Sorted(maps.Keys(stepEnv)) {
		set(name, stepEnv[name])
	}
	set(sandboxEnvName, "1")
	return env
}

// sharesOf returns the paths of the host that every command of the step sees
// (Spec 117, "Files"): its working directory, the folders of the run's
// artifacts and work, the folder of its output file, and the folders of the
// files of its identities. Each comes from Dagu, and none from a variable,
// which a step can set.
func sharesOf(env runtime.Env) []string {
	shares := []string{env.WorkingDir}
	for _, dir := range []string{env.RunArtifactDir, env.RunWorkDir} {
		if dir != "" {
			shares = append(shares, dir)
		}
	}
	if env.OutputFile != "" {
		shares = append(shares, filepath.Dir(env.OutputFile))
	}
	if id := env.Identity; id != nil && id.AttemptDir != "" {
		shares = append(shares, id.AttemptDir)
		if id.ConfigDir != "" {
			shares = append(shares, id.Dir.ConfigPath())
		}
	}
	slices.Sort(shares)
	return slices.Compact(shares)
}

// makeExcluded makes each excluded folder of dir that does not exist, and
// fails at one that is a file or a symbolic link (Spec 117, "Excluded
// Folders"). No path through a symbolic link is followed.
func makeExcluded(dir string, exclude []string) error {
	for _, entry := range exclude {
		if err := sandbox.MkdirAll(filepath.Join(dir, entry), excludedDirMode); err != nil {
			return fmt.Errorf("make the excluded folder %s: %w", entry, err)
		}
	}
	return nil
}
