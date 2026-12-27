// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandboxstep

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/sandbox/clicache"
	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

const (
	// signInRun names the DAG run of the sandbox of a sign-in, which is a
	// run of its own, with an ID of its own.
	signInRun = "sign-in"
	// signInDir is where the sign-in of a CLI runs: the home of root, where
	// a shell starts.
	signInDir = "/root"
)

// SignIn is what a command of an agent CLI gets of the sign-in that Dagu
// keeps for the CLI in a namespace on this host (Spec 117, "Agents"): the
// folder of the sign-in, and the variable that names it or the links to
// the files of the credential in it. A command that gets none has neither.
type SignIn struct {
	// Own names the variable of agentcli.Sandbox.CredentialVars by which
	// the step gives the CLI a credential of its own, which takes the place
	// of a sign-in that Dagu keeps, or is "".
	Own    string
	Env    []string
	Shares []client.Share
	Links  []guest.Link
}

// Given reports whether the command gets the sign-in.
func (in SignIn) Given() bool { return len(in.Shares) > 0 }

// SignIn returns what a command of the agent CLI cli of the step gets of
// the sign-in that Dagu keeps for the CLI in the namespace of the step. A
// command gets it only while the namespace has it, and not when its step
// gives the CLI a credential of its own; nor does one of a CLI that Dagu
// signs in for no step. The caller asks only for a command without a model
// connection.
func (s *Sandbox) SignIn(cli *agentcli.CLI) (SignIn, error) {
	if cli == nil || cli.Sandbox == nil || cli.Sandbox.SignIn == nil {
		return SignIn{}, nil
	}
	for _, name := range cli.Sandbox.CredentialVars() {
		if s.stepEnv[name] != "" {
			return SignIn{Own: name}, nil
		}
	}
	in, err := s.signIn(cli)
	return in, onWorker(s.run, err)
}

// signIn is SignIn for a step that gives the CLI no credential of its own.
func (s *Sandbox) signIn(cli *agentcli.CLI) (SignIn, error) {
	signedIn, err := storage.SignedIn(s.host, s.namespace, cli.Name)
	if err != nil || !signedIn {
		return SignIn{}, err
	}
	dir, err := storage.SignInDir(s.host, s.namespace, cli.Name)
	if err != nil {
		return SignIn{}, err
	}
	return reach(cli.Sandbox.SignIn, dir, s.env)
}

// reach returns how a command of a CLI that signs in as in, with the
// variables env, reaches the credential in dir, the folder of the sign-in:
// the folder, and the variable of in that names it, or a link at each file
// of the credential in the folder of the CLI, which env names.
func reach(in *agentcli.SignIn, dir string, env []string) (SignIn, error) {
	out := SignIn{Shares: []client.Share{{Path: dir}}}
	if in.Env != "" {
		out.Env = []string{in.Env + "=" + dir}
		return out, nil
	}
	home := cmp.Or(valueOf(env, in.Home), path.Join(valueOf(env, "HOME"), in.HomeDir))
	if !path.IsAbs(home) {
		return SignIn{}, fmt.Errorf("the folder of the CLI in the sandbox, %q, is not an absolute path", home)
	}
	for _, name := range in.Files {
		out.Links = append(out.Links, guest.Link{Path: path.Join(home, name), Target: filepath.Join(dir, name)})
	}
	return out, nil
}

// NotSignedIn returns how a person gives the agent CLI cli of the step,
// which runs as binary and said that it has no sign-in and no key, one of
// them, after its command got in of the sign-in that Dagu keeps, or "" when
// the step gave it a credential other than a folder. It records the CLI
// where signing it in for the namespace of the step, on the host of Worker,
// helps.
func (s *Sandbox) NotSignedIn(cli *agentcli.CLI, binary string, in SignIn) string {
	key := cli.Sandbox.KeyEnv
	var where string
	if worker := s.Worker(); worker != "" {
		where = " on the host of the worker " + worker
	}
	if cli.Sandbox.SignIn == nil {
		if shell := s.shellCommand(binary); shell != "" {
			return fmt.Sprintf("%s has no sign-in and no key in the sandbox: sign it in with %q%s, or give the step its API key in %s, in env or secrets",
				binary, shell, where, key)
		}
		return fmt.Sprintf("%s has no sign-in and no key in the sandbox: give the step its API key in %s, in env or secrets, or name the sandbox and sign %s in with \"dagu sandbox shell NAME -- %s\"%s",
			binary, key, binary, binary, where)
	}
	signIn := s.signInCommand(cli.Name)
	switch {
	case slices.Contains(cli.Sandbox.SignIn.FolderVars(), in.Own):
		return fmt.Sprintf("%s has no sign-in in the folder that the step names in %s: sign it in there, or leave %s out of the step to use the sign-in of %q%s",
			binary, in.Own, in.Own, signIn, where)
	case in.Own != "":
		// The step gave the CLI its key, a token, or another provider:
		// the error of the CLI says what failed.
		return ""
	}
	s.record.NotSignedIn(cli.Name)
	if in.Given() {
		return fmt.Sprintf("%s found no sign-in, although Dagu gave it the one of the namespace: sign it in again with %q%s, or update the %s of the image",
			binary, signIn, where, binary)
	}
	return fmt.Sprintf("%s has no sign-in and no key: sign it in with %q%s, or give the step its API key in %s, in env or secrets",
		binary, signIn, where, key)
}

// signInCommand returns the command by which a person signs the agent CLI
// cli in for the namespace of the step, on the host of Worker.
func (s *Sandbox) signInCommand(cli string) string {
	words := []string{"dagu", "sandbox", "sign-in"}
	switch {
	case !s.host.Namespaces || s.namespace.Name == namespace.DefaultName:
	case s.namespace.Remote:
		// The registry of the host of the worker does not hold the
		// namespace, so the command there knows it by its ID alone.
		words = append(words, "--namespace", s.namespace.ID)
	default:
		words = append(words, "--namespace", s.namespace.Name)
	}
	return strings.Join(append(words, cli), " ")
}

// valueOf returns the value of the variable name in env, or "" when env
// has none. The last entry for a name applies.
func valueOf(env []string, name string) string {
	for _, v := range slices.Backward(env) {
		if value, ok := strings.CutPrefix(v, name+"="); ok {
			return value
		}
	}
	return ""
}

// SignInRequest asks for a sandbox in which a person signs an agent CLI in.
type SignInRequest struct {
	Namespace storage.Namespace
	// CLI is the name of the agent CLI.
	CLI string
	// Log gets the lines about the sandbox, such as a pull and a download
	// of the CLI.
	Log io.Writer
}

// SignInSandbox is a sandbox of its own, from the default image, in which a
// person signs an agent CLI in for the steps of a namespace on this host
// (Spec 117, "Agents"). The CLI writes its credential in the folder of a
// pending sign-in, which Close puts in place of the sign-in of the
// namespace. So a sign-in that ends without a credential leaves that one as
// it was, and a CLI that logs out before it signs in, as codex does, can
// neither remove it nor revoke it.
type SignInSandbox struct {
	box *client.Sandbox
	// host runs the sandbox, which Close deletes as the end of the run of
	// run and attempt.
	host    storage.Host
	ns      storage.Namespace
	run     ir.DAGRunRef
	attempt string
	args    []string
	// program runs the CLI: its name in the image, or the path of the
	// build of build.
	program string
	build   *clicache.Held
	// pending is the folder in which the CLI writes its credential, which
	// the variable folderVar names, and tools the folder of build.
	pending   *storage.PendingSignIn
	folderVar string
	tools     []client.Share
	// signedIn tells that Close kept a credential.
	signedIn bool
}

// OpenSignIn opens a new sandbox on host for req, and adds the CLI to it, as
// for a step, when the image lacks it. Close deletes the sandbox.
func OpenSignIn(ctx context.Context, host storage.Host, req SignInRequest) (_ *SignInSandbox, err error) {
	c, ok := agentcli.Lookup(req.CLI)
	if !ok || c.Sandbox == nil || c.Sandbox.SignIn == nil {
		return nil, fmt.Errorf("%w: %q", storage.ErrNoSignIn, req.CLI)
	}
	// The CLI runs in the built-in image, whose C library Dagu knows,
	// whatever the defaults of the host are.
	defaults, err := host.BuiltInDefaults()
	if err != nil {
		return nil, err
	}
	login, err := loginFor(ctx, defaults.Image)
	if err != nil {
		return nil, err
	}
	pending, err := storage.StartSignIn(host, req.Namespace, c.Name)
	if err != nil {
		return nil, err
	}
	s := &SignInSandbox{
		host:    host,
		ns:      req.Namespace,
		run:     ir.DAGRunRef{Name: signInRun, ID: uuid.NewString()},
		attempt: "1",
		args:    c.Sandbox.SignIn.Args,
		program: c.Harness.Binary,
		pending: pending,
		// The CLI writes its credential in the folder of this variable:
		// the one of the credential alone, or else its own.
		folderVar: cmp.Or(c.Sandbox.SignIn.Env, c.Sandbox.SignIn.Home),
	}
	s.box, err = client.Open(ctx, host, client.Request{
		Namespace: req.Namespace,
		Run:       s.run,
		Attempt:   s.attempt,
		Defaults:  defaults,
		Login:     login,
		Log:       req.Log,
	})
	if err != nil {
		_, endErr := pending.End()
		return nil, errors.Join(err, s.endRun(), endErr)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.Close())
		}
	}()
	probe, err := s.box.Shell(ctx, nil, nil, s.program)
	if err != nil {
		return nil, err
	}
	paths, libc, err := lookUp(probe, s.program)
	if err != nil {
		return nil, fmt.Errorf("look for %s in the sandbox: %w", s.program, err)
	}
	if paths[0] == "" {
		if s.build, err = fetchCLI(ctx, host, req.Namespace, s.program, libc, req.Log); err != nil {
			return nil, err
		}
		s.program = s.build.Program
		s.tools = []client.Share{{Path: filepath.Dir(s.build.Program), ReadOnly: true}}
	}
	return s, nil
}

// Command returns the command that signs the CLI in, in the home of root.
// Of the host, it sees the folder of the pending sign-in, and the build of
// the CLI that Dagu added. It has the variables of a command of a step
// without variables of its own, the variable that names that folder, then
// vars, such as TERM. The caller sets the terminal, the input, and the
// output.
func (s *SignInSandbox) Command(ctx context.Context, vars []string) (*guest.Cmd, error) {
	shares := slices.Concat([]client.Share{{Path: s.pending.Dir}}, s.tools)
	cmd, err := s.box.Command(ctx, client.Access{Shares: shares}, s.program, s.args...)
	if err != nil {
		return nil, err
	}
	cmd.Env = slices.Concat(commandEnv(s.box.Env(), nil), []string{s.folderVar + "=" + s.pending.Dir}, vars)
	cmd.Dir = signInDir
	return cmd, nil
}

// SignedIn reports whether Close put a credential that the CLI wrote in
// place of the sign-in of the namespace.
func (s *SignInSandbox) SignedIn() bool { return s.signedIn }

// Close ends the use of the sandbox, whose commands that still run are
// killed, and deletes it. Then it puts the credential that the CLI wrote,
// if any, in place of the sign-in of the namespace, and releases the build
// of the CLI.
func (s *SignInSandbox) Close() error {
	err := errors.Join(s.box.Close(), s.endRun())
	signedIn, endErr := s.pending.End()
	s.signedIn = signedIn
	err = errors.Join(err, endErr)
	if s.build != nil {
		err = errors.Join(err, s.build.Release())
	}
	return err
}

// endRun deletes the sandbox, as the end of a DAG run deletes its own.
func (s *SignInSandbox) endRun() error {
	ctx, cancel := context.WithTimeout(context.Background(), endRunTimeout)
	defer cancel()
	return storage.EndRun(ctx, s.host, s.ns, s.run, s.attempt)
}
