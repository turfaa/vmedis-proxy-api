package vmedisv2

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// LedgerEntry is a journal entry's side on one account, as the vmedis
// "Laporan Buku Besar" page (/laporan-buku-besar-v2) lists it.
type LedgerEntry struct {
	// VoucherNo is the No. Bukti (jrlno).
	VoucherNo   string
	Time        time.Time
	Description string
	Username    string
	Debit       float64
	Credit      float64
}

// ledgerPageSize is the number of ledger rows fetched per page. Vmedis
// returns up to 500 per call (checked 2027-01-01).
const ledgerPageSize = 200

// ListLedgerEntries lists every active entry of the account with code
// accountCode from the date from to until, inclusive, oldest first. Anything
// it can't read is an error, since balances are summed from the entries.
//
// Vmedis matches akkode as part of the code and lists jrlaktif per row, so
// both are checked here. It accepts periods of more than a year.
func (c *Client) ListLedgerEntries(ctx context.Context, accountCode string, from, until time.Time) ([]LedgerEntry, error) {
	entries := []LedgerEntry{}
	for offset := 0; ; offset += ledgerPageSize {
		var res struct {
			journalResponse
			Data *[]ledgerRow `json:"data"`
		}
		if err := c.callReport(ctx, "laporan-buku-besar/index", ledgerParams(accountCode, from, until, offset), &res); err != nil {
			return nil, err
		}
		if err := res.err(); err != nil {
			return nil, fmt.Errorf("list ledger entries: %w", err)
		}
		if res.Data == nil {
			return nil, errors.New("list ledger entries: vmedis returned no data")
		}

		for _, row := range *res.Data {
			if strings.TrimSpace(row.AccountCode) != accountCode {
				continue
			}

			entry, active, err := row.entry()
			if err != nil {
				return nil, fmt.Errorf("list ledger entries: %w", err)
			}
			if active {
				entries = append(entries, entry)
			}
		}

		if len(*res.Data) < ledgerPageSize {
			return entries, nil
		}
	}
}

type ledgerRow struct {
	AccountCode string  `json:"akkode"`
	VoucherNo   string  `json:"jrlno"`
	Date        string  `json:"jrltanggal"`
	Description string  `json:"jrlketerangan"`
	Username    string  `json:"username"`
	Debit       number  `json:"djdebit"`
	Credit      number  `json:"djkredit"`
	Active      *number `json:"jrlaktif"`
}

func (r ledgerRow) entry() (entry LedgerEntry, active bool, err error) {
	voucherNo := strings.TrimSpace(r.VoucherNo)
	if voucherNo == "" {
		return LedgerEntry{}, false, fmt.Errorf("an entry dated %q has no No. Bukti", r.Date)
	}
	if r.Active == nil {
		return LedgerEntry{}, false, fmt.Errorf("entry %s has no status", voucherNo)
	}

	t, err := time.ParseInLocation(time.DateTime, strings.TrimSpace(r.Date), time.Local)
	if err != nil {
		return LedgerEntry{}, false, fmt.Errorf("entry %s has an unparseable date %q", voucherNo, r.Date)
	}

	return LedgerEntry{
		VoucherNo:   voucherNo,
		Time:        t,
		Description: r.Description,
		Username:    strings.TrimSpace(r.Username),
		Debit:       float64(r.Debit),
		Credit:      float64(r.Credit),
	}, journalActive(*r.Active), nil
}

// ledgerParams are the parameters the page sends, with every filter but the
// account and the period empty.
func ledgerParams(accountCode string, from, until time.Time, offset int) map[string]any {
	const dateFormat = "02 Jan 2006"

	params := map[string]any{
		"mn_jenis":  1,
		"app_jenis": 1,
		"custom136": 0,
		// 4 is "Berdasarkan Tanggal": tanggalawal to tanggalakhir.
		"cari":         4,
		"tanggalawal":  from.Format(dateFormat),
		"tanggalakhir": until.Format(dateFormat),
		"tglAwal":      from.Format(dateFormat),
		"tglAkhir":     until.Format(dateFormat),
		"akkode":       accountCode,
		"limit":        ledgerPageSize,
		"offset":       offset,
	}
	for _, unused := range []string{
		"akkelompok", "akpos", "aknama", "username", "jrlno", "jrlketerangan",
		"jsid", "akarus_kas_masuk", "akarus_kas_keluar", "sorting",
	} {
		params[unused] = ""
	}

	return params
}
