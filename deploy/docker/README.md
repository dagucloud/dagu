# Docker Assets

This directory hosts Docker-centric deployment assets for Dagu.

- `compose.minimal.yaml` – lightweight stack with the web UI, scheduler, and coordinator for local experiments.
- `compose.prod.yaml` – production-like stack including OpenTelemetry collector and Prometheus.
- `otel-collector.yaml` – default collector configuration used by `compose.prod.yaml`.
- `prometheus.yaml` – scrape configuration paired with the production-like compose stack.
- `desktop/` – Compose setup for computer steps: `compose.yaml` runs as many workers as you ask for, each on a virtual display of its own.
- `browser/` – Compose setup for browser steps: `compose.yaml` runs the development image with `seccomp-chromium.json`, Docker's default seccomp profile plus the user-namespace calls Chromium's sandbox needs.

Run examples from the repository root:

```bash
docker build -f Dockerfile.dev -t dagu:dev .
docker build -f Dockerfile.alpine -t dagu:alpine .
docker build --target desktop -t dagu:desktop .
mkdir -p deploy/docker/dags deploy/docker/namespaces
docker compose -f deploy/docker/compose.minimal.yaml up -d
```

The standard Ubuntu image includes CA certificates and common runtime utilities such as `curl`, `git`, `jq`, the OpenSSH client, and `unzip`. The Alpine image remains minimal, while the development image includes the broader build and language toolchain.

Only the development image includes Chromium for browser steps, on amd64 and arm64; the arm/v7 development image has no browser. Chromium keeps its sandbox, which Docker's default seccomp profile blocks. Run `docker compose up -d` in `deploy/docker/browser/`: the Compose file applies `seccomp-chromium.json` and a 1 GB `/dev/shm`. The image also carries the profile at `/usr/share/dagu/seccomp-chromium.json`, for use with `docker run --security-opt seccomp=...`. The profile applies to every process in the container, not only Chromium: it lets DAG steps call `clone`, `setns`, and `unshare` without argument filters, so use it only when you trust the DAG steps in that container. Do not add `apparmor=unconfined`: on hosts that restrict unprivileged user namespaces, such as Ubuntu 24.04, it stops the sandbox from starting. Where the sandbox cannot start, `DAGU_BROWSER_SANDBOX=false` turns it off; use that only for trusted sites.

The desktop image (`dagu:desktop`) is the standard image with a virtual display (Xvfb), a window manager, D-Bus, and AT-SPI. It starts a worker labelled `desktop=true` that takes one run at a time, so start one container for each desktop. Install the application it operates in an image built from it. `DAGU_DESKTOP_SIZE` sets the size of the display, `1280x800` by default. On `docker stop`, a run in progress is canceled unless `DAGU_SIGNAL_DRAIN_TIMEOUT` gives it time to finish, as the Compose file does. A command given to `docker run` runs on the display in place of the worker.

**Screens** in the web UI shows every such worker's display live, to admins only. Set `DAGU_WORKER_SHARE_SCREEN=false` to keep a display private. Other workers share theirs only with `worker.share_screen: true`.

The minimal and production Compose stacks mount `deploy/docker/dags/` and `deploy/docker/namespaces/` read-write on server-side Dagu services so Dagu can seed first-run examples, save DAG edits, and create namespaces. `dags/` holds the default namespace's DAG files, and `namespaces/` holds one directory of DAG files for each other namespace. Create both directories before the first start; Docker creates a missing one owned by root. The minimal stack runs as root; for the production stack, make them owned by the container's `PUID`. Add `:ro` to a mount only when using immutable DAG sources.

The production worker intentionally has no `dagu-data` or DAG-directory mount. It receives DAG definitions, runtime profiles, and Dagu-managed secrets from the coordinator, then returns status, logs, artifacts, and persistent-state operations over gRPC. Its TLS credential mount is not Dagu storage. Add only other mounts, credentials, and network access required by the workflow or direct secret providers.

Remote CLI contexts use the web/API endpoint, not the coordinator port. Prefer an HTTPS endpoint and include the API path, for example `https://dagu.example.com/api/v1`. A direct `http://host:8080/api/v1` URL sends the API key without transport encryption; use it only on a trusted or encrypted network.

The production stack requires these CA-issued mTLS files under `deploy/docker/tls/` before startup:

```text
ca.crt
coordinator.crt
coordinator.key
client.crt
client.key
```

The coordinator certificate must cover the `dagu-coordinator` DNS name. Missing or invalid files prevent Dagu from starting or connecting. Keep private keys readable only by the container user. See the [transport security guide](https://docs.dagu.sh/server-admin/distributed/transport-security) for certificate requirements.

Coordinator port `50055` remains inside `dagu-net`. Before connecting external workers, set `DAGU_COORDINATOR_ADVERTISE` to an address covered by the coordinator certificate and reachable by those workers. Publish port `50055` only to the restricted worker network.

## Connect an external worker

The worker initiates a gRPC connection to the coordinator. Forward only TCP
port `50055` for that connection. Keep mTLS on: give the worker the
`DAGU_PEER_*` settings of `dagu-worker` in `compose.prod.yaml`, with `ca.crt`
and a client key pair issued by that CA. With these certificates, a worker
checks the coordinator certificate against the host in
`DAGU_WORKER_COORDINATORS`, even through a tunnel. To reach a forwarded address
under a name the certificate covers, map that name to the address in the
worker's `/etc/hosts` (`extra_hosts` in Compose).

**Direct Tailscale connection.** A standalone coordinator defaults to
`coordinator.host: 127.0.0.1`. Joining the tailnet alone leaves it on loopback.
Bind it to the host's Tailscale IP or use `0.0.0.0` with firewall rules that
restrict access to workers. In the production Compose example the coordinator
already listens on all container interfaces. Publish the port on the host's
Tailscale IP, for example `100.64.0.10:50055:50055` under the coordinator's
`ports`. Docker cannot bind that address until Tailscale assigns it, so start
the stack after Tailscale is up. Point workers at the Tailscale IP or MagicDNS
name, and cover it in the certificate or map a covered name to it.

**Tailscale Serve.** To keep the host listener on loopback, publish
`127.0.0.1:50055:50055` in Compose and forward raw TCP on the coordinator host.
Point workers at its MagicDNS name, covered as above.

```sh
tailscale serve --bg --tcp=50055 tcp://127.0.0.1:50055
```

HTTP, HTTPS, and `--tls-terminated-tcp` forwarding end the connection at
Tailscale instead of passing it through to Dagu. If a worker retries with
`error reading server preface: EOF`, check for one of those modes.

**SSH tunnel.** With the coordinator reachable on its host's loopback port,
choose one direction. Run this on the worker if it can SSH to the coordinator.

```sh
ssh -N -o ExitOnForwardFailure=yes -L 127.0.0.1:50055:127.0.0.1:50055 user@coordinator-host
```

If only the coordinator can initiate SSH, run this on the coordinator instead.

```sh
ssh -N -o ExitOnForwardFailure=yes -R 127.0.0.1:50055:127.0.0.1:50055 user@worker-host
```

Both commands stay in the foreground and open `127.0.0.1:50055` on the worker
host. Map `dagu-coordinator` to `127.0.0.1` there and set
`DAGU_WORKER_COORDINATORS=dagu-coordinator:50055`. A container has its own
loopback interface, so run a containerized worker with host networking, or run
an `-L` tunnel in the worker's network namespace.

**Health checks.** The HTTP health listeners are separate from port `50055`
and need no forwarding. Each binds all interfaces in its network namespace:
the coordinator's (default `8091`) regardless of `coordinator.host`, and the
worker's (default `8092`). Keep them private, or disable them with
`DAGU_COORDINATOR_HEALTH_PORT=0` or `DAGU_WORKER_HEALTH_PORT=0` and adjust any
probes that depend on them. The process keeps running without its health
endpoint.

## Run as a non-root user

To run the official image under a numeric UID and GID, keep the image
entrypoint so Tini stays PID 1. For example, from a non-root host account
with Docker access, create a writable data directory and run:

```sh
mkdir -p ./dagu-data
docker run --rm --user "$(id -u):$(id -g)" \
  --security-opt no-new-privileges --cap-drop ALL \
  -e HOME=/var/lib/dagu -w /var/lib/dagu \
  -v "$PWD/dagu-data:/var/lib/dagu" -p 127.0.0.1:8080:8080 dagu:dev
```

With a non-root UID, the entrypoint runs the command directly. The runtime
sets the UID, GID and supplementary groups. The entrypoint ignores `PUID`,
`PGID` and `DOCKER_GID` and skips ownership changes, `/etc/custom-init.d`
and `sudo`. Provide a writable `DAGU_HOME`, an accessible working directory
and a writable `HOME`, especially for UIDs without a passwd entry. The
default root startup path still performs initialization.

## Run commands in a running container

`docker exec` and `kubectl exec` skip the image entrypoint, so they run as
root even though the entrypoint runs Dagu as `PUID`. A `dagu` command such as
`docker exec <container> dagu enqueue ...` switches to the user of the Dagu
service in the container, so the service can write to the files the command
creates. It says so on stderr, unless `--quiet` is set. The steps of `dagu
start` then run as that user too.

The command stays root when the service runs as root, when the service cannot
write to the data directory, or when no service runs in the container. It also
does when the data directory is in root's home directory or the config file is
a pipe. `dagu upgrade` always stays root. To keep one command root, set `PUID=0` for it:
`docker exec -e PUID=0 <container> dagu ...`.

Other commands, such as a shell that writes a DAG file, still run as root.
Run them with `docker exec --user <uid>:<gid>`, or through `sudo -u dagu` with
`kubectl exec`. To repair a volume that already holds root-owned state, use
the container's `PUID` and `PGID`:

```sh
docker exec <container> sh -c 'chown -R "$PUID:$PGID" "$DAGU_HOME"'
```
