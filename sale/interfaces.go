package sale

import (
	"context"

	"github.com/turfaa/vmedis-proxy-api/drug"
)

type DrugsGetter interface {
	GetDrugsByVmedisCodes(ctx context.Context, vmedisCodes []string) ([]drug.Drug, error)
}

// DrugRefreshQueue enqueues refreshes of the drugs a dump saw change.
type DrugRefreshQueue interface {
	EnqueueRefreshByVmedisCode(ctx context.Context, requests []drug.RefreshByVmedisCode) error
}
