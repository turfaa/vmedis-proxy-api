package vmedisv2

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func journalSearchFixture() JournalSearch {
	return JournalSearch{
		From:        time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local),
		Until:       time.Date(2026, 12, 31, 0, 0, 0, 0, time.Local),
		VoucherNo:   "jrlm2610",
		Description: "gaji",
		UserID:      1001,
		Status:      JournalStatusAll,
	}
}

func TestCountJournalEntries(t *testing.T) {
	f := loadJournalFixture(t, "journal_list_count_search.json")
	c, gw := newJournalTestClient(f)

	got, err := c.CountJournalEntries(context.Background(), journalSearchFixture())
	if err != nil {
		t.Fatalf("CountJournalEntries: %v", err)
	}
	if got != 2 {
		t.Errorf("got %d, want 2", got)
	}

	assertJournalRequest(t, gw, f)
}

func TestListJournalEntries(t *testing.T) {
	f := loadJournalFixture(t, "journal_list_search.json")
	c, gw := newJournalTestClient(f)

	got, err := c.ListJournalEntries(context.Background(), journalSearchFixture(), 0, 2)
	if err != nil {
		t.Fatalf("ListJournalEntries: %v", err)
	}

	want := []JournalEntry{
		{ID: 1000001, VoucherNo: "JRLM2610310001", Time: time.Date(2026, 10, 31, 10, 0, 0, 0, time.Local), Description: "Gaji Karyawan Contoh Oktober 2026 (Snapshot #42)", Amount: 2500000, Username: "admin", Active: true},
		{ID: 1000009, VoucherNo: "JRLM2610300004", Time: time.Date(2026, 10, 30, 9, 0, 0, 0, time.Local), Description: "Gaji Karyawan Contoh 2 Oktober 2026 (Snapshot #43)", Amount: 1750000, Username: "admin", Active: false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got\n%+v\nwant\n%+v", got, want)
	}

	assertJournalRequest(t, gw, f)
}

// Vmedis has a third status value, 3, which it labels "Aktif" and returns for
// its active filter, like 1.
func TestListJournalEntriesStatus(t *testing.T) {
	f := loadJournalFixture(t, "journal_list_status.json")
	c, gw := newJournalTestClient(f)

	got, err := c.ListJournalEntries(context.Background(), journalSearchFixture(), 0, 3)
	if err != nil {
		t.Fatalf("ListJournalEntries: %v", err)
	}

	active := make([]bool, len(got))
	for i, e := range got {
		active[i] = e.Active
	}
	if want := []bool{true, true, false}; !reflect.DeepEqual(active, want) {
		t.Errorf("active of jrlaktif 1, 3 and 0: got %v, want %v", active, want)
	}

	assertJournalRequest(t, gw, f)
}

func TestListJournalUsers(t *testing.T) {
	f := loadJournalFixture(t, "journal_username_options.json")
	c, gw := newJournalTestClient(f)

	got, err := c.ListJournalUsers(context.Background())
	if err != nil {
		t.Fatalf("ListJournalUsers: %v", err)
	}
	if want := []JournalUser{{ID: 1001, Name: "admin"}, {ID: 1002, Name: "Kasir"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}

	assertJournalRequest(t, gw, f)
}

func TestGetJournalEntry(t *testing.T) {
	f := loadJournalFixture(t, "journal_view.json")
	c, gw := newJournalTestClient(f)

	got, err := c.GetJournalEntry(context.Background(), 1000001)
	if err != nil {
		t.Fatalf("GetJournalEntry: %v", err)
	}

	want := JournalEntryDetail{
		JournalEntry: JournalEntry{
			ID: 1000001, VoucherNo: "JRLM2610310001", Time: time.Date(2026, 10, 31, 10, 0, 0, 0, time.Local),
			Description: "Gaji Karyawan Contoh Oktober 2026 (Snapshot #42)", Amount: 2500000, Username: "admin", Active: true,
		},
		DebitAccount:  JournalAccount{ID: 501, Code: "610001", Name: "Beban Gaji"},
		CreditAccount: JournalAccount{ID: 502, Code: "111004", Name: "Bank Contoh"},
		Lines: []JournalLine{
			{Account: JournalAccount{ID: 502, Code: "111004", Name: "Bank Contoh"}, Debit: "0.00", Credit: "2500000.00"},
			{Account: JournalAccount{ID: 501, Code: "610001", Name: "Beban Gaji"}, Debit: "2500000.00", Credit: "0.00"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got\n%+v\nwant\n%+v", got, want)
	}

	assertJournalRequest(t, gw, f)
}

func TestGetJournalEntry_NotFound(t *testing.T) {
	f := loadJournalFixture(t, "journal_view_not_found.json")
	c, gw := newJournalTestClient(f)

	_, err := c.GetJournalEntry(context.Background(), 999999999)
	if !errors.Is(err, ErrJournalEntryNotFound) {
		t.Fatalf("got %v, want ErrJournalEntryNotFound", err)
	}

	assertJournalRequest(t, gw, f)
}
