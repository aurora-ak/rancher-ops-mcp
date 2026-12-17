package ops

import (
	"context"
	"errors"
	"strconv"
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

func TestDomainRouteService_ResolvesIngressServiceAndWorkload(t *testing.T) {
	t.Parallel()
	reader := newDomainTestReader()
	reader.add("c-a", "ingress", ingressObject(
		"moreshort", "aiart-release", "moreshort.seaart.ai",
		[]any{
			ingressPath("moreshort-web", "", 80, "/"),
			ingressPath("moreshort-api", "http", 0, "/api"),
		},
		[]string{"moreshort.seaart.ai"}, "moreshort-tls", "nginx",
	))
	reader.add("c-a", "service", serviceObject(
		"moreshort-web", "aiart-release", map[string]any{"app": "moreshort-web"},
		"ClusterIP", "10.43.1.20", []any{
			map[string]any{"name": "http", "port": int64(80), "targetPort": "8080", "protocol": "TCP"},
		},
	))
	reader.add("c-a", "service", serviceObject(
		"moreshort-api", "aiart-release", map[string]any{"app": "moreshort-api"},
		"ClusterIP", "10.43.1.21", []any{
			map[string]any{"name": "http", "port": int64(8080), "targetPort": int64(8080)},
		},
	))
	reader.add("c-a", "deployment", domainWorkloadFixture(
		"Deployment", "moreshort-web", "aiart-release", 2, 2, 2, 0,
		map[string]any{"app": "moreshort-web"}, "registry.example.com/seaart/moreshort-web:1.2.3",
	))
	reader.add("c-a", "deployment", domainWorkloadFixture(
		"Deployment", "unrelated", "aiart-release", 1, 1, 1, 0,
		map[string]any{"app": "unrelated"}, "registry.example.com/seaart/unrelated:1.0.0",
	))
	reader.add("c-a", "statefulset", domainWorkloadFixture(
		"StatefulSet", "moreshort-api", "aiart-release", 1, 1, 1, 0,
		map[string]any{"app": "moreshort-api"}, "registry.example.com/seaart/moreshort-api:2.0.0",
	))
	reader.add("c-b", "ingress", ingressObject(
		"other", "other-ns", "other.seaart.ai",
		[]any{ingressPath("other-web", "", 80, "/")},
		nil, "", "",
	))

	service := newDomainTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
		{ID: "c-b", Name: "bravo", State: "active"},
	}, reader, policy.Config{}, Config{
		MaxConcurrency:    4,
		PerClusterTimeout: time.Second,
		FanoutTimeout:     2 * time.Second,
	})

	result, err := service.Resolve(context.Background(), DomainRouteRequest{
		Domain: "https://MORESHORT.seaart.ai:443/path?x=1",
	}, "req-domain")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if result.RequestID != "req-domain" || result.Host != "moreshort.seaart.ai" {
		t.Fatalf("result identity = %#v", result)
	}
	summary := result.Summary
	if summary.TotalClusters != 2 || summary.ScannedClusters != 2 ||
		summary.Ingresses != 2 || summary.Matches != 2 ||
		summary.NotFound != 0 || summary.Forbidden != 0 || summary.Timeout != 0 ||
		summary.Unavailable != 0 || summary.Error != 0 || summary.Skipped != 0 {
		t.Fatalf("summary = %#v", summary)
	}
	if len(result.Issues) != 0 {
		t.Fatalf("issues = %#v", result.Issues)
	}
	if len(result.Matches) != 2 {
		t.Fatalf("matches = %#v", result.Matches)
	}

	web := result.Matches[0]
	if web.ClusterID != "c-a" || web.ClusterName != "alpha" ||
		web.Namespace != "aiart-release" || web.IngressName != "moreshort" ||
		web.IngressClass != "nginx" || web.Host != "moreshort.seaart.ai" ||
		web.HostPattern != "moreshort.seaart.ai" || web.MatchType != domainMatchExact ||
		!web.TLS || web.TLSSecret != "moreshort-tls" ||
		web.Path != "/" || web.PathType != "Prefix" ||
		web.BackendService != "moreshort-web" || web.BackendPort != "80" ||
		web.ServiceStatus != StatusFound {
		t.Fatalf("web match = %#v", web)
	}
	if web.Service == nil || web.Service.Name != "moreshort-web" ||
		web.Service.Type != "ClusterIP" || web.Service.ClusterIP != "10.43.1.20" ||
		web.Service.Selector["app"] != "moreshort-web" ||
		len(web.Service.Ports) != 1 || web.Service.Ports[0].Port != 80 ||
		web.Service.Ports[0].TargetPort != "8080" || web.Service.Ports[0].Protocol != "TCP" {
		t.Fatalf("web service = %#v", web.Service)
	}
	if len(web.Workloads) != 1 || web.Workloads[0].Kind != "Deployment" ||
		web.Workloads[0].Name != "moreshort-web" || web.Workloads[0].Ready != 2 ||
		web.Workloads[0].Desired != 2 || web.Workloads[0].Status != "Healthy" ||
		len(web.Workloads[0].Images) != 1 ||
		web.Workloads[0].Images[0] != "registry.example.com/seaart/moreshort-web:1.2.3" {
		t.Fatalf("web workloads = %#v", web.Workloads)
	}

	api := result.Matches[1]
	if api.Path != "/api" || api.BackendService != "moreshort-api" ||
		api.BackendPort != "http" || api.ServiceStatus != StatusFound ||
		api.Service == nil || len(api.Workloads) != 1 ||
		api.Workloads[0].Kind != "StatefulSet" || api.Workloads[0].Name != "moreshort-api" {
		t.Fatalf("api match = %#v", api)
	}

	// Only the cluster with a matching ingress should resolve Services and
	// workloads. c-b scans one ingress list and stops.
	if got := reader.callsFor("c-b"); got != 1 {
		t.Fatalf("c-b calls = %d, want 1", got)
	}
	if got := reader.callsFor("c-a"); got != 5 {
		t.Fatalf("c-a calls = %d, want 5", got)
	}
}

func TestDomainRouteService_WildcardAndNamespaceFilter(t *testing.T) {
	t.Parallel()
	reader := newDomainTestReader()
	reader.add("c-a", "ingress", ingressObject(
		"wildcard", "aiart-release", "*.seaart.ai",
		[]any{ingressPath("web", "", 80, "/")},
		nil, "", "",
	))
	reader.add("c-a", "ingress", ingressObject(
		"other-ns", "other-ns", "moreshort.seaart.ai",
		[]any{ingressPath("other-web", "", 80, "/")},
		nil, "", "",
	))
	reader.add("c-a", "service", serviceObject(
		"web", "aiart-release", map[string]any{"app": "web"},
		"ClusterIP", "10.43.1.30", []any{map[string]any{"port": int64(80)}},
	))
	reader.add("c-a", "deployment", domainWorkloadFixture(
		"Deployment", "web", "aiart-release", 1, 1, 1, 0,
		map[string]any{"app": "web"}, "registry.example.com/seaart/web:1.0.0",
	))
	service := newDomainTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
	}, reader, policy.Config{}, Config{
		MaxConcurrency:    2,
		PerClusterTimeout: time.Second,
		FanoutTimeout:     2 * time.Second,
	})

	result, err := service.Resolve(context.Background(), DomainRouteRequest{
		Domain:    "moreshort.seaart.ai",
		Namespace: "aiart-release",
	}, "")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if len(result.Matches) != 1 {
		t.Fatalf("matches = %#v", result.Matches)
	}
	match := result.Matches[0]
	if match.MatchType != domainMatchWildcard || match.HostPattern != "*.seaart.ai" ||
		match.Namespace != "aiart-release" || match.IngressName != "wildcard" {
		t.Fatalf("match = %#v", match)
	}
	if got := reader.requestedFor("c-a"); len(got) == 0 || got[0] != "ingress:aiart-release" {
		t.Fatalf("requested namespaces = %v, want ingress list in aiart-release", got)
	}
}

func TestDomainRouteService_NamespaceAllowlistRestrictsClusterScan(t *testing.T) {
	t.Parallel()
	reader := newDomainTestReader()
	reader.add("c-a", "ingress", ingressObject(
		"allowed", "aiart-release", "moreshort.seaart.ai",
		[]any{ingressPath("web", "", 80, "/")},
		nil, "", "",
	))
	reader.add("c-a", "ingress", ingressObject(
		"hidden", "secret-ns", "moreshort.seaart.ai",
		[]any{ingressPath("hidden-web", "", 80, "/")},
		nil, "", "",
	))
	reader.add("c-a", "service", serviceObject(
		"web", "aiart-release", map[string]any{"app": "web"},
		"ClusterIP", "10.43.1.31", []any{map[string]any{"port": int64(80)}},
	))
	reader.add("c-a", "deployment", domainWorkloadFixture(
		"Deployment", "web", "aiart-release", 1, 1, 1, 0,
		map[string]any{"app": "web"}, "registry.example.com/seaart/web:1.0.0",
	))
	service := newDomainTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
	}, reader, policy.Config{
		AllowedNamespaces: map[string][]string{"c-a": {"aiart-release"}},
	}, Config{
		MaxConcurrency:    2,
		PerClusterTimeout: time.Second,
		FanoutTimeout:     2 * time.Second,
	})

	result, err := service.Resolve(context.Background(), DomainRouteRequest{Domain: "moreshort.seaart.ai"}, "")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if len(result.Matches) != 1 || result.Matches[0].IngressName != "allowed" {
		t.Fatalf("matches = %#v", result.Matches)
	}
	for _, requested := range reader.requestedFor("c-a") {
		if strings.HasPrefix(requested, "ingress:") && requested != "ingress:aiart-release" {
			t.Fatalf("restricted cluster scanned unexpected namespace: %q", requested)
		}
	}

	explicitlyDenied, err := service.Resolve(context.Background(), DomainRouteRequest{
		Domain:    "moreshort.seaart.ai",
		Namespace: "secret-ns",
	}, "")
	if err != nil {
		t.Fatalf("Resolve(explicit denied) error = %v", err)
	}
	if len(explicitlyDenied.Matches) != 0 || explicitlyDenied.Summary.Skipped != 1 {
		t.Fatalf("explicitly denied result = %#v", explicitlyDenied)
	}
}

func TestDomainRouteService_ClassifiesPartialFailures(t *testing.T) {
	t.Parallel()
	reader := newDomainTestReader()
	reader.add("c-a", "ingress", ingressObject(
		"moreshort", "aiart-release", "moreshort.seaart.ai",
		[]any{ingressPath("web", "", 80, "/")},
		nil, "", "",
	))
	reader.add("c-a", "service", serviceObject(
		"web", "aiart-release", map[string]any{"app": "web"},
		"ClusterIP", "10.43.1.32", []any{map[string]any{"port": int64(80)}},
	))
	reader.add("c-a", "deployment", domainWorkloadFixture(
		"Deployment", "web", "aiart-release", 1, 1, 1, 0,
		map[string]any{"app": "web"}, "registry.example.com/seaart/web:1.0.0",
	))
	reader.errors["c-b"] = map[string]error{"ingress": &rancherapi.APIError{StatusCode: 403, Message: "denied"}}
	reader.block["c-c"] = true
	reader.errors["c-d"] = map[string]error{"ingress": &rancherapi.APIError{StatusCode: 503, Message: "unavailable"}}

	service := newDomainTestService(t, []rancherapi.Cluster{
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

	result, err := service.Resolve(context.Background(), DomainRouteRequest{Domain: "moreshort.seaart.ai"}, "")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	summary := result.Summary
	if summary.TotalClusters != 6 || summary.ScannedClusters != 1 || summary.Matches != 1 ||
		summary.Forbidden != 1 || summary.Timeout != 1 || summary.Unavailable != 1 ||
		summary.Skipped != 2 || summary.NotFound != 0 || summary.Error != 0 {
		t.Fatalf("summary = %#v", summary)
	}
	if len(result.Matches) != 1 || result.Matches[0].ClusterID != "c-a" {
		t.Fatalf("matches = %#v", result.Matches)
	}
	statuses := map[string]Status{}
	for _, issue := range result.Issues {
		statuses[issue.ClusterID] = issue.Status
	}
	if statuses["c-b"] != StatusForbidden || statuses["c-c"] != StatusTimeout ||
		statuses["c-d"] != StatusUnavailable || statuses["c-e"] != StatusSkipped ||
		statuses["c-f"] != StatusSkipped {
		t.Fatalf("issue statuses = %#v, issues = %#v", statuses, result.Issues)
	}
	if reader.callsFor("c-e") != 0 || reader.callsFor("c-f") != 0 {
		t.Fatalf("skipped clusters made calls: c-e=%d c-f=%d", reader.callsFor("c-e"), reader.callsFor("c-f"))
	}
}

func TestDomainRouteService_ServiceAndWorkloadErrors(t *testing.T) {
	t.Parallel()
	matchingIngress := func() unstructured.Unstructured {
		return ingressObject(
			"moreshort", "aiart-release", "moreshort.seaart.ai",
			[]any{ingressPath("web", "", 80, "/")},
			nil, "", "",
		)
	}

	t.Run("missing backend service is reported once", func(t *testing.T) {
		t.Parallel()
		reader := newDomainTestReader()
		reader.add("c-a", "ingress", ingressObject(
			"moreshort", "aiart-release", "moreshort.seaart.ai",
			[]any{
				ingressPath("missing", "", 80, "/"),
				ingressPath("missing", "", 80, "/api"),
			},
			nil, "", "",
		))
		service := newDomainTestService(t, []rancherapi.Cluster{
			{ID: "c-a", Name: "alpha", State: "active"},
		}, reader, policy.Config{}, configLarge())
		result, err := service.Resolve(context.Background(), DomainRouteRequest{Domain: "moreshort.seaart.ai"}, "")
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if len(result.Matches) != 2 {
			t.Fatalf("matches = %#v", result.Matches)
		}
		for _, match := range result.Matches {
			if match.ServiceStatus != StatusNotFound || match.Service != nil || len(match.Workloads) != 0 {
				t.Fatalf("missing service match = %#v", match)
			}
		}
		if len(result.Issues) != 1 || result.Issues[0].Status != StatusNotFound ||
			!strings.Contains(result.Issues[0].Message, `"missing"`) {
			t.Fatalf("issues = %#v", result.Issues)
		}
		if result.Summary.NotFound != 1 || reader.callsFor("c-a") != 2 {
			t.Fatalf("summary = %#v calls=%d", result.Summary, reader.callsFor("c-a"))
		}
	})

	t.Run("service list forbidden keeps route and classifies issue", func(t *testing.T) {
		t.Parallel()
		reader := newDomainTestReader()
		reader.add("c-a", "ingress", matchingIngress())
		reader.errors["c-a"] = map[string]error{"service": &rancherapi.APIError{StatusCode: 403, Message: "denied"}}
		service := newDomainTestService(t, []rancherapi.Cluster{
			{ID: "c-a", Name: "alpha", State: "active"},
		}, reader, policy.Config{}, configLarge())
		result, err := service.Resolve(context.Background(), DomainRouteRequest{Domain: "moreshort.seaart.ai"}, "")
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if len(result.Matches) != 1 || result.Matches[0].ServiceStatus != StatusForbidden {
			t.Fatalf("matches = %#v", result.Matches)
		}
		if result.Summary.Forbidden != 1 || len(result.Issues) != 1 ||
			result.Issues[0].Status != StatusForbidden {
			t.Fatalf("summary = %#v issues = %#v", result.Summary, result.Issues)
		}
		if reader.callsFor("c-a") != 2 {
			t.Fatalf("calls = %d, want ingress + service only", reader.callsFor("c-a"))
		}
	})

	t.Run("partial workload kind failure keeps successful workload", func(t *testing.T) {
		t.Parallel()
		reader := newDomainTestReader()
		reader.add("c-a", "ingress", matchingIngress())
		reader.add("c-a", "service", serviceObject(
			"web", "aiart-release", map[string]any{"app": "web"},
			"ClusterIP", "10.43.1.33", []any{map[string]any{"port": int64(80)}},
		))
		reader.add("c-a", "deployment", domainWorkloadFixture(
			"Deployment", "web", "aiart-release", 2, 1, 2, 1,
			map[string]any{"app": "web"}, "registry.example.com/seaart/web:1.0.0",
		))
		reader.errors["c-a"] = map[string]error{
			"statefulset": &rancherapi.APIError{StatusCode: 403, Message: "denied"},
		}
		service := newDomainTestService(t, []rancherapi.Cluster{
			{ID: "c-a", Name: "alpha", State: "active"},
		}, reader, policy.Config{}, configLarge())
		result, err := service.Resolve(context.Background(), DomainRouteRequest{Domain: "moreshort.seaart.ai"}, "")
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if len(result.Matches) != 1 || len(result.Matches[0].Workloads) != 1 ||
			result.Matches[0].Workloads[0].Name != "web" ||
			result.Matches[0].Workloads[0].Status != "Progressing" {
			t.Fatalf("matches = %#v", result.Matches)
		}
		if result.Summary.Forbidden != 1 || len(result.Issues) != 1 {
			t.Fatalf("summary = %#v issues = %#v", result.Summary, result.Issues)
		}
	})

	t.Run("service without selector skips workload scan", func(t *testing.T) {
		t.Parallel()
		reader := newDomainTestReader()
		reader.add("c-a", "ingress", matchingIngress())
		external := serviceObject(
			"web", "aiart-release", nil,
			"ExternalName", "", []any{map[string]any{"port": int64(80)}},
		)
		external.Object["spec"].(map[string]any)["externalName"] = "upstream.example.com"
		reader.add("c-a", "service", external)
		service := newDomainTestService(t, []rancherapi.Cluster{
			{ID: "c-a", Name: "alpha", State: "active"},
		}, reader, policy.Config{}, configLarge())
		result, err := service.Resolve(context.Background(), DomainRouteRequest{Domain: "moreshort.seaart.ai"}, "")
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if len(result.Matches) != 1 || result.Matches[0].Service == nil ||
			result.Matches[0].Service.ExternalName != "upstream.example.com" ||
			len(result.Matches[0].Workloads) != 0 {
			t.Fatalf("matches = %#v", result.Matches)
		}
		if reader.callsFor("c-a") != 2 {
			t.Fatalf("calls = %d, want ingress + service only", reader.callsFor("c-a"))
		}
	})
}

func TestDomainRouteService_RejectsInvalidInput(t *testing.T) {
	t.Parallel()
	service := newDomainTestService(t, nil, newDomainTestReader(), policy.Config{}, configLarge())
	for _, domain := range []string{
		"", "https://", "*.seaart.ai", "10.0.0.1", "bad_host.example.com",
		"a b.example.com", "https://user:secret@/path", "localhost",
		strings.Repeat("a", 64) + ".com", "example.com:bad",
	} {
		_, err := service.Resolve(context.Background(), DomainRouteRequest{Domain: domain}, "")
		if err == nil {
			t.Fatalf("domain %q should be rejected", domain)
		}
		if strings.Contains(err.Error(), "secret") {
			t.Fatalf("error leaked URL credentials: %v", err)
		}
	}
	if _, err := service.Resolve(context.Background(), DomainRouteRequest{
		Domain:   "example.com",
		Clusters: []string{"c-a", "c-a"},
	}, ""); err == nil {
		t.Fatal("duplicate cluster IDs should be rejected")
	}
	if _, err := service.Resolve(context.Background(), DomainRouteRequest{
		Domain:    "example.com",
		Namespace: "Bad_NS",
	}, ""); err == nil {
		t.Fatal("invalid namespace should be rejected")
	}
}

func TestDomainRouteService_BoundsConcurrency(t *testing.T) {
	t.Parallel()
	clusters := make([]rancherapi.Cluster, 16)
	reader := newDomainTestReader()
	reader.delay = 10 * time.Millisecond
	for i := range clusters {
		id := "c-" + string(rune('a'+i))
		clusters[i] = rancherapi.Cluster{ID: id, Name: id, State: "active"}
		reader.add(id, "ingress", ingressObject(
			"other", "default", "other.example.com",
			[]any{ingressPath("web", "", 80, "/")},
			nil, "", "",
		))
	}
	service := newDomainTestService(t, clusters, reader, policy.Config{}, Config{
		MaxConcurrency:    3,
		PerClusterTimeout: time.Second,
		FanoutTimeout:     2 * time.Second,
	})
	if _, err := service.Resolve(context.Background(), DomainRouteRequest{
		Domain:         "lookup.example.com",
		MaxConcurrency: 3,
	}, ""); err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if got := reader.maxActive.Load(); got > 3 {
		t.Fatalf("max active requests = %d, want <= 3", got)
	}
}

func TestDomainRouteService_TruncatesMatches(t *testing.T) {
	t.Parallel()
	reader := newDomainTestReader()
	for i := 0; i < maxInspectionItems+5; i++ {
		name := "ingress-" + strconv.Itoa(i)
		ingress := ingressObject(
			name, "default", "moreshort.seaart.ai",
			[]any{map[string]any{
				"path":     "/",
				"pathType": "Prefix",
				"backend": map[string]any{
					"resource": map[string]any{
						"apiGroup": "storage.example.com",
						"kind":     "Bucket",
						"name":     "bucket",
					},
				},
			}},
			nil, "", "",
		)
		reader.add("c-a", "ingress", ingress)
	}
	service := newDomainTestService(t, []rancherapi.Cluster{
		{ID: "c-a", Name: "alpha", State: "active"},
	}, reader, policy.Config{}, configLarge())
	result, err := service.Resolve(context.Background(), DomainRouteRequest{Domain: "moreshort.seaart.ai"}, "")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if result.Summary.Matches != maxInspectionItems+5 || len(result.Matches) != maxInspectionItems ||
		!result.Truncated {
		t.Fatalf("truncation summary = %#v len=%d truncated=%v",
			result.Summary, len(result.Matches), result.Truncated)
	}
	if result.Matches[0].BackendResource != "storage.example.com/Bucket/bucket" {
		t.Fatalf("first resource backend = %#v", result.Matches[0])
	}
	if reader.callsFor("c-a") != 1 {
		t.Fatalf("resource backend should skip service/workload calls, got %d", reader.callsFor("c-a"))
	}
}

func TestMatchIngressHost(t *testing.T) {
	t.Parallel()
	tests := []struct {
		host    string
		pattern string
		want    bool
		kind    string
	}{
		{host: "moreshort.seaart.ai", pattern: "moreshort.seaart.ai", want: true, kind: domainMatchExact},
		{host: "moreshort.seaart.ai", pattern: "MORESHORT.SEAART.AI.", want: true, kind: domainMatchExact},
		{host: "moreshort.seaart.ai", pattern: "*.seaart.ai", want: true, kind: domainMatchWildcard},
		{host: "a.b.seaart.ai", pattern: "*.seaart.ai", want: false},
		{host: "seaart.ai", pattern: "*.seaart.ai", want: false},
		{host: "other.example.com", pattern: "moreshort.seaart.ai", want: false},
		{host: "moreshort.seaart.ai", pattern: "", want: false},
	}
	for _, test := range tests {
		got, kind := matchIngressHost(test.host, test.pattern)
		if got != test.want || (test.want && kind != test.kind) {
			t.Errorf("matchIngressHost(%q, %q) = %v, %q; want %v, %q",
				test.host, test.pattern, got, kind, test.want, test.kind)
		}
	}
}

func TestNormalizeDomain(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input string
		want  string
	}{
		{input: "moreshort.seaart.ai", want: "moreshort.seaart.ai"},
		{input: "MORESHORT.seaart.ai.", want: "moreshort.seaart.ai"},
		{input: "https://moreshort.seaart.ai/path?x=1", want: "moreshort.seaart.ai"},
		{input: "https://user:pass@moreshort.seaart.ai:8443/x", want: "moreshort.seaart.ai"},
		{input: "moreshort.seaart.ai:443/path", want: "moreshort.seaart.ai"},
	}
	for _, test := range tests {
		got, err := normalizeDomain(test.input)
		if err != nil {
			t.Errorf("normalizeDomain(%q) error = %v", test.input, err)
			continue
		}
		if got != test.want {
			t.Errorf("normalizeDomain(%q) = %q, want %q", test.input, got, test.want)
		}
	}
}

func TestParseIngressBackend_LegacyAndResource(t *testing.T) {
	t.Parallel()
	legacy, ok := parseIngressBackend(map[string]any{
		"backend": map[string]any{"serviceName": "web", "servicePort": int64(80)},
	}, "/", "Prefix")
	if !ok || legacy.serviceName != "web" || legacy.portText() != "80" {
		t.Fatalf("legacy backend = %#v ok=%v", legacy, ok)
	}
	resource, ok := parseIngressBackend(map[string]any{
		"backend": map[string]any{
			"resource": map[string]any{
				"apiGroup": "storage.example.com",
				"kind":     "Bucket",
				"name":     "assets",
			},
		},
	}, "/", "Prefix")
	if !ok || resource.resource != "storage.example.com/Bucket/assets" {
		t.Fatalf("resource backend = %#v ok=%v", resource, ok)
	}
}

func configLarge() Config {
	return Config{
		MaxConcurrency:    4,
		PerClusterTimeout: time.Second,
		FanoutTimeout:     2 * time.Second,
	}
}

type domainTestReader struct {
	mu        sync.Mutex
	resources map[string]map[string][]unstructured.Unstructured
	errors    map[string]map[string]error
	requested map[string][]string
	calls     map[string]int
	block     map[string]bool
	delay     time.Duration
	active    atomic.Int32
	maxActive atomic.Int32
}

func newDomainTestReader() *domainTestReader {
	return &domainTestReader{
		resources: make(map[string]map[string][]unstructured.Unstructured),
		errors:    make(map[string]map[string]error),
		requested: make(map[string][]string),
		calls:     make(map[string]int),
		block:     make(map[string]bool),
	}
}

func (r *domainTestReader) add(clusterID, kind string, object unstructured.Unstructured) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.resources[clusterID] == nil {
		r.resources[clusterID] = make(map[string][]unstructured.Unstructured)
	}
	r.resources[clusterID][kind] = append(r.resources[clusterID][kind], object)
}

func (r *domainTestReader) GetResource(
	_ context.Context,
	_, _, _, _ string,
) (*unstructured.Unstructured, error) {
	return nil, errors.New("GetResource not implemented")
}

func (r *domainTestReader) ListResources(
	ctx context.Context,
	clusterID, kind, namespace string,
	_ *steve.ListOptions,
) (*unstructured.UnstructuredList, error) {
	if r.delay > 0 {
		current := r.active.Add(1)
		for {
			maximum := r.maxActive.Load()
			if current <= maximum || r.maxActive.CompareAndSwap(maximum, current) {
				break
			}
		}
		defer r.active.Add(-1)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(r.delay):
		}
	}
	r.mu.Lock()
	blocked := r.block[clusterID]
	r.calls[clusterID]++
	r.requested[clusterID] = append(r.requested[clusterID], kind+":"+namespace)
	if blocked {
		r.mu.Unlock()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	defer r.mu.Unlock()
	if err := r.errors[clusterID][kind]; err != nil {
		return nil, err
	}
	items := make([]unstructured.Unstructured, 0)
	for _, item := range r.resources[clusterID][kind] {
		if namespace != "" && item.GetNamespace() != namespace {
			continue
		}
		items = append(items, item)
	}
	return &unstructured.UnstructuredList{Items: items}, nil
}

func (r *domainTestReader) GetEvents(
	_ context.Context,
	_, _, _, _ string,
) ([]corev1.Event, error) {
	return nil, errors.New("GetEvents not implemented")
}

func (r *domainTestReader) callsFor(clusterID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[clusterID]
}

func (r *domainTestReader) requestedFor(clusterID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.requested[clusterID]...)
}

func newDomainTestService(
	t *testing.T,
	clusters []rancherapi.Cluster,
	reader *domainTestReader,
	policyCfg policy.Config,
	cfg Config,
) *DomainRouteService {
	t.Helper()
	service, err := NewDomainRouteService(
		&fakeClusterLister{clusters: clusters},
		reader,
		policy.New(policyCfg),
		cfg,
	)
	if err != nil {
		t.Fatalf("NewDomainRouteService() error = %v", err)
	}
	return service
}

func ingressObject(
	name, namespace, host string,
	paths []any,
	tlsHosts []string,
	secretName, ingressClass string,
) unstructured.Unstructured {
	spec := map[string]any{
		"rules": []any{map[string]any{
			"host": host,
			"http": map[string]any{"paths": paths},
		}},
	}
	if ingressClass != "" {
		spec["ingressClassName"] = ingressClass
	}
	if len(tlsHosts) > 0 || secretName != "" {
		entry := map[string]any{}
		if len(tlsHosts) > 0 {
			hosts := make([]any, 0, len(tlsHosts))
			for _, tlsHost := range tlsHosts {
				hosts = append(hosts, tlsHost)
			}
			entry["hosts"] = hosts
		}
		if secretName != "" {
			entry["secretName"] = secretName
		}
		spec["tls"] = []any{entry}
	}
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "networking.k8s.io/v1",
		"kind":       "Ingress",
		"metadata": map[string]any{
			"name":      name,
			"namespace": namespace,
		},
		"spec": spec,
	}}
}

func ingressPath(serviceName, portName string, portNumber int64, path string) map[string]any {
	port := map[string]any{}
	if portName != "" {
		port["name"] = portName
	}
	if portNumber > 0 {
		port["number"] = portNumber
	}
	return map[string]any{
		"path":     path,
		"pathType": "Prefix",
		"backend": map[string]any{
			"service": map[string]any{
				"name": serviceName,
				"port": port,
			},
		},
	}
}

func serviceObject(
	name, namespace string,
	selector map[string]any,
	serviceType, clusterIP string,
	ports []any,
) unstructured.Unstructured {
	spec := map[string]any{
		"type":  serviceType,
		"ports": ports,
	}
	if selector != nil {
		spec["selector"] = selector
	}
	if clusterIP != "" {
		spec["clusterIP"] = clusterIP
	}
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Service",
		"metadata": map[string]any{
			"name":      name,
			"namespace": namespace,
		},
		"spec": spec,
	}}
}

func domainWorkloadFixture(
	kind, name, namespace string,
	desired, ready, updated, unavailable int32,
	labels map[string]any,
	image string,
) unstructured.Unstructured {
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       kind,
		"metadata": map[string]any{
			"name":              name,
			"namespace":         namespace,
			"creationTimestamp": time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
		},
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{"labels": labels},
				"spec": map[string]any{
					"containers": []any{map[string]any{"name": "app", "image": image}},
				},
			},
		},
		"status": map[string]any{
			"replicas":            int64(desired),
			"readyReplicas":       int64(ready),
			"updatedReplicas":     int64(updated),
			"unavailableReplicas": int64(unavailable),
		},
	}}
}
