package vmedisv2

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/turfaa/vmedis-proxy-api/pkg2/retry"
	"github.com/turfaa/vmedis-proxy-api/vmedis/internal/httputil"
	"github.com/turfaa/vmedis-proxy-api/vmedis/internal/vmetrics"
)

type GatewayClient struct {
	url         string
	httpClient  *http.Client
	crypt       Crypt
	retryConfig retry.Config
}

type GatewayRequest struct {
	TargetUrl     string
	TargetVersion string
	TargetOptions GatewayTargetOptions
	Payload       any

	// NoRetry sends the request once, without retrying transient failures.
	// Set it for writes that must not be repeated, since a failure after the
	// request was sent (e.g. a timeout) may still have written.
	NoRetry bool
}

type GatewayTargetOptions struct {
	// Method defaults to GET if not set.
	Method string
}

func (o GatewayTargetOptions) String() string {
	method := strings.ToUpper(o.Method)
	if method == "" {
		method = "GET"
	}

	return fmt.Sprintf(`{"method":"%s"}`, method)
}

func NewGatewayClient(baseUrl string, crypt *Crypt) *GatewayClient {
	return &GatewayClient{
		url:         baseUrl,
		httpClient:  &http.Client{Timeout: time.Minute, Transport: vmetrics.Transport("v2")},
		crypt:       *crypt,
		retryConfig: retry.DefaultConfig,
	}
}

// Call sends the request to the vmedis gateway, retrying transient failures,
// and decodes the response into responseTarget.
func (c *GatewayClient) Call(ctx context.Context, req GatewayRequest, responseTarget any) (err error) {
	ctx, span := vmetrics.Tracer().Start(ctx, "vmedis.gateway "+req.TargetUrl,
		trace.WithAttributes(attribute.String("vmedis.target", req.TargetUrl)),
	)
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	retryConfig := c.retryConfig
	if req.NoRetry {
		retryConfig.MaxRetries = 0
	}

	bodyBytes, err := retry.Do(ctx, retryConfig, func(ctx context.Context) ([]byte, error) {
		return c.doHTTPRequest(ctx, req)
	})
	if err != nil {
		return fmt.Errorf("call gateway target %s: %w", req.TargetUrl, err)
	}

	if err := c.parseHTTPResponseBody(bodyBytes, responseTarget); err != nil {
		// Includes errors the gateway reports with a success status.
		vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeAPIError)
		return fmt.Errorf("parse HTTP response body: %w", err)
	}

	vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeOK)
	return nil
}

func (c *GatewayClient) doHTTPRequest(ctx context.Context, req GatewayRequest) ([]byte, error) {
	httpReq, err := c.buildHTTPRequest(ctx, req)
	if err != nil {
		return nil, retry.Permanent(fmt.Errorf("build HTTP request: %w", err))
	}

	res, err := c.httpClient.Do(httpReq)
	if err != nil {
		vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeNetworkError)
		return nil, fmt.Errorf("do HTTP request: %w", err)
	}
	defer res.Body.Close()

	bodyBytes, readErr := io.ReadAll(res.Body)

	if err := httputil.EnsureSuccess(res); err != nil {
		vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeHTTPError)
		// The body says why, e.g. {"error":{"message":"Parameter 'login_a' wajib diisi."}}.
		return nil, fmt.Errorf("%w: %.500s", err, bodyBytes)
	}

	if readErr != nil {
		vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeNetworkError)
		return nil, fmt.Errorf("read response body: %w", readErr)
	}

	return bodyBytes, nil
}

func (c *GatewayClient) buildHTTPRequest(ctx context.Context, req GatewayRequest) (*http.Request, error) {
	body, err := c.buildHTTPRequestBody(req)
	if err != nil {
		return nil, fmt.Errorf("build HTTP body: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	if err := c.appendHeadersToHTTPReq(httpReq, req); err != nil {
		return nil, fmt.Errorf("append headers to HTTP request: %w", err)
	}

	return httpReq, nil
}

func (c *GatewayClient) buildHTTPRequestBody(req GatewayRequest) ([]byte, error) {
	payload, err := c.crypt.Encrypt(req.Payload)
	if err != nil {
		return nil, fmt.Errorf("encrypt payload: %w", err)
	}

	body := struct {
		Params string `json:"params"`
	}{
		Params: string(payload),
	}

	bodyBytes, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal body: %w", err)
	}

	return bodyBytes, nil
}

func (c *GatewayClient) appendHeadersToHTTPReq(httpReq *http.Request, gatewayReq GatewayRequest) error {
	httpReq.Header.Add("Content-Type", "application/json")

	targetUrl, err := c.crypt.EncryptToURLEncoded(gatewayReq.TargetUrl)
	if err != nil {
		return fmt.Errorf("encrypt target URL: %w", err)
	}
	httpReq.Header.Add("Target-Url", targetUrl)

	targetVersion, err := c.crypt.EncryptToURLEncoded(gatewayReq.TargetVersion)
	if err != nil {
		return fmt.Errorf("encrypt target version: %w", err)
	}
	httpReq.Header.Add("Target-Version", targetVersion)

	targetOptions, err := c.crypt.EncryptToURLEncoded(gatewayReq.TargetOptions.String())
	if err != nil {
		return fmt.Errorf("encrypt target options: %w", err)
	}
	httpReq.Header.Add("Target-Options", targetOptions)

	return nil
}

func (c *GatewayClient) parseHTTPResponseBody(bodyBytes []byte, responseTarget any) error {
	body := struct {
		// Error is a string or an object, depending on where the request failed.
		Error json.RawMessage `json:"error"`
		Data  string          `json:"data"`
	}{}

	if err := json.Unmarshal(bodyBytes, &body); err != nil {
		return fmt.Errorf("unmarshal response body %q: %w", string(bodyBytes), err)
	}

	if len(body.Error) > 0 && string(body.Error) != "null" && string(body.Error) != `""` {
		return fmt.Errorf("gateway error: %s", body.Error)
	}

	if err := c.crypt.Decrypt([]byte(body.Data), responseTarget); err != nil {
		return fmt.Errorf("decrypt response body to %T: %w", responseTarget, err)
	}

	return nil
}
