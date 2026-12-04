package vmedisv2

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

// Client calls the vmedis report API, the one behind the "-v2" report pages
// (served from report.vmedis.com), through the gateway, for one apotek.
type Client struct {
	gateway gatewayCaller
	appID   string
	reg     string
	// userID is the vmedis user ("uid") writes are recorded under. Zero when
	// not configured; only the journal calls need it.
	userID int
}

type gatewayCaller interface {
	Call(ctx context.Context, req GatewayRequest, responseTarget any) error
}

// New creates a Client for the apotek identified by appID (the "a" and
// "login_a" parameters the report pages send, e.g. "v7965") and reg (the
// "reg" parameter, e.g. "db8c").
func New(gateway *GatewayClient, appID, reg string) *Client {
	return &Client{
		gateway: gateway,
		appID:   appID,
		reg:     reg,
	}
}

// WithUserID returns a copy of c that sends userID as the "uid" parameter, the
// vmedis user writes (e.g. journal entries) are recorded under.
func (c *Client) WithUserID(userID int) *Client {
	clone := *c
	clone.userID = userID
	return &clone
}

// reportApiVersion is the Target-Version the report pages call the report
// API with.
const reportApiVersion = "apivi"

// callReport POSTs payload, plus the parameters identifying the apotek, to
// the report API endpoint at targetUrl.
func (c *Client) callReport(ctx context.Context, targetUrl string, payload map[string]any, responseTarget any) error {
	return c.callReportWithOptions(ctx, targetUrl, payload, responseTarget, false)
}

// callReportOnce is callReport without retries, for writes that must not be
// sent twice.
func (c *Client) callReportOnce(ctx context.Context, targetUrl string, payload map[string]any, responseTarget any) error {
	return c.callReportWithOptions(ctx, targetUrl, payload, responseTarget, true)
}

func (c *Client) callReportWithOptions(ctx context.Context, targetUrl string, payload map[string]any, responseTarget any, noRetry bool) error {
	if c.appID == "" || c.reg == "" {
		return fmt.Errorf("vmedis v2 app id and reg must be configured")
	}

	payloadJson, _ := json.Marshal(payload)
	telemetry.Printf(ctx, "POST %s %s", targetUrl, payloadJson)

	params := make(map[string]any, len(payload)+3)
	for k, v := range payload {
		params[k] = v
	}
	params["a"] = c.appID
	params["login_a"] = c.appID
	params["reg"] = c.reg

	return c.gateway.Call(ctx, GatewayRequest{
		TargetUrl:     targetUrl,
		TargetVersion: reportApiVersion,
		TargetOptions: GatewayTargetOptions{Method: "POST"},
		Payload:       params,
		NoRetry:       noRetry,
	}, responseTarget)
}
