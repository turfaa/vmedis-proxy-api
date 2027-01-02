package cmd

import (
	"time"

	"github.com/spf13/cobra"

	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	"github.com/turfaa/vmedis-proxy-api/pkg2/time2"
	"github.com/turfaa/vmedis-proxy-api/sale"
)

var salesCmd = &cobra.Command{
	Use:   "sales",
	Short: "Sales commands",
}

var salesCommands = []commandWithInit{
	{
		command: &cobra.Command{
			Use:   "dump",
			Short: "Run one-time sales dumper",
			Run: func(cmd *cobra.Command, args []string) {
				startTime, endTime := getDateRangeFromFlags(cmd)

				sale.DumpSalesBetweenDatesFromVmedisToDB(
					cmd.Context(),
					startTime,
					endTime,
					getDatabase(),
					getVmedisV2Client(),
					getDrugService(),
					getDrugRefreshQueue(),
				)

				markDumpSuccess(cmd.Context(), dumpstatus.Sales)
			},
		},
		init: func(cmd *cobra.Command) {
			registerDateRangeFlags(cmd, 0)
		},
	},
	{
		command: &cobra.Command{
			Use:   "dump-returns",
			Short: "Copy the sale returns made between the dates from Vmedis, deleting those it no longer has",
			Run: func(cmd *cobra.Command, args []string) {
				startTime, endTime := getDateRangeFromFlags(cmd)

				sale.DumpSaleReturnsBetweenDatesFromVmedisToDB(
					cmd.Context(),
					startTime,
					endTime,
					getDatabase(),
					getVmedisV2Client(),
					getDrugService(),
					getDrugRefreshQueue(),
				)

				// A backfill of past dates says nothing of today's returns.
				if !endTime.Before(time2.BeginningOfToday()) {
					markDumpSuccess(cmd.Context(), dumpstatus.SaleReturns)
				}
			},
		},
		init: func(cmd *cobra.Command) {
			registerDateRangeFlags(cmd, 0)
		},
	},
	{
		command: &cobra.Command{
			Use:   "reconcile",
			Short: "Soft-delete sales that no longer exist in Vmedis, one date at a time",
			Run: func(cmd *cobra.Command, args []string) {
				startTime, endTime := getDateRangeFromFlags(cmd)

				sale.ReconcileSalesBetweenDatesWithVmedis(
					cmd.Context(),
					startTime,
					endTime,
					getDatabase(),
					getVmedisV2Client(),
					getDrugService(),
					getDrugRefreshQueue(),
				)
			},
		},
		init: func(cmd *cobra.Command) {
			registerDateRangeFlags(cmd, 0)
		},
	},
	{
		command: &cobra.Command{
			Use:   "finalize",
			Short: "Copy the sales and returns of the dates, delete those Vmedis no longer has, and record the dates as final",
			Long: `Copy the sales and returns of the dates from Vmedis, delete those it no longer
has, and record the dates as final, which the sales targets' salary bonus waits
for. Today is final only in a run started at or after sales.day_final_after.

The dates must join on to those already final. To repair a gap, give the first
missing date as --start-date.`,
			Run: func(cmd *cobra.Command, args []string) {
				startedAt := time.Now()
				startTime, endTime := getDateRangeFromFlags(cmd)

				sale.FinalizeSales(
					cmd.Context(),
					startTime,
					endTime,
					startedAt,
					getSalesDayFinalAfter(),
					getDatabase(),
					getVmedisV2Client(),
					getDrugService(),
					getDrugRefreshQueue(),
					getDumpStatusStore(),
				)

				// A repair of past dates says nothing of today's sales.
				if !endTime.Before(time2.BeginningOfToday()) {
					markDumpSuccess(cmd.Context(), dumpstatus.Sales)
					markDumpSuccess(cmd.Context(), dumpstatus.SaleReturns)
				}
			},
		},
		init: func(cmd *cobra.Command) {
			registerDateRangeFlags(cmd, 7)
		},
	},
	{
		command: &cobra.Command{
			Use:   "dump-statistics",
			Short: "Run one-time sales statistics dumper",
			Run: func(cmd *cobra.Command, args []string) {
				sale.DumpTodaySalesStatisticsFromVmedisToDB(
					cmd.Context(),
					getDatabase(),
					getVmedisV2Client(),
					getDrugService(),
					getDrugRefreshQueue(),
				)
			},
		},
	},
}

func init() {
	initSubcommands(salesCmd, salesCommands)
}
