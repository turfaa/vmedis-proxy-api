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

// The payment types the summary tells apart. Every type but cash is non-cash.
// Vmedis records EDC (QRIS, debit) and bank transfer sales alike as KARTU.
const (
	cashPayment   = "TUNAI"
	cardPayment   = "KARTU"
	creditPayment = "KREDIT"
)

// salesStaleAfter is how old the last sales dump may be before a list that
// covers today is flagged as possibly incomplete. The dump runs every 15
// minutes.
const salesStaleAfter = time.Hour

// emptyValue is shown in place of a missing value.
const emptyValue = "—"

// GetInvoices lists the sale invoices sold in a time range, filtered and
// sorted, one page at a time, with totals over every invoice that matches.
func (h *ApiHandler) GetInvoices(c *gin.Context) {
	from, until, err := time2.GetTimeRangeFromQuery(c)
	if err != nil {
		c.JSON(400, gin.H{"error": fmt.Sprintf("invalid request: %s", err)})
		return
	}

	query, err := listquery.Parse(c)
	if err != nil {
		c.JSON(400, gin.H{"error": fmt.Sprintf("invalid request: %s", err)})
		return
	}

	sort, err := ParseInvoiceSort(strings.TrimSpace(c.Query("sort")))
	if err != nil {
		c.JSON(400, gin.H{"error": fmt.Sprintf("invalid request: %s", err)})
		return
	}

	filter := InvoiceFilter{
		From:     from,
		Until:    until,
		Search:   query.Search,
		Payments: listquery.Values(c, "payment"),
		Shifts:   listquery.Values(c, "shift"),
		Cashiers: listquery.Values(c, "cashier"),
		Salesmen: listquery.Values(c, "salesman"),
	}

	ctx := c.Request.Context()
	db := h.service.db

	summaries, err := db.GetInvoiceSummary(ctx, filter)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get sale invoice summary: %w", err))
		return
	}

	rows, err := db.GetInvoiceRows(ctx, filter, sort, query.Offset(), query.PageSize)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get sale invoices: %w", err))
		return
	}

	options, err := db.GetInvoiceFilterOptions(ctx, from, until)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get sale invoice filters: %w", err))
		return
	}

	// Returns made in the dates, filtered alike: the cashier and shift are
	// the return's, the payment how it was refunded, the salesman the sale's.
	var returns *returnTotals
	if h.service.returnsCovered(from) {
		returnSummaries, err := db.GetReturnSummary(ctx, ReturnFilter{
			From:     from,
			Until:    until,
			Search:   filter.Search,
			Payments: filter.Payments,
			Shifts:   filter.Shifts,
			Cashiers: filter.Cashiers,
			Salesmen: filter.Salesmen,
		})
		if err != nil {
			gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get sale return summary: %w", err))
			return
		}

		t := sumReturnSummaries(returnSummaries)
		returns = &t
	}

	// The returns of the listed sales, whenever they were made.
	saleIDs := make([]int, 0, len(rows))
	for _, row := range rows {
		if row.VmedisID != 0 {
			saleIDs = append(saleIDs, row.VmedisID)
		}
	}
	returnedSales, err := db.GetSaleReturnTotals(ctx, saleIDs)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get the returns of the sale invoices: %w", err))
		return
	}

	totals := sumPaymentSummaries(summaries)
	lastUpdatedAt, stale := h.lastDumps.Freshness(ctx, dumpstatus.Sales, until, salesStaleAfter)
	coveredSince := h.service.SaleReturnsSince().Format(time.DateOnly)

	c.JSON(200, cui.FilteredList{
		Summary: invoiceSummaryStats(totals, returns),
		Table:   invoiceRowsTable(rows, totals, returnedSales),
		Filters: invoiceFilters(options),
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

// GetInvoice returns one sale invoice with its lines and total breakdown.
func (h *ApiHandler) GetInvoice(c *gin.Context) {
	invoiceNumber := strings.TrimPrefix(c.Param("invoice_number"), "/")
	if invoiceNumber == "" {
		c.JSON(404, gin.H{"error": "invoice not found"})
		return
	}

	ctx := c.Request.Context()

	sale, err := h.service.db.GetInvoice(ctx, invoiceNumber)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(404, gin.H{"error": "invoice not found"})
			return
		}

		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get sale invoice: %w", err))
		return
	}

	var returns []models.SaleReturn
	if sale.VmedisID != 0 {
		returns, err = h.service.db.GetSaleReturnsOfSale(ctx, sale.VmedisID)
		if err != nil {
			gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get the returns of the sale invoice: %w", err))
			return
		}
	}

	c.JSON(200, invoiceRecord(sale, returns))
}

type invoiceTotals struct {
	count int64
	total float64

	cash   paymentTotal
	card   paymentTotal
	credit paymentTotal
	// otherNonCash is every other payment type, e.g. PLATFORM ONLINE.
	otherNonCash paymentTotal
}

// paymentTotal is the number and total of the sales of some payment types.
type paymentTotal struct {
	count int64
	total float64
}

func (t paymentTotal) stat(label string) cui.Stat {
	return cui.Stat{
		Label: label,
		Value: money.FormatRupiah(t.total),
		Sub:   formatInvoiceCount(t.count),
	}
}

func sumPaymentSummaries(summaries []PaymentSummary) invoiceTotals {
	var totals invoiceTotals
	for _, s := range summaries {
		totals.count += s.InvoiceCount
		totals.total += s.Total

		payment := &totals.otherNonCash
		switch strings.ToUpper(s.Payment) {
		case cashPayment:
			payment = &totals.cash
		case cardPayment:
			payment = &totals.card
		case creditPayment:
			payment = &totals.credit
		}

		payment.count += s.InvoiceCount
		payment.total += s.Total
	}

	return totals
}

// invoiceSummaryStats returns the summary cards. The ones after Non-tunai break
// it down and add up to it. returns is nil when the dates start before the
// returns are covered: their figures are then unknown.
func invoiceSummaryStats(totals invoiceTotals, returns *returnTotals) []cui.Stat {
	average := 0.0
	if totals.count > 0 {
		average = totals.total / float64(totals.count)
	}

	nonCash := paymentTotal{
		count: totals.count - totals.cash.count,
		total: totals.total - totals.cash.total,
	}

	returnStat := cui.Stat{Label: "Retur", Value: emptyValue, Sub: "data retur belum tersedia"}
	netStat := cui.Stat{Label: "Penjualan Bersih", Value: emptyValue, Sub: "data retur belum tersedia"}
	if returns != nil {
		returnStat.Value = formatDeduction(returns.total)
		returnStat.Sub = formatReturnCount(returns.count)
		netStat.Value = money.FormatRupiah(totals.total - returns.total)
		netStat.Sub = "penjualan − retur"
	}

	stats := []cui.Stat{
		{
			Label: "Total Penjualan",
			Value: money.FormatRupiah(totals.total),
			Sub:   formatInvoiceCount(totals.count),
		},
		returnStat,
		netStat,
		{
			Label: "Banyak Faktur",
			Value: strconv.FormatInt(totals.count, 10),
			Sub:   "rata-rata " + money.FormatRupiah(math.Round(average)) + " / faktur",
		},
		totals.cash.stat("Tunai"),
		nonCash.stat("Non-tunai"),
		totals.card.stat("Kartu (EDC + transfer)"),
		totals.credit.stat("Kredit"),
	}

	if totals.otherNonCash.count > 0 {
		stats = append(stats, totals.otherNonCash.stat("Non-tunai lainnya"))
	}

	return stats
}

func invoiceRowsTable(rows []InvoiceRow, totals invoiceTotals, returnedSales map[int]SaleReturnTotal) cui.Table {
	tableRows := make([]cui.Row, len(rows))
	for i, row := range rows {
		var badges []cui.Badge
		if returned, ok := returnedSales[row.VmedisID]; ok && row.VmedisID != 0 {
			badges = []cui.Badge{returnBadge(row.Total, returned.Total)}
		}

		tableRows[i] = cui.Row{
			Badges: badges,
			ID:     row.InvoiceNumber,
			Columns: []string{
				time2.FormatShortDateTime(row.SoldAt),
				row.InvoiceNumber,
				orEmpty(ShiftLabel(row.Shift)),
				orEmpty(row.Cashier),
				orEmpty(row.Salesman),
				orEmpty(row.PatientName),
				orEmpty(row.Doctor),
				orEmpty(row.Payment),
				strconv.Itoa(row.ItemCount),
				money.FormatRupiah(row.Total),
			},
		}
	}

	return cui.Table{
		Header: []string{"Waktu", "No. Faktur", "Shift", "Kasir", "Sales", "Pasien", "Dokter", "Jenis", "Item", "Total"},
		Rows:   tableRows,
		Footer: []string{"Total", formatInvoiceCount(totals.count), "", "", "", "", "", "", "", money.FormatRupiah(totals.total)},
		Align: []cui.Alignment{
			cui.AlignLeft, cui.AlignLeft, cui.AlignLeft, cui.AlignLeft, cui.AlignLeft,
			cui.AlignLeft, cui.AlignLeft, cui.AlignLeft, cui.AlignRight, cui.AlignRight,
		},
	}
}

// returnBadge marks an invoice with returns: everything came back, or how
// much did.
func returnBadge(saleTotal, returnedTotal float64) cui.Badge {
	if saleTotal > 0 && returnedTotal >= saleTotal-0.5 {
		return cui.Badge{Label: "Diretur semua", Tone: cui.BadgeDanger}
	}

	return cui.Badge{Label: "Retur " + money.FormatRupiah(returnedTotal), Tone: cui.BadgeWarning}
}

func invoiceFilters(options InvoiceFilterOptions) []cui.Filter {
	return []cui.Filter{
		{ID: "payment", Label: "Jenis Pembayaran", Options: plainOptions(options.Payments)},
		{ID: "shift", Label: "Shift", Options: shiftOptions(options.Shifts)},
		{ID: "cashier", Label: "Kasir", Options: plainOptions(options.Cashiers)},
		{ID: "salesman", Label: "Sales", Options: plainOptions(options.Salesmen)},
	}
}

func plainOptions(values []string) []cui.Option {
	options := make([]cui.Option, len(values))
	for i, value := range values {
		options[i] = cui.Option{Value: value, Label: value}
	}

	return options
}

// shiftOptions labels each shift code with its shift name, cashier and date,
// e.g. "PAGI · rodiansyah · 09 Des 2026" for "20261209-PAGI-rodiansyah".
func shiftOptions(codes []string) []cui.Option {
	options := make([]cui.Option, len(codes))
	for i, code := range codes {
		label := code

		parts := strings.SplitN(code, "-", 3)
		if len(parts) == 3 {
			if date, err := time.ParseInLocation("20060102", parts[0], time.Local); err == nil {
				label = parts[1] + " · " + parts[2] + " · " + time2.FormatShortDate(date)
			}
		}

		options[i] = cui.Option{Value: code, Label: label}
	}

	return options
}

// ShiftLabel returns the shift name in a Vmedis shift code, e.g. "PAGI" for
// "20261209-PAGI-rodiansyah", or the code itself when it has no such shape.
func ShiftLabel(code string) string {
	parts := strings.SplitN(code, "-", 3)
	if len(parts) == 3 && parts[1] != "" {
		return parts[1]
	}

	return code
}

func invoiceRecord(sale models.Sale, returns []models.SaleReturn) cui.Record {
	var (
		subtotal       float64
		tuslahEmbalase float64
		discount       float64
		linesTotal     float64
		itemRows       = make([]cui.Row, len(sale.SaleUnits))
	)

	for i, unit := range sale.SaleUnits {
		subtotal += unit.Amount * unit.UnitPrice
		tuslahEmbalase += unit.Tuslah + unit.Embalase
		discount += unit.Discount
		linesTotal += unit.Total

		drugName := unit.DrugName
		if unit.DrugCode != "" {
			drugName += " (" + unit.DrugCode + ")"
		}

		itemRows[i] = cui.Row{
			ID: strconv.Itoa(unit.IDInSale),
			Columns: []string{
				drugName,
				orEmpty(unit.Batch),
				orEmpty(unit.PriceCategory),
				drug.Stock{Quantity: unit.Amount, Unit: unit.Unit}.String(),
				money.FormatRupiah(unit.UnitPrice),
				money.FormatRupiah(unit.Discount),
				money.FormatRupiah(unit.Tuslah + unit.Embalase),
				money.FormatRupiah(unit.Total),
			},
		}
	}

	totals := []cui.LabeledValue{
		{Label: "Subtotal obat", Value: money.FormatRupiah(subtotal)},
		{Label: "Tuslah + Embalase", Value: money.FormatRupiah(tuslahEmbalase)},
		{Label: "Diskon", Value: formatDeduction(discount)},
	}

	// The invoice total can differ from the sum of its lines by what Vmedis
	// applies to the whole invoice (rounding, invoice discount, fees). Show
	// it, so that the breakdown always adds up to the total.
	if other := sale.Total - linesTotal; math.Abs(other) >= 0.5 {
		totals = append(totals, cui.LabeledValue{
			Label: "Lain-lain (pembulatan, diskon/biaya faktur)",
			Value: money.FormatRupiah(other),
		})
	}

	totals = append(totals, cui.LabeledValue{
		Label:    "Total Faktur",
		Value:    money.FormatRupiah(sale.Total),
		Emphasis: true,
	})

	var sections []cui.RecordSection
	var links []cui.Link
	if len(returns) > 0 {
		var returned float64
		for _, r := range returns {
			returned += r.Total
			sections = append(sections, returnSection(r))
			links = append(links, cui.Link{
				Label: "Retur " + time2.FormatShortDateTime(r.ReturnedAt),
				Kind:  cui.LinkSaleReturn,
				ID:    strconv.Itoa(r.VmedisID),
			})
		}

		totals = append(totals,
			cui.LabeledValue{Label: "Retur", Value: formatDeduction(returned)},
			cui.LabeledValue{Label: "Setelah retur", Value: money.FormatRupiah(sale.Total - returned), Emphasis: true},
		)
	}

	return cui.Record{
		ID:    sale.InvoiceNumber,
		Title: "Faktur Penjualan " + sale.InvoiceNumber,
		Date:  sale.SoldAt.Format(time.DateOnly),
		Meta: []cui.LabeledValue{
			{Label: "Waktu", Value: time2.FormatShortDateTime(sale.SoldAt)},
			{Label: "Shift", Value: orEmpty(ShiftLabel(sale.Shift))},
			{Label: "Kasir", Value: orEmpty(sale.Cashier)},
			{Label: "Sales", Value: orEmpty(sale.Salesman)},
			{Label: "Pasien", Value: orEmpty(sale.PatientName)},
			{Label: "Dokter", Value: orEmpty(sale.Doctor)},
			{Label: "Jenis Pembayaran", Value: orEmpty(sale.Payment)},
		},
		Items: cui.Table{
			Header: []string{"Obat", "Batch", "Kategori Harga", "Jumlah", "Harga Satuan", "Diskon", "Tuslah + Embalase", "Total"},
			Rows:   itemRows,
			Align: []cui.Alignment{
				cui.AlignLeft, cui.AlignLeft, cui.AlignLeft, cui.AlignRight,
				cui.AlignRight, cui.AlignRight, cui.AlignRight, cui.AlignRight,
			},
		},
		Totals:  totals,
		Links:   links,
		Returns: sections,
	}
}

func formatInvoiceCount(count int64) string {
	return strconv.FormatInt(count, 10) + " faktur"
}

func orEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return emptyValue
	}

	return s
}

// formatDeduction formats an amount taken off a total as negative, and zero
// as "Rp 0" rather than "-Rp 0".
func formatDeduction(amount float64) string {
	if amount == 0 {
		return money.FormatRupiah(0)
	}

	return money.FormatRupiah(-amount)
}
