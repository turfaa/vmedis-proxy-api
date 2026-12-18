package sale

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

const (
	// salesSyncCooldown is how recent the last sales dump can be for a sync
	// request to start none: the data is as fresh as a new run would make it.
	salesSyncCooldown = time.Minute

	// salesSyncTimeout bounds one sync run, and is how long its running mark
	// lives if the process dies mid-run.
	salesSyncTimeout = 5 * time.Minute
)

var errSyncUnavailable = errors.New("sales sync is not available: the dump status store is not configured")

// SalesSyncStatus tells whether an on-demand sales sync is running and when
// the sales were last dumped (by a sync or by the scheduled dump).
type SalesSyncStatus struct {
	Running bool `json:"running"`
	// StartedAt is when the running sync started. Nil when none runs.
	StartedAt *time.Time `json:"startedAt"`
	// LastSyncedAt is when the sales dump last succeeded. Nil when unknown.
	LastSyncedAt *time.Time `json:"lastSyncedAt"`
}

// GetTodaySalesDump reports the state of the on-demand sales sync.
func (h *ApiHandler) GetTodaySalesDump(c *gin.Context) {
	if h.lastDumps == nil {
		gin2.RespondError(c, http.StatusServiceUnavailable, errSyncUnavailable)
		return
	}

	status, err := h.salesSyncStatus(c.Request.Context())
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, err)
		return
	}

	c.JSON(http.StatusOK, status)
}

// DumpTodaySales dumps today's sales from Vmedis now, so a sale made minutes ago
// can be found without waiting for the scheduled dump. The dump runs in the
// background: the answer is 202 with the running sync, and the caller polls
// GET /sales/dump until it stops running. Only one sync runs at a time; a
// request while one runs joins it. If the sales were dumped within
// salesSyncCooldown, nothing starts and the answer is 200.
func (h *ApiHandler) DumpTodaySales(c *gin.Context) {
	if h.lastDumps == nil {
		gin2.RespondError(c, http.StatusServiceUnavailable, errSyncUnavailable)
		return
	}

	ctx := c.Request.Context()

	last, ok, err := h.lastDumps.LastSuccess(ctx, dumpstatus.Sales)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, err)
		return
	}
	if ok && time.Since(last) < salesSyncCooldown {
		status, err := h.salesSyncStatus(ctx)
		if err != nil {
			gin2.RespondError(c, http.StatusInternalServerError, err)
			return
		}

		c.JSON(http.StatusOK, status)
		return
	}

	startedAt, started, err := h.lastDumps.TryStartRun(ctx, dumpstatus.Sales, salesSyncTimeout)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, err)
		return
	}

	if started {
		// The sync outlives the request: keep its trace, not its cancellation.
		runCtx := context.WithoutCancel(ctx)
		go h.runSalesSync(runCtx, startedAt)
	}

	status := SalesSyncStatus{Running: true, StartedAt: &startedAt}
	if ok {
		status.LastSyncedAt = &last
	}

	c.JSON(http.StatusAccepted, status)
}

func (h *ApiHandler) runSalesSync(ctx context.Context, startedAt time.Time) {
	defer func() {
		if err := h.lastDumps.FinishRun(ctx, dumpstatus.Sales, startedAt); err != nil {
			telemetry.Printf(ctx, "Failed to finish the sales sync: %s", err)
		}
	}()

	dumpCtx, cancel := context.WithTimeout(ctx, salesSyncTimeout)
	defer cancel()

	today := time.Now()
	telemetry.Printf(ctx, "Syncing today's sales from Vmedis on request")

	if err := h.dumpSales(dumpCtx, today, today); err != nil {
		telemetry.Printf(ctx, "Failed to sync today's sales: %s", err)
		return
	}

	if err := h.lastDumps.MarkSuccess(ctx, dumpstatus.Sales, time.Now()); err != nil {
		telemetry.Printf(ctx, "Failed to record the sales sync: %s", err)
	}

	// The statistics (today's totals) are cheap: refresh them too. Their
	// failure doesn't fail the sync, whose point is the sale lines.
	if h.dumpSalesFn == nil {
		if err := h.service.DumpTodaySalesStatisticsFromVmedisToDB(ctx); err != nil {
			telemetry.Printf(ctx, "Failed to dump today's sales statistics: %s", err)
		}
	}

	telemetry.Printf(ctx, "Synced today's sales from Vmedis")
}

func (h *ApiHandler) dumpSales(ctx context.Context, startDate, endDate time.Time) error {
	if h.dumpSalesFn != nil {
		return h.dumpSalesFn(ctx, startDate, endDate)
	}

	return h.service.DumpSalesBetweenDatesFromVmedisToDB(ctx, startDate, endDate)
}

func (h *ApiHandler) salesSyncStatus(ctx context.Context) (SalesSyncStatus, error) {
	var status SalesSyncStatus

	startedAt, running, err := h.lastDumps.Running(ctx, dumpstatus.Sales)
	if err != nil {
		return SalesSyncStatus{}, err
	}
	if running {
		status.Running = true
		status.StartedAt = &startedAt
	}

	last, ok, err := h.lastDumps.LastSuccess(ctx, dumpstatus.Sales)
	if err != nil {
		return SalesSyncStatus{}, err
	}
	if ok {
		status.LastSyncedAt = &last
	}

	return status, nil
}
