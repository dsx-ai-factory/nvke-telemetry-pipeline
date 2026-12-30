# Scrape a loopback-bound control plane

kubeadm, and distributions built on it such as Kind, start
kube-controller-manager and kube-scheduler with `--bind-address=127.0.0.1`. The
bundled kube-stack ServiceMonitors find both components through their Pods,
whose address is the node IP, so the
[large-target pool](../components/large_target_metrics.md) scrapes
`<node IP>:10257` and `<node IP>:10259`. Both refuse those connections, and
`up` is 0 for every target.

This guide has the [node Collector](../components/node_collector.md) on each
node scrape the two components on that node's `127.0.0.1` instead. The
[values example](../examples/loopback_control_plane.values.yaml) contains every
setting below.

You do not need it when the components also listen on the node IP, for example
with `--bind-address=0.0.0.0`, or when the control plane is managed, as on EKS,
GKE, or AKS, where no node runs these components and the ServiceMonitors find no
targets.

## How it works

1. `daemonset.kubernetes.hostNetwork: true` runs the node Collector in each
   node's network namespace, so `127.0.0.1` is the node's loopback address.
   Unless `daemonset.kubernetes` sets `dnsPolicy` or `podDnsConfig.nameservers`,
   the Operator sets `dnsPolicy: ClusterFirstWithHostNet` for host-network
   Collectors, so they still resolve the gateway, watchdog, and Target Allocator
   Services.
2. The label `nktp.nvidia.io/large-target: "false"` moves both ServiceMonitors
   from the large-target allocator to the node allocator. Its `per-node`
   strategy assigns each target to the Collector on the target's node, so each
   Collector scrapes only its own node's components.
3. The relabelings copy the discovered address, `<node IP>:<port>`, to
   `instance`, then set `__address__`, the address the Collector connects to, to
   `127.0.0.1:<port>`.

Series keep their job names and the node IP as `instance`, so each node's series
stay distinct and existing queries keep working. The node Collector's service
account already has `get` on the `/metrics` non-resource URL, which both
components authorize through the API server.

## Enable

```yaml
daemonset:
  kubernetes:
    hostNetwork: true
opentelemetry-kube-stack:
  kubeControllerManager:
    serviceMonitor:
      additionalLabels:
        nktp.nvidia.io/large-target: "false"
      relabelings:
        - action: replace
          sourceLabels: [__address__]
          targetLabel: instance
        - action: replace
          targetLabel: __address__
          replacement: 127.0.0.1:10257
  kubeScheduler:
    serviceMonitor:
      additionalLabels:
        nktp.nvidia.io/large-target: "false"
      relabelings:
        - action: replace
          sourceLabels: [__address__]
          targetLabel: instance
        - action: replace
          targetLabel: __address__
          replacement: 127.0.0.1:10259
```

Keep the `instance` rule before the `__address__` rule. In the other order,
every node's series get `127.0.0.1:<port>` as `instance` and overwrite each
other. Helm replaces lists, so if you already set `relabelings` on these
ServiceMonitors, add both rules to your list.

The ServiceMonitors read the Collector's service account token from a file, so
keep `daemonset.kubernetes.targetAllocator.prometheusCR.denyFSAccessThroughSMs`
at its default, `false`. See
[Restrict monitor file access](restrict_monitor_file_access.md).

## Host networking

`hostNetwork` applies to the node Collector on every node, not only on
control-plane nodes. The Pod's listeners move to each node's network:

| Port | Listener | Used by |
| --- | --- | --- |
| 4317 and 4318, all addresses | Collector OTLP receivers | Workloads, through `nktp-daemonset-collector` |
| 13133, all addresses | Collector health check | Kubelet probes |
| 13134, all addresses | Sidecar health check | Kubelet probes |
| 4319, `127.0.0.1` | Sidecar OTLP receiver | The Collector's own telemetry |

The Operator also declares port 8888 on the Collector container. Nothing
listens on it, because the Collector pushes its own telemetry to the sidecar.
Declared ports become host ports, so the scheduler does not place the Pod on a
node where another Pod already claims one. A Collector also fails to start where
a host process already listens on one of its ports. Keep the DaemonSet's
`rollingUpdate.maxSurge` at its default, 0, so the old Pod releases the ports
before its replacement starts.

Host networking widens the Collector's exposure:

- The OTLP receivers accept connections on the node IP from anywhere that can
  reach the node, not only through the `nktp-daemonset-collector` Service.
  Whether NetworkPolicies apply to host-network Pods depends on the network
  plugin, so restrict these ports with host firewall rules.
- The Collector, which runs as root, can reach every service bound to the
  node's loopback address.
- Other host-network Pods on the node can send to the sidecar's receiver.

To move a listener off a conflicting port, change it in
`daemonset.otelcol.config` or `daemonset.sidecar.otelcol.config`. Moving the
sidecar's ports also requires changing the sidecar probes in
`daemonset.sidecar.kubernetes` and the `127.0.0.1:4319` endpoints under
`daemonset.otelcol.config.service.telemetry`. Moving an OTLP receiver also
changes the port that workloads send to.

## Verify

In the metrics backend, query:

```promql
up{job=~"kube-controller-manager|kube-scheduler"}
```

Expect one series per control-plane node for each job, with value 1 and the
node IP as `instance`. These series have no `nktp_metrics_pool` label, which
marks metrics scraped by the large-target and nodeless pools.

## Limitations

- Only the Collector on a target's node scrapes it. If a control-plane node has
  no node Collector, for example because `daemonset.kubernetes.tolerations` no
  longer matches its taints, the allocator leaves that node's targets
  unassigned and their series are missing. The default toleration matches every
  taint.
- kubeadm also binds the etcd and kube-proxy metrics endpoints to `127.0.0.1`
  by default. This guide does not change their ServiceMonitors, which stay on
  the large-target pool.
