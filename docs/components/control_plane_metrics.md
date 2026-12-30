# Control-plane metrics

The control-plane metrics Collector (`control_plane_metrics`) scrapes
kube-controller-manager and kube-scheduler on the loopback address of each
control-plane node. It is off by default.

kubeadm, and distributions built on it such as Kind, start both components with
`--bind-address=127.0.0.1`. The bundled kube-stack ServiceMonitors find them
through their Pods, whose address is the node IP, so the
[large-target pool](large_target_metrics.md) scrapes `<node IP>:10257` and
`<node IP>:10259`, and those scrapes fail. This Collector runs on each
control-plane node in the node's network namespace and scrapes
`127.0.0.1:10257` and `127.0.0.1:10259` instead.

## Enable

Enable the Collector and disable the kube-stack ServiceMonitors for the same two
components, so the large-target pool no longer scrapes them:

```yaml
control_plane_metrics:
  enabled: true
opentelemetry-kube-stack:
  kubeControllerManager:
    enabled: false
  kubeScheduler:
    enabled: false
```

If you keep the ServiceMonitors on a cluster where the components also listen
on the node IP, both pools scrape them and each series arrives twice, once with
each `nktp_metrics_pool` value.

On clusters with a managed control plane, such as EKS, GKE, or AKS, no node
runs these components, so leave the Collector disabled.

## Scheduling and host networking

The Collector runs as a DaemonSet on nodes labeled
`node-role.kubernetes.io/control-plane: ""` and tolerates the
`node-role.kubernetes.io/control-plane:NoSchedule` taint. If your control-plane
nodes use other labels or taints, set `control_plane_metrics.kubernetes.nodeSelector`
and `control_plane_metrics.kubernetes.tolerations`.

The Pods use `hostNetwork: true`, so `127.0.0.1` is the node's loopback
address, and `dnsPolicy: ClusterFirstWithHostNet`, so they still resolve the
gateway and watchdog Services. On each control-plane node they listen on:

| Port | Listener | Used by |
| --- | --- | --- |
| 13133, all addresses | Collector health check | Kubelet probes |
| 13134, all addresses | Sidecar health check | Kubelet probes |
| 4319, `127.0.0.1` | Sidecar OTLP receiver | The Collector's own telemetry |

The Operator declares ports 13133 and 8888 on the Collector container. With host
networking they become host ports, so the scheduler does not place the Pod on a
node where another Pod already claims either one. Nothing listens on 8888,
because the Collector pushes its own telemetry to the sidecar.

The sidecar's receiver is on the node's loopback address, so other host-network
Pods on the node can also reach it. If another host-network Pod already uses one
of these ports, change it in `control_plane_metrics.otelcol.config` or
`control_plane_metrics.sidecar.otelcol.config`, together with the sidecar probes
in `control_plane_metrics.sidecar.kubernetes` and the `127.0.0.1:4319` endpoints
under `control_plane_metrics.otelcol.config.service.telemetry`.

## Scrape jobs

| Job | Target |
| --- | --- |
| `kube-controller-manager` | `https://127.0.0.1:10257/metrics` |
| `kube-scheduler` | `https://127.0.0.1:10259/metrics` |

Both jobs scrape every 30 seconds and authenticate with the Collector's service
account token. The chart grants that service account `get` on the `/metrics`
non-resource URL, following `control_plane_metrics.kubernetes.serviceAccount`.
Both components serve a self-signed certificate unless they are started with
`--tls-cert-file`, so the jobs skip certificate verification, as the kube-stack
ServiceMonitors do.

The job names match the kube-stack ServiceMonitors', so existing queries keep
working. Each series also carries:

- `instance`: the node IP and port, as a ServiceMonitor would set it, rather
  than `127.0.0.1`, so each node's series stay distinct.
- `node`: the node name.
- `nktp_metrics_pool: control-plane`.

Metrics also carry the `k8s.node.name` resource attribute.

kubeadm also binds etcd's metrics and kube-proxy's metrics to `127.0.0.1` by
default. This Collector does not scrape them. You can add an etcd job under
`control_plane_metrics.otelcol.config`. kube-proxy also runs on worker nodes,
where this Collector does not run.

## Configuration and sizing

Collected metrics go to `dns:///nktp-gateway-metrics-collector-headless:4317`
over OTLP/gRPC with mTLS, using the `nktp-control-plane-metrics-client`
certificate. Each Collector sends its own telemetry through its
[sidecar](../architecture/self_telemetry.md) to watchdog.
Use `control_plane_metrics.otelcol.config` for Collector internal configuration
and `control_plane_metrics.kubernetes` for workload configuration.
Collector Pods inherit `priorityClass.name`; override
`control_plane_metrics.kubernetes.priorityClassName` to use another class or
`""` to opt out.

Each Collector requests 50m CPU and 128 MiB of memory, with limits of 500m CPU
and 512 MiB. The memory limiter starts refusing above 282 MiB of Go heap.
