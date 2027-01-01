package sale

import (
	"fmt"
	"net/http"
	"strconv"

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

	getSoldDrugs := s.service.GetSoldDrugsBetweenTime
	if raw := c.Query("saleLineNames"); raw != "" {
		withSaleLines, err := strconv.ParseBool(raw)
		if err != nil {
			c.JSON(400, gin.H{"error": fmt.Sprintf("invalid saleLineNames: %q is not a boolean", raw)})
			return
		}
		if withSaleLines {
			getSoldDrugs = s.service.GetSoldDrugsWithSaleLinesBetweenTime
		}
	}

	soldDrugs, err := getSoldDrugs(c.Request.Context(), from, to)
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

	daily := GenerateDailyHistory(stats)
	if err := s.service.AddReturnsToStatistics(c.Request.Context(), stats, daily); err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, err)
		return
	}

	c.JSON(
		200,
		StatisticsResponse{
			History:      stats,
			DailyHistory: daily,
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

// GetSalesDump reports the state of the on-demand sales dump.
func (h *ApiHandler) GetSalesDump(c *gin.Context) {
	status, err := h.service.SalesDumpStatus(c.Request.Context())
	dumpstatus.RespondRun(c, status, err)
}

// DumpSales starts an on-demand dump of the sales between the `from` and
// `until` dates (today when not given; see Service.StartSalesDump): 202
// while it runs, which the caller polls with GET /sales/dump, 200 when none
// was needed, 409 while a dump over other dates runs.
func (h *ApiHandler) DumpSales(c *gin.Context) {
	from, until, err := time2.GetTimeRangeFromQuery(c)
	if err != nil {
		gin2.RespondError(c, http.StatusBadRequest, err)
		return
	}

	status, err := h.service.StartSalesDump(c.Request.Context(), from, until)
	dumpstatus.RespondRun(c, status, err)
}

// StopSalesDump asks the running on-demand sales dump to stop: 202 until it
// has, which the caller polls with GET /sales/dump.
func (h *ApiHandler) StopSalesDump(c *gin.Context) {
	status, err := h.service.StopSalesDump(c.Request.Context())
	dumpstatus.RespondRun(c, status, err)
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
