// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/google/uuid"
)

// Conversation is the conversation adapter of a CLI (RFC 040 "Providers"):
// how a turn starts a conversation and continues it, how Dagu learns its
// ID, which files hold it, where a turn places them, and the options that a
// conversation step refuses. Between turns, the files live in the store of
// the conversation, not in the directories of the CLI.
type Conversation struct {
	// NewID returns the ID of the new conversation name of the root DAG-run
	// root, which Dagu chooses and the first turn passes to the CLI. It is
	// nil for a CLI that chooses the ID itself, which FindID then reads.
	NewID func(root ir.DAGRunRef, name string) string
	// FindID returns the ID of the one conversation whose files fsys, the
	// folder of Placement.Dir after the first turn, holds. It is set when
	// NewID is nil.
	FindID func(fsys fs.FS) (string, error)
	// IDOf returns the ID of the one conversation that names, the slash
	// paths that Files returned for it, belong to. It is set when NewID is
	// nil.
	IDOf func(names []string) (string, error)
	// Place returns where a turn keeps the conversation files when its CLI
	// runs with the environment env in workDir, an absolute path.
	Place func(env []string, workDir string) (Placement, error)
	// RealWorkDir reports that the CLI resolves the links of its working
	// directory and names the folder of its files after the result. Its
	// turns run in the resolved folder, the workDir of Place.
	RealWorkDir bool
	// Files returns the sorted slash paths of the regular files of
	// conversation id in fsys, the folder of Placement.Dir.
	Files func(fsys fs.FS, id string) ([]string, error)
	// Discard returns the slash paths, in Placement.StateDir, of the
	// folders of conversation id that hold state of one turn, which no turn
	// keeps and every turn removes. It is nil for a CLI with no such
	// folder.
	Discard func(id string) []string
	// Args returns the arguments of turn, which harness.run adds after its
	// other arguments. It is nil for a CLI whose conversations only
	// agent.run holds, which then builds the arguments from Input.Turn.
	Args func(turn Turn) []string
	// Refused are the options that select, fork, or turn off a session of
	// the CLI, or move it to another working directory.
	Refused Refusal
	// Env names, in upper case, the variables of the environment that make
	// the CLI select, fork, or move a session, which a turn never passes
	// to the CLI.
	Env []string
}

// RefusesEnv reports whether key, the name of a variable, is one of Env.
// The name matches in any letter case, as Windows reads it.
func (c *Conversation) RefusesEnv(key string) bool {
	return slices.Contains(c.Env, strings.ToUpper(key))
}

// Conversation returns the conversation adapter of a chat step of p, of
// agent.run when harness is false and of harness.run when it is true, or
// the error of such a step when p holds no conversation there.
func (p Provider) Conversation(harness bool) (*Conversation, error) {
	if p.Definition == nil && p.CLI != nil && p.CLI.Conversation != nil &&
		(!harness || p.CLI.Conversation.Args != nil) {
		return p.CLI.Conversation, nil
	}
	var names []string
	for _, cli := range All() {
		if v := cli.Conversation; v != nil && (!harness || v.Args != nil) {
			names = append(names, strconv.Quote(cli.Name))
		}
	}
	action := "agent.run"
	if harness {
		action = "harness.run"
	}
	return nil, fmt.Errorf("the provider %q cannot hold a conversation in %s; use %s", p.Name, action, strings.Join(names, " or "))
}

// Placement is where a turn keeps the files of a conversation.
type Placement struct {
	// Dir is the folder of the files. The turn places the files of the
	// earlier turns there, at the paths that Files returned, and the CLI
	// writes its files there.
	Dir string
	// StateDir is the folder of the paths that Conversation.Discard
	// returns, or "" for a CLI with none.
	StateDir string
}

// Turn is the turn of a conversation that an attempt runs.
type Turn struct {
	// ID is the ID of the conversation. It is "" in the first turn of a CLI
	// that chooses the ID itself.
	ID string
	// Resume reports that earlier turns started the conversation, whose
	// files the attempt placed in Placement.Dir.
	Resume bool
}

// OptionConflict is an option of a harness.run chat step that the
// conversation adapter refuses.
type OptionConflict struct {
	// Key is the key of the option in the with of the step.
	Key string
	Err error
}

// OptionConflicts returns the options of config, the with of a harness.run
// chat step whose CLI inv runs, that can select, fork, or turn off a
// session of the CLI: a refused key, a value that starts with "-", which
// the CLI can read as an option, and a refused option in args. It also
// returns the option that makes the CLI ignore the prompt, which is the
// message of each turn. The load checks the written values, and a turn
// checks the values that references resolved to.
func (c *Conversation) OptionConflicts(config map[string]any, inv Invocation) []OptionConflict {
	var conflicts []OptionConflict
	// A malformed args fails the load elsewhere.
	args, _ := ir.HarnessArgs(config)
	options := maps.Clone(config)
	if args != nil {
		options[ir.HarnessArgsKey] = args
	}
	if option := inv.PromptOf(Attempt{Options: options}).NotText; option != "" {
		key := ir.HarnessArgsKey
		for name := range config {
			if optionKey(name) == optionKey(option) {
				key = name
			}
		}
		conflicts = append(conflicts, OptionConflict{Key: key, Err: fmt.Errorf(
			"option_conflict: option %q makes the CLI read its stdin as other than the text of the prompt, which each turn of a conversation step takes", option)})
	}
	for _, key := range c.Refused.Keys(config) {
		conflicts = append(conflicts, OptionConflict{Key: key, Err: ConversationOptionConflict(key)})
	}
	for _, key := range ir.HarnessMCPSwitchValues(config) {
		conflicts = append(conflicts, OptionConflict{Key: key, Err: fmt.Errorf(
			"option_conflict: a value of option %q starts with \"-\", which the CLI can read as an option that %s", key, conversationRefusedWhat)})
	}
	for _, option := range c.Refused.Args(args) {
		conflicts = append(conflicts, OptionConflict{Key: ir.HarnessArgsKey, Err: ConversationArgConflict(option)})
	}
	return conflicts
}

// ConversationOptionConflict is the option_conflict error of key, a key that
// Refusal.Keys of Conversation.Refused returns.
func ConversationOptionConflict(key string) error {
	return fmt.Errorf("option_conflict: option %q %s", key, conversationRefusedWhat)
}

// ConversationArgConflict is the option_conflict error of option, an option
// that Refusal.Args of Conversation.Refused returns.
func ConversationArgConflict(option string) error {
	if isShortOption(option) {
		return fmt.Errorf("option_conflict: Dagu cannot tell whether the short option %q %s; pass its long form in args", option, conversationRefusedWhat)
	}
	return ConversationOptionConflict(option)
}

// conversationRefusedWhat tells what a refused option of a conversation step
// can do.
const conversationRefusedWhat = "can select, fork, or turn off a session of the CLI, or move it to another working directory, which a conversation step decides"

// conversationNamespace scopes the UUIDv5 conversation IDs that Dagu
// derives.
var conversationNamespace = uuid.MustParse("d7b3d945-824c-421c-b00c-0fe55632bdc1")

// derivedConversationID is a NewID: a UUID that only the root DAG-run root
// and the name of the conversation decide, so every turn and every host
// agrees on it, and two root DAG-runs never share one.
func derivedConversationID(root ir.DAGRunRef, name string) string {
	// A NUL byte is in no DAG name, run ID, or conversation name, so no
	// field boundary is ambiguous.
	key := root.Name + "\x00" + root.ID + "\x00" + name
	return uuid.NewSHA1(conversationNamespace, []byte(key)).String()
}

// canonicalUUID reports whether text is a UUID in its canonical lower-case
// form, the form of the IDs of the conversations of claude and codex.
func canonicalUUID(text string) bool {
	id, err := uuid.Parse(text)
	return err == nil && id.String() == text
}

// configDir returns the folder that the variable key of env names, or the
// folder name of the home directory of env when env does not set key.
func configDir(env []string, key, name string) (string, error) {
	if dir := envValue(env, key); dir != "" {
		return dir, nil
	}
	home := envValue(env, homeEnv())
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return "", err
		}
	}
	return filepath.Join(home, name), nil
}

// inDir returns path, which a variable of a CLI that runs in dir names, as an
// absolute path, for a CLI that runs in another folder.
func inDir(dir, path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	// dir can be relative too.
	dir, err := filepath.Abs(dir)
	if err == nil && runtime.GOOS != "windows" {
		// When dir is a link, the CLI reads ".." as the parent of the folder that
		// the link leads to. Windows takes ".." from the path as written.
		dir, err = fileutil.ResolveExistingAncestor(dir)
	}
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, path), nil
}

// homeEnv names the variable from which a CLI reads the home directory of
// its user.
func homeEnv() string {
	if runtime.GOOS == "windows" {
		return "USERPROFILE"
	}
	return "HOME"
}

// envValue returns the value of the variable key in env, or "" when env does
// not set it.
func envValue(env []string, key string) string {
	_, value := firstEnv(env, key)
	return value
}

// firstEnv returns the first of the variables keys that env sets, and its
// value, or "" for both when env sets none. In env, a later entry replaces an
// earlier one. Windows reads the name in any letter case.
func firstEnv(env []string, keys ...string) (string, string) {
	for _, key := range keys {
		for _, entry := range slices.Backward(env) {
			name, value, ok := strings.Cut(entry, "=")
			if ok && (name == key || runtime.GOOS == "windows" && strings.EqualFold(name, key)) {
				return key, value
			}
		}
	}
	return "", ""
}

// regularFiles returns the slash paths of the regular files under root in
// fsys, in lexical order, that keep reports to hold. A root that does not
// exist holds none, and a root that is no regular file or folder is an
// error. Below the root, a symbolic link is no file of a conversation. The
// agent may have made links, and a link would let a turn keep or remove a
// file outside the conversation.
func regularFiles(fsys fs.FS, root string, keep func(rel string) bool) ([]string, error) {
	info, err := fs.Lstat(fsys, root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular() && !info.IsDir():
		return nil, fmt.Errorf("conversation file %q is no regular file or folder", root)
	}
	var files []string
	err = fs.WalkDir(fsys, root, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.Type().IsRegular() && keep(path):
			files = append(files, path)
		}
		return nil
	})
	return files, err
}
