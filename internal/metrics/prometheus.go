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
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/api"
	promv1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"k8s.io/apimachinery/pkg/types"

	"github.com/csi-addons/pvc-autoresizer/internal/utils"
)

var _ MetricsProvider = (*PrometheusProvider)(nil)

// PrometheusProvider fetches volume metrics from a Prometheus server.
type PrometheusProvider struct {
	api    promv1.API
	config *utils.Config
}

// NewPrometheusProvider creates a PrometheusProvider with the given configuration.
func NewPrometheusProvider(cfg *utils.Config) (*PrometheusProvider, error) {
	if cfg.MetricsSource.PrometheusURL == "" {
		return nil, fmt.Errorf("prometheus URL is not configured")
	}

	parsed, err := url.Parse(cfg.MetricsSource.PrometheusURL)
	if err != nil {
		return nil, fmt.Errorf("invalid prometheus URL %q: %w", cfg.MetricsSource.PrometheusURL, err)
	}
	if parsed.Scheme != "https" {
		return nil, fmt.Errorf("prometheus URL must use https scheme, got %q", parsed.Scheme)
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("prometheus URL has no host")
	}

	transport, err := buildTransport(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to build HTTP transport: %w", err)
	}

	var rt http.RoundTripper = transport
	if cfg.MetricsSource.PrometheusBearerTokenPath != "" {
		rt, err = newBearerTokenRoundTripper(cfg.MetricsSource.PrometheusBearerTokenPath, transport)
		if err != nil {
			return nil, fmt.Errorf("failed to configure bearer token auth: %w", err)
		}
	}

	client, err := api.NewClient(api.Config{
		Address:      cfg.MetricsSource.PrometheusURL,
		RoundTripper: rt,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create Prometheus API client: %w", err)
	}

	return &PrometheusProvider{
		api:    promv1.NewAPI(client),
		config: cfg,
	}, nil
}

func buildTransport(cfg *utils.Config) (*http.Transport, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true

	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	transport.TLSClientConfig.MinVersion = utils.ValidTLSVersions[cfg.MetricsSource.PrometheusTLSMinVersion]

	if cfg.MetricsSource.PrometheusCABundlePath != "" {
		caCert, err := os.ReadFile(cfg.MetricsSource.PrometheusCABundlePath)
		if err != nil {
			return nil, fmt.Errorf("failed to read CA bundle from %s: %w", cfg.MetricsSource.PrometheusCABundlePath, err)
		}

		caCertPool := x509.NewCertPool()
		if !caCertPool.AppendCertsFromPEM(caCert) {
			return nil, fmt.Errorf("failed to parse CA certificates from %s", cfg.MetricsSource.PrometheusCABundlePath)
		}

		transport.TLSClientConfig.RootCAs = caCertPool
	}

	return transport, nil
}

// bearerTokenRoundTripper adds a Bearer token from a file to each request.
type bearerTokenRoundTripper struct {
	tokenPath string
	next      http.RoundTripper
}

const forbiddenTokenPrefix = "/var/run/secrets/kubernetes.io/serviceaccount"

func newBearerTokenRoundTripper(tokenPath string, next http.RoundTripper) (*bearerTokenRoundTripper, error) {
	cleaned := filepath.Clean(tokenPath)
	if strings.HasPrefix(cleaned, forbiddenTokenPrefix) {
		return nil, fmt.Errorf(
			"bearer token path %q is under %s; use a dedicated read-only Prometheus token instead of the pod's ServiceAccount token",
			tokenPath, forbiddenTokenPrefix,
		)
	}

	if _, err := os.Stat(cleaned); err != nil {
		return nil, fmt.Errorf("bearer token file %s not accessible: %w", cleaned, err)
	}
	return &bearerTokenRoundTripper{tokenPath: cleaned, next: next}, nil
}

func (rt *bearerTokenRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" {
		return nil, fmt.Errorf("refusing to send bearer token over insecure scheme %q", req.URL.Scheme)
	}

	// Token is re-read on every request so rotated tokens are picked up automatically.
	token, err := os.ReadFile(rt.tokenPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read bearer token from %s: %w", rt.tokenPath, err)
	}

	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	return rt.next.RoundTrip(req)
}

// FetchAllMetrics queries Prometheus for all metric groups (default or provisioner specific override) in parallel.
// One goroutine for the default group + one per custom provisioner override.
// Each goroutine runs 4 queries synchronously (avail, cap, inodesFree, inodes).
func (p *PrometheusProvider) FetchAllMetrics(ctx context.Context) (*MetricsResult, error) {
	result := &MetricsResult{
		DefaultStats:     make(map[types.NamespacedName]VolumeStats),
		ProvisionerStats: make(map[string]map[types.NamespacedName]VolumeStats),
	}

	var mu sync.Mutex
	var wg sync.WaitGroup

	// Default group
	wg.Go(func() {
		stats, groupErr := p.fetchGroup(ctx, DefaultGroup,
			utils.DefaultAvailableBytesQuery,
			utils.DefaultCapacityBytesQuery,
			utils.DefaultInodesFreeQuery,
			utils.DefaultInodesQuery,
		)
		mu.Lock()
		defer mu.Unlock()
		if groupErr != nil {
			result.GroupErrors = append(result.GroupErrors, *groupErr)
			result.DefaultStats = nil
		} else {
			result.DefaultStats = stats
		}
	})

	// Custom provisioner override groups
	for provName := range p.config.MetricsSource.Provisioners {
		queries := p.config.GetMetricsQueriesForProvisioner(provName)
		wg.Go(func() {
			stats, groupErr := p.fetchGroup(ctx, provName,
				queries.MetricsAvailableBytesQuery,
				queries.MetricsCapacityBytesQuery,
				queries.MetricsInodesFreeQuery,
				queries.MetricsInodesQuery,
			)
			mu.Lock()
			defer mu.Unlock()
			if groupErr != nil {
				result.GroupErrors = append(result.GroupErrors, *groupErr)
				result.ProvisionerStats[provName] = nil
			} else {
				result.ProvisionerStats[provName] = stats
			}
		})
	}

	wg.Wait()

	return result, nil
}

// fetchGroup runs 4 queries synchronously for a single group.
func (p *PrometheusProvider) fetchGroup(
	ctx context.Context,
	provisioner, availableQuery, capacityQuery, inodesFreeQuery, inodesQuery string,
) (map[types.NamespacedName]VolumeStats, *GroupError) {
	// Bytes queries (available, capacity) are required, on failure the whole group fails.
	// Both queries must succeed for capacity based evaluation
	available, err := p.queryMetric(ctx, availableQuery)
	if err != nil {
		return nil, &GroupError{
			Provisioner: provisioner,
			Reason:      classifyError(err),
			Err:         fmt.Errorf("query %q failed: %w", availableQuery, err),
		}
	}

	capacity, err := p.queryMetric(ctx, capacityQuery)
	if err != nil {
		return nil, &GroupError{
			Provisioner: provisioner,
			Reason:      classifyError(err),
			Err:         fmt.Errorf("query %q failed: %w", capacityQuery, err),
		}
	}

	// Inode queries are optional, on failure the group fallback to bytes queries only evaluation.
	// Both queries must succeed for inode based evaluation
	var inodesFree, inodes map[types.NamespacedName]float64
	inodesFree, err = p.queryMetric(ctx, inodesFreeQuery)
	if err != nil {
		inodesFree = nil
	}
	if inodesFree != nil {
		inodes, err = p.queryMetric(ctx, inodesQuery)
		if err != nil {
			inodesFree = nil
			inodes = nil
		}
	}

	stats := make(map[types.NamespacedName]VolumeStats, len(available))
	for pvcKey, availVal := range available {
		capVal, hasCapacity := capacity[pvcKey]
		if !hasCapacity {
			continue
		}

		vs := VolumeStats{
			AvailableBytes: availVal,
			CapacityBytes:  capVal,
		}

		if inodesFree != nil && inodes != nil {
			if ifVal, hasIF := inodesFree[pvcKey]; hasIF {
				if iVal, hasI := inodes[pvcKey]; hasI {
					vs.InodesFree = &ifVal
					vs.Inodes = &iVal
				}
			}
		}

		stats[pvcKey] = vs
	}

	return stats, nil
}

// queryMetric runs a single Prometheus instant query and extracts "NamespacedName" from result labels.
func (p *PrometheusProvider) queryMetric(ctx context.Context, query string) (map[types.NamespacedName]float64, error) {
	queryCtx, cancel := context.WithTimeout(ctx, time.Duration(p.config.MetricsSource.PrometheusQueryTimeoutSeconds)*time.Second)
	defer cancel()

	result, _, err := p.api.Query(queryCtx, query, time.Now())
	if err != nil {
		return nil, err
	}

	vector, ok := result.(model.Vector)
	if !ok {
		return nil, fmt.Errorf("unexpected result type %T for query %q", result, query)
	}

	parsed := make(map[types.NamespacedName]float64, len(vector))
	for _, sample := range vector {
		ns := string(sample.Metric["namespace"])
		pvc := string(sample.Metric["persistentvolumeclaim"])
		if ns == "" || pvc == "" {
			continue
		}
		parsed[types.NamespacedName{Namespace: ns, Name: pvc}] = float64(sample.Value)
	}

	return parsed, nil
}

func classifyError(err error) GroupErrorReason {
	if _, ok := errors.AsType[net.Error](err); ok {
		return ReasonMetricsServerNotReachable
	}
	return ReasonMetricsUnavailable
}
