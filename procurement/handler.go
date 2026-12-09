package procurement

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

type ApiHandler struct {
	service *Service
	// lastDumps tells how fresh the dumped data is. Nil when unknown.
	lastDumps *dumpstatus.Store
}

func (h *ApiHandler) DumpProcurements(c *gin.Context) {
	var request DumpProcurementsRequest
	if err := c.ShouldBindJSON(&request); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(400, gin.H{
			"error": fmt.Sprintf("invalid request: %s", err),
		})
		return
	}

	startDate, endDate, err := request.ExtractDates()
	if err != nil {
		c.JSON(400, gin.H{
			"error": fmt.Sprintf("invalid request, failed to extract dates: %s", err),
		})
		return
	}

	// The dump outlives the request: keep its trace, not its cancellation.
	ctx := context.WithoutCancel(c.Request.Context())
	go func() {
		if err := h.service.DumpProcurementsBetweenDatesFromVmedisToDB(ctx, startDate, endDate); err != nil {
			telemetry.Printf(ctx, "Failed to dump procurements from vmedis to DB: %s", err)
		}
	}()

	c.JSON(200, gin.H{
		"message": "dumping procurements from vmedis to DB",
	})
}

func (h *ApiHandler) GetRecommendations(c *gin.Context) {
	recommendations, err := h.service.GetRecommendations(c.Request.Context())
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get recommendations: %w", err))
		return
	}

	// We need to use the json/v2 renderer to make use of the "embed" behaviour.
	c.Render(200, gin2.JSONV2Renderer{Data: recommendations})
}

func (h *ApiHandler) DumpRecommendations(c *gin.Context) {
	// The dump outlives the request: keep its trace, not its cancellation.
	ctx := context.WithoutCancel(c.Request.Context())
	go func() {
		if err := h.service.DumpRecommendationsFromVmedisToRedis(ctx); err != nil {
			telemetry.Printf(ctx, "Failed to dump recommendations from vmedis to redis: %s", err)
		}
	}()

	c.JSON(200, gin.H{
		"message": "dumping recommendations from vmedis to redis",
	})
}

func (h *ApiHandler) GetRecommendationStatus(c *gin.Context) {
	status, err := h.service.GetRecommendationStatus(c.Request.Context())
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get recommendation status: %w", err))
		return
	}

	c.JSON(200, status)
}

func (h *ApiHandler) GetInvoiceCalculators(c *gin.Context) {
	calculators, err := h.service.GetInvoiceCalculators(c.Request.Context())
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get invoice calculators: %w", err))
		return
	}

	c.JSON(200, InvoiceCalculatorsResponse{Calculators: calculators})
}

func NewApiHandler(service *Service) *ApiHandler {
	return &ApiHandler{
		service: service,
	}
}

// WithLastDumps makes the handler report how fresh the dumped data is.
func (h *ApiHandler) WithLastDumps(lastDumps *dumpstatus.Store) *ApiHandler {
	h.lastDumps = lastDumps
	return h
}
