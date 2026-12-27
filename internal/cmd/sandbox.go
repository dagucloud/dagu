// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/platform"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

var (
	sandboxJSONFlag = commandLineFlag{
		name:   "json",
		usage:  "Print the sandboxes as JSON",
		isBool: true,
	}
	sandboxImageFlag = commandLineFlag{
		name:  "image",
		usage: "Image to make the sandbox from when there is none; a sandbox made from another image is refused",
	}
)

// shellSignals are the signals that dagu sandbox shell passes on to its
// command: those that would end it on the host.
var shellSignals = []os.Signal{syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM, syscall.SIGHUP}

// Sandbox returns the command group that checks this host for sandboxes,
// lists, opens, stops, and deletes its named sandboxes, and signs agent CLIs
// in for them (Spec 117, "Commands"). Its summary says that sandboxes are in
// beta. Where this dagu never starts a sandbox, as on Windows, the group
// offers check alone, which says why. The other commands are left out of
// the help there, and still answer as on any host.
func Sandbox() *cobra.Command {
	cmd := NewCommand(&cobra.Command{
		Use:   "sandbox",
		Short: "Check this host for sandboxes, manage them, and sign agent CLIs in (beta)",
		Args:  cobra.NoArgs,
	}, nil, func(ctx *Context, _ []string) error {
		return ctx.Command.Help()
	})
	manage := []*cobra.Command{
		sandboxLsCommand(), sandboxShellCommand(), sandboxStopCommand(), sandboxRmCommand(),
		sandboxSignInCommand(), sandboxSignOutCommand(),
	}
	if platform.Unsupported() != nil {
		cmd.Short = "Say whether this host can run sandboxes (beta)"
		for _, c := range manage {
			c.Hidden = true
		}
	}
	cmd.AddCommand(sandboxCheckCommand())
	cmd.AddCommand(manage...)
	return cmd
}

// findsSandboxNamespace reports whether commandName names a command of
// sandboxes that finds its namespace with sandboxNamespace, and so also
// takes one that the registry of this host does not hold.
func findsSandboxNamespace(commandName string) bool {
	switch commandName {
	case "sandbox ls", "sandbox shell", "sandbox stop", "sandbox rm", "sandbox sign-in", "sandbox sign-out":
		return true
	default:
		return false
	}
}

// sandboxNamespace returns the namespace of the sandboxes that a command of
// findsSandboxNamespace addresses, as other commands find it, and whether it
// no longer exists. --namespace or DAGU_NAMESPACE may also name a namespace
// that the registry of this host does not hold while sandboxes of it stay on
// this host:
//
//   - With takesDeleted, the ID of a deleted namespace: deleting a namespace
//     leaves its sandboxes, which only a person deletes, and a namespace
//     created again under its name has another ID. The name of such a
//     namespace fails with an error that tells where its ID is.
//   - The name or the ID of a namespace whose run on a worker made a sandbox
//     here, which the registry of a worker does not hold.
func sandboxNamespace(ctx *Context, takesDeleted bool) (ns storage.Namespace, deleted bool, err error) {
	if !ctx.Config.NamespacesEnabled {
		return storage.Namespace{Name: namespace.DefaultName}, false, nil
	}
	name := namedNamespace(ctx.Command)
	if name == "" {
		p, err := addressedNamespace(ctx, ctx.Command, ctx.Config, ctx.serverStores.DAGOwners())
		return storage.NamespaceOf(p), false, err
	}
	registry := namespaceregistry.New(ctx.Config.Paths.DataDir)
	p, err := registeredNamespace(ctx, registry, name)
	if !errors.Is(err, namespace.ErrNotFound) {
		return storage.NamespaceOf(p), false, err
	}
	exists, err := namespaceIDs(ctx, registry)
	if err != nil {
		return storage.Namespace{}, false, err
	}
	infos, err := storage.List(ctx, sandboxstep.HostOf(ctx.Config))
	if err != nil {
		return storage.Namespace{}, false, err
	}
	unknown := slices.DeleteFunc(infos, func(info storage.Info) bool {
		return info.Namespace.ID == "" || exists[info.Namespace.ID] || !info.Namespace.Remote && !takesDeleted
	})
	if i := slices.IndexFunc(unknown, func(info storage.Info) bool { return info.Namespace.ID == name }); i >= 0 {
		return unknown[i].Namespace, !unknown[i].Namespace.Remote, nil
	}
	var remote []storage.Namespace
	for _, info := range unknown {
		if info.Namespace.Remote && strings.EqualFold(info.Namespace.Name, name) && !slices.Contains(remote, info.Namespace) {
			remote = append(remote, info.Namespace)
		}
	}
	switch {
	case len(remote) == 1:
		return remote[0], false, nil
	case len(remote) > 1:
		return storage.Namespace{}, false, sharedNameError(ctx.Command, name, remote)
	case slices.ContainsFunc(unknown, func(info storage.Info) bool { return strings.EqualFold(info.Namespace.Name, name) }):
		return storage.Namespace{}, false, deletedNamespaceError(ctx.Command, name)
	}
	return storage.Namespace{}, false, unknownNamespaceError(ctx.Command, name)
}

// sharedNameError is the error of a command of sandboxes that gives a name of
// more than one of namespaces, whose runs on workers made sandboxes on this
// host, as a namespace created again under the name of a deleted one has.
// The command reaches them by their IDs alone.
func sharedNameError(cmd *cobra.Command, name string, namespaces []storage.Namespace) error {
	_, source := namespaceSource(cmd)
	ids := make([]string, len(namespaces))
	for i, ns := range namespaces {
		ids[i] = ns.ID
	}
	return fmt.Errorf("namespace %q, which %s names, is the name of more than one namespace whose runs on workers made sandboxes on this host, with the IDs %s; %s takes the ID of the one meant",
		name, source, strings.Join(ids, ", "), source)
}

// deletedNamespaceError is the error of a command of sandboxes that gives the
// name of a deleted namespace whose sandboxes stay on this host. The command
// reaches them by the ID of that namespace alone.
func deletedNamespaceError(cmd *cobra.Command, name string) error {
	_, source := namespaceSource(cmd)
	return fmt.Errorf("namespace %q does not exist; %s names it. A deleted namespace of that name has sandboxes on this host: run \"dagu sandbox ls\" to see its ID, which %s takes", name, source, source)
}

// namespaceIDs returns the IDs of the namespaces of registry.
func namespaceIDs(ctx context.Context, registry namespace.Registry) (map[string]bool, error) {
	list, err := registry.List(ctx)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]bool, len(list))
	for _, p := range list {
		ids[p.ID] = true
	}
	return ids, nil
}

func sandboxCheckCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "check",
		Short: "Say whether this host can run sandboxes",
		Long: `Say whether this host can run sandboxes. If it cannot, list what it lacks,
with the commands that add it, and exit with 1.`,
		Args: cobra.NoArgs,
	}, nil, func(ctx *Context, _ []string) error {
		if err := client.Check(sandboxstep.HostOf(ctx.Config)); err != nil {
			return err
		}
		_, err := fmt.Fprintln(ctx.Command.OutOrStdout(), "This host can run sandboxes.")
		return err
	})
}

func sandboxLsCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "ls",
		Short: "List the named sandboxes of this host",
		Long: `List the named sandboxes of this host, with their states, images, the CPUs,
memory, and disk with which each started last, the space each takes, and last
use. While namespaces are on, it lists those of every namespace unless
--namespace or DAGU_NAMESPACE names one; the current directory does not narrow
it.

--json prints a list, empty when there is no sandbox, with the image digest and
the steps that use each now.`,
		Args: cobra.NoArgs,
	}, []commandLineFlag{sandboxJSONFlag}, runSandboxLs)
}

func runSandboxLs(ctx *Context, _ []string) error {
	asJSON, err := ctx.Command.Flags().GetBool(sandboxJSONFlag.name)
	if err != nil {
		return err
	}
	infos, err := storage.List(ctx, sandboxstep.HostOf(ctx.Config))
	if err != nil {
		return err
	}
	var scope string
	if !ctx.Config.NamespacesEnabled || namedNamespace(ctx.Command) != "" {
		ns, deleted, err := sandboxNamespace(ctx, true)
		if err != nil {
			return err
		}
		infos = slices.DeleteFunc(infos, func(info storage.Info) bool { return info.Namespace.ID != ns.ID })
		scope = namespaceLabel(ns, deleted)
	}
	var exists map[string]bool
	if ctx.Config.NamespacesEnabled {
		if exists, err = namespaceIDs(ctx, namespaceregistry.New(ctx.Config.Paths.DataDir)); err != nil {
			return err
		}
	}
	deletedID := func(ns storage.Namespace) string {
		if ns.ID == "" || exists[ns.ID] || ns.Remote {
			return ""
		}
		return ns.ID
	}
	slices.SortFunc(infos, func(x, y storage.Info) int {
		return cmp.Or(cmp.Compare(x.Namespace.Name, y.Namespace.Name),
			cmp.Compare(deletedID(x.Namespace), deletedID(y.Namespace)),
			cmp.Compare(x.Name, y.Name))
	})
	out := ctx.Command.OutOrStdout()
	if asJSON {
		return writeSandboxesJSON(out, infos, ctx.Config.NamespacesEnabled, deletedID)
	}
	if len(infos) == 0 {
		if ctx.Quiet {
			return nil
		}
		message := "No sandboxes"
		if ctx.Config.NamespacesEnabled && scope != "" {
			message += " in namespace " + scope
		}
		_, err := fmt.Fprintln(out, message)
		return err
	}
	return writeSandboxesTable(out, infos, ctx.Config.NamespacesEnabled, deletedID)
}

// writeSandboxesJSON writes infos as a list. With withNamespace, each item
// names its namespace, and has the ID that deletedID returns for one that
// no longer exists.
func writeSandboxesJSON(out io.Writer, infos []storage.Info, withNamespace bool, deletedID func(storage.Namespace) string) error {
	type use struct {
		DAG          string `json:"dag"`
		Step         string `json:"step"`
		RootDAG      string `json:"rootDag"`
		RootDAGRunID string `json:"rootDagRunId"`
	}
	type item struct {
		Namespace string `json:"namespace,omitempty"`
		// DeletedNamespaceID is the ID of a namespace that no longer exists,
		// which --namespace takes.
		DeletedNamespaceID string `json:"deletedNamespaceId,omitempty"`
		Name               string `json:"name"`
		State              string `json:"state"`
		Image              string `json:"image"`
		Digest             string `json:"digest"`
		// CPUs, Memory, and Disk are left out before the sandbox first
		// started; Size and LastUsed before Dagu measured or used it.
		CPUs     int    `json:"cpus,omitempty"`
		Memory   int64  `json:"memory,omitempty"`
		Disk     int64  `json:"disk,omitempty"`
		Size     int64  `json:"size,omitempty"`
		LastUsed string `json:"lastUsed,omitempty"`
		Uses     []use  `json:"uses"`
		// Unsaved tells why the kept files of a stopped sandbox may lack
		// changes that steps made.
		Unsaved string `json:"unsaved,omitempty"`
	}
	items := make([]item, 0, len(infos))
	for _, info := range infos {
		it := item{
			Name:    info.Name,
			State:   string(info.State),
			Image:   info.Image,
			Digest:  info.Digest.String(),
			CPUs:    info.CPUs,
			Memory:  info.Memory,
			Disk:    info.Disk,
			Size:    info.Size,
			Uses:    make([]use, 0, len(info.Uses)),
			Unsaved: info.Unsaved,
		}
		if withNamespace {
			it.Namespace, it.DeletedNamespaceID = info.Namespace.Name, deletedID(info.Namespace)
		}
		if !info.LastUsed.IsZero() {
			it.LastUsed = info.LastUsed.UTC().Format(time.RFC3339)
		}
		for _, u := range info.Uses {
			it.Uses = append(it.Uses, use{DAG: u.DAG, Step: u.Step, RootDAG: u.Run.Name, RootDAGRunID: u.Run.ID})
		}
		items = append(items, it)
	}
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(items)
}

// writeSandboxesTable writes infos as a table. withNamespace adds the
// column NAMESPACE, which also gives the ID that deletedID returns for a
// namespace that no longer exists.
func writeSandboxesTable(out io.Writer, infos []storage.Info, withNamespace bool, deletedID func(storage.Namespace) string) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	header := "NAME\tSTATE\tIMAGE\tCPUS\tMEMORY\tDISK\tSIZE\tLAST USED"
	if withNamespace {
		header = "NAMESPACE\t" + header
	}
	if _, err := fmt.Fprintln(w, header); err != nil {
		return err
	}
	for _, info := range infos {
		cpus, memory, disk, size, used := "-", "-", "-", "-", "-"
		if info.CPUs > 0 {
			cpus, memory, disk = strconv.Itoa(info.CPUs), sandbox.FormatSize(info.Memory), sandbox.FormatSize(info.Disk)
		}
		if info.Size > 0 {
			size = sandbox.FormatSize(info.Size)
		}
		if !info.LastUsed.IsZero() {
			used = info.LastUsed.Local().Format(time.DateTime)
		}
		row := strings.Join([]string{info.Name, string(info.State), info.Image, cpus, memory, disk, size, used}, "\t")
		if withNamespace {
			row = namespaceLabel(info.Namespace, deletedID(info.Namespace) != "") + "\t" + row
		}
		if _, err := fmt.Fprintln(w, row); err != nil {
			return err
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	// Why the kept files of a stopped sandbox may lack changes is too long
	// for a column.
	sep := "\n"
	for _, info := range infos {
		if info.Unsaved == "" {
			continue
		}
		name := info.Name
		if withNamespace {
			name += " of namespace " + namespaceLabel(info.Namespace, deletedID(info.Namespace) != "")
		}
		if _, err := fmt.Fprintf(out, "%sThe kept files of %s may lack changes that steps made: %s.\n", sep, name, info.Unsaved); err != nil {
			return err
		}
		sep = ""
	}
	return nil
}

func sandboxShellCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "shell <name> [-- <command>...]",
		Short: "Run a shell, or a command, in a sandbox",
		Long: `Run the shell of root, or the command, in the named sandbox, in /root, and exit
with its exit code, or 128 and the number of the signal that ended it. On a
terminal it gets a terminal of its own, which follows the size of this one;
otherwise its input, output, and error output are those of dagu.

If there is no sandbox of the name, it makes one with the defaults of this host,
from the image of --image if it is given, and says so. It takes a sandbox that
runs or is stopped with the settings that it has, but sandbox.deny_network of
this host.

The shell finds the agent CLIs that Dagu downloaded on this host, after the
programs of the image. A command that is the program of an agent CLI whose build
Dagu knows, such as copilot, gets that build when the sandbox lacks the CLI, as a
step does, so that a person can sign the CLI in, also before a step used the
sandbox:

  dagu sandbox shell dev -- copilot`,
		Args: sandboxShellArgs,
	}, []commandLineFlag{sandboxImageFlag}, runSandboxShell)
}

// sandboxShellArgs requires the name of the sandbox before the command.
func sandboxShellArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 || cmd.ArgsLenAtDash() == 0 {
		return errors.New("requires the name of the sandbox before the command")
	}
	return nil
}

func runSandboxShell(ctx *Context, args []string) error {
	image, err := ctx.StringParam(sandboxImageFlag.name)
	if err != nil {
		return err
	}
	name := args[0]
	// A shell opens in a namespace that exists, and in no deleted one.
	ns, _, err := sandboxNamespace(ctx, false)
	if err != nil {
		return err
	}
	sb, err := sandboxstep.OpenShell(ctx, sandboxstep.HostOf(ctx.Config), client.ShellRequest{
		Namespace: ns,
		Name:      name,
		Image:     image,
		Log:       ctx.Command.ErrOrStderr(),
	})
	if err != nil {
		return fmt.Errorf("open sandbox %s: %w", sandboxLabel(ctx, ns, false, name), err)
	}
	defer func() { _ = sb.Close() }()
	err = runShell(func(vars []string) (*guest.Cmd, error) {
		return sb.Shell(ctx, vars, args[1:]...)
	}, os.Stdin, os.Stdout, os.Stderr)
	return exitStatusOf(ctx, err)
}

// exitStatusOf returns err, the end of a command in a sandbox that runShell
// ran, with the exit status of dagu: that of the command, or 128 and the
// number of the signal that ended it.
func exitStatusOf(ctx *Context, err error) error {
	exit, ok := errors.AsType[*guest.ExitError](err)
	if !ok {
		return err
	}
	// The command told what failed, as on the host.
	ctx.Command.SilenceErrors = true
	status := exit.Code
	if exit.Signal != "" {
		status = 128 + exit.SignalNumber
	}
	return &exitStatusError{code: status, err: err}
}

// runShell runs the command of a person in a sandbox, which command returns
// with vars added to its variables. It gives the command a terminal when
// stdin and stdout are terminals, and holds stdin in raw mode until the
// command ended, and otherwise passes them as they are. It passes on the
// signals that would end the command on the host.
func runShell(command func(vars []string) (*guest.Cmd, error), stdin, stdout, stderr *os.File) error {
	in, out := int(stdin.Fd()), int(stdout.Fd())
	tty := term.IsTerminal(in) && term.IsTerminal(out)
	var vars []string
	if tty {
		vars = append(vars, "TERM="+cmp.Or(os.Getenv("TERM"), "xterm-256color"))
	}
	cmd, err := command(vars)
	if err != nil {
		return err
	}
	cmd.Stdin, cmd.Stdout = stdin, stdout
	// Raw mode needs a carriage return before each new line.
	newline := "\n"
	if tty {
		size, err := terminalSize(out)
		if err != nil {
			return err
		}
		cmd.Terminal = &size
		newline = "\r\n"
	} else {
		cmd.Stderr = stderr
	}
	cmd.Limited = func(l guest.Limit) { _, _ = fmt.Fprint(stderr, l.Text, newline) }
	cmd.Refused = func(r guest.Refusal) {
		_, _ = fmt.Fprintf(stderr, "The sandbox refused a connection to %s:%d: %s%s", r.Host, r.Port, r.Reason, newline)
	}
	notify := slices.Clone(shellSignals)
	if tty {
		notify = append(notify, resizeSignals...)
	}
	// One place for each signal, so that none waits behind another.
	signals := make(chan os.Signal, len(notify))
	signal.Notify(signals, notify...)
	defer signal.Stop(signals)
	if tty {
		state, err := term.MakeRaw(in)
		if err != nil {
			return err
		}
		defer func() { _ = term.Restore(in, state) }()
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case err := <-done:
			return err
		case sig := <-signals:
			if !slices.Contains(resizeSignals, sig) {
				_ = cmd.Signal(sig)
			} else if size, err := terminalSize(out); err == nil {
				_ = cmd.Resize(size)
			}
		}
	}
}

// terminalSize returns the size of the terminal fd.
func terminalSize(fd int) (guest.TerminalSize, error) {
	cols, rows, err := term.GetSize(fd)
	switch {
	case err != nil:
		return guest.TerminalSize{}, fmt.Errorf("read the size of the terminal: %w", err)
	case rows < 1 || cols < 1:
		return guest.TerminalSize{}, fmt.Errorf("the terminal reports no size, but %d rows and %d columns", rows, cols)
	}
	return guest.TerminalSize{Rows: uint16(min(rows, math.MaxUint16)), Cols: uint16(min(cols, math.MaxUint16))}, nil //nolint:gosec // bounded above
}

func sandboxStopCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "stop <name>",
		Short: "Stop a sandbox and keep its files",
		Long: `Stop the named sandbox and keep its files. It fails, and changes nothing, while
a step or a shell uses the sandbox or waits for it. The sandbox saves its files
before it stops, which can take minutes; the command waits until it stopped,
and says so when that takes a moment.`,
		Args: cobra.ExactArgs(1),
	}, nil, func(ctx *Context, args []string) error {
		ns, deleted, err := sandboxNamespace(ctx, true)
		if err != nil {
			return err
		}
		label := sandboxLabel(ctx, ns, deleted, args[0])
		ending, err := client.Stop(ctx, sandboxstep.HostOf(ctx.Config), ns, args[0])
		if err == nil {
			err = awaitSandboxEnd(ctx, ending, ctx.Command.ErrOrStderr(), "Sandbox "+label+" saves its files and stops.")
		}
		if err != nil {
			return fmt.Errorf("stop sandbox %s: %w", label, err)
		}
		_, err = fmt.Fprintf(ctx.Command.OutOrStdout(), "Stopped sandbox %s.\n", label)
		return err
	})
}

func sandboxRmCommand() *cobra.Command {
	return NewCommand(&cobra.Command{
		Use:   "rm <name>",
		Short: "Delete a sandbox and its files",
		Long: `Delete the named sandbox and its files, sign-ins included. The next step that
uses the name makes the sandbox again. It fails, and changes nothing, while a
step or a shell uses the sandbox or waits for it.`,
		Args: cobra.ExactArgs(1),
	}, nil, func(ctx *Context, args []string) error {
		ns, deleted, err := sandboxNamespace(ctx, true)
		if err != nil {
			return err
		}
		label := sandboxLabel(ctx, ns, deleted, args[0])
		ending, err := client.Delete(ctx, sandboxstep.HostOf(ctx.Config), ns, args[0])
		if err == nil {
			err = awaitSandboxEnd(ctx, ending, ctx.Command.ErrOrStderr(), "Sandbox "+label+" stops, and Dagu deletes its files.")
		}
		if err != nil {
			return fmt.Errorf("delete sandbox %s: %w", label, err)
		}
		_, err = fmt.Fprintf(ctx.Command.OutOrStdout(), "Deleted sandbox %s.\n", label)
		return err
	})
}

// sandboxEndNote is how long dagu sandbox stop and rm wait for the end of
// the sandbox before they say why they wait.
const sandboxEndNote = time.Second

// awaitSandboxEnd waits until ending ended, and tells log why it waits,
// with why, once that takes sandboxEndNote.
func awaitSandboxEnd(ctx context.Context, ending client.Ending, log io.Writer, why string) error {
	moment, cancel := context.WithTimeout(ctx, sandboxEndNote)
	defer cancel()
	err := ending.Wait(moment)
	if moment.Err() == nil || ctx.Err() != nil {
		return err
	}
	if _, err := fmt.Fprintln(log, why); err != nil {
		return err
	}
	return ending.Wait(ctx)
}

// sandboxLabel names the sandbox name of the namespace ns, with the
// namespace while namespaces are on.
func sandboxLabel(ctx *Context, ns storage.Namespace, deleted bool, name string) string {
	if ctx.Config.NamespacesEnabled {
		return name + " of namespace " + namespaceLabel(ns, deleted)
	}
	return name
}

// namespaceLabel names the namespace ns, and a deleted one also by its ID,
// which tells it from a namespace of the same name and which --namespace
// takes.
func namespaceLabel(ns storage.Namespace, deleted bool) string {
	if deleted {
		return fmt.Sprintf("%s (deleted, ID %s)", ns.Name, ns.ID)
	}
	return ns.Name
}
