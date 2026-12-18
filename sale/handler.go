package sale

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	"github.com/turfaa/vmedis-proxy-api/pkg2/time2"
)

type ApiHandler struct {
	service *Service
	// lastDumps tells how fresh the dumped data is. Nil when unknown.
	lastDumps *dumpstatus.Store
	// dumpSalesFn replaces the Vmedis sales dump in tests.
	dumpSalesFn func(ctx context.Context, startDate, endDate time.Time) error
}

func (s *ApiHandler) GetSales(c *gin.Context) {
	from, to, err := time2.GetTimeRangeFromQuery(c)
	if err != nil {
		c.JSON(400, gin.H{
			"error": err.Error(),
		})
		return
	}

	sales, err := s.service.GetSalesBetweenTime(c.Request.Context(), from, to)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, err)
		return
	}

	c.JSON(200, SalesResponse{Sales: sales})
}

func (s *ApiHandler) GetSoldDrugs(c *gin.Context) {
	from, to, err := time2.GetTimeRangeFromQuery(c)
	if err != nil {
		c.JSON(400, gin.H{
			"error": err.Error(),
		})
		return
	}

	soldDrugs, err := s.service.GetSoldDrugsBetweenTime(c.Request.Context(), from, to)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, err)
		return
	}

	c.JSON(200, SoldDrugsResponse{Drugs: soldDrugs})
}

func (s *ApiHandler) GetSalesStatistics(c *gin.Context) {
	from, to, err := time2.GetTimeRangeFromQuery(c)
	if err != nil {
		c.JSON(400, gin.H{
			"error": err.Error(),
		})
		return
	}

	stats, err := s.service.GetSalesStatisticsBetweenTime(c.Request.Context(), from, to)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, err)
		return
	}

	c.JSON(
		200,
		StatisticsResponse{
			History:      stats,
			DailyHistory: GenerateDailyHistory(stats),
		},
	)
}

func (s *ApiHandler) GetSalesStatisticsSensors(c *gin.Context) {
	sensors, err := s.service.GetSalesStatisticsSensors(c.Request.Context())
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, err)
		return
	}

	c.JSON(200, sensors.ToStatisticsSensorsResponse())
}

func (s *ApiHandler) DumpTodaySales(c *gin.Context) {
	// The dump outlives the request: keep its trace, not its cancellation.
	ctx := context.WithoutCancel(c.Request.Context())
	go func() {
		if err := s.service.DumpTodaySalesStatisticsFromVmedisToDB(ctx); err != nil {
			telemetry.Printf(ctx, "Error dumping today's sales: %s", err)
		}
	}()

	c.JSON(200, gin.H{
		"message": "dumping today's sales",
	})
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
