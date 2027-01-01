package sale

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/cui"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/drug"
	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	"github.com/turfaa/vmedis-proxy-api/money"
	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/listquery"
	"github.com/turfaa/vmedis-proxy-api/pkg2/time2"
)

// saleReturnsStaleAfter is how old the last returns dump may be before a
// list that covers today is flagged as possibly incomplete. The dump runs
// every 15 minutes.
const saleReturnsStaleAfter = time.Hour

// GetReturns lists the sale returns made in a time range, filtered, one page
// at a time, with totals over every return that matches.
func (h *ApiHandler) GetReturns(c *gin.Context) {
	from, until, err := time2.GetTimeRangeFromQuery(c)
	if err != nil {
		gin2.RespondError(c, http.StatusBadRequest, fmt.Errorf("invalid request: %w", err))
		return
	}

	query, err := listquery.Parse(c)
	if err != nil {
		gin2.RespondError(c, http.StatusBadRequest, fmt.Errorf("invalid request: %w", err))
		return
	}

	filter := ReturnFilter{
		From:     from,
		Until:    until,
		Search:   query.Search,
		Payments: listquery.Values(c, "payment"),
		Shifts:   listquery.Values(c, "shift"),
		Cashiers: listquery.Values(c, "cashier"),
	}

	ctx := c.Request.Context()
	db := h.service.db

	summaries, err := db.GetReturnSummary(ctx, filter)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get sale return summary: %w", err))
		return
	}

	rows, err := db.GetReturnRows(ctx, filter, query.Offset(), query.PageSize)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get sale returns: %w", err))
		return
	}

	saleIDs := make([]int, len(rows))
	for i, row := range rows {
		saleIDs[i] = row.SaleVmedisID
	}
	sales, err := db.GetSalesByVmedisIDs(ctx, saleIDs)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get the sales of the returns: %w", err))
		return
	}

	options, err := db.GetReturnFilterOptions(ctx, from, until)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get sale return filters: %w", err))
		return
	}

	totals := sumReturnSummaries(summaries)
	lastUpdatedAt, stale := h.lastDumps.Freshness(ctx, dumpstatus.SaleReturns, until, saleReturnsStaleAfter)
	coveredSince := h.service.SaleReturnsSince().Format(time.DateOnly)

	c.JSON(200, cui.FilteredList{
		Summary: returnSummaryStats(totals),
		Table:   returnRowsTable(rows, sales, totals),
		Filters: []cui.Filter{
			{ID: "payment", Label: "Pembayaran Retur", Options: plainOptions(options.Payments)},
			{ID: "shift", Label: "Shift", Options: shiftOptions(options.Shifts)},
			{ID: "cashier", Label: "Kasir", Options: plainOptions(options.Cashiers)},
		},
		Pagination: cui.Pagination{
			Page:     query.Page,
			PageSize: query.PageSize,
			Total:    totals.count,
		},
		LastUpdatedAt: lastUpdatedAt,
		Stale:         stale,
		CoveredSince:  &coveredSince,
	})
}

// GetReturn returns one sale return, by its Vmedis id, with its lines.
func (h *ApiHandler) GetReturn(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		gin2.RespondError(c, http.StatusNotFound, errors.New("sale return not found"))
		return
	}

	ctx := c.Request.Context()

	saleReturn, err := h.service.db.GetSaleReturn(ctx, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			gin2.RespondError(c, http.StatusNotFound, errors.New("sale return not found"))
			return
		}

		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get sale return: %w", err))
		return
	}

	sales, err := h.service.db.GetSalesByVmedisIDs(ctx, []int{saleReturn.SaleVmedisID})
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get the sale of the return: %w", err))
		return
	}

	c.JSON(200, returnRecord(saleReturn, sales[saleReturn.SaleVmedisID]))
}

// GetSaleReturnsDump reports the state of the on-demand sale returns dump.
func (h *ApiHandler) GetSaleReturnsDump(c *gin.Context) {
	status, err := h.service.SaleReturnsDumpStatus(c.Request.Context())
	dumpstatus.RespondRun(c, status, err)
}

// DumpSaleReturns starts an on-demand dump of the returns made between the
// `from` and `until` dates (today when not given): 202 while it runs, which
// the caller polls with GET /sales/returns/dump, 200 when none was needed,
// 409 while a dump over other dates runs.
func (h *ApiHandler) DumpSaleReturns(c *gin.Context) {
	from, until, err := time2.GetTimeRangeFromQuery(c)
	if err != nil {
		gin2.RespondError(c, http.StatusBadRequest, err)
		return
	}

	status, err := h.service.StartSaleReturnsDump(c.Request.Context(), from, until)
	dumpstatus.RespondRun(c, status, err)
}

// StopSaleReturnsDump asks the running on-demand sale returns dump to stop:
// 202 until it has, which the caller polls with GET /sales/returns/dump.
func (h *ApiHandler) StopSaleReturnsDump(c *gin.Context) {
	status, err := h.service.StopSaleReturnsDump(c.Request.Context())
	dumpstatus.RespondRun(c, status, err)
}

type returnTotals struct {
	count     int64
	total     float64
	cashCount int64
	cash      float64
}

func sumReturnSummaries(summaries []ReturnPaymentSummary) returnTotals {
	var totals returnTotals
	for _, s := range summaries {
		totals.count += s.ReturnCount
		totals.total += s.Total

		if strings.EqualFold(s.Payment, cashPayment) {
			totals.cashCount += s.ReturnCount
			totals.cash += s.Total
		}
	}

	return totals
}

func returnSummaryStats(totals returnTotals) []cui.Stat {
	return []cui.Stat{
		{Label: "Total Retur", Value: money.FormatRupiah(totals.total), Sub: formatReturnCount(totals.count)},
		{Label: "Dikembalikan Tunai", Value: money.FormatRupiah(totals.cash), Sub: formatReturnCount(totals.cashCount)},
		{Label: "Dikembalikan Non-tunai", Value: money.FormatRupiah(totals.total - totals.cash), Sub: formatReturnCount(totals.count - totals.cashCount)},
	}
}

func returnRowsTable(rows []ReturnRow, sales map[int]models.Sale, totals returnTotals) cui.Table {
	tableRows := make([]cui.Row, len(rows))
	for i, row := range rows {
		soldAt := emptyValue
		if sale, ok := sales[row.SaleVmedisID]; ok {
			soldAt = time2.FormatShortDateTime(sale.SoldAt)
		}

		tableRows[i] = cui.Row{
			ID: strconv.Itoa(row.VmedisID),
			Columns: []string{
				time2.FormatShortDateTime(row.ReturnedAt),
				row.InvoiceNumber,
				soldAt,
				orEmpty(ShiftLabel(row.Shift)),
				orEmpty(row.Cashier),
				orEmpty(row.PatientName),
				orEmpty(row.RefundPayment),
				strconv.Itoa(row.ItemCount),
				money.FormatRupiah(row.Total),
			},
		}
	}

	return cui.Table{
		Header: []string{"Waktu Retur", "No. Faktur", "Tgl. Jual", "Shift", "Kasir", "Pasien", "Pembayaran", "Item", "Total"},
		Rows:   tableRows,
		Footer: []string{"Total", formatReturnCount(totals.count), "", "", "", "", "", "", money.FormatRupiah(totals.total)},
		Align: []cui.Alignment{
			cui.AlignLeft, cui.AlignLeft, cui.AlignLeft, cui.AlignLeft, cui.AlignLeft,
			cui.AlignLeft, cui.AlignLeft, cui.AlignRight, cui.AlignRight,
		},
	}
}

// returnItemsTable is the table of a return's lines, every value as vmedis'
// return report has it. A line's tuslah and embalase can differ from its
// sale's, and its total is vmedis' own.
func returnItemsTable(units []models.SaleReturnUnit) cui.Table {
	rows := make([]cui.Row, len(units))
	for i, unit := range units {
		drugName := unit.DrugName
		if unit.DrugCode != "" {
			drugName += " (" + unit.DrugCode + ")"
		}

		expiresAt := emptyValue
		if unit.ExpiresAt != nil {
			expiresAt = time2.FormatShortDate(*unit.ExpiresAt)
		}

		rows[i] = cui.Row{
			ID: strconv.Itoa(unit.VmedisID),
			Columns: []string{
				drugName,
				orEmpty(unit.Batch),
				expiresAt,
				orEmpty(unit.PriceCategory),
				drug.Stock{Quantity: unit.Amount, Unit: unit.Unit}.String(),
				money.FormatRupiah(unit.UnitPrice),
				money.FormatRupiah(unit.Discount),
				money.FormatRupiah(unit.Tuslah + unit.Embalase),
				money.FormatRupiah(unit.Total),
			},
		}
	}

	return cui.Table{
		Header: []string{"Obat", "Batch", "Tgl. Expired", "Kategori Harga", "Jumlah", "Harga Satuan", "Potongan", "Tuslah + Embalase", "Total"},
		Rows:   rows,
		Align: []cui.Alignment{
			cui.AlignLeft, cui.AlignLeft, cui.AlignLeft, cui.AlignLeft,
			cui.AlignRight, cui.AlignRight, cui.AlignRight, cui.AlignRight, cui.AlignRight,
		},
	}
}

// returnTotalLines breaks a return's total down: its lines, then the
// discount and tax on the whole return.
func returnTotalLines(saleReturn models.SaleReturn) []cui.LabeledValue {
	var subtotal float64
	for _, unit := range saleReturn.Units {
		subtotal += unit.Total
	}

	totals := []cui.LabeledValue{
		{Label: "Subtotal", Value: money.FormatRupiah(subtotal)},
		{Label: "Diskon", Value: formatDeduction(saleReturn.Discount)},
		{Label: "Pajak", Value: money.FormatRupiah(saleReturn.Tax)},
	}

	if other := saleReturn.Total - (subtotal - saleReturn.Discount + saleReturn.Tax); math.Abs(other) >= 0.5 {
		totals = append(totals, cui.LabeledValue{Label: "Lain-lain (pembulatan)", Value: money.FormatRupiah(other)})
	}

	return append(totals, cui.LabeledValue{Label: "Total Retur", Value: money.FormatRupiah(saleReturn.Total), Emphasis: true})
}

func returnRecord(saleReturn models.SaleReturn, sale models.Sale) cui.Record {
	soldAt := emptyValue
	if sale.InvoiceNumber != "" {
		soldAt = time2.FormatShortDateTime(sale.SoldAt)
	}

	// Link to our copy of the sale, whose number can carry a "-2" suffix.
	invoiceNumber := saleReturn.InvoiceNumber
	if sale.InvoiceNumber != "" {
		invoiceNumber = sale.InvoiceNumber
	}

	return cui.Record{
		ID:    strconv.Itoa(saleReturn.VmedisID),
		Title: "Retur Penjualan " + saleReturn.InvoiceNumber,
		Date:  saleReturn.ReturnedAt.Format(time.DateOnly),
		Meta: []cui.LabeledValue{
			{Label: "Waktu Retur", Value: time2.FormatShortDateTime(saleReturn.ReturnedAt)},
			{Label: "No. Retur", Value: orEmpty(saleReturn.Number)},
			{Label: "No. Faktur", Value: saleReturn.InvoiceNumber},
			{Label: "Tgl. Jual", Value: soldAt},
			{Label: "Shift", Value: orEmpty(ShiftLabel(saleReturn.Shift))},
			{Label: "Kasir", Value: orEmpty(saleReturn.Cashier)},
			{Label: "Pasien", Value: orEmpty(saleReturn.PatientName)},
			{Label: "Dokter", Value: orEmpty(saleReturn.Doctor)},
			{Label: "No. Resep", Value: orEmpty(saleReturn.PrescriptionNumber)},
			{Label: "Jenis Faktur", Value: orEmpty(saleReturn.SalePayment)},
			{Label: "Pembayaran Retur", Value: orEmpty(saleReturn.RefundPayment)},
		},
		Items:  returnItemsTable(saleReturn.Units),
		Totals: returnTotalLines(saleReturn),
		Links: []cui.Link{
			{Label: "Lihat faktur asal", Kind: cui.LinkSaleInvoice, ID: invoiceNumber},
		},
	}
}

// returnSection is a return shown in its sale invoice.
func returnSection(saleReturn models.SaleReturn) cui.RecordSection {
	return cui.RecordSection{
		ID:    strconv.Itoa(saleReturn.VmedisID),
		Title: "Retur " + time2.FormatShortDateTime(saleReturn.ReturnedAt),
		Meta: []cui.LabeledValue{
			{Label: "Waktu Retur", Value: time2.FormatShortDateTime(saleReturn.ReturnedAt)},
			{Label: "Shift", Value: orEmpty(ShiftLabel(saleReturn.Shift))},
			{Label: "Kasir", Value: orEmpty(saleReturn.Cashier)},
			{Label: "Pembayaran Retur", Value: orEmpty(saleReturn.RefundPayment)},
		},
		Items:  returnItemsTable(saleReturn.Units),
		Totals: returnTotalLines(saleReturn),
	}
}

func formatReturnCount(count int64) string {
	return strconv.FormatInt(count, 10) + " retur"
}
