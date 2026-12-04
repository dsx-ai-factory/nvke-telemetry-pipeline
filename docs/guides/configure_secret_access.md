# Configure monitor credential access

Target Allocators read credentials referenced by ServiceMonitors, PodMonitors,
Probes, and ScrapeConfigs. Secret and ConfigMap references resolve in the
monitor's namespace. The allocator needs both permission to read the objects
and a Secret watch covering that namespace to refresh Secret credentials when
they change.

Use an explicit namespace list to keep Secret access scoped and rotate
credentials under the same Secret name. Cluster-wide access is an alternative
when maintaining a namespace list is not appropriate.

The examples assume NKTP runs in namespace `nktp`. Replace namespaces and
allocator ServiceAccount names if your installation overrides them through
`<component>.kubernetes.targetAllocator.serviceAccount`.

## Configure namespace-scoped Secret access

The platform configures which namespaces each allocator watches. Namespace
owners can either supply their own Role and RoleBinding or use chart-managed
RBAC where supported. Owning the RBAC does not eliminate the watch-list
requirement: adding a new monitored namespace requires an NKTP configuration
update.

Create the namespace and its RBAC first, configure the namespace watch, then
deploy your monitors. Keep Secret names and keys stable when rotating
credentials.

### Create the monitored namespace and credentials

Use an explicit kubeconfig for your cluster. Run these commands from the
directory containing your manifests, editing the assignments first:

```bash
KUBECONFIG_FILE=/path/to/cluster.kubeconfig
MONITOR_NAMESPACE=monitored-namespace

kubectl --kubeconfig "$KUBECONFIG_FILE" create namespace "$MONITOR_NAMESPACE"
```

Replace `monitored-namespace` in every YAML example below with your chosen
`MONITOR_NAMESPACE`, including RoleBindings, watch lists, monitor manifests,
and certificate server names. Setting the shell variable does not substitute
values inside saved YAML files.

Create a Secret named `scrape-credentials` with a `token` key through your usual credential
management process. The token must authenticate to your application's metrics
endpoint. Keep the Secret and monitor in the same namespace; do not put
credential values in the monitor manifest. Create any referenced CA ConfigMaps
in that namespace too.

### Grant the allocators access

With `daemonset.rbac.create: true`, Helm creates the node Target Allocator's
Role and RoleBinding in each namespace listed in its `secretNamespaces`.
The nodeless and large-target allocators need separately supplied namespace RBAC.

Save the following as `namespace-credential-access.yaml`. Remove subjects for
allocators that do not need credentials in this namespace. Ordinary monitors
need both node and nodeless allocator access; monitors labeled
`nktp.nvidia.io/large-target: "true"` need large-target allocator access.
Allocator accounts live in the NKTP release namespace; the Role and RoleBinding
live in the monitored namespace.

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

Applying this manifest requires permission to create Roles and RoleBindings
and delegate the listed permissions in the monitored namespace.

The grant permits reading **all Secrets and ConfigMaps in the namespace**.
ConfigMap access supports CA references. Monitor selectors do not restrict the
RBAC grant, and monitor authors should be trusted with credentials in that
namespace. Secret `get` resolves credential contents, `list` initializes the
watch, and `watch` receives changes. Secret `resourceNames` restrictions do not
work with the allocator's unfiltered namespace list/watch requests. ConfigMap
`get` can be restricted to known object names separately.

By default, monitors can also reference files mounted in Collector containers,
including Collector credentials. Monitor authors therefore need trust beyond
the monitored namespace. See [Restrict monitor file access](restrict_monitor_file_access.md)
for `denyFSAccessThroughSMs` and the monitor migration required before enabling it.

### Configure Secret watching

Apply the following values through your normal NKTP install
or upgrade process after the namespace RBAC is ready. Configure every allocator
that selects monitors in that namespace. Helm creates the node allocator's
namespace RBAC; the manifest above grants access to the other allocators.

Creating the node namespace RBAC requires Helm's Kubernetes identity to have
permission to create and bind those Roles. If RBAC is externally managed, keep
`daemonset.rbac.create: false` and add the node allocator's ServiceAccount to
the external RoleBinding instead.

Before disabling existing cluster-wide access, follow
[Cluster-wide Secret access is opt-in](../upgrading.md#cluster-wide-secret-access-is-opt-in)
to retain access in every required namespace.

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

Retain existing entries when adding a namespace. Remove a namespace from an
allocator's list if it does not need to read credentials there. Monitor
selection and credential access are separate: these lists do not change which
monitors or targets an allocator discovers.

With `targetAllocatorClusterSecretAccess: false`, an omitted or empty list
watches only the NKTP release namespace. With cluster-wide access enabled, the
chart renders an omitted or empty list as `[""]` to watch all namespaces.
An explicit list replaces that default: include `nktp` and grant access there
if its Secrets must still be watched, for example
`secretNamespaces: [nktp, monitored-namespace]`.
Retain the namespaces and RBAC needed by each allocator. Adding a RoleBinding
or monitor does not add its namespace to the watch list.

After applying the values, wait for the affected allocators to become ready.
If their logs show Secret authorization errors, check the RoleBinding subjects
and namespace permissions. If access was missing at startup, restart the affected
allocator after correcting RBAC.

Use `secretNamespaces: [""]` only with the cluster-wide access option below.

### Choose who manages namespace RBAC

Both ownership models require the watch configuration above:

| Ownership | Configuration |
| --- | --- |
| Chart-managed | With cluster-wide access disabled, `daemonset.rbac.create: true` creates namespace Roles and RoleBindings from the node allocator's `secretNamespaces` list. The nodeless and large-target allocators still need separately supplied namespace RBAC. |
| Externally managed | With cluster-wide access disabled, `daemonset.rbac.create: false` disables node chart-managed credential Roles. Add the node allocator's ServiceAccount to the RoleBinding above to supply access for all participating allocators. For an existing installation, follow [Switch to external monitor RBAC](../upgrading.md#switch-to-external-monitor-rbac) before disabling chart-managed grants. |

Chart-managed and externally managed objects should use distinct names so two
owners do not manage the same Role or RoleBinding.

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

The bundled Collector can retain the old credential after a Secret-only update.
A Collector rollout restart reloads the allocator's scrape configuration without
changing the monitor or Secret name. Restart the scraping Collectors; restarting
only the Target Allocator is insufficient. Scraping is briefly interrupted on
each restarting Collector.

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

The grant applies to the node, large-target, and nodeless Target Allocators with
monitor discovery enabled. It excludes the NKTP watchdog, which does not discover
monitors. Existing `<component>.kubernetes.targetAllocator.serviceAccount`
overrides are honored, including externally provided accounts. Collector
ServiceAccounts receive no additional permissions.

This authorizes reading every Secret's contents, including Secrets not referenced
by monitors. The allocator's use of a metadata informer does not restrict the
RBAC grant to metadata. Monitor labels and namespace selectors do not narrow it.
Enable the switch only when this access matches the cluster's operating model.

The chart defaults these allocators' Secret watches to all namespaces using the
upstream `secretNamespaces: [""]` convention. An explicit nonempty native
`<component>.kubernetes.targetAllocator.prometheusCR.secretNamespaces` list is
preserved and can narrow the watch, but the RBAC grant remains cluster-wide.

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

When Prometheus monitor discovery is enabled, the OpenTelemetry Target Allocator
starts a built-in Secret metadata informer: a Kubernetes client that lists
Secrets and watches for changes. It starts this informer even when no selected
monitor references a Secret.

These requests fetch Secret metadata rather than credential values, but they
still access the Kubernetes Secrets API and require Secrets `list/watch`
authorization. Without an explicit `prometheusCR.secretNamespaces` list, the
informer watches the NKTP release namespace. If its ServiceAccount lacks access
there, a denied list request produces an error of this form (example names):

```text
secrets is forbidden: User "system:serviceaccount:nktp:nktp-daemonset-targetallocator" cannot list resource "secrets" in API group "" in the namespace "nktp"
```

Check the affected allocator's `secretNamespaces` and RBAC in each watched
namespace.

For changes to an existing installation, see
[Upgrade NKTP](../upgrading.md#cluster-wide-secret-access-is-opt-in).
