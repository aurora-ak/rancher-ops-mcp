// Package policy applies capability, cluster, and namespace authorization
// rules before an operation reaches a Rancher or Kubernetes API client.
package policy

import (
	"fmt"
	"slices"
	"strings"
)

// Level is the risk classification of an operation.
type Level string

const (
	LevelRead        Level = "read"
	LevelPlan        Level = "plan"
	LevelWrite       Level = "write"
	LevelDestructive Level = "destructive"
	LevelExec        Level = "exec"
)

// Config controls the policy engine. Read-only mode is the safe default.
type Config struct {
	ReadOnly           bool
	DisableDestructive bool
	EnableExec         bool
	AllowedClusters    []string
	DeniedClusters     []string
	AllowedNamespaces  map[string][]string
}

// Decision is the result of a policy evaluation.
type Decision struct {
	Allowed bool
	Reason  string
}

// Engine evaluates authorization decisions without performing I/O.
type Engine struct {
	readOnly           bool
	disableDestructive bool
	enableExec         bool
	allowedClusters    []string
	deniedClusters     []string
	allowedNamespaces  map[string][]string
}

// New creates an immutable policy engine.
func New(cfg Config) *Engine {
	engine := &Engine{
		readOnly:           cfg.ReadOnly,
		disableDestructive: cfg.DisableDestructive,
		enableExec:         cfg.EnableExec,
		allowedClusters:    slices.Clone(cfg.AllowedClusters),
		deniedClusters:     slices.Clone(cfg.DeniedClusters),
		allowedNamespaces:  make(map[string][]string, len(cfg.AllowedNamespaces)),
	}
	for clusterID, namespaces := range cfg.AllowedNamespaces {
		engine.allowedNamespaces[clusterID] = slices.Clone(namespaces)
	}
	return engine
}

// Authorize evaluates an operation for a cluster and optional namespace.
func (e *Engine) Authorize(level Level, clusterID, namespace string) Decision {
	if e == nil {
		return Decision{Allowed: false, Reason: "policy engine is not configured"}
	}
	if decision := e.authorizeLevel(level); !decision.Allowed {
		return decision
	}
	if decision := e.authorizeCluster(clusterID); !decision.Allowed {
		return decision
	}
	return e.authorizeNamespace(clusterID, namespace)
}

// AuthorizeRead authorizes a read operation.
func (e *Engine) AuthorizeRead(clusterID, namespace string) Decision {
	return e.Authorize(LevelRead, clusterID, namespace)
}

// AuthorizePlan authorizes a non-executing change-plan operation.
func (e *Engine) AuthorizePlan(clusterID, namespace string) Decision {
	return e.Authorize(LevelPlan, clusterID, namespace)
}

// AuthorizeWrite authorizes a mutating operation.
func (e *Engine) AuthorizeWrite(clusterID, namespace string) Decision {
	return e.Authorize(LevelWrite, clusterID, namespace)
}

// AuthorizeDestructive authorizes a destructive operation.
func (e *Engine) AuthorizeDestructive(clusterID, namespace string) Decision {
	return e.Authorize(LevelDestructive, clusterID, namespace)
}

// AuthorizeExec authorizes command execution in a container.
func (e *Engine) AuthorizeExec(clusterID, namespace string) Decision {
	return e.Authorize(LevelExec, clusterID, namespace)
}

// NamespaceRestriction returns the configured namespace allowlist for one
// cluster. restricted is false when the cluster has no namespace allowlist.
func (e *Engine) NamespaceRestriction(clusterID string) (namespaces []string, restricted bool) {
	if e == nil {
		return nil, false
	}
	names := e.allowedNamespaces[clusterID]
	if len(names) == 0 {
		return nil, false
	}
	return slices.Clone(names), true
}

func (e *Engine) authorizeLevel(level Level) Decision {
	switch level {
	case LevelRead, LevelPlan:
		return Decision{Allowed: true}
	case LevelWrite:
		if e.readOnly {
			return Decision{Allowed: false, Reason: "server is running in read-only mode"}
		}
		return Decision{Allowed: true}
	case LevelDestructive:
		if e.readOnly {
			return Decision{Allowed: false, Reason: "server is running in read-only mode"}
		}
		if e.disableDestructive {
			return Decision{Allowed: false, Reason: "destructive operations are disabled"}
		}
		return Decision{Allowed: true}
	case LevelExec:
		if e.readOnly {
			return Decision{Allowed: false, Reason: "server is running in read-only mode"}
		}
		if !e.enableExec {
			return Decision{Allowed: false, Reason: "container exec is disabled"}
		}
		return Decision{Allowed: true}
	default:
		return Decision{Allowed: false, Reason: fmt.Sprintf("unknown policy level %q", level)}
	}
}

func (e *Engine) authorizeCluster(clusterID string) Decision {
	if clusterID == "" {
		return Decision{Allowed: false, Reason: "cluster ID is required"}
	}
	if matchesAnyClusterRule(clusterID, e.deniedClusters) {
		return Decision{Allowed: false, Reason: "cluster is denied by policy"}
	}
	if len(e.allowedClusters) > 0 && !matchesAnyClusterRule(clusterID, e.allowedClusters) {
		return Decision{Allowed: false, Reason: "cluster is outside the allowed cluster list"}
	}
	return Decision{Allowed: true}
}

func (e *Engine) authorizeNamespace(clusterID, namespace string) Decision {
	if namespace == "" {
		return Decision{Allowed: true}
	}
	namespaces, restricted := e.allowedNamespaces[clusterID]
	if !restricted || len(namespaces) == 0 {
		return Decision{Allowed: true}
	}
	if slices.Contains(namespaces, namespace) {
		return Decision{Allowed: true}
	}
	return Decision{Allowed: false, Reason: "namespace is outside the allowed namespace list"}
}

func matchesAnyClusterRule(clusterID string, rules []string) bool {
	for _, rule := range rules {
		rule = strings.TrimSpace(rule)
		if rule == "*" || rule == clusterID {
			return true
		}
	}
	return false
}
