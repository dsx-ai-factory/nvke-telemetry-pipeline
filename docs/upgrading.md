# Upgrade NKTP

<!-- Add new notes under "Unreleased changes". -->

Sections are newest first. Start at the section for your current version and
work up to your target version, updating your values file as you go. Where a
newer section replaces something an older one mentions, follow the newer one.
Then follow the [chart README's upgrading procedure](../nktp/README.md#upgrading).

If you mirror images, first mirror every image that the target version uses.

When an upgrade changes bundled CRDs, check the
[OpenTelemetry Operator changelog](https://github.com/open-telemetry/opentelemetry-operator/blob/main/CHANGELOG.md)
or [Prometheus Operator changelog](https://github.com/prometheus-operator/prometheus-operator/blob/main/CHANGELOG.md)
for required migrations before applying those CRDs.

## Unreleased changes

These changes are on `main` but not in a stable release yet.

None yet.

## From 0.4.x to 0.5.x

### Namespace label check runs on every upgrade

A Job now checks before every install and upgrade that the release namespace has
the label `pod-security.kubernetes.io/enforce: privileged`, and adds it if it is
missing.

**ACTION REQUIRED:** Before upgrading:

- Remove `namespace.labeling.enabled` from your values and upgrade with
  `--reset-values`. Helm rejects values that contain the setting, including
  values stored with the release.
- If the label has a different value, change it. The Job no longer replaces it,
  and the upgrade fails.
- Make sure that Helm can create the Job and its RBAC, and that the cluster can
  pull its image. See
  [Configure namespace labels](guides/configure_namespace_labels.md).

### Blueprints replace default components

| Old component | Blueprint | Name in the Collectors' own metrics |
| --- | --- | --- |
| `file_log` | [`pod_logs`](../blueprints/receivers/pod_logs.yaml) | `file_log/(rcv/pod_logs)` |
| `journald`, `file_log/host-auth`, `file_log/host-audit`, `file_log/kube-api-audit` | [`host_logs`](../blueprints/receivers/host_logs.yaml) | `journald/(rcv/host_logs)`, `file_log/<source>/(rcv/host_logs)` |
| `file_log/operator`, `file_log/targetallocator`, and their transforms | [`nktp_component_logs`](../blueprints/receivers/nktp_component_logs.yaml) | `file_log/(rcv/nktp_component_logs)` |
| `prometheus/kubelet` | [`kubelet_metrics`](../blueprints/receivers/kubelet_metrics.yaml) | `prometheus/(rcv/kubelet_metrics)` |
| `otlp_grpc` exporters to the gateways | [`otlp_gateway`](../blueprints/exporters/otlp_gateway.yaml) | `otlp_grpc/<signal>/(exp/otlp_gateway)` |

**ACTION REQUIRED:** If you override an old component, before upgrading:

- Move the override to the parameters of `blueprint/<name>`, then remove it. A
  leftover override has no effect or fails Collector validation.
- In receiver and exporter lists you replaced, list `blueprint/<name>` instead of
  the old component.
- To keep a setting that the blueprint has no parameter for, keep the old
  component with its complete configuration, and list it instead of the
  blueprint.

The notes below add to or replace these steps for each blueprint. Also update
dashboards and alerts that select the old names in the Collectors' own metrics.

The log blueprints start without saved read positions. On the first start after
upgrading, pod and host logs skip entries that weren't read before it, and
Operator and Target Allocator logs are sent to watchdog again. To keep read
positions in memory, set a log blueprint's `storage` to `null`.

#### Pod logs

- `exclude` is now a map from a name to a path. To stop skipping a default path,
  set its name to `null`.
- `operators` lists only the operators to add after the default ones.

#### Host logs

- Configure each old receiver under the blueprint's `sources`: `journald`,
  `auth`, `auditd`, and `kube-api-audit`. Set the ones you don't use to `null`.
- Every pipeline that lists the blueprint receives all of its sources. To send a
  source to only some pipelines, or to keep an old receiver, set the source to
  `null` and list the old receiver alongside the blueprint.
- If no source is left, remove the blueprint from every receiver list instead.

#### Operator and Target Allocator logs

- The `logs/nktp` pipeline replaces `logs/operator` and `logs/targetallocator`.
  Move overrides of those pipelines to it, without the old transforms.
- To keep custom transform statements, add your own transform processor to
  `logs/nktp`. It sees both kinds of records, so limit each statement, such as
  with `where attributes["service.name"] == "nktp-operator"`.
- To keep the old readers, also keep their transforms and pipelines, and set
  `logs/nktp` to `null`.

#### Exporters to gateways

This applies to the node Collector, the large-target and nodeless metrics pools,
and the cluster events Collector.

- `tls` replaces the whole default mTLS block, so include the certificate and
  key. See
  [Collector connections](components/gateways.md#collector-connections).
- The blueprint redacts data itself, so overrides of `redaction/basic_v1` no
  longer apply to what it sends. Move custom patterns to `blocked_key_patterns`
  and `blocked_values`, and remove the processor from lists you replaced.
- To keep other redaction settings, such as an allowlist, define your own
  redaction processor with its complete configuration and list it in these
  pipelines. Otherwise, data it used to remove is exported.
- To keep your own exporter, such as one with a different endpoint, also keep a
  redaction processor in its pipelines, and set the blueprint's `signals` to the
  signals it still sends. If you override only `endpoint`, telemetry goes to the
  NKTP gateway instead.

### Large scrapes are split by `queue_batch`

The large-target and nodeless metrics pools now split scrapes with the
`queue_batch` processor. The large-target pool used `batch` before.

**ACTION REQUIRED:** Before upgrading:

- In processor lists you replaced for these pools, list `queue_batch` last, and
  remove `batch`.
- Move overrides of `processors.batch` to `processors.queue_batch.batch`, then
  remove them. The Collector rejects the old names: `send_batch_max_size` is now
  `max_size`, and `metadata_keys` is `partition.metadata_keys`.
- Only if you set `timeout` above `0s`, also move it to `flush_timeout`, and
  `send_batch_size` to `min_size`. Otherwise, leave both out.
- If you pin a Collector image older than 0.165.0, update it. Older versions
  don't have `queue_batch`.

### Kubernetes metadata on node Collector telemetry

The node Collector now adds attributes such as `k8s.deployment.name` to pod logs,
metrics, and OTLP telemetry from local pods. Your backend may store more data or
create new series. The Collector can now read pods in the whole cluster, and Helm
must be allowed to grant this.

Check these overrides before upgrading:

- In processor lists you replaced, add `k8s_attributes` after `resource/node` to
  get the metadata.
- If you set `daemonset.kubernetes.args.feature-gates`, add
  `+processor.k8sattributes.ShareProcessorBetweenPipelines`.
- If you used the enrichment example from the 0.4.x documentation, remove its
  overrides now, and its ClusterRole and ClusterRoleBinding after upgrading.

### Dependency inventory for the bundled LGTM backend

When `otel-lgtm.enabled` is `true`, the default, the chart also installs the
`nktp-dependency-inventory` Collector. It can list Deployments, DaemonSets, and
monitoring resources in the whole cluster.

## From 0.3.x to 0.4.x

### Collector image repository

The default Collector image moves from `otel/opentelemetry-collector-k8s` on
Docker Hub to
`ghcr.io/open-telemetry/opentelemetry-collector-releases/opentelemetry-collector-k8s`,
and from 0.164.0 to 0.166.0.

**ACTION REQUIRED:** Before upgrading:

- If you set only `otelcol_image.repository`, also set `otelcol_image.registry`.
  It was empty and now defaults to `ghcr.io`.
- If you use a registry mirror, copy the image to the new path, or set
  `otelcol_image.repository` to your mirror's path.
- If you added components to a Collector configuration, check the upstream
  breaking changes in
  [0.165.0](https://github.com/open-telemetry/opentelemetry-collector-contrib/releases/tag/v0.165.0)
  and [0.166.0](https://github.com/open-telemetry/opentelemetry-collector-contrib/releases/tag/v0.166.0).

### Exporters to gateways use headless Services

The Collectors now export to `nktp-gateway-<signal>-collector-headless`, and
verify gateway certificates against `nktp-gateway-<signal>-collector`.

**ACTION REQUIRED:** If you override the `endpoint` of one of these exporters
and it uses TLS, set its `tls.server_name_override` to the name in your
endpoint's certificate, or to `""` to verify the name in `endpoint`. Otherwise
the connection fails.

### Exporters to watchdog use a blueprint

**ACTION REQUIRED:** `exporters.blueprint/otlp_watchdog` replaces
`exporters.otlp_grpc/watchdog` in the node Collector and `exporters.otlp_grpc` in
the sidecars. Before upgrading, move overrides to the
[blueprint's parameters](../blueprints/exporters/otlp_watchdog.yaml) and remove
them, and list the blueprint in exporter lists you replaced. A leftover override
has no effect or fails Collector validation. To keep a setting that the blueprint
has no parameter for, such as `endpoint`, keep the old exporter with its complete
configuration and list it instead. The Collectors' own metrics now name these
exporters `otlp_grpc/(exp/otlp_watchdog)`.

### kube-state-metrics 2.21.0

**ACTION REQUIRED:** Update dashboards, alerts, and recording rules that use
these labels:

- `kube_pod_init_container_resource_requests` and
  `kube_pod_init_container_resource_limits` no longer have `node`.
- Metrics for admission webhook configurations and admission policies no longer
  have `namespace`.
- `kube_pod_resourceclaim_info` renames `resourceclaim_name` to `resourceclaim`
  and `resourceclaim_template_name` to `resourceclaimtemplate`.

Also check `kube-state-metrics.metricLabelsAllowlist` and
`kube-state-metrics.metricAnnotationsAllowlist`. kube-state-metrics now exits at
startup if an entry is malformed, such as `pods=[app`.

### Cluster-wide Secret access is opt-in

`targetAllocatorClusterSecretAccess` defaults to `false`. To keep the node
allocator's existing namespace grants, leave `daemonset.rbac.create` set to
`true` and keep your namespaces in
`daemonset.kubernetes.targetAllocator.prometheusCR.secretNamespaces`. See
[Configure Secret access](guides/configure_secret_access.md).

### Node Collector access to `/metrics` endpoints

The node Collector can now read `/metrics` endpoints that authorize scrapes
through the Kubernetes API, so targets that rejected it before can return
metrics. Helm must be allowed to grant this access.

## From 0.2.x to 0.3.x

### Helm 4

**ACTION REQUIRED:** Run the upgrade with Helm 4, which NKTP now requires. If you
installed the CRDs with Helm 3, updating them can report field ownership
conflicts. The [README's CRD update procedure](../nktp/README.md#update-crds)
explains how to resolve them.

### OpenTelemetry CRDs

**ACTION REQUIRED:** The `opentelemetrycollectors.opentelemetry.io` and
`instrumentations.opentelemetry.io` CRDs change, and `helm upgrade` doesn't
update them. Follow the
[README's CRD update procedure](../nktp/README.md#update-crds) before upgrading.
See the
[OpenTelemetry Operator v0.162.0 release notes](https://github.com/open-telemetry/opentelemetry-operator/releases/tag/v0.162.0).

### Persistent node log checkpoints

The node Collector now saves its log read positions on each node, so it can
resume after a restart. On the first start after upgrading, it may skip records
that weren't read before it.

**ACTION REQUIRED:** Before upgrading:

- Make sure that the Collector can write to `/var/lib/nktp/log-checkpoints` on
  each node, or
  [configure another directory](guides/configure_daemonset_log_checkpoints.md).
- If you replaced `volumes` or `volumeMounts` under `daemonset.kubernetes`, add
  the `log-checkpoints` entry from the [chart defaults](../nktp/values.yaml).
- If you replaced `daemonset.otelcol.config.service.extensions`, add
  `file_storage/log-checkpoints`.
- For log receivers you added, set `storage: file_storage/log-checkpoints`.
- Keep `daemonset.kubernetes.daemonSetUpdateStrategy.rollingUpdate.maxSurge` at
  `0`, so that two Collectors don't open the same checkpoint files.

To keep read positions in memory instead, merge the values file for
[0.3.x and 0.4.x](https://github.com/dsx-ai-factory/nvke-telemetry-pipeline/blob/nktp/v0.3.0/docs/examples/memory_log_checkpoints.values.yaml)
or [0.5.x and later](examples/memory_log_checkpoints.values.yaml) into yours.
Keep your own entries in the lists it replaces, and don't set `storage` on log
receivers you added.

### Nodeless metrics pool

The chart now installs the `nodeless_metrics` pool, which scrapes targets that
have no node, such as Probes and static ScrapeConfigs. If another collector
already scrapes them, stop one of the two to avoid duplicate series. See
[Nodeless metrics](components/nodeless_metrics.md).

**ACTION REQUIRED:** Before upgrading, repeat these overrides for the new pool:

- Copy changes to the node allocator's monitor selectors and `scrapeClasses` from
  `daemonset.kubernetes.targetAllocator.prometheusCR` to
  `nodeless_metrics.kubernetes.targetAllocator.prometheusCR`.
- If you set `certManager.internalTLS.enabled: false` and supply your own
  certificates, create the Secret `nktp-nodeless-metrics-client-tls`. If you use
  plaintext, copy your volume, mount, and exporter TLS overrides from
  `large_target_metrics`.
- If you configured `mtls` for the Target Allocators, also configure it under
  `nodeless_metrics.kubernetes.targetAllocator`.

### Kubernetes 1.34 for the bundled metrics-server

**ACTION REQUIRED:** If you set `metrics-server.enabled: true` on a cluster older
than Kubernetes 1.34, upgrade Kubernetes first, or disable the bundled
metrics-server and provide the resource metrics API another way.

## From 0.1.x to 0.2.x

### Collector components have new names

The `otlp` exporter is now `otlp_grpc`, and the `filelog` receiver is now
`file_log`. Names after a slash stay the same, so `otlp/logs` is now
`otlp_grpc/logs`. The `otlp` receiver keeps its name.

**ACTION REQUIRED:** Before upgrading:

- Rename the components in your overrides and in the lists you replaced. An
  override under an old name no longer applies. For example, a gateway with your
  backend endpoint under `exporters.otlp` sends to `lgtm:4317` instead.
- Upgrade while the gateway and NKTP watchdog sending queues are almost empty.
  The renamed exporters don't send what the old ones left in their queues, and
  the old queue files use space until you delete them.
- Update dashboards and alerts that select the old names in the Collectors' own
  metrics.
