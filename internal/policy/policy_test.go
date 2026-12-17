package policy

import "testing"

func TestAuthorize_DefaultReadOnly(t *testing.T) {
	t.Parallel()
	engine := New(Config{ReadOnly: true, DisableDestructive: true})
	tests := []struct {
		name    string
		level   Level
		allowed bool
	}{
		{name: "read", level: LevelRead, allowed: true},
		{name: "plan", level: LevelPlan, allowed: true},
		{name: "write", level: LevelWrite, allowed: false},
		{name: "destructive", level: LevelDestructive, allowed: false},
		{name: "exec", level: LevelExec, allowed: false},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			decision := engine.Authorize(test.level, "c-abc12", "default")
			if decision.Allowed != test.allowed {
				t.Fatalf("decision = %#v, want allowed=%v", decision, test.allowed)
			}
		})
	}
}

func TestAuthorize_ClusterAndNamespaceRules(t *testing.T) {
	t.Parallel()
	engine := New(Config{
		AllowedClusters:   []string{"c-a", "c-b"},
		DeniedClusters:    []string{"c-b"},
		AllowedNamespaces: map[string][]string{"c-a": {"aiart-release"}},
	})
	tests := []struct {
		name      string
		clusterID string
		namespace string
		allowed   bool
	}{
		{name: "allowed", clusterID: "c-a", namespace: "aiart-release", allowed: true},
		{name: "denied wins", clusterID: "c-b", namespace: "aiart-release", allowed: false},
		{name: "outside cluster allowlist", clusterID: "c-c", namespace: "aiart-release", allowed: false},
		{name: "outside namespace allowlist", clusterID: "c-a", namespace: "default", allowed: false},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			decision := engine.AuthorizeRead(test.clusterID, test.namespace)
			if decision.Allowed != test.allowed {
				t.Fatalf("decision = %#v, want allowed=%v", decision, test.allowed)
			}
		})
	}
}

func TestAuthorize_WildcardAndWriteMode(t *testing.T) {
	t.Parallel()
	engine := New(Config{
		ReadOnly:           false,
		DisableDestructive: true,
		EnableExec:         false,
		AllowedClusters:    []string{"*"},
	})
	if !engine.AuthorizeWrite("c-abc12", "default").Allowed {
		t.Fatal("write should be allowed outside read-only mode")
	}
	if engine.AuthorizeDestructive("c-abc12", "default").Allowed {
		t.Fatal("destructive should remain disabled")
	}
	if engine.AuthorizeExec("c-abc12", "default").Allowed {
		t.Fatal("exec should require explicit enablement")
	}
}

func TestNamespaceRestriction_ReturnsDefensiveCopy(t *testing.T) {
	t.Parallel()
	engine := New(Config{
		AllowedNamespaces: map[string][]string{"c-a": {"aiart-release", "default"}},
	})
	namespaces, restricted := engine.NamespaceRestriction("c-a")
	if !restricted || len(namespaces) != 2 {
		t.Fatalf("NamespaceRestriction() = %v, %v", namespaces, restricted)
	}
	namespaces[0] = "mutated"
	again, _ := engine.NamespaceRestriction("c-a")
	if again[0] != "aiart-release" {
		t.Fatalf("engine allowlist mutated: %v", again)
	}
	if _, restricted := engine.NamespaceRestriction("c-b"); restricted {
		t.Fatal("cluster without allowlist must be unrestricted")
	}
	var nilEngine *Engine
	if _, restricted := nilEngine.NamespaceRestriction("c-a"); restricted {
		t.Fatal("nil engine must not report a restriction")
	}
}
