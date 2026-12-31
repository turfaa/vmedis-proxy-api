package sale

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/turfaa/vmedis-proxy-api/database"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/pkg2/listquery"
)

// ReturnFilter selects sale returns by the time they were made.
type ReturnFilter struct {
	// From and Until bound the time the returns were made at, inclusive.
	From  time.Time
	Until time.Time

	// Search matches the sale's invoice number, the patient or doctor
	// (case-insensitive, partial), or the name (partial) or code (exact) of
	// a returned drug.
	Search string

	// Each filter keeps the returns whose value is one of the given ones;
	// an empty filter keeps all. Payments are how the money was given back;
	// Shifts and Cashiers are the return's own.
	Payments []string
	Shifts   []string
	Cashiers []string
	// Salesmen keeps the returns of sales made by one of them.
	Salesmen []string
}

// ReturnRow is a return on the return list, with its number of lines.
type ReturnRow struct {
	models.SaleReturn
	ItemCount int
}

// ReturnPaymentSummary is the number and total of the filtered returns
// refunded one way.
type ReturnPaymentSummary struct {
	Payment     string
	ReturnCount int64
	Total       float64
}

// ReturnFilterOptions are the distinct values the returns in a time range
// have, to pick filters from.
type ReturnFilterOptions struct {
	Payments []string
	Shifts   []string
	Cashiers []string
}

// SaleReturnTotal is the number and sum of the returns of one sale.
type SaleReturnTotal struct {
	SaleVmedisID int
	ReturnCount  int64
	Total        float64
}

func (f ReturnFilter) scope(db *gorm.DB) *gorm.DB {
	db = db.Where("sale_returns.returned_at BETWEEN ? AND ?", f.From, f.Until)

	if f.Search != "" {
		pattern := listquery.ContainsPattern(f.Search)
		db = db.Where(
			`LOWER(sale_returns.invoice_number) LIKE ? ESCAPE '\'
			OR LOWER(sale_returns.patient_name) LIKE ? ESCAPE '\'
			OR LOWER(sale_returns.doctor) LIKE ? ESCAPE '\'
			OR EXISTS (
				SELECT 1 FROM sale_return_units sru
				WHERE sru.sale_return_vmedis_id = sale_returns.vmedis_id
					AND sru.deleted_at IS NULL
					AND (LOWER(sru.drug_name) LIKE ? ESCAPE '\' OR LOWER(sru.drug_code) = LOWER(?))
			)`,
			pattern, pattern, pattern, pattern, f.Search,
		)
	}

	for _, in := range []struct {
		column string
		values []string
	}{
		{"sale_returns.refund_payment", f.Payments},
		{"sale_returns.shift", f.Shifts},
		{"sale_returns.cashier", f.Cashiers},
	} {
		if len(in.values) > 0 {
			db = db.Where(in.column+" IN ?", in.values)
		}
	}

	if len(f.Salesmen) > 0 {
		db = db.Where(`EXISTS (
			SELECT 1 FROM sales s
			WHERE s.vmedis_id = sale_returns.sale_vmedis_id AND s.deleted_at IS NULL AND s.salesman IN ?
		)`, f.Salesmen)
	}

	return db
}

// GetReturnSummary returns the number and total of the filtered returns per
// refund payment, over all of them.
func (d *Database) GetReturnSummary(ctx context.Context, filter ReturnFilter) ([]ReturnPaymentSummary, error) {
	var summaries []ReturnPaymentSummary
	if err := d.dbCtx(ctx).
		Model(&models.SaleReturn{}).
		Scopes(filter.scope).
		Select("sale_returns.refund_payment AS payment, COUNT(*) AS return_count, COALESCE(SUM(sale_returns.total), 0) AS total").
		Group("sale_returns.refund_payment").
		Order("sale_returns.refund_payment").
		Scan(&summaries).
		Error; err != nil {
		return nil, fmt.Errorf("get sale return summary from DB: %w", err)
	}

	return summaries, nil
}

// GetReturnRows returns one page of the filtered returns, most recent first.
func (d *Database) GetReturnRows(ctx context.Context, filter ReturnFilter, offset int, limit int) ([]ReturnRow, error) {
	var rows []ReturnRow
	if err := d.dbCtx(ctx).
		Model(&models.SaleReturn{}).
		Scopes(filter.scope).
		Select(`sale_returns.*, (
			SELECT COUNT(*) FROM sale_return_units sru
			WHERE sru.sale_return_vmedis_id = sale_returns.vmedis_id AND sru.deleted_at IS NULL
		) AS item_count`).
		Order("sale_returns.returned_at DESC, sale_returns.vmedis_id DESC").
		Offset(offset).
		Limit(limit).
		Scan(&rows).
		Error; err != nil {
		return nil, fmt.Errorf("get sale return rows from DB: %w", err)
	}

	return rows, nil
}

// GetReturnFilterOptions returns the distinct, non-empty refund payments,
// shifts and cashiers of the returns made between from and until.
func (d *Database) GetReturnFilterOptions(ctx context.Context, from time.Time, until time.Time) (ReturnFilterOptions, error) {
	var options ReturnFilterOptions
	for _, distinct := range []struct {
		column string
		target *[]string
	}{
		{"refund_payment", &options.Payments},
		{"shift", &options.Shifts},
		{"cashier", &options.Cashiers},
	} {
		if err := d.dbCtx(ctx).
			Model(&models.SaleReturn{}).
			Where("returned_at BETWEEN ? AND ?", from, until).
			Where(distinct.column+" <> ''").
			Distinct(distinct.column).
			Order(distinct.column).
			Pluck(distinct.column, distinct.target).
			Error; err != nil {
			return ReturnFilterOptions{}, fmt.Errorf("get distinct sale return %s from DB: %w", distinct.column, err)
		}
	}

	return options, nil
}

// GetSaleReturn returns the non-deleted return with the given Vmedis id and
// its lines. It returns gorm.ErrRecordNotFound when there is no such return.
func (d *Database) GetSaleReturn(ctx context.Context, vmedisID int) (models.SaleReturn, error) {
	var saleReturn models.SaleReturn
	if err := d.dbCtx(ctx).
		Preload("Units", func(db *gorm.DB) *gorm.DB { return db.Order("vmedis_id") }).
		Where("vmedis_id = ?", vmedisID).
		Take(&saleReturn).
		Error; err != nil {
		return models.SaleReturn{}, fmt.Errorf("get sale return %d from DB: %w", vmedisID, err)
	}

	return saleReturn, nil
}

// GetSaleReturnsOfSale returns the non-deleted returns of the sale with the
// given Vmedis id, whenever they were made, oldest first, with their lines.
func (d *Database) GetSaleReturnsOfSale(ctx context.Context, saleVmedisID int) ([]models.SaleReturn, error) {
	var returns []models.SaleReturn
	if err := d.dbCtx(ctx).
		Preload("Units", func(db *gorm.DB) *gorm.DB { return db.Order("vmedis_id") }).
		Where("sale_vmedis_id = ?", saleVmedisID).
		Order("returned_at, vmedis_id").
		Find(&returns).
		Error; err != nil {
		return nil, fmt.Errorf("get returns of sale %d from DB: %w", saleVmedisID, err)
	}

	return returns, nil
}

// GetSaleReturnTotals returns, for each of the sales with the given Vmedis
// ids that has returns, their number and sum, whenever they were made.
func (d *Database) GetSaleReturnTotals(ctx context.Context, saleVmedisIDs []int) (map[int]SaleReturnTotal, error) {
	totals := make(map[int]SaleReturnTotal)
	if len(saleVmedisIDs) == 0 {
		return totals, nil
	}

	var rows []SaleReturnTotal
	if err := d.dbCtx(ctx).
		Model(&models.SaleReturn{}).
		Select("sale_vmedis_id, COUNT(*) AS return_count, COALESCE(SUM(total), 0) AS total").
		Where("sale_vmedis_id IN ?", saleVmedisIDs).
		Group("sale_vmedis_id").
		Scan(&rows).
		Error; err != nil {
		return nil, fmt.Errorf("get sale return totals from DB: %w", err)
	}

	for _, row := range rows {
		totals[row.SaleVmedisID] = row
	}

	return totals, nil
}

// GetSalesByVmedisIDs returns the non-deleted sales with the given Vmedis
// ids, without their lines, by Vmedis id.
func (d *Database) GetSalesByVmedisIDs(ctx context.Context, vmedisIDs []int) (map[int]models.Sale, error) {
	sales := make(map[int]models.Sale)
	if len(vmedisIDs) == 0 {
		return sales, nil
	}

	var rows []models.Sale
	if err := d.dbCtx(ctx).Where("vmedis_id IN ?", vmedisIDs).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("get sales by vmedis ids from DB: %w", err)
	}

	for _, row := range rows {
		sales[row.VmedisID] = row
	}

	return sales, nil
}

// GetSaleUnitsBySaleVmedisIDs returns the lines of the non-deleted sales with
// the given Vmedis ids, by the sale's Vmedis id.
func (d *Database) GetSaleUnitsBySaleVmedisIDs(ctx context.Context, vmedisIDs []int) (map[int][]models.SaleUnit, error) {
	units := make(map[int][]models.SaleUnit)
	if len(vmedisIDs) == 0 {
		return units, nil
	}

	var rows []struct {
		models.SaleUnit
		SaleVmedisID int
	}
	if err := d.dbCtx(ctx).
		Model(&models.SaleUnit{}).
		Select("sale_units.*, sales.vmedis_id AS sale_vmedis_id").
		Joins("JOIN sales ON sales.invoice_number = sale_units.invoice_number AND sales.deleted_at IS NULL").
		Where("sales.vmedis_id IN ?", vmedisIDs).
		Scan(&rows).
		Error; err != nil {
		return nil, fmt.Errorf("get sale units by sale vmedis ids from DB: %w", err)
	}

	for _, row := range rows {
		units[row.SaleVmedisID] = append(units[row.SaleVmedisID], row.SaleUnit)
	}

	return units, nil
}

// ReplaceSaleReturnsBetweenTime makes the stored returns made between from
// and until (inclusive) the given ones: they are inserted or updated (and
// revived if soft-deleted), lines they no longer have are soft-deleted, and
// stored returns of that time that aren't among them are soft-deleted, unless
// they were updated at or after runStartedAt, by a run that started later.
// It returns how many returns were soft-deleted.
func (d *Database) ReplaceSaleReturnsBetweenTime(ctx context.Context, from, until time.Time, returns []models.SaleReturn, runStartedAt time.Time) (deleted int64, err error) {
	err = d.dbCtx(ctx).Transaction(func(tx *gorm.DB) error {
		keep := make([]int, 0, len(returns))
		for _, r := range returns {
			keep = append(keep, r.VmedisID)
		}

		if len(returns) > 0 {
			if err := tx.Clauses(clause.OnConflict{
				Columns: []clause.Column{{Name: "vmedis_id"}},
				DoUpdates: database.UndeleteAndUpdateColumns([]string{
					"updated_at", "number", "sale_vmedis_id", "invoice_number", "returned_at", "shift", "cashier",
					"prescription_number", "patient_name", "doctor", "sale_payment", "refund_payment",
					"discount", "tax", "total",
				}),
			}).Omit("Units").Create(&returns).Error; err != nil {
				return fmt.Errorf("upsert sale returns: %w", err)
			}
		}

		for _, r := range returns {
			lineIDs := make([]int, 0, len(r.Units))
			for _, u := range r.Units {
				lineIDs = append(lineIDs, u.VmedisID)
			}

			if len(r.Units) > 0 {
				if err := tx.Clauses(clause.OnConflict{
					Columns: []clause.Column{{Name: "vmedis_id"}},
					DoUpdates: database.UndeleteAndUpdateColumns([]string{
						"updated_at", "sale_return_vmedis_id", "sale_unit_vmedis_id", "sale_id_in_sale", "drug_code",
						"drug_name", "batch", "expires_at", "amount", "unit", "unit_price", "price_category",
						"discount", "tuslah", "embalase", "total",
					}),
				}).Create(&r.Units).Error; err != nil {
					return fmt.Errorf("upsert lines of sale return %d: %w", r.VmedisID, err)
				}
			}

			gone := tx.Where("sale_return_vmedis_id = ?", r.VmedisID)
			if len(lineIDs) > 0 {
				gone = gone.Where("vmedis_id NOT IN ?", lineIDs)
			}
			if err := gone.Delete(&models.SaleReturnUnit{}).Error; err != nil {
				return fmt.Errorf("delete removed lines of sale return %d: %w", r.VmedisID, err)
			}
		}

		var goneIDs []int
		gone := tx.Model(&models.SaleReturn{}).
			Where("returned_at BETWEEN ? AND ?", from, until).
			Where("updated_at < ?", runStartedAt)
		if len(keep) > 0 {
			gone = gone.Where("vmedis_id NOT IN ?", keep)
		}
		if err := gone.Pluck("vmedis_id", &goneIDs).Error; err != nil {
			return fmt.Errorf("find sale returns no longer in vmedis: %w", err)
		}
		if len(goneIDs) == 0 {
			return nil
		}

		res := tx.Where("vmedis_id IN ?", goneIDs).Delete(&models.SaleReturn{})
		if res.Error != nil {
			return fmt.Errorf("delete sale returns no longer in vmedis: %w", res.Error)
		}
		deleted = res.RowsAffected

		if err := tx.Where("sale_return_vmedis_id IN ?", goneIDs).Delete(&models.SaleReturnUnit{}).Error; err != nil {
			return fmt.Errorf("delete lines of sale returns no longer in vmedis: %w", err)
		}

		return nil
	})

	return deleted, err
}
