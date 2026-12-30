// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package dagfiles tells which files of a DAG directory Dagu shows and
// edits, and which of them a .gitignore ignores.
package dagfiles

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
)

// Class is how Dagu treats a file of a DAG directory.
type Class int

const (
	// Listed is a file that Dagu shows and edits.
	Listed Class = iota
	// Ignored is a file that a .gitignore ignores. Dagu shows and edits it
	// too.
	Ignored
	// Hidden is a file that is never shown or written: one that often holds
	// a secret, such as .env, one of Git or the system, such as .git and
	// .DS_Store, one that Dagu keeps for itself, such as the temporary file
	// of a write, or a symbolic link.
	Hidden
)

// gitignoreName is the name of the files that hold the rules of Git.
const gitignoreName = ".gitignore"

// Rules classifies the files of one DAG directory. It is safe for
// concurrent use.
type Rules struct {
	dir string
	// prefix is the DAG directory in the clone, as segments, so that each
	// path is matched as Git sees it.
	prefix []string
	// above holds the patterns of the .gitignore files of the clone from its
	// top down to the parent of the DAG directory.
	above []pattern
	// aboveIgnored reports that the synced folder or a folder above it is
	// ignored, which no rule below it can undo.
	aboveIgnored bool

	mu sync.Mutex
	// folders holds the patterns of the .gitignore of each folder of the DAG
	// directory read so far, by its path relative to the directory, "" for
	// the directory itself.
	folders map[string][]pattern
}

// New reads the rules for the DAG directory dir. With Git sync on, clone is
// the local clone and prefix the synced folder in it, so that a .gitignore
// above that folder counts too. Both are empty while Git sync is off.
//
// The .gitignore files in dir are the ones that count from the synced
// folder down, since they hold the edits that are not published yet. Each
// is read when a path below it is first classified.
func New(dir, clone, prefix string) (*Rules, error) {
	r := &Rules{
		dir:     dir,
		prefix:  splitPath(prefix),
		folders: make(map[string][]pattern),
	}
	if clone == "" {
		return r, nil
	}
	root, err := os.OpenRoot(clone)
	if errors.Is(err, fs.ErrNotExist) {
		return r, nil // No pull has made the clone yet.
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	for i := range r.prefix {
		folder := r.prefix[:i]
		patterns, err := readPatterns(root, gitignorePath(folder), folder)
		if err != nil {
			return nil, err
		}
		r.above = append(r.above, patterns...)
		// Git reads no .gitignore in an ignored folder.
		if excluded(r.above, r.prefix[:i+1], true) {
			r.aboveIgnored = true
			break
		}
	}
	return r, nil
}

// Classify takes a path relative to the DAG directory, with slashes, and the
// mode of the file there, of which only the type counts.
//
// As in Git, a file in an ignored folder is ignored, whatever a rule below
// says, and the .gitignore of an ignored folder is never read.
func (r *Rules) Classify(rel string, mode fs.FileMode) Class {
	parts := splitPath(rel)
	if mode&fs.ModeSymlink != 0 {
		return Hidden
	}
	if slices.ContainsFunc(parts, hiddenName) {
		return Hidden
	}
	if r.aboveIgnored {
		return Ignored
	}
	for i := 1; i <= len(parts); i++ {
		isDir := i < len(parts) || mode.IsDir()
		if r.ignored(parts[:i], isDir) {
			return Ignored
		}
	}
	return Listed
}

// NoteFolder takes the entries of the folder at rel, as a read of the folder
// found them, so that Classify does not look there for a .gitignore that the
// folder lacks.
func (r *Rules) NoteFolder(rel string, entries []fs.DirEntry) {
	hasGitignore := slices.ContainsFunc(entries, func(e fs.DirEntry) bool {
		// Where names ignore case, a name of another case reaches it too.
		return strings.EqualFold(e.Name(), gitignoreName)
	})
	if hasGitignore {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.folders[strings.Join(splitPath(rel), "/")] = nil
}

// ignored reports whether the rules of the folders above parts ignore it.
// The last rule that matches decides, and a rule of a deeper folder comes
// after those of the folders above it.
func (r *Rules) ignored(parts []string, isDir bool) bool {
	patterns := slices.Clone(r.above)
	for i := range parts {
		patterns = append(patterns, r.folderPatterns(parts[:i])...)
	}
	return excluded(patterns, slices.Concat(r.prefix, parts), isDir)
}

// excluded reports whether patterns ignore the path, a file or a folder as
// isDir says. The last pattern that matches decides.
func excluded(patterns []pattern, path []string, isDir bool) bool {
	for _, p := range slices.Backward(patterns) {
		if p.matches(path, isDir) {
			return !p.negated
		}
	}
	return false
}

// folderPatterns returns the patterns of the .gitignore in the folder at
// parts of the DAG directory. A .gitignore that cannot be read has none, as
// Git goes on without it.
func (r *Rules) folderPatterns(parts []string) []pattern {
	key := strings.Join(parts, "/")
	r.mu.Lock()
	defer r.mu.Unlock()
	if patterns, ok := r.folders[key]; ok {
		return patterns
	}
	var patterns []pattern
	if root, err := os.OpenRoot(r.dir); err == nil {
		patterns, _ = readPatterns(root, gitignorePath(parts), slices.Concat(r.prefix, parts))
		_ = root.Close()
	}
	r.folders[key] = patterns
	return patterns
}

// gitignorePath returns the path of the .gitignore in the folder at parts.
func gitignorePath(parts []string) string {
	return path.Join(strings.Join(parts, "/"), gitignoreName)
}

// readPatterns reads the .gitignore at name in root, whose rules apply below
// domain. A missing file has none, and so has a symbolic link or another
// file that is not regular, which Git does not read either.
func readPatterns(root *os.Root, name string, domain []string) ([]pattern, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, err
	}
	file, err := fileutil.OpenInRoot(root, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	var patterns []pattern
	scanner := bufio.NewScanner(bytes.NewReader(bytes.TrimPrefix(data, []byte("\uFEFF"))))
	fileutil.ConfigureScanner(scanner)
	for scanner.Scan() {
		if p, ok := parsePattern(scanner.Text(), domain); ok {
			patterns = append(patterns, p)
		}
	}
	return patterns, scanner.Err()
}

// pattern is a rule of a .gitignore, as Git reads it.
type pattern struct {
	// re matches the rule without "!", a trailing "/" and a leading "/". It
	// is nil for a rule that does not compile, which matches nothing.
	re *regexp.Regexp
	// domain is the folder of the .gitignore, as segments.
	domain  []string
	negated bool
	// dirOnly is a rule that ended with "/": it matches folders alone.
	dirOnly bool
	// anyName is a rule with no other "/": it matches the name of a file or
	// folder at any depth below the domain.
	anyName bool
}

// parsePattern reads a line of the .gitignore in the folder at domain, or
// returns false for a line that holds no rule. Git drops the trailing
// spaces that no backslash quotes.
func parsePattern(line string, domain []string) (pattern, bool) {
	line = trimTrailingSpaces(line)
	if line == "" || line[0] == '#' {
		return pattern{}, false
	}
	p := pattern{domain: domain}
	line, p.negated = strings.CutPrefix(line, "!")
	line, p.dirOnly = strings.CutSuffix(line, "/")
	p.anyName = !strings.Contains(line, "/")
	p.re = globRegexp(strings.TrimPrefix(line, "/"))
	return p, true
}

// matches reports whether the rule matches path, a file or a folder as
// isDir says, given as segments from the same top as the domain.
func (p pattern) matches(path []string, isDir bool) bool {
	if p.re == nil || (p.dirOnly && !isDir) {
		return false
	}
	if len(path) <= len(p.domain) || !slices.Equal(path[:len(p.domain)], p.domain) {
		return false
	}
	if p.anyName {
		return p.re.MatchString(path[len(path)-1])
	}
	return p.re.MatchString(strings.Join(path[len(p.domain):], "/"))
}

// globRegexp returns a regular expression that matches the whole of a path
// as the glob of a rule does, or nil if the glob does not compile. A
// backslash quotes the next character, and "?" matches one character but a
// slash.
func globRegexp(glob string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("(?s)^")
	for i := 0; i < len(glob); i++ {
		switch glob[i] {
		case '\\':
			if i++; i == len(glob) {
				return nil
			}
			b.WriteString(regexp.QuoteMeta(glob[i : i+1]))
		case '?':
			b.WriteString("[^/]")
		case '*':
			i = writeStars(&b, glob, i)
		case '[':
			if i = writeClass(&b, glob, i); i < 0 {
				return nil
			}
		default:
			b.WriteString(regexp.QuoteMeta(glob[i : i+1]))
		}
	}
	b.WriteByte('$')
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil
	}
	return re
}

// writeStars writes the run of "*" that starts at glob[i] and returns the
// index of the last byte it takes. "**/" at the start and "/**/" match any
// number of folders, also none, and "/**" at the end all that is inside.
// Any other run is a "*", which matches any run of characters but a slash.
func writeStars(b *strings.Builder, glob string, i int) int {
	end := i + 1
	for end < len(glob) && glob[end] == '*' {
		end++
	}
	ownSegment := end-i > 1 && (i == 0 || glob[i-1] == '/')
	switch {
	case ownSegment && end < len(glob) && glob[end] == '/':
		b.WriteString("(?:.*/)?")
		return end
	case ownSegment && end == len(glob) && i > 0:
		b.WriteString(".*")
	default:
		b.WriteString("[^/]*")
	}
	return end - 1
}

// writeClass writes the class that opens at glob[i] and returns the index
// of its closing "]", or -1 if it has none. A leading "!" or "^" negates
// the class, a "]" first in it is a member, and it never matches a slash.
func writeClass(b *strings.Builder, glob string, i int) int {
	b.WriteByte('[')
	if i++; i < len(glob) && (glob[i] == '!' || glob[i] == '^') {
		b.WriteString("^/")
		i++
	}
	for first := i; i < len(glob); i++ {
		c, quoted := glob[i], false
		switch {
		case c == ']' && i > first:
			b.WriteByte(']')
			return i
		case strings.HasPrefix(glob[i:], "[:") && strings.Contains(glob[i+2:], ":]"):
			// A named class, such as [:digit:], which the syntax of Go shares.
			end := i + 2 + strings.Index(glob[i+2:], ":]") + 2
			b.WriteString(glob[i:end])
			i = end - 1
			continue
		case c == '\\' && i+1 < len(glob):
			i++
			c, quoted = glob[i], true
		}
		switch {
		case c == '/':
			// Never a member.
		case (quoted || c == ']') && c < utf8.RuneSelf:
			// In hex, since Go reads a backslash before a letter as a class.
			fmt.Fprintf(b, `\x%02x`, c)
		default:
			b.WriteByte(c)
		}
	}
	return -1
}

// trimTrailingSpaces drops the spaces at the end of line that no backslash
// quotes.
func trimTrailingSpaces(line string) string {
	end := len(line)
	for end > 0 && line[end-1] == ' ' {
		backslashes := 0
		for i := end - 2; i >= 0 && line[i] == '\\'; i-- {
			backslashes++
		}
		if backslashes%2 == 1 {
			break
		}
		end--
	}
	return line[:end]
}

// splitPath returns the segments of a slash-separated relative path, none
// for the top.
func splitPath(p string) []string {
	p = strings.Trim(path.Clean("/"+p), "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

// tempNamePattern matches the name of the temporary file of a write that
// Dagu renames over its target, which a crash can leave behind.
var tempNamePattern = regexp.MustCompile(`\.tmp\.[0-9]+$`)

// hiddenName reports whether a file or folder of the name is never shown or
// written. Names compare without regard to case, and without the trailing
// dots and spaces that Windows drops, since such a name can reach the same
// file there.
func hiddenName(name string) bool {
	name = strings.TrimRight(strings.ToLower(name), ". ")
	switch name {
	case ".git", ".ds_store", ".env", ".netrc", ".git-credentials":
		return true
	case "id_rsa", "id_dsa", "id_ecdsa", "id_ecdsa_sk", "id_ed25519", "id_ed25519_sk":
		// The private keys that OpenSSH names by default.
		return true
	case ".examples-created":
		// The marker of the examples that Dagu writes on its first start.
		return true
	case ".env.example", ".env.sample", ".env.template":
		return false
	}
	if strings.HasPrefix(name, ".env.") || tempNamePattern.MatchString(name) {
		return true
	}
	switch path.Ext(name) {
	case ".pem", ".key", ".p12", ".pfx":
		return true
	}
	return false
}
