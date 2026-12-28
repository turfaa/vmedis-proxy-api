package journal

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/pkg2/listquery"
)

type ApiHandler struct {
	service *Service
}

func NewApiHandler(service *Service) *ApiHandler {
	return &ApiHandler{service: service}
}

// Create handles requests to create a journal entry in vmedis. The
// Idempotency-Key header is required.
func (h *ApiHandler) Create(c *gin.Context) {
	var req CreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid request: %s", err)})
		return
	}

	res, err := h.service.Create(c.Request.Context(), c.GetHeader("Idempotency-Key"), req, auth.FromGinContext(c).Email)
	if err != nil {
		h.writeError(c, "failed to create journal entry", err)
		return
	}

	status := http.StatusCreated
	if res.Replayed {
		status = http.StatusOK
	}

	c.JSON(status, res)
}

// searchParams are the query parameters that make GET /journal-entries a
// period search. Without any of them it is the one-day lookup (date and q)
// HRIS relies on to avoid posting a salary twice, unchanged.
var searchParams = []string{"from", "until", "voucherNo", "username", "status", "page", "pageSize"}

// Find handles requests to list the journal entries of a date (?date=), whose
// description contains ?q=; or, with any of searchParams, to search a period.
func (h *ApiHandler) Find(c *gin.Context) {
	query := c.Request.URL.Query()
	for _, param := range searchParams {
		if query.Has(param) {
			h.search(c)
			return
		}
	}

	res, err := h.service.Find(c.Request.Context(), c.Query("date"), c.Query("q"))
	if err != nil {
		h.writeError(c, "failed to find journal entries", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

func (h *ApiHandler) search(c *gin.Context) {
	list, err := listquery.Parse(c)
	if err != nil {
		h.writeError(c, "invalid request", &ValidationError{Message: err.Error()})
		return
	}

	res, err := h.service.Search(c.Request.Context(), parseSearchQuery(c.Query, list))
	if err != nil {
		h.writeError(c, "failed to search journal entries", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

// Get handles requests to get one journal entry, by its vmedis ID, with its
// debit and credit accounts.
func (h *ApiHandler) Get(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		h.writeError(c, "invalid request", &ValidationError{Message: fmt.Sprintf("id %q tidak valid", c.Param("id"))})
		return
	}

	res, err := h.service.Get(c.Request.Context(), id)
	if err != nil {
		h.writeError(c, "failed to get journal entry", err)
		return
	}

	c.JSON(http.StatusOK, res)
}

func (h *ApiHandler) writeError(c *gin.Context, message string, err error) {
	// The request's log line and span carry it; the body alone is not logged.
	_ = c.Error(fmt.Errorf("%s: %w", message, err))

	var validationErr *ValidationError

	switch {
	case errors.As(err, &validationErr):
		c.JSON(http.StatusBadRequest, gin.H{"error": validationErr.Message})

	case errors.Is(err, ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})

	case errors.Is(err, ErrInProgress), errors.Is(err, ErrKeyReused):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})

	case errors.Is(err, ErrVmedis):
		// outcomeUnknown tells the client the entry may exist in vmedis, so it
		// must not treat the request as failed: a retry with the same key
		// returns the entry if it does.
		c.JSON(http.StatusBadGateway, gin.H{
			"error":          fmt.Sprintf("%s: %s", message, err),
			"outcomeUnknown": errors.Is(err, ErrOutcomeUnknown),
		})

	default:
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("%s: %s", message, err)})
	}
}
