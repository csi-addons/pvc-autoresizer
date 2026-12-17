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
	"fmt"

	autoresizev1alpha1 "github.com/csi-addons/pvc-autoresizer/api/v1alpha1"
	"github.com/csi-addons/pvc-autoresizer/internal/metrics"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	quotav1 "github.com/openshift/api/quota/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	testLabelKey    = "env"
	testLabelProd   = "prod"
	testLabelDev    = "dev"
	testCondType    = "TestType"
	testProvisioner = "csi.example.com"
)

var _ = Describe("Runner helpers", func() {
	Describe("computeNewSize", func() {
		It("adds percentage of current size", func() {
			thresholds := &autoresizev1alpha1.ExpansionThresholds{
				IncreasePercentage: 10,
			}
			currentSize := int64(107374182400) // 100Gi
			newSize := computeNewSize(currentSize, thresholds)
			expected := currentSize + currentSize*10/100
			Expect(newSize).To(Equal(expected))
		})

		It("adds absolute increase when set", func() {
			abs := resource.MustParse("50Gi")
			thresholds := &autoresizev1alpha1.ExpansionThresholds{
				IncreasePercentage: 10,
				IncreaseAbsolute:   &abs,
			}
			currentSize := int64(107374182400) // 100Gi
			newSize := computeNewSize(currentSize, thresholds)
			Expect(newSize).To(Equal(currentSize + abs.Value()))
		})

		It("caps at MaxCapacity", func() {
			maxCap := resource.MustParse("110Gi")
			thresholds := &autoresizev1alpha1.ExpansionThresholds{
				IncreasePercentage: 50,
				MaxCapacity:        &maxCap,
			}
			currentSize := int64(107374182400) // 100Gi
			newSize := computeNewSize(currentSize, thresholds)
			Expect(newSize).To(Equal(maxCap.Value()))
		})

		It("returns current size when already at MaxCapacity", func() {
			maxCap := resource.MustParse("100Gi")
			thresholds := &autoresizev1alpha1.ExpansionThresholds{
				IncreasePercentage: 10,
				MaxCapacity:        &maxCap,
			}
			currentSize := int64(107374182400) // 100Gi
			newSize := computeNewSize(currentSize, thresholds)
			Expect(newSize).To(Equal(maxCap.Value()))
		})

		It("handles zero percentage with no absolute (delta=0)", func() {
			thresholds := &autoresizev1alpha1.ExpansionThresholds{
				IncreasePercentage: 0,
			}
			currentSize := int64(107374182400)
			newSize := computeNewSize(currentSize, thresholds)
			Expect(newSize).To(Equal(currentSize))
		})

		It("handles zero absolute increase", func() {
			abs := resource.MustParse("0")
			thresholds := &autoresizev1alpha1.ExpansionThresholds{
				IncreasePercentage: 25,
				IncreaseAbsolute:   &abs,
			}
			currentSize := int64(107374182400)
			newSize := computeNewSize(currentSize, thresholds)
			// "0" quantity is treated as "not set", so percentage is used.
			expected := currentSize + currentSize*25/100
			Expect(newSize).To(Equal(expected))
		})

		It("handles various quantity unit inputs correctly", func() {
			testCases := []struct {
				absStr   string
				expected int64
			}{
				{"1Ki", 1024},
				{"1Mi", 1024 * 1024},
				{"1Gi", 1024 * 1024 * 1024},
				{"1Ti", 1024 * 1024 * 1024 * 1024},
				{"500Mi", 500 * 1024 * 1024},
				{"1500Mi", 1500 * 1024 * 1024},
			}
			for _, tc := range testCases {
				abs := resource.MustParse(tc.absStr)
				thresholds := &autoresizev1alpha1.ExpansionThresholds{
					IncreaseAbsolute: &abs,
				}
				currentSize := int64(0)
				newSize := computeNewSize(currentSize, thresholds)
				Expect(newSize).To(Equal(tc.expected),
					fmt.Sprintf("IncreaseAbsolute=%s should add %d bytes", tc.absStr, tc.expected))
			}
		})

		It("handles MaxCapacity in various units", func() {
			testCases := []struct {
				maxCapStr     string
				expectedBytes int64
			}{
				{"100Mi", 100 * 1024 * 1024},
				{"100Gi", 100 * 1024 * 1024 * 1024},
				{"2Ti", 2 * 1024 * 1024 * 1024 * 1024},
			}
			for _, tc := range testCases {
				maxCap := resource.MustParse(tc.maxCapStr)
				abs := resource.MustParse("10Ti")
				thresholds := &autoresizev1alpha1.ExpansionThresholds{
					IncreaseAbsolute: &abs,
					MaxCapacity:      &maxCap,
				}
				currentSize := int64(1)
				newSize := computeNewSize(currentSize, thresholds)
				Expect(newSize).To(Equal(tc.expectedBytes),
					fmt.Sprintf("MaxCapacity=%s should cap at %d bytes", tc.maxCapStr, tc.expectedBytes))
			}
		})
	})

	Describe("exceedsThreshold", func() {
		It("returns true when space usage exceeds threshold", func() {
			stats := &metrics.VolumeStats{
				CapacityBytes:  100,
				AvailableBytes: 10, // 90% used
			}
			thresholds := &autoresizev1alpha1.ExpansionThresholds{
				UsagePercentage:      80,
				UsageInodePercentage: 80,
			}
			Expect(exceedsThreshold(stats, thresholds)).To(BeTrue())
		})

		It("returns false when space usage is below threshold", func() {
			stats := &metrics.VolumeStats{
				CapacityBytes:  100,
				AvailableBytes: 30, // 70% used
			}
			thresholds := &autoresizev1alpha1.ExpansionThresholds{
				UsagePercentage:      80,
				UsageInodePercentage: 80,
			}
			Expect(exceedsThreshold(stats, thresholds)).To(BeFalse())
		})

		It("returns true when space usage exactly equals threshold", func() {
			stats := &metrics.VolumeStats{
				CapacityBytes:  100,
				AvailableBytes: 20, // 80% used
			}
			thresholds := &autoresizev1alpha1.ExpansionThresholds{
				UsagePercentage:      80,
				UsageInodePercentage: 80,
			}
			Expect(exceedsThreshold(stats, thresholds)).To(BeTrue())
		})

		It("returns true when inode usage exceeds threshold", func() {
			inodes := float64(1000)
			inodesFree := float64(100) // 90% used
			stats := &metrics.VolumeStats{
				CapacityBytes:  100,
				AvailableBytes: 50, // 50% used (below space threshold)
				Inodes:         &inodes,
				InodesFree:     &inodesFree,
			}
			thresholds := &autoresizev1alpha1.ExpansionThresholds{
				UsagePercentage:      80,
				UsageInodePercentage: 80,
			}
			Expect(exceedsThreshold(stats, thresholds)).To(BeTrue())
		})

		It("returns false when inode metrics are nil", func() {
			stats := &metrics.VolumeStats{
				CapacityBytes:  100,
				AvailableBytes: 50, // 50% used
			}
			thresholds := &autoresizev1alpha1.ExpansionThresholds{
				UsagePercentage:      80,
				UsageInodePercentage: 80,
			}
			Expect(exceedsThreshold(stats, thresholds)).To(BeFalse())
		})

		It("ignores inode threshold when total inodes is zero", func() {
			inodes := float64(0)
			inodesFree := float64(0)
			stats := &metrics.VolumeStats{
				CapacityBytes:  100,
				AvailableBytes: 50,
				Inodes:         &inodes,
				InodesFree:     &inodesFree,
			}
			thresholds := &autoresizev1alpha1.ExpansionThresholds{
				UsagePercentage:      80,
				UsageInodePercentage: 80,
			}
			Expect(exceedsThreshold(stats, thresholds)).To(BeFalse())
		})

		It("handles realistic byte values (100Gi volume at 85% usage)", func() {
			capacity := float64(107374182400) // 100Gi
			available := float64(16106127360) // 15Gi available = 85% used
			stats := &metrics.VolumeStats{
				CapacityBytes:  capacity,
				AvailableBytes: available,
			}
			thresholds := &autoresizev1alpha1.ExpansionThresholds{
				UsagePercentage:      80,
				UsageInodePercentage: 80,
			}
			Expect(exceedsThreshold(stats, thresholds)).To(BeTrue())
		})

		It("handles realistic byte values (100Gi volume at 75% usage)", func() {
			capacity := float64(107374182400) // 100Gi
			available := float64(26843545600) // 25Gi available = 75% used
			stats := &metrics.VolumeStats{
				CapacityBytes:  capacity,
				AvailableBytes: available,
			}
			thresholds := &autoresizev1alpha1.ExpansionThresholds{
				UsagePercentage:      80,
				UsageInodePercentage: 80,
			}
			Expect(exceedsThreshold(stats, thresholds)).To(BeFalse())
		})
	})

	Describe("checkQuotaFits", func() {
		It("returns true when no quotas exist", func() {
			delta := resource.MustParse("10Gi")
			Expect(checkQuotaFits(nil, nil, "my-sc", delta)).To(BeTrue())
		})

		It("returns true when quota has headroom", func() {
			quota := &corev1.ResourceQuota{
				Status: corev1.ResourceQuotaStatus{
					Hard: corev1.ResourceList{
						corev1.ResourceRequestsStorage: resource.MustParse("100Gi"),
					},
					Used: corev1.ResourceList{
						corev1.ResourceRequestsStorage: resource.MustParse("80Gi"),
					},
				},
			}
			delta := resource.MustParse("10Gi")
			Expect(checkQuotaFits([]*corev1.ResourceQuota{quota}, nil, "my-sc", delta)).To(BeTrue())
		})

		It("returns false when quota would be exceeded", func() {
			quota := &corev1.ResourceQuota{
				Status: corev1.ResourceQuotaStatus{
					Hard: corev1.ResourceList{
						corev1.ResourceRequestsStorage: resource.MustParse("100Gi"),
					},
					Used: corev1.ResourceList{
						corev1.ResourceRequestsStorage: resource.MustParse("95Gi"),
					},
				},
			}
			delta := resource.MustParse("10Gi")
			Expect(checkQuotaFits([]*corev1.ResourceQuota{quota}, nil, "my-sc", delta)).To(BeFalse())
		})

		It("returns true when delta exactly fills remaining quota", func() {
			quota := &corev1.ResourceQuota{
				Status: corev1.ResourceQuotaStatus{
					Hard: corev1.ResourceList{
						corev1.ResourceRequestsStorage: resource.MustParse("100Gi"),
					},
					Used: corev1.ResourceList{
						corev1.ResourceRequestsStorage: resource.MustParse("90Gi"),
					},
				},
			}
			delta := resource.MustParse("10Gi")
			Expect(checkQuotaFits([]*corev1.ResourceQuota{quota}, nil, "my-sc", delta)).To(BeTrue())
		})

		It("checks StorageClass-scoped quota", func() {
			scKey := corev1.ResourceName("my-sc.storageclass.storage.k8s.io/requests.storage")
			quota := &corev1.ResourceQuota{
				Status: corev1.ResourceQuotaStatus{
					Hard: corev1.ResourceList{scKey: resource.MustParse("50Gi")},
					Used: corev1.ResourceList{scKey: resource.MustParse("45Gi")},
				},
			}
			delta := resource.MustParse("10Gi")
			Expect(checkQuotaFits([]*corev1.ResourceQuota{quota}, nil, "my-sc", delta)).To(BeFalse())
		})

		It("checks ClusterResourceQuota", func() {
			crq := &quotav1.ClusterResourceQuota{
				Status: quotav1.ClusterResourceQuotaStatus{
					Total: corev1.ResourceQuotaStatus{
						Hard: corev1.ResourceList{
							corev1.ResourceRequestsStorage: resource.MustParse("200Gi"),
						},
						Used: corev1.ResourceList{
							corev1.ResourceRequestsStorage: resource.MustParse("195Gi"),
						},
					},
				},
			}
			delta := resource.MustParse("10Gi")
			Expect(checkQuotaFits(nil, []*quotav1.ClusterResourceQuota{crq}, "my-sc", delta)).To(BeFalse())
		})

		It("passes when ClusterResourceQuota has headroom", func() {
			crq := &quotav1.ClusterResourceQuota{
				Status: quotav1.ClusterResourceQuotaStatus{
					Total: corev1.ResourceQuotaStatus{
						Hard: corev1.ResourceList{
							corev1.ResourceRequestsStorage: resource.MustParse("200Gi"),
						},
						Used: corev1.ResourceList{
							corev1.ResourceRequestsStorage: resource.MustParse("100Gi"),
						},
					},
				},
			}
			delta := resource.MustParse("10Gi")
			Expect(checkQuotaFits(nil, []*quotav1.ClusterResourceQuota{crq}, "my-sc", delta)).To(BeTrue())
		})

		It("verifies delta unit conversion: 10Gi quota check with Mi delta", func() {
			quota := &corev1.ResourceQuota{
				Status: corev1.ResourceQuotaStatus{
					Hard: corev1.ResourceList{
						corev1.ResourceRequestsStorage: resource.MustParse("100Gi"),
					},
					Used: corev1.ResourceList{
						corev1.ResourceRequestsStorage: resource.MustParse("95Gi"),
					},
				},
			}
			// 5Gi = 5120Mi, so a delta of 5120Mi should fit exactly
			delta := resource.MustParse("5120Mi")
			Expect(checkQuotaFits([]*corev1.ResourceQuota{quota}, nil, "my-sc", delta)).To(BeTrue())

			// 5121Mi > 5Gi, should not fit
			deltaOver := resource.MustParse("5121Mi")
			Expect(checkQuotaFits([]*corev1.ResourceQuota{quota}, nil, "my-sc", deltaOver)).To(BeFalse())
		})
	})

	Describe("quotaKeyFits", func() {
		It("returns true when key is not in hard limits", func() {
			hard := corev1.ResourceList{}
			used := corev1.ResourceList{}
			delta := resource.MustParse("10Gi")
			Expect(quotaKeyFits(hard, used, corev1.ResourceRequestsStorage, delta)).To(BeTrue())
		})

		It("returns true when delta fits", func() {
			hard := corev1.ResourceList{corev1.ResourceRequestsStorage: resource.MustParse("100Gi")}
			used := corev1.ResourceList{corev1.ResourceRequestsStorage: resource.MustParse("80Gi")}
			delta := resource.MustParse("20Gi")
			Expect(quotaKeyFits(hard, used, corev1.ResourceRequestsStorage, delta)).To(BeTrue())
		})

		It("returns false when delta exceeds", func() {
			hard := corev1.ResourceList{corev1.ResourceRequestsStorage: resource.MustParse("100Gi")}
			used := corev1.ResourceList{corev1.ResourceRequestsStorage: resource.MustParse("80Gi")}
			delta := resource.MustParse("21Gi")
			Expect(quotaKeyFits(hard, used, corev1.ResourceRequestsStorage, delta)).To(BeFalse())
		})

		It("handles mixed units correctly (hard=1Ti, used=500Gi, delta=524Gi)", func() {
			hard := corev1.ResourceList{corev1.ResourceRequestsStorage: resource.MustParse("1Ti")}
			used := corev1.ResourceList{corev1.ResourceRequestsStorage: resource.MustParse("500Gi")}
			delta := resource.MustParse("524Gi")
			Expect(quotaKeyFits(hard, used, corev1.ResourceRequestsStorage, delta)).To(BeTrue())

			deltaOver := resource.MustParse("525Gi")
			Expect(quotaKeyFits(hard, used, corev1.ResourceRequestsStorage, deltaOver)).To(BeFalse())
		})
	})

	Describe("hasActiveResizeError", func() {
		It("returns false when spec <= status (resize completed)", func() {
			pvc := &corev1.PersistentVolumeClaim{
				Spec: corev1.PersistentVolumeClaimSpec{
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceStorage: resource.MustParse("100Gi"),
						},
					},
				},
				Status: corev1.PersistentVolumeClaimStatus{
					Capacity: corev1.ResourceList{
						corev1.ResourceStorage: resource.MustParse("100Gi"),
					},
				},
			}
			Expect(hasActiveResizeError(pvc)).To(BeFalse())
		})

		It("returns true when controller resize error condition is present", func() {
			pvc := &corev1.PersistentVolumeClaim{
				Spec: corev1.PersistentVolumeClaimSpec{
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceStorage: resource.MustParse("200Gi"),
						},
					},
				},
				Status: corev1.PersistentVolumeClaimStatus{
					Capacity: corev1.ResourceList{
						corev1.ResourceStorage: resource.MustParse("100Gi"),
					},
					Conditions: []corev1.PersistentVolumeClaimCondition{
						{
							Type:   corev1.PersistentVolumeClaimControllerResizeError,
							Status: corev1.ConditionTrue,
						},
					},
				},
			}
			Expect(hasActiveResizeError(pvc)).To(BeTrue())
		})

		It("returns true when AllocatedResourceStatuses shows infeasible", func() {
			pvc := &corev1.PersistentVolumeClaim{
				Spec: corev1.PersistentVolumeClaimSpec{
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceStorage: resource.MustParse("200Gi"),
						},
					},
				},
				Status: corev1.PersistentVolumeClaimStatus{
					Capacity: corev1.ResourceList{
						corev1.ResourceStorage: resource.MustParse("100Gi"),
					},
					AllocatedResourceStatuses: map[corev1.ResourceName]corev1.ClaimResourceStatus{
						corev1.ResourceStorage: corev1.PersistentVolumeClaimControllerResizeInfeasible,
					},
				},
			}
			Expect(hasActiveResizeError(pvc)).To(BeTrue())
		})

		It("returns false when spec > status but no error condition", func() {
			pvc := &corev1.PersistentVolumeClaim{
				Spec: corev1.PersistentVolumeClaimSpec{
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceStorage: resource.MustParse("200Gi"),
						},
					},
				},
				Status: corev1.PersistentVolumeClaimStatus{
					Capacity: corev1.ResourceList{
						corev1.ResourceStorage: resource.MustParse("100Gi"),
					},
				},
			}
			Expect(hasActiveResizeError(pvc)).To(BeFalse())
		})
	})

	Describe("hasActiveResizeInProgress", func() {
		It("returns false when spec <= status", func() {
			pvc := &corev1.PersistentVolumeClaim{
				Spec: corev1.PersistentVolumeClaimSpec{
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceStorage: resource.MustParse("100Gi"),
						},
					},
				},
				Status: corev1.PersistentVolumeClaimStatus{
					Capacity: corev1.ResourceList{
						corev1.ResourceStorage: resource.MustParse("100Gi"),
					},
				},
			}
			Expect(hasActiveResizeInProgress(pvc)).To(BeFalse())
		})

		It("returns true when Resizing condition is present and spec > status", func() {
			pvc := &corev1.PersistentVolumeClaim{
				Spec: corev1.PersistentVolumeClaimSpec{
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceStorage: resource.MustParse("200Gi"),
						},
					},
				},
				Status: corev1.PersistentVolumeClaimStatus{
					Capacity: corev1.ResourceList{
						corev1.ResourceStorage: resource.MustParse("100Gi"),
					},
					Conditions: []corev1.PersistentVolumeClaimCondition{
						{
							Type:   corev1.PersistentVolumeClaimResizing,
							Status: corev1.ConditionTrue,
						},
					},
				},
			}
			Expect(hasActiveResizeInProgress(pvc)).To(BeTrue())
		})

		It("returns true when AllocatedResourceStatuses shows in progress", func() {
			pvc := &corev1.PersistentVolumeClaim{
				Spec: corev1.PersistentVolumeClaimSpec{
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceStorage: resource.MustParse("200Gi"),
						},
					},
				},
				Status: corev1.PersistentVolumeClaimStatus{
					Capacity: corev1.ResourceList{
						corev1.ResourceStorage: resource.MustParse("100Gi"),
					},
					AllocatedResourceStatuses: map[corev1.ResourceName]corev1.ClaimResourceStatus{
						corev1.ResourceStorage: corev1.PersistentVolumeClaimControllerResizeInProgress,
					},
				},
			}
			Expect(hasActiveResizeInProgress(pvc)).To(BeTrue())
		})

		It("returns true when FileSystemResizePending is set", func() {
			pvc := &corev1.PersistentVolumeClaim{
				Spec: corev1.PersistentVolumeClaimSpec{
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceStorage: resource.MustParse("200Gi"),
						},
					},
				},
				Status: corev1.PersistentVolumeClaimStatus{
					Capacity: corev1.ResourceList{
						corev1.ResourceStorage: resource.MustParse("100Gi"),
					},
					Conditions: []corev1.PersistentVolumeClaimCondition{
						{
							Type:   corev1.PersistentVolumeClaimFileSystemResizePending,
							Status: corev1.ConditionTrue,
						},
					},
				},
			}
			Expect(hasActiveResizeInProgress(pvc)).To(BeTrue())
		})

		It("returns true when NodeResizePending is set in AllocatedResourceStatuses", func() {
			pvc := &corev1.PersistentVolumeClaim{
				Spec: corev1.PersistentVolumeClaimSpec{
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceStorage: resource.MustParse("200Gi"),
						},
					},
				},
				Status: corev1.PersistentVolumeClaimStatus{
					Capacity: corev1.ResourceList{
						corev1.ResourceStorage: resource.MustParse("100Gi"),
					},
					AllocatedResourceStatuses: map[corev1.ResourceName]corev1.ClaimResourceStatus{
						corev1.ResourceStorage: corev1.PersistentVolumeClaimNodeResizePending,
					},
				},
			}
			Expect(hasActiveResizeInProgress(pvc)).To(BeTrue())
		})
	})

	Describe("hasVolumeModificationInProgress", func() {
		It("returns false when no VolumeModifyingVolume condition", func() {
			pvc := &corev1.PersistentVolumeClaim{}
			Expect(hasVolumeModificationInProgress(pvc)).To(BeFalse())
		})

		It("returns true when VolumeModifyingVolume condition is True", func() {
			pvc := &corev1.PersistentVolumeClaim{
				Status: corev1.PersistentVolumeClaimStatus{
					Conditions: []corev1.PersistentVolumeClaimCondition{
						{
							Type:   corev1.PersistentVolumeClaimVolumeModifyingVolume,
							Status: corev1.ConditionTrue,
						},
					},
				},
			}
			Expect(hasVolumeModificationInProgress(pvc)).To(BeTrue())
		})

		It("returns false when VolumeModifyingVolume condition is False", func() {
			pvc := &corev1.PersistentVolumeClaim{
				Status: corev1.PersistentVolumeClaimStatus{
					Conditions: []corev1.PersistentVolumeClaimCondition{
						{
							Type:   corev1.PersistentVolumeClaimVolumeModifyingVolume,
							Status: corev1.ConditionFalse,
						},
					},
				},
			}
			Expect(hasVolumeModificationInProgress(pvc)).To(BeFalse())
		})
	})

	Describe("sortPolicies", func() {
		It("sorts non-suspended before suspended", func() {
			now := metav1.Now()
			policies := []autoresizev1alpha1.PVCAutoResizePolicy{
				{ObjectMeta: metav1.ObjectMeta{Name: "b", CreationTimestamp: now}, Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{Suspend: true}},
				{ObjectMeta: metav1.ObjectMeta{Name: "a", CreationTimestamp: now}, Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{Suspend: false}},
			}
			sortPolicies(policies)
			Expect(policies[0].Name).To(Equal("a"))
			Expect(policies[1].Name).To(Equal("b"))
		})

		It("sorts by creationTimestamp (oldest first)", func() {
			early := metav1.NewTime(metav1.Now().Add(-10))
			late := metav1.Now()
			policies := []autoresizev1alpha1.PVCAutoResizePolicy{
				{ObjectMeta: metav1.ObjectMeta{Name: "new", CreationTimestamp: late}},
				{ObjectMeta: metav1.ObjectMeta{Name: "old", CreationTimestamp: early}},
			}
			sortPolicies(policies)
			Expect(policies[0].Name).To(Equal("old"))
			Expect(policies[1].Name).To(Equal("new"))
		})

		It("sorts by name as final tiebreaker", func() {
			now := metav1.Now()
			policies := []autoresizev1alpha1.PVCAutoResizePolicy{
				{ObjectMeta: metav1.ObjectMeta{Name: "z-policy", CreationTimestamp: now}},
				{ObjectMeta: metav1.ObjectMeta{Name: "a-policy", CreationTimestamp: now}},
			}
			sortPolicies(policies)
			Expect(policies[0].Name).To(Equal("a-policy"))
			Expect(policies[1].Name).To(Equal("z-policy"))
		})
	})

	Describe("compileTargetSelector", func() {
		It("compiles empty selector (matches everything)", func() {
			cs, err := compileTargetSelector(autoresizev1alpha1.TargetSelector{})
			Expect(err).NotTo(HaveOccurred())
			Expect(cs.matches("anything", nil)).To(BeTrue())
		})

		It("compiles label selector", func() {
			cs, err := compileTargetSelector(autoresizev1alpha1.TargetSelector{
				LabelSelector: &metav1.LabelSelector{
					MatchLabels: map[string]string{testLabelKey: testLabelProd},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(cs.matches("test", map[string]string{testLabelKey: testLabelProd})).To(BeTrue())
			Expect(cs.matches("test", map[string]string{testLabelKey: testLabelDev})).To(BeFalse())
		})

		It("compiles name regex selector", func() {
			regex := "data-.*"
			cs, err := compileTargetSelector(autoresizev1alpha1.TargetSelector{
				NameRegexSelector: &regex,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(cs.matches("data-pvc-1", nil)).To(BeTrue())
			Expect(cs.matches("logs-pvc-1", nil)).To(BeFalse())
		})

		It("anchors regex so partial matches fail", func() {
			regex := "data"
			cs, err := compileTargetSelector(autoresizev1alpha1.TargetSelector{
				NameRegexSelector: &regex,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(cs.matches("data", nil)).To(BeTrue())
			Expect(cs.matches("data-extra", nil)).To(BeFalse())
		})

		It("returns error for invalid label selector", func() {
			_, err := compileTargetSelector(autoresizev1alpha1.TargetSelector{
				LabelSelector: &metav1.LabelSelector{
					MatchExpressions: []metav1.LabelSelectorRequirement{
						{Key: "k", Operator: "InvalidOp"},
					},
				},
			})
			Expect(err).To(HaveOccurred())
		})

		It("returns error for invalid regex", func() {
			regex := "[invalid"
			_, err := compileTargetSelector(autoresizev1alpha1.TargetSelector{
				NameRegexSelector: &regex,
			})
			Expect(err).To(HaveOccurred())
		})
	})

	Describe("setCondition", func() {
		It("adds a new condition", func() {
			conditions := []metav1.Condition{}
			c := metav1.Condition{Type: testCondType, Status: metav1.ConditionTrue, Reason: "TestReason"}
			result := setCondition(conditions, c)
			Expect(result).To(HaveLen(1))
			Expect(result[0].Type).To(Equal(testCondType))
		})

		It("updates an existing condition by Type", func() {
			conditions := []metav1.Condition{
				{Type: testCondType, Status: metav1.ConditionFalse, Reason: "OldReason"},
			}
			c := metav1.Condition{Type: testCondType, Status: metav1.ConditionTrue, Reason: "NewReason"}
			result := setCondition(conditions, c)
			Expect(result).To(HaveLen(1))
			Expect(result[0].Reason).To(Equal("NewReason"))
			Expect(result[0].Status).To(Equal(metav1.ConditionTrue))
		})
	})

	Describe("findGroupError", func() {
		It("returns nil when no errors exist", func() {
			Expect(findGroupError(nil, "prov")).To(BeNil())
		})

		It("finds the matching provisioner error", func() {
			errors := []metrics.GroupError{
				{Provisioner: "other", Reason: metrics.ReasonMetricsUnavailable, Err: fmt.Errorf("fail")},
				{Provisioner: "target", Reason: metrics.ReasonMetricsServerNotReachable, Err: fmt.Errorf("unreachable")},
			}
			ge := findGroupError(errors, "target")
			Expect(ge).NotTo(BeNil())
			Expect(ge.Provisioner).To(Equal("target"))
			Expect(ge.Reason).To(Equal(metrics.ReasonMetricsServerNotReachable))
		})

		It("returns nil when provisioner not found", func() {
			errors := []metrics.GroupError{
				{Provisioner: "other", Reason: metrics.ReasonMetricsUnavailable, Err: fmt.Errorf("fail")},
			}
			Expect(findGroupError(errors, "missing")).To(BeNil())
		})
	})

	Describe("buildCapacityUnknownResults", func() {
		It("builds results for all policies", func() {
			policies := []autoresizev1alpha1.PVCAutoResizePolicy{
				{ObjectMeta: metav1.ObjectMeta{Name: "p1"}},
				{ObjectMeta: metav1.ObjectMeta{Name: "p2"}, Spec: autoresizev1alpha1.PVCAutoResizePolicySpec{Suspend: true}},
			}
			results := buildCapacityUnknownResults(policies, "TestReason")

			Expect(results).To(HaveLen(2))
			Expect(results["p1"].phase).To(Equal(autoresizev1alpha1.PhaseError))
			Expect(results["p2"].phase).To(Equal(autoresizev1alpha1.PhaseSuspended))
			Expect(results["p1"].conditions).To(HaveLen(1))
			Expect(results["p1"].conditions[0].Type).To(Equal(autoresizev1alpha1.ConditionTypeCapacityUnknown))
		})
	})
})
