// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Command initrd writes the initial RAM disk of the VM on a Mac: init, and
// the mke2fs that init formats a new disk with, in the cpio format that
// Linux reads. The RAM disk holds /dev/null too, which the Go runtime opens
// at start in a VM without a console. Its bytes depend only on the two
// programs.
//
//	go run ./internal/sandbox/vm/initrd -init INIT -mke2fs MKE2FS -o OUT
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
)

// The modes of the entries, with the type bits of Linux.
const (
	modeDir     = 0o040755
	modeProgram = 0o100755
	modeNull    = 0o020666
)

func main() {
	initPath := flag.String("init", "", "the path of init, built for linux/arm64")
	mke2fsPath := flag.String("mke2fs", "", "the path of mke2fs, built for linux/arm64")
	out := flag.String("o", "", "the path of the RAM disk to write")
	flag.Parse()
	if *initPath == "" || *mke2fsPath == "" || *out == "" || flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*initPath, *mke2fsPath, *out); err != nil {
		fmt.Fprintln(os.Stderr, "initrd:", err)
		os.Exit(1)
	}
}

func run(initPath, mke2fsPath, out string) error {
	initProgram, err := os.ReadFile(initPath) //nolint:gosec // a path that the caller names.
	if err != nil {
		return err
	}
	mke2fs, err := os.ReadFile(mke2fsPath) //nolint:gosec // a path that the caller names.
	if err != nil {
		return err
	}
	var b bytes.Buffer
	write(&b, initProgram, mke2fs)
	return os.WriteFile(out, b.Bytes(), 0o644) //nolint:gosec // the RAM disk holds no secret.
}

// write writes the RAM disk. Every entry belongs to root, and is from the
// start of 1970.
func write(w *bytes.Buffer, initProgram, mke2fs []byte) {
	entries := []struct {
		name string
		mode uint32
		// rdev is the major and minor number of a device.
		rdev [2]uint32
		data []byte
	}{
		{name: "dev", mode: modeDir},
		{name: "dev/null", mode: modeNull, rdev: [2]uint32{1, 3}},
		{name: "init", mode: modeProgram, data: initProgram},
		{name: "mke2fs", mode: modeProgram, data: mke2fs},
		// The entry that ends the archive.
		{name: "TRAILER!!!"},
	}
	for i, e := range entries {
		// The "newc" format: thirteen fields of eight hex digits after the
		// magic, the name with a NUL, and the data, each padded to four
		// bytes.
		_, _ = fmt.Fprintf(w, "070701%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x",
			i+1, e.mode, 0, 0, 1, 0, len(e.data), 0, 0, e.rdev[0], e.rdev[1], len(e.name)+1, 0)
		w.WriteString(e.name + "\x00")
		pad(w)
		w.Write(e.data)
		pad(w)
	}
}

// pad ends the bytes of a field at a multiple of four bytes.
func pad(w *bytes.Buffer) {
	w.Write(make([]byte, -w.Len()&3))
}
