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
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

var testExporter = NewExporter()

func TestNewExporter(t *testing.T) {
	if testExporter == nil {
		t.Fatal("expected non-nil exporter")
	}
	if testExporter.UnresizablePVCs == nil {
		t.Fatal("expected non-nil UnresizablePVCs gauge vec")
	}
}

func TestUnresizablePVCsGaugeVec(t *testing.T) {
	testExporter.UnresizablePVCs.Reset()

	testExporter.UnresizablePVCs.WithLabelValues("policy-a", ReasonMaxCapacityReached).Set(3)
	testExporter.UnresizablePVCs.WithLabelValues("policy-a", ReasonResizeFailed).Set(1)
	testExporter.UnresizablePVCs.WithLabelValues("policy-b", ReasonDuplicate).Set(5)

	expected := `
		# HELP pvc_autoresizer_policy_unresizable_pvcs Number of PVCs that this policy cannot resize, labeled by reason
		# TYPE pvc_autoresizer_policy_unresizable_pvcs gauge
		pvc_autoresizer_policy_unresizable_pvcs{policy="policy-a",reason="MaxCapacityReached"} 3
		pvc_autoresizer_policy_unresizable_pvcs{policy="policy-a",reason="ResizeFailed"} 1
		pvc_autoresizer_policy_unresizable_pvcs{policy="policy-b",reason="Duplicate"} 5
	`
	if err := testutil.CollectAndCompare(testExporter.UnresizablePVCs, strings.NewReader(expected)); err != nil {
		t.Errorf("unexpected metric output: %v", err)
	}

	testExporter.UnresizablePVCs.Reset()
	if count := testutil.CollectAndCount(testExporter.UnresizablePVCs); count != 0 {
		t.Errorf("expected 0 metrics after reset, got %d", count)
	}
}
