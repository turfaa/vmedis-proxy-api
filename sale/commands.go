package sale

import (
	"context"
	"log"
	"time"

	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

func DumpSalesBetweenDatesFromVmedisToDB(
	ctx context.Context,
	startDate time.Time,
	endDate time.Time,
	db *gorm.DB,
	vmedisClient *vmedisv2.Client,
	drugsGetter DrugsGetter,
	drugQueue DrugRefreshQueue,
) {
	service := NewService(db, vmedisClient, drugsGetter, drugQueue)

	if err := service.DumpSalesBetweenDatesFromVmedisToDB(ctx, startDate, endDate); err != nil {
		log.Fatalf("DumpSalesBetweenDatesFromVmedisToDB: %s", err)
	}
}

// DumpSaleReturnsBetweenDatesFromVmedisToDB makes the stored returns made
// between the dates match Vmedis's.
func DumpSaleReturnsBetweenDatesFromVmedisToDB(
	ctx context.Context,
	startDate time.Time,
	endDate time.Time,
	db *gorm.DB,
	vmedisClient *vmedisv2.Client,
	drugsGetter DrugsGetter,
	drugQueue DrugRefreshQueue,
) {
	service := NewService(db, vmedisClient, drugsGetter, drugQueue)

	if err := service.DumpSaleReturnsBetweenDatesFromVmedisToDB(ctx, startDate, endDate); err != nil {
		log.Fatalf("DumpSaleReturnsBetweenDatesFromVmedisToDB: %s", err)
	}
}

func ReconcileSalesBetweenDatesWithVmedis(
	ctx context.Context,
	startDate time.Time,
	endDate time.Time,
	db *gorm.DB,
	vmedisClient *vmedisv2.Client,
	drugsGetter DrugsGetter,
	drugQueue DrugRefreshQueue,
) {
	service := NewService(db, vmedisClient, drugsGetter, drugQueue)

	if err := service.ReconcileSalesBetweenDatesWithVmedis(ctx, startDate, endDate); err != nil {
		log.Fatalf("ReconcileSalesBetweenDatesWithVmedis: %s", err)
	}
}

// FinalizeSales copies the sales and returns of the dates and records them as
// final (see Service.FinalizeSales).
func FinalizeSales(
	ctx context.Context,
	startDate time.Time,
	endDate time.Time,
	startedAt time.Time,
	dayFinalAfter time.Duration,
	db *gorm.DB,
	vmedisClient *vmedisv2.Client,
	drugsGetter DrugsGetter,
	drugQueue DrugRefreshQueue,
	lastDumps *dumpstatus.Store,
) {
	service := NewService(db, vmedisClient, drugsGetter, drugQueue).WithLastDumps(lastDumps)

	if err := service.FinalizeSales(ctx, startDate, endDate, startedAt, dayFinalAfter); err != nil {
		log.Fatalf("FinalizeSales: %s", err)
	}
}

func DumpTodaySalesStatisticsFromVmedisToDB(
	ctx context.Context,
	db *gorm.DB,
	vmedisClient *vmedisv2.Client,
	drugsGetter DrugsGetter,
	drugQueue DrugRefreshQueue,
) {
	service := NewService(db, vmedisClient, drugsGetter, drugQueue)

	if err := service.DumpTodaySalesStatisticsFromVmedisToDB(ctx); err != nil {
		log.Fatalf("Failed to dump today's sales statistics from Vmedis to DB: %s", err)
	}
}
