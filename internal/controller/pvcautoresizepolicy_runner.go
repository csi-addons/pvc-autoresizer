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
	"strconv"
	"sync"
	"time"

	autoresizev1alpha1 "github.com/csi-addons/pvc-autoresizer/api/v1alpha1"
	"github.com/csi-addons/pvc-autoresizer/internal/exporter"
	"github.com/csi-addons/pvc-autoresizer/internal/metrics"
	"github.com/csi-addons/pvc-autoresizer/internal/utils"
	quotav1 "github.com/openshift/api/quota/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/recorder"
)

// PVCAutoResizePolicy create/update signals "trigger" so a tick can run earlier than "interval".
type Runner struct {
	client.Client
	interval                time.Duration
	hasClusterResourceQuota bool
	operatorNamespace       string
	trigger                 chan struct{}
	recorder                recorder.EventRecorder
	exporter                *exporter.Exporter
}

func NewRunner(c client.Client, interval time.Duration, hasClusterResourceQuota bool, operatorNamespace string, rec recorder.EventRecorder, exp *exporter.Exporter) *Runner {
	return &Runner{
		Client:                  c,
		interval:                interval,
		hasClusterResourceQuota: hasClusterResourceQuota,
		operatorNamespace:       operatorNamespace,
		trigger:                 make(chan struct{}, 1),
		recorder:                rec,
		exporter:                exp,
	}
}

// Trigger requests an early "runTick".
// Non-blocking, if a trigger is already pending (channel is full).
// Additional calls are dropped intentionally,
// the already pending tick will handle the auto resize for all the policies.
func (r *Runner) Trigger() {
	select {
	case r.trigger <- struct{}{}:
	default:
	}
}

// policyResult tracks per-policy state accumulated across phases.
type policyResult struct {
	phase            string
	matchedPVCsCount int32
	conditions       []metav1.Condition

	duplicatePVCsCount          int32
	maxCapacityReachedPVCsCount int32
	errorPVCsCount              int32
}

// +kubebuilder:rbac:groups=autoresize.csiaddons.openshift.io,resources=pvcautoresizepolicies,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=autoresize.csiaddons.openshift.io,resources=pvcautoresizepolicies/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=resourcequotas,verbs=get;list;watch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=storage.k8s.io,resources=storageclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=quota.openshift.io,resources=clusterresourcequotas,verbs=get;list;watch

func (r *Runner) Start(ctx context.Context) error {
	logger := log.FromContext(ctx).WithName("runner")
	logger.Info("Starting PVC autoresize runner", "interval", r.interval)

	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			logger.Info("Stopping PVC autoresize runner")
			return nil
		case <-ticker.C:
			r.runTick(ctx)
		case <-r.trigger:
			r.runTick(ctx)
		}
	}
}

// runTick periodically evaluates PVCAutoResizePolicy objects and resizes matching PVCs.
func (r *Runner) runTick(ctx context.Context) {
	logger := log.FromContext(ctx).WithName("runner")
	logger.Info("Running PVC autoresize tick")

	// Early exit, if no policies are found.
	var policyList autoresizev1alpha1.PVCAutoResizePolicyList
	if err := r.List(ctx, &policyList); err != nil {
		logger.Error(err, "Failed to list PVCAutoResizePolicies, aborting tick")
		return
	}
	if len(policyList.Items) == 0 {
		logger.Info("No PVCAutoResizePolicies found, skipping tick")
		if r.exporter != nil {
			r.exporter.UnresizablePVCs.Reset()
		}
		return
	}

	// Config load from ConfigMap.
	cfg, err := utils.LoadConfig(ctx, r.Client, r.operatorNamespace)
	if err != nil {
		logger.Error(err, "Failed to load configuration, aborting tick")
		return
	}
	logger.Info("Configuration loaded")

	// Configure metrics provider.
	var provider metrics.MetricsProvider
	// ToDo: implement Kubernetes Metrics API.
	if cfg.MetricsSource.UseK8sMetricsAPI {
		logger.Error(nil, "Kubernetes Metrics API is not yet implemented, aborting tick")
		return
	} else {
		provider, err = metrics.NewPrometheusProvider(cfg)
		if err != nil {
			logger.Error(err, "Failed to create Prometheus provider, aborting tick")
			return
		}
	}
	logger.Info("Metrics provider created")

	// Fetch metrics and resolve PVC ownership.
	metricsResult, policyResults, ownershipResults, err := r.fetchMetricsAndResolveOwnership(ctx, provider, policyList.Items)
	if err != nil {
		// Log error, but continue with the flow (no abort).
		// Results still carry error states that must be reflected in status updates.
		logger.Error(err, "Failed to fetch metrics and resolve ownership")
	} else {
		logger.Info("Completed fetching metrics and resolving ownership")
	}

	// Process/Update/Resize PVCs.
	r.processOwnedPVCs(ctx, cfg, metricsResult, policyResults, ownershipResults, policyList.Items)

	// Emit per-policy unresizable PVC metrics.
	r.emitMetrics(policyResults)

	// Update policy statuses.
	r.updatePolicyStatuses(ctx, policyList.Items, policyResults)
}

// fetchMetricsAndResolveOwnership fetches metrics, sorts policies by ownership priority,
// iterates PVC, matches selectors, checks eligibility, and resolves ownership.
func (r *Runner) fetchMetricsAndResolveOwnership(
	ctx context.Context,
	provider metrics.MetricsProvider,
	policies []autoresizev1alpha1.PVCAutoResizePolicy,
) (*metrics.MetricsResult, map[string]*policyResult, map[types.NamespacedName]string, error) {
	// Note: if/when we introduce resize based on PVC priority,
	// add a new field to this map to track the priority order.
	ownershipResults := make(map[types.NamespacedName]string)

	if provider == nil {
		return nil,
			buildCapacityUnknownResults(policies,
				string(metrics.ReasonMetricsServerNotReachable)),
			ownershipResults,
			fmt.Errorf("metrics provider is not available")
	}

	metricsResult, err := provider.FetchAllMetrics(ctx)
	if err != nil {
		return nil,
			buildCapacityUnknownResults(policies,
				string(metrics.ReasonMetricsServerNotReachable)),
			ownershipResults,
			fmt.Errorf("failed to fetch metrics: %w", err)
	}

	sortPolicies(policies)

	policyResults := make(map[string]*policyResult, len(policies))

	// Iterate policies in sorted order, from highest to lowest priority.
	// This helps with the case where a PVC is targeted by multiple policies.
	for i := range policies {
		policy := &policies[i]
		pr := &policyResult{}

		if policy.Spec.Suspend {
			pr.phase = autoresizev1alpha1.PhaseSuspended
			policyResults[policy.Name] = pr
			continue
		}

		var pvcStats map[types.NamespacedName]metrics.VolumeStats

		// Fetch metrics results for the policy's provisioner.
		// If the provisioner is not found (not exists), means no metrics overridden via ConfigMap,
		// use the default (kubelet) stats in that case.
		// If provisioner is found but stats are explicitly nil,
		// means metrics are overridden via ConfigMap, and fetch failed for the provisioner.
		if stats, exists := metricsResult.ProvisionerStats[policy.Spec.Provisioner]; exists {
			if stats == nil {
				if ge := findGroupError(metricsResult.GroupErrors, policy.Spec.Provisioner); ge != nil {
					pr.conditions = append(pr.conditions, newCapacityUnknownCondition(string(ge.Reason)))
				}
				pr.phase = autoresizev1alpha1.PhaseError
				policyResults[policy.Name] = pr
				continue
			}
			pvcStats = stats
		} else {
			if metricsResult.DefaultStats == nil {
				if ge := findGroupError(metricsResult.GroupErrors, metrics.DefaultGroup); ge != nil {
					pr.conditions = append(pr.conditions, newCapacityUnknownCondition(string(ge.Reason)))
				}
				pr.phase = autoresizev1alpha1.PhaseError
				policyResults[policy.Name] = pr
				continue
			}
			pvcStats = metricsResult.DefaultStats
		}

		// Compile selectors.
		nsSelector, err := compileTargetSelector(policy.Spec.Selectors.Namespace)
		if err != nil {
			pr.conditions = append(pr.conditions, newInvalidSelectorCondition("namespace", err))
			pr.phase = autoresizev1alpha1.PhaseError
			policyResults[policy.Name] = pr
			continue
		}

		pvcSelector, err := compileTargetSelector(policy.Spec.Selectors.PersistentVolumeClaim)
		if err != nil {
			pr.conditions = append(pr.conditions, newInvalidSelectorCondition("persistentVolumeClaim", err))
			pr.phase = autoresizev1alpha1.PhaseError
			policyResults[policy.Name] = pr
			continue
		}

		// Iterate PVC keys from the metrics group.
		for pvcKey := range pvcStats {
			ns := &corev1.Namespace{}
			if err := r.Get(ctx, types.NamespacedName{Name: pvcKey.Namespace}, ns); err != nil {
				continue
			}

			if !nsSelector.matches(ns.Name, labels.Set(ns.Labels)) {
				continue
			}

			pvc := &corev1.PersistentVolumeClaim{}
			if err := r.Get(ctx, pvcKey, pvc); err != nil {
				continue
			}

			if !pvcSelector.matches(pvc.Name, labels.Set(pvc.Labels)) {
				continue
			}

			if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName == "" {
				continue
			}
			sc := &storagev1.StorageClass{}
			if err := r.Get(ctx, types.NamespacedName{Name: *pvc.Spec.StorageClassName}, sc); err != nil {
				continue
			}

			if sc.AllowVolumeExpansion == nil || !*sc.AllowVolumeExpansion {
				continue
			}

			if sc.Provisioner != policy.Spec.Provisioner {
				continue
			}

			if _, alreadyOwned := ownershipResults[pvcKey]; alreadyOwned {
				pr.duplicatePVCsCount++
			} else {
				ownershipResults[pvcKey] = policy.Name
				pr.matchedPVCsCount++
			}
		}

		if pr.duplicatePVCsCount > 0 {
			pr.conditions = append(pr.conditions, newDuplicatePolicyCondition(
				pr.duplicatePVCsCount, pr.matchedPVCsCount+pr.duplicatePVCsCount))
		}

		pr.phase = determinePolicyPhase(false, false, pr.duplicatePVCsCount > 0)
		policyResults[policy.Name] = pr
	}

	return metricsResult, policyResults, ownershipResults, nil
}

// processOwnedPVCs builds work items from owned PVCs, pre-fetches quota data,
// and dispatches work to a bounded worker pool for resize evaluation and patching.
func (r *Runner) processOwnedPVCs(
	ctx context.Context,
	cfg *utils.Config,
	metricsResult *metrics.MetricsResult,
	policyResults map[string]*policyResult,
	ownershipResults map[types.NamespacedName]string,
	policies []autoresizev1alpha1.PVCAutoResizePolicy,
) {
	logger := log.FromContext(ctx).WithName("runner")

	if len(ownershipResults) == 0 || metricsResult == nil {
		return
	}

	policyMap := make(map[string]*autoresizev1alpha1.PVCAutoResizePolicy, len(policies))
	for i := range policies {
		policyMap[policies[i].Name] = &policies[i]
	}

	// ResourceQuotas pre-fetch (group by namespace).
	var allQuotas corev1.ResourceQuotaList
	if err := r.List(ctx, &allQuotas); err != nil {
		logger.Error(err, "Failed to list ResourceQuotas, skipping pre-check")
	}
	quotasByNS := make(map[string][]*corev1.ResourceQuota)
	for i := range allQuotas.Items {
		ns := allQuotas.Items[i].Namespace
		quotasByNS[ns] = append(quotasByNS[ns], &allQuotas.Items[i])
	}

	// ClusterResourceQuotas pre-fetch (group by namespace).
	crqsByNS := make(map[string][]*quotav1.ClusterResourceQuota)
	if r.hasClusterResourceQuota {
		var allCRQs quotav1.ClusterResourceQuotaList
		if err := r.List(ctx, &allCRQs); err != nil {
			logger.Error(err, "Failed to list ClusterResourceQuotas, skipping pre-check")
		} else {
			for i := range allCRQs.Items {
				for _, nsTotal := range allCRQs.Items[i].Status.Namespaces {
					crqsByNS[nsTotal.Namespace] = append(crqsByNS[nsTotal.Namespace], &allCRQs.Items[i])
				}
			}
		}
	}

	// Note: if/when we introduce resize based on PVC priority,
	// add items to the channel(s) in priority order,
	// so the higher priority PVCs are processed first.
	workCh := make(chan pvcWorkItem, len(ownershipResults))
	for pvcKey, policyName := range ownershipResults {
		policy, ok := policyMap[policyName]
		if !ok {
			continue
		}

		var stats metrics.VolumeStats
		var found bool
		if provStats, exists := metricsResult.ProvisionerStats[policy.Spec.Provisioner]; exists {
			stats, found = provStats[pvcKey]
		} else if metricsResult.DefaultStats != nil {
			stats, found = metricsResult.DefaultStats[pvcKey]
		}
		if !found {
			continue
		}

		workCh <- pvcWorkItem{
			pvcKey:     pvcKey,
			policyName: policyName,
			stats:      &stats,
			thresholds: &policy.Spec.ExpansionThresholds,
		}
	}
	close(workCh)

	workerCount := min(cfg.WorkerCount, len(ownershipResults))

	var wg sync.WaitGroup
	var policyResultsMu sync.Mutex
	for range workerCount {
		wg.Go(func() {
			for item := range workCh {
				r.processPVC(ctx, item, policyResults, &policyResultsMu, quotasByNS, crqsByNS)
			}
		})
	}
	wg.Wait()
}

// processPVC evaluates a single PVC for resize and applies the patch if needed.
// Ref: https://www.kubernetes.dev/resources/keps/1790/#user-flow-stories for important user flows.
func (r *Runner) processPVC(
	ctx context.Context,
	item pvcWorkItem,
	policyResults map[string]*policyResult,
	mu *sync.Mutex,
	quotasByNS map[string][]*corev1.ResourceQuota,
	crqsByNS map[string][]*quotav1.ClusterResourceQuota,
) {
	logger := log.FromContext(ctx).WithName("runner").WithValues(
		"pvc", item.pvcKey, "policy", item.policyName)

	mu.Lock()
	pr := policyResults[item.policyName]
	mu.Unlock()
	if pr == nil {
		return
	}

	// Fresh PVC read from cache.
	pvc := &corev1.PersistentVolumeClaim{}
	if err := r.Get(ctx, item.pvcKey, pvc); err != nil {
		logger.Error(err, "Failed to get PVC from cache")
		return
	}

	if pvc.GetDeletionTimestamp() != nil {
		return
	}

	// Resize state checks.
	if hasActiveResizeError(pvc) {
		logger.Info("PVC has active resize error, skipping")
		mu.Lock()
		pr.errorPVCsCount++
		pr.conditions = setCondition(pr.conditions, newResizeFailedCondition(pr.errorPVCsCount, pr.matchedPVCsCount))
		mu.Unlock()
		return
	}

	if hasActiveResizeInProgress(pvc) {
		logger.Info("PVC has active resize in progress, skipping")
		return
	}

	if hasVolumeModificationInProgress(pvc) {
		logger.Info("PVC has volume modification in progress, skipping")
		return
	}

	specStorage := pvc.Spec.Resources.Requests[corev1.ResourceStorage]
	statusStorage := pvc.Status.Capacity[corev1.ResourceStorage]
	allocatedStorage := pvc.Status.AllocatedResources[corev1.ResourceStorage]

	// Completion detection.
	// Using less than or equal to check to incorporate over-provisioning by the driver(s).
	// Storage might not able to create volume of the requested size,
	// it can round-up and create a volume of size greater than the requested size.
	if pvc.Annotations != nil && pvc.Annotations[autoresizev1alpha1.AnnotationResizePending] == "true" {
		if specStorage.Cmp(statusStorage) <= 0 {
			logger.Info("Resize completed",
				"finalSize", statusStorage.String())
			r.recorder.Eventf(pvc, nil, corev1.EventTypeNormal, "ResizeCompleted",
				"ResizeCompleted", "PVC resize completed, final size: %s", statusStorage.String())

			patch := client.MergeFrom(pvc.DeepCopy())
			annotations := pvc.Annotations
			delete(annotations, autoresizev1alpha1.AnnotationResizePending)
			if annotations[autoresizev1alpha1.AnnotationOwningResizePolicy] != item.policyName {
				annotations[autoresizev1alpha1.AnnotationOwningResizePolicy] = item.policyName
			}
			pvc.Annotations = annotations
			if err := r.Patch(ctx, pvc, patch); err != nil {
				logger.Error(err, "Failed to patch PVC annotations after resize completion")
			}
			return
		}
	}

	// Safety check.
	// If spec > status but no resize conditions, a fresh resize was probably just patched
	// and the CSI driver hasn't fulfilled it yet or K8s controller hasn't updated the PVC status yet.
	if specStorage.Cmp(statusStorage) > 0 {
		logger.Info("PVC spec and status storage differ without status conditions, skipping")
		return
	}

	// Capacity and inode thresholds check.
	stats := item.stats
	if stats.CapacityBytes == 0 {
		logger.Info("PVC capacity is unknown, skipping")
		return
	}

	if !exceedsThreshold(stats, item.thresholds) {
		// No resize needed, just patch owning-resize-policy annotation (if needed).
		if pvc.Annotations == nil || pvc.Annotations[autoresizev1alpha1.AnnotationOwningResizePolicy] != item.policyName {
			patch := client.MergeFrom(pvc.DeepCopy())
			if pvc.Annotations == nil {
				pvc.Annotations = make(map[string]string)
			}
			pvc.Annotations[autoresizev1alpha1.AnnotationOwningResizePolicy] = item.policyName
			if err := r.Patch(ctx, pvc, patch); err != nil {
				logger.Error(err, "Failed to patch owning-resize-policy annotation")
			}
		}
		return
	}

	// This is to prevent false/extra resize(s) if metrics hasn't updated yet (delays in metrics collection),
	// but PVC capacity is already updated (controller has already resized the PVC).
	if pvc.Annotations != nil {
		lastCapStr := pvc.Annotations[autoresizev1alpha1.AnnotationLastExpansionCapBytes]
		currentCapStr := strconv.FormatFloat(stats.CapacityBytes, 'f', -1, 64)
		if lastCapStr == currentCapStr {
			logger.Info("Metrics unchanged since last resize, skipping")
			return
		}
	}

	// Delta computation(s).
	// Capacity reported by metrics is the source of truth.
	currentSize := int64(stats.CapacityBytes)
	newSize := computeNewSize(currentSize, item.thresholds)
	if newSize <= currentSize {
		mu.Lock()
		pr.maxCapacityReachedPVCsCount++
		mu.Unlock()
		logger.Info("Max capacity reached",
			"currentSize", currentSize, "maxCapacity", item.thresholds.MaxCapacity)
		return
	}

	// Safety check.
	// If newSize is smaller than current spec/status/allocated capacity,
	// metrics may be lagging behind the spec/status/allocated capacity.
	if newSize <= specStorage.Value() ||
		newSize <= statusStorage.Value() ||
		newSize <= allocatedStorage.Value() {
		logger.Info("Computed size (via metrics) does not exceed capacity reported by PVC spec/status/allocated, skipping",
			"newSize", newSize, "specSize", specStorage.Value())
		return
	}

	// Quota pre-check.
	// If a PVC resize to 100Gi is in progress, malicious user reduces the requested size to 20Gi,
	// the expansion controller completes the original 100Gi expansion based on AllocatedResources
	// and never attempts the subsequent 20Gi resize.
	// In such case, AllocatedResources and quota usage remain at 100Gi,
	// while pvc.spec.resources.requests.storage reports 20Gi.
	quotaBase := max(specStorage.Value(), allocatedStorage.Value())
	deltaQty := *resource.NewQuantity(newSize-quotaBase, resource.BinarySI)
	nsQuotas := quotasByNS[item.pvcKey.Namespace]
	nsCRQs := crqsByNS[item.pvcKey.Namespace]

	scName := ""
	if pvc.Spec.StorageClassName != nil {
		scName = *pvc.Spec.StorageClassName
	}

	// ToDo: Incorporate "scopeSelector" (VolumeAttributesClass) into the quota pre-check.
	if !checkQuotaFits(nsQuotas, nsCRQs, scName, deltaQty) {
		logger.Info("Quota would be exceeded, skipping resize")
		mu.Lock()
		pr.errorPVCsCount++
		pr.conditions = setCondition(pr.conditions, newResizeFailedCondition(pr.errorPVCsCount, pr.matchedPVCsCount))
		mu.Unlock()
		return
	}

	// PVC resize patch.
	newSizeQty := *resource.NewQuantity(newSize, resource.BinarySI)
	patch := client.MergeFrom(pvc.DeepCopy())

	pvc.Spec.Resources.Requests[corev1.ResourceStorage] = newSizeQty

	if pvc.Annotations == nil {
		pvc.Annotations = make(map[string]string)
	}
	pvc.Annotations[autoresizev1alpha1.AnnotationOwningResizePolicy] = item.policyName
	pvc.Annotations[autoresizev1alpha1.AnnotationLastExpansionCapBytes] = strconv.FormatFloat(stats.CapacityBytes, 'f', -1, 64)
	pvc.Annotations[autoresizev1alpha1.AnnotationResizePending] = "true"

	currentSizeQty := *resource.NewQuantity(currentSize, resource.BinarySI)
	if err := r.Patch(ctx, pvc, patch); err != nil {
		logger.Error(err, "Failed to patch PVC for resize",
			"oldSize", currentSizeQty.String(), "newSize", newSizeQty.String())
		mu.Lock()
		pr.errorPVCsCount++
		pr.conditions = setCondition(pr.conditions, newResizeFailedCondition(pr.errorPVCsCount, pr.matchedPVCsCount))
		mu.Unlock()
		return
	}

	r.recorder.Eventf(pvc, nil, corev1.EventTypeNormal, "ResizeInitiated",
		"ResizeInitiated", "Expanding PVC from %s to %s (policy: %s)",
		currentSizeQty.String(), newSizeQty.String(), item.policyName)

	logger.Info("Resize initiated",
		"oldSize", currentSizeQty.String(), "newSize", newSizeQty.String())
}

// emitMetrics sets per-policy gauge values from the current tick's results.
func (r *Runner) emitMetrics(policyResults map[string]*policyResult) {
	if r.exporter == nil {
		return
	}
	r.exporter.UnresizablePVCs.Reset()
	for policyName, pr := range policyResults {
		if pr.maxCapacityReachedPVCsCount > 0 {
			r.exporter.UnresizablePVCs.WithLabelValues(policyName, exporter.ReasonMaxCapacityReached).Set(float64(pr.maxCapacityReachedPVCsCount))
		}
		if pr.errorPVCsCount > 0 {
			r.exporter.UnresizablePVCs.WithLabelValues(policyName, exporter.ReasonResizeFailed).Set(float64(pr.errorPVCsCount))
		}
		if pr.duplicatePVCsCount > 0 {
			r.exporter.UnresizablePVCs.WithLabelValues(policyName, exporter.ReasonDuplicate).Set(float64(pr.duplicatePVCsCount))
		}
	}
}

// updatePolicyStatuses patches the status for each policy,
// which is the aggregated counts, conditions, phase, lastReconcileTime,
// observedGeneration etc from the current tick.
func (r *Runner) updatePolicyStatuses(
	ctx context.Context,
	policies []autoresizev1alpha1.PVCAutoResizePolicy,
	policyResults map[string]*policyResult,
) {
	logger := log.FromContext(ctx).WithName("runner")
	now := metav1.Now()

	for i := range policies {
		policyName := policies[i].Name
		pr := policyResults[policyName]
		if pr == nil {
			continue
		}

		current := &autoresizev1alpha1.PVCAutoResizePolicy{}
		if err := r.Get(ctx, types.NamespacedName{Name: policyName}, current); err != nil {
			logger.Error(err, "Failed to get policy for status update", "policy", policyName)
			continue
		}

		base := current.DeepCopy()

		conditions := append([]metav1.Condition(nil), current.Status.Conditions...)
		for _, c := range pr.conditions {
			meta.SetStatusCondition(&conditions, c)
		}
		for _, ct := range knownConditionTypes {
			if meta.FindStatusCondition(pr.conditions, ct) == nil {
				meta.RemoveStatusCondition(&conditions, ct)
			}
		}

		// Policy's phase reflects policy-level errors, not PVC-level errors,
		// so in case of PVC-level errors (resize failed, etc),
		// policy phase is still "Ready" (not "Error").
		current.Status = autoresizev1alpha1.PVCAutoResizePolicyStatus{
			Conditions:         conditions,
			MatchedPVCsCount:   pr.matchedPVCsCount,
			Phase:              pr.phase,
			LastReconcileTime:  &now,
			ObservedGeneration: current.Generation,
		}

		if err := r.Status().Patch(ctx, current, client.MergeFrom(base)); err != nil {
			logger.Error(err, "Failed to update policy status", "policy", policyName)
		}
	}
}
