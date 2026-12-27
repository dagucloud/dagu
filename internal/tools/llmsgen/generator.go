// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package llmsgen

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

const (
	skillFile    = "SKILL.md"
	fullFileName = "llms-full.txt"
	rawBaseURL   = "https://raw.githubusercontent.com/dagucloud/dagu/main/"

	summary = "Dagu is a self-contained workflow orchestration engine for running DAGs defined in YAML. " +
		"It runs as a single binary without requiring an external database or message broker. " +
		"It stores state locally by default and supports local, queued, and distributed execution modes."
	audience = "with an AI agent when authoring, validating, or troubleshooting Dagu workflows, " +
		"or when operating Dagu through its CLI."

	// guideEntryPrefix starts each line of the SKILL.md reference guide that
	// names a reference file and when to load it.
	guideEntryPrefix = "- `references/"
)

var sourceFiles = []string{
	skillFile,
	filepath.Join("references", "steptypes.md"),
	filepath.Join("references", "dagu-action.md"),
	filepath.Join("references", "cli.md"),
	filepath.Join("references", "context.md"),
	filepath.Join("references", "build.md"),
	filepath.Join("references", "file-dependencies.md"),
	filepath.Join("references", "sandbox.md"),
	filepath.Join("references", "identity.md"),
	filepath.Join("references", "harnesses.md"),
	filepath.Join("references", "server-operations.md"),
	filepath.Join("references", "coming-from-rundeck.md"),
	filepath.Join("references", "coming-from-ansible.md"),
}

// Options configures llms.txt generation.
type Options struct {
	SourceDir    string
	SourcePrefix string
}

// indexLink is one source file as the index lists it.
type indexLink struct {
	title       string
	url         string
	description string
}

// Generate returns the generated content for the bundled Dagu skill: index
// is llms.txt, a short index that links each source file, and full is
// llms-full.txt, every source file in one document.
func Generate(opts Options) (index, full []byte, err error) {
	sourceDir := opts.SourceDir
	if sourceDir == "" {
		sourceDir = filepath.Join("skills", "dagu")
	}

	prefix := cleanPrefix(opts.SourcePrefix)
	if prefix == "" {
		prefix = filepath.ToSlash(filepath.Clean(sourceDir))
	}

	var buf bytes.Buffer
	buf.WriteString("# Dagu\n\n")
	buf.WriteString(summary + "\n\n")
	buf.WriteString("Use this compact reference " + audience + " ")
	buf.WriteString("It summarizes repository-local workflow and CLI references.\n")

	var guide map[string]string
	links := make([]indexLink, 0, len(sourceFiles))
	for _, file := range sourceFiles {
		label := joinLabel(prefix, file)
		data, err := os.ReadFile(filepath.Join(sourceDir, file)) //nolint:gosec // sourceDir is the skill directory the developer passes in
		if err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", label, err)
		}

		frontMatter, content := splitFrontMatter(string(data))
		buf.WriteString("\n---\n\n")
		buf.WriteString(content)
		if !strings.HasSuffix(content, "\n") {
			buf.WriteByte('\n')
		}

		title := firstHeading(content)
		if title == "" {
			return nil, nil, fmt.Errorf("%s has no top-level heading", label)
		}

		var description string
		if file == skillFile {
			if description, err = frontMatterDescription(frontMatter); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", label, err)
			}
			guide = parseGuide(content)
		} else if when := guide[filepath.ToSlash(file)]; when != "" {
			description = "Load " + when
		}
		if description == "" {
			return nil, nil, fmt.Errorf("%s has no description: list it in the %s reference guide", label, skillFile)
		}

		links = append(links, indexLink{
			title:       title,
			url:         rawBaseURL + label,
			description: description,
		})
	}

	return renderIndex(links), buf.Bytes(), nil
}

// WriteFiles writes the generated llms.txt content to indexPath and the
// llms-full.txt content to fullPath. The two paths must differ.
func WriteFiles(indexPath, fullPath string, opts Options) error {
	same, err := samePath(indexPath, fullPath)
	if err != nil {
		return err
	}
	if same {
		return fmt.Errorf("index and full output both name %s", indexPath)
	}

	index, full, err := Generate(opts)
	if err != nil {
		return err
	}
	if err := writeFile(indexPath, index); err != nil {
		return err
	}
	return writeFile(fullPath, full)
}

func samePath(a, b string) (bool, error) {
	absA, err := filepath.Abs(a)
	if err != nil {
		return false, fmt.Errorf("resolve %s: %w", a, err)
	}
	absB, err := filepath.Abs(b)
	if err != nil {
		return false, fmt.Errorf("resolve %s: %w", b, err)
	}
	return absA == absB, nil
}

// renderIndex follows the llms.txt convention: an H1, a blockquote summary,
// and sections of links. The Optional section holds what an agent can skip. It
// states no size: two changes to the files, each with the right size, would
// leave a wrong one once both are merged.
func renderIndex(links []indexLink) []byte {
	var buf bytes.Buffer
	buf.WriteString("# Dagu\n\n")
	buf.WriteString("> " + summary + "\n\n")
	buf.WriteString("Use these files " + audience + " ")
	buf.WriteString("Start with the skill file. ")
	buf.WriteString("Then fetch only the reference the task needs. ")
	buf.WriteString("To load everything at once, fetch `" + fullFileName + "`.\n\n")

	buf.WriteString("## Skill\n\n")
	writeLink(&buf, links[0])
	buf.WriteString("\n## References\n\n")
	for _, link := range links[1:] {
		writeLink(&buf, link)
	}

	buf.WriteString("\n## Optional\n\n")
	writeLink(&buf, indexLink{
		title:       "All files in one document",
		url:         rawBaseURL + fullFileName,
		description: "Every file above. Load it only when the task needs most of them.",
	})
	return buf.Bytes()
}

func writeLink(buf *bytes.Buffer, link indexLink) {
	fmt.Fprintf(buf, "- [%s](%s): %s\n", link.title, link.url, link.description)
}

func writeFile(outputPath string, content []byte) error {
	parent := filepath.Dir(outputPath)
	if parent != "." {
		if err := os.MkdirAll(parent, 0o755); err != nil { //nolint:gosec // A directory for a public, committed file keeps the usual mode.
			return fmt.Errorf("create %s: %w", parent, err)
		}
	}

	if err := fileutil.WriteFileAtomic(outputPath, content, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", outputPath, err)
	}
	return nil
}

// splitFrontMatter returns the YAML front matter, empty when absent, and the
// content that follows it.
func splitFrontMatter(content string) (string, string) {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(content, "---\n") {
		return "", strings.TrimLeft(content, "\n")
	}

	rest := strings.TrimPrefix(content, "---\n")
	frontMatter, after, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		return "", strings.TrimLeft(content, "\n")
	}

	return frontMatter, strings.TrimLeft(after, "\n")
}

func frontMatterDescription(frontMatter string) (string, error) {
	var meta struct {
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal([]byte(frontMatter), &meta); err != nil {
		return "", fmt.Errorf("parse front matter: %w", err)
	}
	return strings.TrimSpace(meta.Description), nil
}

func firstHeading(content string) string {
	for line := range strings.SplitSeq(content, "\n") {
		if title, ok := strings.CutPrefix(line, "# "); ok {
			return strings.TrimSpace(title)
		}
	}
	return ""
}

// parseGuide maps each reference path the SKILL.md reference guide lists to
// the text that says when to load it. Indented lines continue the entry above.
func parseGuide(content string) map[string]string {
	guide := make(map[string]string)
	var current string
	for line := range strings.SplitSeq(content, "\n") {
		if current != "" && strings.TrimSpace(line) != "" && strings.TrimLeft(line, " \t") != line {
			guide[current] = strings.TrimSpace(guide[current] + " " + strings.TrimSpace(line))
			continue
		}
		current = ""
		if !strings.HasPrefix(line, guideEntryPrefix) {
			continue
		}
		path, when, ok := strings.Cut(strings.TrimPrefix(line, "- `"), "`")
		if !ok {
			continue
		}
		guide[path] = strings.TrimSpace(when)
		current = path
	}
	return guide
}

func cleanPrefix(prefix string) string {
	prefix = filepath.ToSlash(prefix)
	return strings.Trim(prefix, "/")
}

func joinLabel(prefix, file string) string {
	file = filepath.ToSlash(file)
	if prefix == "" {
		return file
	}
	return prefix + "/" + file
}
