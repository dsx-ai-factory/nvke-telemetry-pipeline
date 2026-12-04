// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dsx-ai-factory/nvke-telemetry-pipeline/tests/internal/funcs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/portforward"
	"sigs.k8s.io/e2e-framework/klient/decoder"
	"sigs.k8s.io/e2e-framework/klient/k8s"
	"sigs.k8s.io/e2e-framework/klient/wait"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"
)

// TestMonitorSecretRotation checks same-name credential updates followed by
// Collector rollout restarts for both monitor types. Setup adds a generated
// namespace to the allocator watches with scoped RBAC. Cleanup restores the
// watches and deletes the namespace, even on failure.
func TestMonitorSecretRotation(t *testing.T) {
	var namespace string
	var client kubernetes.Interface
	var cfg *envconf.Config
	var before map[string]string
	originalWatches := map[string]any{}
	cleanup := func(ctx context.Context, t *testing.T) {
		t.Helper()
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		for name, watched := range originalWatches {
			if assert.NoError(t, setMonitorSecretNamespaces(cleanupCtx, cfg, client, name, watched), "restoring %s Secret watches", name) {
				delete(originalWatches, name)
			}
		}
		if namespace != "" {
			err := client.CoreV1().Namespaces().Delete(cleanupCtx, namespace, metav1.DeleteOptions{})
			if apierrors.IsNotFound(err) || assert.NoError(t, err, "deleting monitor credential test namespace") {
				namespace = ""
			}
		}
	}
	defer func() { cleanup(context.Background(), t) }()
	accounts := map[string]string{}
	assess := func(kind, monitorKind string) features.Func {
		return func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
			monitor := &unstructured.Unstructured{}
			monitor.SetGroupVersionKind(schema.GroupVersionKind{Group: "monitoring.coreos.com", Version: "v1", Kind: monitorKind})
			require.NoError(t, c.Client().Resources(namespace).Get(ctx, kind, namespace, monitor))
			originalMonitor := monitor.DeepCopy()
			waitForMonitorCredential(ctx, t, client, namespace, kind, "v1")
			secret, err := client.CoreV1().Secrets(namespace).Get(ctx, kind+"-auth", metav1.GetOptions{})
			require.NoError(t, err)
			originalUID := secret.UID
			secret.Data["token"] = []byte("example-token-v2")
			updated, err := client.CoreV1().Secrets(namespace).Update(ctx, secret, metav1.UpdateOptions{})
			require.NoError(t, err)
			require.Equal(t, originalUID, updated.UID, "rotation must update the existing Secret")
			for _, collector := range []string{"nktp-daemonset", "nktp-nodeless-metrics"} {
				waitForAllocatorCredential(ctx, t, c, client, collector, namespace, kind, "example-token-v2")
			}
			restartMonitorCollectors(ctx, t, c, client)
			waitForMonitorCredential(ctx, t, client, namespace, kind, "v2")
			require.NoError(t, c.Client().Resources(namespace).Get(ctx, kind, namespace, monitor))
			require.Equal(t, originalMonitor.GetUID(), monitor.GetUID())
			require.Equal(t, originalMonitor.GetGeneration(), monitor.GetGeneration())
			require.Equal(t, originalMonitor.Object["spec"], monitor.Object["spec"], "rotation must not edit the monitor")
			return ctx
		}
	}
	f := features.NewWithDescription("MonitorSecretRotation",
		"ServiceMonitor and PodMonitor scrapes adopt same-name Secret updates with namespace-scoped watches, after Collector rollout restarts, without monitor edits or allocator restarts.").
		WithLabel("execution", "serial").
		WithSetup("CreatingRuntimeNamespace", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
			var err error
			cfg = c
			client, err = kubernetes.NewForConfig(c.Client().RESTConfig())
			require.NoError(t, err)

			for _, name := range []string{"nktp-daemonset", "nktp-nodeless-metrics"} {
				collector := &unstructured.Unstructured{}
				collector.SetGroupVersionKind(schema.GroupVersionKind{Group: "opentelemetry.io", Version: "v1beta1", Kind: "OpenTelemetryCollector"})
				require.NoError(t, c.Client().Resources(c.Namespace()).Get(ctx, name, c.Namespace(), collector))
				watched, _, err := unstructured.NestedStringSlice(collector.Object, "spec", "targetAllocator", "prometheusCR", "secretNamespaces")
				require.NoError(t, err)
				require.False(t, slices.Contains(watched, ""), "%s requires named Secret watch namespaces for this scoped-access test", name)
				account, _, err := unstructured.NestedString(collector.Object, "spec", "targetAllocator", "serviceAccount")
				require.NoError(t, err)
				if account == "" {
					account = name + "-targetallocator"
				}
				accounts[account] = "system:serviceaccount:" + c.Namespace() + ":" + account
			}
			// Check effective permissions before creating fixtures or changing watches.
			for _, user := range accounts {
				for _, verb := range []string{"get", "list", "watch"} {
					review, err := client.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authorizationv1.SubjectAccessReview{
						Spec: authorizationv1.SubjectAccessReviewSpec{
							User: user, Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + c.Namespace(), "system:authenticated"},
							ResourceAttributes: &authorizationv1.ResourceAttributes{Verb: verb, Resource: "secrets"},
						},
					}, metav1.CreateOptions{})
					require.NoError(t, err)
					require.Empty(t, review.Status.EvaluationError)
					require.False(t, review.Status.Allowed, "this namespace-scoped feature requires %s to lack cluster-wide Secret %s access; disable intentional cluster-wide grants before running it", user, verb)
				}
			}
			created, err := client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{GenerateName: "nktp-monitor-secrets-"},
			}, metav1.CreateOptions{})
			require.NoError(t, err)
			namespace = created.Name
			subjects := make([]rbacv1.Subject, 0, len(accounts))
			for account := range accounts {
				subjects = append(subjects, rbacv1.Subject{Kind: "ServiceAccount", Name: account, Namespace: c.Namespace()})
			}
			_, err = client.RbacV1().Roles(namespace).Create(ctx, &rbacv1.Role{
				ObjectMeta: metav1.ObjectMeta{Name: "monitor-credentials", Namespace: namespace},
				Rules:      []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get", "list", "watch"}}},
			}, metav1.CreateOptions{})
			require.NoError(t, err)
			_, err = client.RbacV1().RoleBindings(namespace).Create(ctx, &rbacv1.RoleBinding{
				ObjectMeta: metav1.ObjectMeta{Name: "monitor-credentials", Namespace: namespace},
				RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: "monitor-credentials"},
				Subjects:   subjects,
			}, metav1.CreateOptions{})
			require.NoError(t, err)
			for _, kind := range []string{"servicemonitor", "podmonitor", "nodeless"} {
				_, err = client.CoreV1().Secrets(namespace).Create(ctx, &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Name: kind + "-auth", Namespace: namespace},
					Data:       map[string][]byte{"token": []byte("example-token-v1")},
				}, metav1.CreateOptions{})
				require.NoError(t, err)
			}
			ctx = funcs.ApplyResources(FieldManager, "manifests/monitor-secret-rotation", "*.yaml", decoder.MutateNamespace(namespace))(ctx, t, c)
			endpoint, err := client.CoreV1().Services(namespace).Get(ctx, "metrics-endpoint", metav1.GetOptions{})
			require.NoError(t, err)
			_, err = client.DiscoveryV1().EndpointSlices(namespace).Create(ctx, &discoveryv1.EndpointSlice{
				ObjectMeta: metav1.ObjectMeta{Name: "metrics-nodeless", Namespace: namespace, Labels: map[string]string{
					discoveryv1.LabelServiceName: "metrics-nodeless", discoveryv1.LabelManagedBy: FieldManager,
				}},
				AddressType: discoveryv1.AddressTypeIPv4,
				Ports:       []discoveryv1.EndpointPort{{Name: new("metrics"), Port: new(int32(8080)), Protocol: new(corev1.ProtocolTCP)}},
				Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{endpoint.Spec.ClusterIP}, Conditions: discoveryv1.EndpointConditions{Ready: new(true)}}},
			}, metav1.CreateOptions{})
			require.NoError(t, err)

			return ctx
		}).
		WithSetup("ConfiguringNamespaceWatches", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
			for _, name := range []string{"nktp-daemonset", "nktp-nodeless-metrics"} {
				collector := &unstructured.Unstructured{}
				collector.SetGroupVersionKind(schema.GroupVersionKind{Group: "opentelemetry.io", Version: "v1beta1", Kind: "OpenTelemetryCollector"})
				require.NoError(t, c.Client().Resources(c.Namespace()).Get(ctx, name, c.Namespace(), collector))
				original, found, err := unstructured.NestedFieldCopy(collector.Object, "spec", "targetAllocator", "prometheusCR", "secretNamespaces")
				require.NoError(t, err)
				if found {
					originalWatches[name] = original
				} else {
					originalWatches[name] = nil
				}
				// Every watched namespace needs Secret list/watch access. This test
				// grants it only in its generated namespace and restores the original
				// watches during cleanup.
				require.NoError(t, setMonitorSecretNamespaces(ctx, c, client, name, []string{namespace}))
			}
			_, err := waitForCollectors(ctx, c)
			require.NoError(t, err)
			// Establish both scrape paths before recording the allocator baseline.
			for _, kind := range []string{"servicemonitor", "podmonitor", "nodeless"} {
				waitForMonitorCredential(ctx, t, client, namespace, kind, "v1")
			}
			before = monitorCredentialAllocatorState(ctx, t, c, client)
			return ctx
		}).
		AssessWithDescription("NamespaceOnlySecretAccess", "Allocators can get, list, and watch Secrets in the monitored namespace but cannot read Secrets in an unrelated namespace or list/watch them cluster-wide.", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
			for _, user := range accounts {
				for _, check := range []struct {
					namespace, verb string
					allowed         bool
				}{
					{namespace, "get", true}, {namespace, "list", true}, {namespace, "watch", true},
					{namespace + "-unrelated", "get", false}, {namespace + "-unrelated", "list", false},
					{namespace + "-unrelated", "watch", false}, {"", "list", false}, {"", "watch", false},
				} {
					err := wait.For(func(ctx context.Context) (bool, error) {
						review, err := client.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authorizationv1.SubjectAccessReview{
							Spec: authorizationv1.SubjectAccessReviewSpec{
								User:   user,
								Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + c.Namespace(), "system:authenticated"},
								ResourceAttributes: &authorizationv1.ResourceAttributes{
									Namespace: check.namespace, Verb: check.verb, Resource: "secrets",
								},
							},
						}, metav1.CreateOptions{})
						if err != nil {
							return false, fmt.Errorf("checking allocator Secret access: %w", err)
						}
						if review.Status.EvaluationError != "" {
							return false, fmt.Errorf("evaluating allocator Secret access: %s", review.Status.EvaluationError)
						}
						return review.Status.Allowed == check.allowed, nil
					}, wait.WithContext(ctx), wait.WithTimeout(30*time.Second), wait.WithInterval(500*time.Millisecond), wait.WithImmediate())
					require.NoError(t, err, "%s %s Secrets in %q should be allowed=%t", user, check.verb, check.namespace, check.allowed)
				}
			}
			return ctx
		}).
		AssessWithDescription("SameNameSecretRotation", "Both monitor types adopt same-name Secret updates after Collector rollout restarts, without monitor edits or allocator changes.", func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
			// Keep the monitor checks independent so one failure does not hide the other.
			for _, monitor := range []struct{ name, kind string }{{"servicemonitor", "ServiceMonitor"}, {"podmonitor", "PodMonitor"}, {"nodeless", "ServiceMonitor"}} {
				t.Run(monitor.name, func(t *testing.T) {
					assess(monitor.name, monitor.kind)(ctx, t, c)
				})
			}
			require.Equal(t, before, monitorCredentialAllocatorState(ctx, t, c, client))
			return ctx
		}).
		WithTeardown("RestoringWatchesAndDeletingNamespace", func(ctx context.Context, t *testing.T, _ *envconf.Config) context.Context {
			cleanup(ctx, t)
			return ctx
		})
	testenv.Test(t, f.Feature())
}

// setMonitorSecretNamespaces waits for the Operator to roll out the watch change.
// A nil value removes the field, restoring the Operator's default behavior.
func setMonitorSecretNamespaces(ctx context.Context, c *envconf.Config, client kubernetes.Interface, name string, watched any) error {

	collector := &unstructured.Unstructured{}
	collector.SetGroupVersionKind(schema.GroupVersionKind{Group: "opentelemetry.io", Version: "v1beta1", Kind: "OpenTelemetryCollector"})
	if err := c.Client().Resources(c.Namespace()).Get(ctx, name, c.Namespace(), collector); err != nil {
		return fmt.Errorf("reading Collector Secret namespaces: %w", err)
	}
	current, _, err := unstructured.NestedFieldCopy(collector.Object, "spec", "targetAllocator", "prometheusCR", "secretNamespaces")
	if err != nil {
		return fmt.Errorf("reading current Secret namespaces: %w", err)
	}
	currentJSON, err := json.Marshal(current)
	if err != nil {
		return fmt.Errorf("encoding current Secret namespaces: %w", err)
	}
	watchedJSON, err := json.Marshal(watched)
	if err != nil {
		return fmt.Errorf("encoding desired Secret namespaces: %w", err)
	}
	if string(currentJSON) != string(watchedJSON) {
		patch, err := json.Marshal(map[string]any{"spec": map[string]any{"targetAllocator": map[string]any{"prometheusCR": map[string]any{"secretNamespaces": watched}}}})
		if err != nil {
			return fmt.Errorf("encoding Secret namespace patch: %w", err)
		}
		if err := c.Client().Resources(c.Namespace()).Patch(ctx, collector, k8s.Patch{PatchType: types.MergePatchType, Data: patch}); err != nil {
			return fmt.Errorf("configuring Secret namespaces: %w", err)
		}
	}
	var expected []string
	if err := json.Unmarshal(watchedJSON, &expected); err != nil {
		return fmt.Errorf("decoding expected Secret namespaces: %w", err)
	}
	if len(expected) == 0 {
		expected = []string{c.Namespace()}
	}

	err = wait.For(func(ctx context.Context) (bool, error) {
		configMap, err := client.CoreV1().ConfigMaps(c.Namespace()).Get(ctx, name+"-targetallocator", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		configText := configMap.Data["targetallocator.yaml"]
		var config struct {
			PrometheusCR struct {
				SecretNamespaces []string `yaml:"secret_namespaces"`
			} `yaml:"prometheus_cr"`
		}
		if err := yaml.Unmarshal([]byte(configText), &config); err != nil {
			return false, fmt.Errorf("decoding allocator watch configuration: %w", err)
		}
		actual := config.PrometheusCR.SecretNamespaces
		if len(actual) == 0 {
			actual = []string{c.Namespace()}
		}
		if !slices.Equal(expected, actual) {
			return false, nil
		}
		deployment, err := client.AppsV1().Deployments(c.Namespace()).Get(ctx, name+"-targetallocator", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(configText)))
		const annotation = "opentelemetry-targetallocator-config/hash"
		status, replicas := deployment.Status, *deployment.Spec.Replicas
		if deployment.Spec.Template.Annotations[annotation] != hash || status.ObservedGeneration < deployment.Generation || status.UpdatedReplicas != replicas || status.AvailableReplicas != replicas || status.Replicas != replicas {
			return false, nil
		}
		selector, err := metav1.LabelSelectorAsSelector(deployment.Spec.Selector)
		if err != nil {
			return false, err
		}
		pods, err := client.CoreV1().Pods(c.Namespace()).List(ctx, metav1.ListOptions{LabelSelector: selector.String()})
		if err != nil {
			return false, err
		}
		live := int32(0)
		for _, pod := range pods.Items {
			if pod.DeletionTimestamp != nil {
				continue
			}
			live++
			if pod.Annotations[annotation] != hash || !monitorAllocatorPodReady(pod) {
				return false, nil
			}
		}
		return live == replicas, nil
	}, wait.WithContext(ctx), wait.WithTimeout(2*time.Minute), wait.WithInterval(time.Second), wait.WithImmediate())
	if err != nil {
		return fmt.Errorf("waiting for allocator Pods to run the expected Secret watches: %w", err)
	}
	return nil
}

// waitForAllocatorCredential confirms the Secret watch has refreshed the allocator
// before a Collector restart can fetch and cache its scrape configuration.
func waitForAllocatorCredential(ctx context.Context, t *testing.T, c *envconf.Config, client kubernetes.Interface, collector, namespace, monitor, credential string) {
	t.Helper()
	deployment, err := client.AppsV1().Deployments(c.Namespace()).Get(ctx, collector+"-targetallocator", metav1.GetOptions{})
	require.NoError(t, err)
	selector, err := metav1.LabelSelectorAsSelector(deployment.Spec.Selector)
	require.NoError(t, err)
	var pod corev1.Pod
	err = wait.For(func(ctx context.Context) (bool, error) {
		pods, err := client.CoreV1().Pods(c.Namespace()).List(ctx, metav1.ListOptions{LabelSelector: selector.String()})
		if err != nil {
			return false, err
		}
		live := 0
		for _, candidate := range pods.Items {
			if candidate.DeletionTimestamp == nil {
				live++
				pod = candidate
			}
		}
		return live == 1 && monitorAllocatorPodReady(pod), nil
	}, wait.WithContext(ctx), wait.WithTimeout(time.Minute), wait.WithInterval(time.Second), wait.WithImmediate())
	require.NoError(t, err, "waiting for one ready, non-terminating allocator Pod")
	var httpsPort int32
	for _, container := range pod.Spec.Containers {
		for _, port := range container.Ports {
			if port.Name == "https" {
				httpsPort = port.ContainerPort
			}
		}
	}
	require.NotZero(t, httpsPort)
	url := client.CoreV1().RESTClient().Post().Resource("pods").Namespace(c.Namespace()).Name(pod.Name).SubResource("portforward").URL()
	dialer, err := funcs.NewPortForwardDialer(ctx, c.Client().RESTConfig(), url, 30*time.Second)
	require.NoError(t, err)
	stop, ready := make(chan struct{}), make(chan struct{})
	forwarder, err := portforward.NewForStreaming(dialer, []string{fmt.Sprintf("0:%d", httpsPort)}, stop, ready, io.Discard, io.Discard)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- forwarder.ForwardPorts() }()
	defer close(stop)
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("starting allocator port forward: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(30 * time.Second):
		t.Fatal("timed out starting allocator port forward")
	}
	ports, err := forwarder.GetPorts()
	require.NoError(t, err)
	require.Len(t, ports, 1)
	secret, err := client.CoreV1().Secrets(c.Namespace()).Get(ctx, collector+"-ta-client-cert", metav1.GetOptions{})
	require.NoError(t, err)
	certificate, err := tls.X509KeyPair(secret.Data["tls.crt"], secret.Data["tls.key"])
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(secret.Data["ca.crt"]))
	httpTransport := &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS12, RootCAs: roots, Certificates: []tls.Certificate{certificate}, ServerName: collector + "-targetallocator",
	}}
	defer httpTransport.CloseIdleConnections()
	httpClient := &http.Client{Transport: httpTransport, Timeout: 5 * time.Second}
	var lastErr error
	err = wait.For(func(ctx context.Context) (bool, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("https://127.0.0.1:%d/scrape_configs", ports[0].Local), http.NoBody)
		if err != nil {
			return false, err
		}
		response, err := httpClient.Do(request)
		if err != nil {
			lastErr = err
			return false, nil
		}
		defer func() {
			assert.NoError(t, response.Body.Close(), "closing allocator response body")
		}()
		if response.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("allocator returned HTTP %d", response.StatusCode)
			return false, nil
		}
		var jobs map[string]struct {
			Authorization struct {
				Credentials string `json:"credentials"`
			} `json:"authorization"`
		}
		if err := json.NewDecoder(response.Body).Decode(&jobs); err != nil {
			// Do not include response data: scrape configurations contain credentials.
			lastErr = fmt.Errorf("cannot decode allocator scrape configuration")
			return false, nil
		}
		for name, job := range jobs {
			if strings.Contains(name, "/"+namespace+"/"+monitor+"/") {
				return job.Authorization.Credentials == credential, nil
			}
		}
		return false, nil
	}, wait.WithContext(ctx), wait.WithTimeout(2*time.Minute), wait.WithInterval(time.Second), wait.WithImmediate())
	require.NoError(t, err, "waiting for %s to refresh the %s credential; last request error: %v", collector, monitor, lastErr)
}

// restartMonitorCollectors uses the same Pod template annotation as kubectl
// rollout restart, then waits for each affected Collector workload to roll out.
func restartMonitorCollectors(ctx context.Context, t *testing.T, c *envconf.Config, client kubernetes.Interface) {
	t.Helper()
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{
		"annotations": map[string]string{"kubectl.kubernetes.io/restartedAt": time.Now().UTC().Format(time.RFC3339Nano)},
	}}}})
	require.NoError(t, err)
	_, err = client.AppsV1().DaemonSets(c.Namespace()).Patch(ctx, "nktp-daemonset-collector", types.MergePatchType, patch, metav1.PatchOptions{})
	require.NoError(t, err)
	require.NoError(t, funcs.WaitForDaemonSet(ctx, funcs.DaemonSetWaitOptions{Name: "nktp-daemonset-collector", Namespace: c.Namespace(), Client: c.Client()}))
	statefulSet, err := client.AppsV1().StatefulSets(c.Namespace()).Patch(ctx, "nktp-nodeless-metrics-collector", types.MergePatchType, patch, metav1.PatchOptions{})
	require.NoError(t, err)
	err = wait.For(func(ctx context.Context) (bool, error) {
		current, err := client.AppsV1().StatefulSets(c.Namespace()).Get(ctx, statefulSet.Name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return current.Status.ObservedGeneration >= statefulSet.Generation &&
			current.Status.UpdatedReplicas == *current.Spec.Replicas &&
			current.Status.ReadyReplicas == *current.Spec.Replicas &&
			current.Status.CurrentRevision == current.Status.UpdateRevision, nil
	}, wait.WithContext(ctx), wait.WithTimeout(3*time.Minute), wait.WithInterval(5*time.Second), wait.WithImmediate())
	require.NoError(t, err, "waiting for nodeless Collector rollout restart")
}

func waitForMonitorCredential(ctx context.Context, t *testing.T, client kubernetes.Interface, namespace, monitor, revision string) {
	t.Helper()
	since := metav1.Now()
	var last string
	var lastErr error
	err := wait.For(func(ctx context.Context) (bool, error) {
		var body []byte
		body, lastErr = client.CoreV1().Pods(namespace).GetLogs("metrics-endpoint", &corev1.PodLogOptions{Container: "server", SinceTime: &since}).DoRaw(ctx)
		if lastErr != nil {
			return false, nil
		}
		var lines []string
		for line := range strings.SplitSeq(string(body), "\n") {
			if strings.HasPrefix(line, monitor+" ") {
				lines = append(lines, line)
			}
		}
		last = strings.Join(lines[max(0, len(lines)-2):], ", ")
		return len(lines) >= 2 && lines[len(lines)-1] == monitor+" "+revision && lines[len(lines)-2] == monitor+" "+revision, nil
	}, wait.WithContext(ctx), wait.WithTimeout(5*time.Minute), wait.WithInterval(5*time.Second), wait.WithImmediate())
	require.NoError(t, err, "waiting for %s authenticated scrapes with %s; recent results: %s; last log error: %v", monitor, revision, last, lastErr)
}

func monitorCredentialAllocatorState(ctx context.Context, t *testing.T, c *envconf.Config, client kubernetes.Interface) map[string]string {
	t.Helper()
	state := map[string]string{}
	for _, name := range []string{"nktp-daemonset", "nktp-nodeless-metrics"} {
		collector := &unstructured.Unstructured{}
		collector.SetGroupVersionKind(schema.GroupVersionKind{Group: "opentelemetry.io", Version: "v1beta1", Kind: "OpenTelemetryCollector"})
		require.NoError(t, c.Client().Resources(c.Namespace()).Get(ctx, name, c.Namespace(), collector))
		state["collector/"+name] = fmt.Sprintf("%s/%d", collector.GetUID(), collector.GetGeneration())
	}
	pods, err := client.CoreV1().Pods(c.Namespace()).List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	for _, pod := range pods.Items {
		if !strings.HasPrefix(pod.Name, "nktp-daemonset-targetallocator-") && !strings.HasPrefix(pod.Name, "nktp-nodeless-metrics-targetallocator-") {
			continue
		}
		if pod.DeletionTimestamp != nil {
			continue
		}
		restarts := int32(0)
		for _, status := range pod.Status.ContainerStatuses {
			restarts += status.RestartCount
		}
		state["pod/"+pod.Name] = fmt.Sprintf("%s/%d", pod.UID, restarts)
	}
	return state
}

func monitorAllocatorPodReady(pod corev1.Pod) bool {
	for _, condition := range pod.Status.Conditions {
		if condition.Type == corev1.PodReady {
			return condition.Status == corev1.ConditionTrue
		}
	}
	return false
}
