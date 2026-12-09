package purchaseorder

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/pkg2/time2"
)

type ApiHandler struct {
	service *Service
}

func NewApiHandler(service *Service) *ApiHandler {
	return &ApiHandler{service: service}
}

// GetOptions handles requests to get what the create dialog needs: the
// templates, the signer and the vmedis supplier page.
func (h *ApiHandler) GetOptions(c *gin.Context) {
	options, err := h.service.GetOptions()
	if err != nil {
		h.writeError(c, "failed to get purchase order options", err)
		return
	}

	c.JSON(http.StatusOK, options)
}

// Create handles requests to create a purchase order.
func (h *ApiHandler) Create(c *gin.Context) {
	var req CreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid request: %s", err)})
		return
	}

	res, err := h.service.Create(c.Request.Context(), req, auth.FromGinContext(c).Email)
	if err != nil {
		h.writeError(c, "failed to create purchase order", err)
		return
	}

	status := http.StatusCreated
	if res.Replayed {
		status = http.StatusOK
	}

	c.JSON(status, res)
}

// List handles requests to list purchase orders.
func (h *ApiHandler) List(c *gin.Context) {
	filter := ListFilter{
		Query:      c.Query("q"),
		TemplateID: c.Query("templateId"),
		Status:     Status(c.Query("status")),
	}

	switch filter.Status {
	case "", StatusActive, StatusCancelled:
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid status %q, want active or cancelled", filter.Status)})
		return
	}

	var err error
	if from := c.Query("from"); from != "" {
		if filter.From, err = time2.BeginningOfDate(from); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid from: %s", err)})
			return
		}
	}

	if to := c.Query("to"); to != "" {
		if filter.Until, err = time2.EndOfDate(to); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid to: %s", err)})
			return
		}
	}

	for param, dst := range map[string]*int{
		"supplierVmedisId":    &filter.SupplierVmedisID,
		"createdByEmployeeId": &filter.CreatedByEmployeeID,
		"page":                &filter.Page,
		"pageSize":            &filter.PageSize,
	} {
		value := c.Query(param)
		if value == "" {
			continue
		}

		if *dst, err = strconv.Atoi(value); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid %s: %s", param, err)})
			return
		}
	}

	res, err := h.service.List(c.Request.Context(), filter)
	if err != nil {
		h.writeError(c, "failed to list purchase orders", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// GetItemDetails handles requests to get what vmedis has on the drugs to put
// on a purchase order: ?templateId=oot&codes=A,B.
func (h *ApiHandler) GetItemDetails(c *gin.Context) {
	req := ItemDetailsRequest{TemplateID: c.Query("templateId")}
	for _, codes := range c.QueryArray("codes") {
		req.Codes = append(req.Codes, strings.Split(codes, ",")...)
	}

	res, err := h.service.GetItemDetails(c.Request.Context(), req)
	if err != nil {
		h.writeError(c, "failed to get purchase order item details", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// RefreshItemDetails handles requests to fetch drugs from vmedis again and
// return their item details.
func (h *ApiHandler) RefreshItemDetails(c *gin.Context) {
	var req ItemDetailsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid request: %s", err)})
		return
	}

	res, err := h.service.RefreshItemDetails(c.Request.Context(), req)
	if err != nil {
		h.writeError(c, "failed to refresh purchase order item details", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// Cancel handles requests to cancel a purchase order.
func (h *ApiHandler) Cancel(c *gin.Context) {
	id, ok := h.parseID(c)
	if !ok {
		return
	}

	var req CancelRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid request: %s", err)})
		return
	}

	res, err := h.service.Cancel(c.Request.Context(), id, req, auth.FromGinContext(c).Email)
	if err != nil {
		h.writeError(c, "failed to cancel purchase order", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// ListCreators handles requests to list the employees who have created
// purchase orders.
func (h *ApiHandler) ListCreators(c *gin.Context) {
	res, err := h.service.ListCreators(c.Request.Context())
	if err != nil {
		h.writeError(c, "failed to list purchase order creators", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// Get handles requests to get a purchase order with its items.
func (h *ApiHandler) Get(c *gin.Context) {
	id, ok := h.parseID(c)
	if !ok {
		return
	}

	res, err := h.service.Get(c.Request.Context(), id)
	if err != nil {
		h.writeError(c, "failed to get purchase order", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// GetPDF handles requests to download a purchase order as a PDF.
func (h *ApiHandler) GetPDF(c *gin.Context) {
	id, ok := h.parseID(c)
	if !ok {
		return
	}

	pdf, err := h.service.RenderPDF(c.Request.Context(), id)
	if err != nil {
		h.writeError(c, "failed to render purchase order", err)
		return
	}

	c.Header("Content-Disposition", contentDisposition(pdf.Filename))
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "application/pdf", pdf.Content)
}

func (h *ApiHandler) parseID(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid purchase order id"})
		return 0, false
	}

	return uint(id), true
}

func (h *ApiHandler) writeError(c *gin.Context, message string, err error) {
	// The request's log line and span carry it; the body alone is not logged.
	_ = c.Error(fmt.Errorf("%s: %w", message, err))

	var validationErr *ValidationError

	switch {
	case errors.As(err, &validationErr):
		body := gin.H{"error": validationErr.Message}
		if len(validationErr.InvalidItems) > 0 {
			body["invalidItems"] = validationErr.InvalidItems
		}
		c.JSON(http.StatusBadRequest, body)

	case errors.Is(err, ErrAlreadyCancelled):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})

	case errors.Is(err, ErrVmedis):
		c.JSON(http.StatusBadGateway, gin.H{"error": fmt.Sprintf("%s: %s", message, err)})

	case errors.Is(err, ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": fmt.Sprintf("%s: %s", message, err)})

	case errors.Is(err, ErrNotConfigured):
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error()})

	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("%s: %s", message, err)})
	}
}

// contentDisposition returns an attachment Content-Disposition with both a
// plain ASCII filename and the UTF-8 one (RFC 6266).
func contentDisposition(filename string) string {
	return fmt.Sprintf(
		`attachment; filename="%s"; filename*=UTF-8''%s`,
		asciiFilename(filename),
		encodeExtValue(filename),
	)
}

// encodeExtValue percent-encodes s for an RFC 5987 ext-value: every byte
// outside attr-char, including ";", ",", "'", "(" and ")", which would end or
// confuse the parameter.
func encodeExtValue(s string) string {
	const hex = "0123456789ABCDEF"

	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isAttrChar(c) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}

	return b.String()
}

// isAttrChar reports whether c is an RFC 5987 attr-char.
func isAttrChar(c byte) bool {
	switch {
	case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		return true
	}

	return strings.IndexByte("!#$&+-.^_`|~", c) >= 0
}
