// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package wire_test

import (
	"bytes"
	"encoding/binary"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

func TestMessagesRoundTrip(t *testing.T) {
	t.Parallel()

	fromHost := []wire.Message{
		wire.Start{
			Args: []string{"sh", "-c", "echo hi"}, Env: []string{"PATH=/bin"}, Dir: "/work",
			Shares:    []wire.Share{{Name: "1", Path: "/work"}},
			Exclude:   []string{"node_modules"},
			Hidden:    []string{"/etc/claude-code"},
			Links:     []wire.Link{{Path: "/root/.codex/auth.json", Target: "/data/sign-ins/default/codex/auth.json"}},
			Services:  []int{1, 65535},
			Terminal:  &wire.TerminalSize{Rows: 24, Cols: 80},
			GitConfig: "[user]\n\tname = \"Ann\"\n",
		},
		// Linux takes any bytes but NUL, and so does Start.
		wire.Start{
			Args: []string{"echo", "\xe9t\xe9"}, Env: []string{"K=\xff\xfe"}, Dir: "/w\xe9",
			Shares:  []wire.Share{{Name: "1", Path: "/w\xe9"}, {Name: "2", Path: "/out\x80"}},
			Exclude: []string{"\xc0"},
		},
		wire.Start{Args: []string{"true"}, Dir: "/", NoStdin: true},
		wire.Start{Args: []string{"/bin/sh", "-e", "-c", "apk add git"}, Dir: "/root", Setup: setupName},
		wire.Stdin("input"),
		wire.CloseStdin{},
		wire.Signal{Number: 15},
		wire.Resize{Rows: 40, Cols: 120},
		wire.Answer{},
		wire.Answer{Err: wire.ErrUnreachable},
		wire.Answer{Err: sandbox.ErrPrivateAddress},
		wire.Answer{Err: sandbox.ErrThisHost},
		wire.LookUp{
			Names: []string{"claude", "/lib/ld-musl-x86_64.so.1"}, Env: []string{"PATH=/bin"}, Dir: "/w",
			Shares: []wire.Share{{Name: "a", Path: "/w"}}, Exclude: []string{"node_modules"},
		},
		wire.Forget{Dirs: []string{"/w/web", "/w\xe9"}},
	}
	// relayed are the messages of init that the owner relays to the client.
	relayed := []wire.Message{
		wire.SetupWaits{},
		wire.SetupDone{},
		wire.SetupNotRecorded{Reason: "write the files of the sandbox to its disk: input/output error"},
		wire.Started{Pid: 12},
		wire.Started{Pid: 13, GitConfigErr: "/etc/gitconfig is a symbolic link"},
		wire.StartFailed{Reason: `"bash" is not in the PATH of the command`},
		wire.Stdout("out"),
		wire.Stderr("err"),
		wire.StdinCredit{Bytes: 4096},
		wire.Refused{Host: "example.com", Port: 443, Reason: sandbox.ErrNotListed},
		wire.Exit{Code: 3},
		wire.Exit{Signal: 9},
		wire.Dial{Host: "2001:db8::1", Port: 8443},
		wire.DialService{Port: 41873},
		wire.Found{Paths: []string{"/usr/local/bin/claude", ""}},
	}
	fromInit := slices.Concat(relayed, []wire.Message{
		wire.OutOfMemory{Killed: 2},
		wire.DiskFull{},
		wire.Forgot{Dirs: []string{"/w/web"}},
		wire.Forgot{},
	})
	for _, tc := range []struct {
		messages []wire.Message
		reader   func(io.Reader) *wire.Reader
	}{
		{fromHost, wire.NewInitReader},
		{fromInit, wire.NewHostReader},
		{slices.Concat(relayed, []wire.Message{wire.Limit{Kind: wire.LimitMemory, Text: "the sandbox used its memory", Killed: true}, wire.Limit{Kind: wire.LimitDisk, Text: "disk"}}), wire.NewClientReader},
		{[]wire.Message{wire.Sync{}}, wire.NewInitControlReader},
		{[]wire.Message{wire.Synced{}, wire.Synced{Err: "write the disk: input/output error"}, wire.MemoryHeld{}, wire.Stopped{}, wire.Stopped{Err: "write the disk: input/output error"}}, wire.NewHostControlReader},
	} {
		var stream bytes.Buffer
		w := wire.NewWriter(&stream)
		for _, m := range tc.messages {
			require.NoError(t, w.Write(m), "%T", m)
		}
		r := tc.reader(&stream)
		for _, want := range tc.messages {
			got, err := r.Read()
			require.NoError(t, err, "%T", want)
			assert.Equal(t, want, got)
		}
		_, err := r.Read()
		assert.ErrorIs(t, err, io.EOF)
	}
}

// setupName is the name of a setup, as a SHA-256 in hexadecimal digits.
const setupName = "2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae"

// typeOf returns the type byte of the frame of m.
func typeOf(t *testing.T, m wire.Message) byte {
	t.Helper()
	var stream bytes.Buffer
	require.NoError(t, wire.NewWriter(&stream).Write(m))
	return stream.Bytes()[0]
}

func frame(typ byte, payload []byte) []byte {
	return append(binary.BigEndian.AppendUint32([]byte{typ}, uint32(len(payload))), payload...)
}

func TestHostReaderRefuses(t *testing.T) {
	t.Parallel()

	refused := typeOf(t, wire.Refused{Host: "example.com", Port: 443, Reason: sandbox.ErrDenied})
	exit := typeOf(t, wire.Exit{})
	found := typeOf(t, wire.Found{Paths: []string{""}})
	forgot := typeOf(t, wire.Forgot{})
	for name, stream := range map[string][]byte{
		"a message that the host sends":       frame(typeOf(t, wire.Start{Args: []string{"true"}}), nil),
		"an unknown type":                     frame(200, nil),
		"output over the limit":               frame(typeOf(t, wire.Stdout("x")), make([]byte, wire.MaxData+1)),
		"a process ID of zero":                frame(typeOf(t, wire.Started{Pid: 1}), make([]byte, 4)),
		"a git error that is not printable":   frame(typeOf(t, wire.Started{Pid: 1}), []byte{0, 0, 0, 1, '\n'}),
		"a limit, which only the owner sends": frame(typeOf(t, wire.Limit{Kind: wire.LimitMemory, Text: "memory"}), []byte{1, 1, 'm'}),
		"an unknown reason":                   frame(refused, []byte{1, 187, 'a', 99}),
		"no reason for a refusal":             frame(refused, []byte{1, 187, 'a', 1}),
		"a host that is not printable":        frame(refused, []byte{1, 187, 'a', '\n', 3}),
		"a signal outside Linux":              frame(exit, []byte{0, 65}),
		"a code beside a signal":              frame(exit, []byte{1, 9}),
		"a reason that is not UTF-8":          frame(typeOf(t, wire.StartFailed{}), []byte{0xff}),
		"a credit over the window":            frame(typeOf(t, wire.StdinCredit{Bytes: 1}), binary.BigEndian.AppendUint32(nil, wire.StdinWindow+1)),
		"memory that killed nothing":          frame(typeOf(t, wire.OutOfMemory{Killed: 1}), make([]byte, 4)),
		"a message of the control stream":     frame(typeOf(t, wire.Stopped{}), nil),
		"a service at port 0":                 frame(typeOf(t, wire.DialService{Port: 1}), []byte{0, 0}),
		"no path found":                       frame(found, make([]byte, 4)),
		"a relative path found":               frame(found, slices.Concat(binary.BigEndian.AppendUint32(nil, 1), binary.BigEndian.AppendUint32(nil, 3), []byte("bin"))),
		"a relative folder forgotten":         frame(forgot, slices.Concat(binary.BigEndian.AppendUint32(nil, 1), binary.BigEndian.AppendUint32(nil, 3), []byte("web"))),
		"an unclean folder forgotten":         frame(forgot, slices.Concat(binary.BigEndian.AppendUint32(nil, 1), binary.BigEndian.AppendUint32(nil, 6), []byte("/w/../"))),
		"too many folders forgotten":          frame(forgot, binary.BigEndian.AppendUint32(nil, wire.MaxForget+1)),
	} {
		_, err := wire.NewHostReader(bytes.NewReader(stream)).Read()
		assert.ErrorIs(t, err, wire.ErrProtocol, name)
	}

	_, err := wire.NewHostReader(bytes.NewReader(frame(exit, []byte{0, 0})[:6])).Read()
	assert.ErrorIs(t, err, io.ErrUnexpectedEOF, "a payload that the stream lacks")
}

// TestClientReaderRefuses checks that a client does not take what only the
// owner reads, the limits that init reports, which the owner turns into
// Limit, and the answer to Forget, nor a Limit of no limit that it knows.
func TestClientReaderRefuses(t *testing.T) {
	t.Parallel()

	for _, m := range []wire.Message{wire.OutOfMemory{Killed: 1}, wire.DiskFull{}, wire.Forgot{}} {
		var stream bytes.Buffer
		require.NoError(t, wire.NewWriter(&stream).Write(m))
		_, err := wire.NewClientReader(&stream).Read()
		assert.ErrorIs(t, err, wire.ErrProtocol, "%T", m)
	}
	unknown := frame(typeOf(t, wire.Limit{Kind: wire.LimitDisk}), []byte{0, 3, 'x'})
	_, err := wire.NewClientReader(bytes.NewReader(unknown)).Read()
	assert.ErrorIs(t, err, wire.ErrProtocol, "an unknown limit")
}

// TestControlReadersRefuse checks that each side of the control stream takes
// only what the other side sends on it.
func TestControlReadersRefuse(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		stream []byte
		reader func(io.Reader) *wire.Reader
	}{
		"init: a message of init":          {frame(typeOf(t, wire.Synced{}), nil), wire.NewInitControlReader},
		"init: a message of a session":     {frame(typeOf(t, wire.Signal{Number: 9}), []byte{9}), wire.NewInitControlReader},
		"host: a message of the host":      {frame(typeOf(t, wire.Sync{}), nil), wire.NewHostControlReader},
		"host: a message of a session":     {frame(typeOf(t, wire.Exit{}), []byte{0, 0}), wire.NewHostControlReader},
		"host: an error that is not UTF-8": {frame(typeOf(t, wire.Stopped{}), []byte{0xff}), wire.NewHostControlReader},
		"host: a payload of a held memory": {frame(typeOf(t, wire.MemoryHeld{}), []byte{1}), wire.NewHostControlReader},
	} {
		_, err := tc.reader(bytes.NewReader(tc.stream)).Read()
		assert.ErrorIs(t, err, wire.ErrProtocol, name)
	}
}

func TestClock(t *testing.T) {
	t.Parallel()

	now := time.Now()
	var stream bytes.Buffer
	require.NoError(t, wire.WriteClock(&stream, now))
	got, err := wire.ReadClock(&stream)
	require.NoError(t, err)
	assert.True(t, got.Equal(now), "%v != %v", got, now)
}

func TestInitReaderRefuses(t *testing.T) {
	t.Parallel()

	var valid bytes.Buffer
	require.NoError(t, wire.NewWriter(&valid).Write(wire.Start{Args: []string{"true"}, Dir: "/"}))
	start, payload := valid.Bytes()[0], valid.Bytes()[5:]
	for name, stream := range map[string][]byte{
		// Six empty lists and strings, no terminal, input, no setup, and no
		// configuration of git.
		"no command":                frame(start, make([]byte, 34)),
		"a list over the payload":   frame(start, slices.Concat(binary.BigEndian.AppendUint32(nil, 1<<30), payload[4:])),
		"a payload that ends early": frame(start, payload[:len(payload)-3]),
		"bytes after the fields":    frame(start, slices.Concat(payload, []byte{0})),
		"a terminal of no size":     frame(start, slices.Concat(payload[:len(payload)-10], []byte{1, 0, 0, 0, 0}, payload[len(payload)-9:])),
		"a setup that is a path": frame(start, slices.Concat(payload[:len(payload)-8],
			binary.BigEndian.AppendUint32(nil, 64), []byte(strings.Repeat("../", 21)+"x"), payload[len(payload)-4:])),
	} {
		_, err := wire.NewInitReader(bytes.NewReader(stream)).Read()
		assert.ErrorIs(t, err, wire.ErrProtocol, name)
	}
}

func TestReaderLeavesTheRestOfTheStream(t *testing.T) {
	t.Parallel()

	// After Answer, the bytes of the connection follow in the same stream.
	var stream bytes.Buffer
	require.NoError(t, wire.NewWriter(&stream).Write(wire.Answer{}))
	stream.WriteString("HTTP/1.1 200 OK")
	_, err := wire.NewInitReader(&stream).Read()
	require.NoError(t, err)
	assert.Equal(t, "HTTP/1.1 200 OK", stream.String())
}

func TestStartFailedEscapes(t *testing.T) {
	t.Parallel()

	var stream bytes.Buffer
	require.NoError(t, wire.NewWriter(&stream).Write(wire.StartFailed{Reason: "no\nsuch\x00 file \xff" + strings.Repeat("é", 1000)}))
	m, err := wire.NewHostReader(&stream).Read()
	require.NoError(t, err)
	reason := m.(wire.StartFailed).Reason
	assert.True(t, strings.HasPrefix(reason, `no\nsuch\x00 file �é`), reason)
	assert.LessOrEqual(t, len(reason), 1<<10)
}

func TestWriterRefuses(t *testing.T) {
	t.Parallel()

	w := wire.NewWriter(io.Discard)
	for _, m := range []wire.Message{
		wire.Stdout(make([]byte, wire.MaxData+1)),
		wire.Signal{Number: 0},
		wire.Exit{Code: 256},
		wire.Refused{Host: "example.com", Port: 443, Reason: wire.ErrUnreachable},
		wire.Dial{Host: strings.Repeat("a", 254), Port: 443},
		wire.DialService{Port: 65536},
		wire.Start{Args: []string{"true"}, Services: []int{0}},
		wire.Start{Args: []string{"true"}, Env: []string{strings.Repeat("x", 4<<20)}},
		wire.Start{Args: []string{"true"}, Setup: strings.ToUpper(setupName)},
		wire.Resize{},
		wire.OutOfMemory{},
		wire.Limit{Text: "no kind"},
	} {
		assert.ErrorIs(t, w.Write(m), wire.ErrInvalid, "%T", m)
	}
}

func TestHello(t *testing.T) {
	t.Parallel()

	var stream bytes.Buffer
	require.NoError(t, wire.WriteHello(&stream, wire.KindNetwork))
	kind, err := wire.ReadHello(&stream)
	require.NoError(t, err)
	assert.Equal(t, wire.KindNetwork, kind)

	require.NoError(t, wire.WriteHello(&stream, wire.KindSession))
	other := stream.Bytes()
	binary.BigEndian.PutUint16(other[4:], wire.Version+1)
	_, err = wire.ReadHello(&stream)
	assert.ErrorIs(t, err, wire.ErrVersion)

	_, err = wire.ReadHello(strings.NewReader("GET / HTTP/1.1\r\n"))
	assert.ErrorIs(t, err, wire.ErrProtocol)

	stream.Reset()
	require.NoError(t, wire.WriteHello(&stream, wire.KindControl))
	kind, err = wire.ReadHello(&stream)
	require.NoError(t, err)
	assert.Equal(t, wire.KindControl, kind)
}

func TestCheckSharePath(t *testing.T) {
	t.Parallel()

	for _, p := range []string{"/work", "/home/me/repo", "/process", "/devices", "/.daguish"} {
		assert.NoError(t, wire.CheckSharePath(p), p)
	}
	for _, p := range []string{"", "work", "/work/", "/a/../b", "/", "/.dagu", "/.dagu/shares/x", "/proc", "/proc/1", "/sys", "/dev/net"} {
		assert.Error(t, wire.CheckSharePath(p), p)
	}
}
