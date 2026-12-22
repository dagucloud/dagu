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
	"github.com/dagucloud/dagu/v2/internal/connection/identity"
)

// commentWidth is the column at which comment wraps.
const commentWidth = 78

//go:embed templates/*.tmpl
var templateFiles embed.FS

// keepTerraformFile is a note of every Terraform document.
const keepTerraformFile = "Add the setup of another sub as a file of its own. " +
	"Removing a block from this file destroys what it made."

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
		"tfNotes": func(localSteps bool, texts ...string) string {
			return notes(localSteps, append(texts, keepTerraformFile)...)
		},
	}).ParseFS(templateFiles, "templates/*.tmpl"))
})

// renderSetup renders the templates of the provider in both forms.
func renderSetup(provider string, data any) (*Setup, error) {
	terraform, err := render(provider+".tf.tmpl", data)
	if err != nil {
		return nil, err
	}
	cli, err := render(provider+".sh.tmpl", data)
	if err != nil {
		return nil, err
	}
	return &Setup{Terraform: terraform, CLI: cli}, nil
}

func render(name string, data any) (string, error) {
	var out bytes.Buffer
	if err := templates().ExecuteTemplate(&out, name, data); err != nil {
		return "", err
	}
	return out.String(), nil
}

// notes returns the head comment of a document: each text as a paragraph, and
// identity.TrustBoundary when steps run on the server's host.
func notes(localSteps bool, texts ...string) string {
	if localSteps {
		texts = append(texts, identity.TrustBoundary)
	}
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
