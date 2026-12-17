// Package rancher provides the narrowly scoped Rancher management API client
// used by the ops toolset. It intentionally exposes only the read operations
// required by the first read-only milestone.
package rancher

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultRequestTimeout = 10 * time.Second
	defaultUserAgent      = "rancher-ops-mcp"
	defaultMaxRetries     = 2
	defaultRetryBaseDelay = 100 * time.Millisecond
	defaultRetryMaxDelay  = 2 * time.Second
	maxClusterBodyBytes   = 4 << 20
	maxNamespaceBodyBytes = 512 << 10
	maxErrorMessageBytes  = 512
)

// Config controls a Rancher management API client.
type Config struct {
	BaseURL            string
	Token              string
	AccessKey          string
	SecretKey          string
	CAFile             string
	InsecureSkipVerify bool
	RequestTimeout     time.Duration
	ClusterCacheTTL    time.Duration
	MaxRetries         int
	RetryBaseDelay     time.Duration
	RetryMaxDelay      time.Duration
	UserAgent          string
	HTTPClient         *http.Client
}

// Cluster is the stable cluster catalog shape used by the ops tools.
type Cluster struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	State    string `json:"state"`
	Version  string `json:"version,omitempty"`
	Provider string `json:"provider,omitempty"`
}

// Namespace is a Rancher-managed downstream namespace.
type Namespace struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	ClusterID string `json:"cluster_id"`
	ProjectID string `json:"project_id,omitempty"`
	State     string `json:"state,omitempty"`
}

// APIError reports a non-success response from Rancher without retaining the
// response body or credentials.
type APIError struct {
	StatusCode int
	Message    string
	Retryable  bool
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message == "" {
		return fmt.Sprintf("rancher API returned HTTP %d", e.StatusCode)
	}
	return fmt.Sprintf("rancher API returned HTTP %d: %s", e.StatusCode, e.Message)
}

// Client is safe for concurrent use. Cluster catalog caching is scoped to the
// client instance so request-scoped credentials never share cached data.
type Client struct {
	baseURL         *url.URL
	httpClient      *http.Client
	authorization   string
	userAgent       string
	clusterCacheTTL time.Duration
	maxRetries      int
	retryBaseDelay  time.Duration
	retryMaxDelay   time.Duration
	now             func() time.Time
	sleep           func(context.Context, time.Duration) error
	jitter          func(time.Duration) time.Duration

	cacheMu      sync.Mutex
	cache        []Cluster
	cacheExpires time.Time
	cacheValid   bool
}

// New constructs a validated Rancher API client.
func New(cfg Config) (*Client, error) {
	baseURL, err := url.Parse(cfg.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse rancher base URL: %w", err)
	}
	if baseURL.Scheme != "https" && baseURL.Scheme != "http" {
		return nil, errors.New("rancher base URL must use http or https")
	}
	if baseURL.Host == "" {
		return nil, errors.New("rancher base URL must include a host")
	}
	if baseURL.User != nil {
		return nil, errors.New("rancher base URL must not contain credentials")
	}

	authorization, err := authorizationHeader(cfg)
	if err != nil {
		return nil, err
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		transport, err := newTransport(cfg)
		if err != nil {
			return nil, err
		}
		requestTimeout := cfg.RequestTimeout
		if requestTimeout <= 0 {
			requestTimeout = defaultRequestTimeout
		}
		httpClient = &http.Client{
			Transport: transport,
			Timeout:   requestTimeout,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	userAgent := strings.TrimSpace(cfg.UserAgent)
	if userAgent == "" {
		userAgent = defaultUserAgent
	}
	maxRetries := cfg.MaxRetries
	if maxRetries == 0 {
		maxRetries = defaultMaxRetries
	}
	if maxRetries < 0 {
		maxRetries = 0
	}
	retryBaseDelay := cfg.RetryBaseDelay
	if retryBaseDelay <= 0 {
		retryBaseDelay = defaultRetryBaseDelay
	}
	retryMaxDelay := cfg.RetryMaxDelay
	if retryMaxDelay <= 0 {
		retryMaxDelay = defaultRetryMaxDelay
	}
	if retryMaxDelay < retryBaseDelay {
		retryMaxDelay = retryBaseDelay
	}

	return &Client{
		baseURL:         baseURL,
		httpClient:      httpClient,
		authorization:   authorization,
		userAgent:       userAgent,
		clusterCacheTTL: cfg.ClusterCacheTTL,
		maxRetries:      maxRetries,
		retryBaseDelay:  retryBaseDelay,
		retryMaxDelay:   retryMaxDelay,
		now:             time.Now,
		sleep:           sleepWithContext,
		jitter:          retryJitter,
	}, nil
}

func authorizationHeader(cfg Config) (string, error) {
	if cfg.Token != "" {
		if strings.Contains(cfg.Token, ":") {
			tokenID, tokenSecret, ok := strings.Cut(cfg.Token, ":")
			if !ok || tokenID == "" || tokenSecret == "" {
				return "", errors.New("rancher token must be token-id:token-secret or a bearer token")
			}
			return "Basic " + base64.StdEncoding.EncodeToString([]byte(cfg.Token)), nil
		}
		return "Bearer " + cfg.Token, nil
	}
	if cfg.AccessKey != "" || cfg.SecretKey != "" {
		if cfg.AccessKey == "" || cfg.SecretKey == "" {
			return "", errors.New("both rancher access key and secret key are required")
		}
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(cfg.AccessKey+":"+cfg.SecretKey)), nil
	}
	return "", errors.New("rancher credentials are required")
}

func newTransport(cfg Config) (*http.Transport, error) {
	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("default HTTP transport is not *http.Transport")
	}
	cloned := transport.Clone()
	tlsConfig := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: cfg.InsecureSkipVerify, //nolint:gosec // explicit development-only setting
	}
	if cfg.CAFile != "" {
		caData, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("read rancher CA file: %w", err)
		}
		roots, err := x509.SystemCertPool()
		if err != nil || roots == nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM(caData) {
			return nil, errors.New("rancher CA file does not contain a valid PEM certificate")
		}
		tlsConfig.RootCAs = roots
	}
	cloned.TLSClientConfig = tlsConfig
	cloned.MaxIdleConns = 64
	cloned.MaxIdleConnsPerHost = 16
	cloned.IdleConnTimeout = 90 * time.Second
	return cloned, nil
}

// CloseIdleConnections releases idle transport connections.
func (c *Client) CloseIdleConnections() {
	if c == nil || c.httpClient == nil {
		return
	}
	c.httpClient.CloseIdleConnections()
}

// ListClusters returns the current cluster catalog. When fresh is false, a
// successful response is cached for ClusterCacheTTL.
func (c *Client) ListClusters(ctx context.Context, fresh bool) ([]Cluster, error) {
	if !fresh {
		c.cacheMu.Lock()
		if c.cacheValid && c.now().Before(c.cacheExpires) {
			clusters := cloneClusters(c.cache)
			c.cacheMu.Unlock()
			return clusters, nil
		}
		c.cacheMu.Unlock()
	}

	// Serialize cache misses so a burst of tool calls does not fan out into a
	// burst of identical Rancher catalog requests.
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if !fresh && c.cacheValid && c.now().Before(c.cacheExpires) {
		return cloneClusters(c.cache), nil
	}

	var response clusterListResponse
	if err := c.getJSON(ctx, []string{"clusters"}, url.Values{"limit": {"-1"}}, maxClusterBodyBytes, &response); err != nil {
		return nil, err
	}

	clusters := make([]Cluster, 0, len(response.Data))
	for _, item := range response.Data {
		provider := item.Provider
		if provider == "" {
			provider = item.Driver
		}
		version := ""
		if item.Version != nil {
			version = item.Version.GitVersion
		}
		clusters = append(clusters, Cluster{
			ID:       item.ID,
			Name:     item.Name,
			State:    item.State,
			Version:  version,
			Provider: provider,
		})
	}
	sort.SliceStable(clusters, func(i, j int) bool {
		leftName := strings.ToLower(clusters[i].Name)
		rightName := strings.ToLower(clusters[j].Name)
		if leftName != rightName {
			return leftName < rightName
		}
		return clusters[i].ID < clusters[j].ID
	})

	if c.clusterCacheTTL > 0 {
		c.cache = cloneClusters(clusters)
		c.cacheExpires = c.now().Add(c.clusterCacheTTL)
		c.cacheValid = true
	}
	return cloneClusters(clusters), nil
}

type clusterListResponse struct {
	Data []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		State    string `json:"state"`
		Provider string `json:"provider"`
		Driver   string `json:"driver"`
		Version  *struct {
			GitVersion string `json:"gitVersion"`
		} `json:"version"`
	} `json:"data"`
}

// FindNamespace checks one exact namespace name through the Rancher v3 API.
// A successful 200 response with no exact match is represented as (nil, nil).
func (c *Client) FindNamespace(ctx context.Context, clusterID, name string) (*Namespace, error) {
	if err := validateClusterID(clusterID); err != nil {
		return nil, err
	}
	if name == "" {
		return nil, errors.New("namespace name is required")
	}

	var response namespaceListResponse
	path := []string{"clusters", clusterID, "namespaces"}
	query := url.Values{"name": {name}, "limit": {"1"}}
	if err := c.getJSON(ctx, path, query, maxNamespaceBodyBytes, &response); err != nil {
		return nil, err
	}
	for _, item := range response.Data {
		if item.Name != name {
			continue
		}
		return &Namespace{
			ID:        item.ID,
			Name:      item.Name,
			ClusterID: clusterID,
			ProjectID: item.ProjectID,
			State:     item.State,
		}, nil
	}
	return nil, nil
}

type namespaceListResponse struct {
	Data []struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		ProjectID string `json:"projectId"`
		State     string `json:"state"`
	} `json:"data"`
}

func validateClusterID(clusterID string) error {
	if clusterID == "" {
		return errors.New("cluster ID is required")
	}
	if len(clusterID) > 128 {
		return errors.New("cluster ID is too long")
	}
	for _, r := range clusterID {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.':
		default:
			return fmt.Errorf("cluster ID contains unsupported character %q", r)
		}
	}
	if clusterID[0] == '-' || clusterID[0] == '_' || clusterID[0] == '.' {
		return errors.New("cluster ID must start with an alphanumeric character")
	}
	return nil
}

func (c *Client) getJSON(
	ctx context.Context,
	path []string,
	query url.Values,
	maxBodyBytes int64,
	target any,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	endpoint := c.endpoint(path...)
	endpoint.RawQuery = query.Encode()

	for attempt := 0; ; attempt++ {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return fmt.Errorf("build rancher request: %w", err)
		}
		request.Header.Set("Accept", "application/json")
		request.Header.Set("Authorization", c.authorization)
		request.Header.Set("User-Agent", c.userAgent)

		response, err := c.httpClient.Do(request)
		if err != nil {
			if attempt < c.maxRetries && retryableTransportError(ctx, err) {
				if sleepErr := c.waitBeforeRetry(ctx, attempt, 0); sleepErr != nil {
					return sleepErr
				}
				continue
			}
			return fmt.Errorf("request rancher API: %w", err)
		}
		body, readErr := readLimited(response.Body, maxBodyBytes)
		closeErr := response.Body.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return fmt.Errorf("close rancher response body: %w", closeErr)
		}

		if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
			apiErr := &APIError{
				StatusCode: response.StatusCode,
				Message:    responseMessage(body, response.StatusCode),
				Retryable:  response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= http.StatusInternalServerError,
			}
			if attempt < c.maxRetries {
				if delay, ok := c.retryDelay(response); ok {
					if sleepErr := c.waitBeforeRetry(ctx, attempt, delay); sleepErr != nil {
						return sleepErr
					}
					continue
				}
			}
			return apiErr
		}
		if err := json.Unmarshal(body, target); err != nil {
			return fmt.Errorf("decode rancher response (HTTP %d): %w", response.StatusCode, err)
		}
		return nil
	}
}

func (c *Client) retryDelay(response *http.Response) (time.Duration, bool) {
	switch response.StatusCode {
	case http.StatusTooManyRequests:
		delay, ok := parseRetryAfter(response.Header.Get("Retry-After"), c.now())
		if !ok {
			return 0, false
		}
		return delay, true
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return 0, true
	default:
		return 0, false
	}
}

func (c *Client) waitBeforeRetry(ctx context.Context, attempt int, retryAfter time.Duration) error {
	delay := retryAfter
	if delay == 0 {
		delay = c.retryBaseDelay << attempt
		if delay > c.retryMaxDelay {
			delay = c.retryMaxDelay
		}
		delay += c.jitter(delay / 4)
	}
	return c.sleep(ctx, delay)
}

func sleepWithContext(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func retryJitter(delay time.Duration) time.Duration {
	if delay <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(delay) + 1))
}

func retryableTransportError(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var unknownAuthority x509.UnknownAuthorityError
	if errors.As(err, &unknownAuthority) {
		return false
	}
	var recordHeader tls.RecordHeaderError
	if errors.As(err, &recordHeader) {
		return false
	}
	return true
}

func parseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds < 0 {
			return 0, false
		}
		return time.Duration(seconds) * time.Second, true
	}
	if at, err := http.ParseTime(value); err == nil {
		delay := at.Sub(now)
		if delay < 0 {
			delay = 0
		}
		return delay, true
	}
	return 0, false
}

func (c *Client) endpoint(elements ...string) *url.URL {
	endpoint := *c.baseURL
	basePath := strings.TrimRight(endpoint.Path, "/")
	basePath = strings.TrimSuffix(basePath, "/v3")
	endpoint.Path = strings.TrimRight(basePath, "/")
	endpoint.RawPath = ""
	return endpoint.JoinPath(append([]string{"v3"}, elements...)...)
}

func readLimited(reader io.Reader, maxBytes int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read rancher response: %w", err)
	}
	if int64(len(body)) > maxBytes {
		return nil, fmt.Errorf("rancher response exceeded %d bytes", maxBytes)
	}
	return body, nil
}

func responseMessage(body []byte, statusCode int) string {
	var payload struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	}
	if err := json.Unmarshal(body, &payload); err == nil {
		message := strings.TrimSpace(payload.Message)
		if message != "" {
			if len(message) > maxErrorMessageBytes {
				message = message[:maxErrorMessageBytes]
			}
			return message
		}
	}
	return http.StatusText(statusCode)
}

func cloneClusters(clusters []Cluster) []Cluster {
	if clusters == nil {
		return nil
	}
	return append([]Cluster(nil), clusters...)
}
