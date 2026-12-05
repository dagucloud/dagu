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
		isPath, read := readable[key]
		switch {
		case IsCredentialEnv(name) || urlWithPassword.MatchString(value):
			env.Credentials = append(env.Credentials, name)
		case !read:
			env.Unsupported = append(env.Unsupported, name)
		default:
			if isPath && value != "" {
				if abs, err := filepath.Abs(value); err == nil {
					value = abs
				}
			}
			env.Kept[name] = value
		}
	}
	slices.Sort(env.Credentials)
	slices.Sort(env.Unsupported)
	return env
}

// readableEnv returns, by normalized name, the variables the configuration
// reads, each with whether it holds a path.
func readableEnv() map[string]bool {
	names := map[string]bool{normalizeEnvKey(homeVariable): true}
	for _, b := range envBindings {
		for _, name := range envNames(b.key) {
			key := normalizeEnvKey(name)
			names[key] = names[key] || b.isPath
		}
	}
	for _, variable := range pathVariables() {
		names[normalizeEnvKey(variable.name)] = true
	}
	return names
}
