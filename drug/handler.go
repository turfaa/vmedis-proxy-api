package drug

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	"github.com/turfaa/vmedis-proxy-api/pkg2/time2"
)

// ApiHandler is the handler for drug-related APIs.
type ApiHandler struct {
	service                    *Service
	stockOpnameLookupStartTime time.Time
}

// GetDrugs handles requests to get all drugs.
func (h *ApiHandler) GetDrugs(c *gin.Context) {
	drugs, err := h.service.GetDrugs(c.Request.Context())
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get drugs: %w", err))
		return
	}

	for i, drug := range drugs {
		drug.Units = filterUnits(drug.Units)
		drugs[i] = drug
	}

	c.JSON(200, DrugsResponse{Drugs: drugs})
}

// GetDrugsToStockOpname handles requests to get the drugs to stock opname.
func (h *ApiHandler) GetDrugsToStockOpname(c *gin.Context) {
	mode := strings.ToLower(c.DefaultQuery("mode", "sales-based"))

	switch mode {
	case "conservative":
		h.GetConservativeDrugsToStockOpname(c)

	case "sales-based":
		h.GetSalesBasedDrugsToStockOpname(c)

	default:
		c.JSON(400, gin.H{
			"error": fmt.Sprintf("invalid mode: %s", mode),
		})
	}
}

// GetConservativeDrugsToStockOpname handles requests to get the drugs to stock opname based on all drugs.
func (h *ApiHandler) GetConservativeDrugsToStockOpname(c *gin.Context) {
	_, todayUntil, err := time2.GetOneDayFromQuery(c)
	if err != nil {
		c.JSON(400, gin.H{
			"error": fmt.Sprintf("failed to parse date query: %s", err),
		})
		return
	}

	yesterdayUntil := todayUntil.Add(-24 * time.Hour)

	drugs, err := h.service.GetDrugsToStockOpname(c.Request.Context(), h.stockOpnameLookupStartTime, yesterdayUntil)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get drugs to stock opname: %w", err))
		return
	}

	c.JSON(200, DrugsResponse{Drugs: drugs})
}

// GetSalesBasedDrugsToStockOpname handles requests to get the drugs to stock opname based on sales in the last month.
func (h *ApiHandler) GetSalesBasedDrugsToStockOpname(c *gin.Context) {
	_, todayUntil, err := time2.GetOneDayFromQuery(c)
	if err != nil {
		c.JSON(400, gin.H{
			"error": fmt.Sprintf("failed to parse date query: %s", err),
		})
		return
	}

	yesterdayUntil := todayUntil.Add(-24 * time.Hour)

	drugs, err := h.service.GetSalesBasedDrugsToStockOpname(c.Request.Context(), h.stockOpnameLookupStartTime, yesterdayUntil)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get sales-based drugs to stock opname: %w", err))
		return
	}

	c.JSON(200, DrugsResponse{Drugs: drugs})
}

// DumpDrugs handles requests to dump the drugs.
func (h *ApiHandler) DumpDrugs(c *gin.Context) {
	// The dump outlives the request: keep its trace, not its cancellation.
	ctx := context.WithoutCancel(c.Request.Context())
	go func() {
		if err := h.service.DumpDrugsFromVmedisToDB(ctx); err != nil {
			telemetry.Printf(ctx, "failed to dump drugs: %s", err)
		}
	}()

	c.JSON(200, gin.H{
		"message": "dumping drugs",
	})
}

// NewApiHandler creates a new ApiHandler.
func NewApiHandler(config ApiHandlerConfig) *ApiHandler {
	startTime := time.Date(config.StockOpnameLookupStartDate.Year(), config.StockOpnameLookupStartDate.Month(), config.StockOpnameLookupStartDate.Day(), 0, 0, 0, 0, time.Local)
	return &ApiHandler{
		service:                    config.Service,
		stockOpnameLookupStartTime: startTime,
	}
}
