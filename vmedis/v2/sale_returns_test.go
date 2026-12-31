package vmedisv2

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

// The responses below have the shape of real ones (checked on 2027-01-01),
// with made-up values.
const (
	testSaleReturnsCountResponse = `{"total":2,"totalall":30500}`

	testSaleReturnsResponse = `[
		{"retpjoid":2070,"retpjno":"RPJ2612040001","pjid":650465,"pjnofaktur":"PJ2612030007","retpjotanggal":"2026-12-04 16:32:58","tgl":"04 Dec 2026 16:32:58","username":"kasir-satu","shfkode":"20261204-SORE-kasir-satu","pjresep":"","pasnama":"Pasien Contoh ","doknama":null,"katnama":null,"pjjenis":"tunai","retpjojenis":"tunai","retpjodiskon":"0","retpjopajak":"0","grandtotal":18000,"totaldetail":18000,"uid":1},
		{"retpjoid":2071,"retpjno":"RPJ2612050001","pjid":650470,"pjnofaktur":"PJ2612050002","retpjotanggal":"2026-12-05 09:01:02","tgl":"05 Dec 2026 09:01:02","username":"kasir-dua","shfkode":null,"pjresep":"R-01","pasnama":null,"doknama":"dr. Contoh","katnama":null,"pjjenis":"kartu","retpjojenis":"kredit","retpjodiskon":"0","retpjopajak":"0","grandtotal":12500,"totaldetail":12500,"uid":2}
	]`

	testSaleReturnUnitsResponse = `[
		{"retdpjoid":2324,"retpjoid":2070,"pjdid":1342003,"obatkode":"OBT9","retdpjonama":"OBAT CONTOH B ","retdpnobatch":"-","retdptglexpired":"2027-01-31","retdpjojumlah":"1.00","sonama":"Botol","retdpjoharga":"6000.00","pjdhrgid":"resep1","pjdhrgcombo":0,"retdpjopotongan":"0.00","pjdtuslah":"0","pjdemba":"0","retdpjototal":"6000.00"},
		{"retdpjoid":2323,"retpjoid":2070,"pjdid":1342002,"obatkode":"OBT8","retdpjonama":"OBAT CONTOH A","retdpnobatch":"B123","retdptglexpired":"2028-06-01","retdpjojumlah":"2.00","sonama":"Strip","retdpjoharga":"6500.00","pjdhrgid":"120005","pjdhrgcombo":2,"retdpjopotongan":"1000.00","pjdtuslah":"500","pjdemba":"0","retdpjototal":"12000.00"}
	]`
)

func TestGetAllSaleReturnsBetweenDates(t *testing.T) {
	gw := &routingGateway{handlers: map[string]func(map[string]any) string{
		"apt-lap-returpenjualanobat-batch/index-returcount-v2": func(map[string]any) string { return testSaleReturnsCountResponse },
		"apt-lap-returpenjualanobat-batch/index-retur-v2":      func(map[string]any) string { return testSaleReturnsResponse },
		"apt-lap-returpenjualanobat-batch/index-returdetail-v2": func(p map[string]any) string {
			if p["retpjoid"] == 2070 {
				return testSaleReturnUnitsResponse
			}
			return `[]`
		},
	}}
	c := &Client{gateway: gw, appID: "v1234", reg: "ab12"}

	from := time.Date(2026, 12, 4, 0, 0, 0, 0, time.Local)
	until := time.Date(2026, 12, 5, 0, 0, 0, 0, time.Local)
	got, count, err := c.GetAllSaleReturnsBetweenDates(context.Background(), from, until)
	if err != nil {
		t.Fatalf("GetAllSaleReturnsBetweenDates: %v", err)
	}

	if want := (SaleReturnsCount{Count: 2, Total: 30500}); count != want {
		t.Errorf("count = %+v, want %+v", count, want)
	}

	expires := time.Date(2028, 6, 1, 0, 0, 0, 0, time.Local)
	expiresB := time.Date(2027, 1, 31, 0, 0, 0, 0, time.Local)
	want := []SaleReturn{
		{
			ID:            2070,
			Number:        "RPJ2612040001",
			SaleID:        650465,
			InvoiceNumber: "PJ2612030007",
			ReturnedAt:    time.Date(2026, 12, 4, 16, 32, 58, 0, time.Local),
			Cashier:       "kasir-satu",
			Shift:         "20261204-SORE-kasir-satu",
			PatientName:   "Pasien Contoh",
			SalePayment:   "TUNAI",
			RefundPayment: "TUNAI",
			Total:         18000,
			Units: []SaleReturnUnit{
				{ID: 2323, SaleUnitID: 1342002, DrugCode: "OBT8", DrugName: "OBAT CONTOH A", Batch: "B123", ExpiresAt: &expires, Amount: 2, Unit: "Strip", UnitPrice: 6500, PriceCategory: "Harga Jual 2", Discount: 1000, Tuslah: 500, Total: 12000},
				{ID: 2324, SaleUnitID: 1342003, DrugCode: "OBT9", DrugName: "OBAT CONTOH B", ExpiresAt: &expiresB, Amount: 1, Unit: "Botol", UnitPrice: 6000, Total: 6000},
			},
		},
		{
			ID:                 2071,
			Number:             "RPJ2612050001",
			SaleID:             650470,
			InvoiceNumber:      "PJ2612050002",
			ReturnedAt:         time.Date(2026, 12, 5, 9, 1, 2, 0, time.Local),
			Cashier:            "kasir-dua",
			PrescriptionNumber: "R-01",
			Doctor:             "dr. Contoh",
			SalePayment:        "KARTU",
			RefundPayment:      "KREDIT",
			Total:              12500,
			Units:              []SaleReturnUnit{},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("returns =\n%+v\nwant\n%+v", got, want)
	}

	listCall := gw.calls["apt-lap-returpenjualanobat-batch/index-retur-v2"][0]
	for k, v := range map[string]any{"tanggalawal": "2026-12-04", "tanggalakhir": "2026-12-05", "limit": saleReturnsPageSize, "offset": 0} {
		if listCall[k] != v {
			t.Errorf("list payload %s = %v, want %v", k, listCall[k], v)
		}
	}
}

func TestGetAllSaleReturnsBetweenDatesRetriesAMismatchOnce(t *testing.T) {
	counts := []string{`{"total":3,"totalall":1}`, `{"total":2,"totalall":30500}`}
	gw := &routingGateway{handlers: map[string]func(map[string]any) string{
		"apt-lap-returpenjualanobat-batch/index-returcount-v2": func(map[string]any) string {
			c := counts[0]
			if len(counts) > 1 {
				counts = counts[1:]
			}
			return c
		},
		"apt-lap-returpenjualanobat-batch/index-retur-v2":       func(map[string]any) string { return testSaleReturnsResponse },
		"apt-lap-returpenjualanobat-batch/index-returdetail-v2": func(map[string]any) string { return `[]` },
	}}
	c := &Client{gateway: gw, appID: "v1234", reg: "ab12"}

	day := time.Date(2026, 12, 4, 0, 0, 0, 0, time.Local)
	got, _, err := c.GetAllSaleReturnsBetweenDates(context.Background(), day, day)
	if err != nil {
		t.Fatalf("GetAllSaleReturnsBetweenDates: %v", err)
	}
	if len(got) != 2 {
		t.Errorf("got %d returns, want 2", len(got))
	}
}

func TestGetAllSaleReturnsBetweenDatesFailsWhenIncomplete(t *testing.T) {
	gw := &routingGateway{handlers: map[string]func(map[string]any) string{
		"apt-lap-returpenjualanobat-batch/index-returcount-v2":  func(map[string]any) string { return `{"total":5,"totalall":1}` },
		"apt-lap-returpenjualanobat-batch/index-retur-v2":       func(map[string]any) string { return testSaleReturnsResponse },
		"apt-lap-returpenjualanobat-batch/index-returdetail-v2": func(map[string]any) string { return `[]` },
	}}
	c := &Client{gateway: gw, appID: "v1234", reg: "ab12"}

	day := time.Date(2026, 12, 4, 0, 0, 0, 0, time.Local)
	_, _, err := c.GetAllSaleReturnsBetweenDates(context.Background(), day, day)
	if !errors.Is(err, ErrIncompleteSaleReturns) {
		t.Fatalf("err = %v, want ErrIncompleteSaleReturns", err)
	}
	if n := len(gw.calls["apt-lap-returpenjualanobat-batch/index-retur-v2"]); n != 2 {
		t.Errorf("listed %d times, want 2", n)
	}
}
