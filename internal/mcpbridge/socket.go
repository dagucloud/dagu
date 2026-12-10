// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcpbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/desktop"
	"github.com/dagucloud/dagu/v2/internal/persis/file/discovery"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/api/pathutil"
)

const (
	// socketHost is the host of the URLs of the local socket, which the
	// server does not check.
	socketHost = "localhost"
	// checkTimeout bounds the connection to the local socket and the check
	// of its server.
	checkTimeout = 10 * time.Second
	// maxHealthSize bounds the health reply that the check reads.
	maxHealthSize = 64 << 10
)

var (
	// errNoRecord reports a profile that no running server serves on the
	// local socket.
	errNoRecord = errors.New("no discovery record names a server of the local socket")
	// errServerChanged reports a server that is not the instance that the
	// discovery record names, as after a restart.
	errServerChanged = errors.New("another server serves the local socket")
)

// Socket locates the server that serves the local socket of a profile, so
// that the key reaches no process that holds the TCP port.
type Socket struct {
	// Path is the path of the local socket.
	Path string
	// Records is the folder of the private discovery records of the runtime
	// folder.
	Records discovery.Folder
	// Profile is the ID of the profile.
	Profile desktop.ProfileID
}

// Locate implements Locator. It takes the paths of the server from the
// private discovery record of the profile that names the local socket, since
// the server's settings may give them otherwise than the client's. Before a
// connection carries a request, it checks that the server runs as the user,
// serves the profile, and is the instance of the record.
func (s Socket) Locate(context.Context) (*Server, error) {
	record, err := s.record()
	if err != nil {
		return nil, err
	}
	health := pathutil.BuildPublicEndpointPath(record.APIPath, "health")
	endpoint := url.URL{Scheme: "http", Host: socketHost, Path: pathutil.BuildPublicEndpointPath(record.BasePath, "mcp")}
	return &Server{
		Endpoint: endpoint.String(),
		// The transport uses no proxy of the environment, so every request
		// goes to the local socket.
		Client: &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return s.dial(ctx, health, record.InstanceID)
			},
		}},
	}, nil
}

// record returns the latest private record of a running server of the
// profile that serves the local socket.
func (s Socket) record() (discovery.Record, error) {
	// Records that cannot be read are left out.
	records, readErr := s.Records.Running(string(s.Profile))
	var latest *discovery.Record
	for i, record := range records {
		if record.LocalSocket && (latest == nil || record.StartedAt.After(latest.StartedAt)) {
			latest = &records[i]
		}
	}
	if latest == nil {
		return discovery.Record{}, errors.Join(errNoRecord, readErr)
	}
	return *latest, nil
}

// dial connects to the local socket and checks its server with the health
// endpoint at healthPath, expecting the server of the instance instance. It
// fails with *dialError, as nothing reached the server but the check.
func (s Socket) dial(ctx context.Context, healthPath, instance string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	conn, err := desktop.DialSocket(ctx, s.Path)
	if err != nil {
		return nil, &dialError{err: err}
	}
	if err := s.check(ctx, conn, healthPath, instance); err != nil {
		_ = conn.Close()
		return nil, &dialError{err: err}
	}
	return conn, nil
}

// check reads the health endpoint at path on conn, without a credential,
// and fails unless the server serves the profile and is the instance
// instance. The connection then carries the requests of the bridge.
func (s Socket) check(ctx context.Context, conn net.Conn, path, instance string) error {
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+socketHost+path, nil)
	if err != nil {
		return err
	}
	if err := req.Write(conn); err != nil {
		return err
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHealthSize))
	_ = resp.Body.Close()
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health answered %s", resp.Status)
	}
	// Whatever the reader holds beyond the reply would be lost.
	if reader.Buffered() > 0 {
		return errors.New("the server sent more than the health reply")
	}
	var health struct {
		InstanceID string `json:"instanceId"`
		ProfileID  string `json:"profileId"`
	}
	if err := json.Unmarshal(body, &health); err != nil {
		return fmt.Errorf("read health: %w", err)
	}
	if health.ProfileID != string(s.Profile) {
		return &profileError{path: s.Path}
	}
	if health.InstanceID != instance {
		return errServerChanged
	}
	return conn.SetDeadline(time.Time{})
}

// profileError reports a local socket whose server serves another profile.
type profileError struct {
	path string
}

func (e *profileError) Error() string {
	return "The local socket " + e.path + " belongs to another profile"
}

// dialError reports a connection that the bridge did not use, so the
// request it was for reached no server.
type dialError struct {
	err error
}

func (e *dialError) Error() string {
	return e.err.Error()
}

func (e *dialError) Unwrap() error {
	return e.err
}
