// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

const (
	localContextName = "local"

	fileExtension   = ".json"
	currentFileName = "current"
	dirPermissions  = 0750
	filePermissions = 0600
)

var (
	errCLIContextNotFound      = errors.New("context not found")
	errCLIContextAlreadyExists = errors.New("context already exists")
)

type cliContext struct {
	Name           string `json:"name"`
	Description    string `json:"description,omitempty"`
	ServerURL      string `json:"server_url"`
	APIKey         string `json:"api_key,omitempty"`
	SkipTLSVerify  bool   `json:"skip_tls_verify,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

type storedContext struct {
	Name           string `json:"name"`
	Description    string `json:"description,omitempty"`
	ServerURL      string `json:"server_url"`
	APIKeyEnc      string `json:"api_key_enc,omitempty"`
	SkipTLSVerify  bool   `json:"skip_tls_verify,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

func (s storedContext) toContext(enc *crypto.Encryptor) (*cliContext, error) {
	apiKey, err := enc.Decrypt(s.APIKeyEnc)
	if err != nil {
		return nil, fmt.Errorf("decrypt api key: %w", err)
	}
	return &cliContext{
		Name:           s.Name,
		Description:    s.Description,
		ServerURL:      s.ServerURL,
		APIKey:         apiKey,
		SkipTLSVerify:  s.SkipTLSVerify,
		TimeoutSeconds: s.TimeoutSeconds,
	}, nil
}

func newStoredContext(ctx *cliContext, enc *crypto.Encryptor) (*storedContext, error) {
	apiKeyEnc, err := enc.Encrypt(ctx.APIKey)
	if err != nil {
		return nil, fmt.Errorf("encrypt api key: %w", err)
	}
	return &storedContext{
		Name:           ctx.Name,
		Description:    ctx.Description,
		ServerURL:      ctx.ServerURL,
		APIKeyEnc:      apiKeyEnc,
		SkipTLSVerify:  ctx.SkipTLSVerify,
		TimeoutSeconds: ctx.TimeoutSeconds,
	}, nil
}

type cliContextStore struct {
	baseDir   string
	encryptor *crypto.Encryptor
	mu        sync.RWMutex
}

func newCLIContextStore(dataDir, contextsDir string) (*cliContextStore, error) {
	encKey, err := crypto.ResolveKey(dataDir)
	if err != nil {
		return nil, err
	}
	enc, err := crypto.NewEncryptor(encKey)
	if err != nil {
		return nil, err
	}
	return newCLIContextStoreWithEncryptor(contextsDir, enc)
}

func newCLIContextStoreWithEncryptor(baseDir string, enc *crypto.Encryptor) (*cliContextStore, error) {
	if baseDir == "" {
		return nil, errors.New("clicontext: baseDir cannot be empty")
	}
	if enc == nil {
		return nil, errors.New("clicontext: encryptor cannot be nil")
	}
	if err := os.MkdirAll(baseDir, dirPermissions); err != nil {
		return nil, fmt.Errorf("clicontext: create directory: %w", err)
	}
	return &cliContextStore{baseDir: baseDir, encryptor: enc}, nil
}

func (s *cliContextStore) ValidateContext(ctx *cliContext) error {
	if ctx == nil {
		return errors.New("context is required")
	}
	normalizeContext(ctx)
	if err := validateStoredName(ctx.Name); err != nil {
		return err
	}
	if !strings.HasPrefix(ctx.APIKey, "dagu_") {
		return errors.New("api key must use the dagu_ prefix")
	}
	u, err := url.Parse(ctx.ServerURL)
	if err != nil {
		return fmt.Errorf("invalid server URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("server URL must use http or https")
	}
	if u.Host == "" {
		return errors.New("server URL must include a host")
	}
	if u.User != nil {
		return errors.New("server URL must not include credentials")
	}
	// url.Parse records a bare trailing ? only as ForceQuery and drops a bare #
	// entirely, so reject either delimiter in the raw string.
	if strings.ContainsAny(ctx.ServerURL, "?#") {
		return errors.New("server URL must not include query parameters or fragments")
	}
	if ctx.TimeoutSeconds < 0 {
		return errors.New("timeout must not be negative")
	}
	return nil
}

func (s *cliContextStore) Create(_ context.Context, ctx *cliContext) error {
	if err := s.ValidateContext(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.contextPath(ctx.Name)
	if _, err := os.Stat(path); err == nil {
		return errCLIContextAlreadyExists
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return s.writeContext(path, ctx)
}

func (s *cliContextStore) Update(_ context.Context, ctx *cliContext) error {
	if err := s.ValidateContext(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.contextPath(ctx.Name)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return errCLIContextNotFound
	} else if err != nil {
		return err
	}
	return s.writeContext(path, ctx)
}

func (s *cliContextStore) Delete(_ context.Context, name string) error {
	if name == "" || name == localContextName {
		return errCLIContextNotFound
	}
	if err := validateStoredName(name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.contextPath(name)
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return errCLIContextNotFound
	} else if err != nil {
		return err
	}
	// A directory or other non-regular entry at this path is not a stored
	// context, so it must not be removed or drive a marker change.
	if !info.Mode().IsRegular() {
		return errCLIContextNotFound
	}
	// Move the current marker off the context before the file disappears, so a
	// failure to update the marker cannot leave it naming a deleted context.
	current, err := s.currentLocked()
	switch {
	case err == nil && current == name:
		if err := s.writeCurrentLocked(localContextName); err != nil {
			return err
		}
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return err
	}
	if err := os.Remove(path); errors.Is(err, os.ErrNotExist) {
		return errCLIContextNotFound
	} else if err != nil {
		return err
	}
	return nil
}

func (s *cliContextStore) Get(_ context.Context, name string) (*cliContext, error) {
	if name == localContextName {
		return &cliContext{Name: localContextName}, nil
	}
	if err := validateStoredName(name); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.readContext(s.contextPath(name))
}

func (s *cliContextStore) List(_ context.Context) ([]*cliContext, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entries, err := os.ReadDir(s.baseDir)
	if err != nil {
		return nil, err
	}
	var contexts []*cliContext
	var readErrs []error
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != fileExtension {
			continue
		}
		if entry.Name() == currentFileName+fileExtension {
			continue
		}
		ctx, err := s.readContext(filepath.Join(s.baseDir, entry.Name()))
		if err != nil {
			readErrs = append(readErrs, err)
			continue
		}
		contexts = append(contexts, ctx)
	}
	sort.Slice(contexts, func(i, j int) bool { return contexts[i].Name < contexts[j].Name })
	if len(readErrs) > 0 {
		return contexts, errors.Join(readErrs...)
	}
	return contexts, nil
}

func (s *cliContextStore) Current(_ context.Context) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	current, err := s.currentLocked()
	if errors.Is(err, os.ErrNotExist) {
		return localContextName, nil
	}
	return current, err
}

func (s *cliContextStore) Use(_ context.Context, name string) error {
	if name == "" || name == localContextName {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.writeCurrentLocked(localContextName)
	}
	if err := validateStoredName(name); err != nil {
		return err
	}
	// Read the context and write the marker under one exclusive lock so the
	// marker cannot end up naming a context removed after the check.
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.readContext(s.contextPath(name)); err != nil {
		return err
	}
	return s.writeCurrentLocked(name)
}

// hasStoredContexts reports whether dir, a context store directory, holds a
// stored context, whose API key the store key encrypts.
func hasStoredContexts(dir string) (bool, error) {
	entries, err := fileutil.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() && filepath.Ext(name) == fileExtension && name != currentFileName+fileExtension {
			return true, nil
		}
	}
	return false, nil
}

// validateStoredName reports whether name may address a context file in the
// store directory. Reserved names and anything that does not resolve to a flat
// file name directly inside the directory are rejected. Every caller must pass
// a name through this before building a path with contextPath.
func validateStoredName(name string) error {
	if name == "" {
		return errors.New("context name is required")
	}
	if name == localContextName || name == currentFileName {
		return fmt.Errorf("%q and %q are reserved", localContextName, currentFileName)
	}
	if strings.ContainsAny(name, `/\`) {
		return errors.New("context name cannot contain path separators")
	}
	if !filepath.IsLocal(name) {
		return fmt.Errorf("invalid context name %q", name)
	}
	return nil
}

func (s *cliContextStore) contextPath(name string) string {
	return filepath.Join(s.baseDir, name+fileExtension)
}

func (s *cliContextStore) writeContext(path string, ctx *cliContext) error {
	stored, err := newStoredContext(ctx, s.encryptor)
	if err != nil {
		return err
	}
	return fileutil.WriteJSONAtomic(path, stored, filePermissions)
}

func (s *cliContextStore) readContext(path string) (*cliContext, error) {
	data, err := os.ReadFile(path) //nolint:gosec // path is built from a validated context name
	if errors.Is(err, os.ErrNotExist) {
		return nil, errCLIContextNotFound
	}
	file := filepath.Base(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	var stored storedContext
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("decode %s: %w", file, err)
	}
	ctx, err := stored.toContext(s.encryptor)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return ctx, nil
}

func normalizeContext(ctx *cliContext) {
	if ctx == nil {
		return
	}
	ctx.Name = strings.TrimSpace(ctx.Name)
	ctx.ServerURL = strings.TrimSpace(ctx.ServerURL)
	ctx.APIKey = strings.TrimSpace(ctx.APIKey)
}

func (s *cliContextStore) currentLocked() (string, error) {
	data, err := os.ReadFile(filepath.Join(s.baseDir, currentFileName))
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(string(data))
	if name == "" {
		return localContextName, nil
	}
	return name, nil
}

func (s *cliContextStore) writeCurrentLocked(name string) error {
	return fileutil.WriteFileAtomic(filepath.Join(s.baseDir, currentFileName), []byte(name), filePermissions)
}
