package main

import (
	"bufio"
	"encoding/gob"
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/term"

	"github.com/dagucloud/dagu/v2/prototype/sandbox/wire"
)

// shell opens a terminal in a VM, for example to sign in a CLI.
func shell(home string, args []string) error {
	if len(args) < 2 {
		return errors.New("usage: box shell <name> <image disk> [command]")
	}
	box := filepath.Join(home, args[0])
	if err := os.MkdirAll(box, 0o700); err != nil {
		return err
	}
	conn, err := connect(box, []string{"serve", "-dir", box, "-image", args[1], "-idle", "5s"})
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	argv := args[2:]
	if len(argv) == 0 {
		argv = []string{"/bin/sh"}
	}
	open := wire.Open{Shell: true, Dir: "/", Argv: argv, Rows: 40, Cols: 120, Env: []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root", "TERM=xterm-256color"}}
	in := int(os.Stdin.Fd())
	if term.IsTerminal(in) {
		if cols, rows, err := term.GetSize(in); err == nil {
			open.Rows, open.Cols = uint16(rows), uint16(cols)
		}
		old, err := term.MakeRaw(in)
		if err != nil {
			return err
		}
		defer func() { _ = term.Restore(in, old) }()
	}
	enc := gob.NewEncoder(conn)
	if err := enc.Encode(open); err != nil {
		return err
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := os.Stdin.Read(buf)
			if n > 0 && enc.Encode(wire.Kept{Input: buf[:n]}) != nil || err != nil {
				return
			}
		}
	}()
	dec := gob.NewDecoder(bufio.NewReader(conn))
	for {
		var out wire.Out
		if err := dec.Decode(&out); err != nil {
			return err
		}
		if out.Exited {
			if out.Err != "" {
				return errors.New(out.Err)
			}
			return nil
		}
		_, _ = os.Stdout.Write(out.Log)
	}
}
