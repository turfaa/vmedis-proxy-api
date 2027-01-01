package sale

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/time2"
)

const (
	// saleLinesDefaultLimit and saleLinesMaxLimit bound the sale line search.
	saleLinesDefaultLimit = 50
	saleLinesMaxLimit     = 200

	// saleLinesMaxDays is the longest time range the sale line search takes.
	saleLinesMaxDays = 31

	// saleLinesMaxLookup is the most lines one lookup can ask for.
	saleLinesMaxLookup = 100

	// salesAccountsDefaultDays is how far back the sales accounts look by
	// default.
	salesAccountsDefaultDays = 180
)

// SaleLine is one line of a sale, with the sale's time, salesman and cashier.
// Discount, Tuslah and Embalase are in rupiah.
type SaleLine struct {
	InvoiceNumber string    `json:"invoiceNumber"`
	IDInSale      int       `json:"idInSale"`
	SoldAt        time.Time `json:"soldAt"`
	Salesman      string    `json:"salesman"`
	Cashier       string    `json:"cashier"`
	DrugCode      string    `json:"drugCode"`
	DrugName      string    `json:"drugName"`
	Batch         string    `json:"batch"`
	Amount        float64   `json:"amount"`
	Unit          string    `json:"unit"`
	UnitPrice     float64   `json:"unitPrice"`
	Discount      float64   `json:"discount"`
	Tuslah        float64   `json:"tuslah"`
	Embalase      float64   `json:"embalase"`
	Total         float64   `json:"total"`
	// ReturnedAmount is how much of the line was returned so far, in its
	// unit, and ReturnedTotal the returned lines' total (quantity × price −
	// discount, as vmedis has them). Both are nil for a sale before the first
	// date whose returns are copied. A returned line vmedis links to no
	// single line of our copy of the sale isn't counted.
	ReturnedAmount *float64 `json:"returnedAmount"`
	ReturnedTotal  *float64 `json:"returnedTotal"`
}

// SaleLinesResponse is the response of the sale line lookup.
type SaleLinesResponse struct {
	Lines []SaleLine `json:"lines"`
}

// SaleLinesSearchResponse is the response of the sale line search: some of
// the lines that match, and how many match in all.
type SaleLinesSearchResponse struct {
	Lines []SaleLine `json:"lines"`
	Total int64      `json:"total"`
}

// toSaleLines turns the rows into lines, with their returns when the sale
// was made on or after returnsSince.
func toSaleLines(rows []saleLineRow, returnsSince time.Time) []SaleLine {
	lines := make([]SaleLine, len(rows))
	for i, r := range rows {
		lines[i] = SaleLine{
			InvoiceNumber: r.InvoiceNumber,
			IDInSale:      r.IDInSale,
			SoldAt:        r.SoldAt,
			Salesman:      r.Salesman,
			Cashier:       r.Cashier,
			DrugCode:      r.DrugCode,
			DrugName:      r.DrugName,
			Batch:         r.Batch,
			Amount:        r.Amount,
			Unit:          r.Unit,
			UnitPrice:     r.UnitPrice,
			Discount:      r.Discount,
			Tuslah:        r.Tuslah,
			Embalase:      r.Embalase,
			Total:         r.Total,
		}
		if !r.SoldAt.Before(returnsSince) {
			returnedAmount, returnedTotal := r.ReturnedAmount, r.ReturnedTotal
			lines[i].ReturnedAmount, lines[i].ReturnedTotal = &returnedAmount, &returnedTotal
		}
	}
	return lines
}

// SearchSaleLines searches the lines of the sales sold in a time range by
// invoice number or drug name.
func (h *ApiHandler) SearchSaleLines(c *gin.Context) {
	from, until, err := time2.GetTimeRangeFromQuery(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid request: %s", err)})
		return
	}
	if until.Before(from) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request: until is before from"})
		return
	}
	if until.Sub(from) > saleLinesMaxDays*24*time.Hour {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid request: the time range is longer than %d days", saleLinesMaxDays)})
		return
	}

	limit := saleLinesDefaultLimit
	if raw := c.Query("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > saleLinesMaxLimit {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid request: limit must be 1 to %d", saleLinesMaxLimit)})
			return
		}
	}

	offset := 0
	if raw := c.Query("offset"); raw != "" {
		offset, err = strconv.Atoi(raw)
		if err != nil || offset < 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request: offset must be 0 or more"})
			return
		}
	}

	discountedOnly := false
	if raw := c.Query("discounted"); raw != "" {
		discountedOnly, err = strconv.ParseBool(raw)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request: discounted must be true or false"})
			return
		}
	}

	rows, total, err := h.service.db.SearchSaleLines(c.Request.Context(), SaleLineFilter{
		From:           from,
		Until:          until,
		Search:         strings.TrimSpace(c.Query("q")),
		DiscountedOnly: discountedOnly,
		Limit:          limit,
		Offset:         offset,
	})
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to search sale lines: %w", err))
		return
	}

	c.JSON(http.StatusOK, SaleLinesSearchResponse{Lines: toSaleLines(rows, h.service.SaleReturnsSince()), Total: total})
}

// LookupSaleLines returns the sale lines named by the repeated `line` query
// parameter, each `<idInSale>:<invoiceNumber>`. Lines that don't exist are
// left out of the response.
func (h *ApiHandler) LookupSaleLines(c *gin.Context) {
	raw := c.QueryArray("line")
	if len(raw) == 0 || len(raw) > saleLinesMaxLookup {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid request: give 1 to %d line parameters", saleLinesMaxLookup)})
		return
	}

	keys := make([]SaleLineKey, len(raw))
	for i, value := range raw {
		key, err := parseSaleLineKey(value)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid request: %s", err)})
			return
		}
		keys[i] = key
	}

	rows, err := h.service.db.GetSaleLines(c.Request.Context(), keys)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to look up sale lines: %w", err))
		return
	}

	c.JSON(http.StatusOK, SaleLinesResponse{Lines: toSaleLines(rows, h.service.SaleReturnsSince())})
}

func parseSaleLineKey(value string) (SaleLineKey, error) {
	id, invoiceNumber, ok := strings.Cut(value, ":")
	if !ok || invoiceNumber == "" {
		return SaleLineKey{}, fmt.Errorf("line %q is not <idInSale>:<invoiceNumber>", value)
	}

	idInSale, err := strconv.Atoi(id)
	if err != nil {
		return SaleLineKey{}, errors.Join(fmt.Errorf("line %q has an invalid idInSale", value), err)
	}

	return SaleLineKey{InvoiceNumber: invoiceNumber, IDInSale: idInSale}, nil
}

// GetSalesAccounts returns the distinct salesman names and cashier usernames
// of the sales sold since the `since` date (default: 180 days ago).
func (h *ApiHandler) GetSalesAccounts(c *gin.Context) {
	since := time2.BeginningOfToday().AddDate(0, 0, -salesAccountsDefaultDays)
	if raw := c.Query("since"); raw != "" {
		var err error
		since, err = time2.BeginningOfDate(raw)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("invalid request: since: %s", err)})
			return
		}
	}

	accounts, err := h.service.db.GetSalesAccounts(c.Request.Context(), since)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get sales accounts: %w", err))
		return
	}

	c.JSON(http.StatusOK, accounts)
}
