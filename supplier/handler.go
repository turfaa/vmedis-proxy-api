package supplier

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/listquery"
)

type ApiHandler struct {
	service *Service
}

func NewApiHandler(service *Service) *ApiHandler {
	return &ApiHandler{service: service}
}

// GetSuppliers handles requests to get all the suppliers, or one page of a
// search when q, page or pageSize is given.
func (h *ApiHandler) GetSuppliers(c *gin.Context) {
	if query := c.Request.URL.Query(); query.Has("q") || query.Has("page") || query.Has("pageSize") {
		h.searchSuppliers(c)
		return
	}

	suppliers, err := h.service.GetSuppliers(c.Request.Context())
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get suppliers: %w", err))
		return
	}

	c.JSON(http.StatusOK, SuppliersResponse{Suppliers: suppliers})
}

func (h *ApiHandler) searchSuppliers(c *gin.Context) {
	query, err := listquery.Parse(c)
	if err != nil {
		gin2.RespondError(c, http.StatusBadRequest, fmt.Errorf("invalid request: %w", err))
		return
	}

	suppliers, total, err := h.service.SearchSuppliers(c.Request.Context(), query.Search, query.Offset(), query.PageSize)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to search suppliers: %w", err))
		return
	}

	c.JSON(http.StatusOK, SuppliersSearchResponse{
		Suppliers: suppliers,
		Total:     total,
		Page:      query.Page,
		PageSize:  query.PageSize,
	})
}

// DumpSuppliers handles requests to start dumping the suppliers from vmedis to
// the DB. Only one dump runs at a time.
func (h *ApiHandler) DumpSuppliers(c *gin.Context) {
	if err := h.service.StartDumpSuppliersFromVmedisToDB(c.Request.Context()); err != nil {
		if errors.Is(err, ErrDumpInProgress) {
			c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
			return
		}

		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to start dumping suppliers: %w", err))
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "dumping suppliers from vmedis to db"})
}

// GetDumpStatus handles requests to get whether a supplier dump is in progress.
func (h *ApiHandler) GetDumpStatus(c *gin.Context) {
	status, err := h.service.GetDumpStatus(c.Request.Context())
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get supplier dump status: %w", err))
		return
	}

	c.JSON(http.StatusOK, status)
}
