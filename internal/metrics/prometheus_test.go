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

package metrics

import (
	"crypto/tls"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/csi-addons/pvc-autoresizer/internal/utils"
)

const testQueryPath = "/api/v1/query"

func TestNewPrometheusProvider_RejectsHTTP(t *testing.T) {
	cfg := utils.GetDefaultConfig()
	cfg.MetricsSource.PrometheusURL = "http://prometheus:9090"

	_, err := NewPrometheusProvider(cfg)
	if err == nil {
		t.Fatal("expected error for http URL")
	}
	if !strings.Contains(err.Error(), "must use https") {
		t.Errorf("expected 'must use https' in error, got: %v", err)
	}
}

func TestNewPrometheusProvider_RejectsEmptyScheme(t *testing.T) {
	cfg := utils.GetDefaultConfig()
	cfg.MetricsSource.PrometheusURL = "prometheus:9090"

	_, err := NewPrometheusProvider(cfg)
	if err == nil {
		t.Fatal("expected error for URL with no scheme")
	}
}

func TestNewPrometheusProvider_RejectsNoHost(t *testing.T) {
	cfg := utils.GetDefaultConfig()
	cfg.MetricsSource.PrometheusURL = "https://"

	_, err := NewPrometheusProvider(cfg)
	if err == nil {
		t.Fatal("expected error for URL with no host")
	}
	if !strings.Contains(err.Error(), "no host") {
		t.Errorf("expected 'no host' in error, got: %v", err)
	}
}

func TestNewPrometheusProvider_RejectsEmpty(t *testing.T) {
	cfg := utils.GetDefaultConfig()
	cfg.MetricsSource.PrometheusURL = ""

	_, err := NewPrometheusProvider(cfg)
	if err == nil {
		t.Fatal("expected error for empty URL")
	}
	if !strings.Contains(err.Error(), "not configured") {
		t.Errorf("expected 'not configured' in error, got: %v", err)
	}
}

func TestNewPrometheusProvider_AcceptsHTTPS(t *testing.T) {
	cfg := utils.GetDefaultConfig()
	cfg.MetricsSource.PrometheusURL = "https://prometheus.example.com:9091"

	_, err := NewPrometheusProvider(cfg)
	if err != nil {
		t.Fatalf("unexpected error for valid https URL: %v", err)
	}
}

func TestBuildTransport_SetsTLSMinVersion(t *testing.T) {
	cfg := utils.GetDefaultConfig()
	transport, err := buildTransport(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if transport.TLSClientConfig == nil {
		t.Fatal("expected non-nil TLSClientConfig")
	}
	if transport.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Errorf("expected MinVersion TLS 1.2 (%d), got %d", tls.VersionTLS12, transport.TLSClientConfig.MinVersion)
	}
}

func TestBuildTransport_SetsTLS13WhenConfigured(t *testing.T) {
	cfg := utils.GetDefaultConfig()
	cfg.MetricsSource.PrometheusTLSMinVersion = utils.TLSVersion13
	transport, err := buildTransport(cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if transport.TLSClientConfig.MinVersion != tls.VersionTLS13 {
		t.Errorf("expected MinVersion TLS 1.3 (%d), got %d", tls.VersionTLS13, transport.TLSClientConfig.MinVersion)
	}
}

func TestBuildTransport_WithCABundle_PreservesMinVersion(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	// Write an invalid CA cert for testing.
	if err := os.WriteFile(caFile, []byte("not-a-cert"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := utils.GetDefaultConfig()
	cfg.MetricsSource.PrometheusCABundlePath = caFile
	_, err := buildTransport(cfg)
	if err == nil {
		t.Fatal("expected error for invalid CA cert")
	}
	if !strings.Contains(err.Error(), "failed to parse CA") {
		t.Errorf("expected CA parse error, got: %v", err)
	}
}

func TestBearerTokenRoundTripper_RefusesHTTP(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	// Write a dummy token for testing.
	if err := os.WriteFile(tokenFile, []byte("secret-token"), 0o600); err != nil {
		t.Fatal(err)
	}

	rt, err := newBearerTokenRoundTripper(tokenFile, http.DefaultTransport)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := &http.Request{
		URL:    &url.URL{Scheme: "http", Host: "prometheus:9090", Path: testQueryPath},
		Header: make(http.Header),
	}
	_, err = rt.RoundTrip(req)
	if err == nil {
		t.Fatal("expected error when sending token over http")
	}
	if !strings.Contains(err.Error(), "insecure scheme") {
		t.Errorf("expected 'insecure scheme' in error, got: %v", err)
	}
}

func TestBearerTokenRoundTripper_AllowsHTTPS(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	// Write a dummy token for testing.
	if err := os.WriteFile(tokenFile, []byte("secret-token"), 0o600); err != nil {
		t.Fatal(err)
	}

	called := false
	mockRT := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		called = true
		auth := req.Header.Get("Authorization")
		if auth != "Bearer secret-token" {
			t.Errorf("expected 'Bearer secret-token', got %q", auth)
		}
		return &http.Response{StatusCode: 200}, nil
	})

	rt, err := newBearerTokenRoundTripper(tokenFile, mockRT)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := &http.Request{
		URL:    &url.URL{Scheme: "https", Host: "prometheus:9091", Path: testQueryPath},
		Header: make(http.Header),
	}
	_, err = rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("unexpected error for https request: %v", err)
	}
	if !called {
		t.Error("expected next RoundTripper to be called")
	}
}

func TestNewBearerTokenRoundTripper_RejectsSATokenPath(t *testing.T) {
	paths := []string{
		"/var/run/secrets/kubernetes.io/serviceaccount/token",
		"/var/run/secrets/kubernetes.io/serviceaccount/../serviceaccount/token",
	}
	for _, p := range paths {
		_, err := newBearerTokenRoundTripper(p, http.DefaultTransport)
		if err == nil {
			t.Errorf("expected error for SA token path %q", p)
			continue
		}
		if !strings.Contains(err.Error(), "dedicated read-only Prometheus token") {
			t.Errorf("expected dedicated token error for %q, got: %v", p, err)
		}
	}
}

func TestNewBearerTokenRoundTripper_AcceptsDedicatedPath(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	// Write a dummy token for testing.
	if err := os.WriteFile(tokenFile, []byte("tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := newBearerTokenRoundTripper(tokenFile, http.DefaultTransport)
	if err != nil {
		t.Fatalf("unexpected error for dedicated token path: %v", err)
	}
}

func TestBearerTokenRoundTripper_TrimsWhitespace(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	// Write a dummy token for testing.
	if err := os.WriteFile(tokenFile, []byte("  my-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mockRT := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		auth := req.Header.Get("Authorization")
		if auth != "Bearer my-token" {
			t.Errorf("expected trimmed 'Bearer my-token', got %q", auth)
		}
		return &http.Response{StatusCode: 200}, nil
	})

	rt, err := newBearerTokenRoundTripper(tokenFile, mockRT)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	req := &http.Request{
		URL:    &url.URL{Scheme: "https", Host: "prometheus:9091", Path: testQueryPath},
		Header: make(http.Header),
	}
	_, err = rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}
