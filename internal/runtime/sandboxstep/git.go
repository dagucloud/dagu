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
	"strings"
	"syscall"
	"unicode"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
)

// Git works in a sandbox as on the host (Spec 117, "Git"). Each command
// gets the name and email address of git on the host in a configuration
// that init of the sandbox ranks below every other one. A linked worktree
// gets its repository, which must list the worktree:
//
//	<working directory>/.git            gitdir: <repository>/worktrees/<id>
//	<repository>/worktrees/<id>/gitdir  <working directory>/.git

const (
	// gitConfigHeader starts the configuration of git that a command gets,
	// also one without values, which removes those that the sandbox had.
	gitConfigHeader = "# The name and email address of git on the host, from Dagu (Spec 117, \"Git\").\n"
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
var gitConfigVariables = []string{"HOME", "XDG_CONFIG_HOME", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM"}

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
		s.shares = append(s.shares, client.Share{Path: repo})
	}
}

// gitConfig returns the configuration of git that a command of a sandbox
// gets: user.name and user.email of git on this host, each quoted, so that
// none of its characters ends it. When git cannot read them, log says why,
// and the configuration has neither.
func gitConfig(ctx context.Context, log io.Writer) string {
	name, email, err := hostGitIdentity(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(log, "Commits in the sandbox lack the name and email address of git on this host: %v\n", err)
	}
	var b strings.Builder
	b.WriteString(gitConfigHeader)
	if name == "" && email == "" {
		return b.String()
	}
	b.WriteString("[user]\n")
	if name != "" {
		b.WriteString("\tname = " + gitQuote(name) + "\n")
	}
	if email != "" {
		b.WriteString("\temail = " + gitQuote(email) + "\n")
	}
	return b.String()
}

func gitQuote(value string) string {
	return `"` + gitQuoter.Replace(value) + `"`
}

// giveGitConfig gives cmd config, a configuration of git from gitConfig.
// When the sandbox does not keep it, log says why.
func giveGitConfig(cmd *guest.Cmd, config string, log io.Writer) {
	cmd.GitConfig = config
	cmd.GitConfigFailed = func(reason string) {
		_, _ = fmt.Fprintf(log, "Commits in the sandbox can lack the name and email address of git on this host: %s\n", reason)
	}
}

// hostGitIdentity returns user.name and user.email of git on this host, as
// git reads them for the user that runs Dagu outside a repository: from the
// configuration of the user and of the system alone, so that no working
// directory or variable of Dagu, which a sandbox can change, has a say. A
// value that the host lacks is "", and so are both on a host without git.
func hostGitIdentity(ctx context.Context) (name, email string, err error) {
	git := lookGit(ctx)
	if git == "" {
		return "", "", nil
	}
	cmd := exec.CommandContext(ctx, git, "config", "--null", "--get-regexp", `^user\.(name|email)$`) //nolint:gosec // the git of the host, with arguments of Dagu
	cmd.Dir = "/"
	// A nil Env would pass on every variable of Dagu.
	cmd.Env = make([]string, 0, len(gitConfigVariables))
	for _, variable := range gitConfigVariables {
		if value, ok := os.LookupEnv(variable); ok {
			cmd.Env = append(cmd.Env, variable+"="+value)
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
// the folder dir, or "" when dir has no .git, or holds its repository
// itself. The repository counts only if it lists the worktree in a file
// that no sandbox can have written without having had the repository. The
// path of the repository is as the .git file names it, at which the
// sandbox shares it, and is not followed through commondir. The error says
// why the repository does not count, or why the .git of dir is no
// worktree.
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
	named, err := readGitPath(file, "gitdir: ")
	if err != nil {
		return "", err
	}
	admin := gitPath(dir, named)
	if isBelow(admin, dir) {
		// The repository lies in the working directory, as one made with
		// --separate-git-dir there.
		return "", nil
	}
	if filepath.Base(filepath.Dir(admin)) != "worktrees" {
		return "", fmt.Errorf("%s names %s, which is not the folder of a linked worktree in a repository", link, admin)
	}
	repo := filepath.Dir(filepath.Dir(admin))
	backlink := filepath.Join(admin, "gitdir")
	back, err := folders.OpenRegularFile(backlink)
	if err != nil {
		return "", err
	}
	defer func() { _ = back.Close() }()
	text, err := readGitPath(back, "")
	if err != nil {
		return "", err
	}
	// A program of a sandbox can write only in a folder that Dagu shared
	// with that sandbox, and each such folder that holds the file, where
	// its links lead, must hold the repository too: then the innermost one
	// holds it. The list is read after the file: Dagu adds a folder to it
	// before a sandbox gets the folder.
	writable, err := folders.SharedFolder(backlink)
	if err != nil {
		return "", err
	}
	reached, err := folders.SharedFolder(repo)
	if err != nil {
		return "", err
	}
	if writable != "" && writable != reached {
		return "", fmt.Errorf("a sandbox can have written %s in %s, a folder that Dagu shared with it, which does not hold %s", backlink, writable, repo)
	}
	target := gitPath(admin, text)
	listed, err := isGitFileOf(folders, target, dir)
	if err != nil {
		return "", err
	}
	if !listed {
		return "", fmt.Errorf("%s names %s, not %s", backlink, target, link)
	}
	return repo, nil
}

// readGitPath returns the path that file, a file of git, holds after
// prefix, without the ends of lines that git removes. It refuses a file of
// more than maxGitFile bytes, and a path with a control character, which no
// worktree has, and which would end a line of the step's log.
func readGitPath(file *os.File, prefix string) (string, error) {
	data, err := io.ReadAll(io.LimitReader(file, maxGitFile+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxGitFile {
		return "", fmt.Errorf("%s holds more than %d bytes", file.Name(), maxGitFile)
	}
	path, ok := strings.CutPrefix(strings.TrimRight(string(data), "\r\n"), prefix)
	switch {
	case !ok:
		return "", fmt.Errorf("%s does not start with %q", file.Name(), prefix)
	case path == "":
		return "", fmt.Errorf("%s names no path", file.Name())
	case strings.ContainsFunc(path, unicode.IsControl):
		return "", fmt.Errorf("%s names a path with a control character", file.Name())
	}
	return path, nil
}

// gitPath returns path, which a file of git in the folder dir names, as an
// absolute and clean path: git takes a relative one from dir.
func gitPath(dir, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(dir, path)
}

// isBelow tells whether path, a clean path, lies below the folder dir.
func isBelow(path, dir string) bool {
	return strings.HasPrefix(path, filepath.Clean(dir)+string(filepath.Separator))
}

// isGitFileOf tells whether path is the .git file of the folder dir: its
// name is .git, and its folder is dir, also through links of the host,
// under the rule of folders. Another name of the file, as a hard link
// elsewhere, is not.
func isGitFileOf(folders sandbox.Folders, path, dir string) (bool, error) {
	if filepath.Base(path) != ".git" {
		return false, nil
	}
	var infos [2]os.FileInfo
	for i, folder := range []string{filepath.Dir(path), dir} {
		file, err := folders.OpenFile(folder, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		infos[i], err = file.Stat()
		_ = file.Close()
		if err != nil {
			return false, err
		}
	}
	return infos[0].IsDir() && os.SameFile(infos[0], infos[1]), nil
}
