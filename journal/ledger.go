package journal

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"

	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

var accountCodePattern = regexp.MustCompile(`^[0-9]{1,20}$`)

// Ledger returns every active journal entry of one account in a period,
// oldest first, read live from vmedis.
func (s *Service) Ledger(ctx context.Context, req LedgerRequest) (res LedgerResponse, err error) {
	ctx, span := telemetry.StartSpan(ctx, "journal.Service.Ledger")
	defer telemetry.EndSpan(span, &err)

	accountCode := strings.TrimSpace(req.AccountCode)
	if !accountCodePattern.MatchString(accountCode) {
		return LedgerResponse{}, &ValidationError{Message: fmt.Sprintf("accountCode %q tidak valid, harus kode akun berupa angka", req.AccountCode)}
	}
	from, until, err := parsePeriod(req.From, req.Until)
	if err != nil {
		return LedgerResponse{}, err
	}
	span.SetAttributes(telemetry.DateRange(from.Format(time.DateOnly), until.Format(time.DateOnly))...)

	if err := s.wait(ctx); err != nil {
		return LedgerResponse{}, err
	}
	entries, err := s.vmedis.ListLedgerEntries(ctx, accountCode, from, until)
	if err != nil {
		return LedgerResponse{}, fmt.Errorf("%w: %s", ErrVmedis, err)
	}
	span.SetAttributes(attribute.Int("apotek.total", len(entries)))

	res = LedgerResponse{Entries: make([]LedgerEntry, len(entries))}
	for i, e := range entries {
		res.Entries[i] = LedgerEntry{
			VoucherNo:   e.VoucherNo,
			Time:        e.Time,
			Description: e.Description,
			Username:    e.Username,
			Debit:       strconv.FormatFloat(e.Debit, 'f', -1, 64),
			Credit:      strconv.FormatFloat(e.Credit, 'f', -1, 64),
		}
	}

	return res, nil
}

// Ledger handles requests to list the journal entries of one account
// (?accountCode=) in a period (?from= and ?until=).
func (h *ApiHandler) Ledger(c *gin.Context) {
	res, err := h.service.Ledger(c.Request.Context(), LedgerRequest{
		AccountCode: c.Query("accountCode"),
		From:        c.Query("from"),
		Until:       c.Query("until"),
	})
	if err != nil {
		h.writeError(c, "failed to list ledger entries", err)
		return
	}

	c.JSON(http.StatusOK, res)
}
