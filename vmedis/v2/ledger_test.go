package vmedisv2

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestListLedgerEntries(t *testing.T) {
	f := loadJournalFixture(t, "ledger_index.json")
	c, gw := newJournalTestClient(f)

	got, err := c.ListLedgerEntries(context.Background(), "171001", time.Date(2026, 11, 1, 0, 0, 0, 0, time.Local), time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local))
	if err != nil {
		t.Fatalf("ListLedgerEntries: %v", err)
	}

	// Without the other account vmedis' partial match returns, and the
	// inactive entry.
	want := []LedgerEntry{
		{VoucherNo: "JRLM2611170006", Time: time.Date(2026, 11, 17, 20, 22, 20, 0, time.Local), Description: "KASBON BUDI 17 NOVEMBER 2026", Username: "kasir", Debit: 500000},
		{VoucherNo: "JRLM2611300016", Time: time.Date(2026, 11, 30, 6, 0, 0, 0, time.Local), Description: "Pelunasan Utang kasbon - Budi Contoh November 2026", Username: "admin", Credit: 500000},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got\n%+v\nwant\n%+v", got, want)
	}

	assertJournalRequest(t, gw, f)
}

// ledgerPages answers the report with total rows, honouring offset and limit.
func ledgerPages(total int) *Client {
	gw := &routingGateway{handlers: map[string]func(map[string]any) string{
		"laporan-buku-besar/index": func(p map[string]any) string {
			offset, limit := p["offset"].(int), p["limit"].(int)
			var rows []string
			for i := offset; i < min(total, offset+limit); i++ {
				rows = append(rows, fmt.Sprintf(`{"akkode":"171001","jrlno":"J%d","jrltanggal":"2026-11-17 20:22:20","djdebit":1,"djkredit":0,"jrlaktif":1}`, i))
			}
			return `{"success":true,"data":[` + strings.Join(rows, ",") + `]}`
		},
	}}
	return &Client{gateway: gw, appID: "v0000", reg: "ab12"}
}

func TestListLedgerEntries_ReadsEveryPage(t *testing.T) {
	for _, total := range []int{0, 1, ledgerPageSize, ledgerPageSize + 1, 2*ledgerPageSize + 5} {
		got, err := ledgerPages(total).ListLedgerEntries(context.Background(), "171001", time.Now(), time.Now())
		if err != nil || len(got) != total {
			t.Errorf("total %d: got %d entries, %v", total, len(got), err)
		}
	}
}

// A balance is summed from these, so anything unreadable is an error and never
// an entry that is silently wrong or missing.
func TestListLedgerEntries_Errors(t *testing.T) {
	for name, response := range map[string]string{
		"rejected":       `{"success":false,"message":"Tidak boleh"}`,
		"no data":        `{"success":true}`,
		"bad date":       `{"success":true,"data":[{"akkode":"171001","jrlno":"J1","jrltanggal":"0000-00-00 00:00:00","djdebit":1,"jrlaktif":1}]}`,
		"no voucher":     `{"success":true,"data":[{"akkode":"171001","jrlno":"","jrltanggal":"2026-11-17 20:22:20","djdebit":1,"jrlaktif":1}]}`,
		"missing status": `{"success":true,"data":[{"akkode":"171001","jrlno":"J1","jrltanggal":"2026-11-17 20:22:20","djdebit":1}]}`,
	} {
		c, _ := newJournalTestClient(journalFixture{TargetUrl: "laporan-buku-besar/index", Response: json.RawMessage(response)})
		if got, err := c.ListLedgerEntries(context.Background(), "171001", time.Now(), time.Now()); err == nil {
			t.Errorf("%s: got %+v, want an error", name, got)
		}
	}
}
