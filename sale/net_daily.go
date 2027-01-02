package sale

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"

	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	"github.com/turfaa/vmedis-proxy-api/pkg2/time2"
)

// maxNetDailyDays is the longest period net daily sales are given for.
const maxNetDailyDays = 366

// NetDay is one date's sales, the returns made on it, and sales minus returns.
type NetDay struct {
	Date    string  `json:"date"`
	Sales   float64 `json:"sales"`
	Returns float64 `json:"returns"`
	Net     float64 `json:"net"`
}

// NetDailyResponse is the net sales per day, with how fresh and final the
// data is. It holds no invoice or patient data.
type NetDailyResponse struct {
	Days []NetDay `json:"days"`
	// SalesUpdatedAt and ReturnsUpdatedAt are the dumps' last successes, null
	// when never recorded.
	SalesUpdatedAt   *time.Time `json:"salesUpdatedAt"`
	ReturnsUpdatedAt *time.Time `json:"returnsUpdatedAt"`
	// FinalThrough is the last date whose sales and returns are final, null
	// when none is.
	FinalThrough *string `json:"finalThrough"`
}

// saleTime is when a sale was made and its total.
type saleTime struct {
	SoldAt time.Time
	Total  float64
}

// GetSaleTimes returns the time and total of the sales made between the
// given times.
func (d *Database) GetSaleTimes(ctx context.Context, from, until time.Time) ([]saleTime, error) {
	var rows []saleTime
	if err := d.dbCtx(ctx).
		Model(&models.Sale{}).
		Select("sold_at, total").
		Where("sold_at BETWEEN ? AND ?", from, until).
		Scan(&rows).
		Error; err != nil {
		return nil, fmt.Errorf("get sale times from DB: %w", err)
	}

	return rows, nil
}

// GetNetDaily returns the net sales of every date from from to until,
// summed from the stored sales and returns, so it equals Penjualan Bersih on
// the sale list. A return counts on the day it was made.
func (s *Service) GetNetDaily(ctx context.Context, from, until time.Time) (_ []NetDay, err error) {
	from = beginningOfDay(from)
	end := beginningOfDay(until).AddDate(0, 0, 1)

	ctx, span := telemetry.StartSpan(ctx, "sale.Service.GetNetDaily", telemetry.DateRange(from.Format(time.DateOnly), until.Format(time.DateOnly))...)
	defer telemetry.EndSpan(span, &err)

	sales, err := s.db.GetSaleTimes(ctx, from, end.Add(-time.Nanosecond))
	if err != nil {
		return nil, err
	}
	returns, err := s.db.GetReturnTimes(ctx, from, end.Add(-time.Nanosecond))
	if err != nil {
		return nil, err
	}
	span.SetAttributes(attribute.Int("apotek.sales.count", len(sales)), attribute.Int("apotek.sale_returns.count", len(returns)))

	salesByDay, returnsByDay := make(map[string]float64), make(map[string]float64)
	for _, sale := range sales {
		salesByDay[dayKey(sale.SoldAt)] += sale.Total
	}
	for _, r := range returns {
		returnsByDay[dayKey(r.ReturnedAt)] += r.Total
	}

	days := []NetDay{}
	for date := from; date.Before(end); date = date.AddDate(0, 0, 1) {
		key := dayKey(date)
		days = append(days, NetDay{
			Date:    key,
			Sales:   roundCents(salesByDay[key]),
			Returns: roundCents(returnsByDay[key]),
			Net:     roundCents(salesByDay[key] - returnsByDay[key]),
		})
	}

	return days, nil
}

// roundCents removes the noise of summing floats: a month exactly at a sales
// target must not come out a fraction below it.
func roundCents(v float64) float64 {
	rounded := math.Round(v*100) / 100
	if rounded == 0 {
		return 0 // not -0
	}
	return rounded
}

// GetNetDaily returns the net sales per day of the `from` to `until` dates
// (both required). Never cached: a salary bonus is paid from it.
func (h *ApiHandler) GetNetDaily(c *gin.Context) {
	from, err := time2.BeginningOfDate(c.Query("from"))
	if err != nil {
		gin2.RespondError(c, http.StatusBadRequest, fmt.Errorf("invalid from: %w", err))
		return
	}
	until, err := time2.BeginningOfDate(c.Query("until"))
	if err != nil {
		gin2.RespondError(c, http.StatusBadRequest, fmt.Errorf("invalid until: %w", err))
		return
	}

	switch {
	case until.Before(from):
		err = errors.New("until is before from")
	case !until.Before(from.AddDate(0, 0, maxNetDailyDays)):
		err = fmt.Errorf("the period is over %d days", maxNetDailyDays)
	case !h.service.returnsCovered(from):
		err = fmt.Errorf("sale returns are only known since %s", h.service.SaleReturnsSince().Format(time.DateOnly))
	}
	if err != nil {
		gin2.RespondError(c, http.StatusBadRequest, err)
		return
	}

	ctx := c.Request.Context()

	// The record of what is final is read before the sales, so a run that
	// ends in between can't make older figures look final.
	response, err := h.netDailyStatus(ctx)
	if err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, err)
		return
	}

	if response.Days, err = h.service.GetNetDaily(ctx, from, until); err != nil {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("failed to get net daily sales: %w", err))
		return
	}

	c.JSON(200, response)
}

// netDailyStatus is the response without its days.
func (h *ApiHandler) netDailyStatus(ctx context.Context) (_ NetDailyResponse, err error) {
	ctx, span := telemetry.StartSpan(ctx, "sale.ApiHandler.netDailyStatus")
	defer telemetry.EndSpan(span, &err)

	var response NetDailyResponse
	if h.lastDumps == nil {
		return response, nil
	}

	for _, last := range []struct {
		dump   dumpstatus.Dump
		target **time.Time
	}{
		{dumpstatus.Sales, &response.SalesUpdatedAt},
		{dumpstatus.SaleReturns, &response.ReturnsUpdatedAt},
	} {
		at, ok, err := h.lastDumps.LastSuccess(ctx, last.dump)
		if err != nil {
			return NetDailyResponse{}, err
		}
		if ok {
			*last.target = &at
		}
	}

	finalThrough, ok, err := h.lastDumps.FinalThrough(ctx)
	if err != nil {
		return NetDailyResponse{}, err
	}
	if ok {
		date := finalThrough.Format(time.DateOnly)
		response.FinalThrough = &date
	}

	return response, nil
}
