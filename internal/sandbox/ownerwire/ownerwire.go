// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package ownerwire is the protocol between a dagu that uses a sandbox and
// the owner of the sandbox: how a dagu starts an owner, and the messages
// over the socket of the owner.
package ownerwire

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// Command is the hidden command of dagu that runs an owner. The owner reads
// a Config on its standard input, and prints ReadyLine once it takes
// connections, or why it cannot.
const Command = "sandbox-owner"

// ReadyLine is what an owner prints once it takes connections.
const ReadyLine = "ready"

// RequestTimeout bounds the wait of the owner for the request of a client,
// and the wait of a client for an answer that the owner gives at once.
const RequestTimeout = 10 * time.Second

// Config is what an owner reads on its standard input. What the
// configuration of dagu sets comes with each lease instead, since it can
// change while an owner runs.
type Config struct {
	// Dir is the folder of the sandbox.
	Dir string `json:"dir"`
	// Host is the folder of the sandboxes of the host, Host.Dir.
	Host string `json:"host"`
	// Namespace is the namespace of the sandbox, and Name the name of a
	// named sandbox, which is empty for a sandbox of a run.
	Namespace storage.Namespace `json:"namespace"`
	Name      string            `json:"name,omitempty"`
	// Images is the folder of the image store.
	Images string `json:"images"`
	// RunLock is the lock that the process of the DAG run that owns the
	// sandbox holds shared while the run lasts. It is empty for a named
	// sandbox.
	RunLock string `json:"runLock,omitempty"`
	// Build is the build of dagu of the process that starts the owner,
	// which the owner must run.
	Build string `json:"build"`
	// Configured holds the settings of the host that the configuration of
	// the process that starts the owner sets, until a lease brings others.
	Configured storage.HostSettings `json:"configured"`
}

// A connection to the owner starts with a request, as a frame: the length
// of its JSON in four bytes in big-endian order, and the JSON. The owner
// answers with frames of Reply:
//
//	lease:   notes, then ready, retired, or an error. The lease lasts
//	         until the client closes the connection.
//	session: notes, then the shares, or an error. The connection then
//	         carries the session of package wire, which the owner relays.
//	stop:    stopped, with what uses the sandbox, which the owner then
//	         leaves as it is, or with missing, once the owner ended; or
//	         stopping, once the owner agreed, and then stopped or an
//	         error once it stopped the sandbox and ended.
const maxFrame = 1 << 20

// Request is the first frame of a connection to the owner.
type Request struct {
	Lease   *LeaseRequest   `json:"lease,omitempty"`
	Session *SessionRequest `json:"session,omitempty"`
	Stop    *StopRequest    `json:"stop,omitempty"`
}

// LeaseRequest asks to use the sandbox with settings.
type LeaseRequest struct {
	// Build is the Go build ID of the dagu that asks. An owner of another
	// build retires.
	Build string `json:"build"`
	// Programs is the stamp of the programs of sandboxes, which the dagu
	// that asks verified.
	Programs string           `json:"programs"`
	Settings storage.Settings `json:"settings"`
	Login    image.Login      `json:"login"`
	// Configured holds the settings of the host that the configuration of
	// the dagu that asks sets.
	Configured storage.HostSettings `json:"configured"`
	// Defaults are the defaults of the host for a new sandbox, as the dagu
	// that asks read them once for the step.
	Defaults storage.Defaults `json:"defaults"`
	// Namespaces tells that namespaces are on, so that a command that an
	// error names names the namespace of the sandbox.
	Namespaces bool `json:"namespaces,omitempty"`
	// Use is the step that asks, and is zero for a shell.
	Use storage.Use `json:"use"`
	// Shell asks for the sandbox with the settings that it has, but Deny of
	// Settings. Settings are those of a sandbox that the owner makes.
	Shell bool `json:"shell,omitempty"`
}

// SessionRequest asks to run a command in the sandbox of a lease, which
// has the access to the host of Access.
type SessionRequest struct {
	Lease string `json:"lease"`
	Access
}

// Share is a folder or a file of the host that a command sees at Path, an
// absolute path.
type Share struct {
	Path string `json:"path"`
	// Source is its absolute path on the host, or "" for Path.
	Source string `json:"source,omitempty"`
	// ReadOnly keeps the programs of the sandbox from changing it.
	ReadOnly bool `json:"readOnly,omitempty"`
}

// Access is what a command of a sandbox reaches of the host, besides the
// network that its sandbox has.
type Access struct {
	// Shares are the folders and files of the host that the command sees.
	Shares []Share `json:"shares"`
	// Services are the ports of 127.0.0.1 at which the caller serves the
	// command, such as the relay of its model. The programs of the sandbox
	// reach each at the same port of their own 127.0.0.1, whatever the key
	// network says, and only while the command runs. Those of other commands
	// reach them too, so a service that must know its command asks for a
	// secret.
	Services []int `json:"services,omitempty"`
	// Excluded are the excluded folders of the command, at their absolute
	// paths, at which the command has folders of the sandbox instead.
	Excluded []string `json:"excluded,omitempty"`
}

// StopRequest asks to stop the sandbox, and with Delete to delete its
// files, unless it is in use: for a person, or for a step of another
// sandbox that needs its share of the limits of the host.
type StopRequest struct {
	Delete bool `json:"delete,omitempty"`
}

// Reply is a frame of the owner. One field is set.
type Reply struct {
	// Note is a line for the log of the step.
	Note string `json:"note,omitempty"`
	// Making is the image from which the owner begins to make a new sandbox
	// for the lease, before it has the image.
	Making string `json:"making,omitempty"`
	// Ready grants a lease.
	Ready *Ready `json:"ready,omitempty"`
	// Retired tells that the owner runs another build of dagu, and ends
	// when the sandbox is idle.
	Retired bool `json:"retired,omitempty"`
	// Shares accepts a session, with the shares of its command.
	Shares *[]wire.Share `json:"shares,omitempty"`
	// Stopping tells that the owner agreed to stop the sandbox, which it
	// then does whatever the client does, and tells next how the stop
	// went.
	Stopping bool `json:"stopping,omitempty"`
	// Stopped answers a stop request.
	Stopped *Stopped `json:"stopped,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// Stopped answers a stop request.
type Stopped struct {
	// InUse tells what uses the sandbox, or waits for it, which the owner
	// therefore left as it was. It is empty when the owner stopped it.
	InUse string `json:"inUse,omitempty"`
	// Missing tells that the folder held no sandbox.
	Missing bool `json:"missing,omitempty"`
}

// Ready is a granted lease.
type Ready struct {
	Lease string `json:"lease"`
	// Env holds the variables of the image.
	Env []string `json:"env"`
	// Image and Digest name the image that the sandbox was made from.
	Image  string        `json:"image"`
	Digest digest.Digest `json:"digest"`
}

// WriteFrame writes v as a frame.
func WriteFrame(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(data) > maxFrame {
		return fmt.Errorf("a message of %d bytes is over the limit of %d", len(data), maxFrame)
	}
	_, err = w.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(data))), data...)) //nolint:gosec // checked above
	return err
}

// ReadFrame reads a frame into v. It reads no byte past the frame.
func ReadFrame(r io.Reader, v any) error {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(size[:])
	if n > maxFrame {
		return fmt.Errorf("a message of %d bytes is over the limit of %d", n, maxFrame)
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}
