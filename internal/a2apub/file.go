// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package a2apub reads the publishing files of RFC 023: the files in
// paths.a2a_dir that publish DAGs as A2A agents.
package a2apub

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/goccy/go-yaml"
)

// MaxIDLength is the longest agent ID.
const MaxIDLength = 64

// maxFileSize bounds what the loader reads from one publishing file.
const maxFileSize = 64 << 10

var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// fields is the content of a publishing file.
type fields struct {
	DAG         string   `yaml:"dag"`
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Tags        []string `yaml:"tags"`
	TextParam   string   `yaml:"text_param"`
	Retired     bool     `yaml:"retired"`
}

// ValidateID checks an agent ID, the base name of a publishing file.
func ValidateID(id string) error {
	if id == "" || len(id) > MaxIDLength || !idPattern.MatchString(id) {
		return fmt.Errorf("agent ID %q must match %s and be at most %d characters", id, idPattern, MaxIDLength)
	}
	return nil
}

// FileExtension ends every publishing file name.
const FileExtension = ".yaml"

// idOf returns the agent ID of a publishing file name, or false when the
// file is not a YAML file.
func idOf(name string) (string, bool) {
	if id, ok := strings.CutSuffix(name, FileExtension); ok {
		return id, true
	}
	return strings.CutSuffix(name, ".yml")
}

// parse decodes one publishing file strictly: an unknown or duplicate key,
// a wrong type, or a second document is an error.
func parse(data []byte) (fields, error) {
	var f fields
	dec := yaml.NewDecoder(bytes.NewReader(data), yaml.Strict())
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return fields{}, err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return fields{}, errors.New("a publishing file holds one YAML document")
	}
	if strings.TrimSpace(f.DAG) == "" {
		return fields{}, errors.New("dag is required")
	}
	return f, nil
}
