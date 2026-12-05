// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/text/unicode/norm"
)

const (
	// profileIDVersion is the first field that a profile ID hashes.
	profileIDVersion = "dagu-profile-v1"
	// profileKeyLength is the number of digits of a profile key.
	profileKeyLength = 16
	// maxMissingLinks bounds the links to missing targets that a path
	// follows, as the OS bounds a chain of links.
	maxMissingLinks = 40
)

// ProfileID identifies a profile: the lowercase hexadecimal SHA-256 of its
// data folder, DAGs folder, users folder, and config file.
type ProfileID string

// ProfilePaths are the paths that identify a profile.
type ProfilePaths struct {
	DataDir  string
	DAGsDir  string
	UsersDir string
	// ConfigFile is the config file that the process resolved, whether or
	// not it exists.
	ConfigFile string
}

// NewProfileID returns the ID of the profile of paths. Spellings of a path
// that reach one file through a symbolic link, or that differ in letter case
// on a case-insensitive file system, give one ID.
func NewProfileID(paths ProfilePaths) (ProfileID, error) {
	// Each field ends with a NUL byte, which no path holds.
	var fields strings.Builder
	fields.WriteString(profileIDVersion + "\x00")
	for _, path := range []string{paths.DataDir, paths.DAGsDir, paths.UsersDir, paths.ConfigFile} {
		canonical, err := canonicalPath(path)
		if err != nil {
			return "", err
		}
		fields.WriteString(canonical + "\x00")
	}
	sum := sha256.Sum256([]byte(fields.String()))
	return ProfileID(hex.EncodeToString(sum[:])), nil
}

// Key returns the profile key, which names the files of the profile in the
// runtime folder.
func (id ProfileID) Key() string {
	return string(id)[:profileKeyLength]
}

// canonicalPath returns path absolute and clean, with symbolic links resolved
// and each element spelled as its folder lists it, in the part that exists.
func canonicalPath(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	existing, missing := path, ""
	for links := 0; ; {
		// On Windows, EvalSymlinks also spells each element as its folder
		// lists it.
		resolved, err := filepath.EvalSymlinks(existing)
		if err == nil {
			if runtime.GOOS == "darwin" {
				resolved = listedSpelling(resolved)
			}
			// EvalSymlinks keeps the server and share of a UNC path as
			// given, and SMB ignores their letter case.
			if volume := filepath.VolumeName(resolved); len(volume) > len(`C:`) {
				resolved = strings.ToLower(volume) + resolved[len(volume):]
			}
			return filepath.Join(resolved, missing), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		// A link whose target is missing stands for its target, so the ID
		// stays when the target appears.
		if target, err := os.Readlink(existing); err == nil && links < maxMissingLinks {
			links++
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(existing), target)
			}
			existing, missing = filepath.Join(target, missing), ""
			continue
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return filepath.Join(existing, missing), nil
		}
		missing = filepath.Join(filepath.Base(existing), missing)
		existing = parent
	}
}

// listedSpelling returns path, which exists and holds no symbolic link, with
// each element spelled as its folder lists it. An element that differs from
// the listing only in letter case or Unicode normalization names the same
// file on a case-insensitive file system such as APFS.
func listedSpelling(path string) string {
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	parent = listedSpelling(parent)
	name := filepath.Base(path)
	spelled := filepath.Join(parent, name)
	target, err := os.Stat(spelled)
	if err != nil {
		return spelled
	}
	entries, err := os.ReadDir(parent)
	if err != nil {
		return spelled
	}
	for _, entry := range entries {
		if entry.Name() == name {
			return spelled
		}
	}
	for _, entry := range entries {
		if !strings.EqualFold(norm.NFC.String(entry.Name()), norm.NFC.String(name)) {
			continue
		}
		if info, err := entry.Info(); err == nil && os.SameFile(info, target) {
			return filepath.Join(parent, entry.Name())
		}
	}
	return spelled
}
