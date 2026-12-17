package ops

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/futuretea/rancher-mcp-server/internal/policy"
	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"
	"github.com/futuretea/rancher-mcp-server/pkg/client/steve"
)

const (
	maxWarningEventsPerCluster = 20
	maxWarningMessageBytes     = 512
	maxInspectionItems         = 500
)

var inspectionKinds = []string{"deployment", "statefulset", "daemonset"}

// InspectionService performs bounded read-only workload and image inspections.
type InspectionService struct {
	clusters ClusterLister
	reader   steve.ResourceReader
	policy   *policy.Engine
	config   Config
	metrics  Metrics
}

// SetMetrics attaches optional observability recording.
func (s *InspectionService) SetMetrics(metrics Metrics) {
	if s != nil {
		s.metrics = metrics
	}
}

// NewInspectionService validates dependencies and server-side limits.
func NewInspectionService(
	clusters ClusterLister,
	reader steve.ResourceReader,
	engine *policy.Engine,
	cfg Config,
) (*InspectionService, error) {
	if clusters == nil {
		return nil, errors.New("cluster lister is required")
	}
	if reader == nil {
		return nil, errors.New("Kubernetes resource reader is required")
	}
	if engine == nil {
		return nil, errors.New("policy engine is required")
	}
	normalized, err := normalizeConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &InspectionService{
		clusters: clusters,
		reader:   reader,
		policy:   engine,
		config:   normalized,
	}, nil
}

// InspectWorkloadHealth aggregates Deployment, StatefulSet, and DaemonSet
// health across selected clusters.
func (s *InspectionService) InspectWorkloadHealth(
	ctx context.Context,
	req WorkloadHealthRequest,
	requestID string,
) (WorkloadHealthResult, error) {
	started := time.Now()
	namespace, kinds, maxConcurrency, timeout, err := normalizeWorkloadHealthRequest(&req, s.config)
	if err != nil {
		return WorkloadHealthResult{}, err
	}
	if requestID == "" {
		requestID = uuid.NewString()
	}

	catalog, err := s.clusters.ListClusters(ctx, req.Fresh)
	if err != nil {
		return WorkloadHealthResult{}, fmt.Errorf("list Rancher clusters: %w", err)
	}
	recordActiveClusters(s.metrics, len(catalog))
	eligible, issues := prepareInspectionClusters(catalog, req.Clusters, namespace, req.IncludeInactive, s.policy, s.metrics)
	result := WorkloadHealthResult{
		RequestID: requestID,
		Namespace: namespace,
		Summary: WorkloadHealthSummary{
			TotalClusters: len(catalog),
		},
		Workloads: make([]WorkloadHealthItem, 0),
		Warnings:  make([]HealthWarning, 0),
		Issues:    issues,
	}
	if len(req.Clusters) > 0 {
		result.Summary.TotalClusters = len(req.Clusters)
	}

	clusterResults := make([]clusterWorkloadHealthResult, len(eligible))
	fanoutCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	group, groupCtx := errgroup.WithContext(fanoutCtx)
	group.SetLimit(maxConcurrency)
	for index, cluster := range eligible {
		index, cluster := index, cluster
		group.Go(func() error {
			clusterResults[index] = s.inspectClusterWorkloads(groupCtx, cluster, namespace, kinds, req.LabelSelector)
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return WorkloadHealthResult{}, err
	}

	for _, clusterResult := range clusterResults {
		result.Workloads = append(result.Workloads, clusterResult.items...)
		result.Warnings = append(result.Warnings, clusterResult.warnings...)
		result.Issues = append(result.Issues, clusterResult.issues...)
		if clusterResult.scanned {
			result.Summary.ScannedClusters++
		}
	}

	for _, item := range result.Workloads {
		switch item.Status {
		case "Healthy":
			result.Summary.Healthy++
		case "Degraded":
			result.Summary.Degraded++
		case "Progressing":
			result.Summary.Progressing++
		case "ScaledToZero":
			result.Summary.ScaledToZero++
		}
	}
	result.Summary.TotalWorkloads = len(result.Workloads)
	result.Summary.Warnings = len(result.Warnings)
	countPostflightIssues(&result.Summary.NotFound, &result.Summary.Forbidden, &result.Summary.Timeout,
		&result.Summary.Unavailable, &result.Summary.Error, &result.Summary.Skipped, result.Issues)
	sortWorkloadHealthItems(result.Workloads)
	sortHealthWarnings(result.Warnings)
	if len(result.Workloads) > maxInspectionItems {
		result.Workloads = result.Workloads[:maxInspectionItems]
		result.Truncated = true
	}
	if len(result.Warnings) > maxInspectionItems {
		result.Warnings = result.Warnings[:maxInspectionItems]
		result.Truncated = true
	}
	sortIssues(result.Issues)
	recordIssues(s.metrics, result.Issues)
	result.Summary.DurationMS = time.Since(started).Milliseconds()
	return result, nil
}

// InspectImages aggregates workload container images across selected clusters
// and reports image-version drift for matching workload containers.
func (s *InspectionService) InspectImages(
	ctx context.Context,
	req ImageInventoryRequest,
	requestID string,
) (ImageInventoryResult, error) {
	started := time.Now()
	namespace, maxConcurrency, timeout, err := normalizeImageInventoryRequest(&req, s.config)
	if err != nil {
		return ImageInventoryResult{}, err
	}
	if requestID == "" {
		requestID = uuid.NewString()
	}

	catalog, err := s.clusters.ListClusters(ctx, req.Fresh)
	if err != nil {
		return ImageInventoryResult{}, fmt.Errorf("list Rancher clusters: %w", err)
	}
	recordActiveClusters(s.metrics, len(catalog))
	eligible, issues := prepareInspectionClusters(catalog, req.Clusters, namespace, req.IncludeInactive, s.policy, s.metrics)
	result := ImageInventoryResult{
		RequestID: requestID,
		Namespace: namespace,
		Summary: ImageInventorySummary{
			TotalClusters: len(catalog),
		},
		Images:          make([]ImageRecord, 0),
		Inconsistencies: make([]ImageInconsistency, 0),
		Issues:          issues,
	}
	if len(req.Clusters) > 0 {
		result.Summary.TotalClusters = len(req.Clusters)
	}

	clusterResults := make([]clusterImageResult, len(eligible))
	fanoutCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	group, groupCtx := errgroup.WithContext(fanoutCtx)
	group.SetLimit(maxConcurrency)
	for index, cluster := range eligible {
		index, cluster := index, cluster
		group.Go(func() error {
			clusterResults[index] = s.inspectClusterImages(
				groupCtx, cluster, namespace, req.WorkloadName, req.LabelSelector,
			)
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return ImageInventoryResult{}, err
	}

	workloadKeys := make(map[string]struct{})
	for _, clusterResult := range clusterResults {
		result.Images = append(result.Images, clusterResult.images...)
		result.Issues = append(result.Issues, clusterResult.issues...)
		for key := range clusterResult.workloads {
			workloadKeys[key] = struct{}{}
		}
		if clusterResult.scanned {
			result.Summary.ScannedClusters++
		}
	}
	result.Summary.TotalWorkloads = len(workloadKeys)
	result.Summary.TotalImages = len(result.Images)
	result.Inconsistencies = findImageInconsistencies(result.Images)
	result.Summary.Inconsistencies = len(result.Inconsistencies)
	countPostflightIssues(&result.Summary.NotFound, &result.Summary.Forbidden, &result.Summary.Timeout,
		&result.Summary.Unavailable, &result.Summary.Error, &result.Summary.Skipped, result.Issues)
	sortImageRecords(result.Images)
	if len(result.Images) > maxInspectionItems {
		result.Images = result.Images[:maxInspectionItems]
		result.Truncated = true
	}
	if len(result.Inconsistencies) > maxInspectionItems {
		result.Inconsistencies = result.Inconsistencies[:maxInspectionItems]
		result.Truncated = true
	}
	sortIssues(result.Issues)
	recordIssues(s.metrics, result.Issues)
	result.Summary.DurationMS = time.Since(started).Milliseconds()
	return result, nil
}

type clusterWorkloadHealthResult struct {
	items    []WorkloadHealthItem
	warnings []HealthWarning
	issues   []Issue
	scanned  bool
}

func (s *InspectionService) inspectClusterWorkloads(
	ctx context.Context,
	cluster rancherapi.Cluster,
	namespace string,
	kinds []string,
	labelSelector string,
) clusterWorkloadHealthResult {
	clusterCtx, cancel := context.WithTimeout(ctx, s.config.PerClusterTimeout)
	defer cancel()

	result := clusterWorkloadHealthResult{
		items:    make([]WorkloadHealthItem, 0),
		warnings: make([]HealthWarning, 0),
		issues:   make([]Issue, 0),
	}
	options := &steve.ListOptions{LabelSelector: labelSelector}
	for _, kind := range kinds {
		list, err := s.reader.ListResources(clusterCtx, cluster.ID, kind, namespace, options)
		if err != nil {
			result.issues = append(result.issues, issueFromError(cluster, err))
			continue
		}
		result.scanned = true
		for _, obj := range list.Items {
			result.items = append(result.items, workloadHealthItem(cluster, namespace, kind, obj))
		}
	}

	events, err := s.reader.GetEvents(clusterCtx, cluster.ID, namespace, "", "")
	if err != nil {
		result.issues = append(result.issues, issueFromError(cluster, err))
		return result
	}
	result.warnings = warningEvents(cluster, namespace, events, maxWarningEventsPerCluster)
	return result
}

type clusterImageResult struct {
	images    []ImageRecord
	workloads map[string]struct{}
	issues    []Issue
	scanned   bool
}

func (s *InspectionService) inspectClusterImages(
	ctx context.Context,
	cluster rancherapi.Cluster,
	namespace, workloadName, labelSelector string,
) clusterImageResult {
	clusterCtx, cancel := context.WithTimeout(ctx, s.config.PerClusterTimeout)
	defer cancel()

	result := clusterImageResult{
		images:    make([]ImageRecord, 0),
		workloads: make(map[string]struct{}),
		issues:    make([]Issue, 0),
	}
	options := &steve.ListOptions{LabelSelector: labelSelector}
	for _, kind := range inspectionKinds {
		list, err := s.reader.ListResources(clusterCtx, cluster.ID, kind, namespace, options)
		if err != nil {
			result.issues = append(result.issues, issueFromError(cluster, err))
			continue
		}
		result.scanned = true
		for _, obj := range list.Items {
			if workloadName != "" && obj.GetName() != workloadName {
				continue
			}
			key := workloadKey(kind, namespace, obj.GetName())
			result.workloads[key] = struct{}{}
			for _, record := range imageRecordsForWorkload(cluster, namespace, kind, obj) {
				result.images = append(result.images, record)
			}
		}
	}
	return result
}

func prepareInspectionClusters(
	catalog []rancherapi.Cluster,
	requested []string,
	namespace string,
	includeInactive bool,
	engine *policy.Engine,
	metrics Metrics,
) ([]rancherapi.Cluster, []Issue) {
	candidates, missing, _ := selectClusters(catalog, requested)
	issues := make([]Issue, 0, len(missing))
	for _, clusterID := range missing {
		issues = append(issues, Issue{
			ClusterID: clusterID,
			Status:    StatusNotFound,
			Message:   "cluster ID was not returned by the Rancher cluster catalog",
		})
	}
	eligible := make([]rancherapi.Cluster, 0, len(candidates))
	for _, cluster := range candidates {
		if !includeInactive && !strings.EqualFold(cluster.State, "active") {
			issues = append(issues, Issue{
				ClusterID:   cluster.ID,
				ClusterName: cluster.Name,
				Status:      StatusSkipped,
				Message:     fmt.Sprintf("cluster state is %q", cluster.State),
			})
			continue
		}
		decision := engine.AuthorizeRead(cluster.ID, namespace)
		if !decision.Allowed {
			recordPolicyDenial(metrics)
			issues = append(issues, Issue{
				ClusterID:   cluster.ID,
				ClusterName: cluster.Name,
				Status:      StatusSkipped,
				Message:     decision.Reason,
			})
			continue
		}
		eligible = append(eligible, cluster)
	}
	return eligible, issues
}

func issueFromError(cluster rancherapi.Cluster, err error) Issue {
	status, retryable, message := classifyError(err)
	return Issue{
		ClusterID:   cluster.ID,
		ClusterName: cluster.Name,
		Status:      status,
		Message:     message,
		Retryable:   retryable,
	}
}

func normalizeWorkloadHealthRequest(
	req *WorkloadHealthRequest,
	cfg Config,
) (string, []string, int, time.Duration, error) {
	namespace, err := normalizeNamespaceName(req.Namespace)
	if err != nil {
		return "", nil, 0, 0, err
	}
	kinds, err := normalizeInspectionKinds(req.Kinds)
	if err != nil {
		return "", nil, 0, 0, err
	}
	maxConcurrency, timeout, err := normalizeRequestLimits(req.MaxConcurrency, req.Timeout, cfg)
	if err != nil {
		return "", nil, 0, 0, err
	}
	if err := validateClusterIDs(req.Clusters); err != nil {
		return "", nil, 0, 0, err
	}
	return namespace, kinds, maxConcurrency, timeout, nil
}

func normalizeImageInventoryRequest(
	req *ImageInventoryRequest,
	cfg Config,
) (string, int, time.Duration, error) {
	namespace, err := normalizeNamespaceName(req.Namespace)
	if err != nil {
		return "", 0, 0, err
	}
	req.WorkloadName = strings.TrimSpace(req.WorkloadName)
	maxConcurrency, timeout, err := normalizeRequestLimits(req.MaxConcurrency, req.Timeout, cfg)
	if err != nil {
		return "", 0, 0, err
	}
	if err := validateClusterIDs(req.Clusters); err != nil {
		return "", 0, 0, err
	}
	return namespace, maxConcurrency, timeout, nil
}

func normalizeInspectionKinds(input []string) ([]string, error) {
	if len(input) == 0 {
		return append([]string(nil), inspectionKinds...), nil
	}
	result := make([]string, 0, len(input))
	seen := make(map[string]struct{}, len(input))
	for _, kind := range input {
		normalized := strings.ToLower(strings.TrimSpace(kind))
		switch normalized {
		case "deployment", "statefulset", "daemonset":
		default:
			return nil, fmt.Errorf("kind must be deployment, statefulset, or daemonset, got %q", kind)
		}
		if _, exists := seen[normalized]; exists {
			continue
		}
		seen[normalized] = struct{}{}
		result = append(result, normalized)
	}
	return result, nil
}

func validateClusterIDs(clusterIDs []string) error {
	seen := make(map[string]struct{}, len(clusterIDs))
	for _, clusterID := range clusterIDs {
		if clusterID == "" {
			return errors.New("cluster IDs must not be empty")
		}
		if _, exists := seen[clusterID]; exists {
			return fmt.Errorf("cluster ID %q is duplicated", clusterID)
		}
		seen[clusterID] = struct{}{}
	}
	return nil
}

func workloadHealthItem(
	cluster rancherapi.Cluster,
	namespace, kind string,
	obj unstructured.Unstructured,
) WorkloadHealthItem {
	item := WorkloadHealthItem{
		ClusterID:   cluster.ID,
		ClusterName: cluster.Name,
		Namespace:   namespace,
		Kind:        capitalizeKind(kind),
		Name:        obj.GetName(),
		Images:      workloadImages(obj),
	}
	if kind == "daemonset" {
		item.Desired = nestedInt32(obj.Object, "status", "desiredNumberScheduled")
		item.Ready = nestedInt32(obj.Object, "status", "numberReady")
		item.Updated = nestedInt32(obj.Object, "status", "updatedNumberScheduled")
		item.Unavailable = nestedInt32(obj.Object, "status", "numberUnavailable")
	} else {
		item.Desired = nestedInt32(obj.Object, "status", "replicas")
		item.Ready = nestedInt32(obj.Object, "status", "readyReplicas")
		item.Updated = nestedInt32(obj.Object, "status", "updatedReplicas")
		item.Unavailable = nestedInt32(obj.Object, "status", "unavailableReplicas")
	}
	if item.Desired > 0 {
		item.ReadyRatio = float64(item.Ready) / float64(item.Desired)
	}
	item.Status = deriveWorkloadHealthStatus(item)
	if created := obj.GetCreationTimestamp(); !created.IsZero() {
		item.Age = formatAge(created.Time)
	}
	return item
}

func deriveWorkloadHealthStatus(item WorkloadHealthItem) string {
	if item.Desired == 0 {
		return "ScaledToZero"
	}
	if item.Unavailable > 0 || item.Updated < item.Desired {
		return "Progressing"
	}
	if item.Ready == item.Desired {
		return "Healthy"
	}
	return "Degraded"
}

func nestedInt32(object map[string]any, fields ...string) int32 {
	value, _, _ := unstructured.NestedInt64(object, fields...)
	return int32(value)
}

func capitalizeKind(kind string) string {
	switch strings.ToLower(kind) {
	case "statefulset":
		return "StatefulSet"
	case "daemonset":
		return "DaemonSet"
	case "deployment":
		return "Deployment"
	default:
		if kind == "" {
			return ""
		}
		return strings.ToUpper(kind[:1]) + kind[1:]
	}
}

func formatAge(created time.Time) string {
	age := time.Since(created)
	if age < time.Minute {
		return "<1m"
	}
	if age < time.Hour {
		return fmt.Sprintf("%dm", int(age.Minutes()))
	}
	if age < 24*time.Hour {
		return fmt.Sprintf("%dh%dm", int(age.Hours()), int(age.Minutes())%60)
	}
	return fmt.Sprintf("%dd%dh", int(age.Hours())/24, int(age.Hours())%24)
}

func warningEvents(
	cluster rancherapi.Cluster,
	namespace string,
	events []corev1.Event,
	limit int,
) []HealthWarning {
	warnings := make([]HealthWarning, 0)
	for _, event := range events {
		if !strings.EqualFold(event.Type, corev1.EventTypeWarning) {
			continue
		}
		lastSeen := eventLastSeen(event)
		message := event.Message
		if len(message) > maxWarningMessageBytes {
			message = message[:maxWarningMessageBytes]
		}
		lastSeenText := ""
		if !lastSeen.IsZero() {
			lastSeenText = lastSeen.Format(time.RFC3339)
		}
		warnings = append(warnings, HealthWarning{
			ClusterID:    cluster.ID,
			ClusterName:  cluster.Name,
			Namespace:    namespace,
			InvolvedKind: event.InvolvedObject.Kind,
			InvolvedName: event.InvolvedObject.Name,
			Reason:       event.Reason,
			Message:      message,
			Count:        event.Count,
			LastSeen:     lastSeenText,
		})
	}
	sort.SliceStable(warnings, func(i, j int) bool {
		return warnings[i].LastSeen > warnings[j].LastSeen
	})
	if len(warnings) > limit {
		warnings = warnings[:limit]
	}
	return warnings
}

func eventLastSeen(event corev1.Event) time.Time {
	switch {
	case !event.LastTimestamp.IsZero():
		return event.LastTimestamp.Time
	case !event.EventTime.IsZero():
		return event.EventTime.Time
	case !event.CreationTimestamp.IsZero():
		return event.CreationTimestamp.Time
	default:
		return time.Time{}
	}
}

func workloadImages(obj unstructured.Unstructured) []string {
	images := make([]string, 0)
	for _, containerType := range []string{"containers", "initContainers", "ephemeralContainers"} {
		containers, found, _ := unstructured.NestedSlice(obj.Object, "spec", "template", "spec", containerType)
		if !found {
			continue
		}
		for _, raw := range containers {
			container, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			image, _ := container["image"].(string)
			if image != "" {
				images = append(images, image)
			}
		}
	}
	sort.Strings(images)
	return dedupeStrings(images)
}

func imageRecordsForWorkload(
	cluster rancherapi.Cluster,
	namespace, kind string,
	obj unstructured.Unstructured,
) []ImageRecord {
	records := make([]ImageRecord, 0)
	for _, containerType := range []string{"containers", "initContainers", "ephemeralContainers"} {
		containers, found, _ := unstructured.NestedSlice(obj.Object, "spec", "template", "spec", containerType)
		if !found {
			continue
		}
		for _, raw := range containers {
			container, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			image, _ := container["image"].(string)
			name, _ := container["name"].(string)
			if image == "" || name == "" {
				continue
			}
			repository, tag, digest := parseImageReference(image)
			records = append(records, ImageRecord{
				ClusterID:     cluster.ID,
				ClusterName:   cluster.Name,
				Namespace:     namespace,
				WorkloadKind:  capitalizeKind(kind),
				WorkloadName:  obj.GetName(),
				ContainerName: name,
				ContainerType: containerTypeLabel(containerType),
				Image:         image,
				Repository:    repository,
				Tag:           tag,
				Digest:        digest,
			})
		}
	}
	return records
}

func containerTypeLabel(specKey string) string {
	switch specKey {
	case "initContainers":
		return "init_container"
	case "ephemeralContainers":
		return "ephemeral_container"
	default:
		return "container"
	}
}

func parseImageReference(image string) (repository, tag, digest string) {
	repository = strings.TrimSpace(image)
	if before, after, found := strings.Cut(repository, "@"); found {
		repository = before
		digest = after
	}
	lastSlash := strings.LastIndex(repository, "/")
	lastColon := strings.LastIndex(repository, ":")
	if lastColon > lastSlash {
		tag = repository[lastColon+1:]
		repository = repository[:lastColon]
	}
	return repository, tag, digest
}

func workloadKey(kind, namespace, name string) string {
	return kind + "/" + namespace + "/" + name
}

func findImageInconsistencies(images []ImageRecord) []ImageInconsistency {
	type group struct {
		key    string
		value  ImageInconsistency
		images map[string]struct{}
		values map[string]ImageInconsistencyValue
	}
	groups := make(map[string]*group)
	for _, image := range images {
		key := strings.Join([]string{
			image.Namespace, image.WorkloadKind, image.WorkloadName, image.ContainerType, image.ContainerName,
		}, "\x00")
		entry := groups[key]
		if entry == nil {
			entry = &group{
				key: key,
				value: ImageInconsistency{
					Namespace:     image.Namespace,
					WorkloadKind:  image.WorkloadKind,
					WorkloadName:  image.WorkloadName,
					ContainerName: image.ContainerName,
					ContainerType: image.ContainerType,
				},
				images: make(map[string]struct{}),
				values: make(map[string]ImageInconsistencyValue),
			}
			groups[key] = entry
		}
		entry.images[image.Image] = struct{}{}
		valueKey := image.ClusterID + "\x00" + image.Image
		entry.values[valueKey] = ImageInconsistencyValue{
			ClusterID:   image.ClusterID,
			ClusterName: image.ClusterName,
			Image:       image.Image,
		}
	}
	result := make([]ImageInconsistency, 0)
	for _, entry := range groups {
		if len(entry.images) <= 1 {
			continue
		}
		for _, value := range entry.values {
			entry.value.Values = append(entry.value.Values, value)
		}
		sort.SliceStable(entry.value.Values, func(i, j int) bool {
			left := entry.value.Values[i]
			right := entry.value.Values[j]
			if left.ClusterName != right.ClusterName {
				return left.ClusterName < right.ClusterName
			}
			return left.Image < right.Image
		})
		result = append(result, entry.value)
	}
	sort.SliceStable(result, func(i, j int) bool {
		left := result[i]
		right := result[j]
		if left.Namespace != right.Namespace {
			return left.Namespace < right.Namespace
		}
		if left.WorkloadKind != right.WorkloadKind {
			return left.WorkloadKind < right.WorkloadKind
		}
		if left.WorkloadName != right.WorkloadName {
			return left.WorkloadName < right.WorkloadName
		}
		if left.ContainerName != right.ContainerName {
			return left.ContainerName < right.ContainerName
		}
		return left.ContainerType < right.ContainerType
	})
	return result
}

func sortWorkloadHealthItems(items []WorkloadHealthItem) {
	sort.SliceStable(items, func(i, j int) bool {
		left := items[i]
		right := items[j]
		if left.ClusterName != right.ClusterName {
			return left.ClusterName < right.ClusterName
		}
		if left.Namespace != right.Namespace {
			return left.Namespace < right.Namespace
		}
		if left.Kind != right.Kind {
			return left.Kind < right.Kind
		}
		return left.Name < right.Name
	})
}

func sortHealthWarnings(warnings []HealthWarning) {
	sort.SliceStable(warnings, func(i, j int) bool {
		left := warnings[i]
		right := warnings[j]
		if left.ClusterName != right.ClusterName {
			return left.ClusterName < right.ClusterName
		}
		if left.LastSeen != right.LastSeen {
			return left.LastSeen > right.LastSeen
		}
		return left.InvolvedName < right.InvolvedName
	})
}

func sortImageRecords(images []ImageRecord) {
	sort.SliceStable(images, func(i, j int) bool {
		left := images[i]
		right := images[j]
		if left.ClusterName != right.ClusterName {
			return left.ClusterName < right.ClusterName
		}
		if left.Namespace != right.Namespace {
			return left.Namespace < right.Namespace
		}
		if left.WorkloadKind != right.WorkloadKind {
			return left.WorkloadKind < right.WorkloadKind
		}
		if left.WorkloadName != right.WorkloadName {
			return left.WorkloadName < right.WorkloadName
		}
		return left.ContainerName < right.ContainerName
	})
}

func dedupeStrings(values []string) []string {
	if len(values) == 0 {
		return values
	}
	result := values[:1]
	for _, value := range values[1:] {
		if value != result[len(result)-1] {
			result = append(result, value)
		}
	}
	return result
}

func countPostflightIssues(
	notFound, forbidden, timeout, unavailable, otherError, skipped *int,
	issues []Issue,
) {
	// Reset counters before recounting merged preflight and per-cluster issues.
	*notFound, *forbidden, *timeout, *unavailable, *otherError, *skipped = 0, 0, 0, 0, 0, 0
	countIssues(notFound, forbidden, timeout, unavailable, otherError, skipped, issues)
}

func countIssues(
	notFound, forbidden, timeout, unavailable, otherError, skipped *int,
	issues []Issue,
) {
	for _, issue := range issues {
		switch issue.Status {
		case StatusNotFound:
			*notFound++
		case StatusForbidden:
			*forbidden++
		case StatusTimeout:
			*timeout++
		case StatusUnavailable:
			*unavailable++
		case StatusSkipped:
			*skipped++
		default:
			*otherError++
		}
	}
}
