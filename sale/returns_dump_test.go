package sale

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/turfaa/vmedis-proxy-api/database"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

// All names, numbers and amounts below are made up.

func testReturn(id, saleID int, invoiceNumber string, at time.Time, units ...vmedisv2.SaleReturnUnit) vmedisv2.SaleReturn {
	var total float64
	for _, u := range units {
		total += u.Total
	}
	return vmedisv2.SaleReturn{
		ID:            id,
		Number:        fmt.Sprintf("RPJ%d", id),
		SaleID:        saleID,
		InvoiceNumber: invoiceNumber,
		ReturnedAt:    at,
		Cashier:       "kasir",
		Shift:         at.Format("20060102") + "-PAGI-kasir",
		SalePayment:   "TUNAI",
		RefundPayment: "TUNAI",
		Total:         total,
		Units:         units,
	}
}

func testReturnUnit(id int, drugCode string, amount, price float64) vmedisv2.SaleReturnUnit {
	return vmedisv2.SaleReturnUnit{ID: id, DrugCode: drugCode, DrugName: "Obat " + drugCode, Amount: amount, Unit: "Strip", UnitPrice: price, Total: amount * price}
}

type returnsDumpFixture struct {
	service *Service
	// vmedis is what the fake Vmedis answers, by return date.
	vmedis []vmedisv2.SaleReturn
	// incomplete makes the fake Vmedis fail as when its list and count
	// differ.
	incomplete bool
}

func newReturnsDumpFixture(t *testing.T) *returnsDumpFixture {
	t.Helper()

	db, err := database.SqliteDB(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	f := &returnsDumpFixture{service: NewService(db, nil, nil, nopDrugQueue{})}
	f.service.getSaleReturns = func(_ context.Context, from, until time.Time) ([]vmedisv2.SaleReturn, vmedisv2.SaleReturnsCount, error) {
		if f.incomplete {
			return nil, vmedisv2.SaleReturnsCount{}, vmedisv2.ErrIncompleteSaleReturns
		}

		end := until.AddDate(0, 0, 1)
		var got []vmedisv2.SaleReturn
		for _, r := range f.vmedis {
			if !r.ReturnedAt.Before(from) && r.ReturnedAt.Before(end) {
				got = append(got, r)
			}
		}
		return got, vmedisv2.SaleReturnsCount{Count: len(got)}, nil
	}

	// Two sales on 3 December; the first has two lines of the same drug.
	sales := []vmedisv2.Sale{
		{ID: 501, InvoiceNumber: "PJ-A", Date: day(3).Add(9 * time.Hour), Total: 50_000, SaleUnits: []vmedisv2.SaleUnit{
			{IDInSale: 1, DrugCode: "OBT1", Amount: 2, Unit: "Strip", UnitPrice: 10_000, Batch: "B1", Total: 20_000},
			{IDInSale: 2, DrugCode: "OBT1", Amount: 1, Unit: "Strip", UnitPrice: 10_000, Batch: "B2", Total: 10_000},
			{IDInSale: 3, DrugCode: "OBT2", Amount: 1, Unit: "Botol", UnitPrice: 20_000, Total: 20_000},
		}},
		{ID: 502, InvoiceNumber: "PJ-B", Date: day(3).Add(10 * time.Hour), Total: 15_000, SaleUnits: []vmedisv2.SaleUnit{
			{IDInSale: 1, DrugCode: "OBT3", Amount: 1, Unit: "Strip", UnitPrice: 15_000, Total: 15_000},
		}},
	}
	if err := f.service.dumpSalesToDB(context.Background(), sales); err != nil {
		t.Fatalf("dump sales: %v", err)
	}

	return f
}

func day(d int) time.Time {
	return time.Date(2026, 12, d, 0, 0, 0, 0, time.Local)
}

func (f *returnsDumpFixture) dump(t *testing.T, from, until time.Time) error {
	t.Helper()
	return f.service.DumpSaleReturnsBetweenDatesFromVmedisToDB(context.Background(), from, until)
}

func (f *returnsDumpFixture) stored(t *testing.T) map[int]models.SaleReturn {
	t.Helper()

	var returns []models.SaleReturn
	if err := f.service.db.db.Preload("Units").Find(&returns).Error; err != nil {
		t.Fatalf("read returns: %v", err)
	}

	byID := make(map[int]models.SaleReturn, len(returns))
	for _, r := range returns {
		byID[r.VmedisID] = r
	}
	return byID
}

// TestDumpSaleReturns checks a dump: a return made days after its sale, two
// returns of one invoice, and the link of each line to the sale line it
// returns.
func TestDumpSaleReturns(t *testing.T) {
	f := newReturnsDumpFixture(t)

	b1 := testReturnUnit(11, "OBT1", 1, 10_000)
	b1.Batch = "B2"
	obt2 := testReturnUnit(12, "OBT2", 1, 20_000)
	obt2.Unit = "Botol"
	f.vmedis = []vmedisv2.SaleReturn{
		// Two days after the sale; OBT1 matches two lines, its batch one.
		testReturn(1, 501, "PJ-A", day(5).Add(8*time.Hour), b1, obt2),
		// A second return of the same invoice, the next day.
		testReturn(2, 501, "PJ-A", day(6).Add(8*time.Hour), testReturnUnit(21, "OBT1", 1, 10_000)),
		// A sale we don't have.
		testReturn(3, 999, "PJ-Z", day(6).Add(9*time.Hour), testReturnUnit(31, "OBT9", 1, 5_000)),
	}

	if err := f.dump(t, day(5), day(6)); err != nil {
		t.Fatalf("dump: %v", err)
	}

	stored := f.stored(t)
	if len(stored) != 3 {
		t.Fatalf("stored %d returns, want 3", len(stored))
	}

	first := stored[1]
	if first.SaleVmedisID != 501 || first.InvoiceNumber != "PJ-A" || first.Total != 30_000 || len(first.Units) != 2 {
		t.Errorf("return 1 = %+v", first)
	}
	links := map[int]*int{}
	for _, u := range first.Units {
		links[u.VmedisID] = u.SaleIDInSale
	}
	if links[11] == nil || *links[11] != 2 {
		t.Errorf("line 11 links to %v, want sale line 2 (batch B2)", links[11])
	}
	if links[12] == nil || *links[12] != 3 {
		t.Errorf("line 12 links to %v, want sale line 3", links[12])
	}

	// Without a batch, OBT1 matches two sale lines: no link.
	if u := stored[2].Units[0]; u.SaleIDInSale != nil {
		t.Errorf("line 21 links to %d, want none", *u.SaleIDInSale)
	}
	if u := stored[3].Units[0]; u.SaleIDInSale != nil {
		t.Errorf("line 31 of an unknown sale links to %d, want none", *u.SaleIDInSale)
	}

	totals, err := f.service.db.GetSaleReturnTotals(context.Background(), []int{501, 502})
	if err != nil {
		t.Fatalf("return totals: %v", err)
	}
	if got := totals[501]; got.ReturnCount != 2 || got.Total != 40_000 {
		t.Errorf("totals of sale 501 = %+v, want 2 returns, 40000", got)
	}
	if _, ok := totals[502]; ok {
		t.Errorf("sale 502 has no return, got %+v", totals[502])
	}
}

// TestDumpSaleReturnsDeletesAndRevives checks that a return deleted in Vmedis
// is soft-deleted by the next dump covering its date, only that one, and
// that it comes back if Vmedis lists it again; and that a removed line goes.
func TestDumpSaleReturnsDeletesAndRevives(t *testing.T) {
	f := newReturnsDumpFixture(t)

	kept := testReturn(1, 501, "PJ-A", day(5).Add(8*time.Hour), testReturnUnit(11, "OBT2", 1, 20_000), testReturnUnit(12, "OBT3", 1, 1_000))
	deleted := testReturn(2, 502, "PJ-B", day(5).Add(9*time.Hour), testReturnUnit(21, "OBT3", 1, 15_000))
	otherDay := testReturn(3, 502, "PJ-B", day(7).Add(9*time.Hour), testReturnUnit(31, "OBT3", 1, 15_000))

	f.vmedis = []vmedisv2.SaleReturn{kept, deleted, otherDay}
	if err := f.dump(t, day(5), day(7)); err != nil {
		t.Fatalf("first dump: %v", err)
	}

	// Return 2 is deleted in Vmedis, return 1 loses a line, and return 3,
	// on a date the next dump doesn't cover, is gone too.
	kept.Units = kept.Units[:1]
	kept.Total = 20_000
	f.vmedis = []vmedisv2.SaleReturn{kept}
	if err := f.dump(t, day(5), day(5)); err != nil {
		t.Fatalf("second dump: %v", err)
	}

	stored := f.stored(t)
	if _, ok := stored[2]; ok {
		t.Errorf("return 2 was deleted in Vmedis but is still stored")
	}
	if _, ok := stored[3]; !ok {
		t.Errorf("return 3 is outside the dumped dates but was deleted")
	}
	if got := stored[1]; len(got.Units) != 1 || got.Total != 20_000 {
		t.Errorf("return 1 = %d lines, total %v; want 1 line, 20000", len(got.Units), got.Total)
	}

	f.vmedis = []vmedisv2.SaleReturn{kept, deleted}
	if err := f.dump(t, day(5), day(5)); err != nil {
		t.Fatalf("third dump: %v", err)
	}
	if got, ok := f.stored(t)[2]; !ok || len(got.Units) != 1 {
		t.Errorf("return 2 is back in Vmedis but not stored with its line: %+v", got)
	}
}

// TestDumpSaleReturnsIncompleteAnswerDeletesNothing checks that a dump on an
// incomplete answer fails and changes nothing.
func TestDumpSaleReturnsIncompleteAnswerDeletesNothing(t *testing.T) {
	f := newReturnsDumpFixture(t)

	f.vmedis = []vmedisv2.SaleReturn{testReturn(1, 501, "PJ-A", day(5).Add(8*time.Hour), testReturnUnit(11, "OBT2", 1, 20_000))}
	if err := f.dump(t, day(5), day(5)); err != nil {
		t.Fatalf("first dump: %v", err)
	}

	f.incomplete = true
	if err := f.dump(t, day(5), day(5)); !errors.Is(err, vmedisv2.ErrIncompleteSaleReturns) {
		t.Fatalf("dump on an incomplete answer: err = %v, want ErrIncompleteSaleReturns", err)
	}
	if len(f.stored(t)) != 1 {
		t.Errorf("an incomplete answer deleted stored returns")
	}
}

// TestDumpSaleReturnsKeepsRowsOfALaterRun checks that a dump doesn't delete
// a return stored by a run that started after it.
func TestDumpSaleReturnsKeepsRowsOfALaterRun(t *testing.T) {
	f := newReturnsDumpFixture(t)
	ctx := context.Background()

	runStartedAt := time.Now()
	later := models.SaleReturn{VmedisID: 9, SaleVmedisID: 501, InvoiceNumber: "PJ-A", ReturnedAt: day(5).Add(time.Hour), Total: 1}
	if err := f.service.db.db.Create(&later).Error; err != nil {
		t.Fatalf("store a later run's return: %v", err)
	}

	if _, err := f.service.db.ReplaceSaleReturnsBetweenTime(ctx, day(5), day(6), nil, runStartedAt); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if _, ok := f.stored(t)[9]; !ok {
		t.Errorf("a return stored after the run started was deleted")
	}
}
