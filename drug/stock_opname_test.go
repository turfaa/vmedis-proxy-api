package drug

import (
	"context"
	"fmt"
	"testing"
	"time"

	"gorm.io/datatypes"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/database/models"
)

// A drug is counted once per batch, so over the years there are more counts
// than the 65,535 parameters a Postgres query takes. Listing the drugs left
// to count must not send one parameter per count.
func TestGetDrugsToStockOpnameWithManyCounts(t *testing.T) {
	forEachSearchDatabase(t, func(t *testing.T, db *gorm.DB) {
		if err := db.Exec("DELETE FROM stock_opnames").Error; err != nil {
			t.Fatalf("empty stock opnames: %v", err)
		}
		now := time.Now()
		seedSearchDrugs(t, db, []searchTestDrug{
			{code: "COUNTED", name: "Sudah Dihitung", updated: now},
			{code: "LEFT", name: "Belum Dihitung", updated: now},
			{code: "OLD", name: "Dihitung Sebelum Periode", updated: now},
		})

		const counts = 66_000
		day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)
		opnames := make([]models.StockOpname, counts, counts+1)
		for i := range opnames {
			opnames[i] = models.StockOpname{VmedisID: fmt.Sprintf("SO%d", i), Date: datatypes.Date(day), DrugCode: "COUNTED"}
		}
		opnames = append(opnames, models.StockOpname{VmedisID: "SO-old", Date: datatypes.Date(day.AddDate(-1, 0, 0)), DrugCode: "OLD"})
		if err := db.CreateInBatches(opnames, 1_000).Error; err != nil {
			t.Fatalf("create stock opnames: %v", err)
		}

		d := NewDatabase(db)
		codes, err := d.GetDrugCodesAlreadyStockOpnamedBetweenTimes(context.Background(), day.AddDate(0, 0, -1), day.AddDate(0, 0, 1))
		if err != nil {
			t.Fatalf("get counted drugs: %v", err)
		}
		if len(codes) != 1 || codes[0] != "COUNTED" {
			t.Errorf("got %d counted drug codes, want COUNTED once", len(codes))
		}

		drugs, err := (&Service{db: d}).GetDrugsToStockOpname(context.Background(), day.AddDate(0, 0, -1), day.AddDate(0, 0, 1))
		if err != nil {
			t.Fatalf("GetDrugsToStockOpname: %.200s", err)
		}
		got := map[string]bool{}
		for _, drug := range drugs {
			got[drug.VmedisCode] = true
		}
		if len(got) != 2 || !got["LEFT"] || !got["OLD"] {
			t.Errorf("got %v, want LEFT and OLD", got)
		}
	})
}
