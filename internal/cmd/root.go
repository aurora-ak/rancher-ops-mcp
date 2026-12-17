package cmd

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/futuretea/rancher-mcp-server/pkg/core/config"
	"github.com/futuretea/rancher-mcp-server/pkg/core/logging"
	"github.com/futuretea/rancher-mcp-server/pkg/core/version"
	internalhttp "github.com/futuretea/rancher-mcp-server/pkg/server/http"
	"github.com/futuretea/rancher-mcp-server/pkg/server/mcp"
	urlutil "github.com/futuretea/rancher-mcp-server/pkg/util/url"
)

// IOStreams represents standard input, output, and error streams
type IOStreams struct {
	In     io.Reader
	Out    io.Writer
	ErrOut io.Writer
}

// bindFlags binds command-line flags to viper configuration keys
func bindFlags(cmd *cobra.Command) error {
	rootCmd := cmd.Root()
	flags := rootCmd.Flags()

	// Map of viper config key to flag name
	flagBindings := map[string]string{
		// Server configuration
		"port":         "port",
		"listen":       "listen",
		"sse_base_url": "sse-base-url",
		"log_level":    "log-level",
		// Rancher configuration
		"rancher_server_url":                     "rancher-server-url",
		"rancher_token":                          "rancher-token",
		"rancher_access_key":                     "rancher-access-key",
		"rancher_secret_key":                     "rancher-secret-key",
		"rancher_ca_file":                        "rancher-ca-file",
		"rancher_tls_insecure":                   "rancher-tls-insecure",
		"rancher_request_timeout":                "rancher-request-timeout",
		"rancher_request_token_auth":             "rancher-request-token-auth",
		"rancher_oauth_token_auth":               "rancher-oauth-token-auth",
		"rancher_oauth_authorization_server_url": "rancher-oauth-authorization-server-url",
		"rancher_oauth_jwks_url":                 "rancher-oauth-jwks-url",
		"rancher_oauth_resource_url":             "rancher-oauth-resource-url",
		"kubeconfig_paths":                       "kubeconfig-paths",
		// Security configuration
		"read_only":           "read-only",
		"disable_destructive": "disable-destructive",
		"show_sensitive_data": "show-sensitive-data",
		// Container operation configuration
		"enable_container_exec":          "enable-container-exec",
		"enable_container_file_upload":   "enable-container-file-upload",
		"enable_container_file_download": "enable-container-file-download",
		"max_file_size":                  "max-file-size",
		// Output configuration
		"list_output":    "list-output",
		"output_filters": "output-filters",
		// Toolset configuration
		"toolsets":       "toolsets",
		"enabled_tools":  "enabled-tools",
		"disabled_tools": "disabled-tools",
		// Ops configuration
		"multi_cluster.max_concurrency":     "ops-max-concurrency",
		"multi_cluster.per_cluster_timeout": "ops-per-cluster-timeout",
		"multi_cluster.fanout_timeout":      "ops-fanout-timeout",
		"multi_cluster.cluster_cache_ttl":   "ops-cluster-cache-ttl",
		"policy.allowed_clusters":           "ops-allowed-clusters",
		"policy.denied_clusters":            "ops-denied-clusters",
		"policy.plan_ttl":                   "ops-plan-ttl",
		"audit.enabled":                     "audit-enabled",
		"audit.path":                        "audit-path",
	}

	for key, flag := range flagBindings {
		pflag := flags.Lookup(flag)
		if pflag == nil {
			return fmt.Errorf("flag %q for config key %q is not defined", flag, key)
		}
		if err := viper.BindPFlag(key, pflag); err != nil {
			return fmt.Errorf("bind flag %s to config key %s: %w", flag, key, err)
		}
	}

	// Carry the actual flag so configuration loading can distinguish an
	// explicit CLI value from Viper's file and automatic environment sources.
	if allowed := flags.Lookup("allowed-namespaces"); allowed != nil {
		viper.Set("allowed_namespaces_json", allowed)
	}
	return nil
}

// NewMCPServer creates a new cobra command for the Rancher MCP Server
func NewMCPServer(streams IOStreams) *cobra.Command {
	var cfgFile string

	cmd := &cobra.Command{
		Use:   "rancher-ops-mcp",
		Short: "Rancher Ops MCP Server - safe multi-cluster operations through the Model Context Protocol",
		Long: `Rancher Ops MCP Server is a Model Context Protocol (MCP) server for safe,
auditable Rancher multi-cluster operations.

This server can run in stdio mode for integration with MCP clients or in HTTP mode
for network access.`,
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return bindFlags(cmd)
		},
		RunE: func(_ *cobra.Command, _ []string) error {
			return runServer(cfgFile, streams)
		},
	}

	// Set output streams for the command
	cmd.SetOut(streams.Out)
	cmd.SetErr(streams.ErrOut)

	// Add configuration file flag
	cmd.PersistentFlags().StringVar(&cfgFile, "config", "", "config file path (supports YAML)")

	// Server configuration flags
	cmd.Flags().String("listen", config.DefaultListen, "Host or IP address to listen on in HTTP/SSE mode")
	cmd.Flags().Int("port", 0, "Port to listen on for HTTP/SSE mode (0 for stdio mode)")
	cmd.Flags().String("sse-base-url", "", "SSE public base URL to use when sending the endpoint message (e.g. https://example.com)")
	cmd.Flags().Int("log-level", 5, "Log level (0-9)")

	// Rancher configuration flags
	cmd.Flags().String("rancher-server-url", "", "Rancher server URL")
	cmd.Flags().String("rancher-token", "", "Rancher bearer token")
	cmd.Flags().String("rancher-access-key", "", "Rancher access key")
	cmd.Flags().String("rancher-secret-key", "", "Rancher secret key")
	cmd.Flags().String("rancher-ca-file", "", "PEM CA bundle used for the Rancher ops API client")
	cmd.Flags().Bool("rancher-tls-insecure", false, "Rancher server tls insecure")
	cmd.Flags().Duration("rancher-request-timeout", 10*time.Second, "Timeout for one Rancher ops API request")
	cmd.Flags().Bool("rancher-request-token-auth", false, "Use the Authorization Bearer token from each HTTP/SSE request to access Rancher")
	cmd.Flags().Bool("rancher-oauth-token-auth", false, "Validate a Rancher OAuth Bearer token on each Streamable HTTP request")
	cmd.Flags().String("rancher-oauth-authorization-server-url", "", "Rancher OAuth authorization server URL")
	cmd.Flags().String("rancher-oauth-jwks-url", "", "Rancher OAuth JWKS URL")
	cmd.Flags().String("rancher-oauth-resource-url", "", "Public root URL for Rancher OAuth metadata")
	cmd.Flags().StringSlice("kubeconfig-paths", []string{}, "Explicit kubeconfig paths for direct Kubernetes cluster access")

	// Security configuration flags
	cmd.Flags().Bool("read-only", true, "Run in read-only mode")
	cmd.Flags().Bool("disable-destructive", true, "Disable destructive operations")
	cmd.Flags().Bool("show-sensitive-data", false, "Allow showing sensitive data (e.g., Secret values)")
	cmd.Flags().Bool("enable-container-exec", false, "Enable pod command execution tool (disabled by default; requires read-only=false)")
	cmd.Flags().Bool("enable-container-file-upload", false, "Enable container file upload tool")
	cmd.Flags().Bool("enable-container-file-download", false, "Enable container file download tool")
	cmd.Flags().String("max-file-size", "10Mi", "Maximum file size for container file operations (Kubernetes quantity format)")

	// Output configuration flags
	cmd.Flags().String("list-output", "json", "Output format for list operations (json, table, yaml)")
	cmd.Flags().StringSlice("output-filters", []string{"metadata.managedFields"}, "Fields to filter from output (e.g., metadata.managedFields)")

	// Toolset configuration flags
	cmd.Flags().StringSlice("toolsets", []string{"kubernetes", "rancher", "ops"}, "Comma-separated list of toolsets to enable")
	cmd.Flags().StringSlice("enabled-tools", []string{}, "Comma-separated list of tools to enable")
	cmd.Flags().StringSlice("disabled-tools", []string{}, "Comma-separated list of tools to disable")
	cmd.Flags().String("allowed-namespaces", "", "JSON object mapping cluster id to allowed namespace names; replaces the file and environment value")

	// Cross-cluster ops configuration flags
	cmd.Flags().Int("ops-max-concurrency", 8, "Maximum concurrent cluster requests for ops fan-out (1-32)")
	cmd.Flags().Duration("ops-per-cluster-timeout", 5*time.Second, "Timeout for one cluster inside an ops fan-out")
	cmd.Flags().Duration("ops-fanout-timeout", 12*time.Second, "Total timeout for one ops fan-out")
	cmd.Flags().Duration("ops-cluster-cache-ttl", 30*time.Second, "Cluster catalog cache TTL for ops tools")
	cmd.Flags().StringSlice("ops-allowed-clusters", []string{}, "Cluster IDs allowed for ops tools; empty allows all non-denied clusters")
	cmd.Flags().StringSlice("ops-denied-clusters", []string{}, "Cluster IDs denied for ops tools; denied rules win")
	cmd.Flags().Duration("ops-plan-ttl", 10*time.Minute, "Lifetime of in-memory ops change plans")
	cmd.Flags().Bool("audit-enabled", true, "Enable append-only JSONL audit logging")
	cmd.Flags().String("audit-path", "logs/audit.jsonl", "Audit JSONL output path")

	// Add version command
	cmd.AddCommand(newVersionCommand(streams))
	cmd.AddCommand(newHealthcheckCommand(streams))

	return cmd
}

// runServer runs the MCP server with the given configuration
func runServer(cfgFile string, streams IOStreams) error {
	// Load configuration from file, environment variables, and command-line flags
	cfg, err := config.LoadConfig(cfgFile)
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	// stdio mode cannot use per-request token auth because there is no HTTP request context
	if err := validateRequestTokenAuthMode(cfg); err != nil {
		return err
	}

	// Initialize logging early with configuration
	if cfg.Port == 0 {
		// Enable stdio mode - keep warnings and errors on stderr, stdout stays
		// reserved for the MCP protocol
		logging.SetStdioMode(true, streams.ErrOut)
	} else {
		// HTTP/SSE mode - initialize normal logging
		logging.Initialize(cfg.LogLevel, streams.ErrOut)
	}
	warnKubeconfigHTTPExposure(cfg)

	// Create MCP server configuration
	mcpConfig := mcp.Configuration{
		StaticConfig: cfg,
	}

	// Create MCP server
	server, err := mcp.NewServer(mcpConfig)
	if err != nil {
		return fmt.Errorf("failed to create MCP server: %w", err)
	}
	defer server.Close()

	// Start server based on port configuration
	if cfg.Port == 0 {
		// Stdio mode - Info logs are suppressed, so print the startup summary directly
		_, _ = fmt.Fprintf(streams.ErrOut, "Starting Rancher Ops MCP Server in stdio mode\n")
		_, _ = fmt.Fprintf(streams.ErrOut, "Enabled tools: %v\n", server.GetEnabledTools())
		return server.ServeStdio()
	}

	// HTTP/SSE mode - use logging
	logging.Info("Starting Rancher Ops MCP Server in HTTP/SSE mode on port %d", cfg.Port)
	logging.Info("Enabled tools: %v", server.GetEnabledTools())
	if cfg.SSEBaseURL != "" {
		logging.Info("SSE Base URL: %s", urlutil.RedactCredentials(cfg.SSEBaseURL))
	}

	ctx := context.Background()
	return internalhttp.Serve(ctx, server, cfg)
}

// validateRequestTokenAuthMode rejects the unsupported combination of stdio mode
// and per-request Rancher token authentication.
func validateRequestTokenAuthMode(cfg *config.StaticConfig) error {
	if cfg.Port != 0 {
		return nil
	}
	if cfg.RancherRequestTokenAuth {
		return fmt.Errorf("rancher_request_token_auth is not supported in stdio mode")
	}
	if cfg.RancherOAuthTokenAuth {
		return fmt.Errorf("rancher_oauth_token_auth is not supported in stdio mode")
	}
	return nil
}

func warnKubeconfigHTTPExposure(cfg *config.StaticConfig) {
	if cfg.HasKubeconfigConfig() && cfg.Port > 0 {
		logging.Warn("kubeconfig paths are configured for unauthenticated HTTP/SSE mode; network-reachable callers can use the server's kubeconfig credentials")
	}
}

// newVersionCommand creates the version command
func newVersionCommand(streams IOStreams) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print version information",
		Run: func(_ *cobra.Command, _ []string) {
			_, _ = fmt.Fprintf(streams.Out, "%s\n", version.GetVersionInfo())
		},
	}

	// Set output streams for the command
	cmd.SetOut(streams.Out)
	cmd.SetErr(streams.ErrOut)

	return cmd
}

func newHealthcheckCommand(streams IOStreams) *cobra.Command {
	var url string
	var timeout time.Duration

	cmd := &cobra.Command{
		Use:           "healthcheck",
		Short:         "Probe the local HTTP health endpoint",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				return fmt.Errorf("build healthcheck request: %w", err)
			}
			client := &http.Client{Timeout: timeout}
			response, err := client.Do(request)
			if err != nil {
				return fmt.Errorf("healthcheck request failed: %w", err)
			}
			defer func() { _ = response.Body.Close() }()
			_, _ = io.Copy(io.Discard, response.Body)
			if response.StatusCode != http.StatusOK {
				return fmt.Errorf("healthcheck returned HTTP %d", response.StatusCode)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&url, "url", "http://127.0.0.1:8080/healthz", "Health endpoint URL")
	cmd.Flags().DurationVar(&timeout, "timeout", 3*time.Second, "Healthcheck timeout")
	cmd.SetOut(streams.Out)
	cmd.SetErr(streams.ErrOut)
	return cmd
}
