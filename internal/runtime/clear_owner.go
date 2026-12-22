// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/sock"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// A status socket is readable by other local processes. Publish a single-use
// digest under auth; only the authenticated request carries the random nonce.
type clearGrant struct {
	Input   ClearInput
	Nonce   string
	Expires time.Time
}

func (m *Manager) clearGrantPath(owner ir.DAGRunRef, token []byte) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%s\x00", m.SocketAddr(owner))
	h.Write(token)
	return filepath.Join(m.dataDir, "auth", "clear", fmt.Sprintf("%x", h.Sum(nil)))
}

func (m *Manager) ConsumeClearGrant(token []byte, owner ir.DAGRunRef) (ClearInput, bool) {
	var grant clearGrant
	if m.dataDir == "" || json.Unmarshal(token, &grant) != nil || grant.Input.Run != owner || grant.Nonce == "" || !m.nowFunc().Before(grant.Expires) {
		return ClearInput{}, false
	}
	path := m.clearGrantPath(owner, token)
	dir := filepath.Dir(path)
	if fileutil.CheckOnlyOwnerWrites(filepath.Dir(dir)) != nil || fileutil.CheckPrivate(dir) != nil || fileutil.Remove(path) != nil {
		return ClearInput{}, false
	}
	return grant.Input, true
}

func (m *Manager) ExecutionDirectory(ctx context.Context, ref ir.DAGRunRef, id string) string {
	attempts, err := m.dagRunRepository.ListAttempts(ctx, ref)
	if err != nil {
		return ""
	}
	for _, attempt := range attempts {
		if attempt.ID() == id {
			if provider, ok := attempt.(interface{ Dir() string }); ok {
				return provider.Dir()
			}
		}
	}
	return ""
}

// ClearStep contacts only this installation's current owner, never a launch
// or retry path. A lost reply must not trigger a second request.
func (m *Manager) ClearStep(ctx context.Context, input ClearInput) (ClearResult, error) {
	rejected := ClearResult{Error: clearUnavailable}
	if m.dataDir == "" {
		return rejected, nil
	}
	token, err := json.Marshal(clearGrant{input, rand.Text(), m.nowFunc().Add(5 * time.Second)})
	if err != nil {
		return rejected, err
	}
	path := m.clearGrantPath(input.Run, token)
	dir := filepath.Dir(path)
	auth := filepath.Dir(dir)
	if err := os.MkdirAll(auth, 0700); err != nil {
		return rejected, err
	}
	if err := fileutil.CheckOnlyOwnerWrites(auth); err != nil {
		return rejected, err
	}
	if err := fileutil.CheckPrivate(dir); errors.Is(err, os.ErrNotExist) {
		if err := fileutil.MkdirPrivate(dir); err != nil {
			return rejected, err
		}
	} else if err != nil {
		return rejected, err
	}
	if err := os.Mkdir(path, 0700); err != nil {
		return rejected, err
	}
	defer func() { _ = fileutil.Remove(path) }()
	body, err := sock.NewClient(m.SocketAddr(input.Run)).RequestContext(ctx, http.MethodPost, "/clear", bytes.NewReader(token))
	if errors.Is(err, sock.ErrUnexpectedStatus) || errors.Is(err, os.ErrNotExist) {
		return rejected, nil
	}
	if err != nil {
		return rejected, err
	}
	var result ClearResult
	if err := json.Unmarshal([]byte(body), &result); err != nil {
		return rejected, err
	}
	return result, nil
}
