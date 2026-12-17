package ops

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/futuretea/rancher-mcp-server/internal/policy"
	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"
	"github.com/futuretea/rancher-mcp-server/pkg/client/steve"
)

const (
	configSourceEnv       = "env"
	configSourceConfigMap = "configmap"
	configSourceSecret    = "secret"

	configMatchWorkloadExact   = "workload_exact"
	configMatchWorkloadPartial = "workload_partial"
	configMatchServiceExact    = "service_exact"
	configMatchServicePartial  = "service_partial"

	configMatchedByEnvName     = "env_name"
	configMatchedByKey         = "key"
	configMatchedByContentPath = "content_path"

	maskedConfigValue        = "***"
	maxConfigFallbackObjects = 20
	maxConfigSourcesPerMatch = 50
)

var workloadNamePattern = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9.]*[A-Za-z0-9])?$`)

// ConfigLookupService resolves configuration keys from workload env vars,
// referenced ConfigMaps/Secrets, and same-namespace name-convention objects.
type ConfigLookupService struct {
	clusters ClusterLister
	reader   steve.ResourceReader
	policy   *policy.Engine
	config   Config
	metrics  Metrics
}

// SetMetrics attaches optional observability recording.
func (s *ConfigLookupService) SetMetrics(metrics Metrics) {
	if s != nil {
		s.metrics = metrics
	}
}

// NewConfigLookupService validates dependencies and server-side limits.
func NewConfigLookupService(
	clusters ClusterLister,
	reader steve.ResourceReader,
	engine *policy.Engine,
	cfg Config,
) (*ConfigLookupService, error) {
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
	return &ConfigLookupService{
		clusters: clusters,
		reader:   reader,
		policy:   engine,
		config:   normalized,
	}, nil
}

// Resolve locates workloads or Services matching the requested name and
// extracts the requested configuration key from their configuration sources.
func (s *ConfigLookupService) Resolve(
	ctx context.Context,
	req ConfigLookupRequest,
	requestID string,
) (ConfigLookupResult, error) {
	started := time.Now()
	workload, key, namespace, maxConcurrency, timeout, err := normalizeConfigLookupRequest(&req, s.config)
	if err != nil {
		return ConfigLookupResult{}, err
	}
	if requestID == "" {
		requestID = uuid.NewString()
	}

	catalog, err := s.clusters.ListClusters(ctx, req.Fresh)
	if err != nil {
		return ConfigLookupResult{}, fmt.Errorf("list Rancher clusters: %w", err)
	}
	recordActiveClusters(s.metrics, len(catalog))
	eligible, issues := prepareInspectionClusters(
		catalog, req.Clusters, namespace, req.IncludeInactive, s.policy, s.metrics,
	)
	result := ConfigLookupResult{
		RequestID: requestID,
		Workload:  workload,
		Key:       key,
		Namespace: namespace,
		Summary: ConfigLookupSummary{
			TotalClusters: len(catalog),
		},
		Matches: make([]ConfigWorkloadMatch, 0),
		Issues:  issues,
	}
	if len(req.Clusters) > 0 {
		result.Summary.TotalClusters = len(req.Clusters)
	}

	clusterResults := make([]clusterConfigResult, len(eligible))
	fanoutCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	group, groupCtx := errgroup.WithContext(fanoutCtx)
	group.SetLimit(maxConcurrency)
	for index, cluster := range eligible {
		index, cluster := index, cluster
		group.Go(func() error {
			clusterResults[index] = s.inspectCluster(
				groupCtx, cluster, workload, key, namespace, req.IncludeSecretValues,
			)
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return ConfigLookupResult{}, err
	}

	for _, clusterResult := range clusterResults {
		result.Matches = append(result.Matches, clusterResult.matches...)
		result.Issues = append(result.Issues, clusterResult.issues...)
		result.Summary.WorkloadsMatched += len(clusterResult.matches)
		result.Summary.ConfigMapsChecked += clusterResult.configMapsChecked
		result.Summary.SecretsChecked += clusterResult.secretsChecked
		for _, match := range clusterResult.matches {
			result.Summary.ValuesFound += len(match.Sources)
		}
		if clusterResult.scanned {
			result.Summary.ScannedClusters++
		}
	}
	sortConfigMatches(result.Matches)
	countPostflightIssues(&result.Summary.NotFound, &result.Summary.Forbidden, &result.Summary.Timeout,
		&result.Summary.Unavailable, &result.Summary.Error, &result.Summary.Skipped, result.Issues)
	if len(result.Matches) > maxInspectionItems {
		result.Matches = result.Matches[:maxInspectionItems]
		result.Truncated = true
	}
	for i := range result.Matches {
		if len(result.Matches[i].Sources) > maxConfigSourcesPerMatch {
			result.Matches[i].Sources = result.Matches[i].Sources[:maxConfigSourcesPerMatch]
			result.Truncated = true
		}
	}
	sortIssues(result.Issues)
	recordIssues(s.metrics, result.Issues)
	result.Summary.DurationMS = time.Since(started).Milliseconds()
	return result, nil
}

type clusterConfigResult struct {
	matches           []ConfigWorkloadMatch
	issues            []Issue
	configMapsChecked int
	secretsChecked    int
	scanned           bool
}

type configWorkloadCandidate struct {
	object    unstructured.Unstructured
	namespace string
	kind      string
	name      string
	labels    map[string]string
}

type matchedConfigWorkload struct {
	candidate      configWorkloadCandidate
	nameMatch      string
	matchedService string
}

func (s *ConfigLookupService) inspectCluster(
	ctx context.Context,
	cluster rancherapi.Cluster,
	workloadName, key, namespace string,
	includeSecretValues bool,
) clusterConfigResult {
	clusterCtx, cancel := context.WithTimeout(ctx, s.config.PerClusterTimeout)
	defer cancel()

	result := clusterConfigResult{
		matches: make([]ConfigWorkloadMatch, 0),
		issues:  make([]Issue, 0),
	}
	resolver := &clusterConfigResolver{
		service:             s,
		ctx:                 clusterCtx,
		cluster:             cluster,
		key:                 key,
		includeSecretValues: includeSecretValues && s.config.ShowSensitiveData,
		objects:             make(map[string]*configObject),
		loaded:              make(map[string]bool),
		issueSeen:           make(map[string]struct{}),
		configMapsSet:       make(map[string]struct{}),
		secretsSet:          make(map[string]struct{}),
		fallbackLoaded:      make(map[string]bool),
		fallbackItems:       make(map[string][]unstructured.Unstructured),
	}

	namespaces := []string{namespace}
	if namespace == "" {
		if restricted, ok := s.policy.NamespaceRestriction(cluster.ID); ok {
			namespaces = restricted
		}
	}

	candidates := make([]configWorkloadCandidate, 0)
	for _, targetNamespace := range namespaces {
		listedAny := false
		for _, kind := range inspectionKinds {
			list, err := s.reader.ListResources(clusterCtx, cluster.ID, kind, targetNamespace, nil)
			if err != nil {
				resolver.addIssue(issueFromError(cluster, err))
				continue
			}
			listedAny = true
			for i := range list.Items {
				object := list.Items[i]
				labels, _, _ := unstructured.NestedStringMap(
					object.Object, "spec", "template", "metadata", "labels",
				)
				candidates = append(candidates, configWorkloadCandidate{
					object:    object,
					namespace: object.GetNamespace(),
					kind:      capitalizeKind(kind),
					name:      object.GetName(),
					labels:    labels,
				})
			}
		}
		if listedAny {
			result.scanned = true
		}
	}

	matched := matchWorkloadsByName(candidates, workloadName, true)
	if len(matched) == 0 {
		matched = resolver.matchByService(candidates, workloadName, namespaces, true)
	}
	if len(matched) == 0 {
		matched = matchWorkloadsByName(candidates, workloadName, false)
	}
	if len(matched) == 0 {
		matched = resolver.matchByService(candidates, workloadName, namespaces, false)
	}
	for _, item := range matched {
		sources := resolver.resolveWorkload(item)
		if len(sources) == 0 {
			resolver.addIssue(Issue{
				ClusterID:   cluster.ID,
				ClusterName: cluster.Name,
				Status:      StatusNotFound,
				Message: fmt.Sprintf(
					"key %q was not found in inspected configuration sources for %s %q in namespace %q",
					key, strings.ToLower(item.candidate.kind), item.candidate.name, item.candidate.namespace,
				),
			})
		}
		result.matches = append(result.matches, ConfigWorkloadMatch{
			ClusterID:      cluster.ID,
			ClusterName:    cluster.Name,
			Namespace:      item.candidate.namespace,
			WorkloadKind:   item.candidate.kind,
			WorkloadName:   item.candidate.name,
			NameMatch:      item.nameMatch,
			MatchedService: item.matchedService,
			Sources:        sources,
		})
	}
	result.issues = append(result.issues, resolver.issues...)
	result.configMapsChecked = len(resolver.configMapsSet)
	result.secretsChecked = len(resolver.secretsSet)
	return result
}

func matchWorkloadsByName(
	candidates []configWorkloadCandidate,
	workloadName string,
	exact bool,
) []matchedConfigWorkload {
	needle := strings.ToLower(workloadName)
	matched := make([]matchedConfigWorkload, 0)
	seen := make(map[string]struct{})
	for _, candidate := range candidates {
		key := candidate.namespace + "\x00" + candidate.kind + "\x00" + candidate.name
		if _, exists := seen[key]; exists {
			continue
		}
		lowerName := strings.ToLower(candidate.name)
		if exact && lowerName != needle {
			continue
		}
		if !exact && !strings.Contains(lowerName, needle) {
			continue
		}
		seen[key] = struct{}{}
		nameMatch := configMatchWorkloadPartial
		if exact {
			nameMatch = configMatchWorkloadExact
		}
		matched = append(matched, matchedConfigWorkload{
			candidate: candidate,
			nameMatch: nameMatch,
		})
	}
	return matched
}

func sortConfigMatches(matches []ConfigWorkloadMatch) {
	sort.SliceStable(matches, func(i, j int) bool {
		left := matches[i]
		right := matches[j]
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
		return left.ClusterID < right.ClusterID
	})
}

func sortConfigSources(sources []ConfigSource) {
	sort.SliceStable(sources, func(i, j int) bool {
		left := sources[i]
		right := sources[j]
		if left.SourceType != right.SourceType {
			return left.SourceType < right.SourceType
		}
		if left.Name != right.Name {
			return left.Name < right.Name
		}
		if left.Key != right.Key {
			return left.Key < right.Key
		}
		if left.Container != right.Container {
			return left.Container < right.Container
		}
		if left.EnvName != right.EnvName {
			return left.EnvName < right.EnvName
		}
		return left.MatchedBy < right.MatchedBy
	})
}

func normalizeConfigLookupRequest(
	req *ConfigLookupRequest,
	cfg Config,
) (workload, key, namespace string, maxConcurrency int, timeout time.Duration, err error) {
	workload = strings.TrimSpace(req.Workload)
	if workload == "" {
		return "", "", "", 0, 0, errors.New("workload is required")
	}
	if len(workload) > 253 || !workloadNamePattern.MatchString(workload) {
		return "", "", "", 0, 0, errors.New("workload must be a valid Kubernetes resource or Service name")
	}
	key = strings.TrimSpace(req.Key)
	if key == "" {
		return "", "", "", 0, 0, errors.New("key is required")
	}
	if len(key) > 256 {
		return "", "", "", 0, 0, errors.New("key must be at most 256 characters")
	}
	for _, r := range key {
		if r < 0x20 || r == 0x7f {
			return "", "", "", 0, 0, errors.New("key must not contain control characters")
		}
	}
	namespace = strings.TrimSpace(req.Namespace)
	if namespace != "" {
		namespace, err = normalizeNamespaceName(namespace)
		if err != nil {
			return "", "", "", 0, 0, err
		}
	}
	maxConcurrency, timeout, err = normalizeRequestLimits(req.MaxConcurrency, req.Timeout, cfg)
	if err != nil {
		return "", "", "", 0, 0, err
	}
	if err := validateClusterIDs(req.Clusters); err != nil {
		return "", "", "", 0, 0, err
	}
	return workload, key, namespace, maxConcurrency, timeout, nil
}
