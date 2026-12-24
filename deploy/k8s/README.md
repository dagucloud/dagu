# Dagu Kubernetes Local Setup

This directory contains Kubernetes manifests for running Dagu in distributed mode on your local machine for testing purposes.

## Architecture

This setup deploys Dagu in **distributed execution mode**:

- **1 Server Pod** (`start-all`): Runs Web UI, Scheduler, and Coordinator (gRPC)
- **2 Worker Pods**: Poll the coordinator and execute DAG runs

**Note**: The coordinator is only started by `start-all` when `DAGU_COORDINATOR_HOST` is set to a non-localhost address (not `127.0.0.1` or `localhost`). This setup explicitly configures it to `0.0.0.0` to enable distributed execution.

## Prerequisites

Choose one local Kubernetes solution:

### Option 1: Docker Desktop (Easiest)
```bash
# Enable Kubernetes in Docker Desktop
# Settings → Kubernetes → Enable Kubernetes
```

### Option 2: minikube
```bash
brew install minikube
minikube start
```

### Option 3: kind (Kubernetes in Docker)
```bash
brew install kind
kind create cluster --name dagu-test
```

### Option 4: k3d (Fastest)
```bash
brew install k3d
k3d cluster create dagu-test --agents 2
```

## Setup Instructions

### 1. Deploy to Kubernetes

The manifests use the official `ghcr.io/dagucloud/dagu:latest` image by default, so you can deploy directly:

```bash
# Apply all manifests
kubectl apply -f deploy/k8s/

# Or apply individually in order:
kubectl apply -f deploy/k8s/namespace.yaml
kubectl apply -f deploy/k8s/configmap.yaml
kubectl apply -f deploy/k8s/pvc.yaml
kubectl apply -f deploy/k8s/server-deployment.yaml
kubectl apply -f deploy/k8s/worker-deployment.yaml
```

**Optional: Use Local Development Image**

If you're developing Dagu and want to test local changes:

```bash
# Build local image
docker build -t dagu:local .

# Load into cluster (for kind/k3d)
kind load docker-image dagu:local --name dagu-test
# OR
k3d image import dagu:local --cluster dagu-test

# Update deployments to use local image
sed -i '' 's|ghcr.io/dagucloud/dagu:latest|dagu:local|g' deploy/k8s/*-deployment.yaml
sed -i '' 's|imagePullPolicy: Always|imagePullPolicy: IfNotPresent|g' deploy/k8s/*-deployment.yaml
```

### 2. Invite the Workers

The coordinator accepts only workers with a credential. Create an invite in the server pod, and store it in the Secret that the worker pods read:

```bash
kubectl rollout status -n dagu-dev deployment/dagu-server

INVITE=$(kubectl exec -n dagu-dev deploy/dagu-server -- \
  sudo -E -H -u dagu dagu worker invite --reusable --address dagu-server:50055 |
  awk '$1 ~ /^dagu1\./ { print $1 }')
kubectl create secret generic dagu-worker-invite -n dagu-dev --from-literal=invite="${INVITE:?}"
```

The worker pods show `CreateContainerConfigError` until the Secret exists, then start by themselves. Each one joins with the invite and gets a certificate of its own, also when you scale the workers later. **Delete** under **Invites** on System Status stops new pods from joining.

### 3. Verify Deployment

```bash
# Check all pods are running
kubectl get pods -n dagu-dev

# Expected output:
# NAME                           READY   STATUS    RESTARTS   AGE
# dagu-server-xxxxxxxxxx-xxxxx   1/1     Running   0          1m
# dagu-worker-xxxxxxxxxx-xxxxx   1/1     Running   0          1m
# dagu-worker-xxxxxxxxxx-xxxxx   1/1     Running   0          1m

# Check logs
kubectl logs -n dagu-dev -l component=server
kubectl logs -n dagu-dev -l component=worker
```

### 4. Access the Web UI

The server is exposed on NodePort 30080:

```bash
# For Docker Desktop / minikube
open http://localhost:30080

# For minikube specifically
minikube service dagu-server -n dagu-dev

# For kind, you may need port-forwarding
kubectl port-forward -n dagu-dev service/dagu-server 8080:8080
# Then access http://localhost:8080
```

## Testing Distributed Execution

### 1. Copy Example DAG to Server Pod

```bash
# Get the server pod name
SERVER_POD=$(kubectl get pod -n dagu-dev -l component=server -o jsonpath='{.items[0].metadata.name}')

# Copy example DAG
kubectl cp deploy/k8s/example-dag.yaml dagu-dev/$SERVER_POD:/var/lib/dagu/dags/test-distributed.yaml

# Or create directly
kubectl exec -i -n dagu-dev $SERVER_POD -- sudo -u dagu sh -c 'cat > /var/lib/dagu/dags/test-distributed.yaml' < deploy/k8s/example-dag.yaml
```

### 2. Trigger DAG Execution via Web UI

1. Open http://localhost:30080
2. Navigate to DAGs
3. Find "test-distributed"
4. Click "Run"

### 3. Monitor Execution

```bash
# Watch worker logs to see which worker picks up the job
kubectl logs -n dagu-dev -l component=worker -f

# Check server logs
kubectl logs -n dagu-dev -l component=server -f

# View pod status
kubectl get pods -n dagu-dev -w
```

### 4. Verify Distributed Execution

The example DAG outputs the hostname in each step. Check the logs to confirm different workers executed the DAG:

```bash
# Get execution logs from the UI or via CLI
kubectl exec -n dagu-dev $SERVER_POD -- dagu status test-distributed
```

## Configuration

### Scaling Workers

```bash
# Scale to 5 workers
kubectl scale deployment dagu-worker -n dagu-dev --replicas=5

# Verify
kubectl get pods -n dagu-dev -l component=worker
```

### Worker Labels

Workers are configured with labels for capability-based task matching. Edit `worker-deployment.yaml` to customize:

```yaml
args:
  - dagu
  - worker
  - --worker.labels
  - environment=dev,region=local,cluster=k8s,gpu=false
  - --worker.max-active-runs
  - "50"
```

DAGs can specify required worker labels in their YAML:

```yaml
queue:
  enabled: true
  labels:
    - environment=dev
    - region=local
```

### Environment Variables

Modify `configmap.yaml` to adjust configuration:

- `DAGU_COORDINATOR_HOST`: Bind address for coordinator gRPC server (set to `0.0.0.0` for distributed mode)
- `DAGU_COORDINATOR_ADVERTISE`: Address the coordinator advertises to other server-side components
- `DAGU_COORDINATOR_PORT`: Coordinator gRPC port (default: 50055)
- Worker deployments pass `--worker.coordinators=dagu-server:50055` so workers connect to the coordinator service directly
- `DAGU_COORDINATOR_REQUIRE_TOKEN`: Refuse callers without a credential
- `DAGU_TZ`: Timezone

**Important**: For distributed execution to work:
- `DAGU_COORDINATOR_HOST` must be set to `0.0.0.0` (not `127.0.0.1`)
- Workers must set `--worker.coordinators` or `DAGU_WORKER_COORDINATORS` to the coordinator service address

After modifying:
```bash
kubectl apply -f deploy/k8s/configmap.yaml
kubectl rollout restart deployment -n dagu-dev
```

### Using Specific Version

To pin to a specific version instead of `latest`:

```bash
# Update both deployments
export DAGU_VERSION=2.31.1 # 2.28.0 or later, for the worker invite. Image tags do not include a leading "v"
kubectl set image deployment/dagu-server -n dagu-dev dagu=ghcr.io/dagucloud/dagu:${DAGU_VERSION}
kubectl set image deployment/dagu-worker -n dagu-dev dagu=ghcr.io/dagucloud/dagu:${DAGU_VERSION}
```

## Troubleshooting

### Pods Not Starting

```bash
# Check pod events
kubectl describe pod -n dagu-dev -l app=dagu

# Check if pods are pulling image
kubectl get pods -n dagu-dev -w

# If using local image, ensure it's loaded into cluster
kind load docker-image dagu:local --name dagu-test
# OR
k3d image import dagu:local --cluster dagu-test
```

### Workers Not Connecting

```bash
# Check worker logs for connection errors
kubectl logs -n dagu-dev -l component=worker

# Verify service DNS resolution
kubectl exec -n dagu-dev $SERVER_POD -- nslookup dagu-server

# Check coordinator is listening
kubectl exec -n dagu-dev $SERVER_POD -- netstat -tlnp | grep 50055
```

### PVC Not Binding

```bash
# Check PVC status
kubectl get pvc -n dagu-dev

# Check available storage classes
kubectl get storageclass

# For minikube, enable default storage provisioner
minikube addons enable default-storageclass
minikube addons enable storage-provisioner
```

### Cannot Access Web UI

```bash
# For Docker Desktop
curl http://localhost:30080/health

# Port forward as fallback
kubectl port-forward -n dagu-dev service/dagu-server 8080:8080

# Check service
kubectl get svc -n dagu-dev
```

## Cleanup

```bash
# Delete all resources
kubectl delete -f deploy/k8s/

# Or delete namespace (removes everything)
kubectl delete namespace dagu-dev

# For kind/k3d, delete the entire cluster
kind delete cluster --name dagu-test
# OR
k3d cluster delete dagu-test
```

## Advanced: Using Your Own Certificates

The workers already connect over TLS, with certificates that Dagu issues. To use your own instead:

1. Issue a certificate for the name `dagu-server` that allows server and client authentication, from a CA that signs for Dagu only (see Dagu docs)
2. Create the secret:
   ```bash
   kubectl create secret generic dagu-tls -n dagu-dev \
     --from-file=tls.crt=path/to/cert.pem \
     --from-file=tls.key=path/to/key.pem \
     --from-file=ca.crt=path/to/ca.pem
   ```
3. Update configmap:
   ```yaml
   DAGU_PEER_INSECURE: "false"
   DAGU_PEER_CERT_FILE: "/etc/tls/tls.crt"
   DAGU_PEER_KEY_FILE: "/etc/tls/tls.key"
   DAGU_PEER_CLIENT_CA_FILE: "/etc/tls/ca.crt"
   ```
4. Mount the secret at `/etc/tls` in both deployments, and remove `DAGU_WORKER_INVITE` from `worker-deployment.yaml`. A certificate from this CA is now the workers' credential, and Dagu refuses an invite beside it.

## Next Steps

- Add more worker replicas for load testing
- Configure worker labels for selective execution
- Set up persistent storage for production
- Enable OpenTelemetry tracing (see `deploy/docker/compose.prod.yaml` for reference)
- Configure Prometheus metrics collection
