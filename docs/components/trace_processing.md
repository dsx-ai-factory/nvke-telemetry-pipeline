# Trace router and trace processor

Tail sampling needs the spans of a trace together. A service graph needs both
ends of a call. Enable the trace router and trace processor when you need
either feature. Both are off by default.

| Workload | Values key | What it does |
| --- | --- | --- |
| Trace router | `trace_router` | Receives spans from the node collectors and sends all spans with the same trace ID to one trace processor replica. It holds no data. |
| Trace processor | `trace_processor` | Runs the processing that needs whole traces. By default it tail samples and sends the traces it keeps to the traces gateway. It can also build service graphs from all spans. |

They sit between the node collectors and the traces gateway, which is
unchanged. Each sends its own metrics, logs and traces through its
[sidecar](../architecture/self_telemetry.md) to the NKTP watchdog.
The bundled Grafana has an NKTP Trace Router and an NKTP Trace Processor
dashboard, which show where spans go and what tail sampling keeps, drops or
loses.

You do not need them to see complete traces in a backend. A backend joins
spans by trace ID however they arrive.

To enable and configure them, see
[Configure trace processing](../guides/configure_trace_processing.md). For
how they work and where they fall short, see
[Trace routing](../designs/trace_routing.md).
