package procurement

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/pkg2/listquery"
)

// InvoiceFilter selects the procurements listed on the procurement invoice
// list.
type InvoiceFilter struct {
	// From and Until bound the invoice date, inclusive.
	From  time.Time
	Until time.Time

	// Search matches the invoice number or supplier (case-insensitive,
	// partial), or the name (partial) or code (exact) of a drug in the
	// procurement.
	Search string

	// Each filter keeps the procurements whose value is one of the given
	// ones; an empty filter keeps all.
	Suppliers    []string
	PaymentTypes []string
	Accounts     []string
	Operators    []string
}

// InvoiceRow is a procurement on the invoice list, with its number of lines.
type InvoiceRow struct {
	models.Procurement
	ItemCount int
}

// PaymentTypeSummary is the number and total of the filtered procurements of
// one payment type.
type PaymentTypeSummary struct {
	PaymentType  string
	InvoiceCount int64
	Total        float64
}

// InvoiceFilterOptions are the distinct values the procurements in an
// invoice date range have, to pick filters from.
type InvoiceFilterOptions struct {
	Suppliers    []string
	PaymentTypes []string
	Accounts     []string
	Operators    []string
}

func (f InvoiceFilter) scope(db *gorm.DB) *gorm.DB {
	db = db.Where("procurements.invoice_date BETWEEN ? AND ?", f.From, f.Until)

	if f.Search != "" {
		pattern := listquery.ContainsPattern(f.Search)
		db = db.Where(
			`LOWER(procurements.invoice_number) LIKE ? ESCAPE '\'
			OR LOWER(procurements.supplier) LIKE ? ESCAPE '\'
			OR EXISTS (
				SELECT 1 FROM procurement_units pu
				WHERE pu.invoice_number = procurements.invoice_number
					AND pu.deleted_at IS NULL
					AND (LOWER(pu.drug_name) LIKE ? ESCAPE '\' OR LOWER(pu.drug_code) = LOWER(?))
			)`,
			pattern, pattern, pattern, f.Search,
		)
	}

	for _, in := range []struct {
		column string
		values []string
	}{
		{"procurements.supplier", f.Suppliers},
		{"procurements.payment_type", f.PaymentTypes},
		{"procurements.payment_account", f.Accounts},
		{"procurements.operator", f.Operators},
	} {
		if len(in.values) > 0 {
			db = db.Where(in.column+" IN ?", in.values)
		}
	}

	return db
}

// GetInvoiceSummary returns the number and total of the filtered
// procurements per payment type, over all of them, not only one page.
func (d *Database) GetInvoiceSummary(ctx context.Context, filter InvoiceFilter) ([]PaymentTypeSummary, error) {
	var summaries []PaymentTypeSummary
	if err := d.dbCtx(ctx).
		Model(&models.Procurement{}).
		Scopes(filter.scope).
		Select("procurements.payment_type AS payment_type, COUNT(*) AS invoice_count, COALESCE(SUM(procurements.total), 0) AS total").
		Group("procurements.payment_type").
		Order("procurements.payment_type").
		Scan(&summaries).
		Error; err != nil {
		return nil, fmt.Errorf("get procurement invoice summary from DB: %w", err)
	}

	return summaries, nil
}

// GetInvoiceRows returns one page of the filtered procurements, latest
// invoice date first.
func (d *Database) GetInvoiceRows(ctx context.Context, filter InvoiceFilter, offset int, limit int) ([]InvoiceRow, error) {
	var rows []InvoiceRow
	if err := d.dbCtx(ctx).
		Model(&models.Procurement{}).
		Scopes(filter.scope).
		Select(`procurements.*, (
			SELECT COUNT(*) FROM procurement_units pu
			WHERE pu.invoice_number = procurements.invoice_number AND pu.deleted_at IS NULL
		) AS item_count`).
		Order("procurements.invoice_date DESC, procurements.input_date DESC, procurements.id DESC").
		Offset(offset).
		Limit(limit).
		Scan(&rows).
		Error; err != nil {
		return nil, fmt.Errorf("get procurement invoice rows from DB: %w", err)
	}

	return rows, nil
}

// GetInvoiceFilterOptions returns the distinct, non-empty suppliers, payment
// types, accounts and operators of the procurements whose invoice date is
// between from and until.
func (d *Database) GetInvoiceFilterOptions(ctx context.Context, from time.Time, until time.Time) (InvoiceFilterOptions, error) {
	var options InvoiceFilterOptions
	for _, distinct := range []struct {
		column string
		target *[]string
	}{
		{"supplier", &options.Suppliers},
		{"payment_type", &options.PaymentTypes},
		{"payment_account", &options.Accounts},
		{"operator", &options.Operators},
	} {
		if err := d.dbCtx(ctx).
			Model(&models.Procurement{}).
			Where("invoice_date BETWEEN ? AND ?", from, until).
			Where(distinct.column+" <> ''").
			Distinct(distinct.column).
			Order(distinct.column).
			Pluck(distinct.column, distinct.target).
			Error; err != nil {
			return InvoiceFilterOptions{}, fmt.Errorf("get distinct procurement %s from DB: %w", distinct.column, err)
		}
	}

	return options, nil
}

// GetInvoice returns the non-deleted procurement with the given invoice
// number and its lines, in invoice order. It returns gorm.ErrRecordNotFound
// when there is no such procurement.
func (d *Database) GetInvoice(ctx context.Context, invoiceNumber string) (models.Procurement, error) {
	var procurement models.Procurement
	if err := d.dbCtx(ctx).
		Preload("ProcurementUnits", func(db *gorm.DB) *gorm.DB { return db.Order("id_in_procurement") }).
		Where("invoice_number = ?", invoiceNumber).
		Take(&procurement).
		Error; err != nil {
		return models.Procurement{}, fmt.Errorf("get procurement %s from DB: %w", invoiceNumber, err)
	}

	return procurement, nil
}
