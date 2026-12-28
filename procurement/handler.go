package procurement

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/listquery"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

type ApiHandler struct {
	service *Service
	// lastDumps tells how fresh the dumped data is. Nil when unknown.
	lastDumps *dumpstatus.Store
}

// DumpProcurements starts an on-demand dump of the procurements between the
// `from` and `until` query dates, or the body's startDate and endDate (the
// last 14 days when neither is given; see Service.StartProcurementsDump):
// 202 while it runs, which the caller polls with GET /procurements/dump, 200
// when none was needed, 409 while a dump over other dates runs.
func (h *ApiHandler) DumpProcurements(c *gin.Context) {
	var request DumpProcurementsRequest
	if err := c.ShouldBindJSON(&request); err != nil && !errors.Is(err, io.EOF) {
		gin2.RespondError(c, http.StatusBadRequest, fmt.Errorf("invalid request: %w", err))
		return
	}
	if from := c.Query("from"); from != "" {
		request.StartDate = from
		request.EndDate = c.Query("until")
		if request.EndDate == "" {
			request.EndDate = time.Now().Format(time.DateOnly)
		}
	}

	startDate, endDate, err := request.ExtractDates()
	if err != nil {
		gin2.RespondError(c, http.StatusBadRequest, fmt.Errorf("invalid request, failed to extract dates: %w", err))
		return
	}

	status, err := h.service.StartProcurementsDump(c.Request.Context(), startDate, endDate)
	dumpstatus.RespondRun(c, status, err)
}

// GetProcurementsDump reports the state of the on-demand procurements dump.
func (h *ApiHandler) GetProcurementsDump(c *gin.Context) {
	status, err := h.service.ProcurementsDumpStatus(c.Request.Context())
	dumpstatus.RespondRun(c, status, err)
}

// StopProcurementsDump asks the running on-demand procurements dump to stop:
// 202 until it has, which the caller polls with GET /procurements/dump.
func (h *ApiHandler) StopProcurementsDump(c *gin.Context) {
	status, err := h.service.StopProcurementsDump(c.Request.Context())
	dumpstatus.RespondRun(c, status, err)
}

func (h *ApiHandler) GetRecommendations(c *gin.Context) {
	recommendations, err := h.service.GetRecommendations(c.Request.Context())
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get recommendations: %w", err))
		return
	}

	// With q, page or pageSize, only one page of the matching ones.
	if query := c.Request.URL.Query(); query.Has("q") || query.Has("page") || query.Has("pageSize") {
		lq, err := listquery.Parse(c)
		if err != nil {
			gin2.RespondError(c, http.StatusBadRequest, fmt.Errorf("invalid request: %w", err))
			return
		}

		result := SearchRecommendations(recommendations, lq.Search, lq.Offset(), lq.PageSize)
		result.Page, result.PageSize = lq.Page, lq.PageSize
		c.Render(200, gin2.JSONV2Renderer{Data: result})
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
