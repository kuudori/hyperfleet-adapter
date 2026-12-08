package hyperfleetapi

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openshift-hyperfleet/hyperfleet-adapter/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewClient(t *testing.T) {
	// NewClient requires base URL - test with explicit base URL
	client, err := NewClient(WithBaseURL("http://localhost:8080"))
	require.NoError(t, err)
	require.NotNil(t, client)
}

func TestClientRequestURL(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, r.RequestURI)
	}))
	defer server.Close()
	baseURL := server.URL + "/fleet"
	otherHost := strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
	otherScheme := strings.Replace(server.URL, "http:", "https:", 1)
	const outsideOrigin = "outside the configured HyperFleet API origin"
	const ambiguousPath = "ambiguous path"

	client, err := NewClient(WithBaseURL(baseURL+"/"), WithRetryAttempts(1))
	require.NoError(t, err)

	for _, tc := range []struct {
		name, method, url, want, wantError string
	}{
		{name: "absolute same origin", url: baseURL + "/cl%75sters?fields=status", want: "/fleet/cl%75sters?fields=status"},
		{name: "exact base path", url: baseURL, want: "/fleet"},
		{name: "slash relative", url: "/clusters", want: "/fleet/clusters"},
		{name: "relative", url: "clusters", want: "/fleet/clusters"},
		{name: "cross host GET", method: http.MethodGet, url: otherHost + "/fleet", wantError: outsideOrigin},
		{name: "cross host PUT", method: http.MethodPut, url: otherHost + "/fleet", wantError: outsideOrigin},
		{name: "wrong port", url: "http://127.0.0.1:1/fleet", wantError: outsideOrigin},
		{name: "wrong scheme", url: otherScheme + "/fleet", wantError: outsideOrigin},
		{name: "wrong path", url: baseURL + "-other/clusters", wantError: "outside the configured HyperFleet API base path"},
		{name: "traversal", url: baseURL + "/../other", wantError: ambiguousPath},
		{name: "encoded traversal", url: baseURL + "/%2e%2e/other", wantError: ambiguousPath},
		{name: "relative traversal", url: "/../other", wantError: ambiguousPath},
		{name: "network path", url: "//example.com/fleet", wantError: "host without a scheme"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := requests.Load()
			var resp *Response
			var err error
			if tc.method == http.MethodPut {
				resp, err = client.Put(t.Context(), tc.url, []byte(`{}`))
			} else {
				resp, err = client.Get(t.Context(), tc.url)
			}
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				assert.Equal(t, before, requests.Load())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(resp.Body))
			assert.Equal(t, before+1, requests.Load())
		})
	}
}

func TestClientRedirectPolicy(t *testing.T) {
	var externalRequests atomic.Int32
	external := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		externalRequests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer external.Close()

	var loopRequests, externalRedirects atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fleet/local":
			http.Redirect(w, r, "/outside-base", http.StatusFound)
		case "/fleet/external":
			externalRedirects.Add(1)
			http.Redirect(w, r, external.URL+"/target", http.StatusTemporaryRedirect)
		case "/fleet/loop":
			loopRequests.Add(1)
			http.Redirect(w, r, "/fleet/loop", http.StatusFound)
		case "/outside-base":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	client, err := NewClient(WithBaseURL(server.URL+"/fleet"), WithRetryAttempts(1))
	require.NoError(t, err)

	resp, err := client.Get(t.Context(), "/local")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	retrying, err := NewClient(WithBaseURL(server.URL+"/fleet"), WithRetryAttempts(3),
		WithRetryBackoff(BackoffConstant), WithBaseDelay(time.Millisecond))
	require.NoError(t, err)
	_, err = retrying.Post(t.Context(), "/external", []byte(`{}`))
	require.ErrorIs(t, err, errRedirectOrigin)
	assert.Zero(t, externalRequests.Load())
	assert.EqualValues(t, 1, externalRedirects.Load(), "rejected redirects must not be retried")

	_, err = client.Get(t.Context(), "/loop")
	require.ErrorIs(t, err, errRedirectLimit)
	assert.EqualValues(t, 10, loopRequests.Load())

	t.Run("custom redirect callback", func(t *testing.T) {
		var called int
		custom := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
			called++
			assert.Len(t, via, 1)
			assert.Equal(t, "/outside-base", req.URL.Path)
			return http.ErrUseLastResponse
		}}
		client, err := NewClient(WithBaseURL(server.URL+"/fleet"), WithHTTPClient(custom), WithRetryAttempts(1))
		require.NoError(t, err)
		resp, err := client.Get(t.Context(), "/local")
		require.NoError(t, err)
		assert.Equal(t, http.StatusFound, resp.StatusCode)
		assert.Equal(t, 1, called)
	})

	t.Run("custom callback cannot move the redirect to another origin", func(t *testing.T) {
		target, err := url.Parse(external.URL)
		require.NoError(t, err)
		custom := &http.Client{CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			req.URL = target
			return nil
		}}
		client, err := NewClient(WithBaseURL(server.URL+"/fleet"), WithHTTPClient(custom), WithRetryAttempts(1))
		require.NoError(t, err)
		_, err = client.Get(t.Context(), "/local")
		require.ErrorIs(t, err, errRedirectOrigin)
		assert.Zero(t, externalRequests.Load())
	})
}

func TestGetOriginEffectivePort(t *testing.T) {
	origin := func(raw string) apiOrigin {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		o, err := getOrigin(u)
		require.NoError(t, err)
		return o
	}
	base := origin("https://api.example.com/fleet")
	assert.Equal(t, base, origin("https://API.example.com:443/fleet/clusters"))
	assert.NotEqual(t, base, origin("https://api.example.com:8443/fleet"))
	assert.NotEqual(t, base, origin("http://api.example.com:443/fleet"))
	assert.Equal(t, origin("http://api.example.com"), origin("http://api.example.com:80"))
	assert.Equal(t, origin("https://[::1]"), origin("https://[::1]:443"))
}

func TestNewClientMissingBaseURL(t *testing.T) {
	// Unset env var to ensure we get an error
	// Note: t.Setenv automatically restores original value, but we need to unset first
	originalEnv, wasSet := os.LookupEnv(EnvBaseURL)
	if wasSet {
		t.Setenv(EnvBaseURL, "") // This will restore originalEnv when test ends
	}
	// Clear the env var for this test
	if err := os.Unsetenv(EnvBaseURL); err != nil {
		t.Fatalf("Failed to unset env var: %v", err)
	}
	// Restore after test if it was set
	if wasSet {
		t.Cleanup(func() {
			_ = os.Setenv(EnvBaseURL, originalEnv)
		})
	}

	_, err := NewClient()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "base URL")
}

func TestNewClientWithOptions(t *testing.T) {
	tests := []struct {
		name string
		opts []ClientOption
	}{
		{
			name: "with timeout",
			opts: []ClientOption{
				WithBaseURL("http://localhost"),
				WithTimeout(5 * time.Second),
			},
		},
		{
			name: "with retry attempts",
			opts: []ClientOption{
				WithBaseURL("http://localhost"),
				WithRetryAttempts(5),
			},
		},
		{
			name: "with exponential backoff",
			opts: []ClientOption{
				WithBaseURL("http://localhost"),
				WithRetryBackoff(BackoffExponential),
			},
		},
		{
			name: "with linear backoff",
			opts: []ClientOption{
				WithBaseURL("http://localhost"),
				WithRetryBackoff(BackoffLinear),
			},
		},
		{
			name: "with constant backoff",
			opts: []ClientOption{
				WithBaseURL("http://localhost"),
				WithRetryBackoff(BackoffConstant),
			},
		},
		{
			name: "with all options",
			opts: []ClientOption{
				WithBaseURL("http://localhost"),
				WithTimeout(10 * time.Second),
				WithRetryAttempts(3),
				WithRetryBackoff(BackoffExponential),
				WithBaseDelay(500 * time.Millisecond),
				WithMaxDelay(30 * time.Second),
				WithDefaultHeader("X-Custom", "value"),
			},
		},
		{
			name: "with custom config",
			opts: []ClientOption{
				WithConfig(&ClientConfig{
					BaseURL:       "http://localhost",
					Timeout:       5 * time.Second,
					RetryAttempts: 2,
					RetryBackoff:  BackoffConstant,
					BaseDelay:     100 * time.Millisecond,
					MaxDelay:      10 * time.Second,
				}),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := NewClient(tt.opts...)
			if err != nil {
				t.Errorf("NewClient returned error: %v", err)
			}
			if client == nil {
				t.Error("client is nil")
			}
		})
	}
}

func TestClientGet(t *testing.T) {
	// Create test server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("expected GET, got %s", r.Method)
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	}))
	defer server.Close()

	// Use server URL as base URL for testing
	client, err := NewClient(WithBaseURL(server.URL))
	require.NoError(t, err, "failed to create client")
	ctx := context.Background()

	// Use relative path - base URL will be prepended
	resp, err := client.Get(ctx, "/test")
	require.NoError(t, err, "unexpected error")

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected status 200, got %d", resp.StatusCode)
	}

	if !resp.IsSuccess() {
		t.Error("expected IsSuccess to return true")
	}
}

func TestClientPost(t *testing.T) {
	var receivedBody []byte
	var receivedContentType string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}

		receivedContentType = r.Header.Get("Content-Type")

		receivedBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	client, err := NewClient(WithBaseURL(server.URL))
	require.NoError(t, err, "failed to create client")
	ctx := context.Background()
	body := []byte(`{"key":"value"}`)

	resp, err := client.Post(ctx, "/test", body, WithHeader("Content-Type", "application/json"))
	require.NoError(t, err, "unexpected error")

	if resp.StatusCode != http.StatusCreated {
		t.Errorf("expected status 201, got %d", resp.StatusCode)
	}

	if string(receivedBody) != string(body) {
		t.Errorf("expected body %q, got %q", body, receivedBody)
	}

	if receivedContentType != "application/json" {
		t.Errorf("expected Content-Type application/json, got %q", receivedContentType)
	}
}

func TestClientWithHeaders(t *testing.T) {
	var receivedAuth string
	var receivedCustom string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuth = r.Header.Get("Authorization")
		receivedCustom = r.Header.Get("X-Custom-Header")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client, err := NewClient(WithBaseURL(server.URL),
		WithDefaultHeader("Authorization", "ServiceAccount default-token"))
	require.NoError(t, err, "failed to create client")
	ctx := context.Background()

	// Test with additional header
	_, err = client.Get(ctx, "/test",
		WithHeader("X-Custom-Header", "custom-value"),
	)
	require.NoError(t, err, "unexpected error")

	if receivedAuth != "ServiceAccount default-token" {
		t.Errorf("expected Authorization header 'ServiceAccount default-token', got %q", receivedAuth)
	}

	if receivedCustom != "custom-value" {
		t.Errorf("expected X-Custom-Header 'custom-value', got %q", receivedCustom)
	}
}

func TestClientRetry(t *testing.T) {
	var attemptCount int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := atomic.AddInt32(&attemptCount, 1)
		if count < 3 {
			// First two attempts fail with 503
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		// Third attempt succeeds
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	config := DefaultClientConfig()
	config.BaseURL = server.URL
	config.RetryAttempts = 3
	config.BaseDelay = 10 * time.Millisecond // Short delay for tests

	client, err := NewClient(WithConfig(config))
	require.NoError(t, err, "failed to create client")
	ctx := context.Background()

	resp, err := client.Get(ctx, "/test")
	require.NoError(t, err, "unexpected error")

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected status 200, got %d", resp.StatusCode)
	}

	if resp.Attempts != 3 {
		t.Errorf("expected 3 attempts, got %d", resp.Attempts)
	}

	if atomic.LoadInt32(&attemptCount) != 3 {
		t.Errorf("expected server to receive 3 requests, got %d", attemptCount)
	}
}

func TestClientRetryExhausted(t *testing.T) {
	var attemptCount int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attemptCount, 1)
		// Always fail
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	config := DefaultClientConfig()
	config.BaseURL = server.URL
	config.RetryAttempts = 3
	config.BaseDelay = 10 * time.Millisecond

	client, err := NewClient(WithConfig(config))
	require.NoError(t, err, "failed to create client")
	ctx := context.Background()

	resp, err := client.Get(ctx, "/test")
	require.Error(t, err, "expected error, got nil")

	require.NotNil(t, resp, "expected response even on error")

	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("expected status 503, got %d", resp.StatusCode)
	}

	if atomic.LoadInt32(&attemptCount) != 3 {
		t.Errorf("expected 3 attempts, got %d", attemptCount)
	}
}

func TestClientNoRetryOn4xx(t *testing.T) {
	var attemptCount int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attemptCount, 1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()

	config := DefaultClientConfig()
	config.BaseURL = server.URL
	config.RetryAttempts = 3

	client, err := NewClient(WithConfig(config))
	require.NoError(t, err, "failed to create client")
	ctx := context.Background()

	resp, err := client.Get(ctx, "/test")
	require.NoError(t, err, "unexpected error")

	// Should not retry on 400
	if atomic.LoadInt32(&attemptCount) != 1 {
		t.Errorf("expected 1 attempt (no retry on 4xx), got %d", attemptCount)
	}

	if !resp.IsClientError() {
		t.Error("expected IsClientError to return true")
	}
}

func TestClientTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate slow response
		time.Sleep(500 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	config := DefaultClientConfig()
	config.BaseURL = server.URL
	config.Timeout = 100 * time.Millisecond
	config.RetryAttempts = 1

	client, err := NewClient(WithConfig(config))
	require.NoError(t, err, "failed to create client")
	ctx := context.Background()

	_, err = client.Get(ctx, "/test")
	require.Error(t, err, "expected timeout error, got nil")
}

func TestClientContextCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(500 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client, err := NewClient(WithBaseURL(server.URL))
	require.NoError(t, err, "failed to create client")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err = client.Get(ctx, "/test")
	require.Error(t, err, "expected context cancellation error, got nil")
}

func TestResponseHelpers(t *testing.T) {
	tests := []struct {
		statusCode    int
		isSuccess     bool
		isClientError bool
		isServerError bool
		isRetryable   bool
	}{
		{200, true, false, false, false},
		{201, true, false, false, false},
		{204, true, false, false, false},
		{400, false, true, false, false},
		{401, false, true, false, false},
		{403, false, true, false, false},
		{404, false, true, false, false},
		{408, false, true, false, true}, // Request Timeout is retryable
		{429, false, true, false, true}, // Too Many Requests is retryable
		{500, false, false, true, true},
		{502, false, false, true, true},
		{503, false, false, true, true},
		{504, false, false, true, true},
	}

	for _, tt := range tests {
		resp := &Response{StatusCode: tt.statusCode}

		if got := resp.IsSuccess(); got != tt.isSuccess {
			t.Errorf("StatusCode %d: IsSuccess() = %v, want %v", tt.statusCode, got, tt.isSuccess)
		}
		if got := resp.IsClientError(); got != tt.isClientError {
			t.Errorf("StatusCode %d: IsClientError() = %v, want %v", tt.statusCode, got, tt.isClientError)
		}
		if got := resp.IsServerError(); got != tt.isServerError {
			t.Errorf("StatusCode %d: IsServerError() = %v, want %v", tt.statusCode, got, tt.isServerError)
		}
		if got := resp.IsRetryable(); got != tt.isRetryable {
			t.Errorf("StatusCode %d: IsRetryable() = %v, want %v", tt.statusCode, got, tt.isRetryable)
		}
	}
}

func TestBackoffCalculation(t *testing.T) {
	config := DefaultClientConfig()
	config.BaseDelay = 100 * time.Millisecond
	config.MaxDelay = 10 * time.Second

	c := &httpClient{
		config: config,
	}

	// Test exponential backoff (with some tolerance for jitter)
	delay1 := c.calculateBackoff(1, BackoffExponential)
	if delay1 < 80*time.Millisecond || delay1 > 120*time.Millisecond {
		t.Errorf("exponential backoff attempt 1: expected ~100ms, got %v", delay1)
	}

	delay2 := c.calculateBackoff(2, BackoffExponential)
	if delay2 < 160*time.Millisecond || delay2 > 240*time.Millisecond {
		t.Errorf("exponential backoff attempt 2: expected ~200ms, got %v", delay2)
	}

	// Test linear backoff
	delay1 = c.calculateBackoff(1, BackoffLinear)
	if delay1 < 80*time.Millisecond || delay1 > 120*time.Millisecond {
		t.Errorf("linear backoff attempt 1: expected ~100ms, got %v", delay1)
	}

	delay2 = c.calculateBackoff(2, BackoffLinear)
	if delay2 < 160*time.Millisecond || delay2 > 240*time.Millisecond {
		t.Errorf("linear backoff attempt 2: expected ~200ms, got %v", delay2)
	}

	// Test constant backoff
	delay1 = c.calculateBackoff(1, BackoffConstant)
	delay2 = c.calculateBackoff(2, BackoffConstant)
	delay3 := c.calculateBackoff(3, BackoffConstant)

	// All should be around the base delay
	for i, d := range []time.Duration{delay1, delay2, delay3} {
		if d < 80*time.Millisecond || d > 120*time.Millisecond {
			t.Errorf("constant backoff attempt %d: expected ~100ms, got %v", i+1, d)
		}
	}
}

func TestClientPut(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("expected PUT, got %s", r.Method)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client, err := NewClient(WithBaseURL(server.URL))
	require.NoError(t, err, "failed to create client")
	ctx := context.Background()

	resp, err := client.Put(ctx, "/test", []byte(`{"id":"123"}`))
	require.NoError(t, err, "unexpected error")

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected status 200, got %d", resp.StatusCode)
	}
}

func TestClientPatch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Errorf("expected PATCH, got %s", r.Method)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client, err := NewClient(WithBaseURL(server.URL))
	require.NoError(t, err, "failed to create client")
	ctx := context.Background()

	resp, err := client.Patch(ctx, "/test", []byte(`{"field":"value"}`))
	require.NoError(t, err, "unexpected error")

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected status 200, got %d", resp.StatusCode)
	}
}

func TestClientDelete(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("expected DELETE, got %s", r.Method)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client, err := NewClient(WithBaseURL(server.URL))
	require.NoError(t, err, "failed to create client")
	ctx := context.Background()

	resp, err := client.Delete(ctx, "/test")
	require.NoError(t, err, "unexpected error")

	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("expected status 204, got %d", resp.StatusCode)
	}
}

func TestAPIError(t *testing.T) {
	err := errors.NewAPIError(
		"POST",
		"https://api.example.com/v1/clusters/123",
		503,
		"503 Service Unavailable",
		[]byte(`{"error":"service unavailable","message":"backend is down"}`),
		3,
		5*time.Second,
		fmt.Errorf("connection refused"),
	)

	// Test Error() method
	errStr := err.Error()
	assert.Contains(t, errStr, "POST",
		"error string should contain method, got: %s", errStr)
	assert.Contains(t, errStr, "503",
		"error string should contain status code, got: %s", errStr)
	assert.Contains(t, errStr, "3 attempt",
		"error string should contain attempts, got: %s", errStr)

	// Test helper methods
	if !err.IsServerError() {
		t.Error("expected IsServerError to return true for 503")
	}
	if err.IsClientError() {
		t.Error("expected IsClientError to return false for 503")
	}
	if err.IsNotFound() {
		t.Error("expected IsNotFound to return false for 503")
	}

	assert.Contains(t, err.ResponseBodyString(), "backend is down",
		"expected response body string to contain error message, got: %s", err.ResponseBodyString())
}

func TestAPIErrorStatusHelpers(t *testing.T) {
	tests := []struct {
		statusCode     int
		isServerError  bool
		isClientError  bool
		isNotFound     bool
		isUnauthorized bool
		isForbidden    bool
		isRateLimited  bool
	}{
		{200, false, false, false, false, false, false},
		{401, false, true, false, true, false, false},
		{403, false, true, false, false, true, false},
		{404, false, true, true, false, false, false},
		{429, false, true, false, false, false, true},
		{500, true, false, false, false, false, false},
		{502, true, false, false, false, false, false},
		{503, true, false, false, false, false, false},
	}

	for _, tt := range tests {
		err := errors.NewAPIError("GET", "http://test", tt.statusCode, "", nil, 1, time.Second, nil)

		if got := err.IsServerError(); got != tt.isServerError {
			t.Errorf("StatusCode %d: IsServerError() = %v, want %v", tt.statusCode, got, tt.isServerError)
		}
		if got := err.IsClientError(); got != tt.isClientError {
			t.Errorf("StatusCode %d: IsClientError() = %v, want %v", tt.statusCode, got, tt.isClientError)
		}
		if got := err.IsNotFound(); got != tt.isNotFound {
			t.Errorf("StatusCode %d: IsNotFound() = %v, want %v", tt.statusCode, got, tt.isNotFound)
		}
		if got := err.IsUnauthorized(); got != tt.isUnauthorized {
			t.Errorf("StatusCode %d: IsUnauthorized() = %v, want %v", tt.statusCode, got, tt.isUnauthorized)
		}
		if got := err.IsForbidden(); got != tt.isForbidden {
			t.Errorf("StatusCode %d: IsForbidden() = %v, want %v", tt.statusCode, got, tt.isForbidden)
		}
		if got := err.IsRateLimited(); got != tt.isRateLimited {
			t.Errorf("StatusCode %d: IsRateLimited() = %v, want %v", tt.statusCode, got, tt.isRateLimited)
		}
	}
}

func TestIsAPIError(t *testing.T) {
	// Test with APIError
	apiErr := errors.NewAPIError("GET", "http://test", 500, "500 Internal Server Error", nil, 1, time.Second, nil)
	if extracted, ok := errors.IsAPIError(apiErr); !ok {
		t.Error("IsAPIError should return true for APIError")
	} else if extracted.StatusCode != 500 {
		t.Errorf("extracted error should have status 500, got %d", extracted.StatusCode)
	}

	// Test with wrapped APIError
	wrappedErr := fmt.Errorf("wrapped: %w", apiErr)
	if extracted, ok := errors.IsAPIError(wrappedErr); !ok {
		t.Error("IsAPIError should return true for wrapped APIError")
	} else if extracted.StatusCode != 500 {
		t.Errorf("extracted error should have status 500, got %d", extracted.StatusCode)
	}

	// Test with non-APIError
	regularErr := fmt.Errorf("regular error")
	if _, ok := errors.IsAPIError(regularErr); ok {
		t.Error("IsAPIError should return false for regular error")
	}
}

func TestAPIErrorInRetryExhausted(t *testing.T) {
	var attemptCount int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attemptCount, 1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		body := []byte(`{"error":"service_unavailable","message":"backend overloaded"}`)
		_, _ = w.Write(body)
	}))
	defer server.Close()

	config := DefaultClientConfig()
	config.BaseURL = server.URL
	config.RetryAttempts = 2
	config.BaseDelay = 10 * time.Millisecond

	client, err := NewClient(WithConfig(config))
	require.NoError(t, err, "failed to create client")
	ctx := context.Background()

	_, err = client.Get(ctx, "/test")
	require.Error(t, err, "expected error, got nil")

	// Check if it's an APIError with proper details
	apiErr, ok := errors.IsAPIError(err)
	if !ok {
		t.Fatalf("expected APIError, got %T: %v", err, err)
	}

	if apiErr.Method != "GET" {
		t.Errorf("expected method GET, got %s", apiErr.Method)
	}
	if apiErr.StatusCode != 503 {
		t.Errorf("expected status 503, got %d", apiErr.StatusCode)
	}
	if apiErr.Attempts != 2 {
		t.Errorf("expected 2 attempts, got %d", apiErr.Attempts)
	}
	assert.Contains(t, apiErr.ResponseBodyString(), "backend overloaded",
		"expected response body to contain error message, got: %s", apiErr.ResponseBodyString())
	if !apiErr.IsServerError() {
		t.Error("expected IsServerError to return true")
	}
}

func TestClientDefaultBearerScheme(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("test-token"), 0600); err != nil {
		t.Fatal(err)
	}

	var receivedAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client, err := NewClient(
		WithBaseURL(server.URL),
		WithAuth(&AuthConfig{TokenPath: tokenFile, TokenCacheTTL: 0}),
	)
	require.NoError(t, err)

	_, err = client.Get(context.Background(), "/test")
	require.NoError(t, err)

	if receivedAuth != "Bearer test-token" {
		t.Errorf("Authorization = %q, want %q", receivedAuth, "Bearer test-token")
	}
}

func TestClientConfiguredServiceAccountScheme(t *testing.T) {
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte("test-token"), 0600); err != nil {
		t.Fatal(err)
	}

	var receivedAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client, err := NewClient(
		WithBaseURL(server.URL),
		WithAuth(&AuthConfig{TokenPath: tokenFile, Scheme: "ServiceAccount", TokenCacheTTL: 0}),
	)
	require.NoError(t, err)

	_, err = client.Get(context.Background(), "/test")
	require.NoError(t, err)

	if receivedAuth != "ServiceAccount test-token" {
		t.Errorf("Authorization = %q, want %q", receivedAuth, "ServiceAccount test-token")
	}
}

func TestClientNoAuthHeader_WhenNoAuth(t *testing.T) {
	var receivedAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client, err := NewClient(WithBaseURL(server.URL))
	require.NoError(t, err)

	_, err = client.Get(context.Background(), "/test")
	require.NoError(t, err)

	if receivedAuth != "" {
		t.Errorf("expected no Authorization header, got %q", receivedAuth)
	}
}

func TestNewClientCAFile(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	dir := t.TempDir()
	validCA := filepath.Join(dir, "ca.crt")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	require.NoError(t, os.WriteFile(validCA, pemBytes, 0o600))
	invalidCA := filepath.Join(dir, "invalid.crt")
	require.NoError(t, os.WriteFile(invalidCA, []byte("not a certificate"), 0o600))

	tests := []struct {
		name          string
		caFile        string
		wantCreateErr string
		wantGetErr    bool
	}{
		{name: "no CA rejects the unknown server certificate", wantGetErr: true},
		{name: "valid CA is trusted", caFile: validCA},
		{name: "missing CA file fails at creation", caFile: filepath.Join(dir, "missing.crt"), wantCreateErr: "read CA file"},
		{name: "invalid PEM fails at creation", caFile: invalidCA, wantCreateErr: "contains no PEM certificate"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, err := NewClient(
				WithBaseURL(server.URL),
				WithCAFile(tt.caFile),
				WithRetryAttempts(1),
			)
			if tt.wantCreateErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantCreateErr)
				return
			}
			require.NoError(t, err)

			resp, err := client.Get(context.Background(), "/test")
			if tt.wantGetErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "x509: certificate signed by unknown authority")
				return
			}
			require.NoError(t, err)
			assert.True(t, resp.IsSuccess())
		})
	}
}
