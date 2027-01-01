package vmedisv1

import (
	"context"
	"errors"
	"fmt"
	"io"

	"go.opentelemetry.io/otel/attribute"

	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

// AnyRedirect, among the allowed redirect paths, allows a redirect to any
// page.
const AnyRedirect = "*"

// maxPageBytes limits the HTML GetPageHTML reads.
const maxPageBytes = 5 << 20

// ErrPageTooLarge is returned by GetPageHTML for a page over 5 MB.
var ErrPageTooLarge = errors.New("vmedis page is larger than 5 MB")

// GetPageHTML returns the HTML vmedis serves at path to an active session,
// following redirects (vmedis' home page, for one, redirects). Errors never
// contain the session ID: the caller may show them.
func (c *Client) GetPageHTML(ctx context.Context, path string) (body []byte, err error) {
	ctx, span := telemetry.StartSpan(ctx, "vmedisv1.Client.GetPageHTML", attribute.String("vmedis.path", path))
	defer telemetry.EndSpan(span, &err)

	res, err := c.getWithRetry(ctx, path, c.tokenProvider.GetActiveToken, true, AnyRedirect)
	if err != nil {
		// getWithRetry's errors name the session ID.
		switch {
		case errors.Is(err, ErrInvalidToken):
			return nil, fmt.Errorf("GET %s: %w", path, ErrInvalidToken)
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return nil, fmt.Errorf("GET %s: %w", path, context.Cause(ctx))
		default:
			return nil, fmt.Errorf("GET %s: vmedis could not be reached", path)
		}
	}
	defer res.Body.Close()

	body, err = io.ReadAll(io.LimitReader(res.Body, maxPageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(body) > maxPageBytes {
		return nil, ErrPageTooLarge
	}

	span.SetAttributes(attribute.Int("apotek.response_bytes", len(body)))
	return body, nil
}
