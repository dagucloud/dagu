// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandboxstep

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
)

// Git works in a sandbox as on the host (Spec 117, "Git"). Commits get the
// name and email address of git on the host from a file that
// GIT_CONFIG_SYSTEM names, which git reads below every other configuration,
// and which includes the system configuration of the image, so that its
// values win. A linked worktree gets its repository, which must list the
// worktree:
//
//	<working directory>/.git            gitdir: <repository>/worktrees/<id>
//	<repository>/worktrees/<id>/gitdir  <working directory>/.git

const (
	// gitConfigVariable names the system configuration of git, which git
	// reads from 2.32 on.
	gitConfigVariable = "GIT_CONFIG_SYSTEM"
	// imageGitConfig is the system configuration of git in an image.
	imageGitConfig = "/etc/gitconfig"
	// gitConfigDirPattern names the folder of the file of the name and email
	// address, which no other file shares.
	gitConfigDirPattern = "dagu_git-*"
	gitConfigFile       = "gitconfig"
	// gitConfigDirMode and gitConfigFileMode let every user of a sandbox read
	// the file, as git requires of a system configuration.
	gitConfigDirMode  = 0o755
	gitConfigFileMode = 0o644
	// maxGitFile bounds the .git file of a worktree and the gitdir file of
	// its repository, as git bounds a .git file: four times PATH_MAX.
	maxGitFile = 4 * 4096
	// macGitStub is git on macOS without the developer tools: a stub that
	// opens a dialog to install them, which xcodeSelect tells beforehand.
	macGitStub  = "/usr/bin/git"
	xcodeSelect = "/usr/bin/xcode-select"
)

// gitConfigVariables are the variables by which git finds the
// configuration of the user and of the system.
var gitConfigVariables = []string{"HOME", "XDG_CONFIG_HOME", "GIT_CONFIG_GLOBAL", gitConfigVariable, "GIT_CONFIG_NOSYSTEM"}

// gitQuoter escapes the characters that would end a quoted value of git.
var gitQuoter = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

// shareRepository shares the repository of the linked worktree that is the
// working directory of the step, and says so in the log of the step, or
// says why it shares none.
func (s *Sandbox) shareRepository() {
	repo, err := worktreeRepository(s.folders, s.dir)
	switch {
	case err != nil:
		_, _ = fmt.Fprintf(s.log, "The sandbox does not see the repository of this git worktree: %v\n", err)
	case repo != "":
		_, _ = fmt.Fprintf(s.log, "The sandbox also sees %s, the repository of this git worktree.\n", repo)
		s.shares = append(s.shares, owner.Share{Path: repo})
	}
}

// shareGitIdentity returns imageEnv, the variables of the image, with
// GIT_CONFIG_SYSTEM, which names a file of the name and email address of
// git on this host that the commands of the step see read-only. It adds
// nothing when the host has neither, nor when the image or vars, the
// variables of the step, set GIT_CONFIG_SYSTEM themselves. The log of the
// step says why when git cannot read the configuration of the host.
func (s *Sandbox) shareGitIdentity(ctx context.Context, imageEnv []string, vars map[string]string) ([]string, error) {
	_, set := vars[gitConfigVariable]
	if set || slices.ContainsFunc(imageEnv, func(v string) bool { return strings.HasPrefix(v, gitConfigVariable+"=") }) {
		return imageEnv, nil
	}
	name, email, err := hostGitIdentity(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(s.log, "Commits in the sandbox lack the name and email address of git on this host: %v\n", err)
		return imageEnv, nil
	}
	if name == "" && email == "" {
		return imageEnv, nil
	}
	dir, err := os.MkdirTemp("", gitConfigDirPattern)
	if err != nil {
		return nil, fmt.Errorf("make the folder of the git configuration of the sandbox: %w", err)
	}
	s.gitConfigDir = dir
	file := filepath.Join(dir, gitConfigFile)
	if err := writeGitConfig(file, name, email); err != nil {
		return nil, fmt.Errorf("write the git configuration of the sandbox: %w", err)
	}
	s.shares = append(s.shares, owner.Share{Path: dir, ReadOnly: true})
	return append(imageEnv, gitConfigVariable+"="+file), nil
}

// writeGitConfig writes to file, a new file, a configuration of git with
// name and email, which are not both empty, and then with the system
// configuration of the image, whose values win. Each value is quoted, so
// that none of its characters ends it.
func writeGitConfig(file, name, email string) error {
	var b strings.Builder
	b.WriteString("[user]\n")
	if name != "" {
		b.WriteString("\tname = " + gitQuote(name) + "\n")
	}
	if email != "" {
		b.WriteString("\temail = " + gitQuote(email) + "\n")
	}
	b.WriteString("[include]\n\tpath = " + gitQuote(imageGitConfig) + "\n")
	if err := os.WriteFile(file, []byte(b.String()), gitConfigFileMode); err != nil {
		return err
	}
	// The modes do not depend on the umask of Dagu.
	return errors.Join(os.Chmod(file, gitConfigFileMode), os.Chmod(filepath.Dir(file), gitConfigDirMode))
}

func gitQuote(value string) string {
	return `"` + gitQuoter.Replace(value) + `"`
}

// hostGitIdentity returns user.name and user.email of git on this host, as
// git reads them for the user that runs Dagu outside a repository: from the
// configuration of the user and of the system alone, so that no working
// directory, which a sandbox can change, has a say. A value that the host
// lacks is "", and so are both on a host without git.
func hostGitIdentity(ctx context.Context) (name, email string, err error) {
	git := lookGit(ctx)
	if git == "" {
		return "", "", nil
	}
	cmd := exec.CommandContext(ctx, git, "config", "--null", "--get-regexp", `^user\.(name|email)$`) //nolint:gosec // the git of the host, with arguments of Dagu
	cmd.Dir = "/"
	for _, name := range gitConfigVariables {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		if exitErr.ExitCode() == 1 {
			// Neither is set.
			return "", "", nil
		}
		return "", "", fmt.Errorf("%s config: %w: %s", git, err, strings.TrimSpace(stderr.String()))
	}
	if err != nil {
		return "", "", err
	}
	// Each entry is a key and its value, the last of which counts, as in
	// git. A key without a value sets nothing.
	for entry := range strings.SplitSeq(string(out), "\x00") {
		switch key, value, _ := strings.Cut(entry, "\n"); key {
		case "user.name":
			name = value
		case "user.email":
			email = value
		}
	}
	return name, email, nil
}

// lookGit returns the path of git on this host, or "" when it has none.
func lookGit(ctx context.Context) string {
	git, err := exec.LookPath("git")
	if err != nil {
		return ""
	}
	if goruntime.GOOS == "darwin" && git == macGitStub && exec.CommandContext(ctx, xcodeSelect, "-p").Run() != nil {
		// The developer tools are missing.
		return ""
	}
	return git
}

// worktreeRepository returns the repository of the linked worktree that is
// the folder dir, or "" when dir has no .git or a .git folder. The
// repository counts only if it lists the worktree in a file that no sandbox
// can have written, unless sandboxes reach the repository already. The path
// of the repository is as the .git file names it, at which the sandbox
// shares it, and is not followed through commondir. The error says why the
// repository does not count, or why the .git of dir is no worktree.
func worktreeRepository(folders sandbox.Folders, dir string) (string, error) {
	link := filepath.Join(dir, ".git")
	file, err := folders.OpenFile(link, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	switch {
	case err != nil:
		return "", err
	case info.IsDir():
		// The working directory holds its repository itself.
		return "", nil
	case !info.Mode().IsRegular():
		return "", fmt.Errorf("%s is neither a folder nor a file", link)
	}
	text, err := readGitFile(file)
	if err != nil {
		return "", err
	}
	named, ok := strings.CutPrefix(text, "gitdir: ")
	if !ok || named == "" {
		return "", fmt.Errorf(`%s does not hold "gitdir: " and a path`, link)
	}
	admin := gitPath(dir, named)
	repo := filepath.Dir(filepath.Dir(admin))
	if filepath.Base(filepath.Dir(admin)) != "worktrees" {
		return "", fmt.Errorf("%s names %s, which is not the folder of a worktree in a repository, as for a submodule", link, admin)
	}
	backlink := filepath.Join(admin, "gitdir")
	back, err := folders.OpenRegularFile(backlink)
	if err != nil {
		return "", err
	}
	defer func() { _ = back.Close() }()
	text, err = readGitFile(back)
	if err != nil {
		return "", err
	}
	if text == "" {
		return "", fmt.Errorf("%s names no path", backlink)
	}
	// A program of a sandbox can write only in a folder that Dagu shared
	// with one, where the file counts for a repository that sandboxes reach
	// already. The list is read after the file: Dagu adds a folder to it
	// before a sandbox gets the folder.
	forgeable, err := folders.InShared(admin)
	if err != nil {
		return "", err
	}
	if forgeable {
		reached, err := folders.InShared(repo)
		if err != nil {
			return "", err
		}
		if !reached {
			return "", fmt.Errorf("a sandbox can have written %s, which lies in a folder that Dagu shared with one, and %s does not", backlink, repo)
		}
	}
	target := gitPath(admin, text)
	same, err := sameFile(folders, target, info)
	if err != nil {
		return "", err
	}
	if !same {
		return "", fmt.Errorf("%s names %s, not %s", backlink, target, link)
	}
	return repo, nil
}

// readGitFile returns what file, a file of git that names a path, holds,
// without the ends of lines that git removes. It refuses a file of more
// than maxGitFile bytes.
func readGitFile(file *os.File) (string, error) {
	data, err := io.ReadAll(io.LimitReader(file, maxGitFile+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxGitFile {
		return "", fmt.Errorf("%s holds more than %d bytes", file.Name(), maxGitFile)
	}
	return strings.TrimRight(string(data), "\r\n"), nil
}

// gitPath returns path, which a file of git in the folder dir names, as an
// absolute and clean path: git takes a relative one from dir.
func gitPath(dir, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(dir, path)
}

// sameFile tells whether path leads to the file of info, under the rule of
// folders.
func sameFile(folders sandbox.Folders, path string, info os.FileInfo) (bool, error) {
	file, err := folders.OpenRegularFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = file.Close() }()
	other, err := file.Stat()
	if err != nil {
		return false, err
	}
	return os.SameFile(info, other), nil
}
