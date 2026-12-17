package ops

import (
	"context"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"

	"github.com/futuretea/rancher-mcp-server/internal/policy"
)

func TestResourceSummaryService_AggregatesRequestsLimitsAndMetrics(t *testing.T) {
	t.Parallel()
	reader := newInspectionReader()
	reader.addWorkload("c-a", "pod", podFixture("pod-a", "aiart-release", map[string]any{"app": "web"}, map[string]any{
		"cpu":    "100m",
		"memory": "128Mi",
	}, map[string]any{
		"cpu":    "500m",
		"memory": "256Mi",
	}))
	reader.addWorkload("c-b", "pod", podFixture("pod-b", "aiart-release", map[string]any{"app": "web"}, map[string]any{
		"cpu":    "200m",
		"memory": "64Mi",
	}, map[string]any{
		"cpu":    "1",
		"memory": "512Mi",
	}))
	reader.addWorkload("c-a", "pod.metrics.k8s.io", podMetricsFixture("pod-a", "50m", "64Mi"))
	reader.errors["c-b"] = map[string]error{
		"pod.metrics.k8s.io": &rancherapi.APIError{StatusCode: 404, Message: "metrics unavailable"},
	}
	service := newResourceSummaryTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
		{ID: "c-b", Name: "bravo", State: "active"},
	}, reader)

	result, err := service.Summarize(context.Background(), ResourceSummaryRequest{
		Namespace:      "aiart-release",
		IncludeMetrics: true,
	}, "req-summary")
	if err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}
	if result.Summary.TotalPods != 2 || result.Summary.Groups != 2 || result.Summary.ScannedClusters != 2 {
		t.Fatalf("summary = %#v", result.Summary)
	}
	if result.Summary.NotFound != 1 {
		t.Fatalf("metrics issue summary = %#v", result.Summary)
	}
	if result.Items[0].ClusterName != "alpha" || result.Items[0].Group != "aiart-release" {
		t.Fatalf("first item = %#v", result.Items[0])
	}
	if result.Items[0].CPURequestMilli != 100 || result.Items[0].CPULimitMilli != 500 ||
		result.Items[0].MemoryRequestBytes != 128*1024*1024 {
		t.Fatalf("alpha totals = %#v", result.Items[0])
	}
	if !result.Items[0].MetricsAvailable || result.Items[0].CPUUsageMilli != 50 {
		t.Fatalf("alpha metrics = %#v", result.Items[0])
	}
	if result.Items[1].MetricsAvailable {
		t.Fatalf("bravo metrics should be unavailable: %#v", result.Items[1])
	}
}

func TestResourceSummaryService_GroupsByLabel(t *testing.T) {
	t.Parallel()
	reader := newInspectionReader()
	reader.addWorkload("c-a", "pod", podFixture("web-1", "aiart-release", map[string]any{"app": "web"}, nil, nil))
	reader.addWorkload("c-a", "pod", podFixture("worker-1", "aiart-release", map[string]any{"app": "worker"}, nil, nil))
	service := newResourceSummaryTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
	}, reader)
	result, err := service.Summarize(context.Background(), ResourceSummaryRequest{
		Namespace:  "aiart-release",
		GroupBy:    "label",
		GroupByKey: "app",
	}, "")
	if err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}
	if len(result.Items) != 2 || result.Items[0].Group != "web" || result.Items[1].Group != "worker" {
		t.Fatalf("grouped items = %#v", result.Items)
	}
}

func TestPodResourceTotals_UsesInitContainerMaximum(t *testing.T) {
	t.Parallel()
	pod := unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"containers": []any{map[string]any{
				"resources": map[string]any{
					"requests": map[string]any{"cpu": "100m", "memory": "64Mi"},
					"limits":   map[string]any{"cpu": "200m", "memory": "128Mi"},
				},
			}},
			"initContainers": []any{map[string]any{
				"resources": map[string]any{
					"requests": map[string]any{"cpu": "300m", "memory": "32Mi"},
					"limits":   map[string]any{"cpu": "400m", "memory": "256Mi"},
				},
			}},
			"overhead": map[string]any{"cpu": "10m", "memory": "1Mi"},
		},
	}}
	requests, limits := podResourceTotals(pod)
	if requests.CPU != 310 || requests.Memory != 65*1024*1024 {
		t.Fatalf("requests = %#v", requests)
	}
	if limits.CPU != 410 || limits.Memory != 257*1024*1024 {
		t.Fatalf("limits = %#v", limits)
	}
}

func newResourceSummaryTestService(
	t *testing.T,
	clusters []rancherapi.Cluster,
	reader *inspectionReader,
) *ResourceSummaryService {
	t.Helper()
	service, err := NewResourceSummaryService(
		&fakeClusterLister{clusters: clusters},
		reader,
		policy.New(policy.Config{}),
		Config{
			MaxConcurrency:    2,
			PerClusterTimeout: time.Second,
			FanoutTimeout:     time.Second,
		},
	)
	if err != nil {
		t.Fatalf("NewResourceSummaryService() error = %v", err)
	}
	return service
}

func podFixture(
	name, namespace string,
	labels map[string]any,
	requests, limits map[string]any,
) unstructured.Unstructured {
	resources := map[string]any{}
	if requests != nil {
		resources["requests"] = requests
	}
	if limits != nil {
		resources["limits"] = limits
	}
	object := unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{
			"name":      name,
			"namespace": namespace,
			"labels":    labels,
		},
		"spec": map[string]any{
			"containers": []any{map[string]any{
				"name":      "app",
				"image":     "app:1",
				"resources": resources,
			}},
		},
	}}
	object.SetKind("Pod")
	object.SetAPIVersion("v1")
	return object
}

func podMetricsFixture(name, cpu, memory string) unstructured.Unstructured {
	object := unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": name, "namespace": "aiart-release"},
		"containers": []any{map[string]any{
			"name": "app",
			"usage": map[string]any{
				"cpu":    strings.TrimSpace(cpu),
				"memory": strings.TrimSpace(memory),
			},
		}},
	}}
	object.SetKind("PodMetrics")
	object.SetAPIVersion("metrics.k8s.io/v1beta1")
	return object
}
