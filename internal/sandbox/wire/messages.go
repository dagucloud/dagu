// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package wire

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"unicode"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

type msgType uint8

const (
	typeStart msgType = iota + 1
	typeStdin
	typeCloseStdin
	typeSignal
	typeResize
	typeAnswer
	typeStarted
	typeStartFailed
	typeStdout
	typeStderr
	typeStdinCredit
	typeRefused
	typeExit
	typeDial
)

type decoder struct {
	name   string
	max    uint32
	decode func([]byte) (Message, error)
}

// fromHost are the messages that the host sends.
var fromHost = map[msgType]decoder{
	typeStart:      {"Start", maxStart, decodeStart},
	typeStdin:      {"Stdin", MaxData, func(p []byte) (Message, error) { return Stdin(p), nil }},
	typeCloseStdin: {"CloseStdin", 0, func([]byte) (Message, error) { return CloseStdin{}, nil }},
	typeSignal:     {"Signal", 1, decodeSignal},
	typeResize:     {"Resize", 4, decodeResize},
	typeAnswer:     {"Answer", 1, decodeAnswer},
}

// fromInit are the messages that init sends.
var fromInit = map[msgType]decoder{
	typeStarted:     {"Started", 0, func([]byte) (Message, error) { return Started{}, nil }},
	typeStartFailed: {"StartFailed", maxText, decodeStartFailed},
	typeStdout:      {"Stdout", MaxData, func(p []byte) (Message, error) { return Stdout(p), nil }},
	typeStderr:      {"Stderr", MaxData, func(p []byte) (Message, error) { return Stderr(p), nil }},
	typeStdinCredit: {"StdinCredit", 4, decodeStdinCredit},
	typeRefused:     {"Refused", 3 + maxHost, decodeRefused},
	typeExit:        {"Exit", 2, decodeExit},
	typeDial:        {"Dial", 2 + maxHost, decodeDial},
}

// Start asks init to run a command. It is the first message of a session.
type Start struct {
	// Args are the command and its arguments. Init looks the command up in
	// the PATH of Env when it has no slash, as execvp does.
	Args []string `json:"args"`
	// Env is the whole environment of the command.
	Env []string `json:"env"`
	// Dir is the absolute path of the working directory.
	Dir string `json:"dir"`
	// Shares are the folders and files that the command needs at their host
	// paths.
	Shares []Share `json:"shares,omitempty"`
	// Exclude are folders of Dir, as relative paths, at which the command
	// sees a folder of the sandbox instead of the shared one.
	Exclude []string `json:"exclude,omitempty"`
	// Terminal, if set, gives the command a terminal of this size, which is
	// its standard input, output, and error. Init then sends no Stderr.
	Terminal *TerminalSize `json:"terminal,omitempty"`
}

// Share is a folder or a file that the host makes appear in ShareRoot under
// Name, for init to mount at Path, its path on the host.
type Share struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// TerminalSize is the size of a terminal in characters.
type TerminalSize struct {
	Rows uint16 `json:"rows"`
	Cols uint16 `json:"cols"`
}

// Stdin is input for the command.
type Stdin []byte

// CloseStdin ends the input of the command. The input of a terminal ends
// with the command instead.
type CloseStdin struct{}

// Signal sends a signal to the process group of the command.
type Signal struct {
	// Number is the number of the signal in Linux.
	Number int
}

// Resize changes the size of the terminal of the command.
type Resize TerminalSize

// Started tells the host that the command runs.
type Started struct{}

// StartFailed tells the host why the command did not start. The session ends
// after it. A reason travels with what is not printable in it escaped, and cut
// to 1 KiB.
type StartFailed struct {
	Reason string
}

// Stdout is output of the command, or of its terminal.
type Stdout []byte

// Stderr is error output of the command.
type Stderr []byte

// StdinCredit grants the host more bytes of Stdin, as many as init has given
// the command.
type StdinCredit struct {
	Bytes int
}

// Refused tells a session that the host refused a connection of a program in
// the sandbox. Reason is one of the errors of package sandbox that name a
// reason for a refusal.
type Refused struct {
	Host   string
	Port   int
	Reason error
}

// Exit tells the host how the command ended: with Code, or killed by Signal,
// a number of Linux, when it is not zero. The session ends after it.
type Exit struct {
	Code   int
	Signal int
}

// Dial asks the host for a connection to a host name or an address, as a
// program in the sandbox dialed it.
type Dial struct {
	Host string
	Port int
}

// Answer tells init the outcome of Dial: Err is nil when the host connected,
// ErrUnreachable when the destination did not answer, and a reason of
// package sandbox when the host refused it.
type Answer struct {
	Err error
}

// ErrUnreachable is the outcome of Dial when the host found no destination
// that answered.
var ErrUnreachable = errors.New("the destination is unreachable")

// reasons are the outcomes of Dial and the reasons of Refused, in the order
// of their codes on the wire.
var reasons = []error{
	ErrUnreachable,
	sandbox.ErrNotListed,
	sandbox.ErrDenied,
	sandbox.ErrHostAddress,
	sandbox.ErrPrivateAddress,
	sandbox.ErrInvalidHost,
	sandbox.ErrNoAddress,
}

// reasonCode returns the code of a reason. Code zero stands for no error.
func reasonCode(err error) (byte, error) {
	for i, reason := range reasons {
		if errors.Is(err, reason) {
			return byte(i + 1), nil
		}
	}
	return 0, fmt.Errorf("the protocol has no code for %v", err)
}

func reasonOf(code byte) (error, error) {
	if code == 0 || int(code) > len(reasons) {
		return nil, fmt.Errorf("unknown reason %d", code)
	}
	return reasons[code-1], nil
}

func (m Start) encode() (msgType, []byte, error) {
	payload, err := json.Marshal(m)
	if err == nil && len(payload) > maxStart {
		err = fmt.Errorf("the command, its environment, and its folders take %d bytes, over the limit of %d", len(payload), maxStart)
	}
	return typeStart, payload, err
}

func decodeStart(p []byte) (Message, error) {
	var m Start
	d := json.NewDecoder(bytes.NewReader(p))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return nil, err
	}
	if len(m.Args) == 0 {
		return nil, errors.New("no command")
	}
	if m.Terminal != nil && (m.Terminal.Rows == 0 || m.Terminal.Cols == 0) {
		return nil, errors.New("a terminal without rows or columns")
	}
	return m, nil
}

func (m Stdin) encode() (msgType, []byte, error) { return typeStdin, m, checkData(m) }

func (CloseStdin) encode() (msgType, []byte, error) { return typeCloseStdin, nil, nil }

func (m Signal) encode() (msgType, []byte, error) {
	if !validSignal(m.Number) {
		return 0, nil, fmt.Errorf("signal %d is not a signal of Linux", m.Number)
	}
	return typeSignal, []byte{byte(m.Number)}, nil //nolint:gosec // validSignal bounds it.
}

func decodeSignal(p []byte) (Message, error) {
	if len(p) != 1 || !validSignal(int(p[0])) {
		return nil, errors.New("not a signal of Linux")
	}
	return Signal{Number: int(p[0])}, nil
}

// validSignal reports whether n is a signal of Linux, from 1 to 64.
func validSignal(n int) bool { return n >= 1 && n <= 64 }

func (m Resize) encode() (msgType, []byte, error) {
	if m.Rows == 0 || m.Cols == 0 {
		return 0, nil, errors.New("a terminal needs rows and columns")
	}
	p := binary.BigEndian.AppendUint16(nil, m.Rows)
	return typeResize, binary.BigEndian.AppendUint16(p, m.Cols), nil
}

func decodeResize(p []byte) (Message, error) {
	if len(p) != 4 {
		return nil, errors.New("not a terminal size")
	}
	m := Resize{Rows: binary.BigEndian.Uint16(p), Cols: binary.BigEndian.Uint16(p[2:])}
	if m.Rows == 0 || m.Cols == 0 {
		return nil, errors.New("a terminal without rows or columns")
	}
	return m, nil
}

func (m Answer) encode() (msgType, []byte, error) {
	if m.Err == nil {
		return typeAnswer, []byte{0}, nil
	}
	code, err := reasonCode(m.Err)
	return typeAnswer, []byte{code}, err
}

func decodeAnswer(p []byte) (Message, error) {
	if len(p) != 1 {
		return nil, errors.New("not an answer")
	}
	if p[0] == 0 {
		return Answer{}, nil
	}
	reason, err := reasonOf(p[0])
	return Answer{Err: reason}, err
}

func (Started) encode() (msgType, []byte, error) { return typeStarted, nil, nil }

func (m StartFailed) encode() (msgType, []byte, error) {
	var reason []byte
	for _, r := range m.Reason {
		next := string(r)
		if !unicode.IsPrint(r) {
			quoted := strconv.QuoteRune(r)
			next = quoted[1 : len(quoted)-1]
		}
		if len(reason)+len(next) > maxText {
			break
		}
		reason = append(reason, next...)
	}
	return typeStartFailed, reason, nil
}

func decodeStartFailed(p []byte) (Message, error) {
	if !printable(p) {
		return nil, errors.New("the reason is not printable UTF-8")
	}
	return StartFailed{Reason: string(p)}, nil
}

func (m Stdout) encode() (msgType, []byte, error) { return typeStdout, m, checkData(m) }

func (m Stderr) encode() (msgType, []byte, error) { return typeStderr, m, checkData(m) }

func checkData(p []byte) error {
	if len(p) > MaxData {
		return fmt.Errorf("%d bytes of data are over the limit of %d", len(p), MaxData)
	}
	return nil
}

func (m StdinCredit) encode() (msgType, []byte, error) {
	if m.Bytes < 1 || m.Bytes > StdinWindow {
		return 0, nil, fmt.Errorf("a credit of %d bytes", m.Bytes)
	}
	return typeStdinCredit, binary.BigEndian.AppendUint32(nil, uint32(m.Bytes)), nil //nolint:gosec // checked above.
}

func decodeStdinCredit(p []byte) (Message, error) {
	if len(p) != 4 {
		return nil, errors.New("not a credit")
	}
	n := binary.BigEndian.Uint32(p)
	if n < 1 || n > StdinWindow {
		return nil, fmt.Errorf("a credit of %d bytes", n)
	}
	return StdinCredit{Bytes: int(n)}, nil
}

func (m Refused) encode() (msgType, []byte, error) {
	if m.Reason == nil || errors.Is(m.Reason, ErrUnreachable) {
		return 0, nil, fmt.Errorf("%v is not a reason for a refusal", m.Reason)
	}
	code, err := reasonCode(m.Reason)
	if err != nil {
		return 0, nil, err
	}
	p, err := appendDestination(nil, m.Host, m.Port)
	return typeRefused, append(p, code), err
}

func decodeRefused(p []byte) (Message, error) {
	if len(p) < 1 {
		return nil, errors.New("no reason")
	}
	host, port, err := readDestination(p[:len(p)-1])
	if err != nil {
		return nil, err
	}
	reason, err := reasonOf(p[len(p)-1])
	if err == nil && errors.Is(reason, ErrUnreachable) {
		err = errors.New("an unreachable destination is not a refusal")
	}
	return Refused{Host: host, Port: port, Reason: reason}, err
}

func (m Exit) encode() (msgType, []byte, error) {
	switch {
	case m.Signal == 0 && (m.Code < 0 || m.Code > 255):
		return 0, nil, fmt.Errorf("exit code %d", m.Code)
	case m.Signal != 0 && (!validSignal(m.Signal) || m.Code != 0):
		return 0, nil, fmt.Errorf("killed by signal %d with exit code %d", m.Signal, m.Code)
	}
	return typeExit, []byte{byte(m.Code), byte(m.Signal)}, nil //nolint:gosec // bounded above.
}

func decodeExit(p []byte) (Message, error) {
	if len(p) != 2 {
		return nil, errors.New("not an exit")
	}
	m := Exit{Code: int(p[0]), Signal: int(p[1])}
	if m.Signal != 0 && (!validSignal(m.Signal) || m.Code != 0) {
		return nil, fmt.Errorf("killed by signal %d with exit code %d", m.Signal, m.Code)
	}
	return m, nil
}

func (m Dial) encode() (msgType, []byte, error) {
	p, err := appendDestination(nil, m.Host, m.Port)
	return typeDial, p, err
}

func decodeDial(p []byte) (Message, error) {
	host, port, err := readDestination(p)
	return Dial{Host: host, Port: port}, err
}

// appendDestination appends a port in two bytes and a host of 1 to 253
// bytes.
func appendDestination(p []byte, host string, port int) ([]byte, error) {
	if len(host) < 1 || len(host) > maxHost || port < 1 || port > 65535 {
		return nil, fmt.Errorf("destination %q port %d", host, port)
	}
	p = binary.BigEndian.AppendUint16(p, uint16(port)) //nolint:gosec // checked above.
	return append(p, host...), nil
}

func readDestination(p []byte) (string, int, error) {
	if len(p) < 3 {
		return "", 0, errors.New("no destination")
	}
	port := int(binary.BigEndian.Uint16(p))
	if port == 0 {
		return "", 0, errors.New("port 0")
	}
	if !printable(p[2:]) {
		return "", 0, errors.New("the host is not printable UTF-8")
	}
	return string(p[2:]), port, nil
}

// printable reports whether p is UTF-8 without control characters, which
// the host can show in a log.
func printable(p []byte) bool {
	return utf8.Valid(p) && !bytes.ContainsFunc(p, func(r rune) bool { return !unicode.IsPrint(r) })
}
