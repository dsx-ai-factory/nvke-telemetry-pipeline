// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"maps"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"sigs.k8s.io/e2e-framework/klient/k8s/resources"
	"sigs.k8s.io/e2e-framework/klient/wait"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"
)

// TestLoopbackControlPlaneMetrics checks the suite values from
// docs/examples/loopback_control_plane.values.yaml. Kind binds the controller
// manager and scheduler to 127.0.0.1, so a fresh series proves the node
// Collector scraped its node's loopback address. Each control-plane node must
// deliver one series per job with its IP rather than the loopback address as
// the instance, so nodes do not overwrite each other's series.
func TestLoopbackControlPlaneMetrics(t *testing.T) {
	ports := map[string]string{"kube-controller-manager": "10257", "kube-scheduler": "10259"}
	// want maps each job to its sorted instances, one per control-plane node.
	want := map[string][]string{}
	f := features.NewWithDescription("LoopbackControlPlaneMetrics",
		"The node Collector scrapes each control-plane node's controller manager and scheduler on loopback and keeps the node IP as the instance.").
		WithSetup("ListingControlPlaneNodes", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
			var nodes corev1.NodeList
			require.NoError(t, c.Client().Resources().List(ctx, &nodes,
				resources.WithLabelSelector("node-role.kubernetes.io/control-plane")), "listing control-plane nodes")
			require.NotEmpty(t, nodes.Items, "cluster has no control-plane node")
			for _, node := range nodes.Items {
				i := slices.IndexFunc(node.Status.Addresses, func(a corev1.NodeAddress) bool { return a.Type == corev1.NodeInternalIP })
				require.GreaterOrEqual(t, i, 0, "node %s has no InternalIP", node.Name)
				for job, port := range ports {
					want[job] = append(want[job], net.JoinHostPort(node.Status.Addresses[i].Address, port))
				}
			}
			for job := range want {
				slices.Sort(want[job])
			}
			return ctx
		}).
		AssessWithDescription("SeriesPerNode", "Each job has one fresh series per control-plane node, from the node pool, with the node IP as instance.",
			func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
				waitCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
				defer cancel()
				client, err := coreclient.NewForConfig(c.Client().RESTConfig())
				require.NoError(t, err, "creating the Service proxy client")
				services := client.Services(c.Namespace())
				for _, job := range slices.Sorted(maps.Keys(want)) {
					expression := fmt.Sprintf(`timestamp(kubernetes_build_info{job=%q,nktp_metrics_pool=""}) > time() - %d`,
						job, int(componentMetricMaxAge.Seconds()))
					var got []string
					var lastErr error
					err := wait.For(func(ctx context.Context) (bool, error) {
						var samples []prometheusSample
						samples, lastErr = prometheusVector(ctx, services, expression)
						if lastErr != nil {
							return false, nil
						}
						got = got[:0]
						for _, sample := range samples {
							got = append(got, sample.Metric["instance"])
						}
						slices.Sort(got)
						return slices.Equal(got, want[job]), nil
					}, wait.WithContext(waitCtx), wait.WithTimeout(0), wait.WithInterval(5*time.Second), wait.WithImmediate())
					require.NoError(t, err, "want %s instances %v; got %v; last query error: %v", job, want[job], got, lastErr)
				}
				return ctx
			}).
		Feature()
	testenv.Test(t, f)
}
