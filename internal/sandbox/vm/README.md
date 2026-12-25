# The sandbox VM on a Mac

On a Mac with Apple silicon, a sandbox is a Linux VM (RFC 039, "What a
sandbox is"). These are its parts:

| Part | Source | Built by |
| --- | --- | --- |
| `dagu-sandbox-vm`, the helper that starts the VM | `helper/` | `make sandbox-vm-helper` |
| The guest kernel and a static `mke2fs` | `kernel/` | the Sandbox VM workflow |
| The initial RAM disk, with init and `mke2fs` | `initrd/`, `internal/sandbox/init` | `make sandbox-vm` |
| The VM of a sandbox, which the owner of `internal/sandbox/owner` starts | this package | dagu |

`make sandbox-vm` writes `dagu-sandbox-vm`, `vm-kernel`, and `vm-initrd` to
`.local/bin/dagu-sandbox`, the folder beside dagu where Dagu finds them.
`make sandbox` on a Mac builds them, and dagu with their digests: Dagu checks
each before it starts a VM, and does not start one with programs of another
build. The digest of the kernel is that of `kernel/SHA256SUMS`.

## Starting a VM

One process owns a sandbox. To start its VM, the owner:

1. Takes the image from `internal/sandbox/image`. Its `RootFS` is the root
   disk.
2. Takes the sandbox's disk, `disk.img`, once no VM has it: the VM of an
   owner that was killed may still run for a moment, and a VM holds a lock
   of its disk. A larger `disk` makes the file larger, and init grows ext4
   to it at the start. A smaller one fails the start, since ext4 shrinks
   only when it is not mounted. A disk whose ext4 superblock is missing or
   fails its checksum is deleted, and the step's log says so. Damage that
   only the VM finds fails the start, and the disk stays for a later one.
   Without a disk, the owner makes a new one, `disk.new`: an empty file of
   the sandbox's `disk` size, such as `truncate -s 20g disk.new`. It stays
   sparse, and init formats it as ext4 with checksums. It becomes
   `disk.img` once the VM started with it. Another image makes a new disk,
   as the owner deletes the folder of the sandbox.
3. Listens on two Unix sockets, for the streams of init and for its console.
   The helper runs in the folder of the sandbox, and names them by their
   names there: a path of a Unix socket on macOS has at most 103 bytes.
4. Starts the helper, and keeps its standard input open:

```sh
dagu-sandbox-vm --kernel vm-kernel --initrd vm-initrd \
  --root rootfs.erofs --disk disk.img --cpus 2 --memory 2048 \
  --host host.sock --console console.sock
```

| Option | Meaning |
| --- | --- |
| `--kernel`, `--initrd` | The guest kernel and the initial RAM disk |
| `--root` | The image, an EROFS file that the guest reads only |
| `--disk` | The sandbox's own disk, which keeps what it writes |
| `--cpus` | The number of CPUs |
| `--memory` | The memory in MiB |
| `--host` | Each stream that init opens at `wire.HostPort` joins a new connection to this socket |
| `--console` | The stream that init opens at `wire.ConsolePort` joins a connection to this socket |

The first `--host` stream is the control stream, which init opens once it
serves, before any program of the sandbox can run: the owner waits for it to
know that the VM started. The owner serves the others as those that init asks
for at `wire.HostFD` under gVisor: package `guest` describes how. Each starts
with a hello. The
guest has at most 2048 streams open at once, twice the connections that
package `egress` allows. The helper refuses more, and says so once on
standard error. A stream ends when both of its sides ended, or when the owner
closed its connection and the guest took all that the owner sent before. A
guest that does not read keeps such a stream open until it reads or closes it.

The console carries init's log, and its last line says why init ended when it
fails. The other way, it carries the time of the Mac, as `wire.WriteClock`
writes it: once when init opens the console, which init sets its clock to
before it builds the root of the sandbox, after each jump of the clock of the
Mac, and every minute. The owner finds a jump as a change of the clock of the
Mac against its monotonic clock, which stops while the Mac sleeps, as the
clock of the VM may. So after a wake, the VM gets the time within a second.
Init steps its clock when it is off by 100 ms or more. Init logs `formatted
the new disk /dev/vdb` when it formats the disk. Init opens the console once,
as the VM starts. The helper ends a VM whose
guest opens it again, since the guest restarted, as after a panic of its
kernel. It also ends a VM whose guest has not opened it 30 seconds after the
start, since its kernel or init failed before.

## Sharing folders

Each line of the helper's standard input shares a folder of the Mac under a
name, read-only if `readOnly` is set, or ends the share of a name:

```json
{"name": "1", "path": "/Users/me/project", "readOnly": false}
{"unshare": "1"}
```

The helper answers each line with one line on standard output: `{}`, or
`{"error": "..."}`. After `{}`, the guest sees the folder at once, at
`wire.ShareRoot` under its name, and a command can use it, or the guest no
longer finds it. A name is shared once. The owner ends a share once no
command uses it; what the guest holds open of it fails from then on.

The path is absolute and holds no symbolic link, or the helper refuses it.
A program in a sandbox can make links in a shared folder, and a link would
lead a later share to any folder of the Mac. The owner resolves the links of
its own paths, such as `/tmp`, which leads to `/private/tmp`, but never one
below a folder that a sandbox can write to. It opens the folder, and asks
for it by the path that names it wherever it moves, `/.vol/<device>/<inode>`,
so that the helper shares the folder that the owner checked. A folder on a
volume without lasting inode numbers, such as FAT or exFAT, cannot be shared.

The helper shares only folders. The owner shares a file, such as the one
that `DAGU_OUTPUT_FILE` names, as a folder of the sandbox, `files/1`, that
holds a hard link of it, under the name `1/file`, and init mounts that file.
So the file is on the volume of the folder of the sandbox, the data directory
of Dagu. The folder is immutable (`UF_IMMUTABLE`) while the file is shared,
which the guest cannot change: a command writes the file, but cannot add to
the folder, remove it, or put another file in place of the shared one.
`sandbox.RemoveAll` clears the flag when it removes the folder, as the share
ends, or the folder of a sandbox.

The VM opens a file of several links only while macOS names it by a link in
a share, and macOS names it by the link of its last lookup. A lookup of the
file at its own path on the Mac, as by a program that reads it while a
command runs, so makes it unreadable to the guest until the owner shares it
again, which looks up its link.

In a shared folder, what the guest writes belongs to the user that runs the
helper, and the guest sees every file as root's. A change of owner in the
guest changes nothing.

## Saving

What the sandbox writes reaches the disk once the guest writes it there,
which Linux does once it is half a minute old. To save an idle sandbox, the owner
sends `Sync` on the control stream. Init has Linux write all that it holds
of the disk (`syncfs`), and answers with `Synced` and the error, if any. The
helper attaches the disk with full synchronization, so what the guest wrote
is on the disk of the Mac then, and a kill of the VM loses none of it.

## Limits

The memory of the sandbox is that of the VM. Init runs each command in a
cgroup of its own, below one whose memory is what the VM has once init runs,
less 8 MiB for init and the kernel. When the commands run out of it, the
kernel kills one of their processes, and init tells the host, which names the
limit in the log of the step. When files in memory, which no kill frees,
leave the commands less than 8 MiB, init sends `MemoryHeld` on the control
stream. The owner names the limit in the logs of the steps, and stops the VM
as below. A command whose process the kernel killed then tells the host how
it ended only once the host began the stop, so that the command hears of the
end, and the next command of its step waits for the next start.

The disk of the sandbox is that of the VM, with what ext4 takes of it. While
a command runs, init measures the space left every 100 ms. Below 1 MiB, the
disk counts as full, and the host names the limit in the log of the step.

## Stopping a VM

| The owner | The VM |
| --- | --- |
| Closes the console | Init ends every process, and makes its disk read-only, which writes it. It sends `Stopped` on the control stream, with the error of the write, if any, and powers off once the owner closed that stream, or after a second: the power off could lose `Stopped` on its way. The helper exits with 0. A VM that has not powered off after 30 seconds is killed |
| Closes standard input, or goes away, even by `kill -9` | Ends at once, and the helper exits with 0 or is gone |

The owner takes the files of a VM as saved only after `Stopped` without an
error. A control stream that ends before `Stopped`, or breaks the protocol,
ends the VM at once, since the owner would hear of no save and no stop. A VM
that ended at once has its disk as after a power loss. ext4 recovers at the
next start, and what was not written to the disk yet is lost.

The helper exits with 1 and a message on standard error when it cannot start
the VM, when the VM fails, when the guest restarted, or when the guest did
not open the console in time.

`swift test --package-path internal/sandbox/vm/helper` runs the tests of the
helper, which need no VM.

## The guest kernel

`kernel/build.sh` builds Linux and `mke2fs` from upstream sources in the
container of `kernel/Dockerfile`. The container pins its compiler by a Debian
snapshot, and the sources by digest, so that a build gives the same bytes each
time. `kernel/config` lists what the kernel has beyond `allnoconfig`.

The build runs in CI, not on a laptop, and is cached by its inputs. A push to
`main` publishes the kernel and `mke2fs` as assets of the release
`sandbox-vm`, each named with its digest, such as `kernel-<sha256>`. Beside
them, `source-<sha256 of SHA256SUMS>.tar` holds the sources of Linux,
e2fsprogs, and the C library in `mke2fs`, with the files of `kernel/`.
`kernel/SHA256SUMS` names the digests, and `kernel/fetch.sh` downloads them
for `make sandbox-vm`. A release asset stays as long as the release, so every
commit's `SHA256SUMS` keeps naming files that exist, and a release of Dagu
can take them from there. The prerelease `sandbox-vm` never becomes the
repository's latest release, and its tag names the repository's first
commit, which puts it last in the list of releases.

To change the kernel:

1. Change `kernel/Dockerfile`, `kernel/build.sh`, or `kernel/config`, and push.
   The workflow fails at its check, and prints the new digests.
2. Write them to `kernel/SHA256SUMS`, and push. The cache of the build is
   keyed on that file too, so the workflow builds again from the start, and
   its check shows that the build reproduces them.

A pull request uploads the build as the artifact `sandbox-vm-kernel`, for
`gh run download` before the merge.

## What it needs of macOS

The helper needs macOS 12 or later, for the shared folders, which can change
while the VM runs, and for the synchronization mode of the disk. `make` builds
it for macOS 12. Dagu itself, built with Go 1.27, needs macOS 13, so the
check of the host does not ask for a version. It asks for Apple silicon, not
Intel and not Rosetta, for hardware virtualization, which a Mac lacks when it
is itself a VM without nested virtualization, and for the programs of the
release.
