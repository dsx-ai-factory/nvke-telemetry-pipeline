# Configure monitor credential access

Target Allocators read Secrets and CA ConfigMaps from the namespace of the
monitor that references them. To use namespace-scoped access, grant RBAC and
list the namespaces each allocator should watch in NKTP's Helm values.
[Cluster-wide access](#grant-cluster-wide-credential-access) is also available.

The examples assume NKTP runs in `nktp`. Adjust the release namespace and any
overridden allocator ServiceAccount names to match your installation.

## Configure namespace-scoped Secret access

### Create the monitored namespace and credentials

Use an explicit kubeconfig for your cluster. Run these commands from the
directory containing your manifests, editing the assignments first:

```bash
KUBECONFIG_FILE=/path/to/cluster.kubeconfig
MONITOR_NAMESPACE=monitored-namespace

kubectl --kubeconfig "$KUBECONFIG_FILE" create namespace "$MONITOR_NAMESPACE"
```

Replace `monitored-namespace` throughout the YAML examples with your chosen
namespace. Create a Secret named `scrape-credentials` with a `token` key that
authenticates to your metrics endpoint.

### Grant the allocators access

Choose how to manage the node allocator's RBAC before applying the Helm values.

- **Chart-managed:** Use `daemonset.rbac.create: true` as shown below. Helm
  creates a Role and RoleBinding for the node allocator in each namespace on
  its watch list. The Helm identity needs permission to create these grants.
- **Externally managed:** Use `daemonset.rbac.create: false` and add the node
  allocator's ServiceAccount to the RoleBinding below. When migrating from
  chart-managed grants, follow
  [Switch to external monitor RBAC](#switch-to-external-monitor-rbac).

Supply the following Role and RoleBinding for the nodeless and large-target
allocators as needed. Ordinary monitors need the node and nodeless allocators.
Monitors labeled `nktp.nvidia.io/large-target: "true"` use the large-target pool.
Remove subjects for allocators that don't need access. Allocator accounts live
in the NKTP release namespace. Save the Role and RoleBinding below as
`namespace-credential-access.yaml`.

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: monitor-credentials
  namespace: monitored-namespace
rules:
  - apiGroups: [""]
    resources: [secrets]
    verbs: [get, list, watch]
  - apiGroups: [""]
    resources: [configmaps]
    verbs: [get]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: monitor-credentials
  namespace: monitored-namespace
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: monitor-credentials
subjects:
  - kind: ServiceAccount
    name: nktp-nodeless-metrics-targetallocator
    namespace: nktp
  - kind: ServiceAccount
    name: nktp-large-target-metrics-targetallocator
    namespace: nktp
```

Apply the manifest after creating the namespace:

```bash
kubectl --kubeconfig "$KUBECONFIG_FILE" apply -f namespace-credential-access.yaml
```

The grant covers **all Secrets and ConfigMaps in the namespace**. Secret
`list/watch` covers the entire namespace. You can restrict ConfigMap `get` to
specific names with `resourceNames`.

By default, monitors can also reference files mounted in Collector containers,
including Collector credentials. Monitor authors therefore need trust beyond
the monitored namespace. See [Restrict monitor file access](restrict_monitor_file_access.md)
for `denyFSAccessThroughSMs` and the monitor migration required before enabling it.

### Configure Secret watching

Apply these values through your normal Helm install or upgrade after creating
the namespace and any external RBAC. List only the namespaces each allocator
needs to watch.

Before disabling existing cluster-wide access, follow
[Disable cluster-wide access](#disable-cluster-wide-access) to retain access in
every required namespace.

```yaml
targetAllocatorClusterSecretAccess: false
daemonset:
  rbac:
    create: true
  kubernetes:
    targetAllocator:
      prometheusCR:
        secretNamespaces: [monitored-namespace]
nodeless_metrics:
  kubernetes:
    targetAllocator:
      prometheusCR:
        secretNamespaces: [monitored-namespace]
large_target_metrics:
  kubernetes:
    targetAllocator:
      prometheusCR:
        secretNamespaces: [monitored-namespace]
```

With cluster-wide access disabled, an empty or omitted list watches only
the release namespace. An explicit list replaces that default. Keep existing
entries and include the release namespace with its required RBAC if you still
need to watch it. Watch lists do not affect monitor discovery.

### Deploy your ServiceMonitor or PodMonitor

Choose the monitor matching your application's discovery model. These examples
assume your workload's Pods carry `app: my-app`, expose a container port named
`metrics`, and serve `/metrics` using bearer-token authentication. Adapt the
path and TLS configuration to your endpoint. The endpoint must serve HTTPS
with a certificate whose DNS names include the configured `serverName`.
Create a `metrics-ca` ConfigMap in the monitored namespace with the issuing CA
bundle in its `ca.crt` key. The allocator reads that bundle for the Collector
to validate the endpoint certificate.

For a ServiceMonitor, your Service must also carry `app: my-app` and expose a
Service port named `metrics`. Save this as `monitor.yaml`:

```yaml
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: my-app
  namespace: monitored-namespace
spec:
  selector:
    matchLabels:
      app: my-app
  endpoints:
    - port: metrics
      scheme: https
      tlsConfig:
        ca:
          configMap:
            name: metrics-ca
            key: ca.crt
        serverName: my-app.monitored-namespace.svc
        insecureSkipVerify: false
      path: /metrics
      interval: 30s
      authorization:
        type: Bearer
        credentials:
          name: scrape-credentials
          key: token
```

To discover Pods directly, use this PodMonitor instead. Its `port` refers to the
named container port, so no Service is required:

```yaml
apiVersion: monitoring.coreos.com/v1
kind: PodMonitor
metadata:
  name: my-app
  namespace: monitored-namespace
spec:
  selector:
    matchLabels:
      app: my-app
  podMetricsEndpoints:
    - port: metrics
      scheme: https
      tlsConfig:
        ca:
          configMap:
            name: metrics-ca
            key: ca.crt
        serverName: my-app.monitored-namespace.svc
        insecureSkipVerify: false
      path: /metrics
      interval: 30s
      authorization:
        type: Bearer
        credentials:
          name: scrape-credentials
          key: token
```

Apply one monitor to avoid scraping the same endpoint twice:

```bash
kubectl --kubeconfig "$KUBECONFIG_FILE" apply -f monitor.yaml
kubectl --kubeconfig "$KUBECONFIG_FILE" -n "$MONITOR_NAMESPACE" get servicemonitors,podmonitors
```

Ensure your monitor and namespace labels match the platform's discovery
selectors. The monitor's `spec.selector` chooses your application's Service or
Pods; it does not select which allocator discovers the monitor.

Confirm your application's metrics arrive in the configured backend.

### Rotate credentials under the same Secret name

Keep the monitor reference pointing to `scrape-credentials` and the `token` key.
Use your credential management process to update that Secret's contents; do not
mark the Secret immutable if you intend to rotate it in place.

1. Configure the metrics endpoint to accept the replacement credential. Retain
   the old credential during the transition if the endpoint supports overlap.
2. Update the `token` key of `scrape-credentials` in the monitored namespace.
3. Allow the allocator's Secret watch to process the update, then restart the
   Collector pools that scrape the affected monitor using the commands below.
4. Confirm that all affected scrapers use the replacement credential, then revoke
   the old credential.

The bundled Collector can retain the old credential after a Secret-only update,
even after the allocator has refreshed its scrape configuration. Use the rollout
restart below until NKTP ships a Collector with the fix. Each restarting
Collector briefly interrupts scraping. The bug is tracked in
[OpenTelemetry Collector issue #53574](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/53574).

For ordinary monitors, restart the node and nodeless Collector pools. Edit the
release namespace if needed:

```bash
NKTP_NAMESPACE=nktp

kubectl --kubeconfig "$KUBECONFIG_FILE" -n "$NKTP_NAMESPACE" \
  rollout restart daemonset/nktp-daemonset-collector statefulset/nktp-nodeless-metrics-collector
kubectl --kubeconfig "$KUBECONFIG_FILE" -n "$NKTP_NAMESPACE" \
  rollout status daemonset/nktp-daemonset-collector --timeout=5m
kubectl --kubeconfig "$KUBECONFIG_FILE" -n "$NKTP_NAMESPACE" \
  rollout status statefulset/nktp-nodeless-metrics-collector --timeout=5m
```

For monitors labeled `nktp.nvidia.io/large-target: "true"`, restart the large-target
pool instead:

```bash
kubectl --kubeconfig "$KUBECONFIG_FILE" -n "$NKTP_NAMESPACE" \
  rollout restart statefulset/nktp-large-target-metrics-collector
kubectl --kubeconfig "$KUBECONFIG_FILE" -n "$NKTP_NAMESPACE" \
  rollout status statefulset/nktp-large-target-metrics-collector --timeout=5m
```

## Grant cluster-wide credential access

From the repository root, add this to your Helm values file and apply it through
your normal install or upgrade process:

```yaml
targetAllocatorClusterSecretAccess: true
```

The chart creates a ClusterRole and ClusterRoleBinding granting:

- Secrets: `get`, `list`, and `watch` across all namespaces.
- ConfigMaps: `get` across all namespaces, for CA references.

The grant covers the node, nodeless, and large-target allocators with monitor
discovery enabled. The NKTP watchdog does not discover monitors and is excluded.
The grant includes objects that no monitor references. The chart watches all
namespaces by default in this mode (`secretNamespaces: [""]`).
An explicit nonempty list narrows the watch. The RBAC grant stays cluster-wide.

Enabling cluster-wide access replaces the node namespace grants with the shared
cluster grant. Explicit native `secretNamespaces` lists are retained.

### Disable cluster-wide access

Turning cluster access off restores node namespace grants when
`daemonset.rbac.create` is `true` and the node list is nonempty, but removes the
chart's credential grant for the large-target and nodeless allocators. Review
their credential needs before making that change, then verify scrape health and
allocator logs afterwards.

With cluster-wide access enabled, omitted or empty `secretNamespaces` lists
watch all namespaces. Disabling cluster access changes those lists to watch
only the release namespace and creates no node namespace grants for them.
Before disabling it, list every namespace whose Secrets must remain accessible,
set each allocator's `secretNamespaces` to its required namespaces, and provide
RBAC in each. With `daemonset.rbac.create: true`, Helm creates the node allocator's
grants for the named namespaces; the other allocators need separate grants.

If your values explicitly set the node allocator's
`daemonset.kubernetes.targetAllocator.prometheusCR.secretNamespaces` to `[""]`
(or include an empty-string entry), replace that entry with the intended named
namespaces before disabling cluster access while `daemonset.rbac.create` is
`true`. The empty string means all namespaces to the upstream watcher, but is
not a valid namespace for a Role, so otherwise Helm rendering fails. Ensure
that all allocators which need credentials have the required permissions before
disabling the cluster grant; node namespace grants do not cover the other pools.
This applies to explicit entries in your values, not the all-namespace watch
default generated by the chart when cluster access is enabled.

## Switch to external monitor RBAC

Changing `daemonset.rbac.create` from `true` to `false` removes Helm-managed
node allocator credential Roles and RoleBindings. Before changing it:

1. Identify every namespace whose Secret access must be retained, including
   existing watched namespaces and any new ones.
2. Create external Roles and RoleBindings in each namespace for the allocators
   that need access. Use names different from Helm-managed objects and grant
   Secrets `get/list/watch` and ConfigMaps `get`.
3. Check the external Role rules and RoleBinding subjects, then upgrade with
   `daemonset.rbac.create: false`. Retaining a namespace in `secretNamespaces`
   does not preserve its Helm-managed RBAC.

When replacing an omitted or empty Secret watch list with an explicit list,
include the release namespace and its RBAC if you need to retain its default
watch. Verify credentialed scraping and rotation after the upgrade.

## Apply and verify

Use an explicit kubeconfig for the intended cluster and edit the assignments
below. Apply your chosen access configuration before running these checks.

```bash
KUBECONFIG_FILE=/path/to/cluster.kubeconfig
MONITOR_NAMESPACE=monitored-namespace
ALLOCATOR_ACCOUNT=system:serviceaccount:nktp:nktp-daemonset-targetallocator

for verb in get list watch; do
  kubectl --kubeconfig "$KUBECONFIG_FILE" auth can-i "$verb" secrets \
    --namespace "$MONITOR_NAMESPACE" --as "$ALLOCATOR_ACCOUNT"
done
kubectl --kubeconfig "$KUBECONFIG_FILE" auth can-i get configmaps \
  --namespace "$MONITOR_NAMESPACE" --as "$ALLOCATOR_ACCOUNT"
kubectl --kubeconfig "$KUBECONFIG_FILE" auth can-i list secrets \
  --all-namespaces --as "$ALLOCATOR_ACCOUNT"
```

The namespace checks should return `yes`. The all-namespace check should return
`no` for namespace-scoped access and `yes` for cluster-wide access. Repeat for each
participating allocator and check that namespace-scoped accounts cannot read
Secrets in an unrelated namespace. Impersonation checks require permission to
impersonate the ServiceAccount.

If namespace-scoped access unexpectedly permits cluster-wide reads, check for
other Roles or ClusterRoles granting broader access to the allocator accounts.

## Troubleshoot Secret watch authorization errors

With monitor discovery enabled, the allocator lists and watches Secret metadata
even if no monitor references a Secret. A missing grant in a watched namespace
can produce an error like this:

```text
secrets is forbidden: User "system:serviceaccount:nktp:nktp-daemonset-targetallocator" cannot list resource "secrets" in API group "" in the namespace "nktp"
```

Check the affected allocator's `secretNamespaces` and RBAC in each watched
namespace.

When upgrading from a version without `targetAllocatorClusterSecretAccess`, see
[Upgrade NKTP](../upgrading.md#cluster-wide-secret-access-is-opt-in).
