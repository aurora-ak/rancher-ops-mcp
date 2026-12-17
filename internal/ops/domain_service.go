package ops

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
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
	domainMatchExact    = "exact"
	domainMatchWildcard = "wildcard"
	domainDefaultPath   = "DefaultBackend"
)

var domainLabelPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// DomainRouteService resolves a domain to Ingress, Service, and workloads.
type DomainRouteService struct {
	clusters ClusterLister
	reader   steve.ResourceReader
	policy   *policy.Engine
	config   Config
	metrics  Metrics
}

// SetMetrics attaches optional observability recording.
func (s *DomainRouteService) SetMetrics(metrics Metrics) {
	if s != nil {
		s.metrics = metrics
	}
}

// NewDomainRouteService validates dependencies and server-side limits.
func NewDomainRouteService(
	clusters ClusterLister,
	reader steve.ResourceReader,
	engine *policy.Engine,
	cfg Config,
) (*DomainRouteService, error) {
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
	return &DomainRouteService{
		clusters: clusters,
		reader:   reader,
		policy:   engine,
		config:   normalized,
	}, nil
}

// Resolve finds every Ingress route matching the requested domain across the
// selected clusters, then resolves its backend Service and matching workloads.
func (s *DomainRouteService) Resolve(
	ctx context.Context,
	req DomainRouteRequest,
	requestID string,
) (DomainRouteResult, error) {
	started := time.Now()
	host, namespace, maxConcurrency, timeout, err := normalizeDomainRouteRequest(&req, s.config)
	if err != nil {
		return DomainRouteResult{}, err
	}
	if requestID == "" {
		requestID = uuid.NewString()
	}

	catalog, err := s.clusters.ListClusters(ctx, req.Fresh)
	if err != nil {
		return DomainRouteResult{}, fmt.Errorf("list Rancher clusters: %w", err)
	}
	recordActiveClusters(s.metrics, len(catalog))
	eligible, issues := prepareInspectionClusters(
		catalog, req.Clusters, namespace, req.IncludeInactive, s.policy, s.metrics,
	)
	result := DomainRouteResult{
		RequestID: requestID,
		Host:      host,
		Namespace: namespace,
		Summary: DomainRouteSummary{
			TotalClusters: len(catalog),
		},
		Matches: make([]DomainRouteMatch, 0),
		Issues:  issues,
	}
	if len(req.Clusters) > 0 {
		result.Summary.TotalClusters = len(req.Clusters)
	}

	clusterResults := make([]clusterDomainResult, len(eligible))
	fanoutCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	group, groupCtx := errgroup.WithContext(fanoutCtx)
	group.SetLimit(maxConcurrency)
	for index, cluster := range eligible {
		index, cluster := index, cluster
		group.Go(func() error {
			clusterResults[index] = s.inspectClusterDomain(groupCtx, cluster, host, namespace)
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return DomainRouteResult{}, err
	}

	for _, clusterResult := range clusterResults {
		result.Matches = append(result.Matches, clusterResult.matches...)
		result.Issues = append(result.Issues, clusterResult.issues...)
		result.Summary.Ingresses += clusterResult.ingresses
		if clusterResult.scanned {
			result.Summary.ScannedClusters++
		}
	}
	sortDomainMatches(result.Matches)
	result.Summary.Matches = len(result.Matches)
	countPostflightIssues(&result.Summary.NotFound, &result.Summary.Forbidden, &result.Summary.Timeout,
		&result.Summary.Unavailable, &result.Summary.Error, &result.Summary.Skipped, result.Issues)
	if len(result.Matches) > maxInspectionItems {
		result.Matches = result.Matches[:maxInspectionItems]
		result.Truncated = true
	}
	sortIssues(result.Issues)
	recordIssues(s.metrics, result.Issues)
	result.Summary.DurationMS = time.Since(started).Milliseconds()
	return result, nil
}

type clusterDomainResult struct {
	matches   []DomainRouteMatch
	issues    []Issue
	ingresses int
	scanned   bool
}

func (s *DomainRouteService) inspectClusterDomain(
	ctx context.Context,
	cluster rancherapi.Cluster,
	host, namespace string,
) clusterDomainResult {
	clusterCtx, cancel := context.WithTimeout(ctx, s.config.PerClusterTimeout)
	defer cancel()

	result := clusterDomainResult{
		matches: make([]DomainRouteMatch, 0),
		issues:  make([]Issue, 0),
	}
	namespaces := []string{namespace}
	if namespace == "" {
		if restricted, ok := s.policy.NamespaceRestriction(cluster.ID); ok {
			namespaces = restricted
		}
	}
	for _, targetNamespace := range namespaces {
		list, err := s.reader.ListResources(clusterCtx, cluster.ID, "ingress", targetNamespace, nil)
		if err != nil {
			result.issues = append(result.issues, issueFromError(cluster, err))
			continue
		}
		result.scanned = true
		result.ingresses += len(list.Items)
		if targetNamespace != "" {
			s.appendNamespaceMatches(clusterCtx, cluster, targetNamespace, list.Items, host, &result)
			continue
		}
		grouped := make(map[string][]unstructured.Unstructured)
		itemNamespaces := make([]string, 0)
		for _, item := range list.Items {
			namespace := item.GetNamespace()
			if _, seen := grouped[namespace]; !seen {
				itemNamespaces = append(itemNamespaces, namespace)
			}
			grouped[namespace] = append(grouped[namespace], item)
		}
		sort.Strings(itemNamespaces)
		for _, itemNamespace := range itemNamespaces {
			s.appendNamespaceMatches(clusterCtx, cluster, itemNamespace, grouped[itemNamespace], host, &result)
		}
	}
	return result
}

type pendingIngressRoute struct {
	ingress     unstructured.Unstructured
	hostPattern string
	matchType   string
	tls         bool
	tlsSecret   string
	backend     ingressBackend
}

func (s *DomainRouteService) appendNamespaceMatches(
	ctx context.Context,
	cluster rancherapi.Cluster,
	namespace string,
	ingresses []unstructured.Unstructured,
	host string,
	result *clusterDomainResult,
) {
	pending := make([]pendingIngressRoute, 0)
	for _, ingress := range ingresses {
		pattern, matchType, backends := matchingIngressBackends(ingress, host)
		if len(backends) == 0 {
			continue
		}
		tlsEnabled, tlsSecret := ingressTLSForHost(ingress, host)
		for _, backend := range backends {
			pending = append(pending, pendingIngressRoute{
				ingress:     ingress,
				hostPattern: pattern,
				matchType:   matchType,
				tls:         tlsEnabled,
				tlsSecret:   tlsSecret,
				backend:     backend,
			})
		}
	}
	if len(pending) == 0 {
		return
	}

	services, serviceStatus := s.resolveNamespaceServices(ctx, cluster, namespace, pending, result)
	var workloadRecords []domainWorkloadRecord
	if anySelectedService(pending, services) {
		records, issues := s.listDomainWorkloads(ctx, cluster, namespace)
		workloadRecords = records
		result.issues = append(result.issues, issues...)
	}

	for _, route := range pending {
		match := DomainRouteMatch{
			ClusterID:       cluster.ID,
			ClusterName:     cluster.Name,
			Namespace:       namespace,
			IngressName:     route.ingress.GetName(),
			IngressClass:    ingressClassName(route.ingress),
			Host:            host,
			HostPattern:     route.hostPattern,
			MatchType:       route.matchType,
			TLS:             route.tls,
			TLSSecret:       route.tlsSecret,
			Path:            route.backend.path,
			PathType:        route.backend.pathType,
			BackendService:  route.backend.serviceName,
			BackendPort:     route.backend.portText(),
			BackendResource: route.backend.resource,
			ServiceStatus:   serviceStatus[route.backend.serviceName],
			Workloads:       make([]DomainWorkload, 0),
		}
		if service := services[route.backend.serviceName]; service != nil {
			copied := *service
			match.Service = &copied
			match.Workloads = domainWorkloadsForService(copied.Selector, workloadRecords)
		}
		result.matches = append(result.matches, match)
	}
}

func (s *DomainRouteService) resolveNamespaceServices(
	ctx context.Context,
	cluster rancherapi.Cluster,
	namespace string,
	pending []pendingIngressRoute,
	result *clusterDomainResult,
) (map[string]*DomainServiceInfo, map[string]Status) {
	services := make(map[string]*DomainServiceInfo)
	statuses := make(map[string]Status)
	if !needsServices(pending) {
		return services, statuses
	}
	list, err := s.reader.ListResources(ctx, cluster.ID, "service", namespace, nil)
	if err != nil {
		issue := issueFromError(cluster, err)
		result.issues = append(result.issues, issue)
		for _, route := range pending {
			if route.backend.serviceName != "" {
				statuses[route.backend.serviceName] = issue.Status
			}
		}
		return services, statuses
	}
	for i := range list.Items {
		service := &list.Items[i]
		info := domainServiceInfo(*service)
		services[service.GetName()] = &info
	}
	reportedMissing := make(map[string]struct{})
	for _, route := range pending {
		name := route.backend.serviceName
		if name == "" {
			continue
		}
		if _, ok := services[name]; ok {
			statuses[name] = StatusFound
			continue
		}
		statuses[name] = StatusNotFound
		if _, reported := reportedMissing[name]; reported {
			continue
		}
		reportedMissing[name] = struct{}{}
		result.issues = append(result.issues, Issue{
			ClusterID:   cluster.ID,
			ClusterName: cluster.Name,
			Status:      StatusNotFound,
			Message:     fmt.Sprintf("ingress backend service %q was not found in namespace %q", name, namespace),
		})
	}
	return services, statuses
}

func needsServices(pending []pendingIngressRoute) bool {
	for _, route := range pending {
		if route.backend.serviceName != "" {
			return true
		}
	}
	return false
}

func anySelectedService(
	pending []pendingIngressRoute,
	services map[string]*DomainServiceInfo,
) bool {
	for _, route := range pending {
		if service := services[route.backend.serviceName]; service != nil && len(service.Selector) > 0 {
			return true
		}
	}
	return false
}

type domainWorkloadRecord struct {
	workload DomainWorkload
	labels   map[string]string
}

func (s *DomainRouteService) listDomainWorkloads(
	ctx context.Context,
	cluster rancherapi.Cluster,
	namespace string,
) ([]domainWorkloadRecord, []Issue) {
	records := make([]domainWorkloadRecord, 0)
	issues := make([]Issue, 0)
	for _, kind := range inspectionKinds {
		list, err := s.reader.ListResources(ctx, cluster.ID, kind, namespace, nil)
		if err != nil {
			issues = append(issues, issueFromError(cluster, err))
			continue
		}
		for i := range list.Items {
			object := list.Items[i]
			health := workloadHealthItem(cluster, namespace, kind, object)
			labels, _, _ := unstructured.NestedStringMap(object.Object, "spec", "template", "metadata", "labels")
			records = append(records, domainWorkloadRecord{
				workload: DomainWorkload{
					Kind:        health.Kind,
					Name:        health.Name,
					Ready:       health.Ready,
					Desired:     health.Desired,
					Updated:     health.Updated,
					Unavailable: health.Unavailable,
					ReadyRatio:  health.ReadyRatio,
					Status:      health.Status,
					Age:         health.Age,
					Images:      health.Images,
				},
				labels: labels,
			})
		}
	}
	sort.SliceStable(records, func(i, j int) bool {
		if records[i].workload.Kind != records[j].workload.Kind {
			return records[i].workload.Kind < records[j].workload.Kind
		}
		return records[i].workload.Name < records[j].workload.Name
	})
	return records, issues
}

func domainWorkloadsForService(
	selector map[string]string,
	records []domainWorkloadRecord,
) []DomainWorkload {
	matches := make([]DomainWorkload, 0)
	if len(selector) == 0 {
		return matches
	}
	for _, record := range records {
		if labelsContain(record.labels, selector) {
			matches = append(matches, record.workload)
		}
	}
	return matches
}

func labelsContain(labels, selector map[string]string) bool {
	for key, expected := range selector {
		value, ok := labels[key]
		if !ok || value != expected {
			return false
		}
	}
	return true
}

type ingressBackend struct {
	path          string
	pathType      string
	serviceName   string
	portName      string
	portNumber    int32
	hasPortNumber bool
	resource      string
}

func (b ingressBackend) portText() string {
	if b.portName != "" {
		return b.portName
	}
	if b.hasPortNumber {
		return strconv.Itoa(int(b.portNumber))
	}
	return ""
}

func matchingIngressBackends(
	ingress unstructured.Unstructured,
	queriedHost string,
) (string, string, []ingressBackend) {
	rules, _, _ := unstructured.NestedSlice(ingress.Object, "spec", "rules")
	backends := make([]ingressBackend, 0)
	matchedPattern := ""
	matchType := ""
	for _, rawRule := range rules {
		rule, ok := rawRule.(map[string]any)
		if !ok {
			continue
		}
		pattern, _ := rule["host"].(string)
		if pattern == "" {
			continue
		}
		matched, kind := matchIngressHost(queriedHost, pattern)
		if !matched {
			continue
		}
		if matchedPattern == "" || kind == domainMatchExact {
			matchedPattern = pattern
			matchType = kind
		}
		paths, _, _ := unstructured.NestedSlice(rule, "http", "paths")
		if len(paths) == 0 {
			if backend, ok := defaultIngressBackend(ingress); ok {
				backends = append(backends, backend)
			}
			continue
		}
		for _, rawPath := range paths {
			pathEntry, ok := rawPath.(map[string]any)
			if !ok {
				continue
			}
			path, _ := pathEntry["path"].(string)
			pathType, _ := pathEntry["pathType"].(string)
			if backend, ok := parseIngressBackend(pathEntry, path, pathType); ok {
				backends = append(backends, backend)
			}
		}
	}
	return matchedPattern, matchType, backends
}

func defaultIngressBackend(ingress unstructured.Unstructured) (ingressBackend, bool) {
	root := ingress.Object
	if backend, found, _ := unstructured.NestedMap(root, "spec", "defaultBackend"); found {
		return parseIngressBackend(map[string]any{"backend": backend}, "", domainDefaultPath)
	}
	if backend, found, _ := unstructured.NestedMap(root, "spec", "backend"); found {
		return parseIngressBackend(map[string]any{"backend": backend}, "", domainDefaultPath)
	}
	return ingressBackend{}, false
}

func parseIngressBackend(
	root map[string]any,
	path, pathType string,
) (ingressBackend, bool) {
	backend, found, _ := unstructured.NestedMap(root, "backend")
	if !found {
		return ingressBackend{}, false
	}
	result := ingressBackend{path: path, pathType: pathType}
	if service, found, _ := unstructured.NestedMap(backend, "service"); found {
		result.serviceName, _ = service["name"].(string)
		if port, ok := service["port"].(map[string]any); ok {
			result.portName, _ = port["name"].(string)
			if number, ok := int32Value(port["number"]); ok {
				result.portNumber = number
				result.hasPortNumber = true
			}
		}
	}
	if result.serviceName == "" {
		result.serviceName, _ = backend["serviceName"].(string)
		if portName, ok := backend["servicePort"].(string); ok {
			result.portName = portName
		} else if number, ok := int32Value(backend["servicePort"]); ok {
			result.portNumber = number
			result.hasPortNumber = true
		}
	}
	if result.serviceName == "" {
		if resource, found, _ := unstructured.NestedMap(backend, "resource"); found {
			apiGroup, _ := resource["apiGroup"].(string)
			kind, _ := resource["kind"].(string)
			name, _ := resource["name"].(string)
			if kind != "" && name != "" {
				result.resource = kind + "/" + name
				if apiGroup != "" {
					result.resource = apiGroup + "/" + result.resource
				}
			}
		}
	}
	if result.serviceName == "" && result.resource == "" {
		return ingressBackend{}, false
	}
	if result.serviceName == "" {
		return result, true
	}
	return result, true
}

func matchIngressHost(queriedHost, pattern string) (bool, string) {
	pattern = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(pattern), "."))
	if pattern == "" {
		return false, ""
	}
	if pattern == queriedHost {
		return true, domainMatchExact
	}
	if !strings.HasPrefix(pattern, "*.") {
		return false, ""
	}
	suffix := pattern[1:]
	if !strings.HasSuffix(queriedHost, suffix) {
		return false, ""
	}
	prefix := strings.TrimSuffix(queriedHost, suffix)
	if prefix == "" || strings.Contains(prefix, ".") {
		return false, ""
	}
	return true, domainMatchWildcard
}

func ingressTLSForHost(ingress unstructured.Unstructured, queriedHost string) (bool, string) {
	entries, _, _ := unstructured.NestedSlice(ingress.Object, "spec", "tls")
	for _, rawEntry := range entries {
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			continue
		}
		secretName, _ := entry["secretName"].(string)
		hosts, _, _ := unstructured.NestedSlice(entry, "hosts")
		if len(hosts) == 0 {
			return true, secretName
		}
		for _, rawHost := range hosts {
			host, ok := rawHost.(string)
			if !ok {
				continue
			}
			if matched, _ := matchIngressHost(queriedHost, host); matched {
				return true, secretName
			}
		}
	}
	return false, ""
}

func ingressClassName(ingress unstructured.Unstructured) string {
	if name, found, _ := unstructured.NestedString(ingress.Object, "spec", "ingressClassName"); found && name != "" {
		return name
	}
	annotations := ingress.GetAnnotations()
	if annotations == nil {
		return ""
	}
	return annotations["kubernetes.io/ingress.class"]
}

func domainServiceInfo(service unstructured.Unstructured) DomainServiceInfo {
	info := DomainServiceInfo{
		Name:  service.GetName(),
		Ports: make([]DomainServicePort, 0),
	}
	info.Type, _, _ = unstructured.NestedString(service.Object, "spec", "type")
	info.ClusterIP, _, _ = unstructured.NestedString(service.Object, "spec", "clusterIP")
	info.ExternalName, _, _ = unstructured.NestedString(service.Object, "spec", "externalName")
	if selector, found, _ := unstructured.NestedStringMap(service.Object, "spec", "selector"); found && len(selector) > 0 {
		info.Selector = selector
	}
	ports, _, _ := unstructured.NestedSlice(service.Object, "spec", "ports")
	for _, rawPort := range ports {
		portMap, ok := rawPort.(map[string]any)
		if !ok {
			continue
		}
		port := DomainServicePort{}
		port.Name, _ = portMap["name"].(string)
		port.Port, _ = int32Value(portMap["port"])
		port.Protocol, _ = portMap["protocol"].(string)
		port.TargetPort = targetPortText(portMap["targetPort"])
		info.Ports = append(info.Ports, port)
	}
	sort.SliceStable(info.Ports, func(i, j int) bool {
		if info.Ports[i].Port != info.Ports[j].Port {
			return info.Ports[i].Port < info.Ports[j].Port
		}
		return info.Ports[i].Name < info.Ports[j].Name
	})
	return info
}

func targetPortText(raw any) string {
	switch value := raw.(type) {
	case string:
		return value
	case int64:
		return strconv.FormatInt(value, 10)
	case int32:
		return strconv.FormatInt(int64(value), 10)
	case int:
		return strconv.Itoa(value)
	case float64:
		return strconv.FormatFloat(value, 'f', -1, 64)
	default:
		return ""
	}
}

func int32Value(raw any) (int32, bool) {
	switch value := raw.(type) {
	case int64:
		return int32(value), true
	case int32:
		return value, true
	case int:
		return int32(value), true
	case float64:
		return int32(value), true
	default:
		return 0, false
	}
}

func sortDomainMatches(matches []DomainRouteMatch) {
	sort.SliceStable(matches, func(i, j int) bool {
		left := matches[i]
		right := matches[j]
		if left.ClusterName != right.ClusterName {
			return left.ClusterName < right.ClusterName
		}
		if left.Namespace != right.Namespace {
			return left.Namespace < right.Namespace
		}
		if left.IngressName != right.IngressName {
			return left.IngressName < right.IngressName
		}
		if left.Path != right.Path {
			return left.Path < right.Path
		}
		if left.BackendService != right.BackendService {
			return left.BackendService < right.BackendService
		}
		return left.ClusterID < right.ClusterID
	})
}

func normalizeDomainRouteRequest(
	req *DomainRouteRequest,
	cfg Config,
) (host, namespace string, maxConcurrency int, timeout time.Duration, err error) {
	host, err = normalizeDomain(req.Domain)
	if err != nil {
		return "", "", 0, 0, err
	}
	namespace = strings.TrimSpace(req.Namespace)
	if namespace != "" {
		namespace, err = normalizeNamespaceName(namespace)
		if err != nil {
			return "", "", 0, 0, err
		}
	}
	maxConcurrency, timeout, err = normalizeRequestLimits(req.MaxConcurrency, req.Timeout, cfg)
	if err != nil {
		return "", "", 0, 0, err
	}
	if err := validateClusterIDs(req.Clusters); err != nil {
		return "", "", 0, 0, err
	}
	return host, namespace, maxConcurrency, timeout, nil
}

// normalizeDomain accepts a bare hostname or URL and returns a lowercase DNS
// host. Errors never echo the raw input so URL credentials cannot leak.
func normalizeDomain(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", errors.New("domain is required")
	}
	if strings.Contains(value, "://") {
		parsed, err := url.Parse(value)
		if err != nil || parsed.Hostname() == "" {
			return "", errors.New("domain must be a valid hostname or URL")
		}
		if port := parsed.Port(); port != "" {
			portNumber, portErr := strconv.Atoi(port)
			if portErr != nil || portNumber < 1 || portNumber > 65535 {
				return "", errors.New("domain must be a valid hostname or URL")
			}
		}
		value = parsed.Hostname()
	} else {
		value = strings.TrimPrefix(value, "//")
		if index := strings.IndexAny(value, "/?#"); index >= 0 {
			value = value[:index]
		}
		if host, port, splitErr := net.SplitHostPort(value); splitErr == nil {
			portNumber, portErr := strconv.Atoi(port)
			if portErr != nil || portNumber < 1 || portNumber > 65535 {
				return "", errors.New("domain must be a valid hostname or URL")
			}
			value = host
		} else if strings.ContainsAny(value, ":[]@") {
			return "", errors.New("domain must be a valid hostname or URL")
		}
	}
	value = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
	if value == "" || len(value) > 253 {
		return "", errors.New("domain must be a valid fully qualified DNS name")
	}
	if net.ParseIP(value) != nil {
		return "", errors.New("domain must be a DNS name, not an IP address")
	}
	labels := strings.Split(value, ".")
	if len(labels) < 2 {
		return "", errors.New("domain must be a valid fully qualified DNS name")
	}
	for _, label := range labels {
		if !domainLabelPattern.MatchString(label) {
			return "", errors.New("domain must be a valid fully qualified DNS name")
		}
	}
	return value, nil
}
