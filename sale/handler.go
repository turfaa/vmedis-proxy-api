package sale

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/time2"
)

type ApiHandler struct {
	service *Service
	// lastDumps tells how fresh the dumped data is. Nil when unknown.
	lastDumps *dumpstatus.Store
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

// GetTodaySalesDump reports the state of the on-demand dump of today's sales.
func (h *ApiHandler) GetTodaySalesDump(c *gin.Context) {
	status, err := h.service.TodaySalesDumpStatus(c.Request.Context())
	if err != nil {
		respondTodayDumpError(c, err)
		return
	}

	c.JSON(http.StatusOK, status)
}

// DumpTodaySales starts an on-demand dump of today's sales (see
// Service.StartTodaySalesDump): 202 while one runs, which the caller polls
// with GET /sales/dump, or 200 when none was needed.
func (h *ApiHandler) DumpTodaySales(c *gin.Context) {
	status, err := h.service.StartTodaySalesDump(c.Request.Context())
	if err != nil {
		respondTodayDumpError(c, err)
		return
	}

	code := http.StatusOK
	if status.Running {
		code = http.StatusAccepted
	}

	c.JSON(code, status)
}

func respondTodayDumpError(c *gin.Context, err error) {
	if errors.Is(err, ErrTodayDumpUnavailable) {
		gin2.RespondError(c, http.StatusServiceUnavailable, err)
		return
	}

	gin2.RespondError(c, http.StatusInternalServerError, err)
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
