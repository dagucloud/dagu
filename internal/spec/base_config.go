// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"golang.org/x/sync/singleflight"
)

const baseConfigCacheSize = 1024

var baseConfigFiles = baseConfigCache{
	files: fileutil.NewCache[*baseConfigSource]("base_config", baseConfigCacheSize, 0),
}

type baseConfigCache struct {
	files *fileutil.Cache[*baseConfigSource]
	loads singleflight.Group
}

type baseDefinition struct {
	definition *dag
	source     *baseConfigSource
}

// baseConfigSource is immutable; each build decodes its own manifest copy.
type baseConfigSource struct {
	raw    []byte
	values map[string]any
	err    error
}

func (c *baseConfigCache) load(path string, read func(string) ([]byte, error)) (*baseConfigSource, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		c.files.Invalidate(path)
		return nil, err
	}
	// Only readers of the same file version may share an in-flight load.
	key := fmt.Sprintf("%s\x00%d\x00%d", path, info.Size(), info.ModTime().UnixNano())
	value, err, _ := c.loads.Do(key, func() (any, error) {
		source, err := c.files.LoadLatest(path, func() (*baseConfigSource, error) {
			data, err := read(path)
			if err != nil {
				return nil, err
			}
			return parseBaseConfig(data), nil
		})
		if err != nil {
			// A missing or unreadable file must not resurrect an earlier entry.
			c.files.Invalidate(path)
		}
		return source, err
	})
	if err != nil {
		return nil, err
	}
	return value.(*baseConfigSource), nil
}

func parseBaseConfig(data []byte) *baseConfigSource {
	values, err := unmarshalData(data)
	return &baseConfigSource{raw: data, values: values, err: err}
}

func (s *baseConfigSource) decode(description string) (*baseDefinition, error) {
	if s == nil || len(s.raw) == 0 {
		return nil, nil
	}
	if s.err != nil {
		return nil, fmt.Errorf("failed to unmarshal %s: %w", description, s.err)
	}
	def, err := decode(cloneMap(s.values))
	if err != nil {
		return nil, fmt.Errorf("failed to decode %s: %w", description, err)
	}
	return &baseDefinition{definition: def, source: s}, nil
}

// InvalidBaseConfigError reports a base config file that is no valid YAML.
type InvalidBaseConfigError struct {
	Path string
	Err  error
}

func (e *InvalidBaseConfigError) Error() string {
	return fmt.Sprintf("failed to unmarshal base config %s: %v", e.Path, e.Err)
}

func (e *InvalidBaseConfigError) Unwrap() error { return e.Err }

// MergeBaseConfigFiles returns the content of one base config with the
// settings of files, each over the one before it. A file that does not exist
// or that sets nothing is left out. The content of a file that is left alone
// is returned as it is, and a merged one has no comments. The content is nil
// when no file sets anything. An *InvalidBaseConfigError names a file that is
// no valid YAML.
func MergeBaseConfigFiles(files ...string) ([]byte, error) {
	var merged *baseConfigSource
	for _, file := range files {
		data, err := fileutil.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("failed to read base config %s: %w", file, err)
		}
		source := parseBaseConfig(data)
		switch {
		case source.err != nil:
			return nil, &InvalidBaseConfigError{Path: file, Err: source.err}
		case len(source.values) == 0:
			continue
		case merged == nil:
			merged = source
			continue
		}
		values, err := mergeDefinitionMaps(merged.values, source.values)
		if err != nil {
			return nil, fmt.Errorf("failed to merge base config %s: %w", file, err)
		}
		raw, err := marshalDefinitionYAML(values)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal merged base config: %w", err)
		}
		merged = &baseConfigSource{raw: raw, values: values}
	}
	if merged == nil {
		return nil, nil
	}
	return merged.raw, nil
}
