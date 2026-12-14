# Using a blueprint

Use this guide to add existing receiver or exporter blueprints to your Collector config. You supply parameters and reference the blueprint in your pipelines.

1. Read the blueprint's description to learn which parameters it requires and accepts.
2. Check the blueprint's `signalsSupported` field to see which telemetry types it supports: metrics, logs, or traces. When omitted, it defaults to `[metrics, logs, traces]`.
3. Declare the blueprint under the correct kind map in your collector config, supplying desired parameters and optionally adding a suffix to the declaration:

```yaml
receivers:
  blueprint/http_health/orders:
    endpoint: http://orders.default.svc.cluster.local:8080/health
    service_name: orders
```

4. Reference the blueprint in the appropriate pipelines under `receivers` or `exporters`, matching its kind:

```yaml
service:
  pipelines:
    metrics:
      receivers:
        - blueprint/http_health/orders
      exporters: [debug]
```

For complete examples, see [HTTP health receiver](./examples/http-health.yaml) and [authenticated OTLP exporter](./examples/authenticated-otlp.yaml).

## Disabling an optional blueprint

If a blueprint defines `optional: true`, you can disable it without editing pipeline lists:

- Set its declaration to `null` (or omit it in an overlay):

```yaml
receivers:
  blueprint/http_health/orders: null
```

- Or set parameters that cause its template to render empty (for example, `enabled: false`, if supported by the blueprint).

Declaring an empty map (`blueprint/http_health/orders: {}`) still enables the blueprint with its default parameters.

