package debtpayment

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

// ApiHandler serves /api/v1/debt-payments. Nothing here is cached: the debts
// must be what vmedis has now, and the rest are writes or lists that must
// show a new file at once.
type ApiHandler struct {
	service *Service
}

func NewApiHandler(service *Service) *ApiHandler {
	return &ApiHandler{service: service}
}

// GetBankParticipants handles requests for the banks suppliers can be paid to.
func (h *ApiHandler) GetBankParticipants(c *gin.Context) {
	c.JSON(http.StatusOK, h.service.BankParticipants())
}

// ListDebts handles requests for the unpaid supplier invoices.
func (h *ApiHandler) ListDebts(c *gin.Context) {
	res, err := h.service.ListDebts(c.Request.Context())
	if err != nil {
		h.writeError(c, "failed to list debts", err)
		return
	}

	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, res)
}

// Preview handles requests for the default transfers paying invoices.
func (h *ApiHandler) Preview(c *gin.Context) {
	var req PreviewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.writeError(c, "invalid request", &BadRequestError{Message: fmt.Sprintf("permintaan tidak valid: %s", err)})
		return
	}

	res, err := h.service.Preview(c.Request.Context(), req)
	if err != nil {
		h.writeError(c, "failed to preview transfers", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// CreateFile handles requests to make an upload file. The response is the
// file itself, with its ID in X-File-Id.
func (h *ApiHandler) CreateFile(c *gin.Context) {
	var req CreateFileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.writeError(c, "invalid request", &BadRequestError{Message: fmt.Sprintf("permintaan tidak valid: %s", err)})
		return
	}

	file, err := h.service.CreateFile(c.Request.Context(), req, auth.FromGinContext(c).Email)
	if err != nil {
		h.writeError(c, "failed to create debt payment file", err)
		return
	}

	status := http.StatusCreated
	if file.Replayed {
		status = http.StatusOK
	}

	h.writeFile(c, status, file)
}

// ListFiles handles requests to list the files.
func (h *ApiHandler) ListFiles(c *gin.Context) {
	filter := ListFilter{
		Query:     c.Query("q"),
		CreatedBy: c.Query("createdBy"),
	}

	var err error
	if from := c.Query("from"); from != "" {
		if filter.From, err = time2.BeginningOfDate(from); err != nil {
			h.writeError(c, "invalid from", &BadRequestError{Message: fmt.Sprintf("from tidak valid: %s", err)})
			return
		}
	}

	if to := c.Query("to"); to != "" {
		if filter.Until, err = time2.EndOfDate(to); err != nil {
			h.writeError(c, "invalid to", &BadRequestError{Message: fmt.Sprintf("to tidak valid: %s", err)})
			return
		}
	}

	for param, dst := range map[string]*int{"page": &filter.Page, "pageSize": &filter.PageSize} {
		if value := c.Query(param); value != "" {
			if *dst, err = strconv.Atoi(value); err != nil {
				h.writeError(c, "invalid "+param, &BadRequestError{Message: fmt.Sprintf("%s tidak valid", param)})
				return
			}
		}
	}

	res, err := h.service.ListFiles(c.Request.Context(), filter)
	if err != nil {
		h.writeError(c, "failed to list debt payment files", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// ListCreators handles requests for the e-mails that have made files.
func (h *ApiHandler) ListCreators(c *gin.Context) {
	res, err := h.service.ListCreators(c.Request.Context())
	if err != nil {
		h.writeError(c, "failed to list debt payment file creators", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// GetFile handles requests for a file's details.
func (h *ApiHandler) GetFile(c *gin.Context) {
	id, ok := h.parseID(c)
	if !ok {
		return
	}

	res, err := h.service.GetFile(c.Request.Context(), id)
	if err != nil {
		h.writeError(c, "failed to get debt payment file", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// DownloadFile handles requests to download a file again.
func (h *ApiHandler) DownloadFile(c *gin.Context) {
	id, ok := h.parseID(c)
	if !ok {
		return
	}

	file, err := h.service.DownloadFile(c.Request.Context(), id, auth.FromGinContext(c).Email)
	if err != nil {
		h.writeError(c, "failed to download debt payment file", err)
		return
	}

	h.writeFile(c, http.StatusOK, file)
}

// ListBankAccounts handles requests for every supplier's saved account.
func (h *ApiHandler) ListBankAccounts(c *gin.Context) {
	res, err := h.service.ListBankAccounts(c.Request.Context())
	if err != nil {
		h.writeError(c, "failed to list bank accounts", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// GetBankAccount handles requests for a supplier's saved account.
func (h *ApiHandler) GetBankAccount(c *gin.Context) {
	supplierID, ok := h.parseSupplierID(c)
	if !ok {
		return
	}

	res, err := h.service.GetBankAccount(c.Request.Context(), supplierID)
	if err != nil {
		h.writeError(c, "failed to get supplier bank account", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// PutBankAccount handles requests to save a supplier's account.
func (h *ApiHandler) PutBankAccount(c *gin.Context) {
	supplierID, ok := h.parseSupplierID(c)
	if !ok {
		return
	}

	var req BankAccountInput
	if err := c.ShouldBindJSON(&req); err != nil {
		h.writeError(c, "invalid request", &BadRequestError{Message: fmt.Sprintf("permintaan tidak valid: %s", err)})
		return
	}

	res, err := h.service.PutBankAccount(c.Request.Context(), supplierID, req, auth.FromGinContext(c).Email)
	if err != nil {
		h.writeError(c, "failed to save supplier bank account", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// ListPayees handles requests for the saved payees of manual transfers.
func (h *ApiHandler) ListPayees(c *gin.Context) {
	res, err := h.service.ListPayees(c.Request.Context())
	if err != nil {
		h.writeError(c, "failed to list payees", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// CreatePayee handles requests to save a new payee.
func (h *ApiHandler) CreatePayee(c *gin.Context) {
	var req PayeeInput
	if err := c.ShouldBindJSON(&req); err != nil {
		h.writeError(c, "invalid request", &BadRequestError{Message: fmt.Sprintf("permintaan tidak valid: %s", err)})
		return
	}

	res, err := h.service.CreatePayee(c.Request.Context(), req, auth.FromGinContext(c).Email)
	if err != nil {
		h.writeError(c, "failed to save payee", err)
		return
	}

	c.JSON(http.StatusCreated, res)
}

// UpdatePayee handles requests to change a saved payee.
func (h *ApiHandler) UpdatePayee(c *gin.Context) {
	id, ok := h.parsePayeeID(c)
	if !ok {
		return
	}

	var req PayeeInput
	if err := c.ShouldBindJSON(&req); err != nil {
		h.writeError(c, "invalid request", &BadRequestError{Message: fmt.Sprintf("permintaan tidak valid: %s", err)})
		return
	}

	res, err := h.service.UpdatePayee(c.Request.Context(), id, req, auth.FromGinContext(c).Email)
	if err != nil {
		h.writeError(c, "failed to save payee", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// DeletePayee handles requests to remove a saved payee.
func (h *ApiHandler) DeletePayee(c *gin.Context) {
	id, ok := h.parsePayeeID(c)
	if !ok {
		return
	}

	if err := h.service.DeletePayee(c.Request.Context(), id, auth.FromGinContext(c).Email); err != nil {
		h.writeError(c, "failed to delete payee", err)
		return
	}

	c.Status(http.StatusNoContent)
}

// GetPayeeChanges handles requests for a saved payee's change log.
func (h *ApiHandler) GetPayeeChanges(c *gin.Context) {
	id, ok := h.parsePayeeID(c)
	if !ok {
		return
	}

	res, err := h.service.GetPayeeChanges(c.Request.Context(), id)
	if err != nil {
		h.writeError(c, "failed to get payee changes", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

func (h *ApiHandler) parsePayeeID(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		h.writeError(c, "invalid payee id", &BadRequestError{Message: "id penerima tidak valid"})
		return 0, false
	}

	return uint(id), true
}

func (h *ApiHandler) writeFile(c *gin.Context, status int, file FileContent) {
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, file.Filename))
	c.Header("Cache-Control", "no-store")
	c.Header("X-File-Id", strconv.FormatUint(uint64(file.ID), 10))
	c.Header("Access-Control-Expose-Headers", "Content-Disposition, X-File-Id")
	c.Data(status, "text/plain; charset=us-ascii", file.Content)
}

func (h *ApiHandler) parseID(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		h.writeError(c, "invalid file id", &BadRequestError{Message: "id file tidak valid"})
		return 0, false
	}

	return uint(id), true
}

func (h *ApiHandler) parseSupplierID(c *gin.Context) (int, bool) {
	id, err := strconv.Atoi(c.Param("vmedisId"))
	if err != nil || id <= 0 {
		h.writeError(c, "invalid supplier id", &BadRequestError{Message: "id supplier tidak valid"})
		return 0, false
	}

	return id, true
}

func (h *ApiHandler) writeError(c *gin.Context, message string, err error) {
	// The request's log line and span carry it; the body alone is not logged.
	_ = c.Error(fmt.Errorf("%s: %w", message, err))

	var (
		badRequest *BadRequestError
		validation *ValidationError
		conflict   *ConflictError
	)

	switch {
	case errors.As(err, &badRequest):
		c.JSON(http.StatusBadRequest, gin.H{"error": badRequest.Message})

	case errors.As(err, &validation):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "transfer belum valid", "problems": validation.Problems})

	case errors.As(err, &conflict):
		c.JSON(http.StatusConflict, gin.H{"error": conflict.Error(), "changedInvoices": conflict.ChangedInvoices})

	case errors.Is(err, ErrNotConfigured):
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error()})

	case errors.Is(err, ErrVmedis):
		c.JSON(http.StatusBadGateway, gin.H{"error": strings.SplitN(err.Error(), ": ", 2)[0]})

	case errors.Is(err, ErrPayeeNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": ErrPayeeNotFound.Error()})

	case errors.Is(err, ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "file tidak ditemukan"})

	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("%s: %s", message, err)})
	}
}
