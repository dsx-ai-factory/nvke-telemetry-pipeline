# Configure trace processing

Tail sampling and service graphs need all spans of a trace on one Collector.
The trace router and the trace processor provide that on more than one
replica. Both are off by default. This guide enables them and configures the
trace processor. [Trace routing](../designs/trace_routing.md) explains how
they work, why the defaults are what they are, and their limitations.

## Enable the workloads

Apply the example values to enable both workloads and route the node
Collector's traces through `blueprint/otlp_trace_router`. The chart does not
reroute the traces for you, because it never alters a Collector
configuration.

First follow the [installation setup](../../nktp/README.md#install). From the
repository root, set the release and namespace below, and pass your
deployment's existing values file before
[`trace_processing.values.yaml`](../examples/trace_processing.values.yaml).
Without it, the upgrade resets settings such as your backend endpoints to the
chart defaults.

The example replaces the node Collector's list of traces exporters. If your
values add other exporters to that list, do not apply the example as it is.
Copy it into your values and swap only `blueprint/otlp_gateway` for
`blueprint/otlp_trace_router` in your list.

```console
NKTP_RELEASE=nktp
NKTP_NAMESPACE=nktp
helm upgrade --install "$NKTP_RELEASE" ./nktp --namespace "$NKTP_NAMESPACE" \
  --values my-values.yaml \
  --values docs/examples/trace_processing.values.yaml
```

`blueprint/otlp_trace_router` redacts credentials as `blueprint/otlp_gateway`
does, with the same defaults. If you changed the gateway blueprint's redaction
patterns, set the same parameters on it.

The default trace processor tail samples: it keeps traces with an error,
traces longer than one second, and 10% of the rest, and sends them to the
traces gateway.

The examples below are values to add to your values file. Each blueprint's other
parameters are in its `description` under `blueprints` in
[`values.yaml`](../../nktp/values.yaml). See
[Use blueprints](use_blueprints.md).

## Tail sampling

Set the policies of `blueprint/tail_sampling`. Helm replaces the whole list:

```yaml
trace_processor:
  otelcol:
    config:
      exporters:
        blueprint/tail_sampling:
          num_traces: 200000
          policies:
            - name: errors
              type: status_code
              status_code:
                status_codes: [ERROR]
            - name: sample
              type: probabilistic
              probabilistic:
                sampling_percentage: 1
```

Each replica holds at most `num_traces` traces, 50,000 when unset, and drops
the oldest undecided when more arrive within one `decision_wait`. Set it above
the number of traces one replica receives in a `decision_wait`, with headroom
for the burst that follows an outage. Alert on
`otelcol_processor_tail_sampling_sampling_trace_dropped_too_early`, which
counts the traces dropped this way.

## Tail sampling with a service graph

Declare `blueprint/service_graph` and add it to the traces pipeline. The
service graph is built from all spans, whatever the sampler keeps, and the
order in the list does not matter. This example sends the metrics to the
metrics gateway:

```yaml
trace_processor:
  otelcol:
    config:
      exporters:
        blueprint/service_graph:
          exporter:
            endpoint: dns:///nktp-gateway-metrics-collector-headless:4317
            balancer_name: round_robin
            tls:
              server_name_override: nktp-gateway-metrics-collector
              ca_file: /etc/nktp/internal-tls/client/ca.crt
              cert_file: /etc/nktp/internal-tls/client/tls.crt
              key_file: /etc/nktp/internal-tls/client/tls.key
              reload_interval: 1h
      service:
        pipelines:
          traces:
            exporters: [blueprint/service_graph, blueprint/tail_sampling]
```

The service graph waits 10 seconds to pair a call's client and server spans.
If they arrive farther apart, the call is missing from the graph. Increase
`connector.store.ttl` if your senders batch spans for longer.

## Service graph without sampling

Remove `blueprint/tail_sampling`, and send all spans to the traces gateway
with `blueprint/otlp_gateway` next to the `blueprint/service_graph` declared
above:

```yaml
trace_processor:
  otelcol:
    config:
      exporters:
        blueprint/tail_sampling: null
        blueprint/otlp_gateway:
          signals: [traces]
          queue_size: 67108864
      service:
        pipelines:
          traces:
            exporters: [blueprint/service_graph, blueprint/otlp_gateway]
```

## Size the trace processor

Set `trace_processor.kubernetes.autoscaler.minReplicas` high enough for normal
peak traffic. Every resize splits some traces in flight, so the fewer the
better. The autoscaler's other settings are beside it in
[`values.yaml`](../../nktp/values.yaml), and
[Trace routing](../designs/trace_routing.md#the-trace-processor-autoscales-slowly)
explains why they are slow.

To avoid splitting in-flight traces during automatic scaling, use a fixed
replica count. Size it for peak traffic and monitor memory. Set
`autoscaler: null` so the chart uses your `replicas` value:

```yaml
trace_processor:
  kubernetes:
    replicas: 4
    autoscaler: null
```

Leave the trace router's autoscaler on. Adding or removing routers moves no
trace.

## Other settings

Use `<workload>.otelcol.config` for Collector configuration and
`<workload>.kubernetes` for Kubernetes workload configuration, where
`<workload>` is `trace_router` or `trace_processor`.

- The trace router finds the trace processor's replicas by reading the
  EndpointSlices of its headless Service. The chart grants the trace router's
  service account that read access in the release namespace.
- Do not enable a queue or retry on the trace router's exporter. See
  [The router holds no data](../designs/trace_routing.md#the-router-holds-no-data).
- Senders that export straight to the traces gateway bypass both workloads.
  Send them to `nktp-trace-router-collector:4317` instead, with the same
  mutual TLS as the gateways. A sender that sets `server_name_override` has to
  change it to `nktp-trace-router-collector`.
- [`disable_internal_mtls.yaml`](../examples/disable_internal_mtls.yaml) does
  not cover these two workloads.
