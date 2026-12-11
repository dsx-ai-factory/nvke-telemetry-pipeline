# Trace routing

Node Collectors spread span batches across the traces gateway's replicas by
round robin, so the spans of one trace may land on different replicas. That is
fine while the gateway only forwards spans, because a backend joins spans by
trace ID however they arrive. It is a problem for trace-aware processing:
processing that needs all spans of a trace in one place before export, such as
the `tail_sampling` processor and the `service_graph` connector.

NKTP has two optional workloads for this, both off by default: a trace router
and a trace processor. An installation that does not enable them is unchanged.
To enable and configure them, see
[Configure trace processing](../guides/configure_trace_processing.md).

## Overview

![Node Collectors send traces by round robin to the optional trace router, which sends each span by trace ID to one replica of the optional trace processor. The trace processor sends the kept traces to the traces gateway. When the two are disabled, node Collectors send straight to the traces gateway.](assets/trace_routing_overview.svg)

The trace router receives spans from the node Collectors and sends every span
with the same trace ID to one trace processor replica. The trace processor
does the processing that needs whole traces and sends its output on to the
gateways.

The trace processor is the only place where the spans of one trace have to be
together. Before it and after it, delivery stays as it is without them: any
replica takes any batch. The traces gateway keeps its autoscaling, queue and
export settings, and receives only what the sampler keeps.

![Spans of one trace reach different trace routers. Each router sends every span to the trace processor replica that owns its trace ID, so each trace is whole on one replica. Each replica sends kept traces to the traces gateway and, optionally, service graph metrics to the metrics gateway.](assets/trace_routing_internals.svg)

## Design decisions

These are the defaults and the reasons for them.
[Configure trace processing](../guides/configure_trace_processing.md) covers
the ones you may want to change for your use case.

### Routing and processing are separate workloads

The trace router is a Deployment and the trace processor is a StatefulSet, so
that each is sized for what it does. Routing needs CPU in proportion to the
span rate. Sampling needs memory in proportion to the span rate and the
decision wait. A router separate from the node Collectors also keeps
routing's failure modes away from their logs and metrics.

### The router follows the processor's ready Pods

The router sends spans with the `load_balancing` exporter and
`routing_key: traceID`. The exporter places the trace processor's replicas on
a consistent-hash ring and sends each span to the replica its trace ID hashes
to. Routers that see the same replicas build the same ring, so it does not
matter which router receives a batch or how many routers there are.

The ring's members come from the exporter's `k8s` resolver, which watches the
EndpointSlices of the trace processor's headless Service and keys the ring on
StatefulSet Pod hostnames. This puts delivery ahead of keeping traces whole.
When a trace processor Pod becomes unready, routers send its trace IDs to the
remaining replicas, and every other trace ID stays where it was. When it
returns with the same hostname, it gets those IDs back.

### The router holds no data

The router's exporter has no queue and no retry, for the batch as a whole or
for any one replica. The router acknowledges a batch only after every
destination accepts its spans. If delivery fails, the node Collector retries
the whole batch through any router.

A queue or retry on the router would make a failing trace processor replica
worse. The router's senders would all wait on that replica, the healthy
replicas would receive almost nothing, and the backlog would arrive in one
burst when it recovered.

### The trace processor autoscales slowly

Each trace ID belongs to one replica, chosen from the set of replicas. When
that set changes, some trace IDs move, and a trace in flight at that moment is
split between its old and new replica. The larger the change, the more trace
IDs move.

An autoscaler tuned like the gateways' would change the set often and in
large steps, at the moment load is rising and the most traces are in flight.
A fixed size would never resize on its own, but has to be sized for peak load
and resized by hand. The default sits between the two: the trace processor
autoscales on memory, slowly and in small steps, so that a resize costs about
what a replica restart costs. Rollouts replace one replica at a time for the
same reason.

While a workload has an autoscaler, the chart leaves its replica count to
the autoscaler and does not render one.

### Processing runs side by side as blueprints

Each kind of trace-aware processing is a [blueprint](blueprints.md) used as an
exporter on the trace processor's traces pipeline:

- `tail_sampling` samples whole traces and sends the kept ones to the traces
  gateway. It is in the default configuration.
- `service_graph` builds service graph metrics and sends them to a metrics
  endpoint, with a distinct `service.instance.id` for each replica.

A pipeline gives each of its exporters its own copy of every span, so the two
run side by side and the service graph is built from all spans, not only the
sampled ones.

### Credentials are redacted before the router

Node Collectors redact credentials before telemetry leaves the node. The
`otlp_trace_router` blueprint, which sends their traces to the router, does
the same as the `otlp_gateway` blueprint it replaces for traces, so the
router and the trace processor never hold unredacted spans.

## Known limitations

- A change in the trace processor's replicas splits traces in flight. A
  restart, a resize or a failed replica moves about 1/N of trace IDs, and the
  sampler decides on part of each trace that was in flight for them. A fixed
  size removes the automatic resizes.
- A killed replica loses the traces it was holding for a decision, at most
  one decision wait of its share. A replica that stops gracefully decides on
  them early instead. The processor's experimental persistent storage has not
  been evaluated.
- A failed share fails the whole batch. The exporter cannot retry only the
  share of a batch that failed, so the node Collector sends the whole batch
  again and healthy replicas receive some spans twice. A call that is
  repeated this way can be counted twice in a service graph. Tracked upstream in
  [#50437](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/50437),
  with fixes proposed in
  [#53885](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/53885)
  and
  [#50279](https://github.com/open-telemetry/opentelemetry-collector-contrib/pull/50279).
- A replica that is ready but refuses data can stall trace intake. It
  stays in the ring, nearly every batch holds a span for it and fails, and the
  node Collectors' trace queues fill. The exporter cannot skip a failing
  member, and readiness does not follow a tripping memory limiter. Such a
  replica has to be found by alerting and restarted. Logs and metrics are not
  affected.
- The router's exporter has to have its queue and retry disabled explicitly.
  Its queue is on unless disabled, and `retry_on_failure: {enabled: true}`
  alone retries with no delay
  ([#53693](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/53693)).
- Tail sampling holds a bounded number of traces. When more arrive within
  one decision wait, such as the burst after a stall, it drops the oldest
  before deciding on them.
- One trace goes to one replica. A very large trace cannot be spread out;
  the replica's memory limiter bounds the damage.
- A trace router cannot start until it has read the EndpointSlices from
  the Kubernetes API server.
