# Dagu Helm Chart

A Helm chart for deploying Dagu on Kubernetes.

## Prerequisites

- Kubernetes 1.19+
- Helm 3.0+
- A default StorageClass or an existing PersistentVolumeClaim

The default standalone deployment uses ordinary `ReadWriteOnce` storage. The optional distributed deployment requires a `ReadWriteMany` StorageClass such as NFS, EFS, CephFS, or Azure Files.

## Install

Official Helm repository URL:

```text
https://dagucloud.github.io/dagu
```

Add the repository and install the chart:

```bash
helm repo add dagu https://dagucloud.github.io/dagu
helm repo update
helm upgrade --install dagu dagu/dagu \
  --namespace dagu \
  --create-namespace \
  --wait
```

The default installation runs Dagu's web UI, scheduler, and workflow executor in one pod. Kubernetes provisions a `ReadWriteOnce` PVC through the cluster's default StorageClass.

Open the UI:

```bash
kubectl --namespace dagu port-forward service/dagu-ui 8080:8080
```

Then visit <http://localhost:8080>.

After the pod is ready, verify in-cluster connectivity:

```bash
helm test dagu --namespace dagu
```

Render manifests without installing:

```bash
helm template dagu dagu/dagu --namespace dagu
```

From a source checkout, the local chart path remains available:

```bash
helm upgrade --install dagu ./charts/dagu \
  --namespace dagu \
  --create-namespace \
  --wait
```

## Versions

`charts/dagu/Chart.yaml` defines the chart `version`, which is the version published to the Helm repository.

The chart pins the default Dagu image to `Chart.appVersion`. Leave `image.tag` empty to use that version, or set it explicitly when testing another application release. The default pull policy is `IfNotPresent`.

For chart publication and repository maintenance, see [`RELEASING.md`](https://github.com/dagucloud/dagu/blob/main/charts/dagu/RELEASING.md).

## Deployment Modes

### Standalone (Default)

Standalone mode runs `dagu start-all` in one Deployment. The pod provides the UI, API, scheduler, queues, and local workflow execution. It uses a regular `ReadWriteOnce` PVC and a `Recreate` deployment strategy so upgrades do not contend for the same volume.

The default per-run work root, `/data/dag-run-work`, uses that PVC; no additional volume is required. Backups that select individual `/data` subdirectories must include both `dag-runs` and `dag-run-work`.

This is the recommended mode for evaluating Dagu and for small or medium installations that do not need independent worker pools.

### Distributed

Distributed mode creates separate UI, scheduler, coordinator, and worker-pool Deployments. The server-side components share a `ReadWriteMany` PVC; workers use local ephemeral storage and communicate with the coordinator Service.

```yaml
deploymentMode: distributed

persistence:
  accessMode: ReadWriteMany
  storageClass: "<your-rwx-storage-class>"
```

The coordinator defaults to one replica. Set two replicas to keep the coordinator endpoint available when a pod is replaced:

```yaml
coordinator:
  replicas: 2
```

Coordinator replicas must share the same `ReadWriteMany` volume. The durable lease on that volume authorizes owner-bound worker traffic, so another replica can continue an active run even when its process ID or network endpoint differs from the original owner. No cluster ID setting is required: the shared data root is the ownership boundary. The chart configures the shared volume and stable coordinator Service automatically.

Upgrades replace one coordinator at a time without creating surge replicas. With two or more replicas, at least one coordinator remains available throughout the rollout; with one replica, the replacement causes a brief coordinator outage. During the first upgrade from a version that fenced traffic by process ID, an older pod may temporarily reject traffic for work accepted by a newer pod. Workers retry final status, log, and artifact delivery through the available replicas during that mixed-version window.

The scheduler also defaults to one replica. Set two replicas to keep a standby ready:

```yaml
scheduler:
  replicas: 2
```

Scheduler replicas share the same `ReadWriteMany` volume and compete for one lock. The replica holding the lock schedules runs and consumes queues. The others wait, and one of them takes over when the lock is released or stops being renewed.

Image tag `2.26.0` and earlier have a known limitation: a scheduler that stalls past `scheduler.lock_stale_threshold` can dispatch once more after a standby has taken over, so one schedule slot can run twice. Later releases stop dispatching before the lock can be taken over.

Worker pools use their existing ephemeral `/data` volumes for per-run work, so the separate work root requires no additional volume. Custom deployments that instead share a durable work root across execution processes must drain those processes before upgrading from the nested work-directory layout. Old and new versions must not execute the same run concurrently during that transition.

Install with those values:

```bash
helm upgrade --install dagu dagu/dagu \
  --namespace dagu \
  --create-namespace \
  --values distributed-values.yaml \
  --wait
```

### Peer TLS

In distributed mode with Dagu releases after 2.27.0, the coordinator serves TLS and plaintext gRPC on port 50055, and the scheduler and UI, which share its data volume, connect over TLS with no setting. Earlier images connect without TLS, as before, and ignore `peer.existingCASecret`. On a network path that cannot carry TLS, such as through a sidecar proxy that expects plaintext gRPC, set `DAGU_PEER_INSECURE=true` through `extraEnv`. Dagu v2 falls back to plaintext there without the setting; v3 does not. The chart does not generate the CA itself, so `helm template` renders the same output on every run.

Worker pods do not share the data volume, so they connect without TLS until they get an invite or the CA. With Dagu 2.28.0 and later, an invite is simpler: the coordinator keeps its CA, and each worker pod gets its own worker certificate. Create a reusable invite in the UI pod, which shares the coordinator's data volume:

```bash
kubectl --namespace dagu exec deploy/dagu-ui -- \
  dagu worker invite --config /etc/dagu/dagu.yaml --reusable \
  --address dagu-coordinator:50055
```

The invite is the line after `Invite (reusable, ...)`. Store it in a Secret under the key `invite`, and name the Secret in `worker.inviteSecret`:

```bash
kubectl --namespace dagu create secret generic dagu-worker-invite \
  --from-literal=invite='<the invite>'
```

```yaml
worker:
  inviteSecret: dagu-worker-invite
```

A new worker pod starts with an empty data volume, so it enrolls with the invite at each start; a single-use invite works for one pod only. Workers on an invite never fall back to plaintext, so a sidecar proxy in their path must pass TLS through. **Delete** under **Invites** on System Status stops new pods from joining, and pods that joined keep their certificates. The chart refuses `worker.inviteSecret` when `extraEnv` sets your own certificate files or `DAGU_WORKER_INVITE`, or sets `DAGU_PEER_INSECURE` or `DAGU_PEER_SKIP_TLS_VERIFY` to true.

To move worker pods to TLS with the CA instead, store a CA in a Secret with the keys `ca.crt` and `ca.key`, and name it in `peer.existingCASecret`:

```bash
dagu peer init --out ./dagu-peer
kubectl --namespace dagu create secret generic dagu-peer-ca \
  --from-file=ca.crt=./dagu-peer/ca.crt \
  --from-file=ca.key=./dagu-peer/ca.key
```

```yaml
peer:
  existingCASecret: dagu-peer-ca
```

Keep `podSecurityContext.fsGroup` set to the Dagu user's group so the pods can read the Secret. Until the coordinator restarts with the Secret's CA, pods that already use it fail their coordinator calls. Leave the value empty when `extraEnv` sets `DAGU_PEER_CERT_FILE` for your own certificates; the chart refuses to render both.

Workers outside the cluster need the coordinator's port. Set `coordinator.service.type` to `LoadBalancer` or `NodePort`; the UI Ingress does not carry this traffic. `coordinator.service.annotations` takes provider-specific settings, such as those for an internal load balancer. Clients check a fixed certificate name, so the load balancer passes TCP through and needs no certificate.

```yaml
coordinator:
  service:
    type: LoadBalancer
    annotations: {}
```

With Dagu releases after 2.27.0, set Dagu's `coordinator.require_token: true` through `extraEnv` as `DAGU_COORDINATOR_REQUIRE_TOKEN` before you expose the port outside the cluster, so the coordinator accepts only calls that carry the peer token. Set `peer.existingCASecret` as well, so worker pods in the cluster send the token over TLS. To keep every pod on TLS with no fallback to plaintext, also set `DAGU_PEER_INSECURE` to `false` in `extraEnv`; a network path that cannot carry TLS then fails instead. Set the token for every pod as `DAGU_PEER_TOKEN` from your own Secret, such as one made from the `token` file `dagu peer init` writes. `extraEnv` applies to every Dagu pod, so the coordinator, scheduler, UI, and workers use the same token:

```bash
kubectl --namespace dagu create secret generic dagu-peer-token \
  --from-file=token=./dagu-peer/token
```

```yaml
extraEnv:
  - name: DAGU_COORDINATOR_REQUIRE_TOKEN
    value: "true"
  - name: DAGU_PEER_TOKEN
    valueFrom:
      secretKeyRef:
        name: dagu-peer-token
        key: token
```

Workers outside the cluster set the same value in `peer.token`. Give them the `ca.crt` from the `peer.existingCASecret` Secret too, and set `peer.ca_cert_file` to that file with `peer.insecure: false`, so they use TLS and never plaintext:

```yaml
peer:
  token: "<the token>"
  ca_cert_file: /etc/dagu/ca.crt
  insecure: false
```

### Graceful Shutdown

Stopping a pod ends the DAG runs inside it, and an upgrade stops every pod. Set `shutdown.drainTimeoutSeconds` to let them finish first: a stopping pod then starts no new runs and waits up to that long for its running runs. Runs still going at the end stop as before. Each pod's `terminationGracePeriodSeconds` becomes the drain plus room for cleanup.

```yaml
shutdown:
  drainTimeoutSeconds: 300
```

In standalone mode an upgrade waits for the drain, because only one pod can use the data volume, so give `helm upgrade --wait` a `--timeout` longer than the drain plus the time the new pod takes to become ready, such as `--timeout 10m` for a 300-second drain. A worker pod's grace period is the drain plus `worker.shutdownTimeoutSeconds` (Dagu's default is 60) plus 15 seconds; set that value rather than `DAGU_WORKER_SHUTDOWN_TIMEOUT` in `extraEnv`, so both agree. In distributed mode, the server and scheduler pods carry only runs that stay local, and each worker pod drains its own runs. The default, `0`, stops runs at once and leaves the grace period at the Kubernetes default. Image tag `2.26.0` and earlier do not drain.

## Configuration

Leave `nameOverride` and `fullnameOverride` empty to use release-derived resource names. Set them only when cluster naming conventions require a different prefix.

### Prometheus Metrics

The metrics endpoint is private by default. To expose it for Prometheus scraping,
set `config.metrics` to `public` and enable the optional ServiceMonitor:

```yaml
config:
  metrics: public

serviceMonitor:
  enabled: true
  labels:
    release: prometheus
```

The ServiceMonitor targets the UI Service at `/api/v1/metrics`. It requires the
Prometheus Operator's `ServiceMonitor` CRD. Public metrics are unauthenticated,
so use them only when the endpoint is reachable on a trusted network.

Prometheus ignores a ServiceMonitor that its `serviceMonitorSelector` does not
match. Set `serviceMonitor.labels` to the labels it selects. By default,
kube-prometheus-stack selects `release: <its Helm release name>`.

When `config.ipAccess.allowedIPs` is set, add the addresses of the Prometheus
pods, or Dagu refuses the scrape. The Prometheus Operator sets a `namespace`
label of its own on every series, so Dagu's `namespace` label is stored as
`exported_namespace`.

### Persistence

The chart creates a PVC using the cluster's default StorageClass when `persistence.storageClass` is empty. Set a StorageClass explicitly when the cluster does not have a suitable default:

```yaml
persistence:
  storageClass: standard
  size: 20Gi
```

The PVC is retained when the Helm release is uninstalled by default. Set `persistence.retain: false` if Helm should delete it with the release.

To reuse a PVC that is managed outside this release, set its name. The chart will mount it without creating or deleting it:

```yaml
persistence:
  existingClaim: dagu-data
```

`persistence.enabled` must remain `true`. Distributed mode requires `persistence.accessMode: ReadWriteMany`, including when an existing claim is used; standalone mode accepts either supported access mode. The declared access mode must match the existing PVC. Helm cannot inspect the PVC while rendering the chart.

The chart sets `podSecurityContext.fsGroup: 1000` by default so `/data` remains writable after the image entrypoint switches to the default Dagu user. Match `fsGroup` to custom `PUID` or `PGID` values.

### Namespaces

The PVC holds the default namespace's DAG files in `/data/dags` and each other namespace's in `/data/dag-namespaces/<name>/`. After an upgrade from Dagu 2.x, a workspace's DAG files stay in `/data/dags` and run in place as its namespace's. Every namespace's runs, logs, and settings stay elsewhere under `/data`. Create a namespace in the UI or API. Back up the whole PVC. A backup that selects individual `/data` entries must include `dag-namespaces/`, `namespaces/`, `namespaces.json`, the list of namespaces, and `migration/`, the record of the upgrade from 2.x, too.

`config.namespacesDir` sets that directory, `paths.namespaces_dir`; keep it on the volume and apart from the directories that hold state, such as `/data/namespaces` and `/data/logs`. Charts before 3.0 do not set `paths.namespaces_dir`. Dagu 3.0 refuses to start with them, since the default, `/data/namespaces`, is where it keeps namespace state. `helm upgrade` to 3.0 or later sets it, `--reuse-values` included. The first start of Dagu 3.0 on a volume that Dagu 2.x used makes each workspace a namespace and moves state into the new layout; read the [upgrade guide](https://docs.dagu.sh/server-admin/upgrade-to-v3) before you upgrade from Dagu 2.x. In both modes, scale the Dagu pods that use the volume to zero and back up the PVC before `helm upgrade`, as the guide shows; in distributed mode, a rolling update would otherwise start Dagu 3.0 while 2.x pods still serve.

### Service Account

The chart creates a release-scoped Kubernetes ServiceAccount and assigns it to every Dagu pod. Add provider-specific annotations when Dagu should use a workload identity:

```yaml
serviceAccount:
  create: true
  name: ""
  annotations:
    example.com/workload-identity: dagu
```

To use an account managed outside the release, set its name without creating it:

```yaml
serviceAccount:
  create: false
  name: dagu-runtime
```

When `create: false` is combined with an empty name, pods use the namespace's `default` ServiceAccount. The chart does not grant Kubernetes API permissions. Bind any required Roles or ClusterRoles to the selected account separately, including access used by Dagu's Kubernetes Secret provider.

### Additional Volumes

`extraVolumes` and `extraVolumeMounts` add file-backed configuration to every Dagu container. For example, mount a custom CA bundle and make it available to workflow processes:

```yaml
extraVolumes:
  - name: ca-bundle
    secret:
      secretName: dagu-ca-bundle

extraVolumeMounts:
  - name: ca-bundle
    mountPath: /etc/ssl/certs/dagu-ca-bundle.pem
    subPath: ca-bundle.pem
    readOnly: true

extraEnv:
  - name: SSL_CERT_FILE
    value: /etc/ssl/certs/dagu-ca-bundle.pem

config:
  envPassthrough:
    - SSL_CERT_FILE
```

Additional volume names must not conflict with the chart-managed `data` and `config` volumes. The referenced Secret, ConfigMap, PVC, or CSI resource must be available in the release namespace where applicable.

### Worker Pools

Worker pools are used only in distributed mode. Each pool creates a Kubernetes Deployment with independent replicas, labels, resources, and scheduling constraints. DAGs select workers through `workerSelector` labels that match a pool's labels.

```yaml
workerPools:
  general:
    replicas: 2
    labels: {}
    dataVolume:
      sizeLimit: "2Gi"
    resources:
      requests:
        memory: "128Mi"
        cpu: "100m"
        ephemeral-storage: "1Gi"
      limits:
        memory: "256Mi"
        cpu: "200m"
        ephemeral-storage: "2Gi"
    nodeSelector: {}
    tolerations: []
    affinity: {}

  gpu:
    replicas: 1
    labels:
      gpu: "true"
    resources:
      requests:
        memory: "512Mi"
        cpu: "500m"
        nvidia.com/gpu: "1"
      limits:
        memory: "1Gi"
        cpu: "1000m"
        nvidia.com/gpu: "1"
    nodeSelector:
      nvidia.com/gpu.present: "true"
    tolerations:
      - key: nvidia.com/gpu
        operator: Exists
        effect: NoSchedule
    affinity: {}
```

A pool with `labels: {}` (like `general` above) matches any DAG that has no `workerSelector`. To route a DAG to a specific pool, set `workerSelector` in the DAG definition to match the pool's labels:

```yaml
# In your DAG file
workerSelector:
  gpu: "true"
```

Each worker pod reports `<pod name>@<pid>` as its worker ID. A Deployment replaces its pods with new names on every rollout, so these workers are not nodes and leave no offline nodes behind. To keep a pool's worker ID across rollouts, give the pool a stable `workerId`; Dagu releases after 2.27.0 list such a worker as a worker node, with its labels, in `dagu nodes list` and on the Nodes page. One ID names one worker, so the chart refuses a `workerId` on a pool with more than one replica, and the same ID on two pools:

```yaml
workerPools:
  gpu:
    replicas: 1
    workerId: gpu-01
    labels:
      gpu: "true"
```

Such a pool uses the `Recreate` strategy, so a rollout stops the old pod before it starts the new one. A pod deleted by hand is replaced at once, so for its termination grace period two pods can report the same ID.

Chart versions before 2.0.9 set the worker ID to the pod name. After an upgrade, worker IDs change from `<pod>` to `<pod>@<pid>`.

The Deployment of an existing pool keeps the `rollingUpdate` settings that Kubernetes filled in, which the `Recreate` strategy forbids, so an upgrade that adds `workerId` to the pool fails with `spec.strategy.rollingUpdate: Forbidden`. Switch the pool's strategy in one request before the upgrade. The Deployment is `<fullname>-worker-<pool>`, such as `dagu-worker-gpu` for a release named `dagu`:

```bash
kubectl patch deployment dagu-worker-gpu --namespace dagu --type=json \
  -p='[{"op":"replace","path":"/spec/strategy/type","value":"Recreate"},{"op":"remove","path":"/spec/strategy/rollingUpdate"}]'
```

### Cross-Origin Browser Access

Cross-origin browser access is disabled by default. This does not affect the bundled Dagu UI because it uses the same origin as the API. To allow a separate browser application to call Dagu, list its exact origins:

```yaml
config:
  corsAllowedOrigins:
    - https://app.example.com
    - https://admin.example.com
```

Set `config.corsAllowedOrigins: ["*"]` only when any website should be allowed to call the API. Wildcard CORS does not allow credentials and is especially risky with `auth.mode: none`.

### Allowed Host Names

Where no credential is needed (every request with `auth.mode: none`, and first-admin setup), Dagu answers to IP addresses, single-label names, names under the special-use domains `localhost`, `local` (including `svc.cluster.local`), `internal`, `test`, `example`, `invalid`, `alt`, `home.arpa`, and `service.arpa`, the `config.publicUrl` host, and listed names. It also answers to its own hostname (in Kubernetes, the pod's single-label name) and to a connected Tailscale tunnel's name. This blocks DNS-rebinding pages, which need a name that public DNS answers for. The chart adds `ingress.host` when the chart ingress is enabled. List any other name Dagu is reached under:

```yaml
config:
  allowedHosts:
    - dagu.example.com
    - .corp.example.com # the domain and its subdomains
    - .lan # a private domain no standard reserves
```

`["*"]` accepts every host name and turns the check off for those requests, so any website can then reach a Dagu with `auth.mode: none`, or a fresh install's setup, through DNS rebinding. Use it only when Dagu is not reachable from users' browsers.

### IP Access Allowlist

Restrict every UI and API HTTP route to specific client addresses or networks:

```yaml
config:
  ipAccess:
    allowedIPs:
      - 203.0.113.10
      - 10.0.0.0/8
    trustedProxies:
      - 10.42.0.0/16
```

`allowedIPs` accepts IPv4 and IPv6 addresses or CIDR ranges. An empty list
disables filtering. When Dagu runs behind an ingress or reverse proxy, list only
the proxy network in `trustedProxies`; forwarding headers from all other peers
are ignored. The proxy must remove client-supplied forwarding headers and set or
append the verified client address.

The allowlist covers health and metrics routes. When it is enabled, the chart
uses TCP liveness, readiness, and connection checks so Kubernetes does not need
an HTTP allowlist exemption for node or test-pod addresses.

### Environment Passthrough

Dagu filters host/container environment variables before exposing them to workflow steps. To allow additional runtime env vars such as proxy or certificate settings, configure both:

- `extraEnv` to place the source env vars into the Dagu pods
- `config.envPassthrough` or `config.envPassthroughPrefixes` to forward selected env vars into step execution

Example:

```yaml
config:
  envPassthrough:
    - SSL_CERT_FILE
  envPassthroughPrefixes:
    - HTTP_
    - HTTPS_
    - NO_

extraEnv:
  - name: HTTP_PROXY
    value: http://proxy.example.com:8080
  - name: HTTPS_PROXY
    value: http://proxy.example.com:8080
  - name: NO_PROXY
    value: 127.0.0.1,localhost,.svc
  - name: SSL_CERT_FILE
    value: /etc/ssl/certs/custom-ca.pem
```

`config.envPassthrough` matches exact env var names. `config.envPassthroughPrefixes` matches by prefix. Existing built-in defaults such as Kubernetes discovery env vars still apply automatically.

### License

Store the Dagu license key in a Kubernetes Secret in the same namespace as the Helm release:

```bash
kubectl --namespace dagu create secret generic dagu-license \
  --from-literal=license-key='<your-license-key>'
```

Reference that Secret from the chart:

```yaml
license:
  existingSecret: dagu-license
  secretKey: license-key
```

`license.secretKey` defaults to `license-key`, so an install can also set only the Secret name:

```bash
helm upgrade --install dagu dagu/dagu \
  --namespace dagu \
  --set license.existingSecret=dagu-license
```

The chart exposes the selected Secret value to the server container as `DAGU_LICENSE_KEY`. Separate scheduler, coordinator, and worker pods in distributed mode do not receive it.

Secret-backed environment variables are read when the UI pod starts. After rotating the license Secret—or the OIDC client Secret described below—restart the UI Deployment so it reads the new value:

```bash
kubectl --namespace dagu rollout restart deployment \
  --selector app.kubernetes.io/instance=dagu,app.kubernetes.io/component=ui
```

The example uses the release name `dagu`; replace that instance-label value when the release has another name. The selector also works with `nameOverride` and `fullnameOverride`.

### Authentication

By default, the chart uses builtin authentication. On first run, visit the UI to create an admin account via the setup page.

```yaml
auth:
  mode: "builtin"  # Options: "none", "basic", "builtin" (default)
  builtin:
    token:
      secret: ""               # optional: generated when empty
      ttl: "24h"
```

#### Basic

Basic authentication uses a username and password stored in an existing Secret:

```bash
kubectl --namespace dagu create secret generic dagu-basic-auth \
  --from-literal=username=admin \
  --from-literal=password='<strong-password>'
```

```yaml
auth:
  mode: basic
  basic:
    existingSecret: dagu-basic-auth
    usernameKey: username
    passwordKey: password
```

The credentials are exposed only to the server container and are not written to the chart-managed ConfigMap. Restart the UI Deployment after rotating the Secret so the pod reads the new values.

#### Disable Authentication

To disable authentication:

```bash
helm upgrade --install dagu dagu/dagu \
  --namespace dagu \
  --set auth.mode=none
```

#### OIDC

OIDC runs as part of builtin authentication and requires an active license. The license may come from `license.existingSecret`, supported license variables in `extraEnv`, an offline license file, or activation data already persisted on the shared volume. Create the first builtin administrator through the setup page before testing OIDC login.

Store the provider's client secret in the release namespace:

```bash
kubectl --namespace dagu create secret generic dagu-oidc \
  --from-literal=client-secret='<your-oidc-client-secret>'
```

Configure the provider and authorization policy through Helm values:

```yaml
auth:
  mode: builtin
  oidc:
    enabled: true
    clientId: dagu
    clientUrl: https://dagu.example.com
    issuer: https://idp.example.com
    scopes: [openid, profile, email]
    whitelist: []
    autoSignup: true
    allowedDomains:
      - example.com
    buttonLabel: Login with SSO
    clientSecret:
      existingSecret: dagu-oidc
      secretKey: client-secret
    roleMapping:
      defaultRole: viewer
      groupsClaim: groups
      groupMappings:
        dagu-org-admins: admin
      namespaceMappings:
        payments-team:
          - namespace: payments
            role: developer
        sre-team:
          - namespace: infra
            role: operator
      defaultNamespaceAccess: none
      roleAttributePath: ""
      roleAttributeStrict: false
      skipOrgRoleSync: false
```

The chart renders the provider settings, access filters, and complete role mapping into `dagu.yaml` in the ConfigMap. Only the client secret stays in a Kubernetes Secret and is exposed to the server container as `DAGU_AUTH_OIDC_CLIENT_SECRET`.

`groupMappings` give a server-wide role, which applies in every namespace. `namespaceMappings` give a role in a named namespace: `manager`, `developer`, `operator`, or `viewer`; `admin` is not a namespace role. In each namespace a user gets the higher of the two. `defaultNamespaceAccess` sets what a user that no group matches gets: `all` gives `defaultRole` server-wide, and `none` gives no role. It is required with `namespaceMappings`; left empty without them, Dagu applies `all`. Dagu before 3.0 reads only `workspaceMappings` and `defaultWorkspaceAccess`. Those values still render: Dagu 3.0 reads them as the namespace keys until 3.1 and warns at startup with how to convert them. Set `namespaceMappings` or `workspaceMappings`, not both; `defaultNamespaceAccess` wins over `defaultWorkspaceAccess`.

#### Proxy

Proxy authentication is available for deployments where an
authenticating reverse proxy is the only network path to the UI. It requires
builtin authentication, `auth.proxy.enabled: true`, and one UI replica. See
[`PROXY_AUTH.md`](./PROXY_AUTH.md) for the trust contract,
oauth2-proxy and ingress-nginx configuration, NetworkPolicy example, validation,
and recovery guidance. By default, unmatched proxy users may log in with no
role in any namespace; on an install upgraded from Dagu 2.x that sets no
`namespaceMappings` or `defaultNamespaceAccess`, and leaves `defaultWorkspaceAccess`
empty or `none`, they keep `viewer` in the default namespace, as on 2.x. Set
`auth.proxy.roleMapping.requireMapping: true` to require a matching group or
namespace mapping. Access is recalculated on
every login for existing proxy users unless
`auth.proxy.roleMapping.skipOrgRoleSync` is enabled.

### Component Resources

In standalone mode, `ui.resources` controls the combined Dagu pod. Scheduler, coordinator, and worker-pool resources apply only in distributed mode.

The default server pod has resource requests but no limits because locally executed workflow processes share its container. Set limits when the workload envelope is known.

```yaml
image:
  repository: ghcr.io/dagucloud/dagu
  tag: "" # Uses Chart.appVersion
  pullPolicy: IfNotPresent

ui:
  replicas: 1
  resources:
    requests:
      memory: "256Mi"
      cpu: "250m"

coordinator:
  replicas: 1
  resources:
    requests:
      memory: "128Mi"
      cpu: "100m"

scheduler:
  replicas: 1
  resources:
    requests:
      memory: "256Mi"
      cpu: "250m"

workerPools:
  general:
    replicas: 2
    labels: {}
    dataVolume:
      sizeLimit: "2Gi"
    resources:
      requests:
        memory: "128Mi"
        cpu: "100m"
        ephemeral-storage: "1Gi"
      limits:
        memory: "256Mi"
        cpu: "200m"
        ephemeral-storage: "2Gi"
```

Use `nodeSelector`, `tolerations`, `affinity`, and `priorityClassName` for scheduling all Dagu pods. Non-empty scheduling values on a worker pool override the corresponding global value for that pool. `priorityClassName` names an existing PriorityClass; the chart does not create it. `imagePullSecrets` and `podAnnotations` are also applied to every Dagu pod.

`worker.maxActiveRuns` controls the maximum concurrent runs handled by each distributed worker process.

To force a different tag:

```yaml
image:
  tag: "<dagu-version>"
```

## Accessing the UI

For a regular internal deployment, save these settings as `dagu-values.yaml` and point internal DNS at your ingress controller:

```yaml
ingress:
  enabled: true
  className: your-ingress-class
  host: dagu.internal.example.com
  tls:
    enabled: true
    secretName: dagu-internal-tls

config:
  publicUrl: https://dagu.internal.example.com
```

Apply the values:

```bash
helm upgrade --install dagu dagu/dagu \
  --namespace dagu \
  --create-namespace \
  --values dagu-values.yaml \
  --wait
```

Replace `your-ingress-class` with a controller installed in the cluster. The bundled UI and API use the same host, so this setup does not require `config.corsAllowedOrigins`. If OIDC is enabled, use the same URL for `auth.oidc.clientUrl` and register its `/oidc-callback` URL with the identity provider.

Proxy-header authentication cannot use the chart-managed Ingress because the chart cannot verify provider-specific external-auth behavior. Keep `ingress.enabled: false` and follow [`PROXY_AUTH.md`](./PROXY_AUTH.md) to create an authenticated Ingress that cannot bypass the proxy.

Ingress is disabled by default because the chart cannot know the cluster's ingress class, DNS name, or TLS Secret. The UI Service remains a `ClusterIP`. For clusters without an ingress controller, set `ui.service.type` to `LoadBalancer` or `NodePort`; `ui.service.annotations` supports provider-specific internal load-balancer settings.

`ui.service.port` controls the port exposed by the Kubernetes Service. Dagu continues to listen on `ui.containerPort` (8080 by default), so the Service can expose port 80 without requiring the container to bind a privileged port:

```yaml
ui:
  containerPort: 8080
  service:
    port: 80
```

When `ingress.tls.enabled` is true, set `ingress.tls.secretName` to a TLS Secret or leave it empty when the ingress controller provides the default certificate.

For temporary access with the defaults:

```bash
kubectl --namespace dagu port-forward service/dagu-ui 8080:8080

# Visit http://localhost:8080
```

## Storage Constraints

State is file-backed in both deployment modes:

- Standalone mode runs one replica and uses a `ReadWriteOnce` PVC by default.
- Distributed mode requires the UI, scheduler, and coordinator to share `ReadWriteMany` storage.
- Workers use ephemeral pod storage for their local runtime files.
- Dagu does not require an external database.

## Uninstall

```bash
helm uninstall dagu --namespace dagu
```

The `dagu-data` PersistentVolumeClaim and its data are retained by default. Delete it explicitly when the data is no longer needed:

```bash
kubectl delete pvc dagu-data --namespace dagu
```

An existing claim supplied through `persistence.existingClaim` is never created or deleted by the chart. For another release name or a name override, locate chart-created PVCs with `kubectl get pvc --namespace <namespace> -l app.kubernetes.io/instance=<release>`.
