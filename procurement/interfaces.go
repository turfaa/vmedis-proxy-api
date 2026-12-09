package procurement

import (
	"context"

	"github.com/turfaa/vmedis-proxy-api/drug"
)

// DrugRefreshQueue enqueues refreshes of the drugs a dump saw change.
type DrugRefreshQueue interface {
	EnqueueRefreshByVmedisCode(ctx context.Context, requests []drug.RefreshByVmedisCode) error
}

type DrugUnitsGetter interface {
	GetDrugUnitsByDrugVmedisCodes(ctx context.Context, drugVmedisCodes []string) (map[string][]drug.Unit, error)
}
