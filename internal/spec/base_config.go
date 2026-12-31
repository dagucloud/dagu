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

// ErrBaseConfig matches the error of a DAG load that failed because of the
// base config rather than the DAG.
var ErrBaseConfig = errors.New("invalid base config")

// baseConfigError marks err, a load error, as caused by the base config. It
// matches [ErrBaseConfig] and reads as err.
type baseConfigError struct{ err error }

func (e *baseConfigError) Error() string        { return e.err.Error() }
func (e *baseConfigError) Unwrap() error        { return e.err }
func (e *baseConfigError) Is(target error) bool { return target == ErrBaseConfig }

// InvalidBaseConfigError reports a base config file that no DAG can load
// with.
type InvalidBaseConfigError struct {
	Path string
	Err  error
}

func (e *InvalidBaseConfigError) Error() string {
	return fmt.Sprintf("invalid base config %s: %v", e.Path, e.Err)
}

func (e *InvalidBaseConfigError) Unwrap() error { return e.Err }

// MergeBaseConfigFiles returns the content of one base config with the
// settings of the file base, and those of the file override over them. When
// only one of them exists and sets anything, its content is returned as it
// is; a merged one has no comments. The content is nil when neither sets
// anything. An *InvalidBaseConfigError names the file that is no valid YAML
// or whose env cannot be merged.
func MergeBaseConfigFiles(base, override string) ([]byte, error) {
	lower, err := readBaseConfigFile(base)
	if err != nil {
		return nil, err
	}
	upper, err := readBaseConfigFile(override)
	if err != nil {
		return nil, err
	}
	switch {
	case lower == nil && upper == nil:
		return nil, nil
	case upper == nil:
		return lower.raw, nil
	case lower == nil:
		return upper.raw, nil
	}
	values, err := mergeDefinitionMaps(lower.values, upper.values)
	switch {
	case errors.Is(err, errInvalidBaseEnv):
		return nil, &InvalidBaseConfigError{Path: base, Err: err}
	case err != nil:
		return nil, &InvalidBaseConfigError{Path: override, Err: err}
	}
	merged, err := marshalDefinitionYAML(values)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal merged base config: %w", err)
	}
	return merged, nil
}

// readBaseConfigFile returns the base config at path, or nil when the file
// does not exist or sets nothing.
func readBaseConfigFile(path string) (*baseConfigSource, error) {
	if path == "" {
		return nil, nil
	}
	data, err := fileutil.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read base config %s: %w", path, err)
	}
	source := parseBaseConfig(data)
	if source.err != nil {
		return nil, &InvalidBaseConfigError{Path: path, Err: source.err}
	}
	if len(source.values) == 0 {
		return nil, nil
	}
	return source, nil
}
