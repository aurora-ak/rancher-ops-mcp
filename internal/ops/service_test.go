package ops

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"

	"github.com/futuretea/rancher-mcp-server/internal/policy"
)

func TestSearchNamespace_ClassifiesPartialFailuresAndSorts(t *testing.T) {
	t.Parallel()
	clusters := []rancherapi.Cluster{
		{ID: "c-b", Name: "bravo", State: "active"},
		{ID: "c-a", Name: "alpha", State: "active"},
		{ID: "c-c", Name: "charlie", State: "active"},
		{ID: "c-d", Name: "delta", State: "active"},
	}
	finder := &fakeNamespaceFinder{find: func(ctx context.Context, clusterID, _ string) (*rancherapi.Namespace, error) {
		switch clusterID {
		case "c-a":
			return &rancherapi.Namespace{Name: "aiart-release", ClusterID: clusterID, ProjectID: "p-1"}, nil
		case "c-b":
			return nil, &rancherapi.APIError{StatusCode: 403, Message: "denied"}
		case "c-c":
			return nil, nil
		case "c-d":
			<-ctx.Done()
			return nil, ctx.Err()
		default:
			return nil, errors.New("unexpected cluster")
		}
	}}
	service := newTestService(t, clusters, finder, Config{
		MaxConcurrency:    4,
		PerClusterTimeout: 20 * time.Millisecond,
		FanoutTimeout:     100 * time.Millisecond,
	}, policy.Config{})

	result, err := service.SearchNamespace(context.Background(), NamespaceSearchRequest{
		Name: "aiart-release",
	}, "req-1")
	if err != nil {
		t.Fatalf("SearchNamespace() error = %v", err)
	}
	if result.Summary.Total != 4 || result.Summary.Found != 1 || result.Summary.NotFound != 1 ||
		result.Summary.Forbidden != 1 || result.Summary.Timeout != 1 {
		t.Fatalf("summary = %#v", result.Summary)
	}
	if len(result.Matches) != 1 || result.Matches[0].ClusterID != "c-a" {
		t.Fatalf("matches = %#v", result.Matches)
	}
	if len(result.Issues) != 2 {
		t.Fatalf("issues = %#v, want forbidden and timeout only", result.Issues)
	}
	if result.Issues[0].ClusterID != "c-b" || result.Issues[0].Status != StatusForbidden {
		t.Fatalf("first issue = %#v", result.Issues[0])
	}
	if result.Issues[1].ClusterID != "c-d" || result.Issues[1].Status != StatusTimeout {
		t.Fatalf("second issue = %#v", result.Issues[1])
	}
}

func TestSearchNamespace_PolicyAndInactiveClustersAreSkippedBeforeRequest(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	finder := &fakeNamespaceFinder{find: func(_ context.Context, clusterID, _ string) (*rancherapi.Namespace, error) {
		calls.Add(1)
		return &rancherapi.Namespace{Name: "app", ClusterID: clusterID}, nil
	}}
	clusters := []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
		{ID: "c-b", Name: "bravo", State: "active"},
		{ID: "c-c", Name: "charlie", State: "unavailable"},
	}
	service := newTestService(t, clusters, finder, Config{
		MaxConcurrency:    2,
		PerClusterTimeout: time.Second,
		FanoutTimeout:     time.Second,
	}, policy.Config{
		AllowedClusters:   []string{"c-a", "c-c"},
		AllowedNamespaces: map[string][]string{"c-a": {"app"}},
	})

	result, err := service.SearchNamespace(context.Background(), NamespaceSearchRequest{Name: "app"}, "")
	if err != nil {
		t.Fatalf("SearchNamespace() error = %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("finder calls = %d, want 1", calls.Load())
	}
	if result.Summary.Skipped != 2 || result.Summary.Found != 1 {
		t.Fatalf("summary = %#v", result.Summary)
	}
}

func TestSearchNamespace_BoundsConcurrency(t *testing.T) {
	t.Parallel()
	clusters := make([]rancherapi.Cluster, 20)
	for i := range clusters {
		clusters[i] = rancherapi.Cluster{ID: "c-" + string(rune('a'+i)), Name: string(rune('a' + i)), State: "active"}
	}
	var active atomic.Int32
	var maxActive atomic.Int32
	finder := &fakeNamespaceFinder{find: func(_ context.Context, clusterID, _ string) (*rancherapi.Namespace, error) {
		current := active.Add(1)
		for {
			maximum := maxActive.Load()
			if current <= maximum || maxActive.CompareAndSwap(maximum, current) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		active.Add(-1)
		return nil, nil
	}}
	service := newTestService(t, clusters, finder, Config{
		MaxConcurrency:    2,
		PerClusterTimeout: time.Second,
		FanoutTimeout:     time.Second,
	}, policy.Config{})

	if _, err := service.SearchNamespace(context.Background(), NamespaceSearchRequest{
		Name:           "app",
		MaxConcurrency: 2,
	}, ""); err != nil {
		t.Fatalf("SearchNamespace() error = %v", err)
	}
	if got := maxActive.Load(); got > 2 {
		t.Fatalf("max active requests = %d, want <= 2", got)
	}
}

func TestSearchNamespace_RejectsInvalidInput(t *testing.T) {
	t.Parallel()
	service := newTestService(t, nil, &fakeNamespaceFinder{}, Config{
		MaxConcurrency:    2,
		PerClusterTimeout: time.Second,
		FanoutTimeout:     time.Second,
	}, policy.Config{})
	for _, name := range []string{"", "UPPER", "-bad", "bad_"} {
		if _, err := service.SearchNamespace(context.Background(), NamespaceSearchRequest{Name: name}, ""); err == nil {
			t.Fatalf("namespace %q should be rejected", name)
		}
	}
}

func TestSearchNamespace_ClassifiesTransportFailureAsUnavailable(t *testing.T) {
	t.Parallel()
	finder := &fakeNamespaceFinder{find: func(_ context.Context, _, _ string) (*rancherapi.Namespace, error) {
		return nil, errors.New("request rancher API: connection refused")
	}}
	service := newTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
	}, finder, Config{
		MaxConcurrency:    1,
		PerClusterTimeout: time.Second,
		FanoutTimeout:     time.Second,
	}, policy.Config{})
	result, err := service.SearchNamespace(context.Background(), NamespaceSearchRequest{Name: "app"}, "")
	if err != nil {
		t.Fatalf("SearchNamespace() error = %v", err)
	}
	if result.Summary.Unavailable != 1 || len(result.Issues) != 1 || result.Issues[0].Status != StatusUnavailable {
		t.Fatalf("result = %#v", result)
	}
}

type fakeClusterLister struct {
	clusters []rancherapi.Cluster
	err      error
	mu       sync.Mutex
	calls    int
}

func (f *fakeClusterLister) ListClusters(_ context.Context, _ bool) ([]rancherapi.Cluster, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return append([]rancherapi.Cluster(nil), f.clusters...), f.err
}

type fakeNamespaceFinder struct {
	find func(ctx context.Context, clusterID, name string) (*rancherapi.Namespace, error)
}

func (f *fakeNamespaceFinder) FindNamespace(ctx context.Context, clusterID, name string) (*rancherapi.Namespace, error) {
	if f.find == nil {
		return nil, nil
	}
	return f.find(ctx, clusterID, name)
}

func newTestService(
	t *testing.T,
	clusters []rancherapi.Cluster,
	finder *fakeNamespaceFinder,
	cfg Config,
	policyCfg policy.Config,
) *Service {
	t.Helper()
	service, err := NewService(
		&fakeClusterLister{clusters: clusters},
		finder,
		policy.New(policyCfg),
		cfg,
	)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}
	return service
}
