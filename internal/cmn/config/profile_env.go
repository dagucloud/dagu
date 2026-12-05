// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// ProfileEnv sorts the DAGU_* variables of an environment by what Dagu
// Desktop may record of them.
type ProfileEnv struct {
	// Kept holds, by name, each variable that the configuration reads and
	// that carries no credential, with its value. A path is absolute.
	Kept map[string]string
	// Credentials names, sorted, the variables that carry a credential.
	Credentials []string
	// Unsupported names, sorted, the other DAGU_* variables.
	Unsupported []string
}

// urlWithPassword matches a URL whose user information holds a password,
// such as https://user:token@example.com. The user information ends at the
// last @ of the authority, as URL parsers take it, so it may hold an @.
var urlWithPassword = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/?#\s]*:[^/?#\s]*@`)

// envValueKind is how a process reads the value of a variable.
type envValueKind int

const (
	// plainValue means the same in any working directory.
	plainValue envValueKind = iota
	// pathValue names a file or folder, relative to the working directory.
	pathValue
	// commandValue names an executable: one on PATH, or a file when it
	// holds a path separator.
	commandValue
)

// workingDirSettings are the settings that Load takes relative to the working
// directory without a path mark in the binding table.
var workingDirSettings = map[string]envValueKind{
	"browser.slots_dir":   pathValue,
	"tls.cert_file":       pathValue,
	"tls.key_file":        pathValue,
	"peer.cert_file":      pathValue,
	"peer.key_file":       pathValue,
	"peer.client_ca_file": pathValue,
	"peer.ca_cert_file":   pathValue,
	"peer.ca_key_file":    pathValue,
	"opencode.executable": commandValue,
}

// SortProfileEnv sorts the DAGU_* variables of environ, whose entries have
// the form NAME=value. A variable carries a credential when IsCredentialEnv
// names it or its value holds a URL with a password. The configuration
// reads the variables of the settings that `dagu config --values` lists,
// DAGU_HOME, and the deprecated path variables.
func SortProfileEnv(environ []string) ProfileEnv {
	env := ProfileEnv{Kept: make(map[string]string), Credentials: []string{}, Unsupported: []string{}}
	readable := readableEnv()
	prefix := strings.ToUpper(AppSlug) + "_"
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		key := normalizeEnvKey(name)
		if !ok || !strings.HasPrefix(key, prefix) {
			continue
		}
		kind, read := readable[key]
		switch {
		case IsCredentialEnv(name) || urlWithPassword.MatchString(value):
			env.Credentials = append(env.Credentials, name)
		case !read:
			env.Unsupported = append(env.Unsupported, name)
		default:
			env.Kept[name] = absoluteValue(value, kind)
		}
	}
	slices.Sort(env.Credentials)
	slices.Sort(env.Unsupported)
	return env
}

// absoluteValue returns value, of a variable of kind, so that a process in
// another working directory reads it the same.
func absoluteValue(value string, kind envValueKind) string {
	if strings.TrimSpace(value) == "" ||
		kind == plainValue ||
		kind == commandValue && !strings.ContainsAny(value, "/"+string(filepath.Separator)) {
		return value
	}
	if abs, err := filepath.Abs(value); err == nil {
		return abs
	}
	return value
}

// readableEnv returns, by normalized name, the variables the configuration
// reads, each with how it reads the value.
func readableEnv() map[string]envValueKind {
	names := map[string]envValueKind{normalizeEnvKey(homeVariable): pathValue}
	for _, b := range envBindings {
		kind := workingDirSettings[b.key]
		if b.isPath {
			kind = pathValue
		}
		for _, name := range envNames(b.key) {
			if key := normalizeEnvKey(name); names[key] == plainValue {
				names[key] = kind
			}
		}
	}
	for _, variable := range pathVariables() {
		names[normalizeEnvKey(variable.name)] = pathValue
	}
	return names
}
