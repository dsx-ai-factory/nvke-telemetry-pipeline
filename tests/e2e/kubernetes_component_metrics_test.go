// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"sigs.k8s.io/e2e-framework/klient/wait"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"
)

// The bundled ServiceMonitors use a scrape interval of at most one minute.
// Allow two intervals for a scrape and its export to reach LGTM.
const componentMetricMaxAge = 2 * time.Minute

// TestKubernetesComponentMetrics checks that each Kubernetes component delivers
// a recent metric to LGTM from the pool that should scrape it. The large-target
// pool scrapes the bundled ServiceMonitors. Kind binds the controller manager
// and scheduler to 127.0.0.1, so the suite values move their ServiceMonitors to
// the node Collector, whose series have no nktp_metrics_pool label. The job
// label distinguishes the four Kubernetes components that all export
// kubernetes_build_info.
func TestKubernetesComponentMetrics(t *testing.T) {
	cases := []struct {
		component string
		metric    string
		job       string
		pool      string
	}{
		{"kube-apiserver", "kubernetes_build_info", "apiserver", "large-target"},
		{"kube-controller-manager", "kubernetes_build_info", "kube-controller-manager", ""},
		{"kube-scheduler", "kubernetes_build_info", "kube-scheduler", ""},
		{"kube-proxy", "kubernetes_build_info", "kube-proxy", "large-target"},
		{"coredns", "coredns_build_info", "coredns", "large-target"},
		{"etcd", "etcd_server_has_leader", "kube-etcd", "large-target"},
	}

	f := features.New("Kubernetes component metrics")
	for _, tc := range cases {
		f.Assess(tc.component, func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
			waitCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
			defer cancel()
			client, err := coreclient.NewForConfig(c.Client().RESTConfig())
			require.NoError(t, err, "creating the Service proxy client")
			services := client.Services(c.Namespace())

			selector := fmt.Sprintf(`%s{job=%q,nktp_metrics_pool=%q}`, tc.metric, tc.job, tc.pool)
			expression := fmt.Sprintf(`timestamp(%s) > time() - %d`, selector, int(componentMetricMaxAge.Seconds()))
			var jobs []string
			var queryErr error
			err = wait.For(func(ctx context.Context) (bool, error) {
				jobs, queryErr = prometheusMetricLabelValues(ctx, services, expression, "job")
				return queryErr == nil && len(jobs) > 0, nil
			}, wait.WithContext(waitCtx), wait.WithTimeout(0), wait.WithInterval(5*time.Second), wait.WithImmediate())
			if assert.NoError(t, queryErr, "querying %s in LGTM", selector) {
				assert.NotEmpty(t, jobs, "%s has no sample in LGTM from the last %s", selector, componentMetricMaxAge)
			}
			assert.NoError(t, err, "polling %s metrics", tc.component)
			return ctx
		})
	}
	testenv.Test(t, f.Feature())
}
