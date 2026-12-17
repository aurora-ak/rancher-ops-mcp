// Package config manages the static configuration for the Rancher MCP Server,
// supporting CLI flags, environment variables, and config files.
package config

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/futuretea/rancher-mcp-server/pkg/client/steve"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

// DefaultListen limits HTTP/SSE access to the local machine.
const DefaultListen = "127.0.0.1"

// StaticConfig represents the static configuration for the Rancher MCP Server
type StaticConfig struct {
	// Server configuration
	Listen string `mapstructure:"listen"`
	Port   int    `mapstructure:"port"`

	SSEBaseURL string `mapstructure:"sse_base_url"`

	// Logging configuration
	LogLevel int `mapstructure:"log_level"`

	// Rancher configuration
	RancherServerURL                   string        `mapstructure:"rancher_server_url"`
	RancherToken                       string        `mapstructure:"rancher_token"`
	RancherAccessKey                   string        `mapstructure:"rancher_access_key"`
	RancherSecretKey                   string        `mapstructure:"rancher_secret_key"`
	RancherCAFile                      string        `mapstructure:"rancher_ca_file"`
	RancherTLSInsecure                 bool          `mapstructure:"rancher_tls_insecure"`
	RancherRequestTimeout              time.Duration `mapstructure:"rancher_request_timeout"`
	RancherRequestTokenAuth            bool          `mapstructure:"rancher_request_token_auth"`
	RancherOAuthTokenAuth              bool          `mapstructure:"rancher_oauth_token_auth"`
	RancherOAuthAuthorizationServerURL string        `mapstructure:"rancher_oauth_authorization_server_url"`
	RancherOAuthJWKSURL                string        `mapstructure:"rancher_oauth_jwks_url"`
	RancherOAuthResourceURL            string        `mapstructure:"rancher_oauth_resource_url"`
	KubeconfigPaths                    []string      `mapstructure:"kubeconfig_paths"`

	// Security configuration
	ReadOnly           bool `mapstructure:"read_only"`
	DisableDestructive bool `mapstructure:"disable_destructive"`
	ShowSensitiveData  bool `mapstructure:"show_sensitive_data"`

	// Container file operation configuration
	EnableContainerFileUpload   bool   `mapstructure:"enable_container_file_upload"`
	EnableContainerFileDownload bool   `mapstructure:"enable_container_file_download"`
	EnableContainerExec         bool   `mapstructure:"enable_container_exec"`
	MaxFileSize                 string `mapstructure:"max_file_size"`

	// Output configuration
	ListOutput    string   `mapstructure:"list_output"`
	OutputFilters []string `mapstructure:"output_filters"`

	// Toolset configuration
	Toolsets      []string `mapstructure:"toolsets"`
	EnabledTools  []string `mapstructure:"enabled_tools"`
	DisabledTools []string `mapstructure:"disabled_tools"`

	// AllowedNamespaces maps a cluster id to namespace names.
	// A missing field, an empty object, a missing cluster key, and an empty
	// array leave that scope unrestricted. CLI and environment values are JSON
	// objects and replace this map as a whole.
	AllowedNamespaces map[string][]string `mapstructure:"allowed_namespaces"`

	// Cross-cluster ops configuration.
	MultiCluster MultiClusterConfig `mapstructure:"multi_cluster"`
	Policy       PolicyConfig       `mapstructure:"policy"`
	Audit        AuditConfig        `mapstructure:"audit"`
}

// MultiClusterConfig controls bounded fan-out and the cluster catalog cache.
type MultiClusterConfig struct {
	MaxConcurrency    int           `mapstructure:"max_concurrency"`
	PerClusterTimeout time.Duration `mapstructure:"per_cluster_timeout"`
	FanoutTimeout     time.Duration `mapstructure:"fanout_timeout"`
	ClusterCacheTTL   time.Duration `mapstructure:"cluster_cache_ttl"`
}

// PolicyConfig controls ops cluster and namespace allowlists.
type PolicyConfig struct {
	AllowedClusters   []string            `mapstructure:"allowed_clusters"`
	DeniedClusters    []string            `mapstructure:"denied_clusters"`
	AllowedNamespaces map[string][]string `mapstructure:"allowed_namespaces"`
	PlanTTL           time.Duration       `mapstructure:"plan_ttl"`
}

// AuditConfig controls append-only JSONL audit records.
type AuditConfig struct {
	Enabled bool   `mapstructure:"enabled"`
	Path    string `mapstructure:"path"`
}

// Validate validates the configuration
func (c *StaticConfig) Validate() error {
	c.applyOpsDefaults()
	// Validate port
	if c.Port < 0 || c.Port > 65535 {
		return fmt.Errorf("port must be between 0 and 65535, got %d", c.Port)
	}

	// Validate log level
	if c.LogLevel < 0 || c.LogLevel > 9 {
		return fmt.Errorf("log_level must be between 0 and 9, got %d", c.LogLevel)
	}

	// Validate list output
	switch strings.ToLower(c.ListOutput) {
	case "table", "yaml", "json":
		// valid
	default:
		return fmt.Errorf("list_output must be one of: table, yaml, json, got %s", c.ListOutput)
	}

	if err := c.validateKubeconfigAuthModeExclusion(); err != nil {
		return err
	}
	if err := c.validateAllowedNamespaces(); err != nil {
		return err
	}
	if err := c.validateOpsConfiguration(); err != nil {
		return err
	}

	return c.validateRancherConfiguration()
}

func (c *StaticConfig) applyOpsDefaults() {
	if c.RancherRequestTimeout == 0 {
		c.RancherRequestTimeout = 10 * time.Second
	}
	if c.MultiCluster.MaxConcurrency == 0 {
		c.MultiCluster.MaxConcurrency = 8
	}
	if c.MultiCluster.PerClusterTimeout == 0 {
		c.MultiCluster.PerClusterTimeout = 5 * time.Second
	}
	if c.MultiCluster.FanoutTimeout == 0 {
		c.MultiCluster.FanoutTimeout = 12 * time.Second
	}
	if c.MultiCluster.ClusterCacheTTL == 0 {
		c.MultiCluster.ClusterCacheTTL = 30 * time.Second
	}
	if c.Policy.PlanTTL == 0 {
		c.Policy.PlanTTL = 10 * time.Minute
	}
}

func (c *StaticConfig) validateAllowedNamespaces() error {
	if err := validateNamespaceMap("allowed_namespaces", c.AllowedNamespaces); err != nil {
		return err
	}
	return validateNamespaceMap("policy.allowed_namespaces", c.Policy.AllowedNamespaces)
}

func validateNamespaceMap(fieldName string, allowed map[string][]string) error {
	canonicalClusters := make(map[string]string, len(allowed))
	for cluster, names := range allowed {
		canonicalCluster := steve.CanonicalClusterReference(cluster)
		if existing, ok := canonicalClusters[canonicalCluster]; ok {
			return fmt.Errorf("%s contains equivalent cluster keys %q and %q", fieldName, existing, cluster)
		}
		canonicalClusters[canonicalCluster] = cluster

		seen := make(map[string]struct{}, len(names))
		for _, name := range names {
			if strings.TrimSpace(name) == "" {
				return fmt.Errorf("%s[%s] contains a whitespace-only namespace name", fieldName, cluster)
			}
			if _, ok := seen[name]; ok {
				return fmt.Errorf("%s[%s] contains duplicate namespace %q", fieldName, cluster, name)
			}
			seen[name] = struct{}{}
		}
	}
	return nil
}

func (c *StaticConfig) validateOpsConfiguration() error {
	if c.MultiCluster.MaxConcurrency < 1 || c.MultiCluster.MaxConcurrency > 32 {
		return fmt.Errorf("multi_cluster.max_concurrency must be between 1 and 32, got %d", c.MultiCluster.MaxConcurrency)
	}
	if c.MultiCluster.PerClusterTimeout <= 0 || c.MultiCluster.PerClusterTimeout > 2*time.Minute {
		return fmt.Errorf("multi_cluster.per_cluster_timeout must be greater than zero and at most 2m")
	}
	if c.MultiCluster.FanoutTimeout <= 0 || c.MultiCluster.FanoutTimeout > 2*time.Minute {
		return fmt.Errorf("multi_cluster.fanout_timeout must be greater than zero and at most 2m")
	}
	if c.MultiCluster.ClusterCacheTTL < 0 || c.MultiCluster.ClusterCacheTTL > 10*time.Minute {
		return fmt.Errorf("multi_cluster.cluster_cache_ttl must be between 0 and 10m")
	}
	if c.RancherRequestTimeout <= 0 || c.RancherRequestTimeout > 2*time.Minute {
		return fmt.Errorf("rancher_request_timeout must be greater than zero and at most 2m")
	}
	if c.Policy.PlanTTL < time.Minute || c.Policy.PlanTTL > time.Hour {
		return fmt.Errorf("policy.plan_ttl must be between 1m and 1h")
	}
	for _, clusterID := range append(append([]string(nil), c.Policy.AllowedClusters...), c.Policy.DeniedClusters...) {
		if clusterID == "*" {
			continue
		}
		if clusterID == "" || strings.ContainsAny(clusterID, "/?#\\") {
			return fmt.Errorf("policy cluster rule %q must be a literal cluster ID or *", clusterID)
		}
	}
	if c.Audit.Enabled && strings.TrimSpace(c.Audit.Path) == "" {
		return fmt.Errorf("audit.path is required when audit.enabled is true")
	}
	if c.RancherCAFile != "" {
		if c.RancherTLSInsecure {
			return fmt.Errorf("rancher_ca_file cannot be combined with rancher_tls_insecure")
		}
		if _, err := os.Stat(c.RancherCAFile); err != nil {
			return fmt.Errorf("rancher_ca_file cannot be read: %w", err)
		}
	}
	return nil
}

func (c *StaticConfig) validateKubeconfigAuthModeExclusion() error {
	if !c.HasKubeconfigConfig() {
		return nil
	}
	if c.RancherRequestTokenAuth {
		return fmt.Errorf("kubeconfig_paths cannot be combined with rancher_request_token_auth")
	}
	if c.RancherOAuthTokenAuth {
		return fmt.Errorf("kubeconfig_paths cannot be combined with rancher_oauth_token_auth")
	}
	return nil
}

func (c *StaticConfig) validateRancherConfiguration() error {
	if err := c.validateRancherServerURL(); err != nil {
		return err
	}

	switch {
	case c.RancherOAuthTokenAuth:
		return c.validateOAuthTokenAuth()
	case c.RancherRequestTokenAuth:
		return c.validateRequestTokenAuth()
	default:
		return c.validateStaticRancherAuth()
	}
}

func (c *StaticConfig) validateRancherServerURL() error {
	if c.RancherServerURL != "" && !strings.HasPrefix(c.RancherServerURL, "http://") && !strings.HasPrefix(c.RancherServerURL, "https://") {
		return fmt.Errorf("rancher_server_url must start with http:// or https://, got %s", c.RancherServerURL)
	}
	return nil
}

func (c *StaticConfig) validateOAuthTokenAuth() error {
	if c.RancherServerURL == "" {
		return fmt.Errorf("rancher_server_url is required when rancher_oauth_token_auth is enabled")
	}
	if c.RancherRequestTokenAuth {
		return fmt.Errorf("rancher_oauth_token_auth cannot be combined with rancher_request_token_auth")
	}
	if c.hasStaticCredentials() {
		return fmt.Errorf("rancher_oauth_token_auth cannot be combined with rancher_token, rancher_access_key, or rancher_secret_key")
	}
	for _, field := range []struct {
		name  string
		value string
	}{
		{"rancher_oauth_authorization_server_url", c.RancherOAuthAuthorizationServerURL},
		{"rancher_oauth_jwks_url", c.RancherOAuthJWKSURL},
		{"rancher_oauth_resource_url", c.RancherOAuthResourceURL},
	} {
		if field.value == "" {
			return fmt.Errorf("%s is required when rancher_oauth_token_auth is enabled", field.name)
		}
	}
	return nil
}

func (c *StaticConfig) validateRequestTokenAuth() error {
	if c.RancherServerURL == "" {
		return fmt.Errorf("rancher_server_url is required when rancher_request_token_auth is enabled")
	}

	if c.hasStaticCredentials() {
		return fmt.Errorf("rancher_request_token_auth cannot be combined with rancher_token, rancher_access_key, or rancher_secret_key")
	}
	return nil
}

func (c *StaticConfig) validateStaticRancherAuth() error {
	if c.RancherServerURL == "" {
		return nil
	}
	if !c.hasTokenAuth() && !c.hasKeyAuth() {
		return fmt.Errorf("rancher authentication required: either rancher_token or both rancher_access_key and rancher_secret_key must be provided")
	}

	if c.hasTokenAuth() && c.hasKeyAuth() {
		return fmt.Errorf("cannot use both rancher_token and rancher_access_key/rancher_secret_key authentication methods")
	}
	return nil
}

// hasTokenAuth reports whether token-based authentication is configured.
func (c *StaticConfig) hasTokenAuth() bool {
	return c.RancherToken != ""
}

// hasKeyAuth reports whether access/secret key authentication is configured.
func (c *StaticConfig) hasKeyAuth() bool {
	return c.RancherAccessKey != "" && c.RancherSecretKey != ""
}

// hasStaticCredentials reports whether any static Rancher credential is set.
func (c *StaticConfig) hasStaticCredentials() bool {
	return c.RancherToken != "" || c.RancherAccessKey != "" || c.RancherSecretKey != ""
}

// LoadConfig loads configuration from file and environment variables using Viper
// Priority: command-line flags > environment variables > config file > defaults
func LoadConfig(configPath string) (*StaticConfig, error) {
	// Use the global viper instance to access bound command-line flags
	v := viper.GetViper()
	v.SetDefault("listen", DefaultListen)
	v.SetDefault("rancher_request_timeout", 10*time.Second)
	v.SetDefault("disable_destructive", true)
	v.SetDefault("multi_cluster.max_concurrency", 8)
	v.SetDefault("multi_cluster.per_cluster_timeout", 5*time.Second)
	v.SetDefault("multi_cluster.fanout_timeout", 12*time.Second)
	v.SetDefault("multi_cluster.cluster_cache_ttl", 30*time.Second)
	v.SetDefault("audit.enabled", true)
	v.SetDefault("audit.path", "logs/audit.jsonl")
	v.SetDefault("policy.plan_ttl", 10*time.Minute)

	// Set configuration file if provided
	if configPath != "" {
		v.SetConfigFile(configPath)
		v.SetConfigType("yaml")
		if err := v.ReadInConfig(); err != nil {
			return nil, fmt.Errorf("failed to read config file: %w", err)
		}
	}

	// Configure environment variable support
	// Environment variables use RANCHER_MCP_ prefix and replace - with _
	v.SetEnvPrefix("RANCHER_MCP")
	v.AllowEmptyEnv(true)
	v.SetEnvKeyReplacer(strings.NewReplacer("-", "_", ".", "_"))
	v.AutomaticEnv()
	if err := applyOpsEnvironmentAliases(v); err != nil {
		return nil, err
	}

	allowedNamespacesOverridden, err := applyAllowedNamespacesOverride(v)
	if err != nil {
		return nil, err
	}

	// Unmarshal configuration into struct
	config := &StaticConfig{}
	if err := v.Unmarshal(config); err != nil {
		return nil, fmt.Errorf("failed to unmarshal config: %w", err)
	}
	config.Listen = strings.TrimSpace(config.Listen)
	if config.Port > 0 && config.Listen == "" {
		return nil, fmt.Errorf("listen must be set when port is non-zero")
	}
	if configPath != "" && !allowedNamespacesOverridden {
		config.AllowedNamespaces, err = allowedNamespacesFromYAML(configPath)
		if err != nil {
			return nil, err
		}
	}

	// Validate configuration
	if err := config.Validate(); err != nil {
		return nil, err
	}

	return config, nil
}

func applyOpsEnvironmentAliases(v *viper.Viper) error {
	aliases := map[string][]string{
		"rancher_ca_file":                   {"RANCHER_MCP_RANCHER_CA_FILE", "RANCHER_OPS_CA_FILE"},
		"rancher_request_timeout":           {"RANCHER_MCP_RANCHER_REQUEST_TIMEOUT", "RANCHER_OPS_RANCHER_REQUEST_TIMEOUT"},
		"audit.path":                        {"RANCHER_MCP_AUDIT_PATH", "RANCHER_OPS_AUDIT_LOG"},
		"policy.allowed_clusters":           {"RANCHER_MCP_POLICY_ALLOWED_CLUSTERS", "RANCHER_OPS_ALLOWED_CLUSTERS"},
		"policy.denied_clusters":            {"RANCHER_MCP_POLICY_DENIED_CLUSTERS", "RANCHER_OPS_DENIED_CLUSTERS"},
		"policy.plan_ttl":                   {"RANCHER_MCP_POLICY_PLAN_TTL", "RANCHER_OPS_PLAN_TTL"},
		"multi_cluster.max_concurrency":     {"RANCHER_MCP_MULTI_CLUSTER_MAX_CONCURRENCY", "RANCHER_OPS_MAX_CLUSTER_CONCURRENCY"},
		"multi_cluster.per_cluster_timeout": {"RANCHER_MCP_MULTI_CLUSTER_PER_CLUSTER_TIMEOUT", "RANCHER_OPS_PER_CLUSTER_TIMEOUT"},
		"multi_cluster.fanout_timeout":      {"RANCHER_MCP_MULTI_CLUSTER_FANOUT_TIMEOUT", "RANCHER_OPS_FANOUT_TIMEOUT"},
		"multi_cluster.cluster_cache_ttl":   {"RANCHER_MCP_MULTI_CLUSTER_CLUSTER_CACHE_TTL", "RANCHER_OPS_CLUSTER_CACHE_TTL"},
	}
	for configKey, envNames := range aliases {
		bindArgs := append([]string{configKey}, envNames...)
		if err := v.BindEnv(bindArgs...); err != nil {
			return fmt.Errorf("bind environment for %s: %w", configKey, err)
		}
	}
	return nil
}

// allowedNamespacesFromYAML decodes this map outside Viper because cluster IDs
// are data, and kubeconfig context names are case-sensitive.
func allowedNamespacesFromYAML(configPath string) (map[string][]string, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}
	var config map[string]yaml.Node
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("failed to parse allowed_namespaces: %w", err)
	}
	var allowlistNode *yaml.Node
	for key, value := range config {
		// Match Viper's top-level keys without normalizing cluster IDs.
		if strings.ToLower(key) != "allowed_namespaces" {
			continue
		}
		if allowlistNode != nil {
			return nil, fmt.Errorf("allowed_namespaces contains duplicate case-insensitive configuration keys")
		}
		allowlistNode = &value
	}
	if allowlistNode == nil {
		return nil, nil
	}
	var allowed map[string][]string
	if err := allowlistNode.Decode(&allowed); err != nil {
		return nil, fmt.Errorf("failed to parse allowed_namespaces: %w", err)
	}
	return allowed, nil
}

// applyAllowedNamespacesOverride applies a CLI or environment JSON object and
// reports whether it replaced the file value.
// The CLI value replaces the environment value, which replaces the file object.
func applyAllowedNamespacesOverride(v *viper.Viper) (bool, error) {
	var raw string
	if flag, ok := v.Get("allowed_namespaces_json").(*pflag.Flag); ok && flag.Changed {
		raw = flag.Value.String()
	} else {
		var ok bool
		raw, ok = os.LookupEnv("RANCHER_MCP_ALLOWED_NAMESPACES")
		if !ok {
			return false, nil
		}
	}

	parsed, err := decodeAllowedNamespacesJSON(raw)
	if err != nil {
		return false, err
	}
	v.Set("allowed_namespaces", parsed)
	v.Set("policy.allowed_namespaces", parsed)
	return true, nil
}

func decodeAllowedNamespacesJSON(raw string) (map[string][]string, error) {
	if raw == "" {
		return nil, fmt.Errorf("allowed_namespaces JSON is empty")
	}
	var parsed map[string][]string
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, fmt.Errorf("allowed_namespaces: invalid JSON: %w", err)
	}
	if parsed == nil {
		return nil, fmt.Errorf("allowed_namespaces: invalid JSON: expected an object")
	}
	return parsed, nil
}

// HasRancherConfig returns true if Rancher configuration is present
func (c *StaticConfig) HasRancherConfig() bool {
	return c.RancherServerURL != "" && (c.hasTokenAuth() || c.hasKeyAuth())
}

// HasKubeconfigConfig reports whether explicitly configured kubeconfig paths are present.
func (c *StaticConfig) HasKubeconfigConfig() bool {
	return len(c.KubeconfigPaths) > 0
}

// EffectiveAllowedNamespaces returns the stricter unified allowlist used by
// both upstream Kubernetes tools and the ops toolset.
func (c *StaticConfig) EffectiveAllowedNamespaces() map[string][]string {
	if len(c.Policy.AllowedNamespaces) > 0 {
		result := make(map[string][]string, len(c.Policy.AllowedNamespaces))
		for clusterID, namespaces := range c.Policy.AllowedNamespaces {
			result[clusterID] = append([]string(nil), namespaces...)
		}
		return result
	}
	result := make(map[string][]string, len(c.AllowedNamespaces))
	for clusterID, namespaces := range c.AllowedNamespaces {
		result[clusterID] = append([]string(nil), namespaces...)
	}
	return result
}

// GetPortString returns the HTTP listen address, or an empty string for stdio.
func (c *StaticConfig) GetPortString() string {
	if c.Port == 0 {
		return ""
	}
	return net.JoinHostPort(cmp.Or(c.Listen, DefaultListen), strconv.Itoa(c.Port))
}
