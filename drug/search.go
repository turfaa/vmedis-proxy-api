package drug

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/pkg2/listquery"
	"github.com/turfaa/vmedis-proxy-api/pkg2/slices2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

// StockFilter selects drugs by their stock.
type StockFilter string

const (
	// StockAny doesn't filter by stock.
	StockAny StockFilter = ""
	// StockOut is a drug with no stock left in any unit.
	StockOut StockFilter = "out"
	// StockBelowMinimum is a drug with a minimum stock whose stock, converted
	// to its smallest unit, is below it. A drug whose stock or minimum can't
	// be converted is included, flagged StockUnconvertible.
	StockBelowMinimum StockFilter = "below_minimum"
)

// ParseStockFilter parses the stock query parameter.
func ParseStockFilter(s string) (StockFilter, error) {
	switch f := StockFilter(s); f {
	case StockAny, StockOut, StockBelowMinimum:
		return f, nil
	default:
		return "", fmt.Errorf("stock must be %q or %q, got %q", StockOut, StockBelowMinimum, s)
	}
}

// SearchFilter selects the drugs of a search.
type SearchFilter struct {
	// Search matches part of the name or the code, ignoring case.
	Search string
	// Codes are exact vmedis codes.
	Codes []string
	Stock StockFilter
}

// SearchResult is one page of a drug search.
type SearchResult struct {
	Drugs []Drug
	// Total is the number of drugs that match, on every page.
	Total int64
}

// searchMinimumDrugs is how many drugs the "recently updated" window of a
// search must hold, like the unfiltered list.
const searchMinimumDrugs = 1000

// SearchDrugs returns one page of the drugs that match filter, ordered by
// name. Like GetDrugs, it only returns drugs updated recently, in the
// shortest window that holds searchMinimumDrugs of all drugs: chosen before
// filtering, so a search doesn't widen it to drugs vmedis no longer lists.
func (s *Service) SearchDrugs(ctx context.Context, filter SearchFilter, offset, limit int) (result SearchResult, err error) {
	ctx, span := telemetry.StartSpan(ctx, "drug.Service.SearchDrugs")
	defer telemetry.EndSpan(span, &err)
	span.SetAttributes(
		attribute.Bool("apotek.search", filter.Search != ""),
		attribute.Int("apotek.codes", len(filter.Codes)),
		attribute.String("apotek.stock", string(filter.Stock)),
		attribute.Int("apotek.offset", offset),
		attribute.Int("apotek.limit", limit),
	)

	updatedAfter, err := s.db.RecentlyUpdatedWindow(ctx, searchMinimumDrugs)
	if err != nil {
		return SearchResult{}, fmt.Errorf("choose recently updated window: %w", err)
	}

	dbDrugs, total, unconvertible, err := s.db.SearchDrugs(ctx, filter, updatedAfter, offset, limit)
	if err != nil {
		return SearchResult{}, fmt.Errorf("search drugs in DB: %w", err)
	}

	drugs := slices2.Map(dbDrugs, FromDBDrug)
	for i := range drugs {
		drugs[i].StockUnconvertible = unconvertible[drugs[i].VmedisCode]
	}
	span.SetAttributes(attribute.Int64("apotek.total", total), attribute.Int("apotek.count", len(drugs)))

	return SearchResult{Drugs: drugs, Total: total}, nil
}

// RecentlyUpdatedWindow returns the start of the shortest of
// drugsUpdatedAtThresholds in which at least minimumDrugs drugs were updated,
// or of the widest one.
func (d *Database) RecentlyUpdatedWindow(ctx context.Context, minimumDrugs int64) (updatedAfter time.Time, err error) {
	ctx, span := telemetry.StartSpan(ctx, "drug.Database.RecentlyUpdatedWindow")
	defer telemetry.EndSpan(span, &err)

	// One count per threshold, in one query.
	now := time.Now()
	columns := make([]string, len(drugsUpdatedAtThresholds))
	args := make([]any, len(drugsUpdatedAtThresholds))
	for i, threshold := range drugsUpdatedAtThresholds {
		columns[i] = fmt.Sprintf("COALESCE(SUM(CASE WHEN updated_at >= ? THEN 1 ELSE 0 END), 0) AS c%d", i)
		args[i] = now.Add(-threshold)
	}

	counts := make([]int64, len(drugsUpdatedAtThresholds))
	dest := make([]any, len(counts))
	for i := range counts {
		dest[i] = &counts[i]
	}
	if err := d.dbCtx(ctx).Raw("SELECT "+strings.Join(columns, ", ")+" FROM drugs", args...).Row().Scan(dest...); err != nil {
		return time.Time{}, fmt.Errorf("count recently updated drugs: %w", err)
	}

	for i, count := range counts {
		updatedAfter = args[i].(time.Time)
		if count >= minimumDrugs {
			break
		}
	}

	return updatedAfter, nil
}

// stockLevelsSQL is a subquery of every drug's stock and minimum stock in its
// smallest unit: vmedis_code, stock, minimum, and unconvertible (1 when a
// unit of a stock or of the minimum has no conversion to the smallest unit,
// which leaves stock or minimum wrong). A unit's factor is the product of
// the conversions down its chain of parent units; the smallest unit's is 1.
// A drug with several units without a parent (bad data) counts the one with
// the lowest unit_order as its smallest; the others have no factor, so a
// stock in them is unconvertible. Factors are DOUBLE PRECISION in both terms,
// as Postgres requires of a recursive query.
//
// It covers every drug; stockLevelsOfSQL covers those whose codes are its
// three ? parameters (the same list each time).
const stockLevelsSQL = `
WITH RECURSIVE unit_factors(drug_vmedis_code, unit, factor, depth) AS (
	SELECT r.drug_vmedis_code, r.unit, CAST(1 AS DOUBLE PRECISION), 0
	FROM drug_units r
	WHERE r.parent_unit = '' /*units*/
	AND NOT EXISTS (
		SELECT 1 FROM drug_units o
		WHERE o.drug_vmedis_code = r.drug_vmedis_code AND o.parent_unit = ''
		AND (o.unit_order < r.unit_order OR (o.unit_order = r.unit_order AND o.id < r.id))
	)
	UNION ALL
	SELECT u.drug_vmedis_code, u.unit, CAST(f.factor * u.conversion_to_parent_unit AS DOUBLE PRECISION), f.depth + 1
	FROM drug_units u
	JOIN unit_factors f ON f.drug_vmedis_code = u.drug_vmedis_code AND f.unit = u.parent_unit
	WHERE f.depth < 10
),
stock_levels AS (
	SELECT
		s.drug_vmedis_code,
		SUM(s.quantity * COALESCE(f.factor, 0)) AS stock,
		MAX(CASE WHEN f.factor IS NULL OR f.factor <= 0 THEN 1 ELSE 0 END) AS unconvertible
	FROM drug_stocks s
	LEFT JOIN unit_factors f ON f.drug_vmedis_code = s.drug_vmedis_code AND f.unit = s.unit
	WHERE s.quantity > 0 /*stocks*/
	GROUP BY s.drug_vmedis_code
)
SELECT
	d.vmedis_code,
	COALESCE(sl.stock, 0) AS stock,
	d.minimum_stock_quantity * COALESCE(mf.factor, CASE WHEN d.minimum_stock_unit = '' THEN 1 ELSE 0 END) AS minimum,
	CASE
		WHEN COALESCE(sl.unconvertible, 0) = 1 THEN 1
		WHEN d.minimum_stock_quantity > 0 AND d.minimum_stock_unit <> '' AND (mf.factor IS NULL OR mf.factor <= 0) THEN 1
		ELSE 0
	END AS unconvertible
FROM drugs d
LEFT JOIN stock_levels sl ON sl.drug_vmedis_code = d.vmedis_code
LEFT JOIN unit_factors mf ON mf.drug_vmedis_code = d.vmedis_code
	AND (mf.unit = d.minimum_stock_unit OR (d.minimum_stock_unit = '' AND mf.depth = 0))
/*drugs*/`

var stockLevelsOfSQL = strings.NewReplacer(
	"/*units*/", "AND r.drug_vmedis_code IN ?",
	"/*stocks*/", "AND s.drug_vmedis_code IN ?",
	"/*drugs*/", "WHERE d.vmedis_code IN ?",
).Replace(stockLevelsSQL)

// SearchDrugs returns one page of the drugs updated after updatedAfter that
// match filter, ordered by name, with their units and stocks; the number of
// drugs that match; and which of the page's drugs have a stock or minimum
// that can't be converted to their smallest unit.
func (d *Database) SearchDrugs(
	ctx context.Context,
	filter SearchFilter,
	updatedAfter time.Time,
	offset, limit int,
) (drugs []models.Drug, total int64, unconvertible map[string]bool, err error) {
	ctx, span := telemetry.StartSpan(ctx, "drug.Database.SearchDrugs")
	defer telemetry.EndSpan(span, &err)

	where := func(db *gorm.DB) *gorm.DB {
		db = db.Where("drugs.updated_at >= ?", updatedAfter)
		if filter.Search != "" {
			pattern := listquery.ContainsPattern(filter.Search)
			db = db.Where(`(LOWER(drugs.name) LIKE ? ESCAPE '\' OR LOWER(drugs.vmedis_code) LIKE ? ESCAPE '\')`, pattern, pattern)
		}
		if len(filter.Codes) > 0 {
			db = db.Where("drugs.vmedis_code IN ?", filter.Codes)
		}
		switch filter.Stock {
		case StockOut:
			db = db.Where("NOT EXISTS (SELECT 1 FROM drug_stocks s WHERE s.drug_vmedis_code = drugs.vmedis_code AND s.quantity > 0)")
		case StockBelowMinimum:
			db = db.Where("drugs.minimum_stock_quantity > 0").
				Where("drugs.vmedis_code IN (SELECT vmedis_code FROM (" + stockLevelsSQL + ") levels WHERE levels.unconvertible = 1 OR levels.stock < levels.minimum)")
		}
		return db
	}

	// The page's codes, with the number of matches on every row.
	var page []struct {
		VmedisCode string
		Total      int64
	}
	if err := where(d.dbCtx(ctx).Model(&models.Drug{})).
		Select("drugs.vmedis_code, COUNT(*) OVER () AS total").
		Order("drugs.name").
		Order("drugs.vmedis_code").
		Offset(offset).
		Limit(limit).
		Scan(&page).Error; err != nil {
		return nil, 0, nil, fmt.Errorf("find drugs: %w", err)
	}

	if len(page) == 0 {
		// Past the last page, or nothing matches: count separately.
		if offset > 0 {
			if err := where(d.dbCtx(ctx).Model(&models.Drug{})).Count(&total).Error; err != nil {
				return nil, 0, nil, fmt.Errorf("count drugs: %w", err)
			}
		}
		return nil, total, nil, nil
	}
	total = page[0].Total

	codes := make([]string, len(page))
	for i, p := range page {
		codes[i] = p.VmedisCode
	}

	var found []models.Drug
	if err := d.dbCtx(ctx).Preload("Units").Preload("Stocks").Where("vmedis_code IN ?", codes).Find(&found).Error; err != nil {
		return nil, 0, nil, fmt.Errorf("get drugs: %w", err)
	}
	byCode := make(map[string]models.Drug, len(found))
	for _, drug := range found {
		byCode[drug.VmedisCode] = drug
	}
	drugs = make([]models.Drug, 0, len(codes))
	for _, code := range codes {
		if drug, ok := byCode[code]; ok {
			drugs = append(drugs, drug)
		}
	}

	unconvertible, err = d.unconvertibleDrugCodes(ctx, codes)
	if err != nil {
		return nil, 0, nil, err
	}

	return drugs, total, unconvertible, nil
}

// unconvertibleDrugCodes returns which of the drugs with codes have a stock
// or minimum that can't be converted to their smallest unit.
func (d *Database) unconvertibleDrugCodes(ctx context.Context, codes []string) (map[string]bool, error) {
	var found []string
	if err := d.dbCtx(ctx).
		Raw("SELECT vmedis_code FROM ("+stockLevelsOfSQL+") levels WHERE levels.unconvertible = 1", codes, codes, codes).
		Scan(&found).Error; err != nil {
		return nil, fmt.Errorf("find drugs with unconvertible stock: %w", err)
	}

	unconvertible := make(map[string]bool, len(found))
	for _, code := range found {
		unconvertible[code] = true
	}
	return unconvertible, nil
}
