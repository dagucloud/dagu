// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package wire is the protocol between the host and init, the first process
// of a sandbox.
//
// The host opens no stream: init opens them. The protocol needs only a
// stream of bytes: in gVisor, init asks the host for a Unix socket on the
// one at HostFD, and the VM on a Mac gives vsock. The host trusts a stream
// no more than the sandbox. In gVisor, only init holds HostFD and its
// streams, but init shares the sandbox with programs that run as root. In
// the VM, every program in the sandbox runs as root and can open a stream
// as init does: a session stream that a program opened receives the next
// command of any step that uses the sandbox, and reports its outcome.
//
// A stream starts with a hello, which names its kind and the version of the
// protocol, and the host closes a stream whose version is not its own. A
// session stream then carries one command:
//
//	host                                  init
//	Start                         ->
//	                              <-      SetupWaits, if the command is a
//	                                      setup that waits for another
//	                              <-      Started, or StartFailed or
//	                                      SetupDone and the end
//	Stdin, CloseStdin, Signal,    ->      (in any order, until Exit)
//	Resize
//	                              <-      Stdout, Stderr, StdinCredit, Refused
//	                              <-      OutOfMemory, DiskFull (in the VM)
//	                              <-      SetupNotRecorded, if the command
//	                                      is a setup that init could not
//	                                      record
//	                              <-      Exit, and the end
//
// On the host, the owner of the sandbox relays each session between init and
// the client of the command, which may be another process, and adds Limit to
// what the client receives: for the limits that the owner watches, and in
// place of OutOfMemory and DiskFull.
//
// The host sends no more Stdin than init has granted: StdinWindow at the
// start, and the bytes of each StdinCredit after.
//
// A network stream carries one TCP connection of a program in the sandbox:
// init sends Dial, the host sends Answer, and if the host connected, both
// sides then send the bytes of the connection.
//
// A service stream does the same for a connection to a service of the
// command, a port of 127.0.0.1 in Start.Services: it starts with DialService
// in place of Dial.
//
// In the VM on a Mac, init opens one control stream, before any other stream
// and before any program of the sandbox runs, so the host takes the first
// stream for it. It carries what concerns the whole sandbox:
//
//	host                                  init
//	Sync                          ->
//	                              <-      Synced
//	                              <-      MemoryHeld, after which the host
//	                                      closes the console
//	                              <-      Stopped, once the console closed
//	closes the stream, and the VM
//	powers off
//
// A message is a frame: its type in one byte, the length of its payload in
// four bytes in big-endian order, and the payload. Each type has a limit on
// its length, and a reader refuses a type that the other side does not send.
// The host treats each message from init as hostile.
package wire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// Version is the version of the protocol. A host and an init of different
// versions do not talk.
const Version = 1

// What the host provides in the sandbox before init starts.
const (
	// HostFD is the descriptor of init, in gVisor, of a Unix socket of
	// messages on which init asks the host for streams: each message that
	// init sends asks for one, and the host answers each with a message
	// that carries the end of init of a new stream.
	HostFD = 3
	// ShareRoot is the folder in which each folder or file that the host
	// shares with the sandbox appears under the name of its Share, for init
	// alone.
	ShareRoot = "/.dagu/shares"
)

// Ports of vsock of the host, at which init reaches the host in the VM on a
// Mac instead of at HostFD.
const (
	// HostPort is the port at which init opens the streams of package wire.
	HostPort = 1024
	// ConsolePort is the port of the console of init: a stream that init
	// opens once, before any program of the sandbox runs, and to which it
	// writes its log. The host writes the time to it, as WriteClock does,
	// for init to set the clock of the VM. When the host closes it, init
	// ends every process, writes the VM's disk, sends Stopped on the control
	// stream, and powers the VM off.
	ConsolePort = 1025
)

// WriteClock writes t to the console of init, as its Unix time in
// nanoseconds, in eight bytes in big-endian order.
func WriteClock(w io.Writer, t time.Time) error {
	_, err := w.Write(binary.BigEndian.AppendUint64(nil, uint64(t.UnixNano()))) //nolint:gosec // a time after 1970.
	return err
}

// ReadClock reads a time that WriteClock wrote.
func ReadClock(r io.Reader) (time.Time, error) {
	var p [8]byte
	if _, err := io.ReadFull(r, p[:]); err != nil {
		return time.Time{}, err
	}
	return time.Unix(0, int64(binary.BigEndian.Uint64(p[:]))), nil //nolint:gosec // a time that WriteClock wrote.
}

// Limits of a payload.
const (
	// MaxData is the most bytes of a Stdin, Stdout, or Stderr message.
	MaxData = 32 << 10
	// StdinWindow is the most bytes of Stdin that the host sends before init
	// grants more.
	StdinWindow = 256 << 10
	// maxStart bounds Start, and lies above the 2 MiB that Linux allows for
	// the arguments and environment of a program.
	maxStart = 4 << 20
	// maxFound bounds Found: a few paths of at most 4 KiB, as Linux allows.
	maxFound = 64 << 10
	// MaxForget is the most folders of Forget, and of Forgot.
	MaxForget = 256
	// maxForget bounds Forget and Forgot: MaxForget paths of at most 4 KiB,
	// as Linux allows.
	maxForget = 4 + MaxForget*(4+4<<10)
	// maxText bounds the reason of StartFailed.
	maxText = 1 << 10
	// maxHost is the length of the longest host name.
	maxHost = 253
)

// ErrProtocol is the error of a message that breaks the protocol.
var ErrProtocol = errors.New("sandbox protocol violation")

// ErrInvalid is the error of a message that Writer does not send, because it
// would break the protocol, such as one over the limit of its type.
var ErrInvalid = errors.New("invalid sandbox message")

// ErrVersion is the error of a hello of another version.
var ErrVersion = errors.New("sandbox protocol version mismatch")

// Kind is what a stream carries.
type Kind uint8

const (
	// KindSession carries one command.
	KindSession Kind = 1
	// KindNetwork carries one TCP connection of a program in the sandbox.
	KindNetwork Kind = 2
	// KindControl is the control stream of the VM on a Mac.
	KindControl Kind = 3
	// KindService carries one TCP connection of a program in the sandbox to
	// a service of a command.
	KindService Kind = 4
)

var magic = [4]byte{'D', 'S', 'B', 'X'}

// WriteHello starts a stream of a kind.
func WriteHello(w io.Writer, kind Kind) error {
	var hello [7]byte
	copy(hello[:], magic[:])
	binary.BigEndian.PutUint16(hello[4:], Version)
	hello[6] = byte(kind)
	_, err := w.Write(hello[:])
	return err
}

// ReadHello reads the start of a stream and returns its kind. It returns
// ErrVersion for a stream of another version.
func ReadHello(r io.Reader) (Kind, error) {
	var hello [7]byte
	if _, err := io.ReadFull(r, hello[:]); err != nil {
		return 0, err
	}
	if [4]byte(hello[:4]) != magic {
		return 0, fmt.Errorf("%w: the stream does not start with a hello", ErrProtocol)
	}
	if version := binary.BigEndian.Uint16(hello[4:]); version != Version {
		return 0, fmt.Errorf("%w: init speaks version %d and the host %d", ErrVersion, version, Version)
	}
	kind := Kind(hello[6])
	switch kind {
	case KindSession, KindNetwork, KindControl, KindService:
		return kind, nil
	default:
		return 0, fmt.Errorf("%w: unknown stream kind %d", ErrProtocol, kind)
	}
}

// Message is a message of the protocol.
type Message interface {
	encode() (msgType, []byte, error)
}

// Writer sends messages. Its methods can be called at the same time.
type Writer struct {
	mu sync.Mutex
	w  io.Writer
}

// NewWriter returns a writer that sends messages to w.
func NewWriter(w io.Writer) *Writer {
	return &Writer{w: w}
}

// Write sends a message. For a message that would break the protocol, it
// sends nothing and returns an error that wraps ErrInvalid.
func (w *Writer) Write(m Message) error {
	t, payload, err := m.encode()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	var header [5]byte
	header[0] = byte(t)
	binary.BigEndian.PutUint32(header[1:], uint32(len(payload))) //nolint:gosec // encode bounds the payload.
	w.mu.Lock()
	defer w.mu.Unlock()
	buffers := net.Buffers{header[:]}
	if len(payload) > 0 {
		buffers = append(buffers, payload)
	}
	_, err = buffers.WriteTo(w.w)
	return err
}

// Reader receives the messages that one side sends. It reads no byte past
// the message that it returns, so the bytes after Answer stay in the stream.
type Reader struct {
	r     io.Reader
	types map[msgType]decoder
}

// NewHostReader returns a reader of the messages that init sends.
func NewHostReader(r io.Reader) *Reader {
	return &Reader{r: r, types: fromInit}
}

// NewClientReader returns a reader of the messages that the client of a
// command receives from the owner of the sandbox.
func NewClientReader(r io.Reader) *Reader {
	return &Reader{r: r, types: fromOwner}
}

// NewInitReader returns a reader of the messages that the host sends.
func NewInitReader(r io.Reader) *Reader {
	return &Reader{r: r, types: fromHost}
}

// NewHostControlReader returns a reader of the messages that init sends on
// the control stream.
func NewHostControlReader(r io.Reader) *Reader {
	return &Reader{r: r, types: controlFromInit}
}

// NewInitControlReader returns a reader of the messages that the host sends
// on the control stream.
func NewInitControlReader(r io.Reader) *Reader {
	return &Reader{r: r, types: controlFromHost}
}

// Read returns the next message. It returns io.EOF when the stream ends
// between two messages, and an error that wraps ErrProtocol for a message
// that breaks the protocol.
func (r *Reader) Read() (Message, error) {
	var header [5]byte
	if _, err := io.ReadFull(r.r, header[:]); err != nil {
		return nil, err
	}
	t, size := msgType(header[0]), binary.BigEndian.Uint32(header[1:])
	d, ok := r.types[t]
	if !ok {
		return nil, fmt.Errorf("%w: unexpected message type %d", ErrProtocol, t)
	}
	if size > d.max {
		return nil, fmt.Errorf("%w: %s of %d bytes is over the limit of %d", ErrProtocol, d.name, size, d.max)
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r.r, payload); err != nil {
		return nil, noEOF(err)
	}
	m, err := d.decode(payload)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrProtocol, d.name, err)
	}
	return m, nil
}

func noEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// Splice carries the bytes of a connection between a and b after Answer.
// The end of one direction closes that direction of the other side, so that
// a program that closes its writing half still reads the answer. An error in
// either direction closes both. Splice returns when both directions are done,
// with a and b closed.
func Splice(a, b net.Conn) {
	var wg sync.WaitGroup
	wg.Go(func() { copyHalf(a, b) })
	wg.Go(func() { copyHalf(b, a) })
	wg.Wait()
	_ = a.Close()
	_ = b.Close()
}

// copyHalf copies src to dst, and then closes the writing half of dst, or
// both connections after an error.
func copyHalf(dst, src net.Conn) {
	if _, err := io.Copy(dst, src); err == nil {
		if half, ok := dst.(interface{ CloseWrite() error }); ok && half.CloseWrite() == nil {
			return
		}
	}
	_ = dst.Close()
	_ = src.Close()
}
