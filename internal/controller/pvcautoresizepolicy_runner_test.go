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

package controller

import (
	"context"
	"fmt"
	"time"

	autoresizev1alpha1 "github.com/csi-addons/pvc-autoresizer/api/v1alpha1"
	"github.com/csi-addons/pvc-autoresizer/internal/metrics"
	"github.com/csi-addons/pvc-autoresizer/internal/utils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"

	storagev1 "k8s.io/api/storage/v1"
)

// mockMetricsProvider implements metrics.MetricsProvider for testing.
type mockMetricsProvider struct {
	result *metrics.MetricsResult
	err    error
}

func (m *mockMetricsProvider) FetchAllMetrics(_ context.Context) (*metrics.MetricsResult, error) {
	return m.result, m.err
}

func createTestNamespace(ctx context.Context, name string, labels map[string]string) {
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: labels,
		},
	}
	Expect(k8sClient.Create(ctx, ns)).To(Succeed())
}

func createTestStorageClass(ctx context.Context, name, provisioner string, allowExpansion bool) {
	sc := &storagev1.StorageClass{
		ObjectMeta:           metav1.ObjectMeta{Name: name},
		Provisioner:          provisioner,
		AllowVolumeExpansion: &allowExpansion,
	}
	Expect(k8sClient.Create(ctx, sc)).To(Succeed())
}

func createTestPVC(ctx context.Context, name, namespace, scName string, size resource.Quantity) *corev1.PersistentVolumeClaim {
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			StorageClassName: &scName,
			AccessModes:      []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: size,
				},
			},
		},
	}
	Expect(k8sClient.Create(ctx, pvc)).To(Succeed())

	pvc.Status = corev1.PersistentVolumeClaimStatus{
		Phase: corev1.ClaimBound,
		Capacity: corev1.ResourceList{
			corev1.ResourceStorage: size,
		},
	}
	Expect(k8sClient.Status().Update(ctx, pvc)).To(Succeed())

	return pvc
}

func createTestPolicy(ctx context.Context, name, provisioner string) *autoresizev1alpha1.PVCAutoResizePolicy {
	policy := &autoresizev1alpha1.PVCAutoResizePolicy{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
		Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{
			Provisioner: provisioner,
		},
	}
	Expect(k8sClient.Create(ctx, policy)).To(Succeed())
	return policy
}

var _ = Describe("Runner", func() {
	Describe("Trigger", func() {
		It("never blocks, even when called repeatedly", func() {
			r := NewRunner(k8sClient, time.Hour, false, "test-namespace", events.NewFakeRecorder(10))

			done := make(chan struct{})
			go func() {
				defer close(done)
				for range 10 {
					r.Trigger()
				}
			}()

			Eventually(done, time.Second).Should(BeClosed())

			// At most one signal is ever queued, regardless of
			// how many times Trigger() was called.
			Expect(r.trigger).To(HaveLen(1))
		})

		It("coalesces multiple calls into a single pending signal", func() {
			r := NewRunner(k8sClient, time.Hour, false, "test-namespace", events.NewFakeRecorder(10))
			Expect(r.trigger).To(BeEmpty())

			r.Trigger()
			Expect(r.trigger).To(HaveLen(1))

			// Extra calls while one is already pending are dropped, not queued.
			r.Trigger()
			r.Trigger()
			r.Trigger()
			Expect(r.trigger).To(HaveLen(1))

			// Draining it and triggering again.
			<-r.trigger
			Expect(r.trigger).To(BeEmpty())
			r.Trigger()
			Expect(r.trigger).To(HaveLen(1))
		})
	})
})

var _ = Describe("fetchMetricsAndResolveOwnership", func() {
	var (
		runner *Runner
		testNS string
	)

	BeforeEach(func() {
		runner = NewRunner(k8sClient, time.Hour, false, "test-ns", events.NewFakeRecorder(10))
	})

	It("returns CapacityUnknown for all policies when provider is nil", func() {
		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: "p1"}, Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{Provisioner: testProvisioner}},
			{ObjectMeta: metav1.ObjectMeta{Name: "p2"}, Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{Provisioner: testProvisioner}},
		}

		_, policyResults, _, err := runner.fetchMetricsAndResolveOwnership(ctx, nil, policies)

		Expect(err).To(HaveOccurred())
		Expect(policyResults).To(HaveLen(2))
		Expect(policyResults["p1"].phase).To(Equal(autoresizev1alpha1.PhaseError))
		Expect(policyResults["p1"].conditions).To(HaveLen(1))
		Expect(policyResults["p1"].conditions[0].Type).To(Equal(autoresizev1alpha1.ConditionTypeCapacityUnknown))
	})

	It("returns CapacityUnknown when provider returns error", func() {
		provider := &mockMetricsProvider{err: fmt.Errorf("connection refused")}
		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: "p1"}, Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{Provisioner: testProvisioner}},
		}

		_, policyResults, _, err := runner.fetchMetricsAndResolveOwnership(ctx, provider, policies)

		Expect(err).To(HaveOccurred())
		Expect(policyResults["p1"].phase).To(Equal(autoresizev1alpha1.PhaseError))
		Expect(policyResults["p1"].conditions[0].Type).To(Equal(autoresizev1alpha1.ConditionTypeCapacityUnknown))
	})

	It("marks suspended policies as Suspended and skips them", func() {
		provider := &mockMetricsProvider{
			result: &metrics.MetricsResult{
				DefaultStats: map[types.NamespacedName]metrics.VolumeStats{},
			},
		}
		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: "suspended-policy"}, Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{
				Provisioner: testProvisioner,
				Suspend:     true,
			}},
		}

		_, policyResults, _, err := runner.fetchMetricsAndResolveOwnership(ctx, provider, policies)

		Expect(err).NotTo(HaveOccurred())
		Expect(policyResults["suspended-policy"].phase).To(Equal(autoresizev1alpha1.PhaseSuspended))
	})

	It("sets Error phase when provisioner stats are nil (fetch failed)", func() {
		provider := &mockMetricsProvider{
			result: &metrics.MetricsResult{
				DefaultStats: map[types.NamespacedName]metrics.VolumeStats{},
				ProvisionerStats: map[string]map[types.NamespacedName]metrics.VolumeStats{
					testProvisioner: nil,
				},
				GroupErrors: []metrics.GroupError{
					{Provisioner: testProvisioner, Reason: metrics.ReasonMetricsUnavailable, Err: fmt.Errorf("query failed")},
				},
			},
		}
		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: "p1"}, Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{Provisioner: testProvisioner}},
		}

		_, policyResults, _, err := runner.fetchMetricsAndResolveOwnership(ctx, provider, policies)

		Expect(err).NotTo(HaveOccurred())
		Expect(policyResults["p1"].phase).To(Equal(autoresizev1alpha1.PhaseError))
		Expect(policyResults["p1"].conditions[0].Type).To(Equal(autoresizev1alpha1.ConditionTypeCapacityUnknown))
	})

	It("sets Error phase when default stats are nil and provisioner has no override", func() {
		provider := &mockMetricsProvider{
			result: &metrics.MetricsResult{
				DefaultStats:     nil,
				ProvisionerStats: map[string]map[types.NamespacedName]metrics.VolumeStats{},
				GroupErrors: []metrics.GroupError{
					{Provisioner: metrics.DefaultGroup, Reason: metrics.ReasonMetricsServerNotReachable, Err: fmt.Errorf("unreachable")},
				},
			},
		}
		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: "p1"}, Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{Provisioner: testProvisioner}},
		}

		_, policyResults, _, err := runner.fetchMetricsAndResolveOwnership(ctx, provider, policies)

		Expect(err).NotTo(HaveOccurred())
		Expect(policyResults["p1"].phase).To(Equal(autoresizev1alpha1.PhaseError))
	})

	It("matches PVCs and assigns ownership correctly", func() {
		testNS = fmt.Sprintf("fetch-test-ns-%d", time.Now().UnixNano())
		createTestNamespace(ctx, testNS, nil)
		scName := fmt.Sprintf("fetch-test-sc-%d", time.Now().UnixNano())
		createTestStorageClass(ctx, scName, testProvisioner, true)
		pvcSize := resource.MustParse("100Gi")
		createTestPVC(ctx, "test-pvc-1", testNS, scName, pvcSize)

		pvcKey := types.NamespacedName{Namespace: testNS, Name: "test-pvc-1"}
		provider := &mockMetricsProvider{
			result: &metrics.MetricsResult{
				DefaultStats: map[types.NamespacedName]metrics.VolumeStats{
					pvcKey: {CapacityBytes: 107374182400, AvailableBytes: 10737418240},
				},
			},
		}

		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: "policy-a", CreationTimestamp: metav1.Now()},
				Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{Provisioner: testProvisioner}},
		}

		_, policyResults, ownershipResults, err := runner.fetchMetricsAndResolveOwnership(ctx, provider, policies)

		Expect(err).NotTo(HaveOccurred())
		Expect(ownershipResults[pvcKey]).To(Equal("policy-a"))
		Expect(policyResults["policy-a"].matchedPVCsCount).To(Equal(int32(1)))
		Expect(policyResults["policy-a"].phase).To(Equal(autoresizev1alpha1.PhaseReady))
	})

	It("tracks duplicates when PVC is targeted by multiple policies", func() {
		testNS = fmt.Sprintf("dup-test-ns-%d", time.Now().UnixNano())
		createTestNamespace(ctx, testNS, nil)
		scName := fmt.Sprintf("dup-test-sc-%d", time.Now().UnixNano())
		createTestStorageClass(ctx, scName, "csi.dup.com", true)
		pvcSize := resource.MustParse("50Gi")
		createTestPVC(ctx, "dup-pvc", testNS, scName, pvcSize)

		pvcKey := types.NamespacedName{Namespace: testNS, Name: "dup-pvc"}
		provider := &mockMetricsProvider{
			result: &metrics.MetricsResult{
				DefaultStats: map[types.NamespacedName]metrics.VolumeStats{
					pvcKey: {CapacityBytes: 53687091200, AvailableBytes: 5368709120},
				},
			},
		}

		now := metav1.Now()
		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: "earlier-policy", CreationTimestamp: now},
				Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{Provisioner: "csi.dup.com"}},
			{ObjectMeta: metav1.ObjectMeta{Name: "later-policy", CreationTimestamp: now},
				Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{Provisioner: "csi.dup.com"}},
		}

		_, policyResults, ownershipResults, err := runner.fetchMetricsAndResolveOwnership(ctx, provider, policies)

		Expect(err).NotTo(HaveOccurred())
		Expect(ownershipResults[pvcKey]).To(Equal("earlier-policy"))
		Expect(policyResults["earlier-policy"].matchedPVCsCount).To(Equal(int32(1)))
		Expect(policyResults["later-policy"].duplicatePVCsCount).To(Equal(int32(1)))
		Expect(policyResults["later-policy"].phase).To(Equal(autoresizev1alpha1.PhaseDuplicate))
	})

	It("skips PVCs whose StorageClass does not allow expansion", func() {
		testNS = fmt.Sprintf("noexp-test-ns-%d", time.Now().UnixNano())
		createTestNamespace(ctx, testNS, nil)
		scName := fmt.Sprintf("noexp-test-sc-%d", time.Now().UnixNano())
		createTestStorageClass(ctx, scName, "csi.noexp.com", false)
		pvcSize := resource.MustParse("10Gi")
		createTestPVC(ctx, "noexp-pvc", testNS, scName, pvcSize)

		pvcKey := types.NamespacedName{Namespace: testNS, Name: "noexp-pvc"}
		provider := &mockMetricsProvider{
			result: &metrics.MetricsResult{
				DefaultStats: map[types.NamespacedName]metrics.VolumeStats{
					pvcKey: {CapacityBytes: 10737418240, AvailableBytes: 1073741824},
				},
			},
		}

		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: "noexp-policy", CreationTimestamp: metav1.Now()},
				Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{Provisioner: "csi.noexp.com"}},
		}

		_, policyResults, ownershipResults, err := runner.fetchMetricsAndResolveOwnership(ctx, provider, policies)

		Expect(err).NotTo(HaveOccurred())
		Expect(ownershipResults).To(BeEmpty())
		Expect(policyResults["noexp-policy"].matchedPVCsCount).To(Equal(int32(0)))
	})

	It("sets Error phase for invalid namespace selector", func() {
		provider := &mockMetricsProvider{
			result: &metrics.MetricsResult{
				DefaultStats: map[types.NamespacedName]metrics.VolumeStats{},
			},
		}
		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: "bad-selector"},
				Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{
					Provisioner: testProvisioner,
					Selectors: autoresizev1alpha1.Selectors{
						Namespace: autoresizev1alpha1.TargetSelector{
							LabelSelector: &metav1.LabelSelector{
								MatchExpressions: []metav1.LabelSelectorRequirement{
									{Key: "k", Operator: "BadOp"},
								},
							},
						},
					},
				}},
		}

		_, policyResults, _, err := runner.fetchMetricsAndResolveOwnership(ctx, provider, policies)

		Expect(err).NotTo(HaveOccurred())
		Expect(policyResults["bad-selector"].phase).To(Equal(autoresizev1alpha1.PhaseError))
		Expect(policyResults["bad-selector"].conditions[0].Type).To(Equal(autoresizev1alpha1.ConditionTypeInvalidSelector))
	})

	It("sets Error phase for invalid PVC name regex selector", func() {
		provider := &mockMetricsProvider{
			result: &metrics.MetricsResult{
				DefaultStats: map[types.NamespacedName]metrics.VolumeStats{},
			},
		}
		invalidRegex := "[invalid"
		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: "bad-regex"},
				Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{
					Provisioner: testProvisioner,
					Selectors: autoresizev1alpha1.Selectors{
						PersistentVolumeClaim: autoresizev1alpha1.TargetSelector{
							NameRegexSelector: &invalidRegex,
						},
					},
				}},
		}

		_, policyResults, _, err := runner.fetchMetricsAndResolveOwnership(ctx, provider, policies)

		Expect(err).NotTo(HaveOccurred())
		Expect(policyResults["bad-regex"].phase).To(Equal(autoresizev1alpha1.PhaseError))
		Expect(policyResults["bad-regex"].conditions[0].Type).To(Equal(autoresizev1alpha1.ConditionTypeInvalidSelector))
	})

	It("filters PVCs by namespace label selector", func() {
		matchNS := fmt.Sprintf("label-match-ns-%d", time.Now().UnixNano())
		noMatchNS := fmt.Sprintf("label-nomatch-ns-%d", time.Now().UnixNano())
		createTestNamespace(ctx, matchNS, map[string]string{testLabelKey: testLabelProd})
		createTestNamespace(ctx, noMatchNS, map[string]string{testLabelKey: testLabelDev})

		scName := fmt.Sprintf("label-test-sc-%d", time.Now().UnixNano())
		createTestStorageClass(ctx, scName, "csi.label.com", true)

		pvcSize := resource.MustParse("10Gi")
		createTestPVC(ctx, "match-pvc", matchNS, scName, pvcSize)
		createTestPVC(ctx, "nomatch-pvc", noMatchNS, scName, pvcSize)

		matchKey := types.NamespacedName{Namespace: matchNS, Name: "match-pvc"}
		noMatchKey := types.NamespacedName{Namespace: noMatchNS, Name: "nomatch-pvc"}
		provider := &mockMetricsProvider{
			result: &metrics.MetricsResult{
				DefaultStats: map[types.NamespacedName]metrics.VolumeStats{
					matchKey:   {CapacityBytes: 10737418240, AvailableBytes: 1073741824},
					noMatchKey: {CapacityBytes: 10737418240, AvailableBytes: 1073741824},
				},
			},
		}

		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: "label-policy", CreationTimestamp: metav1.Now()},
				Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{
					Provisioner: "csi.label.com",
					Selectors: autoresizev1alpha1.Selectors{
						Namespace: autoresizev1alpha1.TargetSelector{
							LabelSelector: &metav1.LabelSelector{
								MatchLabels: map[string]string{testLabelKey: testLabelProd},
							},
						},
					},
				}},
		}

		_, policyResults, ownershipResults, err := runner.fetchMetricsAndResolveOwnership(ctx, provider, policies)

		Expect(err).NotTo(HaveOccurred())
		Expect(ownershipResults).To(HaveKey(matchKey))
		Expect(ownershipResults).NotTo(HaveKey(noMatchKey))
		Expect(policyResults["label-policy"].matchedPVCsCount).To(Equal(int32(1)))
	})
})

var _ = Describe("processOwnedPVCs", func() {
	var runner *Runner

	BeforeEach(func() {
		runner = NewRunner(k8sClient, time.Hour, false, "test-ns", events.NewFakeRecorder(10))
	})

	It("does nothing when ownershipResults is empty", func() {
		policyResults := map[string]*policyResult{"p1": {phase: autoresizev1alpha1.PhaseReady}}
		runner.processOwnedPVCs(ctx, utils.GetDefaultConfig(),
			&metrics.MetricsResult{}, policyResults, map[types.NamespacedName]string{},
			[]autoresizev1alpha1.PVCAutoResizePolicy{})
		Expect(policyResults["p1"].errorPVCsCount).To(Equal(int32(0)))
		Expect(policyResults["p1"].matchedPVCsCount).To(Equal(int32(0)))
	})

	It("does nothing when metricsResult is nil", func() {
		policyResults := map[string]*policyResult{"p1": {phase: autoresizev1alpha1.PhaseReady}}
		ownership := map[types.NamespacedName]string{
			{Namespace: "ns", Name: "pvc"}: "p1",
		}
		runner.processOwnedPVCs(ctx, utils.GetDefaultConfig(),
			nil, policyResults, ownership,
			[]autoresizev1alpha1.PVCAutoResizePolicy{})
		Expect(policyResults["p1"].errorPVCsCount).To(Equal(int32(0)))
		Expect(policyResults["p1"].matchedPVCsCount).To(Equal(int32(0)))
	})

	It("resizes a PVC that exceeds threshold", func() {
		testNS := fmt.Sprintf("resize-ns-%d", time.Now().UnixNano())
		createTestNamespace(ctx, testNS, nil)
		scName := fmt.Sprintf("resize-sc-%d", time.Now().UnixNano())
		createTestStorageClass(ctx, scName, "csi.resize.com", true)
		pvcSize := resource.MustParse("100Gi")
		createTestPVC(ctx, "resize-pvc", testNS, scName, pvcSize)

		pvcKey := types.NamespacedName{Namespace: testNS, Name: "resize-pvc"}
		policyName := "resize-policy"

		metricsResult := &metrics.MetricsResult{
			DefaultStats: map[types.NamespacedName]metrics.VolumeStats{
				pvcKey: {CapacityBytes: 107374182400, AvailableBytes: 5368709120}, // 95% used
			},
		}

		policyResults := map[string]*policyResult{
			policyName: {phase: autoresizev1alpha1.PhaseReady, matchedPVCsCount: 1},
		}
		ownershipResults := map[types.NamespacedName]string{
			pvcKey: policyName,
		}
		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: policyName},
				Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{
					Provisioner: "csi.resize.com",
					ExpansionThresholds: autoresizev1alpha1.ExpansionThresholds{
						UsagePercentage:      80,
						UsageInodePercentage: 80,
						IncreasePercentage:   10,
					},
				}},
		}

		runner.processOwnedPVCs(ctx, utils.GetDefaultConfig(),
			metricsResult, policyResults, ownershipResults, policies)

		updatedPVC := &corev1.PersistentVolumeClaim{}
		Expect(k8sClient.Get(ctx, pvcKey, updatedPVC)).To(Succeed())

		newStorage := updatedPVC.Spec.Resources.Requests[corev1.ResourceStorage]
		Expect(newStorage.Cmp(pvcSize)).To(Equal(1)) // new size > old size
		Expect(updatedPVC.Annotations[autoresizev1alpha1.AnnotationResizePending]).To(Equal("true"))
		Expect(updatedPVC.Annotations[autoresizev1alpha1.AnnotationOwningResizePolicy]).To(Equal(policyName))
	})

	It("sets owning-resize-policy annotation without resize when below threshold", func() {
		testNS := fmt.Sprintf("below-ns-%d", time.Now().UnixNano())
		createTestNamespace(ctx, testNS, nil)
		scName := fmt.Sprintf("below-sc-%d", time.Now().UnixNano())
		createTestStorageClass(ctx, scName, "csi.below.com", true)
		pvcSize := resource.MustParse("100Gi")
		createTestPVC(ctx, "below-pvc", testNS, scName, pvcSize)

		pvcKey := types.NamespacedName{Namespace: testNS, Name: "below-pvc"}
		policyName := "below-policy"

		metricsResult := &metrics.MetricsResult{
			DefaultStats: map[types.NamespacedName]metrics.VolumeStats{
				pvcKey: {CapacityBytes: 107374182400, AvailableBytes: 53687091200}, // 50% used
			},
		}

		policyResults := map[string]*policyResult{
			policyName: {phase: autoresizev1alpha1.PhaseReady, matchedPVCsCount: 1},
		}
		ownershipResults := map[types.NamespacedName]string{pvcKey: policyName}
		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: policyName},
				Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{
					Provisioner: "csi.below.com",
					ExpansionThresholds: autoresizev1alpha1.ExpansionThresholds{
						UsagePercentage:      80,
						UsageInodePercentage: 80,
						IncreasePercentage:   10,
					},
				}},
		}

		runner.processOwnedPVCs(ctx, utils.GetDefaultConfig(),
			metricsResult, policyResults, ownershipResults, policies)

		updatedPVC := &corev1.PersistentVolumeClaim{}
		Expect(k8sClient.Get(ctx, pvcKey, updatedPVC)).To(Succeed())

		Expect(updatedPVC.Spec.Resources.Requests[corev1.ResourceStorage]).To(Equal(pvcSize))
		Expect(updatedPVC.Annotations[autoresizev1alpha1.AnnotationOwningResizePolicy]).To(Equal(policyName))
		Expect(updatedPVC.Annotations).NotTo(HaveKey(autoresizev1alpha1.AnnotationResizePending))
	})

	It("increments maxCapacityReachedPVCsCount when at max capacity", func() {
		testNS := fmt.Sprintf("maxcap-ns-%d", time.Now().UnixNano())
		createTestNamespace(ctx, testNS, nil)
		scName := fmt.Sprintf("maxcap-sc-%d", time.Now().UnixNano())
		createTestStorageClass(ctx, scName, "csi.maxcap.com", true)
		pvcSize := resource.MustParse("100Gi")
		createTestPVC(ctx, "maxcap-pvc", testNS, scName, pvcSize)

		pvcKey := types.NamespacedName{Namespace: testNS, Name: "maxcap-pvc"}
		policyName := "maxcap-policy"
		maxCap := resource.MustParse("100Gi")

		metricsResult := &metrics.MetricsResult{
			DefaultStats: map[types.NamespacedName]metrics.VolumeStats{
				// 100Gi capacity, 5Gi available = 95% used
				pvcKey: {CapacityBytes: 107374182400, AvailableBytes: 5368709120},
			},
		}

		policyResults := map[string]*policyResult{
			policyName: {phase: autoresizev1alpha1.PhaseReady, matchedPVCsCount: 1},
		}
		ownershipResults := map[types.NamespacedName]string{pvcKey: policyName}
		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: policyName},
				Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{
					Provisioner: "csi.maxcap.com",
					ExpansionThresholds: autoresizev1alpha1.ExpansionThresholds{
						UsagePercentage:      80,
						UsageInodePercentage: 80,
						IncreasePercentage:   10,
						MaxCapacity:          &maxCap,
					},
				}},
		}

		runner.processOwnedPVCs(ctx, utils.GetDefaultConfig(),
			metricsResult, policyResults, ownershipResults, policies)

		Expect(policyResults[policyName].maxCapacityReachedPVCsCount).To(Equal(int32(1)))
	})

	It("increments errorPVCsCount when PVC has active resize error", func() {
		testNS := fmt.Sprintf("err-ns-%d", time.Now().UnixNano())
		createTestNamespace(ctx, testNS, nil)
		scName := fmt.Sprintf("err-sc-%d", time.Now().UnixNano())
		createTestStorageClass(ctx, scName, "csi.err.com", true)
		pvcSize := resource.MustParse("100Gi")
		pvc := createTestPVC(ctx, "err-pvc", testNS, scName, pvcSize)

		pvc.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("50Gi")}
		pvc.Status.Conditions = []corev1.PersistentVolumeClaimCondition{
			{Type: corev1.PersistentVolumeClaimControllerResizeError, Status: corev1.ConditionTrue},
		}
		Expect(k8sClient.Status().Update(ctx, pvc)).To(Succeed())

		pvcKey := types.NamespacedName{Namespace: testNS, Name: "err-pvc"}
		policyName := "err-policy"

		metricsResult := &metrics.MetricsResult{
			DefaultStats: map[types.NamespacedName]metrics.VolumeStats{
				pvcKey: {CapacityBytes: 53687091200, AvailableBytes: 5368709120},
			},
		}

		policyResults := map[string]*policyResult{
			policyName: {phase: autoresizev1alpha1.PhaseReady, matchedPVCsCount: 1},
		}
		ownershipResults := map[types.NamespacedName]string{pvcKey: policyName}
		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: policyName},
				Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{
					Provisioner: "csi.err.com",
					ExpansionThresholds: autoresizev1alpha1.ExpansionThresholds{
						UsagePercentage:      80,
						UsageInodePercentage: 80,
						IncreasePercentage:   10,
					},
				}},
		}

		runner.processOwnedPVCs(ctx, utils.GetDefaultConfig(),
			metricsResult, policyResults, ownershipResults, policies)

		Expect(policyResults[policyName].errorPVCsCount).To(Equal(int32(1)))
		Expect(policyResults[policyName].conditions).To(HaveLen(1))
		Expect(policyResults[policyName].conditions[0].Type).To(Equal(autoresizev1alpha1.ConditionTypeResizeFailed))
	})

	It("skips PVC when resize is in progress", func() {
		testNS := fmt.Sprintf("inprog-ns-%d", time.Now().UnixNano())
		createTestNamespace(ctx, testNS, nil)
		scName := fmt.Sprintf("inprog-sc-%d", time.Now().UnixNano())
		createTestStorageClass(ctx, scName, "csi.inprog.com", true)
		pvcSize := resource.MustParse("200Gi")
		pvc := createTestPVC(ctx, "inprog-pvc", testNS, scName, pvcSize)

		pvc.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("100Gi")}
		pvc.Status.Conditions = []corev1.PersistentVolumeClaimCondition{
			{Type: corev1.PersistentVolumeClaimResizing, Status: corev1.ConditionTrue},
		}
		Expect(k8sClient.Status().Update(ctx, pvc)).To(Succeed())

		pvcKey := types.NamespacedName{Namespace: testNS, Name: "inprog-pvc"}
		policyName := "inprog-policy"

		metricsResult := &metrics.MetricsResult{
			DefaultStats: map[types.NamespacedName]metrics.VolumeStats{
				pvcKey: {CapacityBytes: 107374182400, AvailableBytes: 5368709120},
			},
		}

		policyResults := map[string]*policyResult{
			policyName: {phase: autoresizev1alpha1.PhaseReady, matchedPVCsCount: 1},
		}
		ownershipResults := map[types.NamespacedName]string{pvcKey: policyName}
		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: policyName},
				Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{
					Provisioner: "csi.inprog.com",
					ExpansionThresholds: autoresizev1alpha1.ExpansionThresholds{
						UsagePercentage:      80,
						UsageInodePercentage: 80,
						IncreasePercentage:   10,
					},
				}},
		}

		runner.processOwnedPVCs(ctx, utils.GetDefaultConfig(),
			metricsResult, policyResults, ownershipResults, policies)

		// PVC should not be resized further and no error should be recorded.
		Expect(policyResults[policyName].errorPVCsCount).To(Equal(int32(0)))
		Expect(policyResults[policyName].maxCapacityReachedPVCsCount).To(Equal(int32(0)))
	})

	It("clears resize-pending annotation on resize completion", func() {
		testNS := fmt.Sprintf("complete-ns-%d", time.Now().UnixNano())
		createTestNamespace(ctx, testNS, nil)
		scName := fmt.Sprintf("complete-sc-%d", time.Now().UnixNano())
		createTestStorageClass(ctx, scName, "csi.complete.com", true)
		pvcSize := resource.MustParse("110Gi")
		pvc := createTestPVC(ctx, "complete-pvc", testNS, scName, pvcSize)

		patch := client.MergeFrom(pvc.DeepCopy())
		pvc.Annotations = map[string]string{
			autoresizev1alpha1.AnnotationResizePending:      "true",
			autoresizev1alpha1.AnnotationOwningResizePolicy: "complete-policy",
		}
		Expect(k8sClient.Patch(ctx, pvc, patch)).To(Succeed())

		pvcKey := types.NamespacedName{Namespace: testNS, Name: "complete-pvc"}
		policyName := "complete-policy"

		metricsResult := &metrics.MetricsResult{
			DefaultStats: map[types.NamespacedName]metrics.VolumeStats{
				pvcKey: {CapacityBytes: 118111600640, AvailableBytes: 59055800320},
			},
		}

		policyResults := map[string]*policyResult{
			policyName: {phase: autoresizev1alpha1.PhaseReady, matchedPVCsCount: 1},
		}
		ownershipResults := map[types.NamespacedName]string{pvcKey: policyName}
		policies := []autoresizev1alpha1.PVCAutoResizePolicy{
			{ObjectMeta: metav1.ObjectMeta{Name: policyName},
				Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{
					Provisioner: "csi.complete.com",
					ExpansionThresholds: autoresizev1alpha1.ExpansionThresholds{
						UsagePercentage:      80,
						UsageInodePercentage: 80,
						IncreasePercentage:   10,
					},
				}},
		}

		runner.processOwnedPVCs(ctx, utils.GetDefaultConfig(),
			metricsResult, policyResults, ownershipResults, policies)

		updatedPVC := &corev1.PersistentVolumeClaim{}
		Expect(k8sClient.Get(ctx, pvcKey, updatedPVC)).To(Succeed())
		Expect(updatedPVC.Annotations).NotTo(HaveKey(autoresizev1alpha1.AnnotationResizePending))
	})
})

var _ = Describe("updatePolicyStatuses", func() {
	var runner *Runner

	BeforeEach(func() {
		runner = NewRunner(k8sClient, time.Hour, false, "test-ns", events.NewFakeRecorder(10))
	})

	It("updates policy status with counts, phase, and conditions", func() {
		policy := createTestPolicy(ctx, fmt.Sprintf("status-policy-%d", time.Now().UnixNano()), testProvisioner)

		policyResults := map[string]*policyResult{
			policy.Name: {
				phase:                       autoresizev1alpha1.PhaseReady,
				matchedPVCsCount:            5,
				maxCapacityReachedPVCsCount: 1,
				errorPVCsCount:              2,
				conditions: []metav1.Condition{
					newResizeFailedCondition(2, 5),
				},
			},
		}

		runner.updatePolicyStatuses(ctx,
			[]autoresizev1alpha1.PVCAutoResizePolicy{*policy},
			policyResults)

		updatedPolicy := &autoresizev1alpha1.PVCAutoResizePolicy{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: policy.Name}, updatedPolicy)).To(Succeed())

		Expect(updatedPolicy.Status.Phase).To(Equal(autoresizev1alpha1.PhaseReady))
		Expect(updatedPolicy.Status.MatchedPVCsCount).To(Equal(int32(5)))
		Expect(updatedPolicy.Status.MaxCapacityReachedPVCsCount).To(Equal(int32(1)))
		Expect(updatedPolicy.Status.ErrorPVCsCount).To(Equal(int32(2)))
		Expect(updatedPolicy.Status.LastReconcileTime).NotTo(BeNil())
		Expect(updatedPolicy.Status.ObservedGeneration).To(Equal(policy.Generation))
		Expect(updatedPolicy.Status.Conditions).To(HaveLen(1))
		Expect(updatedPolicy.Status.Conditions[0].Type).To(Equal(autoresizev1alpha1.ConditionTypeResizeFailed))
	})

	It("removes stale conditions that were not set in the current tick", func() {
		policy := createTestPolicy(ctx, fmt.Sprintf("stale-policy-%d", time.Now().UnixNano()), "csi.stale.com")

		policyResults := map[string]*policyResult{
			policy.Name: {
				phase:            autoresizev1alpha1.PhaseError,
				matchedPVCsCount: 0,
				conditions: []metav1.Condition{
					newCapacityUnknownCondition("TestReason"),
				},
			},
		}

		runner.updatePolicyStatuses(ctx,
			[]autoresizev1alpha1.PVCAutoResizePolicy{*policy},
			policyResults)

		updatedPolicy := &autoresizev1alpha1.PVCAutoResizePolicy{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: policy.Name}, updatedPolicy)).To(Succeed())
		Expect(updatedPolicy.Status.Conditions).To(HaveLen(1))
		Expect(updatedPolicy.Status.Conditions[0].Type).To(Equal(autoresizev1alpha1.ConditionTypeCapacityUnknown))

		policyResults2 := map[string]*policyResult{
			policy.Name: {
				phase:            autoresizev1alpha1.PhaseReady,
				matchedPVCsCount: 3,
				conditions:       []metav1.Condition{},
			},
		}

		runner.updatePolicyStatuses(ctx,
			[]autoresizev1alpha1.PVCAutoResizePolicy{*updatedPolicy},
			policyResults2)

		refreshedPolicy := &autoresizev1alpha1.PVCAutoResizePolicy{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: policy.Name}, refreshedPolicy)).To(Succeed())
		Expect(refreshedPolicy.Status.Phase).To(Equal(autoresizev1alpha1.PhaseReady))
		Expect(refreshedPolicy.Status.MatchedPVCsCount).To(Equal(int32(3)))
		Expect(refreshedPolicy.Status.Conditions).To(BeEmpty())
	})

	It("sets observedGeneration from current policy generation", func() {
		policy := createTestPolicy(ctx, fmt.Sprintf("gen-policy-%d", time.Now().UnixNano()), "csi.gen.com")

		policyResults := map[string]*policyResult{
			policy.Name: {phase: autoresizev1alpha1.PhaseReady, matchedPVCsCount: 1},
		}

		runner.updatePolicyStatuses(ctx,
			[]autoresizev1alpha1.PVCAutoResizePolicy{*policy},
			policyResults)

		updatedPolicy := &autoresizev1alpha1.PVCAutoResizePolicy{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: policy.Name}, updatedPolicy)).To(Succeed())
		Expect(updatedPolicy.Status.ObservedGeneration).To(Equal(policy.Generation))
	})

	It("skips policies with no result", func() {
		policy := createTestPolicy(ctx, fmt.Sprintf("skip-policy-%d", time.Now().UnixNano()), "csi.skip.com")

		policyResults := map[string]*policyResult{}

		runner.updatePolicyStatuses(ctx,
			[]autoresizev1alpha1.PVCAutoResizePolicy{*policy},
			policyResults)

		updatedPolicy := &autoresizev1alpha1.PVCAutoResizePolicy{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: policy.Name}, updatedPolicy)).To(Succeed())
		Expect(updatedPolicy.Status.Phase).To(BeEmpty())
	})
})
