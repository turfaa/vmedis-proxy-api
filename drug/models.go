package drug

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/turfaa/vmedis-proxy-api/database/models"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

// DrugsResponse is the response for the drugs endpoints.
type DrugsResponse struct {
	Drugs []Drug `json:"drugs"`
}

type WithStock struct {
	Drug  Drug  `json:"drug"`
	Stock Stock `json:"stock"`
}

// FromVmedisV2OutOfStockDrug creates WithStock from a vmedis v2 out-of-stock drug.
func FromVmedisV2OutOfStockDrug(d vmedisv2.OutOfStockDrug) WithStock {
	return WithStock{
		Drug: Drug{
			VmedisCode:   d.VmedisCode,
			Name:         d.Name,
			Manufacturer: d.Manufacturer,
			Supplier:     d.Supplier,
			MinimumStock: Stock{Unit: d.MinimumStock.Unit, Quantity: d.MinimumStock.Quantity},
		},
		Stock: Stock{Unit: d.Stock.Unit, Quantity: d.Stock.Quantity},
	}
}

// Drug is a drug in the inventory.
type Drug struct {
	KFACode      string  `json:"kfaCode"`
	VmedisCode   string  `json:"vmedisCode"`
	Name         string  `json:"name"`
	Manufacturer string  `json:"manufacturer"`
	Supplier     string  `json:"supplier"`
	MinimumStock Stock   `json:"minimumStock"`
	Units        []Unit  `json:"units"`
	Stocks       []Stock `json:"stocks"`

	// StockUnconvertible is set by a search when a unit of the drug's stock
	// or minimum stock can't be converted to its smallest unit, so whether
	// it is below the minimum is unknown. Never set by the unfiltered list.
	StockUnconvertible bool `json:"stockUnconvertible,omitempty"`
}

// DrugSearchResponse is the response of GET /api/v1/drugs with filters or
// paging: one page of the drugs that match, and how many match in all.
type DrugSearchResponse struct {
	Drugs    []Drug `json:"drugs"`
	Total    int64  `json:"total"`
	Page     int    `json:"page"`
	PageSize int    `json:"pageSize"`
}

// FromDBDrug creates Drug from models.Drug.
func FromDBDrug(drug models.Drug) Drug {
	units := make([]Unit, 0, len(drug.Units))
	for _, mu := range drug.Units {
		units = append(units, FromDBDrugUnit(mu))
	}

	stocks := make([]Stock, 0, len(drug.Stocks))
	for _, ms := range drug.Stocks {
		stocks = append(stocks, FromDBDrugStock(ms))
	}

	return Drug{
		VmedisCode:   drug.VmedisCode,
		KFACode:      drug.KFACode,
		Name:         drug.Name,
		Manufacturer: drug.Manufacturer,
		MinimumStock: FromDBStock(drug.MinimumStock),
		Units:        units,
		Stocks:       stocks,
	}
}

// Stock represents one instance of stock.
type Stock struct {
	Unit     string  `json:"unit"`
	Quantity float64 `json:"quantity"`
}

func (s Stock) String() string {
	b, err := s.MarshalText()
	if err != nil {
		return fmt.Sprintf("%0.0f %s", s.Quantity, s.Unit)
	}

	return string(b)
}

// MarshalText implements encoding.TextMarshaler.
func (s Stock) MarshalText() ([]byte, error) {
	q, err := json.Marshal(s.Quantity)
	if err != nil {
		return nil, fmt.Errorf("marshal quantity: %w", err)
	}

	var b bytes.Buffer
	b.Write(q)
	if s.Unit != "" {
		b.WriteByte(' ')
		b.WriteString(s.Unit)
	}

	return bytes.TrimSpace(b.Bytes()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (s *Stock) UnmarshalText(text []byte) error {
	split := bytes.SplitN(bytes.TrimSpace(text), []byte(" "), 2)

	var q float64
	if err := json.Unmarshal(split[0], &q); err != nil {
		return fmt.Errorf("unmarshal quantity: %w", err)
	}

	s.Quantity = q
	if len(split) > 1 {
		s.Unit = string(split[1])
	}

	return nil
}

// FromDBDrugStock creates Stock from models.DrugStock.
func FromDBDrugStock(stock models.DrugStock) Stock {
	return FromDBStock(stock.Stock)
}

// FromDBStock creates Stock from models.Stock.
func FromDBStock(stock models.Stock) Stock {
	return Stock{
		Unit:     stock.Unit,
		Quantity: stock.Quantity,
	}
}

// Unit is a unit of a drug.
type Unit struct {
	Unit                   string  `json:"unit,omitempty"`
	ParentUnit             string  `json:"parentUnit,omitempty"`
	ConversionToParentUnit float64 `json:"conversionToParentUnit,omitempty"`

	// UnitOrder is the order of the unit of the drug.
	// The smallest unit has the lowest order.
	UnitOrder int `json:"unitOrder"`

	// PriceOne, PriceTwo, and PriceThree are the prices of the drug for different segments.
	// PriceOne is the price for common customers.
	// PriceTwo is the price for medical facilities.
	// PriceThree is the price for prescription.
	PriceOne   float64 `json:"priceOne,omitempty"`
	PriceTwo   float64 `json:"priceTwo,omitempty"`
	PriceThree float64 `json:"priceThree,omitempty"`
}

// FromDBDrugUnit creates Unit from models.DrugUnit.
func FromDBDrugUnit(unit models.DrugUnit) Unit {
	return Unit{
		Unit:                   unit.Unit,
		ParentUnit:             unit.ParentUnit,
		ConversionToParentUnit: unit.ConversionToParentUnit,
		UnitOrder:              unit.UnitOrder,
		PriceOne:               unit.PriceOne,
		PriceTwo:               unit.PriceTwo,
		PriceThree:             unit.PriceThree,
	}
}

// SaleStatistics represents statistics of sales of a drug.
type SaleStatistics struct {
	DrugCode      string
	NumberOfSales int
	TotalAmount   float64
}
