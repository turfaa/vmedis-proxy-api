package sale

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/pkg2/listquery"
)

// SaleLineFilter selects the sale lines of the sale line search.
type SaleLineFilter struct {
	// From and Until bound the time the sales were sold at, inclusive.
	From  time.Time
	Until time.Time

	// Search matches the invoice number or the drug name (case-insensitive,
	// partial). Empty matches every line.
	Search string

	// DiscountedOnly keeps only the lines with a discount above zero.
	DiscountedOnly bool

	// Limit is the most lines to return, after skipping Offset of them.
	Limit  int
	Offset int
}

// SaleLineKey identifies one line of a sale.
type SaleLineKey struct {
	InvoiceNumber string
	IDInSale      int
}

// saleLineRow is a sale line joined with the sale it is in.
type saleLineRow struct {
	InvoiceNumber string
	IDInSale      int
	SoldAt        time.Time
	Salesman      string
	Cashier       string
	DrugCode      string
	DrugName      string
	Batch         string
	Amount        float64
	Unit          string
	UnitPrice     float64
	Discount      float64
	Tuslah        float64
	Embalase      float64
	Total         float64
	// ReturnedAmount and ReturnedTotal sum the returned lines linked to
	// this line.
	ReturnedAmount float64
	ReturnedTotal  float64
}

const saleLineColumns = `sale_units.invoice_number AS invoice_number,
	sale_units.id_in_sale AS id_in_sale,
	sales.sold_at AS sold_at,
	sales.salesman AS salesman,
	sales.cashier AS cashier,
	sale_units.drug_code AS drug_code,
	sale_units.drug_name AS drug_name,
	sale_units.batch AS batch,
	sale_units.amount AS amount,
	sale_units.unit AS unit,
	sale_units.unit_price AS unit_price,
	sale_units.discount AS discount,
	sale_units.tuslah AS tuslah,
	sale_units.embalase AS embalase,
	sale_units.total AS total,
	COALESCE(line_returns.returned_amount, 0) AS returned_amount,
	COALESCE(line_returns.returned_total, 0) AS returned_total`

// lineReturnsJoin sums, per sale line, the returned lines linked to it:
// through the return's sale (pjid, our sales.vmedis_id) and the matched
// line of our copy of the sale.
const lineReturnsJoin = `LEFT JOIN (
	SELECT sale_returns.sale_vmedis_id AS sale_vmedis_id,
		sale_return_units.sale_id_in_sale AS sale_id_in_sale,
		SUM(sale_return_units.amount) AS returned_amount,
		SUM(sale_return_units.total) AS returned_total
	FROM sale_return_units
	JOIN sale_returns ON sale_returns.vmedis_id = sale_return_units.sale_return_vmedis_id AND sale_returns.deleted_at IS NULL
	WHERE sale_return_units.deleted_at IS NULL AND sale_return_units.sale_id_in_sale IS NOT NULL
	GROUP BY sale_returns.sale_vmedis_id, sale_return_units.sale_id_in_sale
) AS line_returns ON line_returns.sale_vmedis_id = sales.vmedis_id AND line_returns.sale_id_in_sale = sale_units.id_in_sale`

func (d *Database) saleLines(ctx context.Context) *gorm.DB {
	return d.dbCtx(ctx).
		Table("sale_units").
		Select(saleLineColumns).
		Joins("JOIN sales ON sales.invoice_number = sale_units.invoice_number AND sales.deleted_at IS NULL").
		Joins(lineReturnsJoin).
		Where("sale_units.deleted_at IS NULL")
}

// SearchSaleLines returns the sale lines that match the filter, most recent
// sale first, at most filter.Limit of them, and how many match in all.
func (d *Database) SearchSaleLines(ctx context.Context, filter SaleLineFilter) ([]saleLineRow, int64, error) {
	query := d.saleLines(ctx).Where("sales.sold_at BETWEEN ? AND ?", filter.From, filter.Until)

	if filter.Search != "" {
		pattern := listquery.ContainsPattern(filter.Search)
		query = query.Where(
			`LOWER(sale_units.invoice_number) LIKE ? ESCAPE '\' OR LOWER(sale_units.drug_name) LIKE ? ESCAPE '\'`,
			pattern, pattern,
		)
	}

	if filter.DiscountedOnly {
		query = query.Where("sale_units.discount > 0")
	}

	query = query.Session(&gorm.Session{})

	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("count sale lines in DB: %w", err)
	}

	var rows []saleLineRow
	if err := query.
		Order("sales.sold_at DESC, sale_units.invoice_number, sale_units.id_in_sale").
		Limit(filter.Limit).
		Offset(filter.Offset).
		Scan(&rows).
		Error; err != nil {
		return nil, 0, fmt.Errorf("search sale lines in DB: %w", err)
	}

	return rows, total, nil
}

// GetSaleLines returns the sale lines with the given keys that exist, in no
// particular order. Keys that match no line are left out.
func (d *Database) GetSaleLines(ctx context.Context, keys []SaleLineKey) ([]saleLineRow, error) {
	if len(keys) == 0 {
		return nil, nil
	}

	condition := d.dbCtx(ctx)
	for _, key := range keys {
		condition = condition.Or("sale_units.invoice_number = ? AND sale_units.id_in_sale = ?", key.InvoiceNumber, key.IDInSale)
	}

	var rows []saleLineRow
	if err := d.saleLines(ctx).Where(condition).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("get sale lines from DB: %w", err)
	}

	return rows, nil
}

// SalesAccounts are the distinct salesman names and cashier usernames that
// sales were recorded with.
type SalesAccounts struct {
	Salesmen []string `json:"salesmen"`
	Cashiers []string `json:"cashiers"`
}

// GetSalesAccounts returns the distinct, non-empty salesmen and cashiers of
// the sales sold since the given time, sorted.
func (d *Database) GetSalesAccounts(ctx context.Context, since time.Time) (SalesAccounts, error) {
	accounts := SalesAccounts{Salesmen: []string{}, Cashiers: []string{}}
	for _, distinct := range []struct {
		column string
		target *[]string
	}{
		{"salesman", &accounts.Salesmen},
		{"cashier", &accounts.Cashiers},
	} {
		if err := d.dbCtx(ctx).
			Table("sales").
			Where("deleted_at IS NULL AND sold_at >= ?", since).
			Where(distinct.column+" <> ''").
			Distinct(distinct.column).
			Order(distinct.column).
			Pluck(distinct.column, distinct.target).
			Error; err != nil {
			return SalesAccounts{}, fmt.Errorf("get distinct sale %s from DB: %w", distinct.column, err)
		}
	}

	return accounts, nil
}
