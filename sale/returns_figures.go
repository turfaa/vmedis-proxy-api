package sale

import (
	"context"
	"fmt"
	"sort"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

// Return figures added to the sales statistics, the sold drugs and the sale
// lines. Returns count on the day they were made; before SaleReturnsSince
// they are unknown (nil), never zero.

// returnTime is when a return was made and its total.
type returnTime struct {
	ReturnedAt time.Time
	Total      float64
}

// GetReturnTimes returns the returns made between the given times, oldest
// first.
func (d *Database) GetReturnTimes(ctx context.Context, from, until time.Time) ([]returnTime, error) {
	var rows []returnTime
	if err := d.dbCtx(ctx).
		Model(&models.SaleReturn{}).
		Select("returned_at, total").
		Where("returned_at BETWEEN ? AND ?", from, until).
		Order("returned_at").
		Scan(&rows).
		Error; err != nil {
		return nil, fmt.Errorf("get sale return times from DB: %w", err)
	}

	return rows, nil
}

// drugReturnStats is how many returned lines of a drug there are and their
// total.
type drugReturnStats struct {
	DrugCode    string
	Occurrences int
	TotalAmount float64
	// DrugName is one of the lines' names, for a drug not in the drugs table.
	DrugName string
}

// GetDrugReturnStatsBetweenTime returns, per drug, the number and total of
// the lines of the returns made between the given times.
func (d *Database) GetDrugReturnStatsBetweenTime(ctx context.Context, from, until time.Time) ([]drugReturnStats, error) {
	var stats []drugReturnStats
	if err := d.dbCtx(ctx).
		Model(&models.SaleReturnUnit{}).
		Select("sale_return_units.drug_code AS drug_code, COUNT(*) AS occurrences, COALESCE(SUM(sale_return_units.total), 0) AS total_amount, MIN(sale_return_units.drug_name) AS drug_name").
		Joins("JOIN sale_returns ON sale_returns.vmedis_id = sale_return_units.sale_return_vmedis_id AND sale_returns.deleted_at IS NULL").
		Where("sale_returns.returned_at BETWEEN ? AND ?", from, until).
		Group("sale_return_units.drug_code").
		Scan(&stats).
		Error; err != nil {
		return nil, fmt.Errorf("get drug return stats from DB: %w", err)
	}

	return stats, nil
}

// dayKey is a time's date in Asia/Jakarta.
func dayKey(t time.Time) string {
	return t.In(time.Local).Format(time.DateOnly)
}

// AddReturnsToStatistics sets TotalReturns and NumberOfReturns on the
// statistics: on a point of the history, the returns made on its day up to
// when it was pulled; on a point of the daily history, all the returns made
// on its day. Days before SaleReturnsSince are left nil.
func (s *Service) AddReturnsToStatistics(ctx context.Context, history []Statistics, daily []Statistics) (err error) {
	ctx, span := telemetry.StartSpan(ctx, "sale.Service.AddReturnsToStatistics")
	defer telemetry.EndSpan(span, &err)

	if len(history) == 0 && len(daily) == 0 {
		return nil
	}

	first, last := time.Time{}, time.Time{}
	for _, points := range [][]Statistics{history, daily} {
		for _, p := range points {
			if first.IsZero() || p.PulledAt.Before(first) {
				first = p.PulledAt
			}
			if p.PulledAt.After(last) {
				last = p.PulledAt
			}
		}
	}

	from := beginningOfDay(first)
	if since := s.SaleReturnsSince(); from.Before(since) {
		from = since
	}
	until := beginningOfDay(last).AddDate(0, 0, 1).Add(-time.Nanosecond)
	span.SetAttributes(telemetry.DateRange(from.Format(time.DateOnly), until.Format(time.DateOnly))...)

	var returns []returnTime
	if !from.After(until) {
		if returns, err = s.db.GetReturnTimes(ctx, from, until); err != nil {
			return err
		}
	}
	span.SetAttributes(attribute.Int("apotek.sale_returns", len(returns)))

	byDay := make(map[string][]returnTime)
	for _, r := range returns {
		byDay[dayKey(r.ReturnedAt)] = append(byDay[dayKey(r.ReturnedAt)], r)
	}

	set := func(p *Statistics, upTo *time.Time) {
		if !s.returnsCovered(beginningOfDay(p.PulledAt)) {
			p.TotalReturns, p.NumberOfReturns = nil, nil
			return
		}

		dayReturns := byDay[dayKey(p.PulledAt)]
		n := len(dayReturns)
		if upTo != nil {
			n = sort.Search(len(dayReturns), func(i int) bool { return dayReturns[i].ReturnedAt.After(*upTo) })
		}

		total := 0.0
		for _, r := range dayReturns[:n] {
			total += r.Total
		}
		p.TotalReturns, p.NumberOfReturns = &total, &n
	}

	for i := range history {
		set(&history[i], &history[i].PulledAt)
	}
	for i := range daily {
		set(&daily[i], nil)
	}

	return nil
}

func beginningOfDay(t time.Time) time.Time {
	t = t.In(time.Local)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
}
