// Command image turns an OCI image into a read-only ext4 disk, without a
// container daemon and without root (RFC 039, open question 2).
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/Microsoft/hcsshim/ext4/tar2ext4"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/cache"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func main() {
	if len(os.Args) != 5 {
		fmt.Fprintln(os.Stderr, "usage: image <reference> <arch> <cache dir> <output.ext4>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2], os.Args[3], os.Args[4]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(reference, arch, cacheDir, output string) error {
	ref, err := name.ParseReference(reference)
	if err != nil {
		return err
	}
	img, err := remote.Image(ref, remote.WithPlatform(v1.Platform{OS: "linux", Architecture: arch}))
	if err != nil {
		return err
	}
	img = cache.Image(img, cache.NewFilesystemCache(cacheDir))

	// The first pass downloads the layers, so that the second one measures
	// the conversion alone.
	start := time.Now()
	n, err := io.Copy(io.Discard, mutate.Extract(img))
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	download := time.Since(start)

	out, err := os.Create(output)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	start = time.Now()
	flat := mutate.Extract(img)
	defer func() { _ = flat.Close() }()
	if err := tar2ext4.ConvertTarToExt4(flat, out, tar2ext4.MaximumDiskSize(64<<30)); err != nil {
		return fmt.Errorf("convert: %w", err)
	}
	convert := time.Since(start)

	digest, err := img.Digest()
	if err != nil {
		return err
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		return err
	}
	info, err := out.Stat()
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"reference": reference, "digest": digest.String(), "user": cfg.Config.User, "env": cfg.Config.Env,
		"tar_mib": n >> 20, "disk_mib": info.Size() >> 20,
		"download_s": download.Seconds(), "convert_s": convert.Seconds(),
	})
}
