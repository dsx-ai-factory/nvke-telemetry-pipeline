# Node collector

The node Collector (`daemonset`) runs on every node. It collects the node's logs
and metrics and forwards OTLP that workloads send to it.

## OTLP endpoint

The node Collector accepts OTLP logs, metrics, and traces at
`nktp-daemonset-collector:4317` over gRPC and `http://nktp-daemonset-collector:4318`
over HTTP. The Service routes traffic only to the Collector on the sender's node.
If no local Collector is ready, traffic fails rather than reaching another node.
The Collector sets `k8s.node.name` and forwards each signal to its corresponding
gateway. Qualify the Service name with the NKTP namespace when
sending from another namespace.

## Pod logs and metrics

The DaemonSet reads pod logs from `/var/log/pods` and sends them to the logs
gateway. To change the files it reads or skips, or to parse records further,
set `include`, `exclude`, or `operators` under
`daemonset.otelcol.config.receivers.blueprint/pod_logs`.

A dedicated Target Allocator assigns monitored metric endpoints only
to collectors on the same node. Metrics go to
`dns:///nktp-gateway-metrics-collector-headless:4317` over OTLP/gRPC, which requires the metrics gateway.
Per-process host metrics are not collected by default. Node exporter provides
host metrics, and the kubelet cAdvisor scrape provides per-container resource
use. See [Enable host process metrics](../guides/enable_host_process_metrics.md)
to enable the `host_metrics` process scraper.

Each DaemonSet collector also scrapes the kubelet `/metrics`, `/metrics/cadvisor`,
and `/metrics/probes` endpoints on its own node. See
[Configure kubelet metrics](../guides/configure_kubelet_metrics.md) to change these scrapes, verify
kubelet certificates, or run NKTP alongside kube-prometheus-stack.

## Journal

The DaemonSet also collects systemd journal entries at info priority and above
and forwards them to the logs gateway. Nodes must provide `/usr/bin/journalctl`
and `/etc/machine-id`, with journals in `/var/log/journal`. The Collector uses
selective read-only host mounts and
the `SYS_CHROOT` capability to run the host executable. The `/lib64` host volume
is also mounted at `/hostfs/usr/lib64` for Red Hat library paths. Collection
starts from the saved cursor after a restart, or new entries when no cursor
exists. Read positions are stored in `/var/lib/nktp/log-checkpoints` on the node.
See [Configure node log checkpoints](../guides/configure_daemonset_log_checkpoints.md)
for storage requirements and the memory-only alternative.

Override `root_path`, `journalctl_path`, and `directory` under
`daemonset.otelcol.config.receivers.blueprint/host_logs.sources.journald`
for a different host layout.
Update `daemonset.kubernetes.volumes` and `volumeMounts` to match, retaining
the other mounts when replacing either list. For runtime journals, add a
`/run/log/journal` host volume mounted at `/hostfs/run/log/journal` and set the
receiver directory to `/run/log/journal`.

See [Log classification](#log-classification) for the default audit and
control plane log sources.

## Log classification

NKTP classifies logs by source using the `nvidia.telemetry.class` resource
attribute. All records from a classified source receive the same class,
regardless of their content. The class is forwarded to the logs gateway for
use in routing rules.

| Source | Classification | `service.name` | Recognition |
| --- | --- | --- | --- |
| sudo and SSH journal entries | `system.auth` | `journald` | Journal producer identifier is `sudo` or `sshd`. |
| Linux authentication files | `system.auth` | `auth` | All records from `/var/log/auth.log` or `/var/log/secure`. |
| Linux auditd | `system.audit` | `auditd` | All records from `/var/log/audit/audit.log`, including authentication records. |
| Kubernetes control plane logs | `k8s.control_plane` | Not set by NKTP | Pods in `kube-system` with matching pod-name prefixes and container names for `kube-apiserver`, `kube-controller-manager`, `kube-scheduler`, or `etcd`. |
| Kubernetes API audit logs | `k8s.api.audit` | `kube-apiserver` | Records from `/var/log/kubernetes/audit/audit.log`. API audit logging must be enabled on the API server. |

Other locally collected logs remain unclassified. All journal records use
`journald` as `service.name`. Shared authentication files use `auth`. Service
names reach the logs gateway alongside the classification.

To read the authentication, auditd, or API audit files from other paths, such
as the API server's `audit-log-path`, set `include` for the `auth`, `auditd`, or
`kube-api-audit` source under
`daemonset.otelcol.config.receivers.blueprint/host_logs.sources`. Set a source
to `null` to stop reading it.

## Self-telemetry

The collector's own metrics, logs and traces go through its
[sidecar](../architecture/self_telemetry.md) to watchdog.
Target Allocator telemetry is sent to watchdog.
Each collector also reads Target Allocator stdout and stderr logs and Operator
manager container logs on its node in the release namespace, and sends them to
watchdog through `logs/nktp`.

## Configuration

Use `daemonset.otelcol.config` for Collector configuration and
`daemonset.kubernetes` for Kubernetes workload configuration. The pod-log mount
is read-only, but host file permissions require the collector to run as root.
File offsets and journal cursors persist across restarts through a dedicated
writable host mount. See
[Configure node log checkpoints](../guides/configure_daemonset_log_checkpoints.md)
to customize the host directory or keep read positions in memory.
Retain `GOMEMLIMIT` and `GOGC` when replacing its environment list.
The chart adds `NODE_NAME`, `POD_NAMESPACE`, and `OTEL_K8S_NODE_IP` if the list
omits them.

The node Collector inherits `priorityClass.name` (default
`nktp-telemetry-critical` at `1000000000`, below system-critical Pods), including
its sidecar but not its Target Allocator. Use an existing class with
`priorityClass.create: false`, or override
`daemonset.kubernetes.priorityClassName` (`""` opts out); set
`priorityClass.preemptionPolicy: Never` to disable preemption.

## Kubernetes metadata

By default, the node Collector's `k8s_attributes` processor enriches pod logs
and OTLP logs, metrics, and traces with Kubernetes resource attributes. It
watches pods on its own node using `NODE_NAME` and shares that watch across
pipelines. It uses `k8s.pod.uid` when present, including the UID extracted from
the log file path. For OTLP without a UID, it uses the connection's source IP
when it matches a local pod.

Enrichment adds namespace, pod, and workload names when available. The
processor derives Deployment and CronJob names from ReplicaSet and Job names.
It also adds container name, ID, image name, and `container.image.tags` when it
can identify the container. For OTLP from a multi-container pod, send
`k8s.container.name` or `container.id` to identify the container. Existing
resource attributes are preserved by the processor.

If you applied the former logs-only enrichment example, remove its processor
and pipeline overrides to inherit these defaults. After upgrading, you can
remove the old enrichment ClusterRole and ClusterRoleBinding you applied
manually. Keep any custom service account still referenced by the Collector.

### Upgrading with metrics pipeline overrides

Under `daemonset.otelcol.config.service.pipelines`, `metrics` handles Prometheus
and kubelet scrapes, and `metrics/otlp` handles OTLP metrics. On upgrade, review
any overrides to the old `metrics` pipeline.

- If `metrics.receivers` includes `otlp` alongside scrape receivers, remove
  `otlp` from that list to avoid forwarding OTLP metrics twice. The default
  scrape list includes `blueprint/kubelet_metrics`.
- If your old `metrics.receivers` was `[otlp]`, replace the entire `metrics`
  override with `metrics: null`. This keeps OTLP metrics on `metrics/otlp` and
  leaves Prometheus and kubelet scrapes disabled. An empty `receivers` list
  prevents the Collector from starting.
- Keep scrape-specific settings under `metrics`. Copy the processors and
  exporters you intend for OTLP metrics to `metrics/otlp`. Helm replaces whole
  lists, so include `k8s_attributes` in the OTLP processor list if you want
  enrichment. The default OTLP exporter list uses `blueprint/otlp_gateway`.
- If you previously kept OTLP metrics local, set `metrics/otlp.exporters` to
  your local exporters. If you want to disable the OTLP metrics pipeline
  entirely, set `metrics/otlp: null` and omit `otlp` from `metrics.receivers`.

## Kubernetes API access

The node Collector's service account can `get`, `list`, and `watch` pods for
enrichment. The RBAC grant is cluster-wide, and the processor filters its pod
watch to the local node. The default extraction uses pod metadata only. If you
configure additional extraction, apply any extra grants it requires. See the
[`k8s_attributes` processor README](https://github.com/open-telemetry/opentelemetry-collector-contrib/blob/v0.166.0/processor/k8sattributesprocessor/README.md).

The same service account can `get` `nodes/metrics` for kubelet scrapes and the
`/metrics` non-resource URL for endpoints that authorize requests through
Kubernetes, such as controller-runtime secure metrics. The `/metrics` grant is
cluster-wide.

To use an existing service account, set `daemonset.kubernetes.serviceAccount`.
Create it in the release namespace before installing or upgrading. The chart's
Collector bindings follow `<component>.kubernetes.serviceAccount`. Target
Allocators use their own separate service accounts, configured with
`<component>.kubernetes.targetAllocator.serviceAccount`.

| Collector | Default service account | Chart bindings that follow `kubernetes.serviceAccount` |
| --- | --- | --- |
| `daemonset` | `nktp-daemonset-collector` | `get` on `nodes/metrics` and the `/metrics` non-resource URL, plus pod `get/list/watch` |
| `large_target_metrics` | `nktp-large-target-metrics-collector` | `get` on the `/metrics` non-resource URL |
| `cluster_events` | `nktp-cluster-events-collector` | Events `get/list/watch`, and `get/update` on the election Lease |
| `watchdog` | `nktp-watchdog-collector` | `get` on the Operator's `/metrics`, rendered only when the bundled Operator is enabled with `clusterRole.create` and `manager.metrics.secure` (the defaults) |
| `gateway_logs`, `gateway_metrics`, `gateway_traces` | `nktp-gateway-<signal>-collector` | None |

## Target Allocator

Configure each allocator through `<component>.kubernetes.targetAllocator`.
Its resource budget and security contexts are independent of the Collector's.
Allocators run as non-root with a read-only root filesystem, no privilege
escalation, dropped capabilities, and `RuntimeDefault` seccomp. Size resource
requests and limits for discovered objects and targets.

Setting `daemonset.kubernetes.targetAllocator.enabled` to `false` will cause Helm
rendering to fail.

Monitoring CRs labeled `nktp.nvidia.io/large-target: "true"` are excluded.
Its scrape classes keep only targets that have a node; the
[nodeless metrics pool](nodeless_metrics.md) scrapes the rest.

The Target Allocator defaults `prometheusCR.denyFSAccessThroughSMs` to `false`
for compatibility with existing ServiceMonitors and PodMonitors that reference
local bearer-token or TLS files. Referenced files must exist in each scraping
Collector container. Prefer Secret or CA ConfigMap references when authoring
monitors. Before enabling `denyFSAccessThroughSMs`, ensure that none of the
allocator's selected monitors reference files in the Collector container. See
[Restrict monitor file access](../guides/restrict_monitor_file_access.md).

### Monitor credentials

The node allocator supports namespace grants alongside the optional cluster-wide
grant. To configure namespace-scoped access, keep
`targetAllocatorClusterSecretAccess: false` and list the namespaces containing monitors and their referenced objects:

```yaml
daemonset:
  rbac:
    create: true
  kubernetes:
    targetAllocator:
      prometheusCR:
        secretNamespaces: [metrics-monitors]
```

`daemonset.rbac.create` defaults to `true`. Helm creates a Role and RoleBinding
in each listed namespace granting Secrets `get/list/watch` and ConfigMaps `get`
to the allocator's ServiceAccount in the release namespace. The binding honors
`daemonset.kubernetes.targetAllocator.serviceAccount`. Omitted, empty, or null
namespace lists create no grants. Set `daemonset.rbac.create: false` to disable
these namespace grants.

Set `targetAllocatorClusterSecretAccess: true` to grant all monitor-watching
allocators cluster-wide credential access instead. Redundant node namespace grants are
then skipped, independently of `daemonset.rbac.create`.

Both grants allow reading all Secrets in their scope, including contents not
referenced by monitors. The node namespace option grants no access to the
nodeless allocator, which selects the same monitors by default. See
[Configure Secret access](../guides/configure_secret_access.md) for RBAC scope
and watch behavior.
