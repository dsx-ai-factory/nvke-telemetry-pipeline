# Signals

Blueprints declare which telemetry signals they support with `signalsSupported`, and templates receive which signals reference them via `.signalsUsed`.

## `signalsSupported`

`signalsSupported` is an optional list on a blueprint definition declaring the signals it can receive or export through `.forward`. When omitted, it defaults to `[metrics, logs, traces]`.

## `.signalsUsed`

`.signalsUsed` is an alphabetically sorted list of unique signals from the `service.pipelines` entries that reference a blueprint instance. Each signal is the prefix of the pipeline ID before `/`.

## Validation

NVCB checks both usage and output against `signalsSupported`:

1. **Before rendering:** every signal in `.signalsUsed` must be in `signalsSupported`.
2. **After rendering:** every internal pipeline that uses `.forward` must have a signal in `signalsSupported`.

## Example

```yaml
blueprints:
  exporters:
    multi_signal_otlp:
      signalsSupported: [metrics, logs, traces]
      template: |
        exporters:
          otlp_grpc:
            endpoint: {{ .values.endpoint | required "endpoint is required" | quote }}
        pipelines:
          {{- range .signalsUsed }}
          {{ . }}:
            receivers: [{{ $.forward }}]
            exporters: [otlp_grpc]
          {{- end }}
```

Use `$.forward` inside `range` because `range` rebinds `.` to the current signal.

For a complete config, see the [multi-signal OTLP example](../examples/multi-signal-otlp.yaml).
