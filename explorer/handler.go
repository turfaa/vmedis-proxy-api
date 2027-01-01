package explorer

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

// ApiHandler serves the explorer (Riset Vmedis), admin only and never cached.
type ApiHandler struct {
	service *Service
}

func NewApiHandler(service *Service) *ApiHandler {
	return &ApiHandler{service: service}
}

// PagesResponse lists vmedis' v2 pages.
type PagesResponse struct {
	Pages []MenuPage `json:"pages"`
}

// Pages handles requests to list the v2 pages of vmedis' menu, filtered by q.
func (h *ApiHandler) Pages(c *gin.Context) {
	pages, err := h.service.Lookup().Pages(c.Request.Context(), c.Query("q"))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, PagesResponse{Pages: pages})
}

// Page handles requests to look up one page's endpoints (?page=, ?refresh=).
func (h *ApiHandler) Page(c *gin.Context) {
	res, err := h.service.Page(c.Request.Context(), c.Query("page"), c.Query("refresh") == "true")
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

// Endpoint handles requests to class one endpoint (?name=).
func (h *ApiHandler) Endpoint(c *gin.Context) {
	res, err := h.service.Endpoint(c.Request.Context(), c.Query("name"))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

// Read handles requests to run an endpoint classed read.
func (h *ApiHandler) Read(c *gin.Context) {
	var req ReadRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		gin2.RespondError(c, http.StatusBadRequest, &ValidationError{Message: "invalid request: " + err.Error()})
		return
	}

	res, err := h.service.Read(c.Request.Context(), req)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

// ApprovedCall handles requests to run a call an admin approved in
// apotek-mcp, once: Idempotency-Key is the approval's ID.
func (h *ApiHandler) ApprovedCall(c *gin.Context) {
	var req ApprovedRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		gin2.RespondError(c, http.StatusBadRequest, &ValidationError{Message: "invalid request: " + err.Error()})
		return
	}

	res, err := h.service.RunApproved(c.Request.Context(), c.GetHeader("Idempotency-Key"), auth.FromGinContext(c).Email, req)
	if err != nil {
		writeError(c, err)
		return
	}

	switch res.Status {
	case CallFailed:
		_ = c.Error(errors.New("vmedis rejected an approved call"))
		c.JSON(http.StatusUnprocessableEntity, res)
	case CallUnknown:
		_ = c.Error(errors.New("vmedis didn't confirm an approved call"))
		c.JSON(http.StatusGatewayTimeout, res)
	default:
		c.JSON(http.StatusOK, res)
	}
}

// writeError answers a failed explorer request.
func writeError(c *gin.Context, err error) {
	var (
		validation    *ValidationError
		needsApproval *NeedsApprovalError
		rejected      *vmedisv2.RejectedError
	)
	switch {
	case errors.As(err, &validation), errors.Is(err, ErrInvalidEndpoint), errors.Is(err, ErrInvalidPage):
		gin2.RespondError(c, http.StatusBadRequest, err)
	case errors.As(err, &needsApproval):
		gin2.RespondError(c, http.StatusForbidden, err)
	case errors.Is(err, ErrPageNotFound):
		gin2.RespondError(c, http.StatusNotFound, err)
	case errors.Is(err, ErrAnswerTooLarge):
		gin2.RespondError(c, http.StatusRequestEntityTooLarge, err)
	case errors.As(err, &rejected):
		// vmedis' message may repeat a parameter: it goes in the answer,
		// not the request's log line.
		_ = c.Error(errors.New("vmedis rejected the call"))
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": rejected.Message})
	case errors.Is(err, ErrBusy):
		gin2.RespondError(c, http.StatusTooManyRequests, err)
	case errors.Is(err, ErrNoAnswer):
		gin2.RespondError(c, http.StatusGatewayTimeout, err)
	default:
		gin2.RespondError(c, http.StatusBadGateway, err)
	}
}
