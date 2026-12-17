package ops

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"
	"github.com/futuretea/rancher-mcp-server/pkg/client/steve"

	"github.com/futuretea/rancher-mcp-server/internal/policy"
)

func TestInspectWorkloadHealth_AggregatesAndScansWarnings(t *testing.T) {
	t.Parallel()
	reader := newInspectionReader()
	reader.addWorkload("c-a", "deployment", workloadFixture(
		"app", "aiart-release", 3, 3, 3, 0, "nginx:1.25",
	))
	reader.addWorkload("c-b", "deployment", workloadFixture(
		"app", "aiart-release", 3, 2, 3, 1, "nginx:1.26",
	))
	reader.events["c-b"] = []corev1.Event{{
		Type:          corev1.EventTypeWarning,
		Reason:        "Unhealthy",
		Message:       "readiness probe failed",
		Count:         4,
		LastTimestamp: metav1.NewTime(time.Now().Add(-time.Minute)),
		InvolvedObject: corev1.ObjectReference{
			Kind: "Deployment",
			Name: "app",
		},
	}}
	service := newInspectionTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
		{ID: "c-b", Name: "bravo", State: "active"},
	}, reader, policy.Config{})

	result, err := service.InspectWorkloadHealth(context.Background(), WorkloadHealthRequest{
		Namespace: "aiart-release",
	}, "req-health")
	if err != nil {
		t.Fatalf("InspectWorkloadHealth() error = %v", err)
	}
	if result.Summary.TotalClusters != 2 || result.Summary.ScannedClusters != 2 {
		t.Fatalf("cluster summary = %#v", result.Summary)
	}
	if result.Summary.TotalWorkloads != 2 || result.Summary.Healthy != 1 || result.Summary.Progressing != 1 {
		t.Fatalf("workload summary = %#v", result.Summary)
	}
	if result.Summary.Warnings != 1 || len(result.Warnings) != 1 {
		t.Fatalf("warnings = %#v", result.Warnings)
	}
	if result.Workloads[0].ClusterName != "alpha" || result.Workloads[1].ClusterName != "bravo" {
		t.Fatalf("workload sort = %#v", result.Workloads)
	}
}

func TestInspectImages_ReportsVersionDrift(t *testing.T) {
	t.Parallel()
	reader := newInspectionReader()
	reader.addWorkload("c-a", "deployment", workloadFixture(
		"app", "aiart-release", 2, 2, 2, 0, "registry.example.com/team/app:1.25",
	))
	reader.addWorkload("c-b", "deployment", workloadFixture(
		"app", "aiart-release", 2, 2, 2, 0, "registry.example.com/team/app:1.26",
	))
	service := newInspectionTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
		{ID: "c-b", Name: "bravo", State: "active"},
	}, reader, policy.Config{})

	result, err := service.InspectImages(context.Background(), ImageInventoryRequest{
		Namespace: "aiart-release",
	}, "")
	if err != nil {
		t.Fatalf("InspectImages() error = %v", err)
	}
	if result.Summary.TotalImages != 2 || result.Summary.Inconsistencies != 1 {
		t.Fatalf("summary = %#v", result.Summary)
	}
	if len(result.Inconsistencies) != 1 {
		t.Fatalf("inconsistencies = %#v", result.Inconsistencies)
	}
	inconsistency := result.Inconsistencies[0]
	if inconsistency.WorkloadName != "app" || inconsistency.ContainerName != "app" || len(inconsistency.Values) != 2 {
		t.Fatalf("inconsistency = %#v", inconsistency)
	}
	if result.Images[0].Repository != "registry.example.com/team/app" || result.Images[0].Tag != "1.25" {
		t.Fatalf("image parsing = %#v", result.Images[0])
	}
}

func TestInspectionService_PolicyAndPartialFailure(t *testing.T) {
	t.Parallel()
	reader := newInspectionReader()
	reader.addWorkload("c-a", "deployment", workloadFixture(
		"app", "aiart-release", 1, 1, 1, 0, "app:1",
	))
	reader.errors["c-b"] = map[string]error{
		"deployment": &rancherapi.APIError{StatusCode: 403, Message: "denied"},
	}
	service := newInspectionTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
		{ID: "c-b", Name: "bravo", State: "active"},
		{ID: "c-c", Name: "charlie", State: "unavailable"},
		{ID: "c-d", Name: "delta", State: "active"},
	}, reader, policy.Config{
		AllowedClusters: []string{"c-a", "c-b", "c-c"},
	})

	result, err := service.InspectWorkloadHealth(context.Background(), WorkloadHealthRequest{
		Namespace: "aiart-release",
	}, "")
	if err != nil {
		t.Fatalf("InspectWorkloadHealth() error = %v", err)
	}
	if result.Summary.Forbidden != 1 || result.Summary.Skipped != 2 {
		t.Fatalf("summary = %#v", result.Summary)
	}
	if result.Summary.ScannedClusters != 2 {
		t.Fatalf("scanned clusters = %d, want 2", result.Summary.ScannedClusters)
	}
	if reader.callsFor("c-c") != 0 || reader.callsFor("c-d") != 0 {
		t.Fatalf("policy/inactive clusters made API calls: c-c=%d c-d=%d", reader.callsFor("c-c"), reader.callsFor("c-d"))
	}
}

func TestParseImageReference(t *testing.T) {
	t.Parallel()
	tests := []struct {
		image      string
		repository string
		tag        string
		digest     string
	}{
		{image: "nginx", repository: "nginx"},
		{image: "nginx:1.25", repository: "nginx", tag: "1.25"},
		{image: "registry:5000/team/app:1.0", repository: "registry:5000/team/app", tag: "1.0"},
		{image: "registry/team/app@sha256:abc", repository: "registry/team/app", digest: "sha256:abc"},
		{image: "registry/team/app:1@sha256:abc", repository: "registry/team/app", tag: "1", digest: "sha256:abc"},
	}
	for _, test := range tests {
		repository, tag, digest := parseImageReference(test.image)
		if repository != test.repository || tag != test.tag || digest != test.digest {
			t.Errorf("parseImageReference(%q) = %q, %q, %q; want %q, %q, %q",
				test.image, repository, tag, digest, test.repository, test.tag, test.digest)
		}
	}
}

type inspectionReader struct {
	mu        sync.Mutex
	resources map[string]map[string][]unstructured.Unstructured
	events    map[string][]corev1.Event
	errors    map[string]map[string]error
	calls     map[string]int
}

func newInspectionReader() *inspectionReader {
	return &inspectionReader{
		resources: make(map[string]map[string][]unstructured.Unstructured),
		events:    make(map[string][]corev1.Event),
		errors:    make(map[string]map[string]error),
		calls:     make(map[string]int),
	}
}

func (r *inspectionReader) addWorkload(clusterID, kind string, object unstructured.Unstructured) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.resources[clusterID] == nil {
		r.resources[clusterID] = make(map[string][]unstructured.Unstructured)
	}
	r.resources[clusterID][kind] = append(r.resources[clusterID][kind], object)
}

func (r *inspectionReader) GetResource(
	_ context.Context,
	_, _, _, _ string,
) (*unstructured.Unstructured, error) {
	return nil, errors.New("GetResource not implemented")
}

func (r *inspectionReader) ListResources(
	_ context.Context,
	clusterID, kind, _ string,
	_ *steve.ListOptions,
) (*unstructured.UnstructuredList, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls[clusterID]++
	if err := r.errors[clusterID][kind]; err != nil {
		return nil, err
	}
	return &unstructured.UnstructuredList{Items: append([]unstructured.Unstructured(nil), r.resources[clusterID][kind]...)}, nil
}

func (r *inspectionReader) GetEvents(
	_ context.Context,
	clusterID, _, _, _ string,
) ([]corev1.Event, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls[clusterID]++
	return append([]corev1.Event(nil), r.events[clusterID]...), nil
}

func (r *inspectionReader) callsFor(clusterID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[clusterID]
}

func newInspectionTestService(
	t *testing.T,
	clusters []rancherapi.Cluster,
	reader *inspectionReader,
	policyCfg policy.Config,
) *InspectionService {
	t.Helper()
	service, err := NewInspectionService(
		&fakeClusterLister{clusters: clusters},
		reader,
		policy.New(policyCfg),
		Config{
			MaxConcurrency:    4,
			PerClusterTimeout: time.Second,
			FanoutTimeout:     time.Second,
		},
	)
	if err != nil {
		t.Fatalf("NewInspectionService() error = %v", err)
	}
	return service
}

func workloadFixture(
	name, namespace string,
	desired, ready, updated, unavailable int32,
	image string,
) unstructured.Unstructured {
	object := unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{
			"name":              name,
			"namespace":         namespace,
			"creationTimestamp": time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
		},
		"status": map[string]any{
			"replicas":            int64(desired),
			"readyReplicas":       int64(ready),
			"updatedReplicas":     int64(updated),
			"unavailableReplicas": int64(unavailable),
		},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"containers": []any{
						map[string]any{"name": "app", "image": image},
					},
				},
			},
		},
	}}
	object.SetKind("Deployment")
	object.SetAPIVersion("apps/v1")
	return object
}
