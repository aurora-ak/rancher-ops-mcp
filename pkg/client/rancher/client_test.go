package rancher

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestListClusters_ParsesSortsAndUsesBasicAuth(t *testing.T) {
	t.Parallel()
	const token = "token-id:token-secret"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v3/clusters" {
			t.Errorf("path = %q, want /v3/clusters", r.URL.Path)
		}
		if got := r.URL.Query().Get("limit"); got != "-1" {
			t.Errorf("limit = %q, want -1", got)
		}
		wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(token))
		if got := r.Header.Get("Authorization"); got != wantAuth {
			t.Errorf("Authorization = %q, want expected basic credentials", got)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []any{
				map[string]any{"id": "c-z", "name": "beta", "state": "active", "provider": "aws", "version": map[string]any{"gitVersion": "v1.33.1"}},
				map[string]any{"id": "c-a", "name": "Alpha", "state": "active", "driver": "gcp"},
			},
		})
	}))
	t.Cleanup(server.Close)

	client := newTestClient(t, server.URL, token)
	clusters, err := client.ListClusters(context.Background(), false)
	if err != nil {
		t.Fatalf("ListClusters() error = %v", err)
	}
	want := []Cluster{
		{ID: "c-a", Name: "Alpha", State: "active", Provider: "gcp"},
		{ID: "c-z", Name: "beta", State: "active", Provider: "aws", Version: "v1.33.1"},
	}
	if !reflect.DeepEqual(clusters, want) {
		t.Fatalf("ListClusters() = %#v, want %#v", clusters, want)
	}
}

func TestListClusters_CacheAndFreshBypass(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []any{map[string]any{"id": "c-a", "name": "alpha", "state": "active"}},
		})
	}))
	t.Cleanup(server.Close)

	client := newTestClient(t, server.URL, "bearer-token")
	client.clusterCacheTTL = time.Minute
	if _, err := client.ListClusters(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ListClusters(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("cached requests = %d, want 1", got)
	}
	if _, err := client.ListClusters(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("fresh requests = %d, want 2", got)
	}
}

func TestFindNamespace_ReturnsExactMatch(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v3/clusters/c-abc12/namespaces" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.URL.Query().Get("name"); got != "aiart-release" {
			t.Errorf("name = %q", got)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []any{
				map[string]any{"id": "aiart-release", "name": "aiart-release", "projectId": "p-123", "state": "active"},
				map[string]any{"id": "other", "name": "other"},
			},
		})
	}))
	t.Cleanup(server.Close)

	client := newTestClient(t, server.URL, "bearer-token")
	got, err := client.FindNamespace(context.Background(), "c-abc12", "aiart-release")
	if err != nil {
		t.Fatalf("FindNamespace() error = %v", err)
	}
	want := &Namespace{ID: "aiart-release", Name: "aiart-release", ClusterID: "c-abc12", ProjectID: "p-123", State: "active"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FindNamespace() = %#v, want %#v", got, want)
	}
}

func TestAPIClassification(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		statusCode int
		wantRetry  bool
	}{
		{name: "forbidden", statusCode: http.StatusForbidden},
		{name: "not found", statusCode: http.StatusNotFound},
		{name: "rate limited", statusCode: http.StatusTooManyRequests, wantRetry: true},
		{name: "unavailable", statusCode: http.StatusServiceUnavailable, wantRetry: true},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.statusCode)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "fixture error"})
			}))
			t.Cleanup(server.Close)

			client := newTestClient(t, server.URL, "bearer-token")
			_, err := client.ListClusters(context.Background(), true)
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("error = %v, want *APIError", err)
			}
			if apiErr.StatusCode != test.statusCode {
				t.Fatalf("status = %d, want %d", apiErr.StatusCode, test.statusCode)
			}
			if apiErr.Retryable != test.wantRetry {
				t.Fatalf("retryable = %v, want %v", apiErr.Retryable, test.wantRetry)
			}
			if apiErr.Message != "fixture error" {
				t.Fatalf("message = %q", apiErr.Message)
			}
		})
	}
}

func TestListClusters_ContextTimeout(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
		}
	}))
	t.Cleanup(server.Close)

	client := newTestClient(t, server.URL, "bearer-token")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := client.ListClusters(ctx, true)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context deadline exceeded", err)
	}
}

func TestListClusters_RejectsInvalidJSON(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":`))
	}))
	t.Cleanup(server.Close)

	client := newTestClient(t, server.URL, "bearer-token")
	_, err := client.ListClusters(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "decode rancher response") {
		t.Fatalf("error = %v, want decode failure", err)
	}
}

func TestListClusters_RejectsOversizedResponse(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":"`))
		_, _ = w.Write([]byte(strings.Repeat("x", int(maxClusterBodyBytes))))
		_, _ = w.Write([]byte(`"}`))
	}))
	t.Cleanup(server.Close)

	client := newTestClient(t, server.URL, "bearer-token")
	_, err := client.ListClusters(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("error = %v, want response size error", err)
	}
}

func TestListClusters_RetriesTransientErrors(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "temporary"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []any{map[string]any{"id": "c-a", "name": "alpha", "state": "active"}},
		})
	}))
	t.Cleanup(server.Close)

	client := newRetryTestClient(t, server.URL, 2)
	var sleeps []time.Duration
	client.sleep = func(_ context.Context, delay time.Duration) error {
		sleeps = append(sleeps, delay)
		return nil
	}
	if _, err := client.ListClusters(context.Background(), true); err != nil {
		t.Fatalf("ListClusters() error = %v", err)
	}
	if requests.Load() != 3 {
		t.Fatalf("requests = %d, want 3", requests.Load())
	}
	if !reflect.DeepEqual(sleeps, []time.Duration{100 * time.Millisecond, 200 * time.Millisecond}) {
		t.Fatalf("sleeps = %#v", sleeps)
	}
}

func TestListClusters_Respects429RetryAfter(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "rate limited"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}})
	}))
	t.Cleanup(server.Close)

	client := newRetryTestClient(t, server.URL, 2)
	var sleeps []time.Duration
	client.sleep = func(_ context.Context, delay time.Duration) error {
		sleeps = append(sleeps, delay)
		return nil
	}
	if _, err := client.ListClusters(context.Background(), true); err != nil {
		t.Fatalf("ListClusters() error = %v", err)
	}
	if requests.Load() != 2 || !reflect.DeepEqual(sleeps, []time.Duration{7 * time.Second}) {
		t.Fatalf("requests=%d sleeps=%#v", requests.Load(), sleeps)
	}
}

func TestListClusters_429WithoutRetryAfterDoesNotRetry(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{"message": "rate limited"})
	}))
	t.Cleanup(server.Close)

	client := newRetryTestClient(t, server.URL, 2)
	client.sleep = func(_ context.Context, _ time.Duration) error {
		t.Fatal("unexpected retry sleep")
		return nil
	}
	_, err := client.ListClusters(context.Background(), true)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("error = %v, want 429 APIError", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1", requests.Load())
	}
}

func TestListClusters_CancelledDuringRetryBackoff(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	client, err := New(Config{
		BaseURL:        server.URL,
		Token:          "bearer-token",
		MaxRetries:     2,
		RetryBaseDelay: time.Second,
		RetryMaxDelay:  time.Second,
		RequestTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = client.ListClusters(ctx, true)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context deadline exceeded", err)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1", requests.Load())
	}
}

func TestNew_RejectsCredentialsInBaseURL(t *testing.T) {
	t.Parallel()
	_, err := New(Config{BaseURL: "https://user:pass@rancher.example.com", Token: "token"})
	if err == nil {
		t.Fatal("expected credentials in base URL to be rejected")
	}
}

func newTestClient(t *testing.T, serverURL, token string) *Client {
	t.Helper()
	client, err := New(Config{
		BaseURL:        serverURL,
		Token:          token,
		MaxRetries:     -1,
		RequestTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func newRetryTestClient(t *testing.T, serverURL string, maxRetries int) *Client {
	t.Helper()
	client, err := New(Config{
		BaseURL:        serverURL,
		Token:          "bearer-token",
		MaxRetries:     maxRetries,
		RequestTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	client.jitter = func(time.Duration) time.Duration { return 0 }
	t.Cleanup(client.CloseIdleConnections)
	return client
}
