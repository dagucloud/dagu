// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// SignIn is whether an agent CLI that a person can sign in for the steps of
// a namespace has a sign-in on a host (Spec 117, "Agents"). The folder of a
// sign-in holds the credential of the CLI and the locks under which the CLI
// renews it.
type SignIn struct {
	// CLI is the name of the agent CLI.
	CLI string
	// SignedIn tells that its folder holds each file of its credential.
	SignedIn bool
}

// SignInDir returns the folder in which the agent CLI cli keeps the sign-in
// of a person for the namespace ns on host, and makes it when there is
// none. Only the user of Dagu can open it.
func SignInDir(host Host, ns Namespace, cli string) (string, error) {
	if _, err := signInOf(cli); err != nil {
		return "", err
	}
	dir, err := signInPath(host, ns, cli)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return "", fmt.Errorf("make the folder of the sign-in of %s: %w", cli, err)
	}
	return dir, nil
}

// SignedIn reports whether the agent CLI cli has a sign-in for ns on host.
// It opens none of its files.
func SignedIn(host Host, ns Namespace, cli string) (bool, error) {
	in, err := signInOf(cli)
	if err != nil {
		return false, err
	}
	dir, err := signInPath(host, ns, cli)
	if err != nil {
		return false, err
	}
	signedIn, err := holds(dir, in.Files)
	if err != nil {
		return false, fmt.Errorf("read the sign-in of %s: %w", cli, err)
	}
	return signedIn, nil
}

// SignIns returns, for each agent CLI that a person can sign in, by name,
// whether it has a sign-in for ns on host.
func SignIns(host Host, ns Namespace) ([]SignIn, error) {
	var list []SignIn
	for _, cli := range agentcli.All() {
		if cli.Sandbox == nil || cli.Sandbox.SignIn == nil {
			continue
		}
		signedIn, err := SignedIn(host, ns, cli.Name)
		if err != nil {
			return nil, err
		}
		list = append(list, SignIn{CLI: cli.Name, SignedIn: signedIn})
	}
	return list, nil
}

// SignOut deletes the folder of the sign-in of the agent CLI cli for ns on
// host, and the folders of its pending sign-ins, which then keep nothing.
// It returns ErrNotFound when the folder of the sign-in held none. A
// command of the CLI that runs meanwhile can fail.
func SignOut(ctx context.Context, host Host, ns Namespace, cli string) error {
	in, err := signInOf(cli)
	if err != nil {
		return err
	}
	dir, err := signInPath(host, ns, cli)
	if err != nil {
		return err
	}
	// The pending sign-ins go first: one that ends meanwhile either finds
	// its credential gone, or has already moved it into the folder of the
	// sign-in, which goes next.
	if _, err := removeSignIns(ctx, host, dir+pendingSuffix, nil); err != nil {
		return err
	}
	signedIn, err := removeSignIns(ctx, host, dir, in.Files)
	if err != nil {
		return err
	}
	return foundIf(signedIn)
}

// pendingSuffix ends the name of the folder of the pending sign-ins of a
// CLI, beside the folder of its sign-in.
const pendingSuffix = ".pending"

// PendingSignIn is a sign-in of an agent CLI for a namespace on a host that
// a person makes now. The CLI writes its credential in an empty folder of
// its own, so that the sign-in of the namespace stays as it was until End,
// and a CLI that logs out before it signs in finds nothing to log out.
type PendingSignIn struct {
	// Dir is the folder in which the CLI writes its credential.
	Dir   string
	host  Host
	ns    Namespace
	cli   string
	files []string
}

// StartSignIn makes the folder of a sign-in of the agent CLI cli for ns on
// host that a person makes now. Only the user of Dagu can open it.
func StartSignIn(host Host, ns Namespace, cli string) (*PendingSignIn, error) {
	in, err := signInOf(cli)
	if err != nil {
		return nil, err
	}
	dir, err := signInPath(host, ns, cli)
	if err != nil {
		return nil, err
	}
	parent := dir + pendingSuffix
	if err := os.MkdirAll(parent, dirMode); err != nil {
		return nil, fmt.Errorf("make the folder of a sign-in of %s: %w", cli, err)
	}
	// MkdirTemp makes a folder that only the user of Dagu can open.
	pending, err := os.MkdirTemp(parent, "")
	if err != nil {
		return nil, fmt.Errorf("make the folder of a sign-in of %s: %w", cli, err)
	}
	return &PendingSignIn{Dir: pending, host: host, ns: ns, cli: cli, files: in.Files}, nil
}

// End puts the credential that the CLI wrote in Dir in place of the
// sign-in of the namespace, when Dir holds each file of it, and reports
// whether it did. It then deletes Dir. The caller ends each program that
// can write in Dir before.
func (p *PendingSignIn) End() (bool, error) {
	signedIn, err := p.keep()
	if removeErr := sandbox.RemoveAll(p.Dir); removeErr != nil {
		err = errors.Join(err, fmt.Errorf("remove the folder of a sign-in of %s: %w", p.cli, removeErr))
	}
	return signedIn, err
}

// keep moves the files of the credential from Dir to the folder of the
// sign-in, when Dir holds each of them, and reports whether it did.
func (p *PendingSignIn) keep() (bool, error) {
	held, err := holds(p.Dir, p.files)
	if err != nil {
		return false, fmt.Errorf("read the new sign-in of %s: %w", p.cli, err)
	}
	if !held {
		return false, nil
	}
	dir, err := SignInDir(p.host, p.ns, p.cli)
	if err != nil {
		return false, err
	}
	for _, name := range p.files {
		if err := os.Rename(filepath.Join(p.Dir, name), filepath.Join(dir, name)); err != nil {
			return false, fmt.Errorf("keep the sign-in of %s: %w", p.cli, err)
		}
	}
	return true, nil
}

// DeleteSignIns deletes the folders of the agent CLIs for ns on host, with
// the sign-ins in them, as the deletion of the namespace does.
func DeleteSignIns(ctx context.Context, host Host, ns Namespace) error {
	folder, err := ns.folder()
	if err != nil {
		return err
	}
	_, err = removeSignIns(ctx, host, filepath.Join(host.Dir, signInsDir, folder), nil)
	return err
}

// ErrNoSignIn is the error of an agent CLI that no person signs in for the
// steps of a namespace.
var ErrNoSignIn = errors.New("no agent CLI of that name signs in for sandboxes")

// signInOf returns the sign-in of the agent CLI cli.
func signInOf(cli string) (*agentcli.SignIn, error) {
	c, ok := agentcli.Lookup(cli)
	if !ok || c.Sandbox == nil || c.Sandbox.SignIn == nil {
		return nil, fmt.Errorf("%w: %q", ErrNoSignIn, cli)
	}
	return c.Sandbox.SignIn, nil
}

// signInPath returns the folder of the sign-in of cli, a CLI of signInOf,
// for ns on host.
func signInPath(host Host, ns Namespace, cli string) (string, error) {
	folder, err := ns.folder()
	if err != nil {
		return "", err
	}
	return filepath.Join(host.Dir, signInsDir, folder, cli), nil
}

// holds reports whether dir holds each of files as a regular file, not as a
// link, which a program of a sandbox can make there.
func holds(dir string, files []string) (bool, error) {
	for _, name := range files {
		info, err := os.Lstat(filepath.Join(dir, name))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return false, nil
		case err != nil:
			return false, err
		case !info.Mode().IsRegular():
			return false, nil
		}
	}
	return true, nil
}

// removeSignIns removes dir, a folder in sign-ins/ of host, when there is
// one, and reports whether it held each of files as it was removed. It
// moves the folder to trash/ first, so that a removal that stops halfway
// leaves no part of a sign-in in its place, and a sign-in that a CLI writes
// meanwhile is either removed and reported or kept.
func removeSignIns(ctx context.Context, host Host, dir string, files []string) (bool, error) {
	// Without the folder, nothing is left to remove, and disk.lock would make
	// the folder of the host.
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	var held bool
	err := withDiskLock(ctx, host.Dir, func() error {
		trash := filepath.Join(host.Dir, trashDir)
		if err := os.MkdirAll(trash, dirMode); err != nil {
			return err
		}
		gone := filepath.Join(trash, rand.Text())
		if err := os.Rename(dir, gone); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		var err error
		if held, err = holds(gone, files); err != nil {
			return fmt.Errorf("read the removed sign-in: %w", err)
		}
		if err := sandbox.RemoveAll(gone); err != nil {
			return fmt.Errorf("remove the files of the sign-in: %w", err)
		}
		return nil
	})
	return held, err
}

// foundIf returns nil when found, and ErrNotFound otherwise.
func foundIf(found bool) error {
	if found {
		return nil
	}
	return ErrNotFound
}
