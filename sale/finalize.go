package sale

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

// DefaultDayFinalAfter is the time of day, since midnight, from which a run
// can finalize its own day, when not configured: the pharmacy closes at
// 21:00 and the last invoices can come a few minutes later.
const DefaultDayFinalAfter = 21*time.Hour + 30*time.Minute

// FinalizeSales makes the stored sales and returns of the dates from
// startDate to endDate match Vmedis (sales missed on their own day are added,
// those deleted in Vmedis soft-deleted, returns replaced), then records the
// dates as final, which the sales targets' bonus waits for.
//
// startedAt's own date counts as final only when startedAt is at or after
// dayFinalAfter; later dates never do. Nothing is recorded when a step fails,
// and the run fails with dumpstatus.ErrFinalGap when the dates don't join on
// to the ones already final.
func (s *Service) FinalizeSales(ctx context.Context, startDate, endDate, startedAt time.Time, dayFinalAfter time.Duration) (err error) {
	startDate, endDate = beginningOfDay(startDate), beginningOfDay(endDate)

	ctx, span := telemetry.StartSpan(ctx, "sale.Service.FinalizeSales", telemetry.DateRange(startDate.Format(time.DateOnly), endDate.Format(time.DateOnly))...)
	defer telemetry.EndSpan(span, &err)

	if endDate.Before(startDate) {
		return fmt.Errorf("end date %s is before start date %s", endDate.Format(time.DateOnly), startDate.Format(time.DateOnly))
	}

	for date := startDate; !date.After(endDate); date = date.AddDate(0, 0, 1) {
		if err := s.replaceSalesAtDate(ctx, date); err != nil {
			return fmt.Errorf("finalize sales at %s: %w", date.Format(time.DateOnly), err)
		}
	}

	if err := s.DumpSaleReturnsBetweenDatesFromVmedisToDB(ctx, startDate, endDate); err != nil {
		return fmt.Errorf("finalize sale returns: %w", err)
	}

	lastFinal := lastFinalDate(endDate, startedAt, dayFinalAfter)
	if lastFinal.Before(startDate) {
		telemetry.Printf(ctx, "Copied the sales and returns; none of the dates is over yet, so none is final")
		return nil
	}

	if err := s.lastDumps.ExtendFinal(ctx, startDate, lastFinal); err != nil {
		return fmt.Errorf("record the final dates: %w", err)
	}

	span.SetAttributes(attribute.String("apotek.dump.final_date", lastFinal.Format(time.DateOnly)))
	telemetry.Printf(ctx, "Sales and returns from %s to %s are final", startDate.Format(time.DateOnly), lastFinal.Format(time.DateOnly))
	return nil
}

// lastFinalDate is the last date up to endDate that had ended for a run
// started at startedAt.
func lastFinalDate(endDate, startedAt time.Time, dayFinalAfter time.Duration) time.Time {
	last := beginningOfDay(startedAt)
	if startedAt.Sub(last) < dayFinalAfter {
		last = last.AddDate(0, 0, -1)
	}
	if endDate.Before(last) {
		return endDate
	}
	return last
}

// replaceSalesAtDate adds and updates the date's sales from Vmedis and
// soft-deletes those it no longer has, all from one fetch.
func (s *Service) replaceSalesAtDate(ctx context.Context, date time.Time) (err error) {
	ctx, span := telemetry.StartSpan(ctx, "sale.Service.replaceSalesAtDate", attribute.String("apotek.date", date.Format(time.DateOnly)))
	defer telemetry.EndSpan(span, &err)

	getSales := s.getSales
	if getSales == nil {
		getSales = s.vmedis.GetAllSalesBetweenDates
	}

	var vmedisSales []vmedisv2.Sale
	if vmedisSales, err = getSales(ctx, date, date); err != nil {
		return fmt.Errorf("get sales from vmedis: %w", err)
	}

	if err := s.dumpSalesToDB(ctx, vmedisSales); err != nil {
		return err
	}

	deleted, err := s.softDeleteSalesMissingFromVmedis(ctx, date, vmedisSales)
	if err != nil {
		return err
	}

	span.SetAttributes(attribute.Int("apotek.sales.count", len(vmedisSales)), attribute.Int("apotek.sales.deleted", deleted))
	return nil
}
