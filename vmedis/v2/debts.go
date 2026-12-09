package vmedisv2

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

// Debt is an unpaid supplier invoice (hutang obat): a procurement bought on
// credit that is not fully paid yet.
type Debt struct {
	// ID is the debt's ID in vmedis (hutoid).
	ID int
	// ProcurementID is the vmedis ID of the procurement (pemoid).
	ProcurementID int

	// InvoiceDate is the date and time of the invoice.
	InvoiceDate   time.Time
	InvoiceNumber string
	// PONumber is empty when the procurement has no purchase order.
	PONumber string

	SupplierID   int
	SupplierName string

	// Total is the invoice's grand total (Nilai Hutang).
	Total decimal.Decimal
	// Paid is how much has been paid (Jumlah Bayar).
	Paid decimal.Decimal
	// Returned is the value of the goods returned (Jumlah Retur).
	Returned decimal.Decimal
	// Outstanding is what is still owed (Kekurangan).
	Outstanding decimal.Decimal
}

const (
	// debtsPageSize is the number of debts fetched per page.
	debtsPageSize = 1000

	// debtSearchAll is the "cari" of the period "Semua Data".
	debtSearchAll = 1
)

// GetAllUnpaidDebts gets every supplier invoice with something still owed,
// from the endpoint the "Pembayaran Hutang Obat" v2 page
// (/apt-hutang-obat-v2) lists them from, over the period "Semua Data". It is
// never cached: what is owed changes whenever a payment is recorded.
func (c *Client) GetAllUnpaidDebts(ctx context.Context) ([]Debt, error) {
	var debts []Debt
	for page, offset := 1, 0; ; page, offset = page+1, offset+debtsPageSize {
		telemetry.Printf(ctx, "Getting debts page %d (%d per page)", page, debtsPageSize)

		var res struct {
			Data []debtRow `json:"data"`
		}
		err := c.callReport(ctx, "hutang-obat/index", map[string]any{
			"cari":       debtSearchAll,
			"pemofaktur": "",
			"supnama":    "",
			"pono":       "",
			"deadline":   "",
			"sorting":    "",
			"limit":      debtsPageSize,
			"offset":     offset,
		}, &res)
		if err != nil {
			return nil, fmt.Errorf("get debts page %d: %w", page, err)
		}

		for _, row := range res.Data {
			debt, err := row.toDebt()
			if err != nil {
				return nil, fmt.Errorf("convert debt %d (%s): %w", int(row.ID), row.InvoiceNumber, err)
			}

			if debt.Outstanding.IsPositive() {
				debts = append(debts, debt)
			}
		}

		if len(res.Data) < debtsPageSize {
			break
		}
	}

	telemetry.Printf(ctx, "Got %d unpaid debts", len(debts))

	return debts, nil
}

// debtRow is a row of hutang-obat/index.
type debtRow struct {
	ID            number `json:"hutoid"`
	ProcurementID number `json:"pemoid"`
	// Date is like "02 Dec 2026" and Time like "13:04:05", both local.
	Date          string  `json:"tgl"`
	Time          string  `json:"time"`
	InvoiceNumber string  `json:"pemofaktur"`
	PONumber      *string `json:"pono"`
	SupplierID    number  `json:"supid"`
	SupplierName  string  `json:"supnama"`
	// The due date (deadline, jth_tempo) is left out: it is not filled in
	// reliably in Vmedis.
	Total       decimalValue `json:"pemograndtotal"`
	Paid        decimalValue `json:"jml_bayar"`
	Returned    decimalValue `json:"retur"`
	Outstanding decimalValue `json:"kekurangan"`
}

// debtDateLayout is the layout of tgl. The month is abbreviated
// in English.
const debtDateLayout = "02 Jan 2006"

func (r debtRow) toDebt() (Debt, error) {
	invoiceDate, err := time.ParseInLocation(debtDateLayout, strings.TrimSpace(r.Date), time.Local)
	if err != nil {
		return Debt{}, fmt.Errorf("parse date %q: %w", r.Date, err)
	}

	if t := strings.TrimSpace(r.Time); t != "" {
		clock, err := time.Parse(time.TimeOnly, t)
		if err != nil {
			return Debt{}, fmt.Errorf("parse time %q: %w", r.Time, err)
		}
		invoiceDate = invoiceDate.Add(time.Duration(clock.Hour())*time.Hour + time.Duration(clock.Minute())*time.Minute + time.Duration(clock.Second())*time.Second)
	}

	return Debt{
		ID:            int(r.ID),
		ProcurementID: int(r.ProcurementID),
		InvoiceDate:   invoiceDate,
		InvoiceNumber: strings.TrimSpace(r.InvoiceNumber),
		PONumber:      strings.TrimSpace(deref(r.PONumber)),
		SupplierID:    int(r.SupplierID),
		SupplierName:  strings.TrimSpace(r.SupplierName),
		Total:         decimal.Decimal(r.Total),
		Paid:          decimal.Decimal(r.Paid),
		Returned:      decimal.Decimal(r.Returned),
		Outstanding:   decimal.Decimal(r.Outstanding),
	}, nil
}

// decimalValue is an amount vmedis sends either as a number or as a string
// ("1500000.00"), decoded without going through float64. null and "" decode
// to 0.
type decimalValue decimal.Decimal

func (d *decimalValue) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("null")) {
		*d = decimalValue(decimal.Zero)
		return nil
	}

	s := string(data)
	if len(data) > 0 && data[0] == '"' {
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
	}

	s = strings.TrimSpace(s)
	if s == "" {
		*d = decimalValue(decimal.Zero)
		return nil
	}

	v, err := decimal.NewFromString(s)
	if err != nil {
		return fmt.Errorf("parse amount %q: %w", s, err)
	}

	*d = decimalValue(v)
	return nil
}
