package stockopname

import (
	"context"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	"github.com/turfaa/vmedis-proxy-api/pkg2/time2"
)

type ApiHandler struct {
	service *Service
}

func (h *ApiHandler) GetStockOpnames(c *gin.Context) {
	from, to, err := time2.GetTimeRangeFromQuery(c)
	if err != nil {
		c.JSON(400, gin.H{
			"error": fmt.Sprintf("invalid time range: %s", err),
		})
		return
	}

	stockOpnames, err := h.service.GetStockOpnamesBetweenTime(c.Request.Context(), from, to)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get stock opnames: %w", err))
		return
	}

	c.JSON(200, StockOpnamesResponse{StockOpnames: stockOpnames})
}

func (h *ApiHandler) GetCompactedStockOpnames(c *gin.Context) {
	from, to, err := time2.GetTimeRangeFromQuery(c)
	if err != nil {
		c.JSON(400, gin.H{
			"error": fmt.Sprintf("invalid time range: %s", err),
		})
		return
	}

	stockOpnames, err := h.service.GetCompactedStockOpnamesBetweenTime(c.Request.Context(), from, to)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get stock opnames: %w", err))
		return
	}

	c.JSON(200, CompactedStockOpnamesResponse{StockOpnames: stockOpnames})
}

func (h *ApiHandler) GetStockOpnameSummaries(c *gin.Context) {
	from, to, err := time2.GetTimeRangeFromQuery(c)
	if err != nil {
		c.JSON(400, gin.H{
			"error": fmt.Sprintf("invalid time range: %s", err),
		})
		return
	}

	summaries, err := h.service.GetStockOpnameSummariesBetweenTime(c.Request.Context(), from, to)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get stock opname summaries: %w", err))
		return
	}

	c.JSON(200, SummariesResponse{Summaries: summaries})
}

func (h *ApiHandler) DumpTodayStockOpnames(c *gin.Context) {
	// The dump outlives the request: keep its trace, not its cancellation.
	ctx := context.WithoutCancel(c.Request.Context())
	go func() {
		if err := h.service.DumpTodayStockOpnamesFromVmedisToDB(ctx); err != nil {
			telemetry.Printf(ctx, "Failed to dump stock opnames from Vmedis to DB: %s", err)
		}
	}()

	c.JSON(200, gin.H{
		"message": "dumping stock opnames from vmedis to DB",
	})
}

func NewApiHandler(service *Service) *ApiHandler {
	return &ApiHandler{
		service: service,
	}
}
