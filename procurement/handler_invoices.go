package procurement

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

// The payment types of a procurement, as Vmedis names them.
const (
	paymentTypeCash        = "TUNAI"
	paymentTypeDebt        = "HUTANG"
	paymentTypeConsignment = "KONSINYASI"
)

// procurementsStaleAfter is how old the last procurements dump may be before
// a list that covers today is flagged as possibly incomplete. The dump runs
// every 30 minutes.
const procurementsStaleAfter = 2 * time.Hour

// emptyValue is shown in place of a missing value.
const emptyValue = "—"

// GetInvoices lists the procurement invoices dated in a time range, filtered,
// one page at a time, with totals over every invoice that matches.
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

	filter := InvoiceFilter{
		From:         from,
		Until:        until,
		Search:       query.Search,
		Suppliers:    listquery.Values(c, "supplier"),
		PaymentTypes: listquery.Values(c, "paymentType"),
		Accounts:     listquery.Values(c, "account"),
		Operators:    listquery.Values(c, "operator"),
	}

	ctx := c.Request.Context()
	db := h.service.db

	summaries, err := db.GetInvoiceSummary(ctx, filter)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get procurement invoice summary: %w", err))
		return
	}

	rows, err := db.GetInvoiceRows(ctx, filter, query.Offset(), query.PageSize)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get procurement invoices: %w", err))
		return
	}

	options, err := db.GetInvoiceFilterOptions(ctx, from, until)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get procurement invoice filters: %w", err))
		return
	}

	totals := sumPaymentTypeSummaries(summaries)
	lastUpdatedAt, stale := h.lastDumps.Freshness(ctx, dumpstatus.Procurements, until, procurementsStaleAfter)

	c.JSON(200, cui.FilteredList{
		Summary: invoiceSummaryStats(totals),
		Table:   invoiceRowsTable(rows, totals),
		Filters: invoiceFilters(options),
		Pagination: cui.Pagination{
			Page:     query.Page,
			PageSize: query.PageSize,
			Total:    totals.all.count,
		},
		LastUpdatedAt: lastUpdatedAt,
		Stale:         stale,
	})
}

// GetInvoice returns one procurement invoice with its lines and total
// breakdown.
func (h *ApiHandler) GetInvoice(c *gin.Context) {
	invoiceNumber := strings.TrimPrefix(c.Param("invoice_number"), "/")
	if invoiceNumber == "" {
		c.JSON(404, gin.H{"error": "invoice not found"})
		return
	}

	procurement, err := h.service.db.GetInvoice(c.Request.Context(), invoiceNumber)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(404, gin.H{"error": "invoice not found"})
			return
		}

		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get procurement invoice: %w", err))
		return
	}

	c.JSON(200, invoiceRecord(procurement))
}

type countAndTotal struct {
	count int64
	total float64
}

type invoiceTotals struct {
	all         countAndTotal
	cash        countAndTotal
	debt        countAndTotal
	consignment countAndTotal
}

func sumPaymentTypeSummaries(summaries []PaymentTypeSummary) invoiceTotals {
	var totals invoiceTotals
	for _, s := range summaries {
		totals.all.count += s.InvoiceCount
		totals.all.total += s.Total

		var byType *countAndTotal
		switch strings.ToUpper(strings.TrimSpace(s.PaymentType)) {
		case paymentTypeCash:
			byType = &totals.cash
		case paymentTypeDebt:
			byType = &totals.debt
		case paymentTypeConsignment:
			byType = &totals.consignment
		default:
			continue
		}

		byType.count += s.InvoiceCount
		byType.total += s.Total
	}

	return totals
}

func invoiceSummaryStats(totals invoiceTotals) []cui.Stat {
	stat := func(label string, ct countAndTotal) cui.Stat {
		return cui.Stat{Label: label, Value: money.FormatRupiah(ct.total), Sub: invoiceCountLabel(ct.count)}
	}

	return []cui.Stat{
		stat("Total Pembelian", totals.all),
		stat("Tunai", totals.cash),
		stat("Hutang", totals.debt),
		stat("Konsinyasi", totals.consignment),
	}
}

func invoiceRowsTable(rows []InvoiceRow, totals invoiceTotals) cui.Table {
	tableRows := make([]cui.Row, len(rows))
	for i, row := range rows {
		tableRows[i] = cui.Row{
			ID: row.InvoiceNumber,
			Columns: []string{
				time2.FormatShortDate(time.Time(row.InvoiceDate)),
				row.InvoiceNumber,
				orEmpty(row.Supplier),
				orEmpty(row.PaymentType),
				orEmpty(row.PaymentAccount),
				orEmpty(row.Operator),
				formatInputDate(row.InputDate),
				strconv.Itoa(row.ItemCount),
				money.FormatRupiah(row.Total),
			},
		}
	}

	return cui.Table{
		Header: []string{"Tgl. Faktur", "No. Faktur", "Supplier", "Jenis", "Akun", "Petugas", "Diinput", "Item", "Total"},
		Rows:   tableRows,
		Footer: []string{"Total", invoiceCountLabel(totals.all.count), "", "", "", "", "", "", money.FormatRupiah(totals.all.total)},
		Align: []cui.Alignment{
			cui.AlignLeft, cui.AlignLeft, cui.AlignLeft, cui.AlignLeft, cui.AlignLeft,
			cui.AlignLeft, cui.AlignLeft, cui.AlignRight, cui.AlignRight,
		},
	}
}

func invoiceFilters(options InvoiceFilterOptions) []cui.Filter {
	return []cui.Filter{
		{ID: "supplier", Label: "Supplier", Options: plainOptions(options.Suppliers)},
		{ID: "paymentType", Label: "Jenis", Options: plainOptions(options.PaymentTypes)},
		{ID: "account", Label: "Akun", Options: plainOptions(options.Accounts)},
		{ID: "operator", Label: "Petugas", Options: plainOptions(options.Operators)},
	}
}

func plainOptions(values []string) []cui.Option {
	options := make([]cui.Option, len(values))
	for i, value := range values {
		options[i] = cui.Option{Value: value, Label: value}
	}

	return options
}

func invoiceRecord(p models.Procurement) cui.Record {
	var (
		linesTotal float64
		itemRows   = make([]cui.Row, len(p.ProcurementUnits))
	)

	for i, unit := range p.ProcurementUnits {
		linesTotal += unit.Total

		drugName := unit.DrugName
		if unit.DrugCode != "" {
			drugName += " (" + unit.DrugCode + ")"
		}

		batch := orEmpty(unit.BatchNumber)
		if !unit.ExpiryDate.IsZero() {
			batch += " · ED " + time2.FormatShortDate(unit.ExpiryDate)
		}

		itemRows[i] = cui.Row{
			ID: strconv.Itoa(unit.IDInProcurement),
			Columns: []string{
				drugName,
				batch,
				drug.Stock{Quantity: unit.Amount, Unit: unit.Unit}.String(),
				money.FormatRupiah(unit.UnitBasePrice),
				formatDiscounts(unit.DiscountPercentage, unit.DiscountTwoPercentage, unit.DiscountThreePercentage),
				money.FormatRupiah(unit.Total),
			},
		}
	}

	totals := []cui.LabeledValue{
		{Label: "Subtotal obat", Value: money.FormatRupiah(linesTotal)},
		{Label: "Diskon faktur (" + formatPercentage(p.DiscountPercentage) + ")", Value: formatDeduction(p.DiscountAmount)},
		{Label: "Pajak (" + formatPercentage(p.TaxPercentage) + ")", Value: money.FormatRupiah(p.TaxAmount)},
		{Label: "Biaya lain-lain", Value: money.FormatRupiah(p.MiscellaneousCost)},
	}

	// Show what Vmedis applied beyond the breakdown (e.g. rounding), so that
	// the breakdown always adds up to the total.
	if other := p.Total - (linesTotal - p.DiscountAmount + p.TaxAmount + p.MiscellaneousCost); math.Abs(other) >= 0.5 {
		totals = append(totals, cui.LabeledValue{Label: "Selisih (pembulatan)", Value: money.FormatRupiah(other)})
	}

	totals = append(totals, cui.LabeledValue{Label: "Total Faktur", Value: money.FormatRupiah(p.Total), Emphasis: true})

	invoiceDate := time.Time(p.InvoiceDate)

	return cui.Record{
		ID:    p.InvoiceNumber,
		Title: "Faktur Pembelian " + p.InvoiceNumber,
		Date:  invoiceDate.Format(time.DateOnly),
		Meta: []cui.LabeledValue{
			{Label: "Supplier", Value: orEmpty(p.Supplier)},
			{Label: "Tgl. Faktur", Value: time2.FormatShortDate(invoiceDate)},
			{Label: "Diinput", Value: formatInputDate(p.InputDate)},
			{Label: "Jenis", Value: orEmpty(p.PaymentType)},
			{Label: "Akun", Value: orEmpty(p.PaymentAccount)},
			{Label: "Gudang", Value: orEmpty(p.Warehouse)},
			{Label: "Petugas", Value: orEmpty(p.Operator)},
			{Label: "Diskon tunai", Value: formatPercentage(p.CashDiscountPercentage)},
		},
		Items: cui.Table{
			Header: []string{"Obat", "Batch / ED", "Jumlah", "Harga Dasar", "Diskon 1/2/3", "Total"},
			Rows:   itemRows,
			Align: []cui.Alignment{
				cui.AlignLeft, cui.AlignLeft, cui.AlignRight,
				cui.AlignRight, cui.AlignRight, cui.AlignRight,
			},
		},
		Totals: totals,
	}
}

func formatInputDate(t time.Time) string {
	if t.IsZero() {
		return emptyValue
	}

	return time2.FormatShortDateTime(t)
}

func formatDiscounts(percentages ...float64) string {
	parts := make([]string, len(percentages))
	for i, p := range percentages {
		parts[i] = formatPercentage(p)
	}

	return strings.Join(parts, " / ")
}

// formatPercentage formats e.g. 2.5 as "2,5%", in the Indonesian style.
func formatPercentage(p float64) string {
	return strings.ReplaceAll(strconv.FormatFloat(p, 'f', -1, 64), ".", ",") + "%"
}

func invoiceCountLabel(count int64) string {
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
