package sale

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/turfaa/vmedis-proxy-api/database"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/pkg2/slices2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

type Database struct {
	db *gorm.DB
}

func (d *Database) GetSalesBetweenTime(ctx context.Context, from time.Time, to time.Time) ([]Sale, error) {
	var salesModels []models.Sale
	if err := d.dbCtx(ctx).
		Preload("SaleUnits").
		Find(&salesModels, "sold_at BETWEEN ? AND ?", from, to).
		Error; err != nil {
		return nil, fmt.Errorf("get sales from database: %w", err)
	}

	sales := make([]Sale, 0, len(salesModels))
	for _, s := range salesModels {
		sales = append(sales, FromDBSale(s))
	}

	return sales, nil
}

// drugSalesStats is how many times a drug was sold and for how much in total.
type drugSalesStats struct {
	DrugCode    string
	Occurrences int
	TotalAmount float64
}

// GetDrugSalesStatsBetweenTime returns, per drug, how many sale units of the
// drug the sales between the given times have and their total.
// It aggregates in the database so that long time ranges, with more sales and
// sale units than a query can have parameters, still work.
func (d *Database) GetDrugSalesStatsBetweenTime(ctx context.Context, from time.Time, to time.Time) ([]drugSalesStats, error) {
	var stats []drugSalesStats
	if err := d.dbCtx(ctx).
		Model(&models.SaleUnit{}).
		Select("sale_units.drug_code AS drug_code, COUNT(*) AS occurrences, SUM(sale_units.total) AS total_amount").
		Joins("JOIN sales ON sales.invoice_number = sale_units.invoice_number AND sales.deleted_at IS NULL").
		Where("sales.sold_at BETWEEN ? AND ?", from, to).
		Group("sale_units.drug_code").
		Scan(&stats).
		Error; err != nil {
		return nil, fmt.Errorf("get drug sales stats from database: %w", err)
	}

	return stats, nil
}

// GetSaleLineDrugNames returns the different drug names, sorted, that the
// sale lines between the given times have for each of the given drug codes.
func (d *Database) GetSaleLineDrugNames(ctx context.Context, from time.Time, to time.Time, drugCodes []string) (map[string][]string, error) {
	var rows []struct {
		DrugCode string
		DrugName string
	}
	if err := d.dbCtx(ctx).
		Model(&models.SaleUnit{}).
		Distinct("sale_units.drug_code", "sale_units.drug_name").
		Joins("JOIN sales ON sales.invoice_number = sale_units.invoice_number AND sales.deleted_at IS NULL").
		Where("sales.sold_at BETWEEN ? AND ?", from, to).
		Where("sale_units.drug_code IN ?", drugCodes).
		Where("sale_units.drug_name <> ''").
		Order("sale_units.drug_code").
		Order("sale_units.drug_name").
		Scan(&rows).
		Error; err != nil {
		return nil, fmt.Errorf("get sale line drug names from database: %w", err)
	}

	names := make(map[string][]string, len(rows))
	for _, r := range rows {
		names[r.DrugCode] = append(names[r.DrugCode], r.DrugName)
	}

	return names, nil
}

func (d *Database) GetAggregatedSalesBetweenTime(ctx context.Context, from time.Time, to time.Time) ([]AggregatedSale, error) {
	var sales []AggregatedSale
	if err := d.dbCtx(ctx).
		Raw(
			`
SELECT 
	drugs.name AS drug_name,
	sales.amount AS quantity,
	sales.unit AS unit
FROM
	(
		SELECT drug_code, SUM(amount) as amount, unit
		FROM
			sale_units JOIN sales ON sale_units.invoice_number = sales.invoice_number
		WHERE
			sales.sold_at BETWEEN ? AND ?
			AND sales.deleted_at IS NULL
			AND sale_units.deleted_at IS NULL
		GROUP BY drug_code, unit
	) sales
	JOIN drugs ON sales.drug_code = drugs.vmedis_code
ORDER BY drugs.name`,
			from,
			to,
		).
		Find(&sales).
		Error; err != nil {
		return nil, fmt.Errorf("get aggregated sales between %s and %s from DB: %w", from, to, err)
	}

	return sales, nil
}

// GetLastDrugSales returns the sales of the given drug, most recent first.
// The limit is capped at 20 so that one request cannot pull the whole history.
func (d *Database) GetLastDrugSales(ctx context.Context, drugCode string, limit int) ([]DrugSale, error) {
	limit = min(limit, 20)

	var sales []DrugSale
	if err := d.dbCtx(ctx).
		Raw(
			`
SELECT
	sales.sold_at,
	sale_units.invoice_number,
	sale_units.drug_code,
	sale_units.drug_name,
	sale_units.amount,
	sale_units.unit,
	sale_units.unit_price,
	sale_units.price_category,
	sale_units.discount,
	sale_units.total
FROM sale_units
JOIN sales ON sale_units.invoice_number = sales.invoice_number
WHERE sale_units.drug_code = ?
	AND sales.deleted_at IS NULL
	AND sale_units.deleted_at IS NULL
ORDER BY sales.sold_at DESC, sale_units.id DESC
LIMIT ?
			`,
			drugCode,
			limit,
		).
		Find(&sales).
		Error; err != nil {
		return nil, fmt.Errorf("execute SQL query: %w", err)
	}

	return sales, nil
}

func (d *Database) GetSalesStatisticsBetweenTime(ctx context.Context, from time.Time, to time.Time) ([]Statistics, error) {
	var modelStats []models.SaleStatistics
	if err := d.dbCtx(ctx).
		Where("pulled_at BETWEEN ? AND ?", from, to).
		Order("pulled_at ASC").
		Find(&modelStats).
		Error; err != nil {
		return nil, fmt.Errorf("get sales statistics between %s and %s from DB: %w", from, to, err)
	}

	stats := make([]Statistics, 0, len(modelStats))
	for _, s := range modelStats {
		stats = append(stats, FromDBSaleStatistics(s))
	}

	return stats, nil
}

func (d *Database) UpsertVmedisSales(ctx context.Context, vmedisSales []vmedisv2.Sale) error {
	if len(vmedisSales) == 0 {
		return nil
	}

	dbSales := slices2.Map(vmedisSales, VmedisSaleToDBSale)

	return d.dbCtx(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(
			clause.OnConflict{
				Columns: []clause.Column{{Name: "invoice_number"}},
				DoUpdates: database.UndeleteAndUpdateColumns([]string{
					"updated_at",
					"vmedis_id",
					"sold_at",
					"cashier",
					"patient_name",
					"doctor",
					"salesman",
					"payment",
					"shift",
					"total",
				}),
			}).
			Omit("SaleUnits").
			Create(&dbSales).
			Error; err != nil {
			return fmt.Errorf("create sales: %w", err)
		}

		for _, sale := range dbSales {
			if len(sale.SaleUnits) > 0 {
				if err := tx.Clauses(
					clause.OnConflict{
						Columns: []clause.Column{{Name: "invoice_number"}, {Name: "id_in_sale"}},
						DoUpdates: database.UndeleteAndUpdateColumns([]string{
							"updated_at",
							"drug_code",
							"drug_name",
							"batch",
							"amount",
							"unit",
							"unit_price",
							"price_category",
							"discount",
							"tuslah",
							"embalase",
							"total",
						}),
					}).
					Create(&sale.SaleUnits).
					Error; err != nil {
					return fmt.Errorf("create sale units: %w", err)
				}
			} else {
				telemetry.Printf(ctx, "sale %s has no sale unit", sale.InvoiceNumber)
			}
		}

		return nil
	})
}

// GetSaleInvoiceNumbersBetweenTime returns the invoice numbers of the
// non-deleted sales sold between the given times.
func (d *Database) GetSaleInvoiceNumbersBetweenTime(ctx context.Context, from time.Time, to time.Time) ([]string, error) {
	var invoiceNumbers []string
	if err := d.dbCtx(ctx).
		Model(&models.Sale{}).
		Where("sold_at BETWEEN ? AND ?", from, to).
		Pluck("invoice_number", &invoiceNumbers).
		Error; err != nil {
		return nil, fmt.Errorf("get sale invoice numbers between %s and %s from DB: %w", from, to, err)
	}

	return invoiceNumbers, nil
}

// DeleteSaleByInvoiceNumber soft-deletes the sale with the given invoice number
// together with its sale units, so that queries reading sale units on their own
// don't keep seeing the units of a deleted sale.
func (d *Database) DeleteSaleByInvoiceNumber(ctx context.Context, invoiceNumber string) error {
	return d.dbCtx(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("invoice_number = ?", invoiceNumber).Delete(&models.SaleUnit{}).Error; err != nil {
			return fmt.Errorf("delete sale units of sale %s: %w", invoiceNumber, err)
		}

		if err := tx.Where("invoice_number = ?", invoiceNumber).Delete(&models.Sale{}).Error; err != nil {
			return fmt.Errorf("delete sale %s: %w", invoiceNumber, err)
		}

		return nil
	})
}

func (d *Database) InsertSalesStatistics(ctx context.Context, stats Statistics) error {
	statsModel := stats.ToDBSaleStatistics()
	if err := d.dbCtx(ctx).Create(&statsModel).Error; err != nil {
		return fmt.Errorf("insert sales statistics: %w", err)
	}

	return nil
}

func (d *Database) dbCtx(ctx context.Context) *gorm.DB {
	return d.db.WithContext(ctx)
}

func NewDatabase(db *gorm.DB) *Database {
	return &Database{
		db: db,
	}
}
