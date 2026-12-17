package ops

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	rancherapi "github.com/futuretea/rancher-mcp-server/pkg/client/rancher"
	"github.com/futuretea/rancher-mcp-server/pkg/client/steve"

	"github.com/futuretea/rancher-mcp-server/internal/policy"
)

func TestConfigLookupService_ResolvesConfigMapYAMLPath(t *testing.T) {
	t.Parallel()
	reader := newConfigTestReader()
	reader.add("c-a", "deployment", configDeploymentFixture(
		"aiart-api", "aiart-release", map[string]any{"app": "aiart-api"},
		[]any{configContainer("app", nil, []any{
			map[string]any{"configMapRef": map[string]any{"name": "aiart-api-config"}},
		}, nil)},
		nil,
	))
	reader.add("c-a", "configmap", configMapFixture("aiart-api-config", "aiart-release", map[string]string{
		"application.yaml": "server:\n  port: 8080\ninternalHost:\n  searchSvc: http://search.aiart.svc:8080\n",
	}))
	reader.add("c-b", "deployment", configDeploymentFixture(
		"other", "default", map[string]any{"app": "other"},
		[]any{configContainer("app", nil, nil, nil)}, nil,
	))

	service := newConfigTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
		{ID: "c-b", Name: "bravo", State: "active"},
	}, reader, policy.Config{}, configLarge())
	result, err := service.Resolve(context.Background(), ConfigLookupRequest{
		Workload: "aiart-api",
		Key:      "internalHost.searchSvc",
	}, "req-config")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if result.RequestID != "req-config" || result.Workload != "aiart-api" ||
		result.Key != "internalHost.searchSvc" {
		t.Fatalf("result identity = %#v", result)
	}
	if result.Summary.TotalClusters != 2 || result.Summary.ScannedClusters != 2 ||
		result.Summary.WorkloadsMatched != 1 || result.Summary.ValuesFound != 1 ||
		result.Summary.ConfigMapsChecked != 1 || result.Summary.SecretsChecked != 0 ||
		result.Summary.NotFound != 0 {
		t.Fatalf("summary = %#v", result.Summary)
	}
	if len(result.Issues) != 0 || len(result.Matches) != 1 {
		t.Fatalf("issues = %#v matches = %#v", result.Issues, result.Matches)
	}
	match := result.Matches[0]
	if match.ClusterID != "c-a" || match.ClusterName != "alpha" ||
		match.Namespace != "aiart-release" || match.WorkloadKind != "Deployment" ||
		match.WorkloadName != "aiart-api" || match.NameMatch != configMatchWorkloadExact {
		t.Fatalf("match = %#v", match)
	}
	if len(match.Sources) != 1 {
		t.Fatalf("sources = %#v", match.Sources)
	}
	source := match.Sources[0]
	if source.SourceType != configSourceConfigMap || source.Name != "aiart-api-config" ||
		source.Key != "application.yaml" || source.Container != "app" ||
		source.Value != "http://search.aiart.svc:8080" || source.Masked ||
		!source.Referenced || source.MatchedBy != configMatchedByContentPath {
		t.Fatalf("source = %#v", source)
	}
	if reader.totalCalls() != 8 {
		// c-a: 3 workload lists + 1 ConfigMap GET; c-b: 3 workload lists + 1 Service list.
		t.Fatalf("calls = %d, want 8", reader.totalCalls())
	}
}

func TestConfigLookupService_EnvAndKeyRefSources(t *testing.T) {
	t.Parallel()

	t.Run("direct env name variants", func(t *testing.T) {
		t.Parallel()
		reader := newConfigTestReader()
		reader.add("c-a", "deployment", configDeploymentFixture(
			"aiart-api", "aiart-release", map[string]any{"app": "aiart-api"},
			[]any{configContainer("app", []any{
				map[string]any{"name": "INTERNAL_HOST_SEARCH_SVC", "value": "http://env-search:8080"},
			}, nil, nil)}, nil,
		))
		service := newConfigTestService(t, []rancherapi.Cluster{
			{ID: "c-a", Name: "alpha", State: "active"},
		}, reader, policy.Config{}, configLarge())
		result, err := service.Resolve(context.Background(), ConfigLookupRequest{
			Workload: "aiart-api",
			Key:      "internalHost.searchSvc",
		}, "")
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if len(result.Matches) != 1 || len(result.Matches[0].Sources) != 1 {
			t.Fatalf("result = %#v", result)
		}
		source := result.Matches[0].Sources[0]
		if source.SourceType != configSourceEnv || source.Name != "INTERNAL_HOST_SEARCH_SVC" ||
			source.Value != "http://env-search:8080" || source.MatchedBy != configMatchedByEnvName ||
			!source.Referenced {
			t.Fatalf("source = %#v", source)
		}
		if result.Summary.ConfigMapsChecked != 0 || result.Summary.SecretsChecked != 0 {
			t.Fatalf("summary = %#v", result.Summary)
		}
	})

	t.Run("configMapKeyRef direct and key match", func(t *testing.T) {
		t.Parallel()
		reader := newConfigTestReader()
		reader.add("c-a", "deployment", configDeploymentFixture(
			"aiart-api", "aiart-release", map[string]any{"app": "aiart-api"},
			[]any{configContainer("app", []any{
				map[string]any{
					"name": "SEARCH_URL",
					"valueFrom": map[string]any{"configMapKeyRef": map[string]any{
						"name": "aiart-api-config", "key": "internalHost.searchSvc",
					}},
				},
			}, nil, nil)}, nil,
		))
		reader.add("c-a", "configmap", configMapFixture("aiart-api-config", "aiart-release", map[string]string{
			"internalHost.searchSvc": "http://cm-keyref:8080",
		}))
		service := newConfigTestService(t, []rancherapi.Cluster{
			{ID: "c-a", Name: "alpha", State: "active"},
		}, reader, policy.Config{}, configLarge())
		result, err := service.Resolve(context.Background(), ConfigLookupRequest{
			Workload: "aiart-api",
			Key:      "internalHost.searchSvc",
		}, "")
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if len(result.Matches) != 1 || len(result.Matches[0].Sources) != 1 {
			t.Fatalf("result = %#v", result)
		}
		source := result.Matches[0].Sources[0]
		if source.SourceType != configSourceConfigMap || source.Name != "aiart-api-config" ||
			source.Key != "internalHost.searchSvc" || source.EnvName != "SEARCH_URL" ||
			source.Value != "http://cm-keyref:8080" || source.MatchedBy != configMatchedByKey {
			t.Fatalf("source = %#v", source)
		}
	})

	t.Run("env value with embedded JSON", func(t *testing.T) {
		t.Parallel()
		reader := newConfigTestReader()
		reader.add("c-a", "deployment", configDeploymentFixture(
			"aiart-api", "aiart-release", map[string]any{"app": "aiart-api"},
			[]any{configContainer("app", []any{
				map[string]any{
					"name":  "APP_CONFIG",
					"value": `{"internalHost":{"searchSvc":"http://json-env:7000"}}`,
				},
			}, nil, nil)}, nil,
		))
		service := newConfigTestService(t, []rancherapi.Cluster{
			{ID: "c-a", Name: "alpha", State: "active"},
		}, reader, policy.Config{}, configLarge())
		result, err := service.Resolve(context.Background(), ConfigLookupRequest{
			Workload: "aiart-api",
			Key:      "internalHost.searchSvc",
		}, "")
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if len(result.Matches) != 1 || len(result.Matches[0].Sources) != 1 ||
			result.Matches[0].Sources[0].Value != "http://json-env:7000" ||
			result.Matches[0].Sources[0].MatchedBy != configMatchedByContentPath {
			t.Fatalf("result = %#v", result)
		}
	})

	t.Run("optional missing keyRef does not report object issue", func(t *testing.T) {
		t.Parallel()
		buildService := func(optional bool) (*ConfigLookupService, *configTestReader) {
			reader := newConfigTestReader()
			reader.add("c-a", "deployment", configDeploymentFixture(
				"aiart-api", "aiart-release", map[string]any{"app": "aiart-api"},
				[]any{configContainer("app", []any{
					map[string]any{
						"name": "SEARCH_URL",
						"valueFrom": map[string]any{"configMapKeyRef": map[string]any{
							"name": "missing-config", "key": "search", "optional": optional,
						}},
					},
				}, nil, nil)}, nil,
			))
			return newConfigTestService(t, []rancherapi.Cluster{
				{ID: "c-a", Name: "alpha", State: "active"},
			}, reader, policy.Config{}, configLarge()), reader
		}
		service, _ := buildService(false)
		result, err := service.Resolve(context.Background(), ConfigLookupRequest{
			Workload: "aiart-api", Key: "internalHost.searchSvc",
		}, "")
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if result.Summary.NotFound != 2 || len(result.Matches) != 1 || len(result.Matches[0].Sources) != 0 {
			t.Fatalf("required missing result = %#v issues=%#v", result.Summary, result.Issues)
		}
		optionalService, _ := buildService(true)
		optionalResult, err := optionalService.Resolve(context.Background(), ConfigLookupRequest{
			Workload: "aiart-api", Key: "internalHost.searchSvc",
		}, "")
		if err != nil {
			t.Fatalf("Resolve(optional) error = %v", err)
		}
		if optionalResult.Summary.NotFound != 1 || len(optionalResult.Issues) != 1 {
			t.Fatalf("optional missing result = %#v issues=%#v", optionalResult.Summary, optionalResult.Issues)
		}
	})
}

func TestConfigLookupService_SecretMaskingAndDecode(t *testing.T) {
	t.Parallel()
	buildReader := func() *configTestReader {
		reader := newConfigTestReader()
		reader.add("c-a", "deployment", configDeploymentFixture(
			"aiart-api", "aiart-release", map[string]any{"app": "aiart-api"},
			[]any{configContainer("app", []any{
				map[string]any{
					"name": "INTERNAL_HOST_SEARCH_SVC",
					"valueFrom": map[string]any{"secretKeyRef": map[string]any{
						"name": "aiart-api-secret", "key": "search",
					}},
				},
			}, nil, []any{
				map[string]any{"name": "secret-config", "mountPath": "/etc/aiart"},
			})},
			[]any{map[string]any{"name": "secret-config", "secret": map[string]any{"secretName": "aiart-api-secret"}}},
		))
		reader.add("c-a", "secret", secretFixture("aiart-api-secret", "aiart-release", map[string]string{
			"search":           "http://secret-search:9000",
			"application.yaml": "internalHost:\n  searchSvc: http://volume-secret:9001\n",
		}))
		return reader
	}

	cases := []struct {
		name               string
		showSensitive      bool
		includeSecretValue bool
		wantValue          string
		wantMasked         bool
	}{
		{name: "masked by default", showSensitive: false, includeSecretValue: false, wantValue: maskedConfigValue, wantMasked: true},
		{name: "masked when server disallows", showSensitive: false, includeSecretValue: true, wantValue: maskedConfigValue, wantMasked: true},
		{name: "masked when request omits flag", showSensitive: true, includeSecretValue: false, wantValue: maskedConfigValue, wantMasked: true},
		{name: "visible when both allowed", showSensitive: true, includeSecretValue: true, wantValue: "http://secret-search:9000", wantMasked: false},
	}
	for _, test := range cases {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			reader := buildReader()
			cfg := configLarge()
			cfg.ShowSensitiveData = test.showSensitive
			service := newConfigTestService(t, []rancherapi.Cluster{
				{ID: "c-a", Name: "alpha", State: "active"},
			}, reader, policy.Config{}, cfg)
			result, err := service.Resolve(context.Background(), ConfigLookupRequest{
				Workload:            "aiart-api",
				Key:                 "internalHost.searchSvc",
				IncludeSecretValues: test.includeSecretValue,
			}, "")
			if err != nil {
				t.Fatalf("Resolve() error = %v", err)
			}
			if len(result.Matches) != 1 || len(result.Matches[0].Sources) == 0 {
				t.Fatalf("result = %#v", result)
			}
			found := false
			for _, source := range result.Matches[0].Sources {
				if source.SourceType != configSourceSecret {
					continue
				}
				if source.EnvName == "INTERNAL_HOST_SEARCH_SVC" {
					found = true
					if source.Value != test.wantValue || source.Masked != test.wantMasked {
						t.Fatalf("source = %#v", source)
					}
				}
			}
			if !found {
				t.Fatalf("missing secret env source: %#v", result.Matches[0].Sources)
			}
			if result.Summary.SecretsChecked != 1 {
				t.Fatalf("summary = %#v", result.Summary)
			}
		})
	}
}

func TestConfigLookupService_FallbackNameConvention(t *testing.T) {
	t.Parallel()
	reader := newConfigTestReader()
	reader.add("c-a", "deployment", configDeploymentFixture(
		"aiart-api", "aiart-release", map[string]any{"app": "aiart-api"},
		[]any{configContainer("app", nil, nil, nil)}, nil,
	))
	reader.add("c-a", "configmap", configMapFixture("aiart-api-config", "aiart-release", map[string]string{
		"config.yaml": "internalHost:\n  searchSvc: http://fallback:8080\n",
	}))
	reader.add("c-a", "configmap", configMapFixture("unrelated-config", "aiart-release", map[string]string{
		"config.yaml": "internalHost:\n  searchSvc: http://wrong:8080\n",
	}))
	reader.add("c-a", "configmap", configMapFixture("aiart-api-config", "other-ns", map[string]string{
		"config.yaml": "internalHost:\n  searchSvc: http://wrong-ns:8080\n",
	}))
	service := newConfigTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
	}, reader, policy.Config{}, configLarge())
	result, err := service.Resolve(context.Background(), ConfigLookupRequest{
		Workload: "aiart-api",
		Key:      "internalHost.searchSvc",
	}, "")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if len(result.Matches) != 1 || len(result.Matches[0].Sources) != 1 {
		t.Fatalf("result = %#v", result)
	}
	source := result.Matches[0].Sources[0]
	if source.SourceType != configSourceConfigMap || source.Name != "aiart-api-config" ||
		source.Value != "http://fallback:8080" || source.Referenced ||
		source.MatchedBy != configMatchedByContentPath {
		t.Fatalf("source = %#v", source)
	}
}

func TestConfigLookupService_ServiceAndPartialWorkloadFallback(t *testing.T) {
	t.Parallel()

	t.Run("service selector maps to workload", func(t *testing.T) {
		t.Parallel()
		reader := newConfigTestReader()
		reader.add("c-a", "deployment", configDeploymentFixture(
			"aiart-api-web", "aiart-release", map[string]any{"app": "aiart-api"},
			[]any{configContainer("app", []any{
				map[string]any{"name": "INTERNAL_HOST_SEARCH_SVC", "value": "http://via-service:8080"},
			}, nil, nil)}, nil,
		))
		reader.add("c-a", "service", serviceObject(
			"aiart-api", "aiart-release", map[string]any{"app": "aiart-api"},
			"ClusterIP", "10.43.1.40", []any{map[string]any{"port": int64(80)}},
		))
		service := newConfigTestService(t, []rancherapi.Cluster{
			{ID: "c-a", Name: "alpha", State: "active"},
		}, reader, policy.Config{}, configLarge())
		result, err := service.Resolve(context.Background(), ConfigLookupRequest{
			Workload: "aiart-api",
			Key:      "internalHost.searchSvc",
		}, "")
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if len(result.Matches) != 1 || result.Matches[0].WorkloadName != "aiart-api-web" ||
			result.Matches[0].NameMatch != configMatchServiceExact ||
			result.Matches[0].MatchedService != "aiart-api" ||
			len(result.Matches[0].Sources) != 1 ||
			result.Matches[0].Sources[0].Value != "http://via-service:8080" {
			t.Fatalf("result = %#v", result)
		}
	})

	t.Run("partial workload name", func(t *testing.T) {
		t.Parallel()
		reader := newConfigTestReader()
		reader.add("c-a", "deployment", configDeploymentFixture(
			"aiart-api-v2", "aiart-release", map[string]any{"app": "aiart-api-v2"},
			[]any{configContainer("app", []any{
				map[string]any{"name": "INTERNAL_HOST_SEARCH_SVC", "value": "http://partial:8080"},
			}, nil, nil)}, nil,
		))
		service := newConfigTestService(t, []rancherapi.Cluster{
			{ID: "c-a", Name: "alpha", State: "active"},
		}, reader, policy.Config{}, configLarge())
		result, err := service.Resolve(context.Background(), ConfigLookupRequest{
			Workload: "aiart-api",
			Key:      "internalHost.searchSvc",
		}, "")
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if len(result.Matches) != 1 || result.Matches[0].WorkloadName != "aiart-api-v2" ||
			result.Matches[0].NameMatch != configMatchWorkloadPartial {
			t.Fatalf("result = %#v", result)
		}
	})
}

func TestConfigLookupService_ClassifiesPartialFailures(t *testing.T) {
	t.Parallel()
	reader := newConfigTestReader()
	reader.add("c-a", "deployment", configDeploymentFixture(
		"aiart-api", "aiart-release", map[string]any{"app": "aiart-api"},
		[]any{configContainer("app", []any{
			map[string]any{"name": "INTERNAL_HOST_SEARCH_SVC", "value": "http://ok:8080"},
		}, nil, nil)}, nil,
	))
	reader.fail["c-b"] = map[string]error{
		"deployment": &rancherapi.APIError{StatusCode: 403, Message: "denied"},
	}
	reader.block["c-c"] = true
	reader.fail["c-d"] = map[string]error{
		"deployment": &rancherapi.APIError{StatusCode: 503, Message: "unavailable"},
	}
	service := newConfigTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
		{ID: "c-b", Name: "bravo", State: "active"},
		{ID: "c-c", Name: "charlie", State: "active"},
		{ID: "c-d", Name: "delta", State: "active"},
		{ID: "c-e", Name: "echo", State: "unavailable"},
		{ID: "c-f", Name: "foxtrot", State: "active"},
	}, reader, policy.Config{
		AllowedClusters: []string{"c-a", "c-b", "c-c", "c-d", "c-e"},
	}, Config{
		MaxConcurrency:    4,
		PerClusterTimeout: 30 * time.Millisecond,
		FanoutTimeout:     500 * time.Millisecond,
	})
	result, err := service.Resolve(context.Background(), ConfigLookupRequest{
		Workload: "aiart-api",
		Key:      "internalHost.searchSvc",
	}, "")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	summary := result.Summary
	if summary.TotalClusters != 6 || summary.ScannedClusters != 3 ||
		summary.WorkloadsMatched != 1 || summary.ValuesFound != 1 ||
		summary.Forbidden != 1 || summary.Timeout != 1 || summary.Unavailable != 1 ||
		summary.Skipped != 2 {
		t.Fatalf("summary = %#v issues=%#v", summary, result.Issues)
	}
	if len(result.Matches) != 1 || result.Matches[0].ClusterID != "c-a" {
		t.Fatalf("matches = %#v", result.Matches)
	}
	if reader.callsFor("c-e") != 0 || reader.callsFor("c-f") != 0 {
		t.Fatalf("skipped clusters made calls: c-e=%d c-f=%d", reader.callsFor("c-e"), reader.callsFor("c-f"))
	}
}

func TestConfigLookupService_NotFoundKeyIsReported(t *testing.T) {
	t.Parallel()
	reader := newConfigTestReader()
	reader.add("c-a", "deployment", configDeploymentFixture(
		"aiart-api", "aiart-release", map[string]any{"app": "aiart-api"},
		[]any{configContainer("app", nil, []any{
			map[string]any{"configMapRef": map[string]any{"name": "aiart-api-config"}},
		}, nil)}, nil,
	))
	reader.add("c-a", "configmap", configMapFixture("aiart-api-config", "aiart-release", map[string]string{
		"application.yaml": "internalHost:\n  otherSvc: http://other:8080\n",
	}))
	service := newConfigTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
	}, reader, policy.Config{}, configLarge())
	result, err := service.Resolve(context.Background(), ConfigLookupRequest{
		Workload: "aiart-api",
		Key:      "internalHost.searchSvc",
	}, "")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if len(result.Matches) != 1 || len(result.Matches[0].Sources) != 0 ||
		result.Summary.WorkloadsMatched != 1 || result.Summary.ValuesFound != 0 ||
		result.Summary.NotFound != 1 || len(result.Issues) != 1 ||
		result.Issues[0].Status != StatusNotFound ||
		!strings.Contains(result.Issues[0].Message, "internalHost.searchSvc") {
		t.Fatalf("result = %#v", result)
	}
}

func TestConfigLookupService_NamespaceAllowlist(t *testing.T) {
	t.Parallel()
	reader := newConfigTestReader()
	for _, namespace := range []string{"aiart-release", "secret-ns"} {
		reader.add("c-a", "deployment", configDeploymentFixture(
			"aiart-api", namespace, map[string]any{"app": "aiart-api"},
			[]any{configContainer("app", []any{
				map[string]any{"name": "INTERNAL_HOST_SEARCH_SVC", "value": "http://" + namespace + ":8080"},
			}, nil, nil)}, nil,
		))
	}
	service := newConfigTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
	}, reader, policy.Config{
		AllowedNamespaces: map[string][]string{"c-a": {"aiart-release"}},
	}, configLarge())
	result, err := service.Resolve(context.Background(), ConfigLookupRequest{
		Workload: "aiart-api",
		Key:      "internalHost.searchSvc",
	}, "")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if len(result.Matches) != 1 || result.Matches[0].Namespace != "aiart-release" ||
		result.Matches[0].Sources[0].Value != "http://aiart-release:8080" {
		t.Fatalf("matches = %#v", result.Matches)
	}
	explicit, err := service.Resolve(context.Background(), ConfigLookupRequest{
		Workload: "aiart-api", Key: "internalHost.searchSvc", Namespace: "secret-ns",
	}, "")
	if err != nil {
		t.Fatalf("Resolve(explicit) error = %v", err)
	}
	if len(explicit.Matches) != 0 || explicit.Summary.Skipped != 1 {
		t.Fatalf("explicit result = %#v", explicit)
	}
}

func TestConfigLookupService_BoundsConcurrency(t *testing.T) {
	t.Parallel()
	clusters := make([]rancherapi.Cluster, 12)
	reader := newConfigTestReader()
	reader.delay = 5 * time.Millisecond
	for i := range clusters {
		id := "c-" + string(rune('a'+i))
		clusters[i] = rancherapi.Cluster{ID: id, Name: id, State: "active"}
		reader.add(id, "deployment", configDeploymentFixture(
			"other", "default", map[string]any{"app": "other"},
			[]any{configContainer("app", nil, nil, nil)}, nil,
		))
	}
	service := newConfigTestService(t, clusters, reader, policy.Config{}, Config{
		MaxConcurrency:    3,
		PerClusterTimeout: time.Second,
		FanoutTimeout:     2 * time.Second,
	})
	if _, err := service.Resolve(context.Background(), ConfigLookupRequest{
		Workload: "aiart-api", Key: "internalHost.searchSvc", MaxConcurrency: 3,
	}, ""); err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if got := reader.maxActive.Load(); got > 3 {
		t.Fatalf("max active requests = %d, want <= 3", got)
	}
}

func TestConfigLookupService_RejectsInvalidInput(t *testing.T) {
	t.Parallel()
	service := newConfigTestService(t, nil, newConfigTestReader(), policy.Config{}, configLarge())
	for _, request := range []ConfigLookupRequest{
		{Workload: "", Key: "a.b"},
		{Workload: "BAD NAME", Key: "a.b"},
		{Workload: "aiart-api", Key: ""},
		{Workload: "aiart-api", Key: "bad\nkey"},
		{Workload: "aiart-api", Key: strings.Repeat("k", 257)},
		{Workload: "aiart-api", Key: "a.b", Clusters: []string{"c-a", "c-a"}},
		{Workload: "aiart-api", Key: "a.b", Namespace: "Bad_NS"},
	} {
		if _, err := service.Resolve(context.Background(), request, ""); err == nil {
			t.Fatalf("request %#v should be rejected", request)
		}
	}
}

func TestConfigValueHelpers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		key     string
		want    string
		found   bool
	}{
		{
			name:    "yaml nested",
			content: "server:\n  port: 8080\ninternalHost:\n  searchSvc: http://search:8080\n",
			key:     "internalHost.searchSvc",
			want:    "http://search:8080",
			found:   true,
		},
		{
			name:    "json nested",
			content: `{"internalHost":{"searchSvc":"http://json:8080"}}`,
			key:     "internalHost.searchSvc",
			want:    "http://json:8080",
			found:   true,
		},
		{
			name:    "properties flat",
			content: "# comment\ninternalHost.searchSvc=http://props:8080\n",
			key:     "internalHost.searchSvc",
			want:    "http://props:8080",
			found:   true,
		},
		{
			name:    "yaml flat quoted key",
			content: `"internalHost.searchSvc": "http://flat:8080"`,
			key:     "internalHost.searchSvc",
			want:    "http://flat:8080",
			found:   true,
		},
		{
			name:    "url with colon",
			content: "internalHost.searchSvc: http://search.ns:8080/path\n",
			key:     "internalHost.searchSvc",
			want:    "http://search.ns:8080/path",
			found:   true,
		},
		{
			name:    "missing key",
			content: "internalHost:\n  otherSvc: http://other:8080\n",
			key:     "internalHost.searchSvc",
			found:   false,
		},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, ok := extractConfigValueFromContent(test.content, test.key)
			if ok != test.found || (test.found && got != test.want) {
				t.Fatalf("extractConfigValueFromContent() = %q, %v; want %q, %v", got, ok, test.want, test.found)
			}
		})
	}

	if !envNamesMatch("INTERNAL_HOST_SEARCH_SVC", "internalHost.searchSvc") ||
		!envNamesMatch("internalHost.searchSvc", "internalHost.searchSvc") ||
		envNamesMatch("INTERNAL_HOST_OTHER_SVC", "internalHost.searchSvc") {
		t.Fatal("envNamesMatch variants are incorrect")
	}
	if !configNameRelated("aiart-api-config", "aiart-api") ||
		!configNameRelated("config-aiart-api", "aiart-api") ||
		configNameRelated("aiart-api2", "aiart-api") ||
		configNameRelated("unrelated-config", "aiart-api") {
		t.Fatal("configNameRelated results are incorrect")
	}
}

type configTestReader struct {
	mu        sync.Mutex
	resources map[string]map[string][]unstructured.Unstructured
	fail      map[string]map[string]error
	calls     map[string]int
	requests  map[string][]string
	block     map[string]bool
	delay     time.Duration
	active    atomic.Int32
	maxActive atomic.Int32
}

func newConfigTestReader() *configTestReader {
	return &configTestReader{
		resources: make(map[string]map[string][]unstructured.Unstructured),
		fail:      make(map[string]map[string]error),
		calls:     make(map[string]int),
		requests:  make(map[string][]string),
		block:     make(map[string]bool),
	}
}

func (r *configTestReader) add(clusterID, kind string, object unstructured.Unstructured) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.resources[clusterID] == nil {
		r.resources[clusterID] = make(map[string][]unstructured.Unstructured)
	}
	r.resources[clusterID][kind] = append(r.resources[clusterID][kind], object)
}

func (r *configTestReader) GetResource(
	ctx context.Context,
	clusterID, kind, namespace, name string,
) (*unstructured.Unstructured, error) {
	if r.delay > 0 {
		r.beginDelay()
		defer r.active.Add(-1)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(r.delay):
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls[clusterID]++
	r.requests[clusterID] = append(r.requests[clusterID], "get:"+kind+":"+namespace+"/"+name)
	if r.block[clusterID] {
		r.mu.Unlock()
		<-ctx.Done()
		r.mu.Lock()
		return nil, ctx.Err()
	}
	if err := r.fail[clusterID][kind]; err != nil {
		return nil, err
	}
	for _, item := range r.resources[clusterID][kind] {
		if item.GetNamespace() == namespace && item.GetName() == name {
			return item.DeepCopy(), nil
		}
	}
	return nil, &rancherapi.APIError{StatusCode: 404, Message: "not found"}
}

func (r *configTestReader) ListResources(
	ctx context.Context,
	clusterID, kind, namespace string,
	_ *steve.ListOptions,
) (*unstructured.UnstructuredList, error) {
	if r.delay > 0 {
		r.beginDelay()
		defer r.active.Add(-1)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(r.delay):
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls[clusterID]++
	r.requests[clusterID] = append(r.requests[clusterID], "list:"+kind+":"+namespace)
	if r.block[clusterID] {
		r.mu.Unlock()
		<-ctx.Done()
		r.mu.Lock()
		return nil, ctx.Err()
	}
	if err := r.fail[clusterID][kind]; err != nil {
		return nil, err
	}
	items := make([]unstructured.Unstructured, 0)
	for _, item := range r.resources[clusterID][kind] {
		if namespace != "" && item.GetNamespace() != namespace {
			continue
		}
		items = append(items, *item.DeepCopy())
	}
	return &unstructured.UnstructuredList{Items: items}, nil
}

func (r *configTestReader) GetEvents(
	_ context.Context,
	_, _, _, _ string,
) ([]corev1.Event, error) {
	return nil, errors.New("GetEvents not implemented")
}

func (r *configTestReader) beginDelay() {
	current := r.active.Add(1)
	for {
		maximum := r.maxActive.Load()
		if current <= maximum || r.maxActive.CompareAndSwap(maximum, current) {
			break
		}
	}
}

func (r *configTestReader) callsFor(clusterID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[clusterID]
}

func (r *configTestReader) totalCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	total := 0
	for _, count := range r.calls {
		total += count
	}
	return total
}

func newConfigTestService(
	t *testing.T,
	clusters []rancherapi.Cluster,
	reader *configTestReader,
	policyCfg policy.Config,
	cfg Config,
) *ConfigLookupService {
	t.Helper()
	service, err := NewConfigLookupService(
		&fakeClusterLister{clusters: clusters},
		reader,
		policy.New(policyCfg),
		cfg,
	)
	if err != nil {
		t.Fatalf("NewConfigLookupService() error = %v", err)
	}
	return service
}

func configDeploymentFixture(
	name, namespace string,
	labels map[string]any,
	containers []any,
	volumes []any,
) unstructured.Unstructured {
	podSpec := map[string]any{"containers": containers}
	if len(volumes) > 0 {
		podSpec["volumes"] = volumes
	}
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":      name,
			"namespace": namespace,
		},
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{"labels": labels},
				"spec":     podSpec,
			},
		},
	}}
}

func configContainer(name string, env, envFrom, volumeMounts []any) map[string]any {
	container := map[string]any{"name": name}
	if len(env) > 0 {
		container["env"] = env
	}
	if len(envFrom) > 0 {
		container["envFrom"] = envFrom
	}
	if len(volumeMounts) > 0 {
		container["volumeMounts"] = volumeMounts
	}
	return container
}

func configMapFixture(name, namespace string, data map[string]string) unstructured.Unstructured {
	raw := make(map[string]any, len(data))
	for key, value := range data {
		raw[key] = value
	}
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]any{
			"name":      name,
			"namespace": namespace,
		},
		"data": raw,
	}}
}

func secretFixture(name, namespace string, data map[string]string) unstructured.Unstructured {
	raw := make(map[string]any, len(data))
	for key, value := range data {
		raw[key] = base64.StdEncoding.EncodeToString([]byte(value))
	}
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name":      name,
			"namespace": namespace,
		},
		"type": "Opaque",
		"data": raw,
	}}
}
