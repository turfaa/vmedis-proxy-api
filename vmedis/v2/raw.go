package vmedisv2

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"go.opentelemetry.io/otel/attribute"

	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	"github.com/turfaa/vmedis-proxy-api/vmedis/internal/vmetrics"
)

// IdentityParams are the parameters CallRaw sets itself: they say whose data
// a call reaches (the apotek) and who makes it (the user). A caller's params
// may not contain them, at any depth.
var IdentityParams = []string{"a", "login_a", "reg", "uid", "login_uid"}

// ErrTooLarge is returned by CallRaw when vmedis answers with more than the
// allowed bytes.
var ErrTooLarge = errors.New("vmedis answered with more than the allowed size")

// RejectedError is vmedis' (or its gateway's) own refusal of a call, e.g. a
// missing parameter. The call was answered, so it did not go through.
// Message may repeat a parameter, so Error leaves it out: an error's text
// ends up in spans and logs.
type RejectedError struct {
	Message string
}

func (e *RejectedError) Error() string { return "vmedis rejected the call" }

// UnknownOutcomeError is a server error that carries vmedis' message, such as
// the HTTP 500 it answers a missing parameter with. Vmedis may have acted
// before failing, so the call's outcome is not known. Error leaves Message
// out, like RejectedError's.
type UnknownOutcomeError struct {
	Status  int
	Message string
}

func (e *UnknownOutcomeError) Error() string {
	return fmt.Sprintf("vmedis answered HTTP %d with an error", e.Status)
}

// RawOptions tune CallRaw.
type RawOptions struct {
	// MaxBytes limits the size of the gateway's answer. Zero means 8 MB.
	MaxBytes int64
}

// renewTokenVersion is the Target-Version */renew-token was seen called with
// (the journal spike), unlike the report API's apivi.
const renewTokenVersion = "api7"

// RawTargetVersion is the Target-Version CallRaw sends for endpoint.
func RawTargetVersion(endpoint string) string {
	if strings.HasSuffix(endpoint, "/renew-token") {
		return renewTokenVersion
	}
	return reportApiVersion
}

// rawGetEndpoints are the endpoints vmedis only routes as GET: with POST it
// answers "Halaman yang Anda tuju tidak ditemukan (ERR-RT404)". Their pages
// call them with mutationOptions {method:"GET"}.
var rawGetEndpoints = map[string]bool{
	"lap-laba-rugi-v2/get-laba-rugi": true,
}

// RawTargetMethod is the method CallRaw asks the gateway to call endpoint
// with: POST, except for rawGetEndpoints.
func RawTargetMethod(endpoint string) string {
	if rawGetEndpoints[endpoint] {
		return http.MethodGet
	}
	return http.MethodPost
}

// CallRaw calls any report API endpoint with params once, without retries, and
// returns vmedis' decrypted answer as raw JSON. The gateway is always POSTed
// to, with params in the encrypted body; RawTargetMethod is the method it
// calls the endpoint with. It sets the parameters that
// identify the apotek and the user (IdentityParams) itself. Unlike callReport
// it never logs the parameters or the answer, so it may carry any data.
//
// A *RejectedError means vmedis answered with a refusal; any other error
// (a timeout, a connection error, an answer it can't read) leaves the
// outcome unknown.
func (c *Client) CallRaw(ctx context.Context, endpoint string, params map[string]any, opts RawOptions) (raw json.RawMessage, err error) {
	ctx, span := telemetry.StartSpan(ctx, "vmedisv2.Client.CallRaw", attribute.String("vmedis.endpoint", endpoint))
	defer telemetry.EndSpan(span, &err)

	if c.appID == "" || c.reg == "" {
		return nil, fmt.Errorf("vmedis v2 app id and reg must be configured")
	}

	gateway, ok := c.gateway.(*GatewayClient)
	if !ok {
		return nil, fmt.Errorf("raw calls need the gateway client")
	}

	payload := make(map[string]any, len(params)+5)
	for k, v := range params {
		payload[k] = v
	}
	payload["a"] = c.appID
	payload["login_a"] = c.appID
	payload["reg"] = c.reg
	if c.userID != 0 {
		payload["uid"] = c.userID
		payload["login_uid"] = c.userID
	}

	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 8 << 20
	}

	raw, err = gateway.callRaw(ctx, GatewayRequest{
		TargetUrl:     endpoint,
		TargetVersion: RawTargetVersion(endpoint),
		TargetOptions: GatewayTargetOptions{Method: RawTargetMethod(endpoint)},
		Payload:       payload,
		NoRetry:       true,
	}, maxBytes)
	if err != nil {
		return nil, err
	}

	span.SetAttributes(attribute.Int("apotek.response_bytes", len(raw)))
	return raw, nil
}

// SecretValues are the values a result of CallRaw must never show: the
// gateway key and the parameters identifying the apotek.
func (c *Client) SecretValues() []string {
	values := []string{c.appID, c.reg}
	if gateway, ok := c.gateway.(*GatewayClient); ok {
		values = append(values, gateway.crypt.Key)
	}
	return values
}

// callRaw sends req once and returns the decrypted answer as raw JSON,
// reading at most maxBytes of it. It logs neither the request nor the answer.
func (c *GatewayClient) callRaw(ctx context.Context, req GatewayRequest, maxBytes int64) (json.RawMessage, error) {
	httpReq, err := c.buildHTTPRequest(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("build HTTP request: %w", err)
	}

	res, err := c.httpClient.Do(httpReq)
	if err != nil {
		vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeNetworkError)
		return nil, fmt.Errorf("do HTTP request: %w", err)
	}
	defer res.Body.Close()

	body, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeNetworkError)
		return nil, fmt.Errorf("read response body: %w", err)
	}
	if int64(len(body)) > maxBytes {
		vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeAPIError)
		return nil, ErrTooLarge
	}

	if res.StatusCode < 200 || res.StatusCode > 299 {
		vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeHTTPError)
		// A refusal says why, e.g. {"error":{"message":"Parameter 'login_a'
		// wajib diisi."}}. A server error without one leaves the outcome
		// unknown.
		if msg := gatewayErrorMessage(body); msg != "" {
			if res.StatusCode < 500 {
				return nil, &RejectedError{Message: msg}
			}
			return nil, &UnknownOutcomeError{Status: res.StatusCode, Message: msg}
		}
		return nil, fmt.Errorf("gateway answered HTTP %d", res.StatusCode)
	}

	envelope := struct {
		Error json.RawMessage `json:"error"`
		Data  *string         `json:"data"`
	}{}
	if err := json.Unmarshal(body, &envelope); err != nil {
		vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeAPIError)
		return nil, fmt.Errorf("the gateway's answer is not JSON")
	}

	switch msg, unclear := errorText(envelope.Error); {
	case msg != "":
		vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeAPIError)
		return nil, &RejectedError{Message: msg}
	case unclear:
		// An error field that says nothing can't be taken as a refusal:
		// the call may have gone through.
		vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeAPIError)
		return nil, &UnknownOutcomeError{Status: res.StatusCode, Message: "vmedis' answer has an error field that doesn't say what went wrong"}
	}

	if envelope.Data == nil || *envelope.Data == "" {
		vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeOK)
		return json.RawMessage("null"), nil
	}

	decrypted := c.crypt.xor([]byte(*envelope.Data))
	if !json.Valid(decrypted) {
		vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeAPIError)
		return nil, fmt.Errorf("vmedis' decrypted answer is not JSON")
	}

	vmetrics.RecordRequest(ctx, "v2", req.TargetUrl, vmetrics.OutcomeOK)
	return json.RawMessage(decrypted), nil
}

// gatewayErrorMessage is the message of an error answer such as
// {"error":{"message":"..."}} or {"error":"..."}, or "" if body isn't one.
func gatewayErrorMessage(body []byte) string {
	envelope := struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}{}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return ""
	}
	// An error status already says the call failed: an error field that
	// says nothing more is shown as it is.
	if msg, unclear := errorText(envelope.Error); msg != "" {
		return msg
	} else if unclear {
		return strings.TrimSpace(string(envelope.Error))
	}
	return envelope.Message
}

// errorText reads an "error" field, a string or an object with a message.
func errorText(raw json.RawMessage) (msg string, unclear bool) {
	switch strings.TrimSpace(string(raw)) {
	case "", "null", `""`, "false", "0", "{}", "[]":
		return "", false
	}

	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		return s, s == ""
	}

	var obj struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && strings.TrimSpace(obj.Message) != "" {
		return strings.TrimSpace(obj.Message), false
	}

	// true, a number, an object without a message...
	return "", true
}
