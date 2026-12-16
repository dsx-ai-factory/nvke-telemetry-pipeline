# Native Host Telemetry

Use `native_host` to export a complete Collector configuration for host
provisioning. The host runs the Collector, node_exporter, SPIRE agent, and token
fetcher as systemd services. This component creates a ConfigMap and optional
central monitoring rules. Your host provisioner installs and manages the services.

The native Collector reads local host metrics, selected process FD metrics,
kubelet and containerd journals, upgrade logs, and a journal heartbeat. It uses
persistent cursors and bounded delivery queues. Kubelet and containerd can stop
without stopping collection. Delivery and credential renewal still require
reachable network services.

## Export the Configuration

From the repository root, add the Helm repositories and build the chart dependencies:

```bash
helm repo add open-telemetry https://open-telemetry.github.io/opentelemetry-helm-charts --force-update
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts --force-update
helm repo add metrics-server https://kubernetes-sigs.github.io/metrics-server/ --force-update
helm dependency build nktp
```

Export the configuration from the reviewed chart revision:

```bash
helm template nktp ./nktp --set native_host.enabled=true \
  --show-only templates/native-host.yaml |
  yq -r '.data."collector.yaml"' > collector.yaml
shasum -a 256 collector.yaml
```

Pass that file and its reviewed digest to your host provisioner. Set these
variables in the native Collector's environment:

| Variable | Value |
| --- | --- |
| `DSX_TELEMETRY_HOST` | Canonical host inventory name |
| `DSX_TELEMETRY_CLUSTER` | Cluster name used by central monitoring |
| `DSX_TELEMETRY_ENDPOINT` | Receiving gateway's HTTPS OTLP/gRPC listener, resolved from its deployed configuration |
| `DSX_TELEMETRY_CA_FILE` | Host file containing trusted gateway server CAs |
| `DSX_TELEMETRY_TOKEN_FILE` | Native token file, normally `/run/dsx-host-telemetry/token` |

The native node_exporter listens on `127.0.0.1:19100`. Enable its filefd, sysctl,
and systemd collectors. Select all three inotify limits explicitly:

```text
--collector.sysctl.include=fs.inotify.max_user_instances
--collector.sysctl.include=fs.inotify.max_user_watches
--collector.sysctl.include=fs.inotify.max_queued_events
```

The process scraper reads allowlisted kubelet,
containerd, and Open vSwitch processes. Run the Collector with journal and process
read permissions. Limit its writable state to `/var/lib/dsx-host-telemetry`.
Use a Collector distribution that provides every component in the configuration.
Validate the exported file with the exact binary before activating it.

## Configure Workload Identity

The host provisioner creates a dedicated non-root token-fetcher account. It
registers a `ClusterStaticEntry` with that account's Unix UID selector and the
host's exact attested SPIRE parent ID. The native SPIRE agent must enable the
Unix workload attestor.

The native token fetcher requests a SPIRE JWT-SVID and exchanges it at the
shard's HTTPS Identity Keys endpoint for a DSX JWT-SVID. It renews the token in a
private runtime directory using atomic file replacement. The Collector's
`bearertokenauth` extension loads the token from that file. Initial provisioning
verifies the exchange. At boot, the Collector can start before a token is ready
and buffer into its bounded queues.

Use an NVIDIA Collector release that provides `check_jwt_expiry` in bearer-token
authentication and `retry_on_auth_error` in the gRPC exporter. The exported
configuration enables both. Missing or expired tokens pause export while
collection continues into bounded durable queues. Renewed credentials resume
queued delivery without restarting the Collector.

The gateway must verify JWT signatures, issuer, audience, and expiry, and
authorize the exchanged workload subject. Use verified server TLS. Resolve the
endpoint and audience from the receiving gateway configuration for both CSC
and Data Hall hosts. A listener that requires a client certificate also requires
a coordinated client migration before bearer-only clients can use it.

## Enable Central Monitoring

Populate `expectedHosts` from the same host inventory used by provisioning.
Enable the rules only after verifying that the backend receives the configured
host and cluster labels:

```yaml
native_host:
  enabled: true
  alerts:
    enabled: true
    kind: PrometheusRule
    expectedHosts:
      - cluster: example-site
        name: csc-a
        processes: [kubelet, containerd]
```

Set `kind: VMRule` for the VictoriaMetrics Operator. Set `alerts.labels` to
match the receiving rule selector. The corresponding CRD and a rule evaluator
must exist. Recording rules define the expected hosts independently of their
last successful export. Freshness alerts detect missing host metrics, process
FD metrics, inotify limits, and journal heartbeats. Other rules detect exporter
failures and queue pressure.

Query host delivery in the metrics backend:

```promql
node_filefd_allocated{host_name="csc-a",k8s_cluster_name="example-site",telemetry_source="host-native"}
time() - host_telemetry_journal_heartbeat_timestamp_seconds{host_name="csc-a",k8s_cluster_name="example-site"}
```

Also query actual kubelet and containerd messages in the log backend. A heartbeat
metric confirms journal processing but does not establish downstream log storage.

## Storage and Handover

Host provisioning enables persistent journald storage and inherits its existing
size and time retention settings. This Collector configuration sets no journald
retention override. Network queues have separate byte limits and retry delivery
while queued data remains available. Replay is bounded by queue capacity and
retained source data.

Keep the existing pod pipelines until native backend delivery, credential
renewal, outage recovery, and missing-data alerts pass. Remove only verified
metric overlaps and the selected native journal units in the coordinated
handover change. Keep pod logs, security logs, application telemetry, and
kubelet or containerd endpoint metrics that the native pipeline does not replace.
