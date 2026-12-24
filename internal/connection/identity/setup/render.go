// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup

import (
	"bytes"
	"embed"
	"encoding/json"
	"strings"
	"sync"
	"text/template"

	"github.com/dagucloud/dagu/v2/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// commentWidth is the column at which comment wraps.
const commentWidth = 78

//go:embed templates/*.tmpl
var templateFiles embed.FS

// keepTerraformFile is a note of every Terraform document.
const keepTerraformFile = "Terraform needs the part that is per server in one place only. " +
	"Leave it out of the setup of another DAG. Removing a block from a file destroys what it made."

// unixShell is a note of the scripts of a whole setup.
const unixShell = "Run this script in a Unix shell. On Windows, that is WSL."

// templates returns the documents' templates. A template writes each value
// through hcl or sh, since text/template itself escapes nothing, and each
// name of a Terraform block from terraformName.
var templates = sync.OnceValue(func() *template.Template {
	return template.Must(template.New("").Funcs(template.FuncMap{
		"hcl":        hclString,
		"json":       compactJSON,
		"jsonIndent": indentedJSON,
		"notes":      notes,
		"sh":         cmdutil.ShellQuote,
		"shNotes": func(texts ...string) string {
			return notes(append(texts, unixShell)...)
		},
		"tfNotes": func(texts ...string) string {
			return notes(append(texts, keepTerraformFile)...)
		},
	}).ParseFS(templateFiles, "templates/*.tmpl"))
})

// renderSetup renders the templates of the provider.
func renderSetup(provider ir.IdentityProvider, data any) (*Setup, error) {
	var setup Setup
	documents := map[string]*string{".tf.tmpl": &setup.Terraform, ".sh.tmpl": &setup.CLI}
	if HoldsKeys(provider) {
		documents["-keys.sh.tmpl"] = &setup.Keys
	}
	for name, document := range documents {
		var err error
		if *document, err = render(string(provider)+name, data); err != nil {
			return nil, err
		}
	}
	return &setup, nil
}

func render(name string, data any) (string, error) {
	var out bytes.Buffer
	if err := templates().ExecuteTemplate(&out, name, data); err != nil {
		return "", err
	}
	return out.String(), nil
}

// notes returns the head comment of a document: each text as a paragraph, and
// TrustBoundary.
func notes(texts ...string) string {
	texts = append(texts, TrustBoundary)
	paragraphs := make([]string, len(texts))
	for i, text := range texts {
		paragraphs[i] = comment(text)
	}
	return strings.Join(paragraphs, "\n#\n")
}

// comment returns text as comment lines of HCL and of a shell. text must hold
// no quote and no other character that a shell reads: zsh runs a pasted
// comment as a command unless INTERACTIVE_COMMENTS is set.
func comment(text string) string {
	const prefix = "#"
	var out strings.Builder
	line := prefix
	for word := range strings.FieldsSeq(text) {
		if line != prefix && len(line)+1+len(word) > commentWidth {
			out.WriteString(line + "\n")
			line = prefix
		}
		line += " " + word
	}
	out.WriteString(line)
	return out.String()
}

var hclEscaper = strings.NewReplacer(
	`\`, `\\`,
	`"`, `\"`,
	"\n", `\n`,
	"\r", `\r`,
	"\t", `\t`,
	"${", "$${",
	"%{", "%%{",
)

// hclString returns s as a quoted HCL string that evaluates to s, without
// interpolation.
func hclString(s string) string {
	return `"` + hclEscaper.Replace(s) + `"`
}

func compactJSON(v any) (string, error) { return encodeJSON(v, "") }

func indentedJSON(v any) (string, error) { return encodeJSON(v, "  ") }

// encodeJSON returns v as JSON without the escapes that only HTML needs.
func encodeJSON(v any, indent string) (string, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", indent)
	if err := encoder.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(out.String(), "\n"), nil
}
