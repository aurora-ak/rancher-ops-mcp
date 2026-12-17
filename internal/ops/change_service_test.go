package ops

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"

	"github.com/futuretea/rancher-mcp-server/internal/policy"
)

func TestChangeService_PlanPreviewProtectsSecretsAndApplies(t *testing.T) {
	t.Parallel()
	client := newFakeChangeClient()
	client.resource = deploymentForChange("10")
	store := NewPlanStore(10 * time.Minute)
	service := newChangeTestService(t, client, store, policy.Config{ReadOnly: false, DisableDestructive: true})
	patch := []PatchOperation{
		{Op: "replace", Path: "/spec/replicas", Value: 3},
		{Op: "replace", Path: "/spec/template/spec/containers/0/image", Value: "nginx:1.26"},
	}
	plan, err := service.CreatePlan(context.Background(), ChangePlanRequest{
		ClusterID: "c-a",
		Kind:      "deployment",
		Namespace: "aiart-release",
		Name:      "app",
		Patch:     patch,
	}, "owner-a", "req-plan")
	if err != nil {
		t.Fatalf("CreatePlan() error = %v", err)
	}
	if !strings.HasPrefix(plan.PlanID, "plan-") || plan.Status != "planned" || plan.ResourceVersion != "10" {
		t.Fatalf("plan = %#v", plan)
	}
	if plan.Risk != "medium" {
		t.Fatalf("risk = %q, want medium", plan.Risk)
	}
	if !strings.Contains(plan.Diff, "nginx:1.26") || !strings.Contains(plan.Diff, `"replicas": 3`) {
		t.Fatalf("diff missing expected changes:\n%s", plan.Diff)
	}
	if strings.Contains(plan.Diff, "super-secret-value") || !strings.Contains(plan.Diff, `"value": "***"`) {
		t.Fatalf("diff did not redact sensitive env value:\n%s", plan.Diff)
	}
	if !containsString(plan.Warnings, "workload currently has 1 unavailable replicas") {
		t.Fatalf("warnings = %#v", plan.Warnings)
	}

	applied, err := service.ApplyPlan(context.Background(), ChangeApplyRequest{
		PlanID:                  plan.PlanID,
		Confirmation:            "APPLY " + plan.PlanID,
		ExpectedResourceVersion: "10",
	}, "owner-a")
	if err != nil {
		t.Fatalf("ApplyPlan() error = %v", err)
	}
	if applied.Status != "applied_and_verified" || applied.NewResourceVersion != "11" {
		t.Fatalf("applied = %#v", applied)
	}
	if client.patchCalls != 1 {
		t.Fatalf("patch calls = %d, want 1", client.patchCalls)
	}
	if _, err := service.ApplyPlan(context.Background(), ChangeApplyRequest{
		PlanID:                  plan.PlanID,
		Confirmation:            "APPLY " + plan.PlanID,
		ExpectedResourceVersion: "10",
	}, "owner-a"); !errors.Is(err, ErrPlanNotFound) {
		t.Fatalf("second apply error = %v, want ErrPlanNotFound", err)
	}
}

func TestChangeService_PlanScopeAndNoOpValidation(t *testing.T) {
	t.Parallel()
	client := newFakeChangeClient()
	client.resource = deploymentForChange("10")
	service := newChangeTestService(t, client, NewPlanStore(10*time.Minute), policy.Config{})
	for _, patch := range [][]PatchOperation{
		{{Op: "replace", Path: "/metadata/name", Value: "other"}},
		{{Op: "replace", Path: "/status/replicas", Value: 1}},
		{{Op: "remove", Path: "/spec/replicas"}},
		{{Op: "replace", Path: "/spec/replicas", Value: "three"}},
		{{Op: "replace", Path: "/spec/replicas", Value: 2}},
	} {
		_, err := service.CreatePlan(context.Background(), ChangePlanRequest{
			ClusterID: "c-a",
			Kind:      "deployment",
			Namespace: "aiart-release",
			Name:      "app",
			Patch:     patch,
		}, "owner-a", "")
		if err == nil {
			t.Fatalf("patch %#v should be rejected", patch)
		}
	}
}

func TestChangeService_ApplySafetyChecks(t *testing.T) {
	t.Parallel()
	client := newFakeChangeClient()
	client.resource = deploymentForChange("10")
	store := NewPlanStore(10 * time.Minute)
	service := newChangeTestService(t, client, store, policy.Config{ReadOnly: false})
	plan, err := service.CreatePlan(context.Background(), ChangePlanRequest{
		ClusterID: "c-a",
		Kind:      "deployment",
		Namespace: "aiart-release",
		Name:      "app",
		Patch:     []PatchOperation{{Op: "replace", Path: "/spec/replicas", Value: 3}},
	}, "owner-a", "")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := service.ApplyPlan(context.Background(), ChangeApplyRequest{
		PlanID: plan.PlanID, Confirmation: "APPLY " + plan.PlanID, ExpectedResourceVersion: "10",
	}, "owner-b"); err == nil {
		t.Fatal("different owner should be rejected")
	}
	if _, err := service.ApplyPlan(context.Background(), ChangeApplyRequest{
		PlanID: plan.PlanID, Confirmation: "bad", ExpectedResourceVersion: "10",
	}, "owner-a"); err == nil {
		t.Fatal("bad confirmation should be rejected")
	}
	if _, err := service.ApplyPlan(context.Background(), ChangeApplyRequest{
		PlanID: plan.PlanID, Confirmation: "APPLY " + plan.PlanID, ExpectedResourceVersion: "999",
	}, "owner-a"); err == nil {
		t.Fatal("resourceVersion mismatch should be rejected")
	}

	client.resource.SetResourceVersion("12")
	if _, err := service.ApplyPlan(context.Background(), ChangeApplyRequest{
		PlanID: plan.PlanID, Confirmation: "APPLY " + plan.PlanID, ExpectedResourceVersion: "10",
	}, "owner-a"); err == nil || !strings.Contains(err.Error(), "resourceVersion changed") {
		t.Fatalf("conflict error = %v", err)
	}
	if client.patchCalls != 0 {
		t.Fatalf("patch calls = %d, want 0", client.patchCalls)
	}
}

func TestChangeService_ReadOnlyAndExpiredPlanChecks(t *testing.T) {
	t.Parallel()
	client := newFakeChangeClient()
	client.resource = deploymentForChange("10")
	store := NewPlanStore(10 * time.Minute)
	service := newChangeTestService(t, client, store, policy.Config{ReadOnly: true, DisableDestructive: true})
	plan, err := service.CreatePlan(context.Background(), ChangePlanRequest{
		ClusterID: "c-a",
		Kind:      "deployment",
		Namespace: "aiart-release",
		Name:      "app",
		Patch:     []PatchOperation{{Op: "replace", Path: "/spec/replicas", Value: 3}},
	}, "owner-a", "")
	if err != nil {
		t.Fatalf("planning should be allowed in read-only mode: %v", err)
	}
	if _, err := service.ApplyPlan(context.Background(), ChangeApplyRequest{
		PlanID: plan.PlanID, Confirmation: "APPLY " + plan.PlanID, ExpectedResourceVersion: "10",
	}, "owner-a"); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("read-only apply error = %v", err)
	}

	store.now = func() time.Time { return time.Now().Add(time.Hour) }
	service.policy = policy.New(policy.Config{ReadOnly: false})
	if _, err := service.ApplyPlan(context.Background(), ChangeApplyRequest{
		PlanID: plan.PlanID, Confirmation: "APPLY " + plan.PlanID, ExpectedResourceVersion: "10",
	}, "owner-a"); !errors.Is(err, ErrPlanExpired) {
		t.Fatalf("expired apply error = %v, want ErrPlanExpired", err)
	}
}

type fakeChangeClient struct {
	mu         sync.Mutex
	resource   *unstructured.Unstructured
	patchCalls int
	getCalls   int
}

func newFakeChangeClient() *fakeChangeClient {
	return &fakeChangeClient{}
}

func (c *fakeChangeClient) GetResource(
	_ context.Context,
	_, _, _, _ string,
) (*unstructured.Unstructured, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.getCalls++
	return cloneUnstructured(c.resource), nil
}

func (c *fakeChangeClient) PatchResource(
	_ context.Context,
	_, _, _, _ string,
	patch []byte,
) (*unstructured.Unstructured, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	original, err := json.Marshal(c.resource.Object)
	if err != nil {
		return nil, err
	}
	target, err := applyJSONPatch(original, patch)
	if err != nil {
		return nil, err
	}
	var object map[string]any
	if err := json.Unmarshal(target, &object); err != nil {
		return nil, err
	}
	c.resource = &unstructured.Unstructured{Object: object}
	c.resource.SetResourceVersion("11")
	c.patchCalls++
	return cloneUnstructured(c.resource), nil
}

func newChangeTestService(
	t *testing.T,
	client *fakeChangeClient,
	store *PlanStore,
	policyCfg policy.Config,
) *ChangeService {
	t.Helper()
	service, err := NewChangeService(
		&fakeClusterLister{clusters: []rancherapi.Cluster{
			{ID: "c-a", Name: "alpha", State: "active"},
		}},
		client,
		policy.New(policyCfg),
		store,
		Config{
			MaxConcurrency:    2,
			PerClusterTimeout: time.Second,
			FanoutTimeout:     time.Second,
			PlanTTL:           10 * time.Minute,
		},
	)
	if err != nil {
		t.Fatalf("NewChangeService() error = %v", err)
	}
	return service
}

func deploymentForChange(resourceVersion string) *unstructured.Unstructured {
	object := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":            "app",
			"namespace":       "aiart-release",
			"resourceVersion": resourceVersion,
			"labels":          map[string]any{"app": "example"},
			"managedFields":   []any{map[string]any{"manager": "test"}},
		},
		"spec": map[string]any{
			"replicas": int64(2),
			"template": map[string]any{
				"spec": map[string]any{
					"containers": []any{map[string]any{
						"name":  "app",
						"image": "nginx:1.25",
						"env": []any{
							map[string]any{"name": "API_TOKEN", "value": "super-secret-value"},
						},
					}},
				},
			},
		},
		"status": map[string]any{
			"replicas":            2,
			"readyReplicas":       1,
			"unavailableReplicas": 1,
		},
	}}
	object.SetKind("Deployment")
	object.SetAPIVersion("apps/v1")
	return object
}

func cloneUnstructured(object *unstructured.Unstructured) *unstructured.Unstructured {
	if object == nil {
		return nil
	}
	raw, _ := json.Marshal(object.Object)
	var cloned map[string]any
	_ = json.Unmarshal(raw, &cloned)
	return &unstructured.Unstructured{Object: cloned}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
