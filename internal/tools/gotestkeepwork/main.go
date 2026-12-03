// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Command gotestkeepwork runs go test -json with -work, so go keeps its
// build directory, and drops the event that reports that directory
// (WORK=...), which gotestsum would list as an error. CI on Windows uses it
// through gotestsum's --raw-command:
//
//	gotestkeepwork -json [GO TEST FLAGS] [PACKAGES]
//
// It exits with go test's status.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
)

// workEvent marks the go test -json event that reports the kept build
// directory.
var workEvent = []byte(`"Action":"build-output","Output":"WORK=`)

func main() {
	cmd := exec.Command("go", append([]string{"test", "-work"}, os.Args[1:]...)...) //nolint:gosec // passing the caller's go test flags on is the purpose
	cmd.Stdin = os.Stdin
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		fail(err)
	}
	if err := cmd.Start(); err != nil {
		fail(err)
	}
	filterErr := dropWorkEvent(stdout, os.Stdout)
	err = cmd.Wait()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		os.Exit(exitErr.ExitCode())
	}
	if err != nil {
		fail(err)
	}
	if filterErr != nil {
		fail(filterErr)
	}
}

// dropWorkEvent copies the lines of r to w as they arrive, except the event
// that reports the kept build directory.
func dropWorkEvent(r io.Reader, w io.Writer) error {
	reader := bufio.NewReader(r)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 && !bytes.Contains(line, workEvent) {
			if _, werr := w.Write(line); werr != nil {
				return werr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "gotestkeepwork:", err)
	os.Exit(1)
}
