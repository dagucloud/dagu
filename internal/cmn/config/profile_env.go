// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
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
	// passwords holds, by variable, the passwords of the URLs in its value.
	passwords map[string][]string
}

// urlWithPassword matches a URL whose user information holds a password,
// such as https://user:token@example.com, and captures the password. As URL
// parsers take it, the user ends at the first colon and the password at the
// last @ of the authority, so either may hold an @.
var urlWithPassword = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^:/?#\s]*:([^/?#\s]*)@`)

// ExposedCredential returns the variable whose URL password text holds, as
// written or escaped for JSON, such as in a path that Load resolved from a
// variable holding a URL. It returns false when text holds none.
func (e ProfileEnv) ExposedCredential(text string) (string, bool) {
	for _, name := range slices.Sorted(maps.Keys(e.passwords)) {
		for _, password := range e.passwords[name] {
			fragment := ":" + password + "@"
			escaped, _ := json.Marshal(fragment)
			if strings.Contains(text, fragment) || strings.Contains(text, strings.Trim(string(escaped), `"`)) {
				return name, true
			}
		}
	}
	return "", false
}

// envValueKind is how a process reads the value of a variable.
type envValueKind int

const (
	// plainValue means the same in any working directory.
	plainValue envValueKind = iota
	// pathValue names a file or folder, relative to the working directory.
	pathValue
	// resolvedPathValue is a pathValue that Load also trims and expands ~
	// and $VAR in, as fileutil.ResolvePath does.
	resolvedPathValue
	// commandValue names an executable: one on PATH, or a file when it
	// holds a path separator.
	commandValue
)

// workingDirSettings are the settings that Load takes relative to the working
// directory without a path mark in the binding table.
var workingDirSettings = map[string]envValueKind{
	"browser.slots_dir":   resolvedPathValue,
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
// names it or its value holds a URL with a password. The API key of an MCP
// client is unsupported, as the service has no use for it. The configuration
// reads the variables of the settings that `dagu config --values` lists,
// DAGU_HOME, and the deprecated path variables.
func SortProfileEnv(environ []string) ProfileEnv {
	env := ProfileEnv{
		Kept:        make(map[string]string),
		Credentials: []string{},
		Unsupported: []string{},
		passwords:   make(map[string][]string),
	}
	readable := readableEnv()
	prefix := strings.ToUpper(AppSlug) + "_"
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		key := normalizeEnvKey(name)
		if !ok || !strings.HasPrefix(key, prefix) {
			continue
		}
		kind, read := readable[key]
		// Load expands a $VAR in some paths, so a URL or password that only
		// the expanded value holds can show.
		urls := urlWithPassword.FindAllStringSubmatch(value, -1)
		urls = append(urls, urlWithPassword.FindAllStringSubmatch(os.ExpandEnv(value), -1)...)
		for _, url := range urls {
			for _, password := range []string{url[1], os.ExpandEnv(url[1])} {
				if password != "" && !slices.Contains(env.passwords[name], password) {
					env.passwords[name] = append(env.passwords[name], password)
				}
			}
		}
		switch {
		case key == prefix+mcpClientKey:
			env.Unsupported = append(env.Unsupported, name)
		case IsCredentialEnv(name) || len(urls) > 0:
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
	switch {
	case strings.TrimSpace(value) == "",
		kind == plainValue,
		kind == commandValue && !strings.ContainsAny(value, "/"+string(filepath.Separator)):
		return value
	case kind == resolvedPathValue:
		// A $VAR stays unexpanded, since the variable it names may hold a
		// credential.
		if strings.Contains(value, "$") {
			return value
		}
		if resolved, err := fileutil.ResolvePath(value); err == nil {
			return resolved
		}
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
