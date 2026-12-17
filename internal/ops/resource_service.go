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
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/futuretea/rancher-mcp-server/internal/policy"
	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"
	"github.com/futuretea/rancher-mcp-server/pkg/client/steve"
)

// ResourceSummaryService aggregates pod requests, limits, and optional metrics.
type ResourceSummaryService struct {
	clusters ClusterLister
	reader   steve.ResourceReader
	policy   *policy.Engine
	config   Config
	metrics  Metrics
}

// SetMetrics attaches optional observability recording.
func (s *ResourceSummaryService) SetMetrics(metrics Metrics) {
	if s != nil {
		s.metrics = metrics
	}
}

// NewResourceSummaryService validates dependencies and limits.
func NewResourceSummaryService(
	clusters ClusterLister,
	reader steve.ResourceReader,
	engine *policy.Engine,
	cfg Config,
) (*ResourceSummaryService, error) {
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
	return &ResourceSummaryService{
		clusters: clusters,
		reader:   reader,
		policy:   engine,
		config:   normalized,
	}, nil
}

// Summarize aggregates pod resources for the requested namespace.
func (s *ResourceSummaryService) Summarize(
	ctx context.Context,
	req ResourceSummaryRequest,
	requestID string,
) (ResourceSummaryResult, error) {
	started := time.Now()
	namespace, groupBy, groupByKey, maxConcurrency, timeout, err := normalizeResourceSummaryRequest(
		&req, s.config,
	)
	if err != nil {
		return ResourceSummaryResult{}, err
	}
	if requestID == "" {
		requestID = uuid.NewString()
	}
	catalog, err := s.clusters.ListClusters(ctx, req.Fresh)
	if err != nil {
		return ResourceSummaryResult{}, fmt.Errorf("list Rancher clusters: %w", err)
	}
	recordActiveClusters(s.metrics, len(catalog))
	eligible, issues := prepareInspectionClusters(catalog, req.Clusters, namespace, req.IncludeInactive, s.policy, s.metrics)
	result := ResourceSummaryResult{
		RequestID: requestID,
		Namespace: namespace,
		GroupBy:   groupBy,
		Summary: ResourceSummarySummary{
			TotalClusters: len(catalog),
		},
		Items:  make([]ResourceSummaryItem, 0),
		Issues: issues,
	}
	if len(req.Clusters) > 0 {
		result.Summary.TotalClusters = len(req.Clusters)
	}

	clusterResults := make([]clusterResourceSummaryResult, len(eligible))
	fanoutCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	group, groupCtx := errgroup.WithContext(fanoutCtx)
	group.SetLimit(maxConcurrency)
	for index, cluster := range eligible {
		index, cluster := index, cluster
		group.Go(func() error {
			clusterResults[index] = s.summarizeCluster(
				groupCtx, cluster, namespace, groupBy, groupByKey, req.LabelSelector, req.IncludeMetrics,
			)
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return ResourceSummaryResult{}, err
	}

	for _, clusterResult := range clusterResults {
		result.Items = append(result.Items, clusterResult.items...)
		result.Issues = append(result.Issues, clusterResult.issues...)
		result.Summary.TotalPods += clusterResult.podCount
		if clusterResult.scanned {
			result.Summary.ScannedClusters++
		}
	}
	result.Summary.Groups = len(result.Items)
	countPostflightIssues(&result.Summary.NotFound, &result.Summary.Forbidden, &result.Summary.Timeout,
		&result.Summary.Unavailable, &result.Summary.Error, &result.Summary.Skipped, result.Issues)
	sortResourceSummaryItems(result.Items)
	if len(result.Items) > maxInspectionItems {
		result.Items = result.Items[:maxInspectionItems]
		result.Truncated = true
	}
	sortIssues(result.Issues)
	recordIssues(s.metrics, result.Issues)
	result.Summary.DurationMS = time.Since(started).Milliseconds()
	return result, nil
}

type clusterResourceSummaryResult struct {
	items    []ResourceSummaryItem
	issues   []Issue
	podCount int
	scanned  bool
}

func (s *ResourceSummaryService) summarizeCluster(
	ctx context.Context,
	cluster rancherapi.Cluster,
	namespace, groupBy, groupByKey, labelSelector string,
	includeMetrics bool,
) clusterResourceSummaryResult {
	clusterCtx, cancel := context.WithTimeout(ctx, s.config.PerClusterTimeout)
	defer cancel()
	result := clusterResourceSummaryResult{
		items:  make([]ResourceSummaryItem, 0),
		issues: make([]Issue, 0),
	}
	pods, err := s.reader.ListResources(
		clusterCtx, cluster.ID, "pod", namespace, &steve.ListOptions{LabelSelector: labelSelector},
	)
	if err != nil {
		result.issues = append(result.issues, issueFromError(cluster, err))
		return result
	}
	result.scanned = true
	result.podCount = len(pods.Items)
	if result.podCount == 0 {
		return result
	}

	usage := map[string]podUsage{}
	metricsOK := false
	if includeMetrics {
		metrics, err := s.reader.ListResources(
			clusterCtx, cluster.ID, "pod.metrics.k8s.io", namespace, nil,
		)
		if err != nil {
			result.issues = append(result.issues, issueFromError(cluster, err))
		} else {
			metricsOK = true
			usage = podUsageFromMetrics(metrics.Items)
		}
	}

	groups := make(map[string]*ResourceSummaryItem)
	for _, pod := range pods.Items {
		group := summaryGroup(pod, namespace, groupBy, groupByKey)
		item := groups[group]
		if item == nil {
			item = &ResourceSummaryItem{
				ClusterID:        cluster.ID,
				ClusterName:      cluster.Name,
				Group:            group,
				MetricsAvailable: includeMetrics && metricsOK,
			}
			groups[group] = item
		}
		requests, limits := podResourceTotals(pod)
		item.PodCount++
		item.CPURequestMilli += requests.CPU
		item.CPULimitMilli += limits.CPU
		item.MemoryRequestBytes += requests.Memory
		item.MemoryLimitBytes += limits.Memory
		if includeMetrics && metricsOK {
			podUsage := usage[pod.GetName()]
			item.CPUUsageMilli += podUsage.CPU
			item.MemoryUsageBytes += podUsage.Memory
		}
	}
	for _, item := range groups {
		result.items = append(result.items, *item)
	}
	return result
}

type resourceValues struct {
	CPU    int64
	Memory int64
}

type podUsage struct {
	CPU    int64
	Memory int64
}

func podResourceTotals(pod unstructured.Unstructured) (resourceValues, resourceValues) {
	var requests, limits resourceValues
	var initRequests, initLimits resourceValues

	for _, specKey := range []string{"containers", "ephemeralContainers"} {
		for _, container := range nestedContainers(pod.Object, specKey) {
			req, lim := containerResources(container)
			requests.CPU += req.CPU
			requests.Memory += req.Memory
			limits.CPU += lim.CPU
			limits.Memory += lim.Memory
		}
	}
	for _, container := range nestedContainers(pod.Object, "initContainers") {
		req, lim := containerResources(container)
		initRequests.CPU = maxInt64(initRequests.CPU, req.CPU)
		initRequests.Memory = maxInt64(initRequests.Memory, req.Memory)
		initLimits.CPU = maxInt64(initLimits.CPU, lim.CPU)
		initLimits.Memory = maxInt64(initLimits.Memory, lim.Memory)
	}
	requests.CPU = maxInt64(requests.CPU, initRequests.CPU)
	requests.Memory = maxInt64(requests.Memory, initRequests.Memory)
	limits.CPU = maxInt64(limits.CPU, initLimits.CPU)
	limits.Memory = maxInt64(limits.Memory, initLimits.Memory)

	overhead := quantityMapResources(pod.Object, "spec", "overhead")
	requests.CPU += overhead.CPU
	requests.Memory += overhead.Memory
	limits.CPU += overhead.CPU
	limits.Memory += overhead.Memory
	return requests, limits
}

func containerResources(container map[string]any) (resourceValues, resourceValues) {
	return quantityMapResources(container, "resources", "requests"),
		quantityMapResources(container, "resources", "limits")
}

func quantityMapResources(object map[string]any, fields ...string) resourceValues {
	raw, found, _ := unstructured.NestedMap(object, fields...)
	if !found {
		return resourceValues{}
	}
	var values resourceValues
	if quantity, ok := parseQuantityString(raw["cpu"]); ok {
		values.CPU = quantity.MilliValue()
	}
	if quantity, ok := parseQuantityString(raw["memory"]); ok {
		values.Memory = quantity.Value()
	}
	return values
}

func parseQuantityString(raw any) (resource.Quantity, bool) {
	text, ok := raw.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return resource.Quantity{}, false
	}
	quantity, err := resource.ParseQuantity(text)
	if err != nil {
		return resource.Quantity{}, false
	}
	return quantity, true
}

func nestedContainers(object map[string]any, field string) []map[string]any {
	raw, found, _ := unstructured.NestedSlice(object, "spec", field)
	if !found {
		return nil
	}
	result := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if container, ok := item.(map[string]any); ok {
			result = append(result, container)
		}
	}
	return result
}

func podUsageFromMetrics(items []unstructured.Unstructured) map[string]podUsage {
	result := make(map[string]podUsage, len(items))
	for _, item := range items {
		containers, found, _ := unstructured.NestedSlice(item.Object, "containers")
		if !found {
			continue
		}
		var usage podUsage
		for _, raw := range containers {
			container, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			values := quantityMapResources(container, "usage")
			usage.CPU += values.CPU
			usage.Memory += values.Memory
		}
		result[item.GetName()] = usage
	}
	return result
}

func summaryGroup(pod unstructured.Unstructured, namespace, groupBy, groupByKey string) string {
	if groupBy == "label" {
		labels := pod.GetLabels()
		if labels != nil {
			if value, ok := labels[groupByKey]; ok && value != "" {
				return value
			}
		}
		return "<none>"
	}
	if pod.GetNamespace() != "" {
		return pod.GetNamespace()
	}
	return namespace
}

func normalizeResourceSummaryRequest(
	req *ResourceSummaryRequest,
	cfg Config,
) (namespace, groupBy, groupByKey string, maxConcurrency int, timeout time.Duration, err error) {
	namespace, err = normalizeNamespaceName(req.Namespace)
	if err != nil {
		return "", "", "", 0, 0, err
	}
	groupBy = strings.ToLower(strings.TrimSpace(req.GroupBy))
	if groupBy == "" {
		groupBy = "namespace"
	}
	if groupBy != "namespace" && groupBy != "label" {
		return "", "", "", 0, 0, fmt.Errorf("group_by must be namespace or label, got %q", req.GroupBy)
	}
	groupByKey = strings.TrimSpace(req.GroupByKey)
	if groupBy == "label" && groupByKey == "" {
		return "", "", "", 0, 0, errors.New("group_by_key is required when group_by=label")
	}
	maxConcurrency, timeout, err = normalizeRequestLimits(req.MaxConcurrency, req.Timeout, cfg)
	if err != nil {
		return "", "", "", 0, 0, err
	}
	if err := validateClusterIDs(req.Clusters); err != nil {
		return "", "", "", 0, 0, err
	}
	return namespace, groupBy, groupByKey, maxConcurrency, timeout, nil
}

func sortResourceSummaryItems(items []ResourceSummaryItem) {
	sort.SliceStable(items, func(i, j int) bool {
		left := items[i]
		right := items[j]
		if left.ClusterName != right.ClusterName {
			return left.ClusterName < right.ClusterName
		}
		return left.Group < right.Group
	})
}

func maxInt64(left, right int64) int64 {
	if left > right {
		return left
	}
	return right
}
