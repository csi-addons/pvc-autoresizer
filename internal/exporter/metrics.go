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

package exporter

import (
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

const (
	ReasonMaxCapacityReached = "MaxCapacityReached"
	ReasonResizeFailed       = "ResizeFailed"
	ReasonDuplicate          = "Duplicate"
)

type Exporter struct {
	UnresizablePVCs *prometheus.GaugeVec
}

// NewExporter creates exporter metrics and registers them with
// controller-runtime's metrics.Registry.
func NewExporter() *Exporter {
	e := &Exporter{
		UnresizablePVCs: prometheus.NewGaugeVec(
			prometheus.GaugeOpts{
				Name: "pvc_autoresizer_policy_unresizable_pvcs",
				Help: "Number of PVCs that this policy cannot resize, labeled by reason",
			},
			[]string{"policy", "reason"},
		),
	}
	metrics.Registry.MustRegister(e.UnresizablePVCs)
	return e
}
