// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

// outputFileDir is the folder of the output files of the steps that run in a
// container. It is not in /tmp, which can be a tmpfs that the archive API of
// the daemon does not see.
const outputFileDir = "/__dagu_output"

// outputVolumePrefix starts the name of the volume that Dagu adds to a new
// container with a read-only root filesystem for its output files.
const outputVolumePrefix = "dagu-output-"

// NewOutputFilePath returns a new path for the output file of a step attempt
// in a container. Steps that share a container get different paths.
func NewOutputFilePath() string {
	return outputFileDir + "/" + rand.Text()
}

// OutputFile is the output file (DAGU_OUTPUT_FILE) of a step attempt whose
// program runs in a container.
type OutputFile struct {
	// path is the file in the container.
	path string
	// hostPath is the file on the host that receives what the program wrote.
	hostPath string
	// limit is the largest content that the step accepts (max_output_size).
	limit int64
}

// StepOutputFile returns the output file of the step attempt of ctx, or nil
// when the program of the step opens the file on the host.
func StepOutputFile(ctx context.Context) *OutputFile {
	env := runtime.GetEnv(ctx)
	if env.ProgramOutputFile == "" {
		return nil
	}
	limit := ir.DefaultMaxOutputSize
	if env.DAG != nil && env.DAG.MaxOutputSize > 0 {
		limit = env.DAG.MaxOutputSize
	}
	return &OutputFile{
		path:     env.ProgramOutputFile,
		hostPath: env.OutputFile,
		limit:    int64(limit),
	}
}

// env returns the variable that names f to the program, or none for a nil f.
func (f *OutputFile) env() []string {
	if f == nil {
		return nil
	}
	return []string{runenv.EnvKeyDAGUOutputFile + "=" + f.path}
}

// placeOutputFile creates out in the container of c, empty and writable for
// any user. It returns out, or nil when out is nil or when Dagu cannot create
// the file and the step goes on without it.
func (c *Client) placeOutputFile(ctx context.Context, out *OutputFile) (*OutputFile, error) {
	if out == nil {
		return nil, nil
	}
	if err := c.writeEmptyOutputFile(ctx, out); err != nil {
		return nil, runtime.OutputFileUnavailable(ctx, fmt.Errorf("cannot create the output file %s in the container: %w", out.path, err))
	}
	return out, nil
}

// copyOutputFile copies what the program of the step wrote to out in the
// container of c to the file on the host. A nil out has nothing to copy.
func (c *Client) copyOutputFile(ctx context.Context, out *OutputFile) error {
	if out == nil {
		return nil
	}
	if err := c.readOutputFile(ctx, out); err != nil {
		return runtime.OutputFileUnavailable(ctx, fmt.Errorf("cannot copy the output file %s from the container: %w", out.path, err))
	}
	return nil
}

// removeOutputFile removes out from the container of c, which goes on after
// the step. When rm fails, as in a stopped container or an image without rm,
// it empties the file instead.
func (c *Client) removeOutputFile(ctx context.Context, out *OutputFile) {
	if out == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultCancelStopWait)
	defer cancel()
	// rm runs as the user of the step, since the program of the step can put
	// its own rm on the PATH of the container.
	rm := []string{"rm", "-f", out.path}
	if _, err := c.Exec(ctx, rm, nil, io.Discard, io.Discard, ExecOptions{Direct: true}); err == nil {
		return
	}
	if err := c.writeEmptyOutputFile(ctx, out); err != nil {
		logger.Warn(ctx, "Failed to remove the output file of the step from its container", tag.Error(err))
	}
}

// writeEmptyOutputFile writes out in the container of c as an empty file that
// any user can write. Outside the volume of a read-only root filesystem, any
// user can also remove it.
func (c *Client) writeEmptyOutputFile(ctx context.Context, out *OutputFile) error {
	var dir string
	var entries []tar.Header
	file := tar.Header{Mode: 0o666, Typeflag: tar.TypeReg, ModTime: time.Now()}
	if c.outputVolume != "" {
		// A read-only root filesystem takes the archive only into the volume,
		// whose folder keeps its own mode.
		dir, file.Name = path.Split(out.path)
		entries = []tar.Header{file}
	} else {
		// The daemon creates the folder of the file, which steps that share
		// the container can do at once. The entry of the folder comes after
		// the file, so it only sets the mode of the folder.
		dir, file.Name = "/", strings.TrimPrefix(out.path, "/")
		folder := tar.Header{Name: path.Dir(file.Name) + "/", Mode: 0o777, Typeflag: tar.TypeDir, ModTime: file.ModTime}
		entries = []tar.Header{file, folder}
	}
	var archive bytes.Buffer
	tw := tar.NewWriter(&archive)
	for i := range entries {
		if err := tw.WriteHeader(&entries[i]); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	cli, containerID := c.target()
	_, err := cli.CopyToContainer(ctx, containerID, client.CopyToContainerOptions{
		DestinationPath: dir,
		Content:         &archive,
	})
	return err
}

// readOutputFile copies out from the container of c to the file on the host. It
// reads one byte more than the step accepts at most, so that the reader of the
// file on the host rejects content that is too large. The file on the host
// stays as it is unless the whole read succeeds.
func (c *Client) readOutputFile(ctx context.Context, out *OutputFile) error {
	cli, containerID := c.target()
	res, err := cli.CopyFromContainer(ctx, containerID, client.CopyFromContainerOptions{SourcePath: out.path})
	if err != nil {
		return err
	}
	defer func() { _ = res.Content.Close() }()

	archive := tar.NewReader(res.Content)
	header, err := archive.Next()
	if err != nil {
		return err
	}
	if header.Typeflag != tar.TypeReg {
		return errors.New("the program replaced it with something other than a file")
	}
	content, err := io.ReadAll(io.LimitReader(archive, out.limit+1))
	if err != nil {
		return err
	}
	return os.WriteFile(out.hostPath, content, 0o600)
}

// addOutputVolume returns host, or a copy of it with a new volume of Dagu's own
// for the folder of the output files when the root filesystem is read-only,
// since the daemon then writes files only into a volume.
func (c *Client) addOutputVolume(host *container.HostConfig) *container.HostConfig {
	c.outputVolume = ""
	if !host.ReadonlyRootfs {
		return host
	}
	// A new container replaces a stopped one of its name and takes over the
	// volume, so repeated runs do not leave one each. The daemon accepts a
	// leading slash in the name of a container, but not of a volume.
	name := strings.TrimPrefix(c.cfg.ContainerName, "/")
	if name == "" {
		name = strings.ToLower(rand.Text())
	}
	c.outputVolume = outputVolumePrefix + name
	withVolume := *host
	withVolume.Mounts = append(slices.Clone(host.Mounts), mount.Mount{
		Type:   mount.TypeVolume,
		Source: c.outputVolume,
		Target: outputFileDir,
	})
	return &withVolume
}

// removeOutputVolume removes the volume that addOutputVolume added to the
// container of c, which is gone. A volume that stays is a warning in the log
// of the run.
func (c *Client) removeOutputVolume(ctx context.Context, cli *client.Client) {
	if c.outputVolume == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultCancelStopWait)
	defer cancel()
	if _, err := cli.VolumeRemove(ctx, c.outputVolume, client.VolumeRemoveOptions{}); err != nil && !errdefs.IsNotFound(err) {
		logger.Warn(ctx, "Failed to remove the volume of the output files of the container", tag.Error(err))
	}
}

// target returns the SDK client and the container of c.
func (c *Client) target() (*client.Client, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cli, c.containerID
}
