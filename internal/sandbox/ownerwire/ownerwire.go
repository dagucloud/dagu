// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/opencontainers/go-digest"

	"github.com/dagucloud/dagu/v2/internal/sandbox/image"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// A connection to the owner starts with a request, as a frame: the length
// of its JSON in four bytes in big-endian order, and the JSON. The owner
// answers with frames of reply:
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

// request is the first frame of a connection to the owner.
type request struct {
	Lease   *leaseRequest   `json:"lease,omitempty"`
	Session *sessionRequest `json:"session,omitempty"`
	Stop    *stopRequest    `json:"stop,omitempty"`
}

// leaseRequest asks to use the sandbox with settings.
type leaseRequest struct {
	// Build is the Go build ID of the dagu that asks. An owner of another
	// build retires.
	Build string `json:"build"`
	// Programs is the stamp of the programs of sandboxes, which the dagu
	// that asks verified.
	Programs string      `json:"programs"`
	Settings settings    `json:"settings"`
	Login    image.Login `json:"login"`
	// Limits are those of the configuration of the dagu that asks.
	Limits limits `json:"limits"`
	// Namespaces tells that namespaces are on, so that a command that an
	// error names names the namespace of the sandbox.
	Namespaces bool `json:"namespaces,omitempty"`
	// Use is the step that asks, and is zero for a shell.
	Use Use `json:"use"`
	// Shell asks for the sandbox with the settings that it has, but Deny of
	// Settings, and marks it kept. Settings are those of a sandbox that the
	// owner makes.
	Shell bool `json:"shell,omitempty"`
}

// limits are the keys of the configuration that bound the sandboxes of a
// host (Spec 117, "Configuration"). They come with each lease, since the
// configuration can change while an owner runs.
type limits struct {
	MaxRunning int   `json:"maxRunning"`
	MaxMemory  int64 `json:"maxMemory"`
	// MaxDisk also bounds a pull of an image.
	MaxDisk    int64         `json:"maxDisk"`
	KeepUnused time.Duration `json:"keepUnused"`
}

// sessionRequest asks to run a command in the sandbox of a lease, which
// has the access to the host of Access.
type sessionRequest struct {
	Lease string `json:"lease"`
	Access
}

// stopRequest asks to stop the sandbox, and with Delete to delete its
// files, unless it is in use: for a person, or for a step of another
// sandbox that needs its place among sandbox.max_running.
type stopRequest struct {
	Delete bool `json:"delete,omitempty"`
}

// reply is a frame of the owner. One field is set.
type reply struct {
	// Note is a line for the log of the step.
	Note string `json:"note,omitempty"`
	// Making is the image from which the owner begins to make a new sandbox
	// for the lease, before it has the image.
	Making string `json:"making,omitempty"`
	// Ready grants a lease.
	Ready *ready `json:"ready,omitempty"`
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
	Stopped *stopped `json:"stopped,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// stopped answers a stop request.
type stopped struct {
	// InUse tells what uses the sandbox, or waits for it, which the owner
	// therefore left as it was. It is empty when the owner stopped it.
	InUse string `json:"inUse,omitempty"`
	// Missing tells that the folder held no sandbox.
	Missing bool `json:"missing,omitempty"`
}

// ready is a granted lease.
type ready struct {
	Lease string `json:"lease"`
	// Env holds the variables of the image.
	Env []string `json:"env"`
	// Image and Digest name the image that the sandbox was made from.
	Image  string        `json:"image"`
	Digest digest.Digest `json:"digest"`
}

// settings are what a sandbox is made or restarted with. A sandbox keeps
// the image of its Image from when it was made.
type settings struct {
	Image string `json:"image"`
	// Network is the key network, sorted, or nil for the Internet.
	Network []string `json:"network"`
	// Deny is sandbox.deny_network of the host, sorted.
	Deny   []string `json:"deny"`
	CPUs   int      `json:"cpus"`
	Memory int64    `json:"memory"`
	Disk   int64    `json:"disk"`
}

func (s settings) equal(o settings) bool {
	return s.Image == o.Image && (s.Network == nil) == (o.Network == nil) && slices.Equal(s.Network, o.Network) &&
		slices.Equal(s.Deny, o.Deny) && s.CPUs == o.CPUs && s.Memory == o.Memory && s.Disk == o.Disk
}

func writeFrame(w io.Writer, v any) error {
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

// readFrame reads a frame into v. It reads no byte past the frame.
func readFrame(r io.Reader, v any) error {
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
