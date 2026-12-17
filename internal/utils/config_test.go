/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package utils

import (
	"context"
	"crypto/tls"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const (
	testNamespace        = "test-ns"
	testCustomAvail      = "custom_avail"
	testCustomCap        = "custom_cap"
	testCustomInodesFree = "custom_inodes_free"
	testCustomInodes     = "custom_inodes"
)

func TestLoadConfig_ConfigMapNotFound(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err != nil {
		t.Fatalf("expected nil error for missing ConfigMap (logs and uses defaults), got: %v", err)
	}
	if cfg.WorkerCount != WorkerDefaultCount {
		t.Errorf("expected default worker count %d, got %d", WorkerDefaultCount, cfg.WorkerCount)
	}
}

func TestLoadConfig_ConfigMapEmptyData(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err == nil {
		t.Fatal("expected non-nil error for missing config key")
	}
	if cfg != nil {
		t.Fatal("expected nil config when ConfigMap exists but key is missing")
	}
}

func TestLoadConfig_ValidYAML(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{
			configMapKey: `
worker-count: 5
metrics-source:
  prometheus-url: "http://prometheus:9090"
  provisioners:
    csi.example.com:
      metrics-available-bytes-query: "custom_avail"
      metrics-capacity-bytes-query: "custom_cap"
`,
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.WorkerCount != 5 {
		t.Errorf("expected worker count 5, got %d", cfg.WorkerCount)
	}
	if cfg.MetricsSource.PrometheusURL != "http://prometheus:9090" {
		t.Errorf("expected prometheus URL http://prometheus:9090, got %s", cfg.MetricsSource.PrometheusURL)
	}
	if _, ok := cfg.MetricsSource.Provisioners["csi.example.com"]; !ok {
		t.Error("expected provisioner csi.example.com to be present")
	}
}

func TestLoadConfig_InvalidYAML(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{
			configMapKey: `{{{invalid yaml`,
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err == nil {
		t.Fatal("expected non-nil error for invalid YAML")
	}
	if cfg != nil {
		t.Fatal("expected nil config when ConfigMap exists but YAML is invalid")
	}
}

func TestLoadConfig_ZeroWorkerCount(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{
			configMapKey: `worker-count: 0`,
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.WorkerCount != WorkerDefaultCount {
		t.Errorf("expected default worker count %d for zero input, got %d", WorkerDefaultCount, cfg.WorkerCount)
	}
}

func TestLoadConfig_NegativeWorkerCount(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{
			configMapKey: `worker-count: -3`,
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.WorkerCount != WorkerDefaultCount {
		t.Errorf("expected default worker count %d for negative input, got %d", WorkerDefaultCount, cfg.WorkerCount)
	}
}

func TestLoadConfig_EmptyConfigYAMLValue(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{
			configMapKey: "",
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err == nil {
		t.Fatal("expected non-nil error for empty config value")
	}
	if cfg != nil {
		t.Fatal("expected nil config when ConfigMap exists but config value is empty")
	}
}

func TestLoadConfig_UseK8sMetricsAPI(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{
			configMapKey: `
metrics-source:
  use-k8s-metrics-api: true
`,
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cfg.MetricsSource.UseK8sMetricsAPI {
		t.Error("expected UseK8sMetricsAPI=true")
	}
}

func TestLoadConfig_TLSMinVersion_Valid(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{
			configMapKey: `
metrics-source:
  prometheus-tls-min-version: "1.3"
`,
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.MetricsSource.PrometheusTLSMinVersion != TLSVersion13 {
		t.Errorf("expected TLS version %s, got %s", TLSVersion13, cfg.MetricsSource.PrometheusTLSMinVersion)
	}
}

func TestLoadConfig_TLSMinVersion_Invalid_FallsBackToDefault(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{
			configMapKey: `
metrics-source:
  prometheus-tls-min-version: "1.1"
`,
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.MetricsSource.PrometheusTLSMinVersion != TLSVersion12 {
		t.Errorf("expected default TLS version %s for invalid input, got %s",
			TLSVersion12, cfg.MetricsSource.PrometheusTLSMinVersion)
	}
}

func TestLoadConfig_TLSMinVersion_Empty_FallsBackToDefault(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{
			configMapKey: `
metrics-source:
  prometheus-url: "https://prometheus:9091"
`,
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.MetricsSource.PrometheusTLSMinVersion != TLSVersion12 {
		t.Errorf("expected default TLS version %s for empty input, got %s",
			TLSVersion12, cfg.MetricsSource.PrometheusTLSMinVersion)
	}
}

func TestLoadConfig_QueryTimeout_Valid(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{
			configMapKey: `
metrics-source:
  prometheus-query-timeout-seconds: 30
`,
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.MetricsSource.PrometheusQueryTimeoutSeconds != 30 {
		t.Errorf("expected query timeout 30, got %d", cfg.MetricsSource.PrometheusQueryTimeoutSeconds)
	}
}

func TestLoadConfig_QueryTimeout_TooLow_FallsBackToDefault(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{
			configMapKey: `
metrics-source:
  prometheus-query-timeout-seconds: 3
`,
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.MetricsSource.PrometheusQueryTimeoutSeconds != DefaultPrometheusQueryTimeoutSeconds {
		t.Errorf("expected default query timeout %d for too-low input, got %d",
			DefaultPrometheusQueryTimeoutSeconds, cfg.MetricsSource.PrometheusQueryTimeoutSeconds)
	}
}

func TestLoadConfig_QueryTimeout_TooHigh_FallsBackToDefault(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{
			configMapKey: `
metrics-source:
  prometheus-query-timeout-seconds: 500
`,
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.MetricsSource.PrometheusQueryTimeoutSeconds != DefaultPrometheusQueryTimeoutSeconds {
		t.Errorf("expected default query timeout %d for too-high input, got %d",
			DefaultPrometheusQueryTimeoutSeconds, cfg.MetricsSource.PrometheusQueryTimeoutSeconds)
	}
}

func TestLoadConfig_QueryTimeout_Zero_FallsBackToDefault(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapName,
			Namespace: testNamespace,
		},
		Data: map[string]string{
			configMapKey: `
metrics-source:
  prometheus-query-timeout-seconds: 0
`,
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).Build()

	cfg, err := LoadConfig(context.Background(), c, testNamespace)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.MetricsSource.PrometheusQueryTimeoutSeconds != DefaultPrometheusQueryTimeoutSeconds {
		t.Errorf("expected default query timeout %d for zero input, got %d",
			DefaultPrometheusQueryTimeoutSeconds, cfg.MetricsSource.PrometheusQueryTimeoutSeconds)
	}
}

func TestGetMetricsQueriesForProvisioner_NotFound(t *testing.T) {
	cfg := GetDefaultConfig()
	result := cfg.GetMetricsQueriesForProvisioner("unknown.csi.driver")
	if result != nil {
		t.Error("expected nil for unknown provisioner")
	}
}

func TestGetMetricsQueriesForProvisioner_AllCustom(t *testing.T) {
	cfg := GetDefaultConfig()
	cfg.MetricsSource.Provisioners["my.csi"] = ProvisionerMetrics{
		MetricsAvailableBytesQuery: testCustomAvail,
		MetricsCapacityBytesQuery:  testCustomCap,
		MetricsInodesFreeQuery:     testCustomInodesFree,
		MetricsInodesQuery:         testCustomInodes,
	}

	result := cfg.GetMetricsQueriesForProvisioner("my.csi")
	if result == nil {
		t.Fatal("expected non-nil for known provisioner")
	}
	if result.MetricsAvailableBytesQuery != testCustomAvail {
		t.Errorf("expected custom_avail, got %s", result.MetricsAvailableBytesQuery)
	}
	if result.MetricsCapacityBytesQuery != testCustomCap {
		t.Errorf("expected custom_cap, got %s", result.MetricsCapacityBytesQuery)
	}
	if result.MetricsInodesFreeQuery != testCustomInodesFree {
		t.Errorf("expected custom_inodes_free, got %s", result.MetricsInodesFreeQuery)
	}
	if result.MetricsInodesQuery != testCustomInodes {
		t.Errorf("expected custom_inodes, got %s", result.MetricsInodesQuery)
	}
}

func TestGetMetricsQueriesForProvisioner_FillsDefaults(t *testing.T) {
	cfg := GetDefaultConfig()
	cfg.MetricsSource.Provisioners["my.csi"] = ProvisionerMetrics{
		MetricsAvailableBytesQuery: testCustomAvail,
	}

	result := cfg.GetMetricsQueriesForProvisioner("my.csi")
	if result == nil {
		t.Fatal("expected non-nil for known provisioner")
	}
	if result.MetricsAvailableBytesQuery != testCustomAvail {
		t.Errorf("expected custom_avail, got %s", result.MetricsAvailableBytesQuery)
	}
	if result.MetricsCapacityBytesQuery != DefaultCapacityBytesQuery {
		t.Errorf("expected default capacity query, got %s", result.MetricsCapacityBytesQuery)
	}
	if result.MetricsInodesFreeQuery != DefaultInodesFreeQuery {
		t.Errorf("expected default inodes free query, got %s", result.MetricsInodesFreeQuery)
	}
	if result.MetricsInodesQuery != DefaultInodesQuery {
		t.Errorf("expected default inodes query, got %s", result.MetricsInodesQuery)
	}
}

func TestGetMetricsQueriesForProvisioner_AllEmpty(t *testing.T) {
	cfg := GetDefaultConfig()
	cfg.MetricsSource.Provisioners["my.csi"] = ProvisionerMetrics{}

	result := cfg.GetMetricsQueriesForProvisioner("my.csi")
	if result == nil {
		t.Fatal("expected non-nil for known provisioner")
	}
	if result.MetricsAvailableBytesQuery != DefaultAvailableBytesQuery {
		t.Errorf("expected default available query, got %s", result.MetricsAvailableBytesQuery)
	}
	if result.MetricsCapacityBytesQuery != DefaultCapacityBytesQuery {
		t.Errorf("expected default capacity query, got %s", result.MetricsCapacityBytesQuery)
	}
	if result.MetricsInodesFreeQuery != DefaultInodesFreeQuery {
		t.Errorf("expected default inodes free query, got %s", result.MetricsInodesFreeQuery)
	}
	if result.MetricsInodesQuery != DefaultInodesQuery {
		t.Errorf("expected default inodes query, got %s", result.MetricsInodesQuery)
	}
}

func TestGetDefaultConfig(t *testing.T) {
	cfg := GetDefaultConfig()
	if cfg.WorkerCount != WorkerDefaultCount {
		t.Errorf("expected worker count %d, got %d", WorkerDefaultCount, cfg.WorkerCount)
	}
	if cfg.MetricsSource.PrometheusURL != "" {
		t.Errorf("expected empty prometheus URL, got %s", cfg.MetricsSource.PrometheusURL)
	}
	if cfg.MetricsSource.UseK8sMetricsAPI {
		t.Error("expected UseK8sMetricsAPI=false")
	}
	if cfg.MetricsSource.Provisioners == nil {
		t.Error("expected non-nil Provisioners map")
	}
	if len(cfg.MetricsSource.Provisioners) != 0 {
		t.Errorf("expected empty Provisioners map, got %d entries", len(cfg.MetricsSource.Provisioners))
	}
	if cfg.MetricsSource.PrometheusTLSMinVersion != TLSVersion12 {
		t.Errorf("expected default TLS version %s, got %s", TLSVersion12, cfg.MetricsSource.PrometheusTLSMinVersion)
	}
	if cfg.MetricsSource.PrometheusQueryTimeoutSeconds != DefaultPrometheusQueryTimeoutSeconds {
		t.Errorf("expected default query timeout %d, got %d",
			DefaultPrometheusQueryTimeoutSeconds, cfg.MetricsSource.PrometheusQueryTimeoutSeconds)
	}
}

func TestValidTLSVersions(t *testing.T) {
	if v, ok := ValidTLSVersions[TLSVersion12]; !ok || v != tls.VersionTLS12 {
		t.Errorf("expected TLS 1.2 mapping, got ok=%v v=%d", ok, v)
	}
	if v, ok := ValidTLSVersions[TLSVersion13]; !ok || v != tls.VersionTLS13 {
		t.Errorf("expected TLS 1.3 mapping, got ok=%v v=%d", ok, v)
	}
	if _, ok := ValidTLSVersions["1.1"]; ok {
		t.Error("TLS 1.1 should not be in valid versions")
	}
}
