// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package wire

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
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
	typeLimit
	typeOutOfMemory
	typeDiskFull
	typeSync
	typeSynced
	typeMemoryHeld
	typeStopped
	typeLookUp
	typeFound
	typeDialService
	typeSetupWaits
	typeSetupDone
	typeSetupNotRecorded
	typeForget
	typeForgot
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
	typeLookUp:     {"LookUp", maxStart, decodeLookUp},
	typeForget:     {"Forget", maxForget, decodeForget},
}

// fromInit are the messages that init sends.
var fromInit = map[msgType]decoder{
	typeStarted:          {"Started", 4 + maxText, decodeStarted},
	typeStartFailed:      {"StartFailed", maxText, decodeStartFailed},
	typeStdout:           {"Stdout", MaxData, func(p []byte) (Message, error) { return Stdout(p), nil }},
	typeStderr:           {"Stderr", MaxData, func(p []byte) (Message, error) { return Stderr(p), nil }},
	typeStdinCredit:      {"StdinCredit", 4, decodeStdinCredit},
	typeRefused:          {"Refused", 3 + maxHost, decodeRefused},
	typeExit:             {"Exit", 2, decodeExit},
	typeDial:             {"Dial", 2 + maxHost, decodeDial},
	typeOutOfMemory:      {"OutOfMemory", 4, decodeOutOfMemory},
	typeDiskFull:         {"DiskFull", 0, func([]byte) (Message, error) { return DiskFull{}, nil }},
	typeFound:            {"Found", maxFound, decodeFound},
	typeDialService:      {"DialService", 2, decodeDialService},
	typeSetupWaits:       {"SetupWaits", 0, func([]byte) (Message, error) { return SetupWaits{}, nil }},
	typeSetupDone:        {"SetupDone", 0, func([]byte) (Message, error) { return SetupDone{}, nil }},
	typeSetupNotRecorded: {"SetupNotRecorded", maxText, decodeSetupNotRecorded},
	typeForgot:           {"Forgot", maxForget, decodeForgot},
}

// controlFromHost are the messages that the host sends on the control stream.
var controlFromHost = map[msgType]decoder{
	typeSync: {"Sync", 0, func([]byte) (Message, error) { return Sync{}, nil }},
}

// controlFromInit are the messages that init sends on the control stream.
var controlFromInit = map[msgType]decoder{
	typeSynced:     {"Synced", maxText, decodeSynced},
	typeMemoryHeld: {"MemoryHeld", 0, func([]byte) (Message, error) { return MemoryHeld{}, nil }},
	typeStopped:    {"Stopped", maxText, decodeStopped},
}

// fromOwner are the messages that the client of a command receives: those of
// init, which the owner of the sandbox relays, and Limit, into which it
// turns OutOfMemory and DiskFull. Forgot answers the owner alone.
var fromOwner = func() map[msgType]decoder {
	types := map[msgType]decoder{typeLimit: {"Limit", 2 + maxText, decodeLimit}}
	maps.Copy(types, fromInit)
	delete(types, typeOutOfMemory)
	delete(types, typeDiskFull)
	delete(types, typeForgot)
	return types
}()

// Start asks init to run a command. It is the first message of a session.
// Its strings arrive as the bytes that they hold, UTF-8 or not, as Linux
// takes them.
type Start struct {
	// Args are the command and its arguments. Init looks the command up in
	// the PATH of Env when it has no slash, as execvp does.
	Args []string
	// Env is the whole environment of the command.
	Env []string
	// Dir is the absolute path of the working directory.
	Dir string
	// Shares are the folders and files that the command needs at their host
	// paths. Init mounts them for the command and its processes alone, and
	// takes them from their paths before it sends Exit, but not from a
	// process that still holds them.
	Shares []Share
	// Exclude are folders of Dir, as relative paths, at which the command
	// sees a folder of the sandbox instead of the shared one.
	Exclude []string
	// Hidden are absolute paths at which the command sees an empty folder
	// that no program can write to, instead of what the sandbox or a share
	// has there. Init makes a missing folder as it makes the path of a
	// share, and fails the start where a file or a symbolic link is.
	Hidden []string
	// Links are symbolic links that the files of the sandbox have while the
	// command runs. Init makes each where nothing is, with the folders on
	// the way to it, and removes it once no command needs it. It takes a
	// link to the same target that is there as its own, and leaves
	// anything else there as it is. A link in a share or a hidden folder
	// fails the start.
	Links []Link
	// Services are the ports of 127.0.0.1 of the host at which Dagu serves
	// the command. Init listens at the same ports of 127.0.0.1 in the sandbox
	// from before the command starts until it ended, and carries each
	// connection to the host. A port that is taken there fails the start.
	Services []int
	// Terminal, if set, gives the command a terminal of this size, which is
	// its standard input, output, and error. Init then sends no Stderr.
	Terminal *TerminalSize
	// NoStdin tells that the command, which has no terminal, gets no input.
	// It reads /dev/null, by which programs tell that nobody gives them
	// input, and the host sends neither Stdin nor CloseStdin.
	NoStdin bool
	// Setup, if not empty, makes the command a setup of the sandbox, which
	// it names in 64 lowercase hexadecimal digits. Init runs one setup at a
	// time, in the order in which they came, and none whose name it
	// recorded: it answers SetupDone instead, also to a setup that waits.
	// Once a setup exits with 0, init records its name with the files of
	// the sandbox, after what the sandbox wrote is on its disk, and then
	// sends Exit. A name that init cannot record leaves the setup to run
	// again, and init sends SetupNotRecorded before Exit.
	Setup string
	// GitConfig, if not empty, is a configuration of git that ranks below
	// every other one in the sandbox. Init keeps it before the command
	// starts, for the command and those after it, in a file that
	// /etc/gitconfig includes before its own values. Started says why
	// init did not.
	GitConfig string
}

// setupNameLength is the length of the name of a setup.
const setupNameLength = 64

// checkSetup returns why name names no setup, or nil. A name is used as a
// file name in the sandbox.
func checkSetup(name string) error {
	if name == "" {
		return nil
	}
	if len(name) != setupNameLength || strings.Trim(name, "0123456789abcdef") != "" {
		return fmt.Errorf("the setup %q is not named by %d lowercase hexadecimal digits", name, setupNameLength)
	}
	return nil
}

// LookUp asks init where a command would find programs. It is the first
// message of a session instead of Start, and init answers it with Found.
// Its fields but Names are those of Start.
type LookUp struct {
	// Names are the programs. Init looks a name without a slash up in the
	// PATH of Env, as for Start, and checks a path, absolute or relative to
	// Dir.
	Names   []string
	Env     []string
	Dir     string
	Shares  []Share
	Exclude []string
}

// Found answers LookUp with the absolute path of each program, in the order
// of its names, or "" for a program that the sandbox lacks: a file that is
// not regular or not executable. The session ends after it.
type Found struct {
	Paths []string
}

// Forget asks init to delete the folders that the sandbox keeps for the
// excluded paths in each of Dirs, folders that the host removed, at
// absolute and clean paths. The host sends it as the sandbox starts, before
// any command: no command may see what init deletes. It is the first
// message of a session instead of Start, and init answers it with Forgot.
type Forget struct {
	Dirs []string
}

// Forgot answers Forget with the folders of its Dirs for which the sandbox
// keeps nothing now. The session ends after it.
type Forgot struct {
	Dirs []string
}

// Share is a folder or a file that the host makes appear in ShareRoot under
// Name, for init to mount at Path, its path on the host. Name is a name, or
// in the VM on a Mac, where the host shares only folders, the name of a
// folder and of the file in it, joined by a slash.
type Share struct {
	Name string
	Path string
}

// Link is a symbolic link at Path to Target, both absolute and clean.
type Link struct {
	Path   string
	Target string
}

// systemPaths are the paths of the sandbox at and below which a share would
// hide what the sandbox needs.
var systemPaths = []string{"/.dagu", "/proc", "/sys", "/dev"}

// CheckSharePath returns why init mounts no share at p, or nil. A share is
// at an absolute, clean path, and hides neither the root of the sandbox nor
// what the sandbox needs.
func CheckSharePath(p string) error {
	switch {
	case !path.IsAbs(p) || path.Clean(p) != p:
		return errors.New("not an absolute, clean path")
	case p == "/":
		return errors.New("a share cannot hide the root of the sandbox")
	}
	for _, sys := range systemPaths {
		if p == sys || strings.HasPrefix(p, sys+"/") {
			return fmt.Errorf("a share cannot hide %s of the sandbox", sys)
		}
	}
	return nil
}

// TerminalSize is the size of a terminal in characters.
type TerminalSize struct {
	Rows uint16
	Cols uint16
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

// SetupWaits tells the host that the command, a setup, waits until another
// setup of the sandbox ended. It comes once at most, before Started.
type SetupWaits struct{}

// SetupDone answers a setup whose name the sandbox recorded, in place of
// Started: the command does not run, and the session ends.
type SetupDone struct{}

// SetupNotRecorded tells the host why init could not record a setup that
// exited with 0, which then runs again. It comes before Exit, and its reason
// travels as that of StartFailed does.
type SetupNotRecorded struct {
	Reason string
}

// Started tells the host that the command runs.
type Started struct {
	// Pid is the ID of the process of the command in the sandbox, which
	// leads the process group of the command.
	Pid int
	// GitConfigErr is why init did not keep the GitConfig of Start, or
	// empty. It travels as the reason of StartFailed does.
	GitConfigErr string
}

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

// Limit tells the client of a command that the sandbox reached a limit
// while the command ran. The owner of the sandbox sends it, never init. Text
// travels as the reason of StartFailed does.
type Limit struct {
	// Kind is the limit that the sandbox reached.
	Kind LimitKind
	// Text says which limit, and what Dagu did.
	Text string
	// Killed is true when Dagu killed a process of the command, or ended
	// the sandbox, for the limit.
	Killed bool
}

// LimitKind is a limit of a sandbox (Spec 117, "Limits").
type LimitKind byte

const (
	// LimitMemory is the memory of the sandbox.
	LimitMemory LimitKind = iota + 1
	// LimitDisk is the space for what the sandbox writes to its own files.
	LimitDisk
)

// String returns the name of the limit in the key sandbox: memory or disk.
func (k LimitKind) String() string {
	switch k {
	case LimitMemory:
		return "memory"
	case LimitDisk:
		return "disk"
	}
	return "LimitKind(" + strconv.Itoa(int(k)) + ")"
}

func (k LimitKind) valid() bool {
	return k == LimitMemory || k == LimitDisk
}

// OutOfMemory tells the host, from the VM on a Mac, that the sandbox ran out
// of memory while the command ran, and its kernel killed Killed processes of
// the command. It comes before Exit.
type OutOfMemory struct {
	Killed int
}

// DiskFull tells the host, from the VM on a Mac, that the sandbox used
// nearly all of its disk while the command ran. It comes before Exit.
type DiskFull struct{}

// Sync asks init, on the control stream, to write to the disk of the VM what
// the sandbox wrote to its files. Init answers each with Synced, in turn.
type Sync struct{}

// Synced answers Sync once init wrote the disk, or failed to: Err tells why,
// or is empty. Err travels as the reason of StartFailed does.
type Synced struct {
	Err string
}

// MemoryHeld tells the host, on the control stream, that files in memory hold
// the memory of the commands, which no kill frees, so that no command can
// run. The host then stops the VM.
type MemoryHeld struct{}

// Stopped tells the host, on the control stream, that init ended every
// process of the sandbox, and wrote the disk of the VM or failed to: Err
// tells why, or is empty. The VM powers off after it. Err travels as the
// reason of StartFailed does.
type Stopped struct {
	Err string
}

// Dial asks the host for a connection to a host name or an address, as a
// program in the sandbox dialed it.
type Dial struct {
	Host string
	Port int
}

// DialService asks the host for a connection to a service of a command that
// runs, by its port.
type DialService struct {
	Port int
}

// Answer tells init the outcome of Dial or DialService: Err is nil when the
// host connected, ErrUnreachable when the destination did not answer, and a
// reason of package sandbox when the host refused it.
type Answer struct {
	Err error
}

// ErrUnreachable is the outcome of Dial when the host found no destination
// that answered, and of DialService when no command that runs has a service
// at the port, or the service did not answer.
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
	sandbox.ErrThisHost,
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

// The payload of Start holds its fields in order. A string is its length in
// four bytes and its bytes, a list is its length in four bytes and its items,
// a share is its name and its path, a link is its path and its target, a
// service is its port in two bytes, the terminal is a byte of 0 for none, or
// 1 and its rows and columns in two bytes each, whether there is no input is
// a byte of 0 or 1, and the setup and the configuration of git are strings.
func (m Start) encode() (msgType, []byte, error) {
	if err := checkSetup(m.Setup); err != nil {
		return 0, nil, err
	}
	var p []byte
	p = appendStrings(p, m.Args)
	p = appendStrings(p, m.Env)
	p = appendString(p, m.Dir)
	p = appendShares(p, m.Shares)
	p = appendStrings(p, m.Exclude)
	p = appendStrings(p, m.Hidden)
	p = appendLinks(p, m.Links)
	p = binary.BigEndian.AppendUint32(p, uint32(len(m.Services))) //nolint:gosec // maxStart bounds the payload.
	for _, port := range m.Services {
		if err := checkPort(port); err != nil {
			return 0, nil, err
		}
		p = binary.BigEndian.AppendUint16(p, uint16(port)) //nolint:gosec // checkPort bounds it.
	}
	if m.Terminal == nil {
		p = append(p, 0)
	} else {
		p = binary.BigEndian.AppendUint16(append(p, 1), m.Terminal.Rows)
		p = binary.BigEndian.AppendUint16(p, m.Terminal.Cols)
	}
	if m.NoStdin {
		p = append(p, 1)
	} else {
		p = append(p, 0)
	}
	p = appendString(p, m.Setup)
	p = appendString(p, m.GitConfig)
	if len(p) > maxStart {
		return 0, nil, fmt.Errorf("the command, its environment, and its folders take %d bytes, over the limit of %d", len(p), maxStart)
	}
	return typeStart, p, nil
}

func decodeStart(p []byte) (Message, error) {
	f := fields{p: p}
	m := Start{
		Args: f.strings(), Env: f.strings(), Dir: f.string(), Shares: f.shares(), Exclude: f.strings(), Hidden: f.strings(),
		Links: f.links(), Services: f.ports(),
	}
	if terminal := f.take(1); len(terminal) == 1 && terminal[0] != 0 {
		size := f.take(4)
		if terminal[0] != 1 || len(size) != 4 {
			return nil, errors.New("not a terminal size")
		}
		m.Terminal = &TerminalSize{Rows: binary.BigEndian.Uint16(size), Cols: binary.BigEndian.Uint16(size[2:])}
	}
	if noStdin := f.take(1); len(noStdin) == 1 {
		m.NoStdin = noStdin[0] != 0
	}
	m.Setup = f.string()
	m.GitConfig = f.string()
	switch {
	case f.err != nil:
		return nil, f.err
	case len(f.p) > 0:
		return nil, fmt.Errorf("%d bytes after the fields", len(f.p))
	case len(m.Args) == 0:
		return nil, errors.New("no command")
	case slices.Contains(m.Services, 0):
		return nil, checkPort(0)
	case m.Terminal != nil && (m.Terminal.Rows == 0 || m.Terminal.Cols == 0):
		return nil, errors.New("a terminal without rows or columns")
	case m.Terminal != nil && m.NoStdin:
		return nil, errors.New("a terminal without input")
	}
	if err := checkSetup(m.Setup); err != nil {
		return nil, err
	}
	return m, nil
}

// The payload of LookUp holds its fields in order, as Start holds them.
func (m LookUp) encode() (msgType, []byte, error) {
	p := appendString(appendStrings(appendStrings(nil, m.Names), m.Env), m.Dir)
	p = appendStrings(appendShares(p, m.Shares), m.Exclude)
	if len(p) > maxStart {
		return 0, nil, fmt.Errorf("the names, the environment, and the folders take %d bytes, over the limit of %d", len(p), maxStart)
	}
	return typeLookUp, p, nil
}

func decodeLookUp(p []byte) (Message, error) {
	f := fields{p: p}
	m := LookUp{Names: f.strings(), Env: f.strings(), Dir: f.string(), Shares: f.shares(), Exclude: f.strings()}
	switch {
	case f.err != nil:
		return nil, f.err
	case len(f.p) > 0:
		return nil, fmt.Errorf("%d bytes after the fields", len(f.p))
	case len(m.Names) == 0:
		return nil, errors.New("no name")
	}
	return m, nil
}

// The payload of Found is a list of strings, each "" or an absolute path.
func (m Found) encode() (msgType, []byte, error) {
	if err := checkFound(m.Paths); err != nil {
		return 0, nil, err
	}
	p := appendStrings(nil, m.Paths)
	if len(p) > maxFound {
		return 0, nil, fmt.Errorf("the paths take %d bytes, over the limit of %d", len(p), maxFound)
	}
	return typeFound, p, nil
}

func decodeFound(p []byte) (Message, error) {
	f := fields{p: p}
	paths := f.strings()
	switch {
	case f.err != nil:
		return nil, f.err
	case len(f.p) > 0:
		return nil, fmt.Errorf("%d bytes after the fields", len(f.p))
	}
	if err := checkFound(paths); err != nil {
		return nil, err
	}
	return Found{Paths: paths}, nil
}

// The payload of Forget, and of Forgot, is a list of strings.
func (m Forget) encode() (msgType, []byte, error) {
	p, err := encodeDirs(m.Dirs)
	return typeForget, p, err
}

func decodeForget(p []byte) (Message, error) {
	dirs, err := decodeDirs(p)
	return Forget{Dirs: dirs}, err
}

func (m Forgot) encode() (msgType, []byte, error) {
	p, err := encodeDirs(m.Dirs)
	return typeForgot, p, err
}

func decodeForgot(p []byte) (Message, error) {
	dirs, err := decodeDirs(p)
	return Forgot{Dirs: dirs}, err
}

func encodeDirs(dirs []string) ([]byte, error) {
	if err := checkDirs(dirs); err != nil {
		return nil, err
	}
	p := appendStrings(nil, dirs)
	if len(p) > maxForget {
		return nil, fmt.Errorf("the folders take %d bytes, over the limit of %d", len(p), maxForget)
	}
	return p, nil
}

func decodeDirs(p []byte) ([]string, error) {
	f := fields{p: p}
	dirs := f.strings()
	switch {
	case f.err != nil:
		return nil, f.err
	case len(f.p) > 0:
		return nil, fmt.Errorf("%d bytes after the fields", len(f.p))
	}
	return dirs, checkDirs(dirs)
}

// checkDirs returns why dirs are not the folders of Forget, or nil.
func checkDirs(dirs []string) error {
	if len(dirs) > MaxForget {
		return fmt.Errorf("%d folders are over the limit of %d", len(dirs), MaxForget)
	}
	for _, dir := range dirs {
		if !path.IsAbs(dir) || path.Clean(dir) != dir {
			return fmt.Errorf("%q is not an absolute, clean path", dir)
		}
	}
	return nil
}

// checkFound returns why paths are not the answer of a LookUp, or nil.
func checkFound(paths []string) error {
	if len(paths) == 0 {
		return errors.New("no path")
	}
	for _, p := range paths {
		if p != "" && !path.IsAbs(p) {
			return fmt.Errorf("%q is not an absolute path", p)
		}
	}
	return nil
}

func appendLinks(p []byte, links []Link) []byte {
	p = binary.BigEndian.AppendUint32(p, uint32(len(links))) //nolint:gosec // maxStart bounds the payload.
	for _, link := range links {
		p = appendString(appendString(p, link.Path), link.Target)
	}
	return p
}

func appendShares(p []byte, shares []Share) []byte {
	p = binary.BigEndian.AppendUint32(p, uint32(len(shares))) //nolint:gosec // maxStart bounds the payload.
	for _, share := range shares {
		p = appendString(appendString(p, share.Name), share.Path)
	}
	return p
}

func appendString(p []byte, s string) []byte {
	return append(binary.BigEndian.AppendUint32(p, uint32(len(s))), s...) //nolint:gosec // maxStart bounds the payload.
}

func appendStrings(p []byte, list []string) []byte {
	p = binary.BigEndian.AppendUint32(p, uint32(len(list))) //nolint:gosec // maxStart bounds the payload.
	for _, s := range list {
		p = appendString(p, s)
	}
	return p
}

// fields reads the fields of a payload in order. After the first field that
// the payload lacks, err is set and each read returns nothing.
type fields struct {
	p   []byte
	err error
}

func (f *fields) take(n int) []byte {
	if f.err != nil {
		return nil
	}
	if n > len(f.p) {
		f.err = errors.New("a field runs past the end of the payload")
		return nil
	}
	taken := f.p[:n]
	f.p = f.p[n:]
	return taken
}

// length reads the length of a string, or of a list whose items take at
// least unit bytes each, so that no length leads past the end.
func (f *fields) length(unit uint64) int {
	b := f.take(4)
	if b == nil {
		return 0
	}
	n := binary.BigEndian.Uint32(b)
	if uint64(n)*unit > uint64(len(f.p)) {
		f.err = fmt.Errorf("a length of %d in %d bytes", n, len(f.p))
		return 0
	}
	return int(n) //nolint:gosec // at most the length of the payload.
}

func (f *fields) string() string {
	return string(f.take(f.length(1)))
}

// shares reads a list of shares. An empty list is nil.
func (f *fields) shares() []Share {
	// A share takes at least the lengths of its name and its path.
	n := f.length(8)
	if n == 0 {
		return nil
	}
	shares := make([]Share, n)
	for i := range shares {
		shares[i] = Share{Name: f.string(), Path: f.string()}
	}
	return shares
}

// links reads a list of links. An empty list is nil.
func (f *fields) links() []Link {
	// A link takes at least the lengths of its path and its target.
	n := f.length(8)
	if n == 0 {
		return nil
	}
	links := make([]Link, n)
	for i := range links {
		links[i] = Link{Path: f.string(), Target: f.string()}
	}
	return links
}

// ports reads a list of ports. An empty list is nil.
func (f *fields) ports() []int {
	n := f.length(2)
	if n == 0 {
		return nil
	}
	ports := make([]int, n)
	for i := range ports {
		if b := f.take(2); b != nil {
			ports[i] = int(binary.BigEndian.Uint16(b))
		}
	}
	return ports
}

// strings reads a list of strings. An empty list is nil.
func (f *fields) strings() []string {
	n := f.length(4)
	if n == 0 {
		return nil
	}
	list := make([]string, n)
	for i := range list {
		list[i] = f.string()
	}
	return list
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

// The payload of Started is the process ID in four bytes, and the error of
// the configuration of git.
func (m Started) encode() (msgType, []byte, error) {
	if m.Pid < 1 || m.Pid > math.MaxInt32 {
		return 0, nil, fmt.Errorf("%d is not a process ID", m.Pid)
	}
	p := binary.BigEndian.AppendUint32(nil, uint32(m.Pid)) //nolint:gosec // checked above.
	return typeStarted, appendText(p, m.GitConfigErr), nil
}

func decodeStarted(p []byte) (Message, error) {
	if len(p) < 4 {
		return nil, errors.New("not a process ID")
	}
	pid := binary.BigEndian.Uint32(p)
	if pid < 1 || pid > math.MaxInt32 {
		return nil, fmt.Errorf("%d is not a process ID", pid)
	}
	if !printable(p[4:]) {
		return nil, errors.New("the error of the configuration of git is not printable UTF-8")
	}
	return Started{Pid: int(pid), GitConfigErr: string(p[4:])}, nil
}

func (m StartFailed) encode() (msgType, []byte, error) {
	return typeStartFailed, appendText(nil, m.Reason), nil
}

// appendText appends text with what is not printable in it escaped, and cut
// to maxText bytes.
func appendText(p []byte, text string) []byte {
	limit := len(p) + maxText
	for _, r := range text {
		next := string(r)
		if !unicode.IsPrint(r) {
			quoted := strconv.QuoteRune(r)
			next = quoted[1 : len(quoted)-1]
		}
		if len(p)+len(next) > limit {
			break
		}
		p = append(p, next...)
	}
	return p
}

// The payload of Limit is a byte of 1 when Killed, a byte of its kind, and
// its text.
func (m Limit) encode() (msgType, []byte, error) {
	if !m.Kind.valid() {
		return 0, nil, fmt.Errorf("the protocol has no limit %v", m.Kind)
	}
	var killed byte
	if m.Killed {
		killed = 1
	}
	return typeLimit, appendText([]byte{killed, byte(m.Kind)}, m.Text), nil
}

func decodeLimit(p []byte) (Message, error) {
	if len(p) < 2 || p[0] > 1 || !LimitKind(p[1]).valid() {
		return nil, errors.New("not a limit")
	}
	if !printable(p[2:]) {
		return nil, errors.New("the text is not printable UTF-8")
	}
	return Limit{Kind: LimitKind(p[1]), Killed: p[0] == 1, Text: string(p[2:])}, nil
}

func decodeStartFailed(p []byte) (Message, error) {
	if !printable(p) {
		return nil, errors.New("the reason is not printable UTF-8")
	}
	return StartFailed{Reason: string(p)}, nil
}

func (m SetupNotRecorded) encode() (msgType, []byte, error) {
	return typeSetupNotRecorded, appendText(nil, m.Reason), nil
}

func decodeSetupNotRecorded(p []byte) (Message, error) {
	if !printable(p) {
		return nil, errors.New("the reason is not printable UTF-8")
	}
	return SetupNotRecorded{Reason: string(p)}, nil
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

func (m OutOfMemory) encode() (msgType, []byte, error) {
	if m.Killed < 1 || m.Killed > math.MaxInt32 {
		return 0, nil, fmt.Errorf("%d killed processes", m.Killed)
	}
	return typeOutOfMemory, binary.BigEndian.AppendUint32(nil, uint32(m.Killed)), nil //nolint:gosec // checked above.
}

func decodeOutOfMemory(p []byte) (Message, error) {
	if len(p) != 4 {
		return nil, errors.New("not a count of killed processes")
	}
	killed := binary.BigEndian.Uint32(p)
	if killed < 1 || killed > math.MaxInt32 {
		return nil, fmt.Errorf("%d killed processes", killed)
	}
	return OutOfMemory{Killed: int(killed)}, nil
}

func (DiskFull) encode() (msgType, []byte, error) { return typeDiskFull, nil, nil }

func (SetupWaits) encode() (msgType, []byte, error) { return typeSetupWaits, nil, nil }

func (SetupDone) encode() (msgType, []byte, error) { return typeSetupDone, nil, nil }

func (Sync) encode() (msgType, []byte, error) { return typeSync, nil, nil }

func (m Synced) encode() (msgType, []byte, error) { return typeSynced, appendText(nil, m.Err), nil }

func (MemoryHeld) encode() (msgType, []byte, error) { return typeMemoryHeld, nil, nil }

func (m Stopped) encode() (msgType, []byte, error) { return typeStopped, appendText(nil, m.Err), nil }

func decodeSynced(p []byte) (Message, error) {
	if !printable(p) {
		return nil, errors.New("the error is not printable UTF-8")
	}
	return Synced{Err: string(p)}, nil
}

func decodeStopped(p []byte) (Message, error) {
	if !printable(p) {
		return nil, errors.New("the error is not printable UTF-8")
	}
	return Stopped{Err: string(p)}, nil
}

func (m Dial) encode() (msgType, []byte, error) {
	p, err := appendDestination(nil, m.Host, m.Port)
	return typeDial, p, err
}

func decodeDial(p []byte) (Message, error) {
	host, port, err := readDestination(p)
	return Dial{Host: host, Port: port}, err
}

func (m DialService) encode() (msgType, []byte, error) {
	if err := checkPort(m.Port); err != nil {
		return 0, nil, err
	}
	return typeDialService, binary.BigEndian.AppendUint16(nil, uint16(m.Port)), nil //nolint:gosec // checkPort bounds it.
}

func decodeDialService(p []byte) (Message, error) {
	if len(p) != 2 {
		return nil, errors.New("not a port")
	}
	m := DialService{Port: int(binary.BigEndian.Uint16(p))}
	return m, checkPort(m.Port)
}

// checkPort returns why port is not a port of TCP, or nil.
func checkPort(port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("%d is not a port", port)
	}
	return nil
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
