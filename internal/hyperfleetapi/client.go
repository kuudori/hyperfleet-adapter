package hyperfleetapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/openshift-hyperfleet/hyperfleet-adapter/internal/logctx"
	apierrors "github.com/openshift-hyperfleet/hyperfleet-adapter/pkg/errors"
	"github.com/openshift-hyperfleet/hyperfleet-adapter/pkg/version"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
)

// Environment variables for API configuration
const (
	EnvBaseURL    = "HYPERFLEET_API_BASE_URL"
	EnvAPIVersion = "HYPERFLEET_API_VERSION"
)

const maxRedirects = 10

var (
	errRedirectOrigin = errors.New("HyperFleet API redirect must remain on the configured origin")
	errRedirectLimit  = fmt.Errorf("stopped after %d redirects", maxRedirects)
)

// -----------------------------------------------------------------------------
// HTTP Client Implementation
// -----------------------------------------------------------------------------

// httpClient implements the Client interface
type httpClient struct {
	client      *http.Client
	config      *ClientConfig
	baseURL     *url.URL
	tokenSource *fileTokenSource
	authScheme  string
	origin      apiOrigin
}

// ClientOption is a functional option for configuring the client
type ClientOption func(*httpClient)

// WithHTTPClient sets a custom http.Client
func WithHTTPClient(client *http.Client) ClientOption {
	return func(c *httpClient) {
		c.client = client
	}
}

// WithConfig sets the client configuration
func WithConfig(config *ClientConfig) ClientOption {
	return func(c *httpClient) {
		if config != nil {
			c.config = config
		}
	}
}

// WithDefaultHeader adds a default header to all requests
func WithDefaultHeader(key, value string) ClientOption {
	return func(c *httpClient) {
		if c.config.DefaultHeaders == nil {
			c.config.DefaultHeaders = make(map[string]string)
		}
		c.config.DefaultHeaders[key] = value
	}
}

// WithTimeout sets the client timeout
func WithTimeout(timeout time.Duration) ClientOption {
	return func(c *httpClient) {
		c.config.Timeout = timeout
	}
}

// WithRetryAttempts sets the number of retry attempts
func WithRetryAttempts(attempts int) ClientOption {
	return func(c *httpClient) {
		c.config.RetryAttempts = attempts
	}
}

// WithRetryBackoff sets the retry backoff strategy
func WithRetryBackoff(backoff BackoffStrategy) ClientOption {
	return func(c *httpClient) {
		c.config.RetryBackoff = backoff
	}
}

// WithBaseDelay sets the base delay for retry backoff
func WithBaseDelay(delay time.Duration) ClientOption {
	return func(c *httpClient) {
		c.config.BaseDelay = delay
	}
}

// WithMaxDelay sets the maximum delay for retry backoff
func WithMaxDelay(delay time.Duration) ClientOption {
	return func(c *httpClient) {
		c.config.MaxDelay = delay
	}
}

// WithBaseURL sets the base URL for all API requests
func WithBaseURL(baseURL string) ClientOption {
	return func(c *httpClient) {
		c.config.BaseURL = baseURL
	}
}

// WithAuth configures token-based authentication from a token file.
func WithAuth(auth *AuthConfig) ClientOption {
	return func(c *httpClient) {
		c.config.Auth = auth
	}
}

// WithCAFile makes the client trust the PEM CA bundle at path in addition to the
// system roots. The file is read once, in NewClient. It has no effect when a
// client is supplied with WithHTTPClient, because that client owns its transport.
func WithCAFile(path string) ClientOption {
	return func(c *httpClient) {
		c.config.CAFile = path
	}
}

// newHTTPClient builds the default HTTP client, adding the CA bundle in caFile
// to the system roots when it is set.
func newHTTPClient(timeout time.Duration, caFile string) (*http.Client, error) {
	if caFile == "" {
		return &http.Client{Timeout: timeout}, nil
	}
	pem, err := os.ReadFile(filepath.Clean(caFile))
	if err != nil {
		return nil, fmt.Errorf("read CA file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("load system CA roots: %w", err)
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("CA file %s contains no PEM certificate", caFile)
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("http.DefaultTransport is not an *http.Transport")
	}
	transport := base.Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	return &http.Client{Timeout: timeout, Transport: transport}, nil
}

// NewClient creates a new HyperFleet API client.
//
// Base URL resolution order:
//  1. WithBaseURL option (takes precedence)
//  2. HYPERFLEET_API_BASE_URL env var (last-resort fallback)
//
// Returns an error if the base URL is missing or invalid.
// This function owns the environment variable fallback logic; callers should
// pass the configured value via WithBaseURL if available, otherwise NewClient
// reads the env var as a last resort.
func NewClient(opts ...ClientOption) (Client, error) {
	c := &httpClient{
		config: DefaultClientConfig(),
	}

	// Apply options (including WithBaseURL if provided by caller)
	for _, opt := range opts {
		opt(c)
	}

	// Last-resort fallback: read env var if base URL not set via options
	if c.config.BaseURL == "" {
		c.config.BaseURL = BaseURLFromEnv()
	}

	// Validate base URL is configured (either via option or env var)
	if c.config.BaseURL == "" {
		return nil, fmt.Errorf(
			"HyperFleet API base URL not configured: set via WithBaseURL option or %s environment variable",
			EnvBaseURL)
	}

	var err error
	c.baseURL, c.origin, err = parseBaseURL(c.config.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid HyperFleet API base URL: %w", err)
	}

	// Create HTTP client if not provided
	if c.client == nil {
		client, err := newHTTPClient(c.config.Timeout, c.config.CAFile)
		if err != nil {
			return nil, fmt.Errorf("failed to create HyperFleet API HTTP client: %w", err)
		}
		c.client = client
	}
	c.installRedirectPolicy()

	// Initialize the token source if auth is configured
	if c.config.Auth != nil && c.config.Auth.TokenPath != "" {
		c.tokenSource = newFileTokenSource(c.config.Auth.TokenPath, c.config.Auth.TokenCacheTTL)
		c.authScheme = c.config.Auth.Scheme
		if c.authScheme == "" {
			c.authScheme = DefaultAuthScheme
		}
	}

	return c, nil
}

// BaseURLFromEnv returns the base URL from environment variable
func BaseURLFromEnv() string {
	return os.Getenv(EnvBaseURL)
}

// APIVersionFromEnv returns the API version from environment variable
func APIVersionFromEnv() string {
	version := os.Getenv(EnvAPIVersion)
	if version == "" {
		return "v1"
	}
	return version
}

// -----------------------------------------------------------------------------
// Client Interface Implementation
// -----------------------------------------------------------------------------

// Do executes an HTTP request with retry logic
func (c *httpClient) Do(ctx context.Context, req *Request) (*Response, error) {
	if req == nil {
		return nil, errors.New("request cannot be nil")
	}
	resolvedURL, err := c.resolveURL(req.URL)
	if err != nil {
		return nil, apierrors.NewAPIError(req.Method, req.URL, 0, "", nil, 0, 0, err)
	}

	// Determine retry configuration
	retryAttempts := c.config.RetryAttempts
	if req.RetryAttempts != nil {
		retryAttempts = *req.RetryAttempts
	}
	// Normalize to ensure at least 1 attempt - zero or negative values would skip the loop entirely
	if retryAttempts < 1 {
		retryAttempts = 1
	}

	backoffStrategy := c.config.RetryBackoff
	if req.RetryBackoff != nil {
		backoffStrategy = *req.RetryBackoff
	}

	var lastErr error
	var lastResp *Response
	startTime := time.Now()

	for attempt := 1; attempt <= retryAttempts; attempt++ {
		// Check context before each attempt
		if err := ctx.Err(); err != nil {
			return nil, apierrors.NewAPIError(req.Method, req.URL, 0, "", nil, attempt,
				time.Since(startTime), fmt.Errorf("context canceled: %w", err))
		}

		resp, err := c.doRequest(ctx, req, resolvedURL)
		if err != nil {
			// The server may have committed the request before redirecting.
			if errors.Is(err, errRedirectOrigin) {
				return nil, apierrors.NewAPIError(req.Method, req.URL, 0, "", nil, attempt,
					time.Since(startTime), err)
			}
			lastErr = err
			slog.WarnContext(ctx, "hyperfleet api request failed",
				"attempt", attempt, "max_attempts", retryAttempts, "error", err)
		} else {
			resp.Attempts = attempt
			resp.Duration = time.Since(startTime)

			// Success or non-retryable error
			if resp.IsSuccess() || !resp.IsRetryable() {
				return resp, nil
			}

			lastResp = resp
			lastErr = fmt.Errorf("HTTP %d: %s", resp.StatusCode, resp.Status)
			slog.WarnContext(ctx, "hyperfleet api request returned retryable status",
				"status_code", resp.StatusCode, "attempt", attempt, "max_attempts", retryAttempts)
		}

		// Don't sleep after the last attempt
		if attempt < retryAttempts {
			delay := c.calculateBackoff(attempt, backoffStrategy)
			slog.InfoContext(ctx, "retrying request", "delay", delay)

			select {
			case <-ctx.Done():
				return nil, apierrors.NewAPIError(req.Method, req.URL, 0, "", nil, attempt,
					time.Since(startTime), fmt.Errorf("context canceled during retry: %w", ctx.Err()))
			case <-time.After(delay):
				// Continue to next attempt
			}
		}
	}

	// All retries exhausted - return APIError with full details
	duration := time.Since(startTime)
	if lastResp != nil {
		lastResp.Duration = duration
		return lastResp, apierrors.NewAPIError(
			req.Method,
			req.URL,
			lastResp.StatusCode,
			lastResp.Status,
			lastResp.Body,
			retryAttempts,
			duration,
			lastErr,
		)
	}

	return nil, apierrors.NewAPIError(req.Method, req.URL, 0, "", nil, retryAttempts, duration, lastErr)
}

type apiOrigin struct {
	scheme string
	host   string
	port   string
}

func getOrigin(u *url.URL) (apiOrigin, error) {
	if u == nil || u.Opaque != "" || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return apiOrigin{}, errors.New("URL must be an absolute HTTP or HTTPS URL with a host")
	}

	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return apiOrigin{scheme: u.Scheme, host: strings.ToLower(u.Hostname()), port: port}, nil
}

func validatePath(u *url.URL) error {
	if u.Path == "" || u.Path == "/" {
		return nil
	}
	// Cleaning the decoded path must not change the base-path boundary.
	trimmed := strings.TrimSuffix(u.Path, "/")
	if path.Clean(trimmed) != trimmed {
		return errors.New("URL contains an ambiguous path")
	}
	return nil
}

func parseBaseURL(raw string) (*url.URL, apiOrigin, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, apiOrigin{}, errors.New("malformed URL")
	}
	origin, err := getOrigin(u)
	if err != nil {
		return nil, apiOrigin{}, err
	}
	if u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") {
		return nil, apiOrigin{}, errors.New("URL must not contain a query or fragment")
	}
	if err := validatePath(u); err != nil {
		return nil, apiOrigin{}, err
	}
	return u, origin, nil
}

// resolveURL validates every initial request after resolving it. Relative paths
// are appended to the base path, even when they start with a slash.
func (c *httpClient) resolveURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("malformed HyperFleet API request URL")
	}
	if !u.IsAbs() {
		if strings.HasPrefix(raw, "//") {
			return "", errors.New("HyperFleet API request URL must not contain a host without a scheme")
		}
		raw = strings.TrimSuffix(c.baseURL.String(), "/") + "/" + strings.TrimPrefix(raw, "/")
		u, err = url.Parse(raw)
		if err != nil {
			return "", errors.New("malformed HyperFleet API request URL")
		}
	}

	origin, err := getOrigin(u)
	if err != nil {
		return "", err
	}
	if origin != c.origin {
		return "", errors.New("request URL is outside the configured HyperFleet API origin")
	}
	basePath := strings.TrimSuffix(c.baseURL.Path, "/")
	if basePath != "" {
		if u.Path != basePath && !strings.HasPrefix(u.Path, basePath+"/") {
			return "", errors.New("request URL is outside the configured HyperFleet API base path")
		}
		if err := validatePath(u); err != nil {
			return "", err
		}
	}
	return raw, nil
}

func (c *httpClient) installRedirectPolicy() {
	// Don't modify an http.Client the caller may also use elsewhere.
	client := *c.client
	checkRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		// Redirects must stay on the configured origin but may leave the base path.
		origin, err := getOrigin(req.URL)
		if err != nil || origin != c.origin {
			return errRedirectOrigin
		}
		if len(via) >= maxRedirects {
			return errRedirectLimit
		}
		if checkRedirect != nil {
			if err := checkRedirect(req, via); err != nil {
				return err
			}
			// A custom callback can change the destination.
			origin, err := getOrigin(req.URL)
			if err != nil || origin != c.origin {
				return errRedirectOrigin
			}
		}
		return nil
	}
	c.client = &client
}

// doRequest performs a single HTTP request without retry logic
func (c *httpClient) doRequest(ctx context.Context, req *Request, resolvedURL string) (*Response, error) {
	// Create child span for this HTTP request (new span_id, same trace_id as parent event)
	// Use method-only span name to avoid high cardinality; URL is in attributes
	spanName := fmt.Sprintf("HTTP %s", req.Method)
	ctx, span := otel.Tracer("http-client").Start(ctx, spanName)
	span.SetAttributes(
		attribute.String("http.request.method", req.Method),
		attribute.String("url.full", resolvedURL),
	)
	defer span.End()

	// Update logger context with new span_id for this request
	ctx = logctx.WithOTelTraceContext(ctx)

	// Determine timeout
	timeout := c.config.Timeout
	if req.Timeout > 0 {
		timeout = req.Timeout
	}

	// Create context with timeout
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Create HTTP request
	var body io.Reader
	if len(req.Body) > 0 {
		body = bytes.NewReader(req.Body)
	}

	httpReq, err := http.NewRequestWithContext(reqCtx, req.Method, resolvedURL, body)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP request: %w", err)
	}

	// Add default headers
	for k, v := range c.config.DefaultHeaders {
		httpReq.Header.Set(k, v)
	}

	// Add request-specific headers (override defaults)
	for k, v := range req.Headers {
		httpReq.Header.Set(k, v)
	}

	// Inject the auth header
	if c.tokenSource != nil {
		tok, authErr := c.tokenSource.get()
		if authErr != nil {
			return nil, fmt.Errorf("getting auth token: %w", authErr)
		}
		httpReq.Header.Set("Authorization", c.authScheme+" "+tok)
	}

	// Set default Content-Type for requests with body
	if len(req.Body) > 0 && httpReq.Header.Get("Content-Type") == "" {
		httpReq.Header.Set("Content-Type", "application/json")
	}

	// Set User-Agent header (respect explicit caller override)
	if httpReq.Header.Get("User-Agent") == "" {
		httpReq.Header.Set("User-Agent", version.UserAgent())
	}

	// Inject OpenTelemetry trace context into headers (W3C Trace Context format)
	// This propagates trace_id and span_id via the 'traceparent' header
	otel.GetTextMapPropagator().Inject(reqCtx, propagation.HeaderCarrier(httpReq.Header))

	// Execute request
	slog.DebugContext(ctx, "hyperfleet api request", "method", req.Method)
	httpResp, err := c.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("HTTP request failed: %w", err)
	}
	defer func() {
		if closeErr := httpResp.Body.Close(); closeErr != nil {
			slog.WarnContext(ctx, "failed to close response body", "error", closeErr)
		}
	}()

	// Read response body
	respBody, err := io.ReadAll(httpResp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	response := &Response{
		StatusCode: httpResp.StatusCode,
		Status:     httpResp.Status,
		Headers:    httpResp.Header,
		Body:       respBody,
	}

	slog.DebugContext(ctx, "hyperfleet api response", "status_code", response.StatusCode, "status", response.Status)

	return response, nil
}

// calculateBackoff calculates the delay before the next retry attempt
func (c *httpClient) calculateBackoff(attempt int, strategy BackoffStrategy) time.Duration {
	baseDelay := c.config.BaseDelay
	maxDelay := c.config.MaxDelay

	var delay time.Duration

	switch strategy {
	case BackoffExponential:
		// Exponential backoff: baseDelay * 2^(attempt-1)
		delay = time.Duration(float64(baseDelay) * math.Pow(2, float64(attempt-1)))
	case BackoffLinear:
		// Linear backoff: baseDelay * attempt
		delay = baseDelay * time.Duration(attempt)
	case BackoffConstant:
		// Constant backoff: always baseDelay
		delay = baseDelay
	default:
		delay = baseDelay
	}

	// Add jitter (±10%) to prevent thundering herd
	// Using crypto/rand for secure random number generation
	n, err := rand.Int(rand.Reader, big.NewInt(1000))
	if err != nil {
		n = big.NewInt(500) // fallback to midpoint on error
	}
	jitterFrac := float64(n.Int64()) / 1000.0 // [0.0, 1.0)
	jitter := time.Duration(
		jitterFrac*0.2*float64(delay) - 0.1*float64(delay),
	)
	delay += jitter

	// Cap at max delay
	if delay > maxDelay {
		delay = maxDelay
	}

	return delay
}

// -----------------------------------------------------------------------------
// Convenience Methods
// -----------------------------------------------------------------------------

// Get performs a GET request
func (c *httpClient) Get(ctx context.Context, url string, opts ...RequestOption) (*Response, error) {
	req := &Request{
		Method: http.MethodGet,
		URL:    url,
	}
	for _, opt := range opts {
		opt(req)
	}
	return c.Do(ctx, req)
}

// Post performs a POST request
func (c *httpClient) Post(ctx context.Context, url string, body []byte, opts ...RequestOption) (*Response, error) {
	req := &Request{
		Method: http.MethodPost,
		URL:    url,
		Body:   body,
	}
	for _, opt := range opts {
		opt(req)
	}
	return c.Do(ctx, req)
}

// Put performs a PUT request
func (c *httpClient) Put(ctx context.Context, url string, body []byte, opts ...RequestOption) (*Response, error) {
	req := &Request{
		Method: http.MethodPut,
		URL:    url,
		Body:   body,
	}
	for _, opt := range opts {
		opt(req)
	}
	return c.Do(ctx, req)
}

// Patch performs a PATCH request
func (c *httpClient) Patch(ctx context.Context, url string, body []byte, opts ...RequestOption) (*Response, error) {
	req := &Request{
		Method: http.MethodPatch,
		URL:    url,
		Body:   body,
	}
	for _, opt := range opts {
		opt(req)
	}
	return c.Do(ctx, req)
}

// Delete performs a DELETE request
func (c *httpClient) Delete(ctx context.Context, url string, opts ...RequestOption) (*Response, error) {
	req := &Request{
		Method: http.MethodDelete,
		URL:    url,
	}
	for _, opt := range opts {
		opt(req)
	}
	return c.Do(ctx, req)
}

// BaseURL returns the configured base URL for API requests
func (c *httpClient) BaseURL() string {
	return c.config.BaseURL
}
