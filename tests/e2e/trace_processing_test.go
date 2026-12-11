// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/e2e-framework/klient/wait/conditions"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"
)

func TestTraceProcessing(t *testing.T) {
	const (
		testValues = "manifests/trace-processing/values.yaml"
		processors = 2
	)
	// Each trace is a client span, the server span it calls, and a third span
	// that carries the error in the traces that tail sampling must keep.
	type trace struct {
		id    string
		spans [3]string
	}
	// Names unique to this run keep an earlier run's service graph series, on a
	// reused cluster, from satisfying this one's assertion.
	run := envconf.RandomName("trace-processing", 24)
	clientService, serverService := run+"-client", run+"-server"
	var kept, dropped []trace
	var k kubernetes.Interface
	var collector *corev1.Pod
	upgraded := false

	// upgrade applies the suite values and overlays, then waits for the node
	// Collectors' rollout, which the Operator starts after Helm returns.
	upgrade := func(ctx context.Context, c *envconf.Config, overlays ...string) error {
		nodeCollectors := k.AppsV1().DaemonSets(c.Namespace())
		before, err := nodeCollectors.Get(ctx, "nktp-daemonset-collector", metav1.GetOptions{})
		if err != nil {
			return err
		}
		// The Collector resource's generation changes only if its spec did.
		resourceGeneration := func() (int64, error) {
			resource := &unstructured.Unstructured{}
			resource.SetGroupVersionKind(schema.GroupVersionKind{Group: "opentelemetry.io", Version: "v1beta1", Kind: "OpenTelemetryCollector"})
			err := c.Client().Resources(c.Namespace()).Get(ctx, "nktp-daemonset", c.Namespace(), resource)
			return resource.GetGeneration(), err
		}
		specBefore, err := resourceGeneration()
		if err != nil {
			return err
		}
		if err := testenv.UpgradeRelease(ctx, overlays...); err != nil {
			return err
		}
		if _, err := waitForCollectors(ctx, c); err != nil {
			return err
		}
		specAfter, err := resourceGeneration()
		if err != nil || specAfter == specBefore {
			return err
		}
		return wait.PollUntilContextCancel(ctx, 2*time.Second, true, func(ctx context.Context) (bool, error) {
			set, err := nodeCollectors.Get(ctx, before.Name, metav1.GetOptions{})
			if err != nil {
				return false, nil
			}
			status := set.Status
			return set.Generation > before.Generation && status.ObservedGeneration == set.Generation &&
				status.UpdatedNumberScheduled == status.DesiredNumberScheduled && status.NumberAvailable == status.DesiredNumberScheduled, nil
		})
	}

	// Run sequentially: this test upgrades the shared release and reroutes
	// every trace through the trace router and trace processor.
	f := features.NewWithDescription("TraceProcessing",
		"Tail sampling keeps complete error traces, and the service graph counts calls from both kept and dropped traces.").
		WithLabel("execution", "serial").
		WithSetup("EnableTraceRouterAndProcessor", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
			setupCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
			defer cancel()
			var err error
			k, err = kubernetes.NewForConfig(c.Client().RESTConfig())
			require.NoError(t, err)
			upgraded = true
			require.NoError(t, upgrade(setupCtx, c, testValues), "enabling the trace router and trace processor")

			// The autoscaler raises a new trace processor to its minimum.
			require.NoError(t, wait.PollUntilContextCancel(setupCtx, 2*time.Second, true, func(ctx context.Context) (bool, error) {
				set, err := k.AppsV1().StatefulSets(c.Namespace()).Get(ctx, "nktp-trace-processor-collector", metav1.GetOptions{})
				if err != nil {
					return false, nil
				}
				return set.Status.ReadyReplicas == processors && set.Status.Replicas == processors, nil
			}), "waiting for %d ready trace processor replicas", processors)

			pods, err := k.CoreV1().Pods(c.Namespace()).List(setupCtx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=nktp-daemonset-collector"})
			require.NoError(t, err)
			for i := range pods.Items {
				pod := &pods.Items[i]
				ready, err := conditions.New(c.Client().Resources()).PodReady(pod)(setupCtx)
				require.NoError(t, err)
				if pod.DeletionTimestamp == nil && ready {
					collector = pod
					break
				}
			}
			require.NotNil(t, collector, "a ready node Collector is required")

			newID := func(size int) string {
				id := make([]byte, size)
				_, err := rand.Read(id)
				require.NoError(t, err)
				return hex.EncodeToString(id)
			}
			newTrace := func() trace {
				return trace{id: newID(16), spans: [3]string{newID(8), newID(8), newID(8)}}
			}
			// Enough traces that both replicas almost certainly own some: the
			// chance that 24 random trace IDs all hash to one of two replicas
			// is negligible.
			for range 16 {
				kept = append(kept, newTrace())
			}
			for range 8 {
				dropped = append(dropped, newTrace())
			}
			return ctx
		}).
		AssessWithDescription("SampleWholeTraces", "Every error trace reaches Tempo with all three spans, and no trace without an error does.", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
			waitCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			// Send each trace's spans in separate requests, seconds apart, so
			// they leave the node Collector in different batches and may pass
			// through different trace routers.
			for position := range 3 {
				for i, item := range slices.Concat(kept, dropped) {
					now := time.Now().UnixNano()
					service, kind, parent, status := clientService, 3, "", 0
					switch position {
					case 1:
						service, kind, parent = serverService, 2, item.spans[0]
					case 2:
						kind, parent = 1, item.spans[0]
						if i < len(kept) {
							status = 2
						}
					}
					payload := fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":%q}}]},"scopeSpans":[{"spans":[{"traceId":%q,"spanId":%q,"parentSpanId":%q,"name":"trace-processing","kind":%d,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","status":{"code":%d}}]}]}]}`,
						service, item.id, item.spans[position], parent, kind, now, now+int64(time.Millisecond), status)
					var lastErr error
					err := wait.PollUntilContextCancel(waitCtx, time.Second, true, func(ctx context.Context) (bool, error) {
						_, lastErr = k.CoreV1().RESTClient().Post().Namespace(c.Namespace()).Resource("pods").Name("http:"+collector.Name+":4318").SubResource("proxy").Suffix("v1", "traces").
							SetHeader("Content-Type", "application/json").Body([]byte(payload)).DoRaw(ctx)
						return lastErr == nil, nil
					})
					require.NoError(t, err, "sending span %d of trace %s; last error: %v", position, item.id, lastErr)
				}
				time.Sleep(3 * time.Second)
			}

			services := k.CoreV1().Services(c.Namespace())
			spanCount := func(ctx context.Context, traceID string) (int, error) {
				response, err := queryTempoTrace(ctx, services, traceID)
				if apierrors.IsNotFound(err) {
					return 0, nil
				}
				count := 0
				for _, resource := range response.Trace.ResourceSpans {
					for _, scope := range resource.ScopeSpans {
						count += len(scope.Spans)
					}
				}
				return count, err
			}
			counts := map[string]int{}
			var lastErr error
			err := wait.PollUntilContextCancel(waitCtx, 5*time.Second, true, func(ctx context.Context) (bool, error) {
				for _, item := range kept {
					if counts[item.id], lastErr = spanCount(ctx, item.id); lastErr != nil || counts[item.id] != len(item.spans) {
						return false, nil
					}
				}
				return true, nil
			})
			if err != nil {
				for _, name := range []string{"nktp-daemonset-collector", "nktp-trace-router-collector", "nktp-trace-processor-collector"} {
					pods, _ := k.CoreV1().Pods(c.Namespace()).List(context.WithoutCancel(ctx), metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=" + name})
					for _, pod := range pods.Items {
						logs, _ := k.CoreV1().Pods(c.Namespace()).GetLogs(pod.Name, &corev1.PodLogOptions{Container: "otc-container", TailLines: new(int64(15))}).DoRaw(context.WithoutCancel(ctx))
						t.Logf("last logs of %s:\n%s", pod.Name, logs)
					}
				}
			}
			require.NoError(t, err, "waiting for whole error traces in Tempo; spans per trace: %v; last query error: %v", counts, lastErr)
			// The dropped traces were sent just after the kept ones in each round.
			// Watch for longer than that lag and the export delay, so that one
			// kept by mistake has time to appear.
			observeUntil := time.Now().Add(30 * time.Second)
			require.NoError(t, wait.PollUntilContextCancel(waitCtx, 5*time.Second, true, func(ctx context.Context) (bool, error) {
				for _, item := range dropped {
					count, err := spanCount(ctx, item.id)
					if err != nil {
						return false, err
					}
					if count != 0 {
						return false, fmt.Errorf("trace %s has no error and must not be kept, but Tempo has %d of its spans", item.id, count)
					}
				}
				return time.Now().After(observeUntil), nil
			}), "traces without an error must stay absent from Tempo")
			return ctx
		}).
		AssessWithDescription("BuildServiceGraphBeforeSampling", "The service graph counts the calls of kept and dropped traces.", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
			waitCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
			defer cancel()
			// Each replica reports the calls of the traces it owns.
			expression := fmt.Sprintf(`sum by (client) (max_over_time(traces_service_graph_request_total{client=%q,server=%q}[30m])) == %d`,
				clientService, serverService, len(kept)+len(dropped))
			var lastErr error
			err := wait.PollUntilContextCancel(waitCtx, 5*time.Second, true, func(ctx context.Context) (bool, error) {
				var clients []string
				clients, lastErr = prometheusMetricLabelValues(ctx, k.CoreV1().Services(c.Namespace()), expression, "client")
				return lastErr == nil && slices.Contains(clients, clientService), nil
			})
			if err != nil {
				series, _ := k.CoreV1().Services(c.Namespace()).ProxyGet("http", "lgtm", "9090", "/api/v1/query",
					map[string]string{"query": `{__name__=~"traces_service_graph.*"}`}).DoRaw(context.WithoutCancel(ctx))
				t.Logf("service graph series in Prometheus: %s", series)
			}
			require.NoError(t, err, "waiting for %q; last query error: %v", expression, lastErr)

			// The total alone would pass if the router sent every trace to one
			// replica. Each replica's series carry its own instance.
			perReplica := fmt.Sprintf(`sum by (instance) (max_over_time(traces_service_graph_request_total{client=%q,server=%q}[30m])) > 0`,
				clientService, serverService)
			instances, err := prometheusMetricLabelValues(waitCtx, k.CoreV1().Services(c.Namespace()), perReplica, "instance")
			require.NoError(t, err)
			require.Len(t, instances, processors, "every trace processor replica must have handled some of the test's traces; instances: %v", instances)
			return ctx
		}).
		WithTeardown("RestoreSuiteRelease", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
			if !upgraded {
				return ctx
			}
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Minute)
			defer cancel()
			assert.NoError(t, upgrade(cleanupCtx, c), "restoring the suite's release")
			return ctx
		}).Feature()
	testenv.Test(t, f)
}
