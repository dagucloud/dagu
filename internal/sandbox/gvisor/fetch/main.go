// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Command fetch puts the programs of sandboxes in a folder, for a dagu
// built from source: the files of the gVisor release that dagu pins,
// downloaded and checked against their digests, and init, built from this
// module. It prints the SHA-256 digest of init, for the build of dagu to
// pin. "make sandbox" runs it.
//
//	go run ./internal/sandbox/gvisor/fetch -arch amd64 -dir .local/bin/dagu-sandbox
package main

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/dagucloud/dagu/v2/internal/sandbox/gvisor"
)

// releaseURL is where gVisor publishes a release, by version and machine.
const releaseURL = "https://storage.googleapis.com/gvisor/releases/release/%s/%s/gvisor.tar.zstd"

// machines are the names of the CPU architectures in the URLs of gVisor.
var machines = map[string]string{"amd64": "x86_64", "arm64": "aarch64"}

func main() {
	arch := flag.String("arch", "", "the CPU architecture, amd64 or arm64")
	dir := flag.String("dir", "", "the folder of the programs")
	flag.Parse()
	digest, err := run(*arch, *dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fetch:", err)
		os.Exit(1)
	}
	fmt.Println(digest)
}

func run(arch, dir string) (string, error) {
	files, err := gvisor.GVisorFiles(arch)
	if err != nil {
		return "", err
	}
	if dir == "" {
		return "", errors.New("no folder; set -dir")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := fetch(ctx, machines[arch], dir, files); err != nil {
		return "", err
	}
	init := filepath.Join(dir, "init")
	build := exec.CommandContext(ctx, "go", "build", "-trimpath", "-o", init, "./internal/sandbox/init") //nolint:gosec // fixed arguments
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		return "", fmt.Errorf("build init: %w", err)
	}
	return digestOf(init)
}

// fetch downloads the release of gVisor unless dir holds each of files.
func fetch(ctx context.Context, machine, dir string, files []gvisor.File) error {
	want := map[string]string{}
	for _, f := range files {
		if got, err := digestOf(filepath.Join(dir, filepath.FromSlash(f.Path))); err != nil || got != f.SHA256 {
			want[f.Path] = f.SHA256
		}
	}
	if len(want) == 0 {
		return nil
	}
	url := fmt.Sprintf(releaseURL, gvisor.Version, machine)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", url, resp.Status)
	}
	decoder, err := zstd.NewReader(resp.Body)
	if err != nil {
		return err
	}
	defer decoder.Close()
	archive := tar.NewReader(decoder)
	for len(want) > 0 {
		header, err := archive.Next()
		if err == io.EOF {
			return fmt.Errorf("%s lacks %v", url, want)
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", url, err)
		}
		name := path.Clean(header.Name)
		digest, ok := want[name]
		if !ok || header.Typeflag != tar.TypeReg {
			continue
		}
		if err := extract(archive, filepath.Join(dir, filepath.FromSlash(name)), digest); err != nil {
			return err
		}
		delete(want, name)
	}
	return nil
}

// extract writes the file that r holds at path once its digest is want.
func extract(r io.Reader, path, want string) error {
	// Every user may run the programs, as the account of a system service
	// does those that a package installs as root.
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // a folder of programs
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755) //nolint:gosec // a program to run
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), r)
	if err = errors.Join(err, f.Close()); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return errors.Join(fmt.Errorf("%s has the digest %s instead of %s", path, got, want), os.Remove(tmp))
	}
	return os.Rename(tmp, path)
}

func digestOf(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // a program of the folder
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
