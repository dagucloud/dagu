// Package wire is what the guest and the host say to each other over vsock.
package wire

import (
	"time"

	"github.com/dagucloud/dagu/v2/prototype/sandbox/tree"
)

const (
	// ControlPort carries the job and its results, as gob messages.
	ControlPort = 1024
	// DialPort carries one TCP connection each, after a Dial line.
	DialPort = 1025
)

// Job is the only thing that the guest receives.
type Job struct {
	Argv  []string
	Env   []string
	Dir   string
	Files []File
	Out   []string
}

// File is a regular file, or a link when Link is set.
type File struct {
	Path string
	Mode uint32
	Link string
	Data []byte
}

// Event is what the guest reports.
type Event struct {
	Log  []byte
	File *File
	// Done ends the job. Gob omits a zero Exit, so it needs its own mark.
	Done bool
	Exit int
	Err  string
}

// Dial asks the host for a connection. The host answers one byte: 1 when it
// is open, 0 when it is refused.
type Dial struct {
	Host string `json:"host"`
	Port uint16 `json:"port"`
}

// SessionPort carries one step each. The guest keeps one unused connection
// open, and the host uses it for the next step.
const SessionPort = 1026

// Open starts a session: a step, or the end of the VM when Stop is set.
type Open struct {
	Stop    bool
	Dir     string
	Exclude []string
	Tree    tree.Tree
	Argv    []string
	Env     []string
	// Shared means that Dir is the host's own folder, so nothing is copied.
	Shared bool
	// Shell gives the command a terminal and copies no files.
	Shell      bool
	Rows, Cols uint16
}

// Want lists what the guest needs from the host's working directory.
type Want struct{ Paths []string }

// Out is what a step's guest side reports: log text, then its exit, then the
// changed files.
type Out struct {
	Log    []byte
	Exited bool
	Exit   int
	Err    string
	Item   *tree.Item
	// Copied is how long the guest took before and after the command.
	Copied [2]time.Duration
}

// Kept tells the guest which changes the host has now. In a shell it carries
// what the person types instead.
type Kept struct {
	Paths []string
	Input []byte
}
