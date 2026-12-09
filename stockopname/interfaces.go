package stockopname

import (
	"context"

	"github.com/turfaa/vmedis-proxy-api/drug"
)

// DrugRefreshQueue enqueues refreshes of the drugs a dump saw change.
type DrugRefreshQueue interface {
	EnqueueRefreshByVmedisCode(ctx context.Context, requests []drug.RefreshByVmedisCode) error
}
