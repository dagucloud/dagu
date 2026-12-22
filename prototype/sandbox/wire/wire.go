// Package wire is what the guest and the host say to each other over vsock.
package wire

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
