// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package integration

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	kyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

// TestCollectorConfigValidation runs otelcol validate on every Collector and
// sidecar configuration the chart renders, with the default values and with
// each example under docs/examples. Validation builds every pipeline, so each
// configuration runs in a container that reproduces what its Pod provides:
// the environment variables, the volume mounts as empty paths, the service
// account token, and the Operator's target allocator rewrite. Configurations
// identical to one already validated are not run again.
func TestCollectorConfigValidation(t *testing.T) {
	examples, err := filepath.Glob("../../docs/examples/*.yaml")
	require.NoError(t, err)
	valueSets := map[string][]string{"default": nil}
	for _, path := range examples {
		valueSets[strings.TrimSuffix(strings.TrimSuffix(filepath.Base(path), ".yaml"), ".values")] = []string{"-f", path}
	}
	names := make([]string, 0, len(valueSets))
	for name := range valueSets {
		names = append(names, name)
	}
	sort.Strings(names)

	serviceAccount := t.TempDir()
	for file, content := range map[string]string{"token": "validation", "ca.crt": "", "namespace": "nktp"} {
		require.NoError(t, os.WriteFile(filepath.Join(serviceAccount, file), []byte(content), 0o644))
	}

	seen := map[string]bool{}
	for _, name := range names {
		args := append([]string{"template", "nktp", "../../nktp", "--namespace", "nktp"}, valueSets[name]...)
		for _, collector := range renderedCollectors(t, command(t, "helm", args...)) {
			if !seen[collector.Spec.Image] {
				requireCollectorImage(t.Context(), t, collector.Spec.Image)
				seen[collector.Spec.Image] = true
			}
			for _, run := range validationRuns(t, collector) {
				digest := run.digest(t)
				if seen[digest] {
					continue
				}
				seen[digest] = true
				t.Run(name+"/"+run.name, func(t *testing.T) {
					t.Parallel()
					run.validate(t, serviceAccount)
				})
			}
		}
	}
}

// collectorResource holds the OpenTelemetryCollector fields that determine
// what its containers see at run time.
type collectorResource struct {
	Metadata struct{ Name string }
	Spec     struct {
		Image           string
		Config          object
		Env             []envVar
		Volumes         []volume
		VolumeMounts    []volumeMount
		InitContainers  []container
		TargetAllocator struct {
			Enabled                       bool
			CollectorTargetReloadInterval string
		}
	}
}

type container struct {
	Name         string
	Args         []string
	Env          []envVar
	VolumeMounts []volumeMount
}

type envVar struct {
	Name      string
	Value     string
	ValueFrom *struct {
		FieldRef *struct{ FieldPath string }
	}
}

type volume struct {
	Name     string
	HostPath *struct{ Type string }
}

type volumeMount struct {
	Name      string
	MountPath string
}

// validationRun is one configuration to validate and the environment it runs in.
type validationRun struct {
	name   string
	image  string
	config object
	env    []string
	mounts map[string]bool
}

func renderedCollectors(t *testing.T, rendered []byte) []collectorResource {
	t.Helper()
	var collectors []collectorResource
	decoder := kyaml.NewYAMLOrJSONDecoder(bytes.NewReader(rendered), 4096)
	for {
		var document struct {
			Kind string
		}
		var raw map[string]any
		err := decoder.Decode(&raw)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		data, err := yaml.Marshal(raw)
		require.NoError(t, err)
		require.NoError(t, yaml.Unmarshal(data, &document))
		if document.Kind != "OpenTelemetryCollector" {
			continue
		}
		var collector collectorResource
		require.NoError(t, yaml.Unmarshal(data, &collector))
		collectors = append(collectors, collector)
	}
	require.NotEmpty(t, collectors, "the chart rendered no Collectors")
	return collectors
}

func validationRuns(t *testing.T, collector collectorResource) []validationRun {
	t.Helper()
	spec := collector.Spec
	podName := collector.Metadata.Name + "-collector-0"
	fileVolumes := map[string]bool{}
	for _, v := range spec.Volumes {
		fileVolumes[v.Name] = v.HostPath != nil && v.HostPath.Type == "File"
	}

	config := spec.Config
	if spec.TargetAllocator.Enabled {
		config = withTargetAllocator(t, collector)
	}
	// The Operator adds POD_NAME to the Collector container.
	main := validationRun{
		name:   collector.Metadata.Name,
		image:  spec.Image,
		config: config,
		env:    append(podEnv(spec.Env, podName), "POD_NAME="+podName),
		mounts: mounts(spec.VolumeMounts, fileVolumes),
	}
	runs := []validationRun{main}
	for _, init := range spec.InitContainers {
		for _, arg := range init.Args {
			inline, ok := strings.CutPrefix(arg, "--config=yaml:")
			if !ok {
				continue
			}
			var sidecar object
			require.NoError(t, yaml.Unmarshal([]byte(inline), &sidecar), "%s %s config", collector.Metadata.Name, init.Name)
			runs = append(runs, validationRun{
				name:   collector.Metadata.Name + "/" + init.Name,
				image:  spec.Image,
				config: sidecar,
				env:    podEnv(init.Env, podName),
				mounts: mounts(init.VolumeMounts, fileVolumes),
			})
		}
	}
	return runs
}

// withTargetAllocator returns the configuration with the change the Operator
// makes when the target allocator is enabled: the receiver named prometheus
// drops its scrape_configs and reads targets from the allocator's Service.
func withTargetAllocator(t *testing.T, collector collectorResource) object {
	t.Helper()
	data, err := yaml.Marshal(collector.Spec.Config)
	require.NoError(t, err)
	var config object
	require.NoError(t, yaml.Unmarshal(data, &config))
	receivers, _ := config["receivers"].(object)
	prometheus, ok := receivers["prometheus"].(object)
	require.True(t, ok, "%s enables the target allocator without a prometheus receiver", collector.Metadata.Name)
	if scrape, ok := prometheus["config"].(object); ok {
		delete(scrape, "scrape_configs")
	}
	allocator, _ := prometheus["target_allocator"].(object)
	if allocator == nil {
		allocator = object{}
	}
	allocator["endpoint"] = fmt.Sprintf("http://%s-targetallocator.nktp.svc.cluster.local:80", collector.Metadata.Name)
	allocator["interval"] = "30s"
	if interval := collector.Spec.TargetAllocator.CollectorTargetReloadInterval; interval != "" {
		allocator["interval"] = interval
	}
	allocator["collector_id"] = "${POD_NAME}"
	prometheus["target_allocator"] = allocator
	return config
}

// podEnv returns the variables as Kubernetes sets them, with stand-in values
// for those resolved from the Pod's fields.
func podEnv(vars []envVar, podName string) []string {
	env := make([]string, 0, len(vars))
	for _, v := range vars {
		value := v.Value
		if v.ValueFrom != nil {
			value = "validation"
		}
		if v.ValueFrom != nil && v.ValueFrom.FieldRef != nil {
			switch v.ValueFrom.FieldRef.FieldPath {
			case "metadata.name":
				value = podName
			case "metadata.namespace":
				value = "nktp"
			case "spec.nodeName":
				value = "validation-node"
			case "status.podIP", "status.hostIP":
				value = "10.0.0.1"
			}
		}
		env = append(env, v.Name+"="+value)
	}
	return env
}

// mounts maps each mount path to whether its volume is a single file.
func mounts(volumeMounts []volumeMount, fileVolumes map[string]bool) map[string]bool {
	paths := make(map[string]bool, len(volumeMounts))
	for _, m := range volumeMounts {
		paths[m.MountPath] = fileVolumes[m.Name]
	}
	return paths
}

func (r validationRun) digest(t *testing.T) string {
	t.Helper()
	paths := make([]string, 0, len(r.mounts))
	for path, file := range r.mounts {
		paths = append(paths, fmt.Sprintf("%s:%t", path, file))
	}
	sort.Strings(paths)
	env := append([]string(nil), r.env...)
	sort.Strings(env)
	data, err := yaml.Marshal(object{"image": r.image, "config": r.config, "env": env, "mounts": paths})
	require.NoError(t, err)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (r validationRun) validate(t *testing.T, serviceAccount string) {
	dir := t.TempDir()
	data, err := yaml.Marshal(r.config)
	require.NoError(t, err)
	configPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, data, 0o644))

	args := []string{"run", "--rm", "--pull=never",
		"-v", configPath + ":/etc/otelcol/config.yaml:ro",
		"-v", serviceAccount + ":/var/run/secrets/kubernetes.io/serviceaccount:ro",
	}
	paths := make([]string, 0, len(r.mounts))
	for path := range r.mounts {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for i, path := range paths {
		source := filepath.Join(dir, fmt.Sprintf("mount-%d", i))
		if r.mounts[path] {
			require.NoError(t, os.WriteFile(source, nil, 0o644))
		} else {
			require.NoError(t, os.Mkdir(source, 0o755))
		}
		args = append(args, "-v", source+":"+path+":ro")
	}
	for _, e := range r.env {
		args = append(args, "-e", e)
	}
	args = append(args, r.image, "validate", "--config=/etc/otelcol/config.yaml")
	output, err := exec.CommandContext(t.Context(), "docker", args...).CombinedOutput()
	require.NoError(t, err, "otelcol validate failed for %s:\n%s", r.name, output)
}
