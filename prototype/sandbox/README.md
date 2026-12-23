# Prototype of RFC 039

This code answers the open questions of
[RFC 039](https://github.com/dagucloud/dagu/blob/main/rfcs/039-sandboxed-steps.md). It is not for main, and no
part of it was reviewed for security.

| Part | What it does |
| --- | --- |
| `cmd/image` | Turns an OCI image into an ext4 disk |
| `cmd/init` | PID 1 of the guest: root file system, virtual network, one job |
| `cmd/supervisor` | The only thing that the guest can talk to: job, files, network list |
| `cmd/jail` | Starts Firecracker without root |
| `vmm-macos` | Starts a VM with the Virtualization framework |
| `run-macos.sh`, `run-linux.sh` | Run one command in a new VM |
| `cmd/box` | Runs steps in named VMs that stay, and opens a shell in one |
| `tree` | Compares and copies a working directory |
| `cmd/box/gvisor.go`, `gvisor-test.sh` | The same named sandboxes on gVisor, with a shared folder |
| `box-test.sh` | Checks of named VMs and file copies |

## Results

Measured on an M4 Pro with macOS 27.2, and on GitHub's Ubuntu runners.

| Question | Answer |
| --- | --- |
| Firecracker without root | Works on Ubuntu 22.04 with access to `/dev/kvm`. Ubuntu 24.04 also needs an AppArmor profile for the launcher, installed once by an administrator. Firecracker then has no capability, its own namespaces, and a root folder with only its files. |
| Image conversion | `node:22` (1.1 GB) takes 6 s on the Mac and 8 to 10 s on a runner, once for each digest, without root. |
| Agent CLIs on Alpine | `claude` 2.1.355, `codex` 0.179.0, and `gemini` 0.74.1 install and print their version on `node:22` and `node:22-alpine`. |
| Agent with a model gateway | On the Mac, `codex` in the VM fixed a small project with a local `gpt-oss:20b`. The supervisor added the key, which the guest never held. The guest reached only the npm registry and the gateway. |
| Dagu in a container | Works in Dagu's image with `--device /dev/kvm` and a user in the group of that device, even with no capability and `no-new-privileges`. |
| Virtual network | The default `fetch` of Node.js reaches a listed host with no proxy setting. Another port, an unlisted host, an IP address, the metadata address, and a listed name that resolves to loopback are refused. A 165 MB download takes as long as on the host. |
| Copying a working directory | With TypeScript's repository (70,000 files, 285 MB), the first copy takes 9 to 12 s. After that a step costs 0.4 to 0.9 s when nothing or one file changed. |
| Many steps in one VM | Steps of different folders and of the same folder run at once. A tool that one installed is there after the VM stopped, and after its process was killed. |
| Sign-in in a VM | `codex login --device-auth` and `claude auth login` reach the point where a person must act. Nobody signed in. |
| gVisor instead of Firecracker | Works without root and without KVM on Ubuntu 22.04 with no setup, and on 24.04 with an AppArmor profile. The same init and virtual network run in it. In Docker it needs `seccomp=unconfined`, and `apparmor=unconfined` on a host with AppArmor. It works in Docker Desktop on a Mac. |
| A shared folder instead of copies | Works in gVisor and in the Mac VM. A folder can be added while the sandbox runs, without breaking files that are open. |
| Speed of gVisor | Next to a plain container: `npm ci` 1.6 to 1.9 times as long, a small test run 1.5 times, `git status` in 70,000 files 0.6 s instead of 0.04 s. |
| Speed of the shared folder on the Mac | Next to the VM's own disk: `npm ci` with its own `node_modules` about the same, `git status` in 70,000 files 0.8 s instead of 0.06 s. |
| Start | The guest is ready after about 0.2 s on both systems. |

## Findings

- Comparing only the two sides loses work: a second step in the same folder
  would undo what the first has not sent back yet. The guest keeps what both
  sides last agreed on, and compares three states.
- A file counts as the same when size, time, and mode are. A program that
  changes a file and restores all three is not noticed.
- After an upgrade, a VM that still runs has the old init. It must stop before
  the new version can use it.

- The kernel of Firecracker's own CI has no TUN device. The prototype uses the
  one of Kata Containers, which has all that is needed on both systems.
- macOS has no `mkfs.ext4`. An empty 20 GB disk takes 4 MB, so Dagu can ship
  one, compressed, and copy it for each run.
- A VM with no console needs `/dev/null` in its initramfs, or a Go init cannot
  start.
- Docker's default seccomp and AppArmor profiles refuse the namespaces of
  `cmd/jail`. In a container Firecracker runs without them, so that its own
  seccomp filter and the container are what is around it. It then shares the
  container with Dagu.
- The entrypoint of Dagu's image drops the groups of `--group-add` when it
  changes from root to the `dagu` user. `--user` with `--group-add` works, and
  so does `DOCKER_GID` with the group of `/dev/kvm`.
- Docker Desktop on the Mac has no `/dev/kvm`.
- Firecracker on x86-64 ends on a reset, not on power off.

- gVisor keeps writes to the root in an overlay that ends with the sandbox.
  Without the overlay they stay, but a file cannot have another owner, so
  PostgreSQL does not install. `runsc fscheckpoint` saves the overlay with its
  owners, about 1 s for 1.1 GB, and `run --fs-restore-image-path` brings it
  back. The container must have the same name.
  `BOX_SAVE=1` does both on every stop and start. Owners and deleted files are
  kept, and a sandbox that is killed comes back as last saved.
- Without root, `--overlay2` limits what a sandbox writes, and CPU affinity its
  CPUs. Nothing in gVisor limits memory without a cgroup, but `runsc events`
  reports what is used, so Dagu must watch it.
- `claude` refuses `--dangerously-skip-permissions` as root, unless
  `IS_SANDBOX=1` is set.
- The first `git status` after the other side ran one reads every file again,
  because the index holds data of the other file system.

## Not tested

- Dagu's own model gateway, and a hosted model
- Kubernetes, Fedora, Debian, and Linux on ARM64
- A run that waits and resumes on its disk
