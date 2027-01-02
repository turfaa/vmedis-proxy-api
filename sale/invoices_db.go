package sale

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/pkg2/listquery"
)

// InvoiceFilter selects the sales listed on the sale invoice list.
type InvoiceFilter struct {
	// From and Until bound the time the sales were sold at, inclusive.
	From  time.Time
	Until time.Time

	// Search matches the invoice number, patient or doctor (case-insensitive,
	// partial), or the name (partial) or code (exact) of a drug in the sale.
	Search string

	// Each filter keeps the sales whose value is one of the given ones;
	// an empty filter keeps all.
	Payments []string
	Shifts   []string
	Cashiers []string
	Salesmen []string
}

// InvoiceSort is the order the sale invoices are listed in.
type InvoiceSort string

const (
	// InvoiceSortNewest lists the most recent sales first; it is the default.
	InvoiceSortNewest InvoiceSort = ""
	// InvoiceSortTimeAsc lists the oldest sales first.
	InvoiceSortTimeAsc   InvoiceSort = "time_asc"
	InvoiceSortTotalAsc  InvoiceSort = "total_asc"
	InvoiceSortTotalDesc InvoiceSort = "total_desc"
)

// ParseInvoiceSort returns the sort named by a query parameter, empty for the
// default.
func ParseInvoiceSort(raw string) (InvoiceSort, error) {
	switch s := InvoiceSort(raw); s {
	case InvoiceSortNewest, InvoiceSortTimeAsc, InvoiceSortTotalAsc, InvoiceSortTotalDesc:
		return s, nil
	default:
		return "", fmt.Errorf("sort must be %s, %s or %s, got %q", InvoiceSortTimeAsc, InvoiceSortTotalAsc, InvoiceSortTotalDesc, raw)
	}
}

// orderBy returns the ORDER BY of the sort. Equal totals are listed most
// recent first, so that pages never overlap.
func (s InvoiceSort) orderBy() string {
	const newest = "sales.sold_at DESC, sales.id DESC"

	switch s {
	case InvoiceSortTimeAsc:
		return "sales.sold_at ASC, sales.id ASC"
	case InvoiceSortTotalAsc:
		return "sales.total ASC, " + newest
	case InvoiceSortTotalDesc:
		return "sales.total DESC, " + newest
	default:
		return newest
	}
}

// InvoiceRow is a sale on the invoice list, with its number of lines.
type InvoiceRow struct {
	models.Sale
	ItemCount int
}

// PaymentSummary is the number and total of the filtered sales of one
// payment type.
type PaymentSummary struct {
	Payment      string
	InvoiceCount int64
	Total        float64
}

// InvoiceFilterOptions are the distinct values the sales in a time range
// have, to pick filters from.
type InvoiceFilterOptions struct {
	Payments []string
	Shifts   []string
	Cashiers []string
	Salesmen []string
}

func (f InvoiceFilter) scope(db *gorm.DB) *gorm.DB {
	db = db.Where("sales.sold_at BETWEEN ? AND ?", f.From, f.Until)

	if f.Search != "" {
		pattern := listquery.ContainsPattern(f.Search)
		db = db.Where(
			`LOWER(sales.invoice_number) LIKE ? ESCAPE '\'
			OR LOWER(sales.patient_name) LIKE ? ESCAPE '\'
			OR LOWER(sales.doctor) LIKE ? ESCAPE '\'
			OR EXISTS (
				SELECT 1 FROM sale_units su
				WHERE su.invoice_number = sales.invoice_number
					AND su.deleted_at IS NULL
					AND (LOWER(su.drug_name) LIKE ? ESCAPE '\' OR LOWER(su.drug_code) = LOWER(?))
			)`,
			pattern, pattern, pattern, pattern, f.Search,
		)
	}

	for _, in := range []struct {
		column string
		values []string
	}{
		{"sales.payment", f.Payments},
		{"sales.shift", f.Shifts},
		{"sales.cashier", f.Cashiers},
		{"sales.salesman", f.Salesmen},
	} {
		if len(in.values) > 0 {
			db = db.Where(in.column+" IN ?", in.values)
		}
	}

	return db
}

// GetInvoiceSummary returns the number and total of the filtered sales per
// payment type, over all of them, not only one page.
func (d *Database) GetInvoiceSummary(ctx context.Context, filter InvoiceFilter) ([]PaymentSummary, error) {
	var summaries []PaymentSummary
	if err := d.dbCtx(ctx).
		Model(&models.Sale{}).
		Scopes(filter.scope).
		Select("sales.payment AS payment, COUNT(*) AS invoice_count, COALESCE(SUM(sales.total), 0) AS total").
		Group("sales.payment").
		Order("sales.payment").
		Scan(&summaries).
		Error; err != nil {
		return nil, fmt.Errorf("get sale invoice summary from DB: %w", err)
	}

	return summaries, nil
}

// GetInvoiceRows returns one page of the filtered sales, in the given order.
func (d *Database) GetInvoiceRows(ctx context.Context, filter InvoiceFilter, sort InvoiceSort, offset int, limit int) ([]InvoiceRow, error) {
	var rows []InvoiceRow
	if err := d.dbCtx(ctx).
		Model(&models.Sale{}).
		Scopes(filter.scope).
		Select(`sales.*, (
			SELECT COUNT(*) FROM sale_units su
			WHERE su.invoice_number = sales.invoice_number AND su.deleted_at IS NULL
		) AS item_count`).
		Order(sort.orderBy()).
		Offset(offset).
		Limit(limit).
		Scan(&rows).
		Error; err != nil {
		return nil, fmt.Errorf("get sale invoice rows from DB: %w", err)
	}

	return rows, nil
}

// GetInvoiceFilterOptions returns the distinct, non-empty payment types,
// shifts, cashiers and salesmen of the sales sold between from and until.
func (d *Database) GetInvoiceFilterOptions(ctx context.Context, from time.Time, until time.Time) (InvoiceFilterOptions, error) {
	var options InvoiceFilterOptions
	for _, distinct := range []struct {
		column string
		target *[]string
	}{
		{"payment", &options.Payments},
		{"shift", &options.Shifts},
		{"cashier", &options.Cashiers},
		{"salesman", &options.Salesmen},
	} {
		column, target := distinct.column, distinct.target

		if err := d.dbCtx(ctx).
			Model(&models.Sale{}).
			Where("sold_at BETWEEN ? AND ?", from, until).
			Where(column+" <> ''").
			Distinct(column).
			Order(column).
			Pluck(column, target).
			Error; err != nil {
			return InvoiceFilterOptions{}, fmt.Errorf("get distinct sale %s from DB: %w", column, err)
		}
	}

	return options, nil
}

// GetInvoice returns the non-deleted sale with the given invoice number and
// its lines, in the order they were added. It returns gorm.ErrRecordNotFound
// when there is no such sale.
func (d *Database) GetInvoice(ctx context.Context, invoiceNumber string) (models.Sale, error) {
	var sale models.Sale
	if err := d.dbCtx(ctx).
		Preload("SaleUnits", func(db *gorm.DB) *gorm.DB { return db.Order("id_in_sale") }).
		Where("invoice_number = ?", invoiceNumber).
		Take(&sale).
		Error; err != nil {
		return models.Sale{}, fmt.Errorf("get sale %s from DB: %w", invoiceNumber, err)
	}

	return sale, nil
}
