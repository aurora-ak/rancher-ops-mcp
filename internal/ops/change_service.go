package ops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pmezard/go-difflib/difflib"
	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/futuretea/rancher-mcp-server/internal/policy"
	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"
	"github.com/futuretea/rancher-mcp-server/pkg/client/steve"
)

var changeNamePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
var sensitiveEnvNamePattern = regexp.MustCompile(`(?i)(secret|token|password|passwd|api[_-]?key|private[_-]?key|credential)`)

// ChangeResourceClient is the small subset of Steve used by plan/apply.
type ChangeResourceClient interface {
	GetResource(ctx context.Context, clusterID, kind, namespace, name string) (*unstructured.Unstructured, error)
	PatchResource(ctx context.Context, clusterID, kind, namespace, name string, patch []byte) (*unstructured.Unstructured, error)
}

// ChangeService builds and executes short-lived, owner-bound change plans.
type ChangeService struct {
	clusters  ClusterLister
	resources ChangeResourceClient
	policy    *policy.Engine
	store     *PlanStore
	config    Config
	now       func() time.Time
}

// NewChangeService validates dependencies and limits.
func NewChangeService(
	clusters ClusterLister,
	resources ChangeResourceClient,
	engine *policy.Engine,
	store *PlanStore,
	cfg Config,
) (*ChangeService, error) {
	if clusters == nil {
		return nil, errors.New("cluster lister is required")
	}
	if resources == nil {
		return nil, errors.New("change resource client is required")
	}
	if engine == nil {
		return nil, errors.New("policy engine is required")
	}
	if store == nil {
		return nil, errors.New("plan store is required")
	}
	normalized, err := normalizeConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &ChangeService{
		clusters:  clusters,
		resources: resources,
		policy:    engine,
		store:     store,
		config:    normalized,
		now:       time.Now,
	}, nil
}

// CreatePlan reads the current resource, validates a narrowly scoped JSON
// patch, stores an in-memory snapshot, and returns a unified diff.
func (s *ChangeService) CreatePlan(
	ctx context.Context,
	req ChangePlanRequest,
	owner, requestID string,
) (ChangePlanResult, error) {
	if err := normalizeChangePlanRequest(&req); err != nil {
		return ChangePlanResult{}, err
	}
	decision := s.policy.AuthorizePlan(req.ClusterID, req.Namespace)
	if !decision.Allowed {
		return ChangePlanResult{}, fmt.Errorf("change plan denied by policy: %s", decision.Reason)
	}
	cluster, err := s.lookupCluster(ctx, req.ClusterID)
	if err != nil {
		return ChangePlanResult{}, err
	}

	kindRef := steve.KindWithAPIVersion(req.APIVersion, req.Kind)
	current, err := s.resources.GetResource(ctx, req.ClusterID, kindRef, req.Namespace, req.Name)
	if err != nil {
		status, _, message := classifyError(err)
		return ChangePlanResult{}, fmt.Errorf("read current resource (%s): %s", status, message)
	}
	resourceVersion := current.GetResourceVersion()
	if resourceVersion == "" {
		return ChangePlanResult{}, errors.New("current resource has no resourceVersion")
	}
	originalJSON, err := json.Marshal(current.Object)
	if err != nil {
		return ChangePlanResult{}, fmt.Errorf("encode current resource: %w", err)
	}
	patchJSON, err := json.Marshal(req.Patch)
	if err != nil {
		return ChangePlanResult{}, fmt.Errorf("encode JSON patch: %w", err)
	}
	targetJSON, err := applyJSONPatch(originalJSON, patchJSON)
	if err != nil {
		return ChangePlanResult{}, fmt.Errorf("apply patch preview: %w", err)
	}
	originalMap, targetMap, err := validatePatchedResource(originalJSON, targetJSON, req)
	if err != nil {
		return ChangePlanResult{}, err
	}
	originalNormalized, _ := json.Marshal(originalMap)
	targetNormalized, _ := json.Marshal(targetMap)
	if bytes.Equal(originalNormalized, targetNormalized) {
		return ChangePlanResult{}, errors.New("patch does not change the resource")
	}
	diff, err := buildUnifiedDiff(originalMap, targetMap, req.ClusterID, req.Namespace, req.Name)
	if err != nil {
		return ChangePlanResult{}, err
	}
	risk, warnings := assessPlanRisk(originalMap, req.Patch)
	now := s.now().UTC()
	planID := "plan-" + uuid.NewString()
	expiresAt := now.Add(s.config.PlanTTL)
	result := ChangePlanResult{
		PlanID:          planID,
		Status:          "planned",
		ExpiresAt:       expiresAt.Format(time.RFC3339),
		ClusterID:       req.ClusterID,
		ClusterName:     cluster.Name,
		Kind:            req.Kind,
		APIVersion:      req.APIVersion,
		Namespace:       req.Namespace,
		Name:            req.Name,
		ResourceVersion: resourceVersion,
		Diff:            diff,
		Risk:            risk,
		Warnings:        warnings,
		Patch:           append([]PatchOperation(nil), req.Patch...),
	}
	s.store.Put(InternalPlanRecord{
		Result:       result,
		Owner:        owner,
		PatchJSON:    append([]byte(nil), patchJSON...),
		OriginalHash: hashJSON(originalJSON),
		TargetHash:   hashJSON(targetJSON),
	})
	_ = requestID
	return result, nil
}

// ApplyPlan performs a confirmed, owner-bound JSON Patch after checking plan
// expiry, resourceVersion, the original snapshot hash, and write policy.
func (s *ChangeService) ApplyPlan(
	ctx context.Context,
	req ChangeApplyRequest,
	owner string,
) (ChangeApplyResult, error) {
	started := time.Now()
	if req.PlanID == "" {
		return ChangeApplyResult{}, errors.New("plan_id is required")
	}
	if req.ExpectedResourceVersion == "" {
		return ChangeApplyResult{}, errors.New("expected_resource_version is required")
	}
	expectedConfirmation := "APPLY " + req.PlanID
	if req.Confirmation != expectedConfirmation {
		return ChangeApplyResult{}, fmt.Errorf("confirmation must exactly match %q", expectedConfirmation)
	}

	plan, err := s.store.Claim(req.PlanID)
	if err != nil {
		return ChangeApplyResult{}, err
	}
	applied := false
	defer func() {
		if applied {
			s.store.Delete(req.PlanID)
		} else {
			s.store.Release(req.PlanID)
		}
	}()

	if plan.Owner != owner {
		return ChangeApplyResult{}, errors.New("change plan belongs to a different caller")
	}
	if req.ExpectedResourceVersion != plan.Result.ResourceVersion {
		return ChangeApplyResult{}, fmt.Errorf(
			"expected_resource_version %q does not match plan resource_version %q",
			req.ExpectedResourceVersion, plan.Result.ResourceVersion,
		)
	}
	decision := s.policy.AuthorizeWrite(plan.Result.ClusterID, plan.Result.Namespace)
	if !decision.Allowed {
		return ChangeApplyResult{}, fmt.Errorf("change apply denied by policy: %s", decision.Reason)
	}
	if _, err := s.lookupCluster(ctx, plan.Result.ClusterID); err != nil {
		return ChangeApplyResult{}, err
	}

	kindRef := steve.KindWithAPIVersion(plan.Result.APIVersion, plan.Result.Kind)
	current, err := s.resources.GetResource(
		ctx, plan.Result.ClusterID, kindRef, plan.Result.Namespace, plan.Result.Name,
	)
	if err != nil {
		status, _, message := classifyError(err)
		return ChangeApplyResult{}, fmt.Errorf("re-read resource before apply (%s): %s", status, message)
	}
	currentVersion := current.GetResourceVersion()
	if currentVersion != plan.Result.ResourceVersion {
		return ChangeApplyResult{}, fmt.Errorf(
			"resourceVersion changed: plan expected %s, current is %s; generate a new plan",
			plan.Result.ResourceVersion, currentVersion,
		)
	}
	currentJSON, err := json.Marshal(current.Object)
	if err != nil {
		return ChangeApplyResult{}, fmt.Errorf("encode current resource: %w", err)
	}
	if hashJSON(currentJSON) != plan.OriginalHash {
		return ChangeApplyResult{}, errors.New("resource content changed since the plan was generated")
	}
	targetJSON, err := applyJSONPatch(currentJSON, plan.PatchJSON)
	if err != nil {
		return ChangeApplyResult{}, fmt.Errorf("apply stored plan preview: %w", err)
	}
	if hashJSON(targetJSON) != plan.TargetHash {
		return ChangeApplyResult{}, errors.New("stored plan target no longer matches its immutable snapshot")
	}

	patched, err := s.resources.PatchResource(
		ctx, plan.Result.ClusterID, kindRef, plan.Result.Namespace, plan.Result.Name, plan.PatchJSON,
	)
	if err != nil {
		status, _, message := classifyError(err)
		return ChangeApplyResult{}, fmt.Errorf("apply change (%s): %s", status, message)
	}
	applied = true

	verified, err := s.resources.GetResource(
		ctx, plan.Result.ClusterID, kindRef, plan.Result.Namespace, plan.Result.Name,
	)
	if err != nil {
		return ChangeApplyResult{}, fmt.Errorf("resource was patched but verification read failed: %w", err)
	}
	if err := verifyPatchIntent(verified.Object, plan.Result.Patch); err != nil {
		return ChangeApplyResult{}, fmt.Errorf("resource was patched but verification failed: %w", err)
	}
	newVersion := verified.GetResourceVersion()
	if newVersion == "" {
		newVersion = patched.GetResourceVersion()
	}
	return ChangeApplyResult{
		PlanID:                  plan.Result.PlanID,
		Status:                  "applied_and_verified",
		ClusterID:               plan.Result.ClusterID,
		ClusterName:             plan.Result.ClusterName,
		Kind:                    plan.Result.Kind,
		APIVersion:              plan.Result.APIVersion,
		Namespace:               plan.Result.Namespace,
		Name:                    plan.Result.Name,
		PreviousResourceVersion: plan.Result.ResourceVersion,
		NewResourceVersion:      newVersion,
		Diff:                    plan.Result.Diff,
		Warnings:                append([]string(nil), plan.Result.Warnings...),
		DurationMS:              time.Since(started).Milliseconds(),
	}, nil
}

func (s *ChangeService) lookupCluster(ctx context.Context, clusterID string) (rancherapi.Cluster, error) {
	clusters, err := s.clusters.ListClusters(ctx, false)
	if err != nil {
		return rancherapi.Cluster{}, fmt.Errorf("list Rancher clusters: %w", err)
	}
	for _, cluster := range clusters {
		if cluster.ID != clusterID {
			continue
		}
		if cluster.State != "" && !strings.EqualFold(cluster.State, "active") {
			return rancherapi.Cluster{}, fmt.Errorf("cluster %s is not active (state=%s)", clusterID, cluster.State)
		}
		return cluster, nil
	}
	return rancherapi.Cluster{}, fmt.Errorf("cluster ID %q was not returned by the Rancher cluster catalog", clusterID)
}

func normalizeChangePlanRequest(req *ChangePlanRequest) error {
	req.ClusterID = strings.TrimSpace(req.ClusterID)
	if err := validateChangeClusterID(req.ClusterID); err != nil {
		return err
	}
	kind, err := normalizeChangeKind(req.Kind)
	if err != nil {
		return err
	}
	req.Kind = kind
	req.APIVersion = strings.TrimSpace(req.APIVersion)
	if req.APIVersion == "" {
		req.APIVersion = "apps/v1"
	}
	if req.APIVersion != "apps/v1" {
		return fmt.Errorf("api_version must be apps/v1, got %q", req.APIVersion)
	}
	namespace, err := normalizeNamespaceName(req.Namespace)
	if err != nil {
		return err
	}
	req.Namespace = namespace
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 253 || !changeNamePattern.MatchString(req.Name) {
		return errors.New("resource name must be a valid DNS-1123 subdomain")
	}
	if len(req.Patch) == 0 {
		return errors.New("patch must contain at least one operation")
	}
	if len(req.Patch) > 100 {
		return errors.New("patch must contain at most 100 operations")
	}
	for index, operation := range req.Patch {
		normalized, err := normalizePatchOperation(operation)
		if err != nil {
			return fmt.Errorf("patch[%d]: %w", index, err)
		}
		req.Patch[index] = normalized
	}
	return nil
}

func normalizePatchOperation(operation PatchOperation) (PatchOperation, error) {
	operation.Op = strings.ToLower(strings.TrimSpace(operation.Op))
	operation.Path = strings.TrimSpace(operation.Path)
	switch operation.Op {
	case "add", "remove", "replace", "test":
	default:
		return PatchOperation{}, fmt.Errorf("unsupported op %q; allowed: add, replace, remove (metadata only), test", operation.Op)
	}
	if !validPlanPath(operation.Path) {
		return PatchOperation{}, fmt.Errorf(
			"path %q is outside allowed plan scope (/spec/*, /metadata/labels/*, /metadata/annotations/*)",
			operation.Path,
		)
	}
	if strings.HasSuffix(operation.Path, "/-") {
		return PatchOperation{}, errors.New("array append path ending in /- is not supported")
	}
	if operation.Op == "remove" && !isMetadataPath(operation.Path) {
		return PatchOperation{}, errors.New("remove is only allowed under metadata labels or annotations")
	}
	if operation.Path == "/spec/replicas" && operation.Op != "remove" {
		if _, ok := numericValue(operation.Value); !ok {
			return PatchOperation{}, errors.New("replicas value must be numeric")
		}
	}
	return operation, nil
}

func validPlanPath(path string) bool {
	if path == "/spec" {
		return false
	}
	if strings.HasPrefix(path, "/spec/") && len(path) > len("/spec/") {
		return true
	}
	return isMetadataPath(path)
}

func isMetadataPath(path string) bool {
	return path == "/metadata/labels" || strings.HasPrefix(path, "/metadata/labels/") ||
		path == "/metadata/annotations" || strings.HasPrefix(path, "/metadata/annotations/")
}

func normalizeChangeKind(kind string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "deployment":
		return "Deployment", nil
	case "statefulset":
		return "StatefulSet", nil
	case "daemonset":
		return "DaemonSet", nil
	default:
		return "", errors.New("kind must be deployment, statefulset, or daemonset")
	}
}

func validateChangeClusterID(clusterID string) error {
	clusterID = strings.TrimSpace(clusterID)
	if clusterID == "" || len(clusterID) > 128 {
		return errors.New("cluster_id is required and must be at most 128 characters")
	}
	for index, char := range clusterID {
		valid := char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' ||
			char == '-' || char == '_' || char == '.'
		if !valid || (index == 0 && (char == '-' || char == '_' || char == '.')) {
			return fmt.Errorf("cluster_id contains invalid character %q", char)
		}
	}
	return nil
}

func applyJSONPatch(originalJSON, patchJSON []byte) ([]byte, error) {
	patch, err := jsonpatch.DecodePatch(patchJSON)
	if err != nil {
		return nil, err
	}
	target, err := patch.Apply(originalJSON)
	if err != nil {
		return nil, err
	}
	return target, nil
}

func validatePatchedResource(
	originalJSON, targetJSON []byte,
	req ChangePlanRequest,
) (map[string]any, map[string]any, error) {
	var originalMap, targetMap map[string]any
	if err := json.Unmarshal(originalJSON, &originalMap); err != nil {
		return nil, nil, fmt.Errorf("decode current resource: %w", err)
	}
	if err := json.Unmarshal(targetJSON, &targetMap); err != nil {
		return nil, nil, fmt.Errorf("decode patched resource: %w", err)
	}
	target := &unstructured.Unstructured{Object: targetMap}
	if target.GetKind() != req.Kind || target.GetAPIVersion() != req.APIVersion ||
		target.GetName() != req.Name || target.GetNamespace() != req.Namespace {
		return nil, nil, errors.New("patch must not change resource identity or scope")
	}
	original := &unstructured.Unstructured{Object: originalMap}
	if target.GetResourceVersion() != original.GetResourceVersion() {
		return nil, nil, errors.New("patch must not change metadata.resourceVersion")
	}
	return originalMap, targetMap, nil
}

func buildUnifiedDiff(original, target map[string]any, clusterID, namespace, name string) (string, error) {
	before := sanitizedPlanObject(original)
	after := sanitizedPlanObject(target)
	beforeJSON, err := json.MarshalIndent(before, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode diff before: %w", err)
	}
	afterJSON, err := json.MarshalIndent(after, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode diff after: %w", err)
	}
	return difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A:        difflib.SplitLines(string(beforeJSON) + "\n"),
		B:        difflib.SplitLines(string(afterJSON) + "\n"),
		FromFile: "current/" + clusterID + "/" + namespace + "/" + name,
		ToFile:   "planned/" + clusterID + "/" + namespace + "/" + name,
		Context:  3,
	})
}

func sanitizedPlanObject(object map[string]any) map[string]any {
	raw, _ := json.Marshal(object)
	var cloned map[string]any
	_ = json.Unmarshal(raw, &cloned)
	if metadata, ok := cloned["metadata"].(map[string]any); ok {
		delete(metadata, "managedFields")
		if annotations, ok := metadata["annotations"].(map[string]any); ok {
			delete(annotations, "kubectl.kubernetes.io/last-applied-configuration")
		}
	}
	redactWorkloadEnv(cloned)
	return cloned
}

func redactWorkloadEnv(object map[string]any) {
	spec, _ := object["spec"].(map[string]any)
	template, _ := spec["template"].(map[string]any)
	podSpec, _ := template["spec"].(map[string]any)
	for _, key := range []string{"containers", "initContainers", "ephemeralContainers"} {
		containers, _ := podSpec[key].([]any)
		for _, rawContainer := range containers {
			container, _ := rawContainer.(map[string]any)
			env, _ := container["env"].([]any)
			for _, rawEnv := range env {
				item, _ := rawEnv.(map[string]any)
				name, _ := item["name"].(string)
				if _, hasValue := item["value"]; hasValue && sensitiveEnvNamePattern.MatchString(name) {
					item["value"] = "***"
				}
			}
		}
	}
}

func assessPlanRisk(original map[string]any, operations []PatchOperation) (string, []string) {
	risk := "low"
	warnings := make([]string, 0)
	currentReplicasValue, _ := jsonPointerGet(original, "/spec/replicas")
	currentReplicasFloat, _ := numericValue(currentReplicasValue)
	currentReplicas := int64(currentReplicasFloat)
	unavailableValue, _ := jsonPointerGet(original, "/status/unavailableReplicas")
	unavailableFloat, _ := numericValue(unavailableValue)
	unavailable := int64(unavailableFloat)
	if unavailable > 0 {
		warnings = append(warnings, fmt.Sprintf("workload currently has %d unavailable replicas", unavailable))
	}
	for _, operation := range operations {
		if operation.Op == "test" {
			continue
		}
		path := operation.Path
		switch {
		case operation.Op == "remove":
			risk = maxRisk(risk, "high")
			warnings = append(warnings, "metadata removal will be applied")
		case path == "/spec/replicas":
			risk = maxRisk(risk, "medium")
			if replicas, ok := numericValue(operation.Value); ok {
				if replicas <= 0 {
					risk = maxRisk(risk, "high")
					warnings = append(warnings, "scaling to zero will stop the workload")
				} else if currentReplicas > 0 && int64(replicas) < currentReplicas {
					warnings = append(warnings, fmt.Sprintf("scaling down from %d to %d replicas", currentReplicas, int64(replicas)))
				}
			}
		case strings.Contains(path, "/image"):
			risk = maxRisk(risk, "medium")
			warnings = append(warnings, "container image change triggers a workload rollout")
		case strings.Contains(path, "/resources"):
			risk = maxRisk(risk, "medium")
		case strings.HasPrefix(path, "/spec/"):
			risk = maxRisk(risk, "medium")
		}
	}
	return risk, dedupeStrings(warnings)
}

func numericValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	default:
		return 0, false
	}
}

func maxRisk(left, right string) string {
	order := map[string]int{"low": 1, "medium": 2, "high": 3}
	if order[right] > order[left] {
		return right
	}
	return left
}

func hashJSON(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func verifyPatchIntent(object map[string]any, operations []PatchOperation) error {
	for index, operation := range operations {
		actual, found := jsonPointerGet(object, operation.Path)
		switch operation.Op {
		case "remove":
			if found {
				return fmt.Errorf("patch[%d] remove %s: field is still present", index, operation.Path)
			}
		case "add", "replace", "test":
			if !found {
				return fmt.Errorf("patch[%d] %s %s: field is missing", index, operation.Op, operation.Path)
			}
			if !reflect.DeepEqual(normalizeJSONValue(actual), normalizeJSONValue(operation.Value)) {
				return fmt.Errorf("patch[%d] %s %s: value mismatch", index, operation.Op, operation.Path)
			}
		}
	}
	return nil
}

func normalizeJSONValue(value any) any {
	raw, err := json.Marshal(value)
	if err != nil {
		return value
	}
	var normalized any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return value
	}
	return normalized
}

func jsonPointerGet(root any, path string) (any, bool) {
	if path == "" {
		return root, true
	}
	if !strings.HasPrefix(path, "/") {
		return nil, false
	}
	current := root
	for _, rawSegment := range strings.Split(path[1:], "/") {
		segment := strings.ReplaceAll(strings.ReplaceAll(rawSegment, "~1", "/"), "~0", "~")
		switch typed := current.(type) {
		case map[string]any:
			value, ok := typed[segment]
			if !ok {
				return nil, false
			}
			current = value
		case []any:
			index, err := strconv.Atoi(segment)
			if err != nil || index < 0 || index >= len(typed) {
				return nil, false
			}
			current = typed[index]
		default:
			return nil, false
		}
	}
	return current, true
}
