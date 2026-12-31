package sale

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/drug"
	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

// DefaultSaleReturnsSince is the first date whose returns are copied from
// Vmedis (the 2026 backfill), when not configured.
var DefaultSaleReturnsSince = time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local)

// WithSaleReturnsSince sets the first date whose returns are in the DB. Return
// figures of a range starting earlier are unknown, not zero.
func (s *Service) WithSaleReturnsSince(since time.Time) *Service {
	s.saleReturnsSince = since
	return s
}

// SaleReturnsSince is the first date whose returns are in the DB.
func (s *Service) SaleReturnsSince() time.Time {
	if s.saleReturnsSince.IsZero() {
		return DefaultSaleReturnsSince
	}
	return s.saleReturnsSince
}

// returnsCovered tells whether every return made from from on is in the DB.
func (s *Service) returnsCovered(from time.Time) bool {
	return !from.Before(s.SaleReturnsSince())
}

// DumpSaleReturnsBetweenDatesFromVmedisToDB makes the stored returns made
// between the dates (inclusive) match Vmedis: new returns are added, changed
// ones updated and those Vmedis no longer has soft-deleted. When Vmedis's
// list doesn't match its own count, nothing is changed and an error returned.
// The returned drugs' stock is refreshed afterwards.
func (s *Service) DumpSaleReturnsBetweenDatesFromVmedisToDB(ctx context.Context, startDate, endDate time.Time) (err error) {
	ctx, span := telemetry.StartSpan(ctx, "sale.Service.DumpSaleReturnsBetweenDatesFromVmedisToDB", telemetry.DateRange(startDate.Format(time.DateOnly), endDate.Format(time.DateOnly))...)
	defer telemetry.EndSpan(span, &err)

	runStartedAt := time.Now()

	telemetry.Printf(ctx, "Dumping sale returns between %s and %s from Vmedis", startDate.Format(time.DateOnly), endDate.Format(time.DateOnly))

	getReturns := s.getSaleReturns
	if getReturns == nil {
		getReturns = s.vmedis.GetAllSaleReturnsBetweenDates
	}

	vmedisReturns, count, err := getReturns(ctx, startDate, endDate)
	if err != nil {
		return fmt.Errorf("get sale returns from vmedis: %w", err)
	}

	returns, err := s.saleReturnsToDB(ctx, vmedisReturns)
	if err != nil {
		return err
	}

	from := time.Date(startDate.Year(), startDate.Month(), startDate.Day(), 0, 0, 0, 0, time.Local)
	until := time.Date(endDate.Year(), endDate.Month(), endDate.Day(), 23, 59, 59, 999999999, time.Local)

	deleted, err := s.db.ReplaceSaleReturnsBetweenTime(ctx, from, until, returns, runStartedAt)
	if err != nil {
		return fmt.Errorf("store sale returns: %w", err)
	}

	span.SetAttributes(
		attribute.Int("apotek.sale_returns.count", len(returns)),
		attribute.Int64("apotek.sale_returns.deleted", deleted),
		attribute.Float64("apotek.sale_returns.vmedis_total", count.Total),
	)
	telemetry.Printf(ctx, "Stored %d sale returns (Vmedis counts %d, total %.2f), soft-deleted %d", len(returns), count.Count, count.Total, deleted)

	var refreshes []drug.RefreshByVmedisCode
	for _, r := range returns {
		for _, u := range r.Units {
			if u.DrugCode == "" {
				continue
			}
			refreshes = append(refreshes, drug.RefreshByVmedisCode{
				RequestKey: fmt.Sprintf("sale-return:%d:%s", r.VmedisID, u.DrugCode),
				VmedisCode: u.DrugCode,
			})
		}
	}

	if err := s.drugQueue.EnqueueRefreshByVmedisCode(ctx, refreshes); err != nil {
		return fmt.Errorf("enqueue drug refreshes: %w", err)
	}

	return nil
}

// saleReturnsToDB converts the returns to DB models, each line linked to the
// line of our copy of the sale it returns, when exactly one fits.
func (s *Service) saleReturnsToDB(ctx context.Context, vmedisReturns []vmedisv2.SaleReturn) ([]models.SaleReturn, error) {
	saleIDs := make([]int, 0, len(vmedisReturns))
	for _, r := range vmedisReturns {
		saleIDs = append(saleIDs, r.SaleID)
	}

	saleUnits, err := s.db.GetSaleUnitsBySaleVmedisIDs(ctx, saleIDs)
	if err != nil {
		return nil, err
	}

	returns := make([]models.SaleReturn, len(vmedisReturns))
	for i, r := range vmedisReturns {
		units := make([]models.SaleReturnUnit, len(r.Units))
		for j, u := range r.Units {
			units[j] = models.SaleReturnUnit{
				VmedisID:           u.ID,
				SaleReturnVmedisID: r.ID,
				SaleUnitVmedisID:   u.SaleUnitID,
				SaleIDInSale:       matchSaleUnit(saleUnits[r.SaleID], u),
				DrugCode:           u.DrugCode,
				DrugName:           u.DrugName,
				Batch:              u.Batch,
				ExpiresAt:          u.ExpiresAt,
				Amount:             u.Amount,
				Unit:               u.Unit,
				UnitPrice:          u.UnitPrice,
				PriceCategory:      u.PriceCategory,
				Discount:           u.Discount,
				Tuslah:             u.Tuslah,
				Embalase:           u.Embalase,
				Total:              u.Total,
			}
			if units[j].SaleIDInSale == nil && len(saleUnits[r.SaleID]) > 0 {
				telemetry.Printf(ctx, "Line %d of sale return %d matches no single line of sale %s", u.ID, r.ID, r.InvoiceNumber)
			}
		}

		returns[i] = models.SaleReturn{
			VmedisID:           r.ID,
			Number:             r.Number,
			SaleVmedisID:       r.SaleID,
			InvoiceNumber:      r.InvoiceNumber,
			ReturnedAt:         r.ReturnedAt,
			Shift:              r.Shift,
			Cashier:            r.Cashier,
			PrescriptionNumber: r.PrescriptionNumber,
			PatientName:        r.PatientName,
			Doctor:             r.Doctor,
			SalePayment:        r.SalePayment,
			RefundPayment:      r.RefundPayment,
			Discount:           r.Discount,
			Tax:                r.Tax,
			Total:              r.Total,
			Units:              units,
		}
	}

	return returns, nil
}

// matchSaleUnit returns the position of the sale line the returned line
// returns: the only line with its drug code, unit and unit price, or, of
// several, the only one whose batches include its batch. Nil when none or
// several fit. Our sale lines don't keep Vmedis's line id (pjdid), so the
// link is by content.
func matchSaleUnit(saleUnits []models.SaleUnit, u vmedisv2.SaleReturnUnit) *int {
	var candidates []models.SaleUnit
	for _, su := range saleUnits {
		if su.DrugCode == u.DrugCode && su.Unit == u.Unit && math.Abs(su.UnitPrice-u.UnitPrice) < 0.005 {
			candidates = append(candidates, su)
		}
	}

	if len(candidates) > 1 && u.Batch != "" {
		var withBatch []models.SaleUnit
		for _, su := range candidates {
			if strings.Contains(su.Batch, u.Batch) {
				withBatch = append(withBatch, su)
			}
		}
		candidates = withBatch
	}

	if len(candidates) != 1 {
		return nil
	}

	id := candidates[0].IDInSale
	return &id
}

// StartSaleReturnsDump dumps the returns made from from to until (dates) from
// Vmedis in the background, like StartSalesDump.
func (s *Service) StartSaleReturnsDump(ctx context.Context, from time.Time, until time.Time) (_ dumpstatus.RunStatus, err error) {
	ctx, span := telemetry.StartSpan(ctx, "sale.Service.StartSaleReturnsDump", telemetry.DateRange(from.Format(time.DateOnly), until.Format(time.DateOnly))...)
	defer telemetry.EndSpan(span, &err)

	return s.lastDumps.StartRun(ctx, dumpstatus.SaleReturns, from, until, s.DumpSaleReturnsBetweenDatesFromVmedisToDB)
}

// SaleReturnsDumpStatus reports the on-demand sale returns dump.
func (s *Service) SaleReturnsDumpStatus(ctx context.Context) (_ dumpstatus.RunStatus, err error) {
	ctx, span := telemetry.StartSpan(ctx, "sale.Service.SaleReturnsDumpStatus")
	defer telemetry.EndSpan(span, &err)

	return s.lastDumps.RunStatus(ctx, dumpstatus.SaleReturns)
}

// StopSaleReturnsDump asks the running on-demand sale returns dump to stop.
func (s *Service) StopSaleReturnsDump(ctx context.Context) (_ dumpstatus.RunStatus, err error) {
	ctx, span := telemetry.StartSpan(ctx, "sale.Service.StopSaleReturnsDump")
	defer telemetry.EndSpan(span, &err)

	return s.lastDumps.StopRun(ctx, dumpstatus.SaleReturns)
}
