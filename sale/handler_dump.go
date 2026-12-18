package sale

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
)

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
