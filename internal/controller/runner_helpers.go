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
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"time"

	autoresizev1alpha1 "github.com/csi-addons/pvc-autoresizer/api/v1alpha1"
	"github.com/csi-addons/pvc-autoresizer/internal/metrics"
	quotav1 "github.com/openshift/api/quota/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
)

var knownConditionTypes = []string{
	autoresizev1alpha1.ConditionTypeCapacityUnknown,
	autoresizev1alpha1.ConditionTypeResizeFailed,
	autoresizev1alpha1.ConditionTypeDuplicatePolicy,
	autoresizev1alpha1.ConditionTypeInvalidSelector,
}

// compiledSelector holds pre-compiled label selector and name regex for efficient matching.
type compiledSelector struct {
	labelSelector labels.Selector
	nameRegex     *regexp.Regexp
}

func (cs *compiledSelector) matches(name string, lbls labels.Set) bool {
	if cs == nil {
		return true
	}
	if cs.labelSelector != nil && !cs.labelSelector.Matches(lbls) {
		return false
	}
	if cs.nameRegex != nil && !cs.nameRegex.MatchString(name) {
		return false
	}
	return true
}

// buildCapacityUnknownResults creates policyResults for all policies when metrics
// are completely unavailable.
func buildCapacityUnknownResults(
	policies []autoresizev1alpha1.PVCAutoResizePolicy,
	reason string,
) map[string]*policyResult {
	results := make(map[string]*policyResult, len(policies))
	for i := range policies {
		results[policies[i].Name] = &policyResult{
			phase: determinePolicyPhase(policies[i].Spec.Suspend, true, false),
			conditions: []metav1.Condition{
				newCapacityUnknownCondition(reason),
			},
		}
	}
	return results
}

func newCapacityUnknownCondition(reason string) metav1.Condition {
	return metav1.Condition{
		Type:               autoresizev1alpha1.ConditionTypeCapacityUnknown,
		Status:             metav1.ConditionTrue,
		Reason:             reason,
		Message:            "Failed to fetch volume capacity metrics",
		LastTransitionTime: metav1.NewTime(time.Now()),
	}
}

func newInvalidSelectorCondition(selectorType string, err error) metav1.Condition {
	return metav1.Condition{
		Type:               autoresizev1alpha1.ConditionTypeInvalidSelector,
		Status:             metav1.ConditionTrue,
		Reason:             "InvalidSelector",
		Message:            fmt.Sprintf("%s selector is invalid: %v", selectorType, err),
		LastTransitionTime: metav1.NewTime(time.Now()),
	}
}

func newDuplicatePolicyCondition(duplicateCount, selectorMatchedCount int32) metav1.Condition {
	return metav1.Condition{
		Type:               autoresizev1alpha1.ConditionTypeDuplicatePolicy,
		Status:             metav1.ConditionTrue,
		Reason:             "OverlappingPVCs",
		Message:            fmt.Sprintf("%d of %d selector-matched PVCs are already owned by another policy", duplicateCount, selectorMatchedCount),
		LastTransitionTime: metav1.NewTime(time.Now()),
	}
}

// determinePolicyPhase returns the policy phase.
func determinePolicyPhase(suspended, hasError, hasDuplicates bool) string {
	if suspended {
		return autoresizev1alpha1.PhaseSuspended
	}
	if hasError {
		return autoresizev1alpha1.PhaseError
	}
	if hasDuplicates {
		return autoresizev1alpha1.PhaseDuplicate
	}
	return autoresizev1alpha1.PhaseReady
}

// sortPolicies sorts policies by ownership priority:
// non-suspended first, then creationTimestamp, then name as a fallback.
func sortPolicies(policies []autoresizev1alpha1.PVCAutoResizePolicy) {
	slices.SortFunc(policies, func(a, b autoresizev1alpha1.PVCAutoResizePolicy) int {
		if a.Spec.Suspend != b.Spec.Suspend {
			if !a.Spec.Suspend {
				return -1
			}
			return 1
		}
		if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
			if a.CreationTimestamp.Before(&b.CreationTimestamp) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Name, b.Name)
	})
}

// compileTargetSelector pre-compiles a TargetSelector's label selector and name regex.
func compileTargetSelector(ts autoresizev1alpha1.TargetSelector) (*compiledSelector, error) {
	cs := &compiledSelector{}

	if ts.LabelSelector != nil {
		selector, err := metav1.LabelSelectorAsSelector(ts.LabelSelector)
		if err != nil {
			return nil, fmt.Errorf("invalid label selector: %w", err)
		}
		cs.labelSelector = selector
	}

	if ts.NameRegexSelector != nil && *ts.NameRegexSelector != "" {
		regex, err := regexp.Compile("^(?:" + *ts.NameRegexSelector + ")$")
		if err != nil {
			return nil, fmt.Errorf("invalid name regex %q: %w", *ts.NameRegexSelector, err)
		}
		cs.nameRegex = regex
	}

	return cs, nil
}

// pvcWorkItem carries everything a worker needs to process a single PVC.
type pvcWorkItem struct {
	pvcKey     types.NamespacedName
	policyName string
	stats      *metrics.VolumeStats
	thresholds *autoresizev1alpha1.ExpansionThresholds
}

func findGroupError(groupErrors []metrics.GroupError, provisioner string) *metrics.GroupError {
	for i := range groupErrors {
		if groupErrors[i].Provisioner == provisioner {
			return &groupErrors[i]
		}
	}
	return nil
}

func newResizeFailedCondition(errorCount, totalCount int32) metav1.Condition {
	return metav1.Condition{
		Type:               autoresizev1alpha1.ConditionTypeResizeFailed,
		Status:             metav1.ConditionTrue,
		Reason:             "ResizeError",
		Message:            fmt.Sprintf("%d of %d owned PVCs failed to resize", errorCount, totalCount),
		LastTransitionTime: metav1.NewTime(time.Now()),
	}
}

// setCondition adds or updates a condition by "Type".
func setCondition(conditions []metav1.Condition, c metav1.Condition) []metav1.Condition {
	for i, existing := range conditions {
		if existing.Type == c.Type {
			conditions[i] = c
			return conditions
		}
	}
	return append(conditions, c)
}

// hasActiveResizeInProgress returns true if the PVC has an active resize in progress.
// Checks both status.conditions and status.allocatedResourceStatuses.
func hasActiveResizeInProgress(pvc *corev1.PersistentVolumeClaim) bool {
	specStorage := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	statusStorage := pvc.Status.Capacity[corev1.ResourceStorage]
	// Using less than or equal to check to incorporate over-provisioning by the driver(s).
	if specStorage.Cmp(statusStorage) <= 0 {
		return false
	}

	for _, c := range pvc.Status.Conditions {
		if (c.Type == corev1.PersistentVolumeClaimResizing ||
			c.Type == corev1.PersistentVolumeClaimFileSystemResizePending) &&
			c.Status == corev1.ConditionTrue {
			return true
		}
	}

	if pvc.Status.AllocatedResourceStatuses != nil {
		storageStatus := pvc.Status.AllocatedResourceStatuses[corev1.ResourceStorage]
		switch storageStatus {
		case corev1.PersistentVolumeClaimControllerResizeInProgress,
			corev1.PersistentVolumeClaimNodeResizePending,
			corev1.PersistentVolumeClaimNodeResizeInProgress:
			return true
		}
	}

	return false
}

// hasVolumeModificationInProgress returns true if the PVC has any modification in progress.
func hasVolumeModificationInProgress(pvc *corev1.PersistentVolumeClaim) bool {
	for _, c := range pvc.Status.Conditions {
		if c.Type == corev1.PersistentVolumeClaimVolumeModifyingVolume &&
			c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// hasActiveResizeError returns true if the PVC has an active resize error.
func hasActiveResizeError(pvc *corev1.PersistentVolumeClaim) bool {
	specStorage := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	statusStorage := pvc.Status.Capacity[corev1.ResourceStorage]
	// Using less than or equal to check to incorporate over-provisioning by the driver(s).
	if specStorage.Cmp(statusStorage) <= 0 {
		return false
	}

	for _, c := range pvc.Status.Conditions {
		if (c.Type == corev1.PersistentVolumeClaimControllerResizeError ||
			c.Type == corev1.PersistentVolumeClaimNodeResizeError) &&
			c.Status == corev1.ConditionTrue {
			return true
		}
	}

	if pvc.Status.AllocatedResourceStatuses != nil {
		storageStatus := pvc.Status.AllocatedResourceStatuses[corev1.ResourceStorage]
		switch storageStatus {
		case corev1.PersistentVolumeClaimControllerResizeInfeasible,
			corev1.PersistentVolumeClaimNodeResizeInfeasible:
			return true
		}
	}

	return false
}

// checkQuotaFits verifies that expanding a PVC by delta won't exceed any ResourceQuota
// or ClusterResourceQuota limits.
func checkQuotaFits(
	quotas []*corev1.ResourceQuota,
	crqs []*quotav1.ClusterResourceQuota,
	scName string,
	delta resource.Quantity,
) bool {
	nsKey := corev1.ResourceRequestsStorage
	scKey := corev1.ResourceName(scName + ".storageclass.storage.k8s.io/requests.storage")

	for _, q := range quotas {
		if !quotaKeyFits(q.Status.Hard, q.Status.Used, nsKey, delta) {
			return false
		}
		if !quotaKeyFits(q.Status.Hard, q.Status.Used, scKey, delta) {
			return false
		}
	}

	for _, crq := range crqs {
		if !quotaKeyFits(crq.Status.Total.Hard, crq.Status.Total.Used, nsKey, delta) {
			return false
		}
		if !quotaKeyFits(crq.Status.Total.Hard, crq.Status.Total.Used, scKey, delta) {
			return false
		}
	}

	return true
}

// exceedsThreshold verifies if the PVC's space or inode usage exceeds the policy thresholds.
func exceedsThreshold(stats *metrics.VolumeStats, thresholds *autoresizev1alpha1.ExpansionThresholds) bool {
	spaceUsedPct := ((stats.CapacityBytes - stats.AvailableBytes) / stats.CapacityBytes) * 100
	if spaceUsedPct >= float64(thresholds.UsagePercentage) {
		return true
	}

	if stats.Inodes != nil && stats.InodesFree != nil && *stats.Inodes > 0 {
		inodeUsedPct := ((*stats.Inodes - *stats.InodesFree) / *stats.Inodes) * 100
		if inodeUsedPct >= float64(thresholds.UsageInodePercentage) {
			return true
		}
	}

	return false
}

// computeNewSize calculates the target PVC size based on thresholds.
func computeNewSize(currentSize int64, thresholds *autoresizev1alpha1.ExpansionThresholds) int64 {
	var delta int64
	if thresholds.IncreaseAbsolute != nil && !thresholds.IncreaseAbsolute.IsZero() {
		delta = thresholds.IncreaseAbsolute.Value()
	} else {
		delta = currentSize * int64(thresholds.IncreasePercentage) / 100
	}

	newSize := currentSize + delta
	if thresholds.MaxCapacity != nil && newSize > thresholds.MaxCapacity.Value() {
		newSize = thresholds.MaxCapacity.Value()
	}

	return newSize
}

// quotaKeyFits checks if adding delta to the used quantity for a given key stays within the hard limit.
func quotaKeyFits(hard, used corev1.ResourceList, key corev1.ResourceName, delta resource.Quantity) bool {
	hardVal, exists := hard[key]
	if !exists {
		return true
	}
	usedCopy := used[key].DeepCopy()
	usedCopy.Add(delta)
	return usedCopy.Cmp(hardVal) <= 0
}
