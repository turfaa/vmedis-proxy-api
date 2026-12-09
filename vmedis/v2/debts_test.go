package vmedisv2

import (
	"context"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

// testDebtsResponse has the shape of a real hutang-obat/index response, with
// made-up values. The second row is fully paid and is left out.
const testDebtsResponse = `{"status":200,"data":[
	{"hutoid":501,"pemoid":9001,"tgl":"02 Dec 2026","time":"13:04:05","pemofaktur":"FAK-001 ","pono":"","supid":12,"supnama":"PT CONTOH FARMA ","deadline":"01 Jan 2027","jth_tempo":"2027-01-01T00:00:00.000Z","pemograndtotal":"1500000.00","jml_bayar":"0.00","retur":"0.00","kekurangan":"1500000.00","pemojenis":"HUTANG"},
	{"hutoid":502,"pemoid":9002,"tgl":"03 Dec 2026","time":"09:00:00","pemofaktur":"FAK-002","pono":null,"supid":12,"supnama":"PT CONTOH FARMA","deadline":"02 Jan 2027","pemograndtotal":"200000.00","jml_bayar":"200000.00","retur":"0.00","kekurangan":"0.00","pemojenis":"HUTANG"},
	{"hutoid":503,"pemoid":9003,"tgl":"15 May 2026","time":"","pemofaktur":"FAK-003","pono":"PO-7","supid":34,"supnama":"CV SAMPEL","deadline":null,"pemograndtotal":750000.5,"jml_bayar":"100000.00","retur":"50000.25","kekurangan":"600000.25","pemojenis":"HUTANG"}
]}`

func TestGetAllUnpaidDebts(t *testing.T) {
	gw := &routingGateway{handlers: map[string]func(map[string]any) string{
		"hutang-obat/index": func(map[string]any) string { return testDebtsResponse },
	}}
	c := &Client{gateway: gw, appID: "v1234", reg: "ab12"}

	got, err := c.GetAllUnpaidDebts(context.Background())
	if err != nil {
		t.Fatalf("GetAllUnpaidDebts: %v", err)
	}

	if len(got) != 2 {
		t.Fatalf("got %d debts, want 2: %+v", len(got), got)
	}

	first := got[0]
	if first.ID != 501 || first.ProcurementID != 9001 || first.InvoiceNumber != "FAK-001" || first.PONumber != "" ||
		first.SupplierID != 12 || first.SupplierName != "PT CONTOH FARMA" {
		t.Errorf("got %+v", first)
	}
	if want := time.Date(2026, 12, 2, 13, 4, 5, 0, time.Local); !first.InvoiceDate.Equal(want) {
		t.Errorf("invoice date = %s, want %s", first.InvoiceDate, want)
	}
	if !first.Outstanding.Equal(decimal.NewFromInt(1_500_000)) {
		t.Errorf("outstanding = %s", first.Outstanding)
	}

	second := got[1]
	if second.PONumber != "PO-7" {
		t.Errorf("got %+v", second)
	}
	if !second.Total.Equal(decimal.RequireFromString("750000.5")) ||
		!second.Paid.Equal(decimal.NewFromInt(100_000)) ||
		!second.Returned.Equal(decimal.RequireFromString("50000.25")) ||
		!second.Outstanding.Equal(decimal.RequireFromString("600000.25")) {
		t.Errorf("amounts = %s %s %s %s", second.Total, second.Paid, second.Returned, second.Outstanding)
	}

	payload := gw.calls["hutang-obat/index"][0]
	if payload["cari"] != debtSearchAll || payload["offset"] != 0 || payload["limit"] != debtsPageSize {
		t.Errorf("got payload %v", payload)
	}
}

func TestGetAllUnpaidDebtsPages(t *testing.T) {
	gw := &routingGateway{handlers: map[string]func(map[string]any) string{
		"hutang-obat/index": func(payload map[string]any) string {
			if payload["offset"] == 0 {
				rows := make([]byte, 0, debtsPageSize*80)
				rows = append(rows, `{"data":[`...)
				for i := range debtsPageSize {
					if i > 0 {
						rows = append(rows, ',')
					}
					rows = append(rows, `{"hutoid":1,"tgl":"01 Dec 2026","supid":1,"supnama":"A","kekurangan":"1"}`...)
				}
				return string(append(rows, `]}`...))
			}
			return `{"data":[{"hutoid":2,"tgl":"01 Dec 2026","supid":1,"supnama":"A","kekurangan":"1"}]}`
		},
	}}
	c := &Client{gateway: gw, appID: "v1234", reg: "ab12"}

	got, err := c.GetAllUnpaidDebts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != debtsPageSize+1 {
		t.Errorf("got %d debts, want %d", len(got), debtsPageSize+1)
	}
	if calls := gw.calls["hutang-obat/index"]; len(calls) != 2 || calls[1]["offset"] != debtsPageSize {
		t.Errorf("got calls %v", calls)
	}
}

func TestGetAllUnpaidDebtsBadDate(t *testing.T) {
	gw := &routingGateway{handlers: map[string]func(map[string]any) string{
		"hutang-obat/index": func(map[string]any) string {
			return `{"data":[{"hutoid":1,"tgl":"2026-12-01","kekurangan":"1"}]}`
		},
	}}
	c := &Client{gateway: gw, appID: "v1234", reg: "ab12"}

	if _, err := c.GetAllUnpaidDebts(context.Background()); err == nil {
		t.Error("want an error for a date in an unknown layout")
	}
}
