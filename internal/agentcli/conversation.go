// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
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
	// folder of Dir after the first turn, holds. It is set when NewID is
	// nil.
	FindID func(fsys fs.FS) (string, error)
	// Dir returns the folder that holds the conversation files of a turn
	// whose CLI runs in workDir with the environment env. A turn places the
	// files of the earlier turns there, at the paths that Files returned,
	// and the CLI writes its files there.
	Dir func(env []string, workDir string) (string, error)
	// Files returns the sorted slash paths of the regular files of
	// conversation id in fsys, the folder of Dir.
	Files func(fsys fs.FS, id string) ([]string, error)
	// Args returns the arguments of turn, which harness.run adds after its
	// other arguments. It is nil for a CLI whose conversations only
	// agent.run holds, which then builds the arguments from Input.Turn.
	Args func(turn Turn) []string
	// Refused are the options that select, fork, or turn off a session of
	// the CLI, or move it to another working directory.
	Refused Refusal
}

// Turn is the turn of a conversation that an attempt runs.
type Turn struct {
	// ID is the ID of the conversation. It is "" in the first turn of a CLI
	// that chooses the ID itself.
	ID string
	// Resume reports that earlier turns started the conversation, whose
	// files the attempt placed in the folder of Conversation.Dir.
	Resume bool
}

// ConversationOptionConflict is the option_conflict error of option, a key
// that Refusal.Keys of Conversation.Refused returns, or an option that its
// Args returns.
func ConversationOptionConflict(option string) error {
	if isShortOption(option) {
		return fmt.Errorf("option_conflict: Dagu cannot tell whether the short option %q %s; pass its long form in args", option, conversationRefusedWhat)
	}
	return fmt.Errorf("option_conflict: option %q %s", option, conversationRefusedWhat)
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

// homeEnv names the variable from which a CLI reads the home directory of
// its user.
func homeEnv() string {
	if runtime.GOOS == "windows" {
		return "USERPROFILE"
	}
	return "HOME"
}

// envValue returns the value of the variable key in env, where a later
// entry replaces an earlier one, or "" when env does not set it. Windows
// reads the name in any letter case.
func envValue(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		name, value, ok := strings.Cut(env[i], "=")
		if ok && (name == key || runtime.GOOS == "windows" && strings.EqualFold(name, key)) {
			return value
		}
	}
	return ""
}

// regularFiles returns the slash paths of the regular files under root in
// fsys, in lexical order, that keep reports to hold. A root that does not
// exist holds none. A symbolic link is no file of a conversation, since
// the agent may have made it.
func regularFiles(fsys fs.FS, root string, keep func(rel string) bool) ([]string, error) {
	var files []string
	err := fs.WalkDir(fsys, root, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil && path == root && errors.Is(err, fs.ErrNotExist):
			return fs.SkipAll
		case err != nil:
			return err
		case d.Type().IsRegular() && keep(path):
			files = append(files, path)
		}
		return nil
	})
	return files, err
}
