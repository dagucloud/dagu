// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	goruntime "runtime"
	"slices"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// Why a container cannot get the credentials of an identity (Spec 116
// §Containers). The step fails before its command instead of running without.
var (
	errIdentityRemoteHost = errors.New("a container on a remote Docker host cannot get the files of the step's identity")
	errIdentityRunning    = errors.New("a container that runs before the step cannot get the files of the step's identity")
	errIdentityWindows    = errors.New("a container on a Windows host cannot get the files of the step's identity")
	errIdentityNotMounted = errors.New("the container of the DAG does not have the files of the step's identity: it runs on a remote Docker host or on a Windows host, or ran before the DAG")
)

// CanMountIdentity reports whether a new container of c can have the files of
// an identity.
func (c *Client) CanMountIdentity() bool {
	return identityMountError(c.cli.DaemonHost(), goruntime.GOOS) == nil
}

// identityMountError returns why no container of the daemon at daemonHost can
// have the mounts of identityMounts, or nil. goos is the system of this host.
func identityMountError(daemonHost, goos string) error {
	switch {
	case !daemonOnThisHost(daemonHost):
		return errIdentityRemoteHost
	case goos == "windows":
		// A Linux container has no path like C:\, and a Windows container has
		// no file system in memory.
		return errIdentityWindows
	default:
		return nil
	}
}

func daemonOnThisHost(daemonHost string) bool {
	host, err := url.Parse(daemonHost)
	if err != nil {
		return false
	}
	switch host.Scheme {
	case "", "unix", "npipe":
		return true
	default:
		return false
	}
}

// addIdentity gives a new container the files and the variables of the
// configured identity. It changes ctCfg and returns the host configuration.
func (c *Client) addIdentity(ctx context.Context, cli *client.Client, ctCfg *container.Config) (*container.HostConfig, error) {
	id := c.cfg.Identity
	host := *c.cfg.Host
	host.Mounts = append(slices.Clone(host.Mounts), identityMounts(id.Dir)...)
	if len(id.Env) == 0 {
		return &host, nil
	}
	image, err := cli.ImageInspect(ctx, c.cfg.Image)
	if err != nil {
		return nil, fmt.Errorf("read the environment of the image: %w", err)
	}
	var imageEnv []string
	if image.Config != nil {
		imageEnv = image.Config.Env
	}
	ctCfg.Env = identityEnv(id, ctCfg.Env, imageEnv)
	return &host, nil
}

// identityMounts mounts dir at its own path. The container only reads it. A
// tool's config directory is in memory instead of on this host, where a
// container that runs as root would leave files that Dagu cannot delete.
// Unlike a volume, a bind mount fails when the daemon does not see dir.
func identityMounts(dir *runtime.IdentityDir) []mount.Mount {
	return []mount.Mount{
		{Type: mount.TypeBind, Source: dir.Path(), Target: dir.Path(), ReadOnly: true},
		{Type: mount.TypeTmpfs, Target: dir.ConfigPath()},
	}
}

// identityEnv returns env with the variables of id, and without those that id
// removes. A name without a value makes the daemon remove a variable that the
// process inherits from its image or its container. Only names in inherited
// get one, since Podman sets the variable to an empty value.
func identityEnv(id *runtime.StepIdentity, env, inherited []string) []string {
	var own []string
	for name, value := range id.Env {
		own = append(own, name+"="+value)
	}
	slices.Sort(own)
	result := slices.DeleteFunc(mergeEnvByKey(env, own), func(entry string) bool {
		return slices.Contains(id.Unset, envName(entry))
	})
	for _, name := range id.Unset {
		if slices.ContainsFunc(inherited, func(entry string) bool { return envName(entry) == name }) {
			result = append(result, name)
		}
	}
	return result
}

func envName(entry string) string {
	name, _, _ := strings.Cut(entry, "=")
	return name
}

// RemoveIdentityConfig deletes the login that a tool of a step kept in the
// container of the DAG, which lives on after the step. id can be nil.
func (c *Client) RemoveIdentityConfig(ctx context.Context, id *runtime.StepIdentity) {
	if id == nil || id.ConfigDir == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultCancelStopWait)
	defer cancel()
	if _, err := c.Exec(ctx, []string{"rm", "-rf", "--", id.ConfigDir}, nil, io.Discard, io.Discard, ExecOptions{Direct: true}); err != nil {
		logger.Warn(ctx, "Failed to remove the login of a step from the container of the DAG", tag.Error(err))
	}
}
