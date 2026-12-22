# Prototype of RFC 039

This code answers the open questions of
[RFC 039](../../rfcs/039-sandboxed-dag-runs.md). It is not for main, and no
part of it was reviewed for security.

| Part | What it does |
| --- | --- |
| `cmd/image` | Turns an OCI image into an ext4 disk |
| `cmd/init` | PID 1 of the guest: root file system, virtual network, one job |
| `cmd/supervisor` | The only thing that the guest can talk to: job, files, network list |
| `cmd/jail` | Starts Firecracker without root |
| `vmm-macos` | Starts a VM with the Virtualization framework |
| `run-macos.sh`, `run-linux.sh` | Run one command in a VM |

## Results

Measured on an M4 Pro with macOS 27.2, and on GitHub's Ubuntu runners.

| Question | Answer |
| --- | --- |
| Firecracker without root | Works on Ubuntu 22.04 with access to `/dev/kvm`. Ubuntu 24.04 also needs an AppArmor profile for the launcher, installed once by an administrator. Firecracker then has no capability, its own namespaces, and a root folder with only its files. |
| Image conversion | `node:22` (1.1 GB) takes 6 s on the Mac and 8 to 10 s on a runner, once for each digest, without root. |
| Agent CLIs on Alpine | `claude` 2.1.355, `codex` 0.179.0, and `gemini` 0.74.1 install and print their version on `node:22` and `node:22-alpine`. No agent ran a task. |
| Virtual network | The default `fetch` of Node.js reaches a listed host with no proxy setting. Another port, an unlisted host, an IP address, the metadata address, and a listed name that resolves to loopback are refused. A 165 MB download takes as long as on the host. |
| Start | The guest is ready after about 0.2 s on both systems. |

## Findings

- The kernel of Firecracker's own CI has no TUN device. The prototype uses the
  one of Kata Containers, which has all that is needed on both systems.
- macOS has no `mkfs.ext4`. An empty 20 GB disk takes 4 MB, so Dagu can ship
  one, compressed, and copy it for each run.
- A VM with no console needs `/dev/null` in its initramfs, or a Go init cannot
  start.
- Firecracker on x86-64 ends on a reset, not on power off.

## Not tested

- An agent step with the model gateway
- Dagu in a container, Fedora, Debian, and Linux on ARM64
- A run that waits and resumes on its disk
