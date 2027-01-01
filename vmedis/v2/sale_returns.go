package vmedisv2

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"golang.org/x/sync/errgroup"

	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

// SaleReturn is a returned sale (retur penjualan) in vmedis: drugs a buyer
// brought back, and the money given back for them. The original sale keeps
// its full total in vmedis.
type SaleReturn struct {
	// ID is the return's own id (retpjoid).
	ID int
	// Number is the return's own number (retpjno), e.g. "RPJ2612040001".
	// Vmedis's report doesn't show it; it shows the sale's number.
	Number string
	// SaleID is the id of the returned sale (pjid), the same as Sale.ID.
	SaleID int
	// InvoiceNumber is the returned sale's invoice number (pjnofaktur).
	InvoiceNumber      string
	ReturnedAt         time.Time
	Cashier            string
	Shift              string
	PrescriptionNumber string
	PatientName        string
	Doctor             string
	// SalePayment is how the sale was paid, RefundPayment how the money was
	// given back, both labelled like Sale.Payment (e.g. "TUNAI").
	SalePayment   string
	RefundPayment string
	Discount      float64
	Tax           float64
	Total         float64
	Units         []SaleReturnUnit
}

// SaleReturnUnit is one returned line.
type SaleReturnUnit struct {
	// ID is the line's own id (retdpjoid).
	ID int
	// SaleUnitID is the id of the returned sale line (pjdid). Our sale lines
	// don't keep it, so it is stored for reference.
	SaleUnitID    int
	DrugCode      string
	DrugName      string
	Batch         string
	ExpiresAt     *time.Time
	Amount        float64
	Unit          string
	UnitPrice     float64
	PriceCategory string
	Discount      float64
	// Tuslah and Embalase are as vmedis' return report has them, which can
	// differ from the sale line's; Total is vmedis' own (Amount × UnitPrice −
	// Discount).
	Tuslah   float64
	Embalase float64
	Total    float64
}

// SaleReturnsCount is what vmedis counts for the returns made between two
// dates: their number and total, the "Total Retur Penjualan" its report
// shows.
type SaleReturnsCount struct {
	Count int
	Total float64
}

const (
	// saleReturnsPageSize is the number of returns fetched per page.
	saleReturnsPageSize = 1000

	// saleReturnUnitsConcurrency is the number of returns whose lines are
	// fetched concurrently, one request per return.
	saleReturnUnitsConcurrency = 10
)

// ErrIncompleteSaleReturns is returned when vmedis lists a different number
// of returns than it counts, even after asking twice. A dump must not delete
// anything on such an answer.
var ErrIncompleteSaleReturns = errors.New("vmedis listed a different number of sale returns than it counted")

// GetAllSaleReturnsBetweenDates gets all sale returns made between the given
// dates, inclusive, with their lines, and vmedis's count of them. Only the
// date parts are used. It calls the endpoints the "Lap Retur Penjualan Obat"
// v2 report page (/apt-lap-returpenjualanobat-batch-v2) gets its rows from.
//
// The list must have as many returns as vmedis counts: returns made while it
// pages can make them differ once, so on a mismatch both are fetched again,
// and ErrIncompleteSaleReturns is returned if they still differ.
func (c *Client) GetAllSaleReturnsBetweenDates(ctx context.Context, startDate, endDate time.Time) (_ []SaleReturn, _ SaleReturnsCount, err error) {
	ctx, span := telemetry.StartSpan(ctx, "vmedisv2.Client.GetAllSaleReturnsBetweenDates", telemetry.DateRange(startDate.Format(time.DateOnly), endDate.Format(time.DateOnly))...)
	defer telemetry.EndSpan(span, &err)

	var (
		rows  []saleReturnRow
		count SaleReturnsCount
	)
	for attempt := 1; ; attempt++ {
		count, err = c.GetSaleReturnsCount(ctx, startDate, endDate)
		if err != nil {
			return nil, SaleReturnsCount{}, fmt.Errorf("count sale returns: %w", err)
		}

		rows, err = c.getAllSaleReturnRows(ctx, startDate, endDate)
		if err != nil {
			return nil, SaleReturnsCount{}, err
		}

		if len(rows) == count.Count {
			break
		}

		telemetry.Printf(ctx, "Vmedis listed %d sale returns but counted %d (attempt %d)", len(rows), count.Count, attempt)
		if attempt == 2 {
			return nil, SaleReturnsCount{}, fmt.Errorf("%w: listed %d, counted %d", ErrIncompleteSaleReturns, len(rows), count.Count)
		}
	}

	span.SetAttributes(attribute.Int("apotek.sale_returns.count", len(rows)))
	telemetry.Printf(ctx, "Got %d sale returns, getting their lines", len(rows))

	returns := make([]SaleReturn, len(rows))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(saleReturnUnitsConcurrency)
	for i, row := range rows {
		g.Go(func() error {
			saleReturn, err := row.toSaleReturn()
			if err != nil {
				return fmt.Errorf("convert sale return %d: %w", int(row.ID), err)
			}

			saleReturn.Units, err = c.getSaleReturnUnits(gctx, saleReturn.ID)
			if err != nil {
				return fmt.Errorf("get lines of sale return %d: %w", saleReturn.ID, err)
			}

			returns[i] = saleReturn
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, SaleReturnsCount{}, err
	}

	return returns, count, nil
}

// GetSaleReturnsCount returns vmedis's count and total of the returns made
// between the given dates, inclusive.
func (c *Client) GetSaleReturnsCount(ctx context.Context, startDate, endDate time.Time) (_ SaleReturnsCount, err error) {
	ctx, span := telemetry.StartSpan(ctx, "vmedisv2.Client.GetSaleReturnsCount", telemetry.DateRange(startDate.Format(time.DateOnly), endDate.Format(time.DateOnly))...)
	defer telemetry.EndSpan(span, &err)

	var res struct {
		Total    number `json:"total"`
		TotalAll number `json:"totalall"`
	}
	if err := c.callReport(ctx, "apt-lap-returpenjualanobat-batch/index-returcount-v2", map[string]any{
		"tanggalawal":  startDate.Format(time.DateOnly),
		"tanggalakhir": endDate.Format(time.DateOnly),
	}, &res); err != nil {
		return SaleReturnsCount{}, err
	}

	return SaleReturnsCount{Count: int(res.Total), Total: float64(res.TotalAll)}, nil
}

func (c *Client) getAllSaleReturnRows(ctx context.Context, startDate, endDate time.Time) ([]saleReturnRow, error) {
	var rows []saleReturnRow
	for page, offset := 1, 0; ; page, offset = page+1, offset+saleReturnsPageSize {
		pageRows, err := c.getSaleReturnsPage(ctx, startDate, endDate, offset)
		if err != nil {
			return nil, fmt.Errorf("get sale returns page %d: %w", page, err)
		}

		rows = append(rows, pageRows...)
		if len(pageRows) < saleReturnsPageSize {
			return rows, nil
		}
	}
}

func (c *Client) getSaleReturnsPage(ctx context.Context, startDate, endDate time.Time, offset int) (_ []saleReturnRow, err error) {
	ctx, span := telemetry.StartSpan(ctx, "vmedisv2.Client.getSaleReturnsPage", append(telemetry.DateRange(startDate.Format(time.DateOnly), endDate.Format(time.DateOnly)), attribute.Int("apotek.page.offset", offset), attribute.Int("apotek.page.limit", saleReturnsPageSize))...)
	defer telemetry.EndSpan(span, &err)

	var rows []saleReturnRow
	err = c.callReport(ctx, "apt-lap-returpenjualanobat-batch/index-retur-v2", map[string]any{
		"tanggalawal":  startDate.Format(time.DateOnly),
		"tanggalakhir": endDate.Format(time.DateOnly),
		"limit":        saleReturnsPageSize,
		"offset":       offset,
	}, &rows)
	return rows, err
}

func (c *Client) getSaleReturnUnits(ctx context.Context, returnID int) (_ []SaleReturnUnit, err error) {
	ctx, span := telemetry.StartSpan(ctx, "vmedisv2.Client.getSaleReturnUnits", attribute.Int("vmedis.sale_return_id", returnID))
	defer telemetry.EndSpan(span, &err)

	var rows []saleReturnUnitRow
	if err := c.callReport(ctx, "apt-lap-returpenjualanobat-batch/index-returdetail-v2", map[string]any{"retpjoid": returnID}, &rows); err != nil {
		return nil, err
	}

	slices.SortFunc(rows, func(a, b saleReturnUnitRow) int { return cmp.Compare(a.ID, b.ID) })

	units := make([]SaleReturnUnit, len(rows))
	for i, row := range rows {
		unit, err := row.toSaleReturnUnit()
		if err != nil {
			return nil, fmt.Errorf("convert line %d: %w", int(row.ID), err)
		}
		units[i] = unit
	}

	return units, nil
}

// saleReturnRow is a row of apt-lap-returpenjualanobat-batch/index-retur-v2.
type saleReturnRow struct {
	ID                 number  `json:"retpjoid"`
	Number             string  `json:"retpjno"`
	SaleID             number  `json:"pjid"`
	InvoiceNumber      string  `json:"pjnofaktur"`
	Date               string  `json:"retpjotanggal"`
	Cashier            string  `json:"username"`
	Shift              *string `json:"shfkode"`
	PrescriptionNumber *string `json:"pjresep"`
	PatientName        *string `json:"pasnama"`
	Doctor             *string `json:"doknama"`
	SalePayment        string  `json:"pjjenis"`
	RefundPayment      string  `json:"retpjojenis"`
	Discount           number  `json:"retpjodiskon"`
	Tax                number  `json:"retpjopajak"`
	Total              number  `json:"grandtotal"`
}

// saleReturnDateLayout is the layout of retpjotanggal, in local time.
const saleReturnDateLayout = time.DateTime

func (r saleReturnRow) toSaleReturn() (SaleReturn, error) {
	returnedAt, err := time.ParseInLocation(saleReturnDateLayout, r.Date, time.Local)
	if err != nil {
		return SaleReturn{}, fmt.Errorf("parse date %q: %w", r.Date, err)
	}

	return SaleReturn{
		ID:                 int(r.ID),
		Number:             strings.TrimSpace(r.Number),
		SaleID:             int(r.SaleID),
		InvoiceNumber:      r.InvoiceNumber,
		ReturnedAt:         returnedAt,
		Cashier:            r.Cashier,
		Shift:              strings.TrimSpace(deref(r.Shift)),
		PrescriptionNumber: strings.TrimSpace(deref(r.PrescriptionNumber)),
		PatientName:        strings.TrimSpace(deref(r.PatientName)),
		Doctor:             strings.TrimSpace(deref(r.Doctor)),
		SalePayment:        paymentLabel(r.SalePayment),
		RefundPayment:      paymentLabel(r.RefundPayment),
		Discount:           float64(r.Discount),
		Tax:                float64(r.Tax),
		Total:              float64(r.Total),
	}, nil
}

// saleReturnUnitRow is a row of
// apt-lap-returpenjualanobat-batch/index-returdetail-v2.
type saleReturnUnitRow struct {
	ID            number `json:"retdpjoid"`
	SaleUnitID    number `json:"pjdid"`
	DrugCode      string `json:"obatkode"`
	DrugName      string `json:"retdpjonama"`
	Batch         string `json:"retdpnobatch"`
	ExpiresAt     string `json:"retdptglexpired"`
	Amount        number `json:"retdpjojumlah"`
	Unit          string `json:"sonama"`
	UnitPrice     number `json:"retdpjoharga"`
	PriceID       string `json:"pjdhrgid"`
	PriceCategory number `json:"pjdhrgcombo"`
	Discount      number `json:"retdpjopotongan"`
	Tuslah        number `json:"pjdtuslah"`
	Embalase      number `json:"pjdemba"`
	Total         number `json:"retdpjototal"`
}

func (r saleReturnUnitRow) toSaleReturnUnit() (SaleReturnUnit, error) {
	var expiresAt *time.Time
	if s := strings.TrimSpace(r.ExpiresAt); s != "" && !strings.HasPrefix(s, "0000") {
		t, err := time.ParseInLocation(time.DateOnly, s, time.Local)
		if err != nil {
			return SaleReturnUnit{}, fmt.Errorf("parse expiry date %q: %w", s, err)
		}
		expiresAt = &t
	}

	// Labelled as on sale lines (saleUnitRow.toSaleUnit).
	priceCategory := ""
	if !prescriptionHeaderPriceID.MatchString(r.PriceID) {
		priceCategory = "Harga Jual " + strconv.Itoa(int(r.PriceCategory))
	}

	batch := strings.TrimSpace(r.Batch)
	if batch == "-" {
		batch = ""
	}

	return SaleReturnUnit{
		ID:            int(r.ID),
		SaleUnitID:    int(r.SaleUnitID),
		DrugCode:      r.DrugCode,
		DrugName:      strings.TrimSpace(r.DrugName),
		Batch:         batch,
		ExpiresAt:     expiresAt,
		Amount:        float64(r.Amount),
		Unit:          r.Unit,
		UnitPrice:     float64(r.UnitPrice),
		PriceCategory: priceCategory,
		Discount:      float64(r.Discount),
		Tuslah:        float64(r.Tuslah),
		Embalase:      float64(r.Embalase),
		Total:         float64(r.Total),
	}, nil
}
