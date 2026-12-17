package ops

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"

	"github.com/futuretea/rancher-mcp-server/internal/policy"
)

const (
	defaultMaxConcurrency    = 8
	defaultPerClusterTimeout = 5 * time.Second
	defaultFanoutTimeout     = 12 * time.Second
	defaultPlanTTL           = 10 * time.Minute
	maxConcurrencyLimit      = 32
	maxTimeout               = 2 * time.Minute
)

var namespaceNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// ClusterLister lists the Rancher-managed cluster catalog.
type ClusterLister interface {
	ListClusters(ctx context.Context, fresh bool) ([]rancherapi.Cluster, error)
}

// NamespaceFinder checks whether one exact namespace exists in a cluster.
type NamespaceFinder interface {
	FindNamespace(ctx context.Context, clusterID, name string) (*rancherapi.Namespace, error)
}

// Service coordinates policy checks and bounded fan-out.
type Service struct {
	clusters   ClusterLister
	namespaces NamespaceFinder
	policy     *policy.Engine
	config     Config
	metrics    Metrics
}

// SetMetrics attaches optional observability recording.
func (s *Service) SetMetrics(metrics Metrics) {
	if s != nil {
		s.metrics = metrics
	}
}

// NewService validates dependencies and server-side limits.
func NewService(clusters ClusterLister, namespaces NamespaceFinder, engine *policy.Engine, cfg Config) (*Service, error) {
	if clusters == nil {
		return nil, errors.New("cluster lister is required")
	}
	if namespaces == nil {
		return nil, errors.New("namespace finder is required")
	}
	if engine == nil {
		return nil, errors.New("policy engine is required")
	}
	cfg, err := normalizeConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &Service{
		clusters:   clusters,
		namespaces: namespaces,
		policy:     engine,
		config:     cfg,
	}, nil
}

func normalizeConfig(cfg Config) (Config, error) {
	if cfg.MaxConcurrency <= 0 {
		cfg.MaxConcurrency = defaultMaxConcurrency
	}
	if cfg.MaxConcurrency > maxConcurrencyLimit {
		return Config{}, fmt.Errorf("max concurrency must be at most %d", maxConcurrencyLimit)
	}
	if cfg.PerClusterTimeout <= 0 {
		cfg.PerClusterTimeout = defaultPerClusterTimeout
	}
	if cfg.FanoutTimeout <= 0 {
		cfg.FanoutTimeout = defaultFanoutTimeout
	}
	if cfg.PerClusterTimeout > maxTimeout {
		return Config{}, fmt.Errorf("per-cluster timeout must be at most %s", maxTimeout)
	}
	if cfg.FanoutTimeout > maxTimeout {
		return Config{}, fmt.Errorf("fanout timeout must be at most %s", maxTimeout)
	}
	if cfg.PlanTTL == 0 {
		cfg.PlanTTL = defaultPlanTTL
	}
	if cfg.PlanTTL < time.Minute || cfg.PlanTTL > time.Hour {
		return Config{}, fmt.Errorf("plan TTL must be between 1m and 1h")
	}
	return cfg, nil
}

// SearchNamespace searches all selected clusters concurrently. A failure in one
// cluster is returned as a classified issue and does not cancel other work.
func (s *Service) SearchNamespace(
	ctx context.Context,
	req NamespaceSearchRequest,
	requestID string,
) (NamespaceSearchResult, error) {
	started := time.Now()
	if err := validateRequest(&req, s.config); err != nil {
		return NamespaceSearchResult{}, err
	}
	if requestID == "" {
		requestID = uuid.NewString()
	}

	clusters, err := s.clusters.ListClusters(ctx, req.Fresh)
	if err != nil {
		return NamespaceSearchResult{}, fmt.Errorf("list Rancher clusters: %w", err)
	}
	recordActiveClusters(s.metrics, len(clusters))

	candidates, missing, err := selectClusters(clusters, req.Clusters)
	if err != nil {
		return NamespaceSearchResult{}, err
	}

	result := NamespaceSearchResult{
		RequestID: requestID,
		Name:      req.Name,
		Matches:   make([]NamespaceMatch, 0),
		Issues:    make([]Issue, 0),
	}
	if len(missing) > 0 {
		result.Summary.Total += len(missing)
		result.Summary.NotFound += len(missing)
		for _, clusterID := range missing {
			result.Issues = append(result.Issues, Issue{
				ClusterID: clusterID,
				Status:    StatusNotFound,
				Message:   "cluster ID was not returned by the Rancher cluster catalog",
			})
		}
	}

	eligible := make([]rancherapi.Cluster, 0, len(candidates))
	for _, cluster := range candidates {
		result.Summary.Total++
		if !req.IncludeInactive && !strings.EqualFold(cluster.State, "active") {
			result.Summary.Skipped++
			result.Issues = append(result.Issues, Issue{
				ClusterID:   cluster.ID,
				ClusterName: cluster.Name,
				Status:      StatusSkipped,
				Message:     fmt.Sprintf("cluster state is %q", cluster.State),
			})
			continue
		}
		decision := s.policy.AuthorizeRead(cluster.ID, req.Name)
		if !decision.Allowed {
			recordPolicyDenial(s.metrics)
			result.Summary.Skipped++
			result.Issues = append(result.Issues, Issue{
				ClusterID:   cluster.ID,
				ClusterName: cluster.Name,
				Status:      StatusSkipped,
				Message:     decision.Reason,
			})
			continue
		}
		eligible = append(eligible, cluster)
	}

	queryResults := make([]clusterQueryResult, len(eligible))
	fanoutCtx, cancelFanout := context.WithTimeout(ctx, req.Timeout)
	defer cancelFanout()

	group, groupCtx := errgroup.WithContext(fanoutCtx)
	group.SetLimit(req.MaxConcurrency)
	for index, cluster := range eligible {
		index, cluster := index, cluster
		group.Go(func() error {
			queryResults[index] = s.queryCluster(groupCtx, cluster, req.Name)
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return NamespaceSearchResult{}, err
	}

	for _, queryResult := range queryResults {
		if queryResult.match != nil {
			result.Matches = append(result.Matches, *queryResult.match)
			result.Summary.Found++
			continue
		}
		result.addIssue(queryResult.issue)
	}
	sortMatches(result.Matches)
	sortIssues(result.Issues)
	recordIssues(s.metrics, result.Issues)
	result.Summary.DurationMS = time.Since(started).Milliseconds()
	return result, nil
}

func validateRequest(req *NamespaceSearchRequest, cfg Config) error {
	name, err := normalizeNamespaceName(req.Name)
	if err != nil {
		return err
	}
	req.Name = name
	req.MaxConcurrency, req.Timeout, err = normalizeRequestLimits(req.MaxConcurrency, req.Timeout, cfg)
	if err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(req.Clusters))
	for _, clusterID := range req.Clusters {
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

func normalizeNamespaceName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("namespace name is required")
	}
	if len(name) > 63 || !namespaceNamePattern.MatchString(name) {
		return "", errors.New("namespace name must be a valid DNS-1123 label")
	}
	return name, nil
}

func normalizeRequestLimits(maxConcurrency int, timeout time.Duration, cfg Config) (int, time.Duration, error) {
	if maxConcurrency == 0 {
		maxConcurrency = cfg.MaxConcurrency
	}
	if maxConcurrency < 1 || maxConcurrency > maxConcurrencyLimit {
		return 0, 0, fmt.Errorf("max_concurrency must be between 1 and %d", maxConcurrencyLimit)
	}
	if maxConcurrency > cfg.MaxConcurrency {
		maxConcurrency = cfg.MaxConcurrency
	}
	if timeout == 0 {
		timeout = cfg.FanoutTimeout
	}
	if timeout < 0 || timeout > maxTimeout {
		return 0, 0, fmt.Errorf("timeout must be greater than zero and at most %s", maxTimeout)
	}
	if timeout > cfg.FanoutTimeout {
		timeout = cfg.FanoutTimeout
	}
	if timeout <= 0 {
		return 0, 0, errors.New("timeout must be greater than zero")
	}
	return maxConcurrency, timeout, nil
}

func selectClusters(
	catalog []rancherapi.Cluster,
	requested []string,
) ([]rancherapi.Cluster, []string, error) {
	if len(requested) == 0 {
		return slices.Clone(catalog), nil, nil
	}

	byID := make(map[string]rancherapi.Cluster, len(catalog))
	for _, cluster := range catalog {
		byID[cluster.ID] = cluster
	}
	selected := make([]rancherapi.Cluster, 0, len(requested))
	missing := make([]string, 0)
	for _, clusterID := range requested {
		cluster, ok := byID[clusterID]
		if !ok {
			missing = append(missing, clusterID)
			continue
		}
		selected = append(selected, cluster)
	}
	return selected, missing, nil
}

type clusterQueryResult struct {
	match *NamespaceMatch
	issue *Issue
}

func (s *Service) queryCluster(
	ctx context.Context,
	cluster rancherapi.Cluster,
	namespace string,
) clusterQueryResult {
	clusterCtx, cancel := context.WithTimeout(ctx, s.config.PerClusterTimeout)
	defer cancel()

	found, err := s.namespaces.FindNamespace(clusterCtx, cluster.ID, namespace)
	if err != nil {
		status, retryable, message := classifyError(err)
		return clusterQueryResult{issue: &Issue{
			ClusterID:   cluster.ID,
			ClusterName: cluster.Name,
			Status:      status,
			Message:     message,
			Retryable:   retryable,
		}}
	}
	if found == nil {
		return clusterQueryResult{issue: nil, match: nil}
	}
	return clusterQueryResult{match: &NamespaceMatch{
		ClusterID:   cluster.ID,
		ClusterName: cluster.Name,
		Status:      StatusFound,
		ProjectID:   found.ProjectID,
	}}
}

func classifyError(err error) (Status, bool, string) {
	if err == nil {
		return StatusError, false, "unknown error"
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return StatusTimeout, true, "request timed out"
	}

	var apiErr *rancherapi.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case httpStatusUnauthorized, httpStatusForbidden:
			return StatusForbidden, false, "token does not have permission to read this namespace"
		case httpStatusNotFound:
			return StatusNotFound, false, "namespace or cluster was not found"
		case httpStatusTooManyRequests:
			return StatusUnavailable, true, "Rancher rate limited the request"
		}
		if apiErr.StatusCode >= 500 {
			return StatusUnavailable, true, "Rancher or the cluster agent is unavailable"
		}
		return StatusError, apiErr.Retryable, apiErr.Error()
	}

	switch {
	case apierrors.IsUnauthorized(err), apierrors.IsForbidden(err):
		return StatusForbidden, false, "token does not have permission to read this resource"
	case apierrors.IsNotFound(err):
		return StatusNotFound, false, "resource was not found"
	case apierrors.IsTooManyRequests(err):
		return StatusUnavailable, true, "Kubernetes API rate limited the request"
	case apierrors.IsTimeout(err), apierrors.IsServerTimeout(err):
		return StatusTimeout, true, "request timed out"
	case apierrors.IsServiceUnavailable(err):
		return StatusUnavailable, true, "Kubernetes API is unavailable"
	}

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return StatusTimeout, true, "request timed out"
	}
	var unknownAuthority x509.UnknownAuthorityError
	if errors.As(err, &unknownAuthority) {
		return StatusUnavailable, false, "Rancher TLS certificate is not trusted"
	}
	var recordHeader tls.RecordHeaderError
	if errors.As(err, &recordHeader) {
		return StatusUnavailable, false, "TLS handshake with Rancher failed"
	}

	// DNS, connection, TLS, and proxy failures are transport availability
	// problems. Their detailed text may include hostnames, but not credentials.
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) || strings.Contains(err.Error(), "request rancher API:") {
		return StatusUnavailable, true, "Rancher or the cluster agent is unavailable"
	}
	return StatusError, false, err.Error()
}

const (
	httpStatusUnauthorized    = 401
	httpStatusForbidden       = 403
	httpStatusNotFound        = 404
	httpStatusTooManyRequests = 429
)

func (r *NamespaceSearchResult) addIssue(issue *Issue) {
	if issue == nil {
		r.Summary.NotFound++
		return
	}
	r.Issues = append(r.Issues, *issue)
	switch issue.Status {
	case StatusForbidden:
		r.Summary.Forbidden++
	case StatusTimeout:
		r.Summary.Timeout++
	case StatusUnavailable:
		r.Summary.Unavailable++
	case StatusSkipped:
		r.Summary.Skipped++
	case StatusNotFound:
		r.Summary.NotFound++
	default:
		r.Summary.Error++
	}
}

func sortMatches(matches []NamespaceMatch) {
	sort.SliceStable(matches, func(i, j int) bool {
		left := strings.ToLower(matches[i].ClusterName)
		right := strings.ToLower(matches[j].ClusterName)
		if left != right {
			return left < right
		}
		return matches[i].ClusterID < matches[j].ClusterID
	})
}

func sortIssues(issues []Issue) {
	sort.SliceStable(issues, func(i, j int) bool {
		left := strings.ToLower(issues[i].ClusterName)
		right := strings.ToLower(issues[j].ClusterName)
		if left != right {
			return left < right
		}
		if issues[i].ClusterID != issues[j].ClusterID {
			return issues[i].ClusterID < issues[j].ClusterID
		}
		return issues[i].Status < issues[j].Status
	})
}
